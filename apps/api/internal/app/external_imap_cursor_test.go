package app

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"log/slog"
	"strings"
	"testing"
	"time"
)

// 单账号同步有 2 分钟预算，扫到一半预算用尽是正常路径（界面显示「同步时间用尽，
// 剩余邮件下一轮继续」）。游标如果跟着过期的 ctx 写库，本轮已推进的进度会被整段
// 丢掉，下一轮又从旧位置重扫——表现为同步「一直在跑但不前进」。
func TestExternalIMAPFolderCursorSurvivesSyncDeadline(t *testing.T) {
	a := newTestApp(t)
	_, mb := defaultAdminUserAndMailbox(t, a)
	ctx := context.Background()
	now := a.now().UTC().Format(time.RFC3339Nano)
	accountID := "ximap_cursor_deadline"
	if _, err := a.db.ExecContext(ctx, `INSERT INTO external_imap_accounts(id,user_id,mailbox_id,name,host,port,tls_mode,username,password_ciphertext,storage_mode,sync_read_state,enabled,last_status,created_at,updated_at)
		VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`, accountID, mb.UserID, mb.ID, "cursor deadline", "imap.example.test", 993, externalIMAPTLS, "remote@example.test", "ciphertext", externalIMAPStorageLocal, 1, 1, "idle", now, now); err != nil {
		t.Fatal(err)
	}

	expired, cancel := context.WithCancel(context.Background())
	cancel()
	a.saveExternalIMAPFolderState(expired, accountID, "INBOX", "", 7, 123, now)

	var lastUID, uidValidity int
	if err := a.db.QueryRowContext(ctx, `SELECT last_uid,uid_validity FROM external_imap_folder_states WHERE account_id=? AND remote_folder=?`, accountID, "INBOX").Scan(&lastUID, &uidValidity); err != nil {
		t.Fatalf("cursor was not persisted after the sync budget expired: %v", err)
	}
	if lastUID != 123 || uidValidity != 7 {
		t.Fatalf("persisted cursor last_uid=%d uid_validity=%d, want 123/7", lastUID, uidValidity)
	}
}

func TestExternalIMAPFolderCursorWriteFailureIsLogged(t *testing.T) {
	a := newTestApp(t)
	var logs bytes.Buffer
	a.log = slog.New(slog.NewTextHandler(&logs, nil))
	now := a.now().UTC().Format(time.RFC3339Nano)
	// 账号不存在 → 外键拒绝写入，走的就是「游标没落库」这条分支。
	a.saveExternalIMAPFolderState(context.Background(), "ximap_missing_account", "INBOX", "", 7, 5, now)
	if !strings.Contains(logs.String(), "failed to persist external imap folder cursor") {
		t.Fatalf("cursor write failure was silent, logs=%q", logs.String())
	}
	var count int
	err := a.db.QueryRow(`SELECT COUNT(*) FROM external_imap_folder_states WHERE account_id=?`, "ximap_missing_account").Scan(&count)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		t.Fatal(err)
	}
	if count != 0 {
		t.Fatalf("unexpected cursor row for a missing account: %d", count)
	}
}

func TestExternalIMAPLateSyncCannotReplaceCursor(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	user, mb := defaultAdminUserAndMailbox(t, a)
	for _, tc := range []struct {
		name, change  string
		validity, uid uint32
	}{
		{"new generation", "UPDATE external_imap_folder_states SET uid_validity=8,last_uid=2,rescan_uid_validity=8 WHERE account_id=?", 8, 2},
		{"orphan reset", "UPDATE external_imap_folder_states SET last_uid=0 WHERE account_id=?", 7, 0},
		{"removed folder", "DELETE FROM external_imap_folder_states WHERE account_id=?", 0, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			id, _, _ := seedExternalReadSyncAccount(t, a, mb.ID, user.ID, true, nil)
			account, err := a.externalIMAPAccountByID(t.Context(), id)
			if err != nil {
				t.Fatal(err)
			}
			client := &externalIMAPFlagChangeClient{duringSearch: func() {
				if _, err := a.db.Exec(tc.change, id); err != nil {
					t.Fatal(err)
				}
			}}
			_, _, _, err = a.syncExternalIMAPFolder(t.Context(), account, client, externalIMAPRemoteFolder{Name: "INBOX", UIDValidity: 7})
			state, loadErr := a.loadExternalIMAPFolderState(t.Context(), id, "INBOX")
			if err == nil || loadErr != nil || state.UIDValidity != tc.validity || state.LastUID != tc.uid || (tc.validity == 8 && state.RescanUIDValidity != 8) {
				t.Fatalf("late sync err=%v cursor=%+v loadErr=%v", err, state, loadErr)
			}
		})
	}
}

type externalIMAPFailedRescanClient struct{ externalIMAPSyncTestClient }

func (*externalIMAPFailedRescanClient) FetchNew(context.Context, string, uint32, int) ([]externalIMAPRemoteMessage, error) {
	return nil, errors.New("fetch interrupted")
}

func TestExternalIMAPGenerationResetSurvivesInterruptedRescan(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	user, mb := defaultAdminUserAndMailbox(t, a)
	id, _, _ := seedExternalReadSyncAccount(t, a, mb.ID, user.ID, true, []uint32{41})
	account, err := a.externalIMAPAccountByID(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	folder := externalIMAPRemoteFolder{Name: "INBOX", UIDValidity: 8}
	_, _, _, err = a.syncExternalIMAPFolder(t.Context(), account, &externalIMAPFailedRescanClient{}, folder)
	state, loadErr := a.loadExternalIMAPFolderState(t.Context(), id, "INBOX")
	if err == nil || loadErr != nil || state.LastUID != 0 || state.UIDValidity != 8 || state.RescanUIDValidity != 8 {
		t.Fatalf("interrupted rescan err=%v cursor=%+v loadErr=%v", err, state, loadErr)
	}
	var count int
	if err := a.db.QueryRow("SELECT COUNT(*) FROM external_imap_messages WHERE account_id=?", id).Scan(&count); err != nil || count != 0 {
		t.Fatalf("stale mappings=%d err=%v", count, err)
	}
	client := &externalIMAPSyncTestClient{items: uidValidityRescanItems("after-interruption", 1, 8, 1)}
	if n, _, _, err := a.syncExternalIMAPFolder(t.Context(), account, client, folder); err != nil || n != 1 {
		t.Fatalf("resumed imports=%d err=%v", n, err)
	}
	state, err = a.loadExternalIMAPFolderState(t.Context(), id, "INBOX")
	if err != nil || state.LastUID != 1 || state.UIDValidity != 8 || state.RescanUIDValidity != 0 {
		t.Fatalf("resumed cursor=%+v err=%v", state, err)
	}
}
