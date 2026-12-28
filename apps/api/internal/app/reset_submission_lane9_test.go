package app

import (
	"errors"
	"io"
	"strconv"
	"strings"
	"testing"
	"time"

	smtpserver "github.com/emersion/go-smtp"
)

// Reset the secondary mailbox while the primary is uploading DATA. A failed
// transaction must leave all login channels usable until the retry commits.
func TestLane9MailboxResetDuringSubmission(t *testing.T) {
	a := newTelegramTestApp(t)
	server, admin := loginTelegramTestAdmin(t, a)
	a.updateConfig(func(c *Config) { c.TelegramMiniAppEnabled = true })
	_, receiver := defaultAdminUserAndMailbox(t, a)
	const oldPassword, newPassword = "Password123!", "ChangedPass456!"
	primary := createTestMailbox(t, admin, receiver.DomainID, "shipping", "Shipping", oldPassword, nil)
	secondary := createTestMailbox(t, admin, receiver.DomainID, "returns", "Returns", oldPassword, map[string]any{"userId": primary.UserID})
	web := loginAs(t, server, primary.Address, oldPassword)
	api := &testClient{t: t, server: server, bearer: createTestAPITokenWithScopes(t, web, "mail-reader", []string{"messages:read"})}
	operator := &testClient{t: t, server: server, bearer: createTestAPITokenWithScopes(t, admin, "operator", []string{"users:reset-password"})}

	mini := &testClient{t: t, server: server}
	loginMini := func(query string, want int) {
		t.Helper()
		// Use a fresh launch so replay protection cannot mask a surviving binding.
		data := signTelegramInitData(t, testTelegramBotToken, map[string]string{"auth_date": strconv.FormatInt(a.now().Unix(), 10), "query_id": query, "user": `{"id":912345}`})
		if code := mini.do("POST", "/api/telegram/miniapp/session", map[string]string{"initData": data}, nil); code != want {
			t.Fatalf("mini app %s status=%d want=%d", query, code, want)
		}
	}
	cipher, err := a.encryptNotificationSecret(testTelegramBotToken)
	if err != nil {
		t.Fatal(err)
	}
	stamp := queueTimestamp(a.now())
	if _, err := a.db.Exec(`INSERT INTO telegram_notification_settings(user_id,bot_token_ciphertext,chat_id,enabled,created_at,updated_at) VALUES(?,?,'912345',1,?,?)`, primary.UserID, cipher, stamp, stamp); err != nil {
		t.Fatal(err)
	}
	if _, err := a.db.Exec(`INSERT INTO oauth_login_states(token_hash,purpose,user_id,expires_at,created_at) VALUES(?,'link',?,?,?)`, newID("state"), primary.UserID, queueTimestamp(a.now().Add(time.Hour)), stamp); err != nil {
		t.Fatal(err)
	}
	// Fail at the last cleanup operation, after sessions, API tokens and Telegram settings.
	if _, err := a.db.Exec(`CREATE TRIGGER fail_link_cleanup BEFORE DELETE ON oauth_login_states
 BEGIN SELECT RAISE(ABORT,'link cleanup unavailable'); END`); err != nil {
		t.Fatal(err)
	}
	reset := func(want int) {
		t.Helper()
		var result struct {
			OK                bool
			AffectedMailboxes int
		}
		code := operator.do("POST", "/api/open/v1/mailboxes/"+secondary.ID+"/password", map[string]string{"password": newPassword}, &result)
		if code != want || result.OK != (want == 200) || (result.OK && result.AffectedMailboxes != 2) {
			t.Fatalf("reset status=%d want=%d result=%+v", code, want, result)
		}
	}
	checkClients := func(want int) {
		t.Helper()
		for _, check := range []struct {
			name   string
			client *testClient
			path   string
		}{{"web", web, "/api/me"}, {"mini", mini, "/api/me"}, {"api", api, "/api/open/v1/mailboxes/" + secondary.ID + "/messages"}} {
			if code := check.client.do("GET", check.path, nil, nil); code != want {
				t.Fatalf("%s status=%d want=%d", check.name, code, want)
			}
		}
		if code := admin.do("GET", "/api/me", nil, nil); code != 200 {
			t.Fatalf("unrelated session status=%d", code)
		}
	}

	start := func(password string) *submissionSession {
		t.Helper()
		s := &submissionSession{app: a, remoteIP: "127.0.0.1"}
		auth, err := s.Auth("PLAIN")
		if err != nil {
			t.Fatal(err)
		}
		if _, done, err := auth.Next([]byte("\x00" + primary.Address + "\x00" + password)); err != nil || !done {
			t.Fatalf("SMTP AUTH done=%t err=%v", done, err)
		}
		if err := s.Mail(primary.Address, nil); err != nil {
			t.Fatal(err)
		}
		if err := s.Rcpt(receiver.Address, nil); err != nil {
			t.Fatal(err)
		}
		return s
	}

	session := start(oldPassword)
	reset(500)
	rollbackLogin := loginAs(t, server, primary.Address, oldPassword)
	loginMini("after-rollback", 200)
	checkClients(200)
	for _, box := range []Mailbox{primary, secondary} {
		if _, _, err := a.authenticateSubmission(t.Context(), box.Address, oldPassword); err != nil {
			t.Fatalf("rollback changed %s: %v", box.Address, err)
		}
	}
	if _, err := a.db.Exec("DROP TRIGGER fail_link_cleanup"); err != nil {
		t.Fatal(err)
	}

	const mid = "<reset-upload@example.test>"
	raw := submissionRaw(primary.Address, receiver.Address, mid)
	end := submissionReadFunc(func([]byte) (int, error) {
		reset(200)
		return 0, io.EOF
	})
	err = session.Data(io.MultiReader(strings.NewReader(raw), end))
	var smtpErr *smtpserver.SMTPError
	if !errors.As(err, &smtpErr) || smtpErr.Code != 535 || session.user != nil || session.mailbox != nil || len(session.recipients) != 0 {
		t.Fatalf("stale DATA should invalidate session: %v", err)
	}
	assertSubmissionNotStored(t, a, mid)
	checkClients(401)
	if code := rollbackLogin.do("GET", "/api/me", nil, nil); code != 401 {
		t.Fatalf("session started between attempts status=%d", code)
	}
	loginMini("after-commit", 401)
	var states int
	if err := a.db.QueryRow("SELECT COUNT(*) FROM oauth_login_states WHERE user_id=?", primary.UserID).Scan(&states); err != nil || states != 0 {
		t.Fatalf("remaining link states=%d err=%v", states, err)
	}
	for _, box := range []Mailbox{primary, secondary} {
		if _, _, err := a.authenticateSubmission(t.Context(), box.Address, oldPassword); err == nil {
			t.Fatalf("old password accepted for %s", box.Address)
		}
		if _, _, err := a.authenticateSubmission(t.Context(), box.Address, newPassword); err != nil {
			t.Fatalf("new password rejected for %s: %v", box.Address, err)
		}
	}

	// Resending the exact same message after re-authentication must still work.
	if err := start(newPassword).Data(strings.NewReader(raw)); err != nil {
		t.Fatal(err)
	}
	fresh := loginAs(t, server, primary.Address, newPassword)
	for _, page := range []struct {
		client *testClient
		folder string
	}{{fresh, "Sent"}, {admin, "Inbox"}} {
		items := getMailMessagePage(t, page.client, "/api/mail/messages?q=envelope&folder="+page.folder).Items
		if len(items) != 1 || items[0].MessageID != mid || items[0].From != primary.Address {
			t.Fatalf("%s expected one resubmission, got %d messages", page.folder, len(items))
		}
	}
}
