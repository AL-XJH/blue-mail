package app

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"
)

var (
	errSnoozeTime   = errors.New("until must be a future RFC3339 timestamp")
	errSnoozeFolder = errors.New("message cannot be snoozed in this folder")
	errSnoozeBusy   = errors.New("snooze changed, please retry")
)

// The backup installer rejects unrecognized persistent triggers. Track
// folder membership by UID so a move out and back cannot revive a reminder.
// The original folder may be deleted while the message is away.
func (a *App) migrateSnoozes(ctx context.Context) error {
	tx, err := a.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, statement := range []string{
		`CREATE TABLE IF NOT EXISTS message_snoozes (
			message_id TEXT PRIMARY KEY REFERENCES messages(id) ON DELETE CASCADE,
			user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
			mailbox_id TEXT NOT NULL REFERENCES mailboxes(id) ON DELETE CASCADE,
			original_folder_id TEXT NOT NULL,
			original_folder TEXT NOT NULL,
			folder_id TEXT NOT NULL REFERENCES folders(id) ON DELETE CASCADE,
			folder_uid INTEGER NOT NULL DEFAULT 0,
			snoozed_at TEXT NOT NULL,
			wake_at TEXT NOT NULL,
			next_attempt_at TEXT NOT NULL,
			lease_until TEXT NOT NULL DEFAULT ''
		)`,
		`CREATE INDEX IF NOT EXISTS idx_snoozes_due ON message_snoozes(next_attempt_at,message_id)`,
		`CREATE INDEX IF NOT EXISTS idx_snoozes_user ON message_snoozes(user_id,wake_at,message_id)`,
		`CREATE INDEX IF NOT EXISTS idx_snoozes_mailbox ON message_snoozes(mailbox_id,wake_at,message_id)`,
		`CREATE INDEX IF NOT EXISTS idx_snoozes_folder ON message_snoozes(folder_id)`,
	} {
		if _, err := tx.ExecContext(ctx, statement); err != nil {
			return err
		}
	}
	// Upgrade a database opened by the initial trigger-based implementation.
	var hasUID bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM pragma_table_info('message_snoozes') WHERE name='folder_uid')`).Scan(&hasUID); err != nil {
		return err
	}
	if !hasUID {
		for _, statement := range []string{
			"DROP TRIGGER IF EXISTS snoozes_move",
			"DROP TRIGGER IF EXISTS snoozes_transfer",
			"ALTER TABLE message_snoozes ADD COLUMN folder_uid INTEGER NOT NULL DEFAULT 0",
			`UPDATE message_snoozes AS s SET folder_uid=m.imap_uid FROM messages m
			 WHERE m.id=s.message_id AND m.mailbox_id=s.mailbox_id AND m.folder_id=s.folder_id`,
		} {
			if _, err := tx.ExecContext(ctx, statement); err != nil {
				return err
			}
		}
	}
	return tx.Commit()
}

type snoozeInfo struct {
	MessageID        string `json:"messageId"`
	MailboxID        string `json:"mailboxId"`
	FolderID         string `json:"folderId"`
	Folder           string `json:"folder"`
	OriginalFolderID string `json:"originalFolderId"`
	OriginalFolder   string `json:"originalFolder"`
	SnoozedAt        string `json:"snoozedAt"`
	Until            string `json:"until"`
}

const snoozeLocalScope = ` mb.status='active' AND d.status='active'
 AND NOT EXISTS (SELECT 1 FROM external_imap_messages em WHERE em.local_message_id=m.id)
 AND NOT EXISTS (SELECT 1 FROM external_imap_folder_states fs WHERE fs.local_folder_id=m.folder_id)`

const snoozeLease = 2 * time.Minute

// Never adopt a pre-existing custom folder, which could be shared with
// someone else. A user rename leaves existing reminders tied to their ID.
func (a *App) snoozeFolder(ctx context.Context, tx *sql.Tx, s *snoozeInfo) error {
	for _, name := range []string{"Snoozed", "Snoozed (Blue Mail)"} {
		var mirror bool
		err := tx.QueryRowContext(ctx, `SELECT id,name,EXISTS(SELECT 1 FROM external_imap_folder_states fs WHERE fs.local_folder_id=f.id)
		 FROM folders f WHERE mailbox_id=? AND lower(name)=lower(?)`, s.MailboxID, name).Scan(&s.FolderID, &s.Folder, &mirror)
		if err == nil {
			if !mirror && strings.HasPrefix(s.FolderID, "snz_") {
				return nil
			}
			continue
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		validity, err := a.folderUIDValidity(ctx, tx)
		if err != nil {
			return err
		}
		s.FolderID, s.Folder = newID("snz"), name
		_, err = tx.ExecContext(ctx, `INSERT INTO folders(id,mailbox_id,name,role,sort_order,uid_validity,created_at)
		 SELECT ?,?,?,'snoozed',MAX(?,COALESCE(MAX(sort_order),0))+1,?,? FROM folders WHERE mailbox_id=?`,
			s.FolderID, s.MailboxID, name, customFolderDefaultSortOrderBase, validity, s.SnoozedAt, s.MailboxID)
		return err
	}
	return errSnoozeFolder
}

func snoozeSourceAllowed(name, role string) bool {
	for _, value := range []string{name, role} {
		switch strings.ToLower(strings.TrimSpace(value)) {
		case "drafts", "trash", "spam":
			return false
		}
	}
	return !maildirFolderIsExternalMirror(name)
}

func (a *App) snoozeMessage(ctx context.Context, userID, id string, until time.Time) (s snoozeInfo, err error) {
	ctx, stop := context.WithTimeout(ctx, snoozeLease-5*time.Second)
	defer stop()
	tx, err := a.db.BeginTx(ctx, nil)
	if err != nil {
		return s, err
	}
	defer tx.Rollback()
	var role, lease string
	var existing bool
	s.MessageID = id
	err = tx.QueryRowContext(ctx, `SELECT m.mailbox_id,f.id,f.name,f.role,
	 COALESCE(s.folder_id=f.id AND (s.folder_uid=0 OR s.folder_uid=m.imap_uid),0),COALESCE(s.lease_until,''),
	 COALESCE(s.original_folder_id,''),COALESCE(s.original_folder,''),COALESCE(s.snoozed_at,'')
	 FROM messages m JOIN mailboxes mb ON mb.id=m.mailbox_id JOIN domains d ON d.id=mb.domain_id
	 JOIN folders f ON f.id=m.folder_id AND f.mailbox_id=mb.id
	 LEFT JOIN message_snoozes s ON s.message_id=m.id AND s.user_id=mb.user_id
	 WHERE m.id=? AND mb.user_id=? AND `+snoozeLocalScope, id, userID).
		Scan(&s.MailboxID, &s.FolderID, &s.Folder, &role, &existing, &lease, &s.OriginalFolderID, &s.OriginalFolder, &s.SnoozedAt)
	if err != nil {
		return s, err
	}
	now := a.now()
	if !until.After(now) || until.UTC().Year() > 9999 {
		return s, errSnoozeTime
	}
	if lease > queueTimestamp(now) {
		return s, errSnoozeBusy
	}
	s.Until = queueTimestamp(until)
	if existing {
		// Rescheduling must not change the original destination or IMAP UID.
		_, err = tx.ExecContext(ctx, `UPDATE message_snoozes SET wake_at=?,next_attempt_at=?,lease_until='',
		 folder_uid=(SELECT imap_uid FROM messages WHERE id=message_snoozes.message_id) WHERE message_id=?`, s.Until, s.Until, id)
		if err != nil {
			return s, err
		}
		return s, tx.Commit()
	}
	if !snoozeSourceAllowed(s.Folder, role) {
		return s, errSnoozeFolder
	}
	s.SnoozedAt = queueTimestamp(now)
	s.OriginalFolderID, s.OriginalFolder = s.FolderID, s.Folder
	if err := a.snoozeFolder(ctx, tx, &s); err != nil {
		return s, err
	}
	if s.FolderID == s.OriginalFolderID {
		return s, errSnoozeFolder
	}
	// A stale row can remain after an unrelated move or a mailbox transfer.
	// Persist the destination before moving. UID zero allows recovery if
	// the server stops between the move and recording the assigned UID.
	lease = queueTimestamp(now.Add(snoozeLease))
	_, err = tx.ExecContext(ctx, `INSERT OR REPLACE INTO message_snoozes
	 (message_id,user_id,mailbox_id,original_folder_id,original_folder,folder_id,snoozed_at,wake_at,next_attempt_at,lease_until)
	 VALUES(?,?,?,?,?,?,?,?,?,?)`, id, userID, s.MailboxID, s.OriginalFolderID, s.OriginalFolder, s.FolderID, s.SnoozedAt, s.Until, s.Until, lease)
	if err != nil {
		return s, err
	}
	if err := tx.Commit(); err != nil {
		return s, err
	}
	err = a.moveSnoozedMessage(ctx, userID, id, s.MailboxID, s.OriginalFolderID, s.FolderID)
	// Complete the reservation even if the client disconnected mid-move.
	cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	if err != nil {
		_, dropErr := a.db.ExecContext(cleanup, `DELETE FROM message_snoozes WHERE message_id=? AND user_id=? AND lease_until=?`, id, userID, lease)
		return s, errors.Join(err, dropErr)
	}
	result, err := a.db.ExecContext(cleanup, `UPDATE message_snoozes AS s SET folder_uid=m.imap_uid,lease_until=''
	 FROM messages m WHERE s.message_id=? AND s.user_id=? AND s.lease_until=?
	 AND m.id=s.message_id AND m.folder_id=s.folder_id AND m.mailbox_id=s.mailbox_id`, id, userID, lease)
	if err != nil {
		return s, err
	}
	if n, err := result.RowsAffected(); err != nil {
		return s, err
	} else if n != 1 {
		return s, errSnoozeBusy
	}
	return s, nil
}

func (a *App) moveSnoozedMessage(ctx context.Context, userID, id, mailboxID, from, to string) error {
	// The background path needs the same ownership guard at UPDATE time.
	ctx = context.WithValue(ctx, userContextKey, &User{ID: userID})
	msg := &MailMessage{ID: id, MailboxID: mailboxID, FolderID: from}
	return a.moveMessageMaildirChecked(ctx, id, to, msg, maildirMoveScope{localMessage: true, localTarget: true})
}

const activeSnoozes = ` FROM message_snoozes s
 JOIN messages m ON m.id=s.message_id AND m.folder_id=s.folder_id AND m.mailbox_id=s.mailbox_id
 AND (s.folder_uid=0 OR s.folder_uid=m.imap_uid)
 JOIN mailboxes mb ON mb.id=s.mailbox_id AND mb.user_id=s.user_id
 JOIN domains d ON d.id=mb.domain_id
 JOIN folders f ON f.id=s.folder_id AND f.mailbox_id=mb.id
 WHERE ` + snoozeLocalScope

// A zero cutoff is an explicit unsnooze. Workers recheck the deadline when
// claiming each item so a queued candidate cannot override a reschedule.
func (a *App) restoreSnooze(ctx context.Context, userID, id string, cutoff time.Time) (string, error) {
	ctx, stop := context.WithTimeout(ctx, snoozeLease-5*time.Second)
	defer stop()
	tx, err := a.db.BeginTx(ctx, nil)
	if err != nil {
		return "", err
	}
	defer tx.Rollback()
	var mailboxID, folderID, original, lease, next string
	err = tx.QueryRowContext(ctx, `SELECT s.mailbox_id,s.folder_id,s.original_folder_id,s.lease_until,s.next_attempt_at`+
		activeSnoozes+` AND s.message_id=? AND s.user_id=?`, id, userID).Scan(&mailboxID, &folderID, &original, &lease, &next)
	if errors.Is(err, sql.ErrNoRows) {
		if !cutoff.IsZero() {
			// Drop an obsolete candidate only while it is still due. Keep
			// reminders paused by a disabled mailbox or domain.
			_, err = tx.ExecContext(ctx, `DELETE FROM message_snoozes AS s WHERE message_id=? AND user_id=?
			 AND next_attempt_at<=? AND lease_until<=? AND NOT EXISTS (
			  SELECT 1 FROM messages m JOIN mailboxes mb ON mb.id=m.mailbox_id
			  WHERE m.id=s.message_id AND m.mailbox_id=s.mailbox_id AND mb.user_id=s.user_id
			    AND m.folder_id=s.folder_id AND (s.folder_uid=0 OR m.imap_uid=s.folder_uid))`,
				id, userID, queueTimestamp(cutoff), queueTimestamp(cutoff))
			if err != nil {
				return "", err
			}
			if err := tx.Commit(); err != nil {
				return "", err
			}
			return "", sql.ErrNoRows
		}
		// An in-flight first move isn't active yet. Don't acknowledge
		// cancellation if it can still finish and activate the reminder.
		err = tx.QueryRowContext(ctx, `SELECT COALESCE(s.lease_until,'') FROM messages m
		 JOIN mailboxes mb ON m.mailbox_id=mb.id JOIN domains d ON d.id=mb.domain_id
		 LEFT JOIN message_snoozes s ON s.message_id=m.id AND s.user_id=mb.user_id
		 WHERE m.id=? AND mb.user_id=? AND `+snoozeLocalScope, id, userID).Scan(&lease)
		if err == nil && lease > queueTimestamp(a.now()) {
			return "", errSnoozeBusy
		}
		return "", err
	}
	if err != nil {
		return "", err
	}
	now := a.now()
	if lease > queueTimestamp(now) || (!cutoff.IsZero() && next > queueTimestamp(cutoff)) {
		return "", errSnoozeBusy
	}
	lease = queueTimestamp(now.Add(snoozeLease))
	if _, err = tx.ExecContext(ctx, `UPDATE message_snoozes SET lease_until=? WHERE message_id=?`, lease, id); err != nil {
		return "", err
	}
	if err := tx.Commit(); err != nil {
		return "", err
	}
	// Resolve after claiming so an unavailable destination gets the same
	// retry treatment as a failed Maildir move.
	target, err := a.snoozeRestoreTarget(ctx, mailboxID, folderID, original)
	if err == nil {
		err = a.moveSnoozedMessage(ctx, userID, id, mailboxID, folderID, target)
	}
	cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	if err != nil {
		// Back off failed worker moves so inaccessible files cannot starve
		// subsequent reminders. A manual attempt must not postpone delivery.
		if !cutoff.IsZero() {
			next = queueTimestamp(a.now().Add(time.Minute))
		}
		_, releaseErr := a.db.ExecContext(cleanup, `UPDATE message_snoozes SET lease_until='',next_attempt_at=MAX(wake_at,?)
		 WHERE message_id=? AND user_id=? AND lease_until=?`, next, id, userID, lease)
		return "", errors.Join(err, releaseErr)
	}
	// If deletion fails, the new folder/UID still invalidates this row.
	if _, err := a.db.ExecContext(cleanup, `DELETE FROM message_snoozes WHERE message_id=? AND user_id=? AND lease_until=?`, id, userID, lease); err != nil {
		a.log.Warn("failed to retire snooze", "message", id, "error", err)
	}
	return mailboxID, nil
}

func (a *App) snoozeRestoreTarget(ctx context.Context, mailboxID, current, original string) (string, error) {
	rows, err := a.db.QueryContext(ctx, `SELECT id,name,role FROM folders f WHERE mailbox_id=? AND id<>?
 AND (id=? OR lower(name)='inbox')
 AND NOT EXISTS (SELECT 1 FROM external_imap_folder_states fs WHERE fs.local_folder_id=f.id)
 ORDER BY (id=?) DESC, id`, mailboxID, current, original, original)
	if err != nil {
		return "", err
	}
	defer rows.Close()
	for rows.Next() {
		var id, name, role string
		if err := rows.Scan(&id, &name, &role); err != nil {
			return "", err
		}
		if snoozeSourceAllowed(name, role) {
			return id, nil
		}
	}
	if err := rows.Err(); err != nil {
		return "", err
	}
	return "", errSnoozeFolder
}
