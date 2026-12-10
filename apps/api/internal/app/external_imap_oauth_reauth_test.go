package app

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
)

// newExternalOAuthTestApp 起一个启用外部 IMAP 的测试实例；OAuth state 与
// token 都要真正走一遍 AES 加解密，所以 secret key 必须配置。
func newExternalOAuthTestApp(t *testing.T) *App {
	t.Helper()
	dir := newTestDir(t)
	return newTestAppWithConfig(t, Config{
		Addr:                            ":0",
		DBPath:                          filepath.Join(dir, "blue-mail.db"),
		DataDir:                         filepath.Join(dir, "data"),
		CookieName:                      "blue_mail_test",
		SessionTTLHours:                 24,
		AdminEmail:                      "admin@blue-mail.local",
		AdminPassword:                   "ChangeMe123!",
		PublicHostname:                  "mail.example.test",
		PublicBaseURL:                   "http://localhost:5173",
		AllowInsecureHTTP:               true,
		ExternalIMAPEnabled:             true,
		ExternalIMAPSecretKey:           "test-secret",
		ExternalIMAPAllowPrivateHosts:   true,
		ExternalIMAPOutlookClientID:     "client-id",
		ExternalIMAPOutlookClientSecret: "client-secret",
		ExternalIMAPGmailClientID:       "gmail-client-id",
		ExternalIMAPGmailClientSecret:   "gmail-client-secret",
	})
}

