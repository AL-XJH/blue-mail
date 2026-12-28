package app

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestPasswordRecoveryRollsBackIncompleteBindingRevocation(t *testing.T) {
	for _, operation := range []string{"self-change", "admin-reset"} {
		t.Run(operation, func(t *testing.T) {
			for _, table := range []string{"oauth_identities", "oauth_login_states", "telegram_notification_settings", "telegram_notification_outbox"} {
				t.Run(table, func(t *testing.T) {
					a := newTestApp(t)
					stopTestWorkers(a)
					ts := httptest.NewServer(a.Router())
					defer ts.Close()
					admin := &testClient{t: t, server: ts}
					if got := admin.do(http.MethodPost, "/api/auth/login", map[string]string{"email": a.config().AdminEmail, "password": "ChangeMe123!"}, nil); got != http.StatusOK {
						t.Fatalf("admin login status=%d", got)
					}
					const originalPassword = "OriginalMail123!"
					const replacementPassword = "ReplacementMail456!"
					mailbox := createTestMailbox(t, admin, mustDefaultDomainID(t, a), "recovery", "Recovery", originalPassword, nil)
					owner := &testClient{t: t, server: ts}
					other := &testClient{t: t, server: ts}
					for _, client := range []*testClient{owner, other} {
						if got := client.do(http.MethodPost, "/api/auth/login", map[string]string{"email": mailbox.Address, "password": originalPassword}, nil); got != http.StatusOK {
							t.Fatalf("mailbox owner login status=%d", got)
						}
					}
					bearer := &testClient{t: t, server: ts, bearer: createTestAPIToken(t, owner, "recovery-test")}
					stamp := queueTimestamp(a.now())
					for _, seed := range []struct {
						sql  string
						args []any
					}{
						{
							sql:  `INSERT INTO oauth_identities(provider,subject,user_id,created_at,updated_at) VALUES('linuxdo','test-subject',?,?,?)`,
							args: []any{mailbox.UserID, stamp, stamp},
						}, {
							sql:  `INSERT INTO oauth_login_states(token_hash,purpose,user_id,expires_at,created_at) VALUES('test-state','link',?,'2099-01-01T00:00:00Z',?)`,
							args: []any{mailbox.UserID, stamp},
						}, {
							sql:  `INSERT INTO telegram_notification_settings(user_id,bot_token_ciphertext,chat_id,created_at,updated_at) VALUES(?,'test-only','test-chat',?,?)`,
							args: []any{mailbox.UserID, stamp, stamp},
						}, {
							sql:  `INSERT INTO telegram_notification_outbox(id,event_key,user_id,mailbox_id,message_id,rule_id,payload_json,next_attempt_at,created_at,updated_at) VALUES('test-notification','test-event',?,?,'test-message','test-rule','{}',?,?,?)`,
							args: []any{mailbox.UserID, mailbox.ID, stamp, stamp, stamp},
						},
					} {
						if _, err := a.db.Exec(seed.sql, seed.args...); err != nil {
							t.Fatal(err)
						}
					}
					// Simulate a DELETE that reports success while leaving a row intact.
					if _, err := a.db.Exec("CREATE TRIGGER skip_binding_delete BEFORE DELETE ON " + table + " BEGIN SELECT RAISE(IGNORE); END"); err != nil {
						t.Fatal(err)
					}
					readHashes := func() (userHash, mailboxHash string) {
						t.Helper()
						if err := a.db.QueryRow("SELECT u.password_hash,m.password_hash FROM users u JOIN mailboxes m ON m.user_id=u.id WHERE m.id=?", mailbox.ID).Scan(&userHash, &mailboxHash); err != nil {
							t.Fatal(err)
						}
						return
					}
					assertBindingCount := func(want int) {
						t.Helper()
						for _, table := range []string{"oauth_identities", "oauth_login_states", "telegram_notification_settings", "telegram_notification_outbox"} {
							var count int
							err := a.db.QueryRow("SELECT COUNT(*) FROM "+table+" WHERE user_id=?", mailbox.UserID).Scan(&count)
							if count != want || err != nil {
								t.Fatalf("%s count=%d want=%d err=%v", table, count, want, err)
							}
						}
					}
					request := func() int {
						if operation == "self-change" {
							return owner.do(http.MethodPost, "/api/me/password", map[string]string{"currentPassword": originalPassword, "newPassword": replacementPassword}, nil)
						}
						return admin.do(http.MethodPost, "/api/admin/users/"+mailbox.UserID+"/password", map[string]string{"currentPassword": "ChangeMe123!", "password": replacementPassword}, nil)
					}
					userHash, mailboxHash := readHashes()
					if got := request(); got != http.StatusInternalServerError {
						t.Fatalf("password recovery with skipped delete status=%d, want 500", got)
					}
					if userAfter, mailboxAfter := readHashes(); userAfter != userHash || mailboxAfter != mailboxHash {
						t.Fatal("password writes were not rolled back")
					}
					assertBindingCount(1)
					if got := other.do(http.MethodGet, "/api/me", nil, nil); got != http.StatusOK {
						t.Fatalf("original session status=%d after rollback", got)
					}
					if got := bearer.do(http.MethodGet, "/api/open/v1/send", nil, nil); got != http.StatusOK {
						t.Fatalf("original API token status=%d after rollback", got)
					}
					if _, err := a.db.Exec("DROP TRIGGER skip_binding_delete"); err != nil {
						t.Fatal(err)
					}
					if got := request(); got != http.StatusOK {
						t.Fatalf("password recovery retry status=%d", got)
					}
					assertBindingCount(0)
				})
			}
		})
	}
}
