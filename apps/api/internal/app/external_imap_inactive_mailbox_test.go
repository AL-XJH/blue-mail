package app

import (
	"context"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
)

// 外部镜像的正文、附件和 eml 都属于邮箱内容。管理员停用邮箱（或域名）后，
// 本地邮件读取已经拒绝，但外部账号读路径以前只查 account.enabled，
// 用户仍能从外部视图继续读取已导入的正文与附件；同步 worker 也会继续
// 用停用邮箱的凭据去第三方拉信。两个入口都必须跟本地读取保持同一口径。
func TestExternalIMAPReadRequiresActiveMailbox(t *testing.T) {
	dir := newTestDir(t)
	a := newTestAppWithConfig(t, Config{
		Addr:                          ":0",
		DBPath:                        filepath.Join(dir, "blue-mail.db"),
		DataDir:                       filepath.Join(dir, "data"),
		CookieName:                    "blue_mail_test",
		SessionTTLHours:               24,
		AdminEmail:                    "admin@blue-mail.local",
		AdminPassword:                 "ChangeMe123!",
		PublicHostname:                "mail.example.test",
		PublicBaseURL:                 "http://localhost:5173",
		AllowInsecureHTTP:             true,
		ExternalIMAPEnabled:           true,
		ExternalIMAPSecretKey:         "test-secret",
		ExternalIMAPAllowPrivateHosts: true,
	})
	user, mailbox := defaultAdminUserAndMailbox(t, a)
	now := a.now().UTC().Format(time.RFC3339Nano)
	accountID := "ximap_inactive_mailbox"
	if _, err := a.db.Exec(`INSERT INTO external_imap_accounts(id,user_id,mailbox_id,name,host,port,tls_mode,username,password_ciphertext,storage_mode,sync_read_state,enabled,last_status,created_at,updated_at)
		VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`, accountID, user.ID, mailbox.ID, "Gmail", "imap.example.test", 993, externalIMAPTLS, "remote@example.test", "ciphertext", externalIMAPStorageLocal, 0, 1, "idle", now, now); err != nil {
		t.Fatal(err)
	}
	request := func() *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, "/api/mail/external-accounts/"+accountID+"/messages/m1", nil)
		routeCtx := chi.NewRouteContext()
		routeCtx.URLParams.Add("id", accountID)
		ctx := context.WithValue(req.Context(), chi.RouteCtxKey, routeCtx)
		ctx = context.WithValue(ctx, userContextKey, user)
		rec := httptest.NewRecorder()
		if _, ok := a.externalIMAPAccountForMailRequest(rec, req.WithContext(ctx)); !ok {
			t.Fatalf("active mailbox was rejected, status=%d", rec.Code)
		}
		return rec
	}
	request()

	if _, err := a.db.Exec(`UPDATE mailboxes SET status='disabled' WHERE id=?`, mailbox.ID); err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodGet, "/api/mail/external-accounts/"+accountID+"/messages/m1", nil)
	routeCtx := chi.NewRouteContext()
	routeCtx.URLParams.Add("id", accountID)
	ctx := context.WithValue(req.Context(), chi.RouteCtxKey, routeCtx)
	ctx = context.WithValue(ctx, userContextKey, user)
	rec := httptest.NewRecorder()
	if _, ok := a.externalIMAPAccountForMailRequest(rec, req.WithContext(ctx)); ok {
		t.Fatal("disabled mailbox still served external message")
	}
	if rec.Code != http.StatusNotFound {
		t.Fatalf("status=%d, want %d", rec.Code, http.StatusNotFound)
	}

	if _, err := a.db.Exec(`UPDATE mailboxes SET status='active' WHERE id=?`, mailbox.ID); err != nil {
		t.Fatal(err)
	}
	request()
}

func TestDueExternalIMAPSkipsInactiveMailboxOrDomain(t *testing.T) {
	dir := newTestDir(t)
	a := newTestAppWithConfig(t, Config{
		Addr:                          ":0",
		DBPath:                        filepath.Join(dir, "blue-mail.db"),
		DataDir:                       filepath.Join(dir, "data"),
		CookieName:                    "blue_mail_test",
		SessionTTLHours:               24,
		AdminEmail:                    "admin@blue-mail.local",
		AdminPassword:                 "ChangeMe123!",
		PublicHostname:                "mail.example.test",
		PublicBaseURL:                 "http://localhost:5173",
		AllowInsecureHTTP:             true,
		ExternalIMAPEnabled:           true,
		ExternalIMAPSecretKey:         "test-secret",
		ExternalIMAPAllowPrivateHosts: true,
	})
	user, mailbox := defaultAdminUserAndMailbox(t, a)
	now := a.now().UTC().Format(time.RFC3339Nano)
	accountID := "ximap_due_inactive"
	if _, err := a.db.Exec(`INSERT INTO external_imap_accounts(id,user_id,mailbox_id,name,host,port,tls_mode,username,password_ciphertext,storage_mode,sync_read_state,enabled,last_status,created_at,updated_at)
		VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`, accountID, user.ID, mailbox.ID, "Gmail", "imap.example.test", 993, externalIMAPTLS, "remote@example.test", "ciphertext", externalIMAPStorageLocal, 0, 1, "idle", now, now); err != nil {
		t.Fatal(err)
	}
	due := func() bool {
		t.Helper()
		ids, err := a.dueExternalIMAPAccountIDs(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		for _, id := range ids {
			if id == accountID {
				return true
			}
		}
		return false
	}
	if !due() {
		t.Fatal("active mailbox account was not due")
	}
	if _, err := a.db.Exec(`UPDATE mailboxes SET status='disabled' WHERE id=?`, mailbox.ID); err != nil {
		t.Fatal(err)
	}
	if due() {
		t.Fatal("sync still scheduled for disabled mailbox")
	}
	if _, err := a.db.Exec(`UPDATE mailboxes SET status='active' WHERE id=?`, mailbox.ID); err != nil {
		t.Fatal(err)
	}
	if !due() {
		t.Fatal("re-enabled mailbox account was not due")
	}
	if _, err := a.db.Exec(`UPDATE domains SET status='disabled' WHERE id=?`, mailbox.DomainID); err != nil {
		t.Fatal(err)
	}
	if due() {
		t.Fatal("sync still scheduled for disabled domain")
	}
}
