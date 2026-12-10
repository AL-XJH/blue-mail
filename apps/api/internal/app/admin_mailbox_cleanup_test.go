package app

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// 管理端更新邮箱是部分更新：只传 displayName 不能把 status/quota 写回默认值。
func TestAdminUpdateMailboxKeepsOmittedFields(t *testing.T) {
	a := newTestApp(t)
	ts := httptest.NewServer(a.Router())
	defer ts.Close()
	admin := &testClient{t: t, server: ts}
	if code := admin.do("POST", "/api/auth/login", map[string]string{"email": "admin@blue-mail.local", "password": "ChangeMe123!"}, nil); code != http.StatusOK {
		t.Fatalf("login code=%d", code)
	}
	_, mailbox := defaultAdminUserAndMailbox(t, a)
	if _, err := a.db.Exec(`UPDATE mailboxes SET quota_mb=2048 WHERE id=?`, mailbox.ID); err != nil {
		t.Fatal(err)
	}
	var updated Mailbox
	if code := admin.do("POST", "/api/admin/mailboxes/"+mailbox.ID, map[string]any{"displayName": "改过的名字"}, &updated); code != http.StatusOK {
		t.Fatalf("update code=%d", code)
	}
	if updated.DisplayName != "改过的名字" {
		t.Fatalf("displayName=%q", updated.DisplayName)
	}
	if updated.QuotaMB != 2048 {
		t.Fatalf("quotaMb=%d, want 2048 preserved (partial update)", updated.QuotaMB)
	}
	if updated.Status != mailbox.Status {
		t.Fatalf("status=%q, want %q preserved", updated.Status, mailbox.Status)
	}
	// 显式空显示名仍然是 400，不能静默清空。
	if code := admin.do("POST", "/api/admin/mailboxes/"+mailbox.ID, map[string]any{"displayName": " "}, nil); code != http.StatusBadRequest {
		t.Fatalf("empty displayName code=%d, want 400", code)
	}
}

// 编辑邮箱配额填 0 以前被 `> 0` 判断吞掉：接口 200、库里仍是旧值，界面却
// 显示已保存。0 在本项目里表示「不限」（配额校验与 Dovecot 的 0M 同一口径）。
func TestAdminUpdateMailboxQuotaZeroMeansUnlimited(t *testing.T) {
	a := newTestApp(t)
	ts := httptest.NewServer(a.Router())
	defer ts.Close()
	admin := &testClient{t: t, server: ts}
	if code := admin.do("POST", "/api/auth/login", map[string]string{"email": "admin@blue-mail.local", "password": "ChangeMe123!"}, nil); code != http.StatusOK {
		t.Fatalf("login code=%d", code)
	}
	_, mailbox := defaultAdminUserAndMailbox(t, a)
	if _, err := a.db.Exec(`UPDATE mailboxes SET quota_mb=2048 WHERE id=?`, mailbox.ID); err != nil {
		t.Fatal(err)
	}
	var updated Mailbox
	if code := admin.do("POST", "/api/admin/mailboxes/"+mailbox.ID, map[string]any{"quotaMb": 0}, &updated); code != http.StatusOK {
		t.Fatalf("quota 0 update code=%d", code)
	}
	if updated.QuotaMB != 0 {
		t.Fatalf("quotaMb=%d, want 0 (unlimited)", updated.QuotaMB)
	}
	var stored int
	if err := a.db.QueryRow(`SELECT quota_mb FROM mailboxes WHERE id=?`, mailbox.ID).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	if stored != 0 {
		t.Fatalf("stored quota_mb=%d, want 0", stored)
	}
	// 负数不是「不限」，写库前就拒绝，库里保持 0。
	if code := admin.do("POST", "/api/admin/mailboxes/"+mailbox.ID, map[string]any{"quotaMb": -5}, nil); code != http.StatusBadRequest {
		t.Fatalf("negative quota code=%d, want 400", code)
	}
	if err := a.db.QueryRow(`SELECT quota_mb FROM mailboxes WHERE id=?`, mailbox.ID).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	if stored != 0 {
		t.Fatalf("negative quota changed stored value to %d", stored)
	}
}