func insertExternalOAuthAccount(t *testing.T, a *App, id, userID, mailboxID, username, status, lastError string) {
	t.Helper()
	now := a.now().UTC().Format(timeRFC3339NanoValue)
	_, err := a.db.Exec(`INSERT INTO external_imap_accounts(id,user_id,mailbox_id,name,host,port,tls_mode,username,password_ciphertext,auth_mode,oauth_provider,oauth_email,oauth_access_token_ciphertext,oauth_refresh_token_ciphertext,oauth_expiry,storage_mode,sync_read_state,enabled,last_status,last_error,created_at,updated_at)
		VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		id, userID, mailboxID, "Gmail OAuth", "imap.gmail.com", 993, externalIMAPTLS, username, "",
		externalIMAPAuthOAuth2, externalIMAPOAuthGmail, username, "old-access", "old-refresh", "2026-01-01T00:00:00Z",
		externalIMAPStorageLocal, 1, 1, status, lastError, now, now)
	if err != nil {
		t.Fatal(err)
	}
}

// timeRFC3339NanoValue 只是避免测试文件再导入一遍 time 的别名。
const timeRFC3339NanoValue = "2006-01-02T15:04:05.999999999Z07:00"

func TestExternalIMAPOAuthStateCarriesAccountID(t *testing.T) {
	a := newExternalOAuthTestApp(t)
	state := externalIMAPOAuthState{
		UserID:    "usr_test",
		AccountID: "ximap_reauth",
		Provider:  externalIMAPOAuthGmail,
		Name:      "Gmail",
		Email:     "user@example.test",
		Nonce:     "nonce-test",
		ExpiresAt: 1234567890,
	}
	encoded, err := a.encryptExternalIMAPOAuthState(state)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(encoded, state.AccountID) {
		t.Fatalf("state is not encrypted: %q", encoded)
	}
	decoded, err := a.decryptExternalIMAPOAuthState(encoded)
	if err != nil {
		t.Fatal(err)
	}
	if decoded.AccountID != state.AccountID || decoded.UserID != state.UserID || decoded.Provider != state.Provider {
		t.Fatalf("decoded state=%+v", decoded)
	}
}

// 重新授权只换 token：用户名、绑定邮箱、文件夹游标和本地邮件都不该动。
func TestExternalIMAPOAuthReauthorizationUpdatesTokensInPlace(t *testing.T) {
	a := newExternalOAuthTestApp(t)
	user, mailbox := defaultAdminUserAndMailbox(t, a)
	accountID := "ximap_reauth_in_place"
	insertExternalOAuthAccount(t, a, accountID, user.ID, mailbox.ID, "user@example.test", "reauth", externalIMAPReauthMessage)
	now := a.now().UTC().Format("2006-01-02T15:04:05Z07:00")
	if _, err := a.db.Exec(`INSERT INTO external_imap_folder_states(account_id,remote_folder,local_folder_id,uid_validity,last_uid,last_sync_at,created_at,updated_at)
		VALUES(?,?,?,?,?,?,?,?)`, accountID, "INBOX", "fld_inbox", 7, 42, now, now, now); err != nil {
		t.Fatal(err)
	}

	if err := a.applyExternalIMAPOAuthTokens(t.Context(), user.ID, accountID, "new-access", "new-refresh", "2026-12-01T00:00:00Z"); err != nil {
		t.Fatal(err)
	}

	var username, oauthEmail, access, refresh, expiry, status, lastError, storageMode, mailboxID string
	if err := a.db.QueryRow(`SELECT username,oauth_email,oauth_access_token_ciphertext,oauth_refresh_token_ciphertext,oauth_expiry,last_status,last_error,storage_mode,mailbox_id FROM external_imap_accounts WHERE id=?`, accountID).
		Scan(&username, &oauthEmail, &access, &refresh, &expiry, &status, &lastError, &storageMode, &mailboxID); err != nil {
		t.Fatal(err)
	}
	if access != "new-access" || refresh != "new-refresh" || expiry != "2026-12-01T00:00:00Z" {
		t.Fatalf("tokens not replaced: access=%q refresh=%q expiry=%q", access, refresh, expiry)
	}
	if status != "ok" || lastError != "" {
		t.Fatalf("status=%q lastError=%q", status, lastError)
	}
	if username != "user@example.test" || oauthEmail != "user@example.test" || storageMode != externalIMAPStorageLocal || mailboxID != mailbox.ID {
		t.Fatalf("reauthorization changed identity: username=%q email=%q storage=%q mailbox=%q", username, oauthEmail, storageMode, mailboxID)
	}
	var lastUID int64
	if err := a.db.QueryRow(`SELECT last_uid FROM external_imap_folder_states WHERE account_id=? AND remote_folder=?`, accountID, "INBOX").Scan(&lastUID); err != nil {
		t.Fatal(err)
	}
	if lastUID != 42 {
		t.Fatalf("folder cursor reset: %d", lastUID)
	}

	// 别的用户不能借 accountID 改这条账号（不存在的 userID 命中 0 行）。
	if err := a.applyExternalIMAPOAuthTokens(t.Context(), "usr_other", accountID, "x", "y", "z"); err == nil {
		t.Fatal("expected cross-user update to fail")
	}
}

func TestExternalIMAPOAuthDuplicateAccountDetection(t *testing.T) {
	a := newExternalOAuthTestApp(t)
	user, mailbox := defaultAdminUserAndMailbox(t, a)
	accountID := "ximap_duplicate"
	insertExternalOAuthAccount(t, a, accountID, user.ID, mailbox.ID, "User@Example.test", "ok", "")

	got, err := a.externalIMAPOAuthDuplicateAccountID(t.Context(), user.ID, externalIMAPOAuthGmail, "user@example.test")
	if err != nil {
		t.Fatal(err)
	}
	if got != accountID {
		t.Fatalf("duplicate id=%q, want %q", got, accountID)
	}
	if got, err := a.externalIMAPOAuthDuplicateAccountID(t.Context(), user.ID, externalIMAPOAuthGmail, "another@example.test"); err != nil || got != "" {
		t.Fatalf("different mailbox should not be duplicate: id=%q err=%v", got, err)
	}
	if got, err := a.externalIMAPOAuthDuplicateAccountID(t.Context(), user.ID, externalIMAPOAuthOutlook, "user@example.test"); err != nil || got != "" {
		t.Fatalf("different provider should not be duplicate: id=%q err=%v", got, err)
	}
}

func TestExternalIMAPInvalidGrantMarksAccountNeedsReauth(t *testing.T) {
	a := newExternalOAuthTestApp(t)
	user, mailbox := defaultAdminUserAndMailbox(t, a)
	accountID := "ximap_reauth_status"
	insertExternalOAuthAccount(t, a, accountID, user.ID, mailbox.ID, "user@example.test", "ok", "")

	run := ExternalIMAPSyncRun{ID: "ximrun_reauth", AccountID: accountID, Status: "running", StartedAt: a.now().UTC()}
	now := a.now().UTC().Format(timeRFC3339NanoValue)
	if _, err := a.db.Exec(`INSERT INTO external_imap_sync_runs(id,account_id,folder,status,started_at) VALUES(?,?,?,?,?)`, run.ID, accountID, "", "running", now); err != nil {
		t.Fatal(err)
	}
	raw := errors.New(`oauth2: cannot fetch token: 400 Bad Request` + "\n" + `Response: {"error":"invalid_grant","error_description":"Token has been expired or revoked."}`)
	// finishExternalIMAPRun 会把原始错误原样返回，同时把账号状态改成 reauth。
	if _, err := a.finishExternalIMAPRun(context.Background(), run, "failed", &externalIMAPReauthError{err: raw}); err == nil {
		t.Fatal("expected finish to return the sync error")
	}
	var status, lastError string
	if err := a.db.QueryRow(`SELECT last_status,last_error FROM external_imap_accounts WHERE id=?`, accountID).Scan(&status, &lastError); err != nil {
		t.Fatal(err)
	}
	if status != "reauth" {
		t.Fatalf("status=%q, want reauth", status)
	}
	if lastError != externalIMAPReauthMessage {
		t.Fatalf("lastError=%q, want friendly message", lastError)
	}
	var runStatus string
	if err := a.db.QueryRow(`SELECT status FROM external_imap_sync_runs WHERE id=?`, run.ID).Scan(&runStatus); err != nil {
		t.Fatal(err)
	}
	if runStatus != "failed" {
		t.Fatalf("run status=%q, want failed", runStatus)
	}
}

func TestExternalIMAPOAuthErrorNeedsReauthClassification(t *testing.T) {
	cases := []struct {
		msg  string
		want bool
	}{
		{`oauth2: cannot fetch token: 400 Bad Request Response: {"error":"invalid_grant"}`, true},
		{"Token has been expired or revoked.", true},
		{`oauth2: cannot fetch token: 401 Unauthorized Response: {"error":"invalid_client"}`, false},
		{"imap: NO [AUTHENTICATIONFAILED] Invalid credentials", false},
		{"dial tcp: connection refused", false},
	}
	for _, tc := range cases {
		if got := externalIMAPOAuthErrorNeedsReauth(errors.New(tc.msg)); got != tc.want {
			t.Errorf("%q => %v, want %v", tc.msg, got, tc.want)
		}
	}
	if !externalIMAPOAuthErrorNeedsReauth(&externalIMAPReauthError{err: errors.New("wrapped")}) {
		t.Error("typed reauth error not recognized")
	}
}

// 编辑 OAuth 账号时改用户名/服务器必须被拒：旧 token 配新用户名会让账号
// 永久登不上，而密码写进去会被静默忽略。
func TestExternalIMAPAccountUpdateRejectsOAuthCredentialChange(t *testing.T) {
	a := newExternalOAuthTestApp(t)
	user, mailbox := defaultAdminUserAndMailbox(t, a)
	accountID := "ximap_update_guard"
	insertExternalOAuthAccount(t, a, accountID, user.ID, mailbox.ID, "user@example.test", "ok", "")

	ts := httptest.NewServer(a.Router())
	defer ts.Close()
	client := &testClient{t: t, server: ts}
	if code := client.do("POST", "/api/auth/login", map[string]string{"email": "admin@blue-mail.local", "password": "ChangeMe123!"}, nil); code != http.StatusOK {
		t.Fatalf("login code=%d", code)
	}
	base := map[string]any{
		"mailboxId":     mailbox.ID,
		"name":          "Gmail OAuth",
		"host":          "imap.gmail.com",
		"port":          993,
		"tlsMode":       externalIMAPTLS,
		"username":      "user@example.test",
		"storageMode":   externalIMAPStorageLocal,
		"syncReadState": true,
		"enabled":       true,
	}
	changedUsername := cloneAnyMap(base)
	changedUsername["username"] = "other@example.test"
	if code := client.do("POST", "/api/me/external-imap-accounts/"+accountID, changedUsername, nil); code != http.StatusBadRequest {
		t.Fatalf("username change code=%d, want 400", code)
	}
	withPassword := cloneAnyMap(base)
	withPassword["password"] = "app-specific-password"
	if code := client.do("POST", "/api/me/external-imap-accounts/"+accountID, withPassword, nil); code != http.StatusBadRequest {
		t.Fatalf("password on oauth code=%d, want 400", code)
	}
	// 只改显示名/存储模式仍然允许（不触发连接参数变化）。
	renamed := cloneAnyMap(base)
	renamed["name"] = "Gmail"
	if code := client.do("POST", "/api/me/external-imap-accounts/"+accountID, renamed, nil); code != http.StatusOK {
		t.Fatalf("rename code=%d, want 200", code)
	}
}

func cloneAnyMap(in map[string]any) map[string]any {
	out := make(map[string]any, len(in))
	for k, v := range in {
		out[k] = v
	}
	return out
}

// 重新授权的 start 必须只认库里那条账号：请求里改邮箱/存储模式/绑定邮箱
// 都不能生效，否则用户会以为换的是凭据，实际把账号搬到了别处。
func TestExternalIMAPOAuthStartReauthorizationUsesStoredAccount(t *testing.T) {
	a := newExternalOAuthTestApp(t)
	user, mailbox := defaultAdminUserAndMailbox(t, a)
	accountID := "ximap_start_reauth"
	insertExternalOAuthAccount(t, a, accountID, user.ID, mailbox.ID, "user@example.test", "reauth", externalIMAPReauthMessage)

	ts := httptest.NewServer(a.Router())
	defer ts.Close()
	client := &testClient{t: t, server: ts}
	if code := client.do("POST", "/api/auth/login", map[string]string{"email": "admin@blue-mail.local", "password": "ChangeMe123!"}, nil); code != http.StatusOK {
		t.Fatalf("login code=%d", code)
	}
	var start struct {
		URL string `json:"url"`
	}
	body := map[string]any{
		"accountId":     accountID,
		"mailboxId":     "other-mailbox",
		"email":         "attacker@example.test",
		"storageMode":   "remote",
		"syncReadState": false,
		"enabled":       false,
	}
	if code := client.do("POST", "/api/me/external-imap-oauth/gmail/start", body, &start); code != http.StatusOK {
		t.Fatalf("reauth start code=%d", code)
	}
	state, err := a.decryptExternalIMAPOAuthState(mustOAuthStateFromURL(t, start.URL))
	if err != nil {
		t.Fatal(err)
	}
	if state.AccountID != accountID {
		t.Fatalf("state account=%q, want %q", state.AccountID, accountID)
	}
	if state.MailboxID != mailbox.ID || state.Email != "user@example.test" || state.StorageMode != externalIMAPStorageLocal || !state.Enabled || !state.SyncReadState {
		t.Fatalf("request overrode stored account: %+v", state)
	}
	if code := client.do("POST", "/api/me/external-imap-oauth/gmail/start", map[string]any{"accountId": "ximap_missing", "mailboxId": mailbox.ID}, nil); code != http.StatusNotFound {
		t.Fatalf("missing account code=%d, want 404", code)
	}
}
