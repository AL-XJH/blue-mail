package app

import (
	"context"
	"testing"
	"time"
)

// 每个外部账号每个文件夹每轮同步都插一行 external_imap_sync_runs（5 分钟一轮
// ≈ 288 行/天），而唯一的读路径只取最近 20 条；没有裁剪时这张表会无限增长。
func TestExternalIMAPSyncRunsArePruned(t *testing.T) {
	a := newTestApp(t)
	_, mailbox := defaultAdminUserAndMailbox(t, a)
	ctx := context.Background()
	accountID := "ximap_sync_run_retention"
	now := a.now().UTC()
	nowValue := now.Format(time.RFC3339Nano)

	if _, err := a.db.ExecContext(ctx, `INSERT INTO external_imap_accounts(id,user_id,mailbox_id,name,host,port,tls_mode,username,password_ciphertext,storage_mode,sync_read_state,enabled,last_status,created_at,updated_at)
		VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`, accountID, mailbox.UserID, mailbox.ID, "sync run retention", "imap.example.test", 993, externalIMAPTLS, "remote@example.test", "ciphertext", externalIMAPStorageLocal, 1, 1, "idle", nowValue, nowValue); err != nil {
		t.Fatal(err)
	}
	stale := now.Add(-externalIMAPSyncRunRetention - time.Hour).Format(time.RFC3339Nano)
	recent := now.Add(-time.Hour).Format(time.RFC3339Nano)
	for id, started := range map[string]string{"xsr_old": stale, "xsr_recent": recent} {
		if _, err := a.db.ExecContext(ctx, `INSERT INTO external_imap_sync_runs(id,account_id,folder,status,started_at) VALUES(?,?,?,?,?)`,
			id, accountID, "INBOX", "ok", started); err != nil {
			t.Fatal(err)
		}
	}

	a.cleanupExpiredRows(t.Context())

	var kept int
	if err := a.db.QueryRow(`SELECT COUNT(*) FROM external_imap_sync_runs WHERE id=?`, "xsr_old").Scan(&kept); err != nil {
		t.Fatal(err)
	}
	if kept != 0 {
		t.Fatalf("stale sync run was not pruned")
	}
	if err := a.db.QueryRow(`SELECT COUNT(*) FROM external_imap_sync_runs WHERE id=?`, "xsr_recent").Scan(&kept); err != nil {
		t.Fatal(err)
	}
	if kept != 1 {
		t.Fatalf("recent sync run was pruned too eagerly")
	}
}

// 待重试表正常只有几行短命记录；文件夹被隐藏/账号停用后不再同步，孤儿行
// 要靠清理任务回收，否则会跟着库永久增长。
func TestExternalIMAPPendingFetchesArePruned(t *testing.T) {
	a := newTestApp(t)
	ctx := context.Background()
	now := a.now().UTC()
	for _, row := range []struct {
		uid     uint32
		updated time.Time
	}{
		{uid: 1, updated: now.Add(-externalIMAPPendingRetention - time.Hour)},
		{uid: 2, updated: now.Add(-time.Hour)},
	} {
		if _, err := a.db.ExecContext(ctx, `INSERT INTO external_imap_pending_fetches
			(account_id,remote_folder,uid_validity,uid,attempts,last_error,next_attempt_at,created_at,updated_at)
			VALUES(?,?,?,?,?,?,?,?,?)`, "ximap_pending_retention", "INBOX", 7, row.uid, 1, "err",
			row.updated.Format(time.RFC3339Nano), row.updated.Format(time.RFC3339Nano), row.updated.Format(time.RFC3339Nano)); err != nil {
			t.Fatal(err)
		}
	}
	a.cleanupExpiredRows(t.Context())
	var kept int
	if err := a.db.QueryRow(`SELECT COUNT(*) FROM external_imap_pending_fetches WHERE uid=?`, 1).Scan(&kept); err != nil {
		t.Fatal(err)
	}
	if kept != 0 {
		t.Fatalf("stale pending fetch was not pruned")
	}
	if err := a.db.QueryRow(`SELECT COUNT(*) FROM external_imap_pending_fetches WHERE uid=?`, 2).Scan(&kept); err != nil {
		t.Fatal(err)
	}
	if kept != 1 {
		t.Fatalf("recent pending fetch was pruned too eagerly")
	}
}