// 删邮箱要连带清掉挂在 mailbox_id 上的签名/规则/拦截/白名单行：这些表的
// mailbox_id 没有外键，留着会让用户继续「管理」指向已删邮箱的条目。
func TestDeleteMailboxRemovesOwnedSettingsRows(t *testing.T) {
	a := newTestApp(t)
	owner, mailbox := defaultAdminUserAndMailbox(t, a)
	ctx := context.Background()
	now := a.now().UTC().Format(time.RFC3339Nano)
	stmts := []string{
		`INSERT INTO mail_signatures(id,user_id,mailbox_id,name,content,is_default,created_at,updated_at) VALUES('sig1',?,?,'s','c',0,?,?)`,
		`INSERT INTO mail_rules(id,user_id,mailbox_id,name,match_mode,conditions_json,actions_json,from_contains,subject_contains,action,apply_to_existing,stop_processing,enabled,created_at,updated_at) VALUES('rule1',?,?,'r','all','[]','[]','','','archive',0,0,1,?,?)`,
		`INSERT INTO blocked_senders(id,user_id,mailbox_id,email,reason,created_at,updated_at) VALUES('blk1',?,?,'bad@example.test','',?,?)`,
		`INSERT INTO allowed_senders(id,user_id,mailbox_id,email,reason,created_at,updated_at) VALUES('alw1',?,?,'good@example.test','',?,?)`,
	}
	for _, stmt := range stmts {
		if _, err := a.db.Exec(stmt, owner.ID, mailbox.ID, now, now); err != nil {
			t.Fatalf("%v: %s", err, stmt)
		}
	}
	// 待重试表没有外键，删邮箱时要显式清掉该账号的行。
	account := insertExternalIMAPPendingTestAccount(t, a, "ximap_mailbox_delete", owner.ID, mailbox.ID)
	seedExternalIMAPPendingRow(t, a, account.ID, 7, 3, a.now().UTC().Add(-time.Minute))
	if err := a.deleteMailboxWithFiles(ctx, mailbox.ID, ""); err != nil {
		t.Fatal(err)
	}
	var pending int
	if err := a.db.QueryRow(`SELECT COUNT(*) FROM external_imap_pending_fetches WHERE account_id=?`, account.ID).Scan(&pending); err != nil {
		t.Fatal(err)
	}
	if pending != 0 {
		t.Fatalf("%d pending fetch rows left after mailbox deletion", pending)
	}
	for _, table := range []string{"mail_signatures", "mail_rules", "blocked_senders", "allowed_senders"} {
		var n int
		if err := a.db.QueryRow(`SELECT COUNT(*) FROM `+table+` WHERE mailbox_id=?`, mailbox.ID).Scan(&n); err != nil {
			t.Fatal(err)
		}
		if n != 0 {
			t.Fatalf("%s still has %d rows for the deleted mailbox", table, n)
		}
	}
}

// 删用户要清掉 system_settings 里的用户偏好/转发验证键与头像文件。
func TestPurgeUserRemovesPreferencesAndAvatar(t *testing.T) {
	a := newTestApp(t)
	user, mailbox := defaultAdminUserAndMailbox(t, a)
	ctx := context.Background()
	now := a.now().UTC().Format(time.RFC3339Nano)
	keyColumn := keyColumnSQL(databaseDriverSQLite)
	for _, key := range []string{
		"userPreference:" + user.ID + ":showRemoteImages",
		forwardAddressSettingPrefix + user.ID + ":abc",
	} {
		if _, err := a.db.Exec(`INSERT INTO system_settings(`+keyColumn+`,value,updated_at) VALUES(?,?,?)`, key, "1", now); err != nil {
			t.Fatal(err)
		}
	}
	avatar := a.avatarPath(user.ID)
	if avatar == "" {
		t.Fatal("avatar path empty")
	}
	account := insertExternalIMAPPendingTestAccount(t, a, "ximap_user_purge", user.ID, mailbox.ID)
	seedExternalIMAPPendingRow(t, a, account.ID, 7, 4, a.now().UTC().Add(-time.Minute))
	if err := os.MkdirAll(filepath.Dir(avatar), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(avatar, []byte("png"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := a.purgeUserMailData(ctx, user.ID); err != nil {
		t.Fatal(err)
	}
	var leftover int
	if err := a.db.QueryRow(`SELECT COUNT(*) FROM system_settings WHERE `+keyColumn+` LIKE ? OR `+keyColumn+` LIKE ?`,
		"userPreference:"+user.ID+":%", forwardAddressSettingPrefix+user.ID+":%").Scan(&leftover); err != nil {
		t.Fatal(err)
	}
	if leftover != 0 {
		t.Fatalf("%d user preference rows left after purge", leftover)
	}
	var pending int
	if err := a.db.QueryRow(`SELECT COUNT(*) FROM external_imap_pending_fetches WHERE account_id=?`, account.ID).Scan(&pending); err != nil {
		t.Fatal(err)
	}
	if pending != 0 {
		t.Fatalf("%d pending fetch rows left after user purge", pending)
	}
	if _, err := os.Stat(avatar); !os.IsNotExist(err) {
		t.Fatalf("avatar file still present: %v", err)
	}
}
