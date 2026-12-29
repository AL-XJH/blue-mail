package app

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"golang.org/x/crypto/bcrypt"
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

func TestPasswordRecoveryRequiresAllMailboxCredentials(t *testing.T) {
	for _, operation := range []string{"self", "admin", "open", "open-skipped-user"} {
		t.Run(operation, func(t *testing.T) {
			a, admin, user, owner, domain := setupQuotaTest(t)
			primary := createTestMailbox(t, admin, domain.ID, "first", "First", "", map[string]any{"userId": owner.ID})
			createTestMailbox(t, admin, domain.ID, "second", "Second", "", map[string]any{"userId": owner.ID})
			other := loginAs(t, admin.server, owner.Email, user.password)
			original := user.password
			replacement := randomToken() + "Az7!"
			client, path, body := admin, "/api/admin/users/"+owner.ID+"/password", map[string]string{"password": replacement}
			trigger := `BEFORE UPDATE OF password_hash ON mailboxes WHEN OLD.local_part='second'`
			switch operation {
			case "self":
				client, path, body = user, "/api/me/password", map[string]string{"currentPassword": original, "newPassword": replacement}
			case "open", "open-skipped-user":
				client = &testClient{t: t, server: admin.server, bearer: createTestAPITokenWithScopes(t, admin, "reset", []string{"users:reset-password"})}
				path = "/api/open/v1/mailboxes/" + primary.ID + "/password"
				if operation == "open-skipped-user" {
					trigger = "BEFORE UPDATE OF password_hash ON users"
				}
			}
			check := func(want string) {
				t.Helper()
				var stored string
				var matching int
				err := a.db.QueryRow(`SELECT u.password_hash,(SELECT COUNT(*) FROM mailboxes m WHERE m.user_id=u.id AND m.password_hash=u.password_hash) FROM users u WHERE u.id=?`, owner.ID).Scan(&stored, &matching)
				if err != nil || matching != 2 || bcrypt.CompareHashAndPassword([]byte(stored), []byte(want)) != nil {
					t.Fatalf("password mismatch, matching mailboxes=%d err=%v", matching, err)
				}
			}
			if _, err := a.db.Exec("CREATE TRIGGER skip_password " + trigger + " BEGIN SELECT RAISE(IGNORE); END"); err != nil {
				t.Fatal(err)
			}
			if code := client.do("POST", path, body, nil); code != 500 {
				t.Errorf("incomplete reset status=%d", code)
			}
			if code := other.do("GET", "/api/me", nil, nil); code != 200 {
				t.Errorf("session revoked on failed reset status=%d", code)
			}
			check(original)
			if _, err := a.db.Exec("DROP TRIGGER skip_password"); err != nil {
				t.Fatal(err)
			}
			var result struct{ AffectedMailboxes int }
			if code := client.do("POST", path, body, &result); code != 200 || client.bearer != "" && result.AffectedMailboxes != 2 {
				t.Fatalf("retry status=%d affected=%d", code, result.AffectedMailboxes)
			}
			check(replacement)
			if code := other.do("GET", "/api/me", nil, nil); code != 401 {
				t.Errorf("session survived reset status=%d", code)
			}
		})
	}
}
