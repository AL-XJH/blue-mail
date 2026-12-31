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
			lease_until TEXT NOT NULL DEFAULT '',
			version TEXT NOT NULL DEFAULT ''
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
	// Each schedule has its own version, even after cancellation and
	// recreation at the same deadline. Preserve legacy UIDs and retry state.
	var hasVersion bool
	if err := tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM pragma_table_info('message_snoozes') WHERE name='version')").Scan(&hasVersion); err != nil {
		return err
	}
	if !hasVersion {
		if _, err := tx.ExecContext(ctx, "ALTER TABLE message_snoozes ADD COLUMN version TEXT NOT NULL DEFAULT ''"); err != nil {
			return err
		}
	}
	if _, err := tx.ExecContext(ctx, "UPDATE message_snoozes SET version=lower(hex(randomblob(16))) WHERE version=''"); err != nil {
		return err
	}
	return tx.Commit()
}

type snoozeInfo struct {
	Version          string `json:"version"`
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

// UID zero remains a wildcard for legacy moves committed before their UID
// was saved. A new reservation must never match a separate manual move.
const pendingSnoozeUID int64 = -1

// Never adopt a pre-existing custom folder, which could be shared with
// someone else. A user rename leaves existing reminders tied to their ID.
func (a *App) snoozeFolder(ctx context.Context, tx *sql.Tx, s *snoozeInfo) error {
	const legacyName = "Snoozed (Blue Mail)"
	var availableName string
	for _, name := range []string{"Snoozed", "Snoozed (" + ProductName + ")", legacyName} {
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
		// Reuse a legacy system folder by ID without renaming its IMAP path.
		if availableName == "" && name != legacyName {
			availableName = name
		}
	}
	if availableName == "" {
		return errSnoozeFolder
	}
	validity, err := a.folderUIDValidity(ctx, tx)
	if err != nil {
		return err
	}
	s.FolderID, s.Folder = newID("snz"), availableName
	_, err = tx.ExecContext(ctx, `INSERT INTO folders(id,mailbox_id,name,role,sort_order,uid_validity,created_at)
		 SELECT ?,?,?,'snoozed',MAX(?,COALESCE(MAX(sort_order),0))+1,?,? FROM folders WHERE mailbox_id=?`,
		s.FolderID, s.MailboxID, s.Folder, customFolderDefaultSortOrderBase, validity, s.SnoozedAt, s.MailboxID)
	return err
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

func (a *App) snoozeMessage(ctx context.Context, userID, id string, until time.Time) (snoozeInfo, error) {
	return a.snoozeMessageIfVersion(ctx, userID, id, until, "")
}

func (a *App) snoozeMessageIfVersion(ctx context.Context, userID, id string, until time.Time, expected string) (s snoozeInfo, err error) {
	ctx, stop := context.WithTimeout(ctx, snoozeLease-5*time.Second)
	defer stop()
	tx, err := a.db.BeginTx(ctx, nil)
	if err != nil {
		return s, err
	}
	defer tx.Rollback()
	var role, lease string
	var existing bool
	var uid int64
	s.MessageID = id
	err = tx.QueryRowContext(ctx, `SELECT m.mailbox_id,f.id,f.name,f.role,m.imap_uid,
	 COALESCE(s.folder_id=f.id AND (s.folder_uid=0 OR s.folder_uid=m.imap_uid),0),COALESCE(s.lease_until,''),
	 COALESCE(s.original_folder_id,''),COALESCE(s.original_folder,''),COALESCE(s.snoozed_at,''),COALESCE(s.version,'')
	 FROM messages m JOIN mailboxes mb ON mb.id=m.mailbox_id JOIN domains d ON d.id=mb.domain_id
	 JOIN folders f ON f.id=m.folder_id AND f.mailbox_id=mb.id
	 LEFT JOIN message_snoozes s ON s.message_id=m.id AND s.user_id=mb.user_id
	 WHERE m.id=? AND mb.user_id=? AND `+snoozeLocalScope, id, userID).
		Scan(&s.MailboxID, &s.FolderID, &s.Folder, &role, &uid, &existing, &lease, &s.OriginalFolderID, &s.OriginalFolder, &s.SnoozedAt, &s.Version)
	if err != nil {
		return s, err
	}
	now := a.now()
	if !until.After(now) || until.UTC().Year() > 9999 {
		return s, errSnoozeTime
	}
	if lease > queueTimestamp(now) || (expected != "" && (!existing || expected != s.Version)) {
		return s, errSnoozeBusy
	}
	priorVersion := s.Version
	s.Version = newID("snv")
	s.Until = queueTimestamp(until)
	if existing {
		// Preserve the original destination and pin recovered legacy reminders to this UID.
		err = checkSnoozeWrite(tx.ExecContext(ctx, `UPDATE message_snoozes SET wake_at=?,next_attempt_at=?,lease_until='',folder_uid=?,version=? WHERE message_id=? AND version=?`, s.Until, s.Until, uid, s.Version, id, priorVersion))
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
	// Reserve the destination before waiting for the mail lock. The move
	// transaction records the assigned UID and releases the lease together.
	lease = queueTimestamp(now.Add(snoozeLease))
	_, err = tx.ExecContext(ctx, `INSERT OR REPLACE INTO message_snoozes
	 (message_id,user_id,mailbox_id,original_folder_id,original_folder,folder_id,snoozed_at,wake_at,next_attempt_at,lease_until,folder_uid,version)
	 VALUES(?,?,?,?,?,?,?,?,?,?,?,?)`, id, userID, s.MailboxID, s.OriginalFolderID, s.OriginalFolder, s.FolderID, s.SnoozedAt, s.Until, s.Until, lease, pendingSnoozeUID, s.Version)
	if err != nil {
		return s, err
	}
	if err := tx.Commit(); err != nil {
		return s, err
	}
	claim := snoozeMove{userID: userID, lease: lease, sourceUID: uid, version: s.Version}
	err = a.moveSnoozedMessage(ctx, id, s.MailboxID, s.OriginalFolderID, s.FolderID, claim)
	if err == nil {
		return s, nil
	}
	cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	_, dropErr := a.db.ExecContext(cleanup, `DELETE FROM message_snoozes WHERE message_id=? AND user_id=? AND lease_until=? AND folder_uid=? AND version=?`, id, userID, lease, pendingSnoozeUID, s.Version)
	return s, errors.Join(err, dropErr)
}

func checkSnoozeWrite(result sql.Result, err error) error {
	if err != nil {
		return err
	}
	if n, err := result.RowsAffected(); err != nil {
		return err
	} else if n != 1 {
		return errSnoozeBusy
	}
	return nil
}

type snoozeMove struct {
	userID, lease, version string
	sourceUID              int64
	restore, notify        bool
}

// The mail lock may have blocked behind a move out and back. Recheck the
// original membership and reservation in the transaction assigning the UID.
func (claim snoozeMove) finish(ctx context.Context, tx *sql.Tx, id string, state maildirMessageState, target string, newUID int64, now time.Time) error {
	// A wall-clock lease can also expire before the monotonic timeout.
	if state.IMAPUID != claim.sourceUID || claim.lease <= queueTimestamp(now) {
		return errSnoozeBusy
	}
	const where = ` WHERE message_id=? AND user_id=? AND lease_until=? AND version=? AND mailbox_id=? AND folder_id=?
 AND EXISTS (SELECT 1 FROM users u WHERE u.id=message_snoozes.user_id AND u.disabled=0)
 AND NOT EXISTS (SELECT 1 FROM external_imap_folder_states fs WHERE fs.local_folder_id=?)`
	var result sql.Result
	var err error
	if claim.restore {
		result, err = tx.ExecContext(ctx, `DELETE FROM message_snoozes`+where+` AND (folder_uid=0 OR folder_uid=?)`,
			id, claim.userID, claim.lease, claim.version, state.MailboxID, state.FolderID, state.FolderID, claim.sourceUID)
	} else {
		result, err = tx.ExecContext(ctx, `UPDATE message_snoozes SET folder_uid=?,lease_until=''`+where+` AND folder_uid=? AND original_folder_id=?`,
			newUID, id, claim.userID, claim.lease, claim.version, state.MailboxID, target, state.FolderID, pendingSnoozeUID, state.FolderID)
	}
	if err := checkSnoozeWrite(result, err); err != nil {
		return err
	}
	// The unread notification is the reminder. Losing the claim before the
	// insert commits would leave the worker with nothing to retry.
	if claim.notify {
		result, err := tx.ExecContext(ctx, `INSERT INTO user_notifications(id,user_id,type,title,body,data_json,created_at)
		 VALUES(?,?,'mail.snooze_due','稍后提醒','邮件已恢复，可继续处理。',json_object('messageId',?,'mailboxId',?),?)`,
			newID("ntf"), claim.userID, id, state.MailboxID, now.UTC().Format(time.RFC3339Nano))
		if err != nil {
			return err
		}
		if n, err := result.RowsAffected(); err != nil {
			return err
		} else if n != 1 {
			return errors.New("snooze notification was not recorded")
		}
	}
	return nil
}

func (a *App) moveSnoozedMessage(ctx context.Context, id, mailboxID, from, to string, claim snoozeMove) error {
	ctx = context.WithValue(ctx, userContextKey, &User{ID: claim.userID})
	msg := &MailMessage{ID: id, MailboxID: mailboxID, FolderID: from}
	// Workers scan serially. Bound only their lock wait, leaving the full
	// restore deadline for the filesystem and database once the lock is held.
	wait := ctx
	if claim.notify {
		var cancel context.CancelFunc
		wait, cancel = context.WithTimeoutCause(ctx, 250*time.Millisecond, errSnoozeBusy)
		defer cancel()
	}
	unlock, err := a.lockMaildirMessageContext(wait, id)
	if err != nil {
		return err
	}
	defer unlock()
	return a.moveMessageMaildirLocked(ctx, id, to, msg, maildirMoveScope{localMessage: true, localTarget: true, snooze: &claim})
}

const activeSnoozes = ` FROM message_snoozes s
 JOIN messages m ON m.id=s.message_id AND m.folder_id=s.folder_id AND m.mailbox_id=s.mailbox_id
 AND (s.folder_uid=0 OR s.folder_uid=m.imap_uid)
 JOIN mailboxes mb ON mb.id=s.mailbox_id AND mb.user_id=s.user_id
 JOIN domains d ON d.id=mb.domain_id
 JOIN folders f ON f.id=s.folder_id AND f.mailbox_id=mb.id
 WHERE ` + snoozeLocalScope

func scanSnoozeTarget(row *sql.Row) (string, error) {
	var id, name, role string
	if err := row.Scan(&id, &name, &role); err != nil {
		return "", err
	}
	if !snoozeSourceAllowed(name, role) {
		return "", sql.ErrNoRows
	}
	return id, nil
}

// A zero cutoff is an explicit unsnooze. Workers recheck the deadline when
// claiming each item so a queued candidate cannot override a reschedule.
func (a *App) restoreSnooze(ctx context.Context, userID, id string, cutoff time.Time) (string, error) {
	return a.restoreSnoozeIfVersion(ctx, userID, id, cutoff, "")
}

func (a *App) restoreSnoozeIfVersion(ctx context.Context, userID, id string, cutoff time.Time, expected string) (string, error) {
	ctx, stop := context.WithTimeout(ctx, snoozeLease-5*time.Second)
	defer stop()
	tx, err := a.db.BeginTx(ctx, nil)
	if err != nil {
		return "", err
	}
	defer tx.Rollback()
	var mailboxID, folderID, original, lease, next, version string
	var uid int64
	err = tx.QueryRowContext(ctx, `SELECT s.mailbox_id,s.folder_id,s.original_folder_id,s.lease_until,s.next_attempt_at,m.imap_uid,s.version`+
		activeSnoozes+` AND s.message_id=? AND s.user_id=?`, id, userID).Scan(&mailboxID, &folderID, &original, &lease, &next, &uid, &version)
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
		err = tx.QueryRowContext(ctx, `SELECT COALESCE(s.lease_until,''),COALESCE(s.folder_uid,0) FROM messages m
		 JOIN mailboxes mb ON m.mailbox_id=mb.id JOIN domains d ON d.id=mb.domain_id
		 LEFT JOIN message_snoozes s ON s.message_id=m.id AND s.user_id=mb.user_id
		 WHERE m.id=? AND mb.user_id=? AND `+snoozeLocalScope, id, userID).Scan(&lease, &uid)
		if err != nil {
			return "", err
		}
		if expected != "" || lease > queueTimestamp(a.now()) {
			return "", errSnoozeBusy
		}
		if uid != pendingSnoozeUID {
			return "", nil
		}
		// Invalidate the expired reservation before acknowledging cancellation,
		// even if the wall clock subsequently moves back.
		if err := checkSnoozeWrite(tx.ExecContext(ctx, "DELETE FROM message_snoozes WHERE message_id=? AND user_id=? AND folder_uid=? AND lease_until=?", id, userID, pendingSnoozeUID, lease)); err != nil {
			return "", err
		}
		return "", tx.Commit()
	}
	if err != nil {
		return "", err
	}
	now := a.now()
	if (expected != "" && version != expected) || lease > queueTimestamp(now) || (!cutoff.IsZero() && next > queueTimestamp(cutoff)) {
		return "", errSnoozeBusy
	}
	// A same-folder move returns success without completing the reminder.
	// Apply the same local destination checks before leasing either target.
	const destination = `SELECT f.id,f.name,f.role FROM folders f WHERE f.mailbox_id=? AND f.id<>?
	 AND NOT EXISTS (SELECT 1 FROM external_imap_folder_states fs WHERE fs.local_folder_id=f.id)`
	target, err := scanSnoozeTarget(tx.QueryRowContext(ctx, destination+` AND f.id=?`, mailboxID, folderID, original))
	if errors.Is(err, sql.ErrNoRows) {
		target, err = scanSnoozeTarget(tx.QueryRowContext(ctx, destination+` AND lower(f.name)='inbox'`, mailboxID, folderID))
	}
	if errors.Is(err, sql.ErrNoRows) {
		if !cutoff.IsZero() {
			if err := checkSnoozeWrite(tx.ExecContext(ctx, "UPDATE message_snoozes SET next_attempt_at=MAX(wake_at,?) WHERE message_id=? AND version=?", queueTimestamp(now.Add(time.Minute)), id, version)); err != nil {
				return "", err
			}
			if err := tx.Commit(); err != nil {
				return "", err
			}
		}
		return "", errSnoozeFolder
	}
	if err != nil {
		return "", err
	}
	lease = queueTimestamp(now.Add(snoozeLease))
	if err := checkSnoozeWrite(tx.ExecContext(ctx, "UPDATE message_snoozes SET lease_until=? WHERE message_id=? AND version=?", lease, id, version)); err != nil {
		return "", err
	}
	if err := tx.Commit(); err != nil {
		return "", err
	}
	claim := snoozeMove{userID: userID, lease: lease, sourceUID: uid, version: version, restore: true, notify: !cutoff.IsZero()}
	err = a.moveSnoozedMessage(ctx, id, mailboxID, folderID, target, claim)
	if err != nil {
		cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		// Keep the displayed deadline. Back off failed moves so a batch of
		// inaccessible files cannot starve subsequent reminders.
		// A manual retry must not shorten an existing worker backoff.
		nextAttempt := next
		if !cutoff.IsZero() {
			delay := time.Minute
			if errors.Is(err, errSnoozeBusy) {
				delay = snoozeScanInterval
			}
			nextAttempt = queueTimestamp(a.now().Add(delay))
		}
		_, releaseErr := a.db.ExecContext(cleanup, `UPDATE message_snoozes SET lease_until='',next_attempt_at=MAX(wake_at,?)
		 WHERE message_id=? AND user_id=? AND lease_until=? AND version=?`, nextAttempt, id, userID, lease, version)
		return "", errors.Join(err, releaseErr)
	}
	return mailboxID, nil
}
