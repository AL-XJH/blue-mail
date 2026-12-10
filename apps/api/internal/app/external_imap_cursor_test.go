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
