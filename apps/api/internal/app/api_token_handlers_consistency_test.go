package app

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
)

func TestAPITokenEditsRequireLiveSession(t *testing.T) {
	a, client, box := newAdminPaginationTest(t)
	var created struct{ Item APIToken }
	const path = "/api/me/api-tokens"
	if status := client.do("POST", path, map[string]any{"name": "original", "scopes": []string{"messages:read", "messages:send"}, "currentPassword": a.config().AdminPassword}, &created); status != 201 {
		t.Fatal(status)
	}
	for _, tc := range []struct{ name, method, body string }{
		{"rename", "POST", `{"name":"other"}`},
		{"disable", "POST", `{"disabled":true}`},
		{"narrow", "POST", `{"scopes":["messages:read"]}`},
		{"delete", "DELETE", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(tc.method, path+"/"+created.Item.ID, strings.NewReader(tc.body))
			cookie, err := a.insertSession(req, a.db, box.UserID)
			if err != nil {
				t.Fatal(err)
			}
			req.AddCookie(cookie)
			router := chi.NewRouter()
			router.Use(a.requireAuth)
			// Commit a separate logout after middleware authentication, before dispatch.
			router.Use(func(next http.Handler) http.Handler {
				return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					if _, err := a.db.Exec("DELETE FROM sessions WHERE token_hash=?", hashToken(cookie.Value)); err != nil {
						t.Fatal(err)
					}
					next.ServeHTTP(w, r)
				})
			})
			router.Post(path+"/{id}", a.handleUpdateAPIToken)
			router.Delete(path+"/{id}", a.handleDeleteAPIToken)
			w := httptest.NewRecorder()
			router.ServeHTTP(w, req)
			if w.Code != 401 || w.Header().Get("X-BlueMail-Session") != "expired" {
				t.Errorf("status=%d", w.Code)
			}
			item, err := a.apiTokenByID(t.Context(), box.UserID, created.Item.ID)
			if err != nil || item.Name != "original" || item.Disabled || len(item.Scopes) != 2 {
				t.Errorf("token changed after logout: %v", err)
			}
		})
	}
}

func TestAPITokenEditVerifiesStoredValues(t *testing.T) {
	a, client, box := newAdminPaginationTest(t)
	const path = "/api/me/api-tokens"
	var created struct{ Item APIToken }
	if status := client.do("POST", path, map[string]any{"name": "original", "scopes": []string{"messages:read"}, "currentPassword": a.config().AdminPassword}, &created); status != 201 {
		t.Fatal(status)
	}
	if _, err := a.db.Exec(`CREATE TRIGGER rewrite_edit AFTER UPDATE OF name ON api_tokens BEGIN UPDATE api_tokens SET disabled=0 WHERE id=NEW.id; END`); err != nil {
		t.Fatal(err)
	}
	status := client.do("POST", path+"/"+created.Item.ID, map[string]any{"name": "new", "disabled": true}, nil)
	item, err := a.apiTokenByID(t.Context(), box.UserID, created.Item.ID)
	if status != 500 || err != nil || item.Name != "original" || item.Disabled {
		t.Fatalf("partial update: status=%d err=%v", status, err)
	}
}

func TestAPITokenSecretIssuedOnlyForPersistedCredential(t *testing.T) {
	for _, operation := range []string{"create", "rotate"} {
		t.Run(operation, func(t *testing.T) {
			a, client, box := newAdminPaginationTest(t)
			now := a.now().UTC()
			a.setNow(func() time.Time { return now })
			const path = "/api/me/api-tokens"
			body := map[string]any{"name": "automation", "scopes": []string{"messages:read"}, "currentPassword": a.config().AdminPassword}
			var original struct {
				Token string
				Item  APIToken
			}
			endpoint := path
			wantStatus := http.StatusCreated
			wantCount := 0
			trigger := "CREATE TRIGGER fail_token_secret BEFORE INSERT ON api_tokens BEGIN SELECT RAISE(IGNORE); END"
			if operation == "rotate" {
				if code := client.do("POST", path, body, &original); code != http.StatusCreated {
					t.Fatal(code)
				}
				endpoint += "/" + original.Item.ID + "/rotate"
				body = map[string]any{"currentPassword": a.config().AdminPassword}
				wantStatus = http.StatusOK
				wantCount = 1
				trigger = "CREATE TRIGGER fail_token_secret AFTER UPDATE OF token_hash ON api_tokens BEGIN UPDATE api_tokens SET token_hash=OLD.token_hash WHERE id=NEW.id; END"
			}
			seed, err := newTOTPSecret()
			if err != nil {
				t.Fatal(err)
			}
			stored, err := a.encryptTOTPSecret(seed)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := a.db.Exec("UPDATE users SET two_factor_enabled=1,two_factor_secret=?,two_factor_last_counter=0 WHERE id=?", stored, box.UserID); err != nil {
				t.Fatal(err)
			}
			code, err := generateTOTP(seed, now)
			if err != nil {
				t.Fatal(err)
			}
			body["twoFactorCode"] = code
			if _, err := a.db.Exec(trigger); err != nil {
				t.Fatal(err)
			}
			var failed struct{ Token string }
			if status := client.do("POST", endpoint, body, &failed); status != 500 || failed.Token != "" {
				t.Errorf("failed credential write status=%d, returned credential=%v", status, failed.Token != "")
			}
			var count, counter int
			if err := a.db.QueryRow("SELECT (SELECT count(*) FROM api_tokens WHERE user_id=users.id),two_factor_last_counter FROM users WHERE id=?", box.UserID).Scan(&count, &counter); err != nil || count != wantCount || counter != 0 {
				t.Errorf("rollback: token count=%d counter changed=%v err=%v", count, counter != 0, err)
			}
			if wantCount > 0 {
				var originalStillValid bool
				if err := a.db.QueryRow("SELECT EXISTS(SELECT 1 FROM api_tokens WHERE id=? AND token_hash=?)", original.Item.ID, hashToken(original.Token)).Scan(&originalStillValid); err != nil || !originalStillValid {
					t.Errorf("old credential lost: %v", err)
				}
			}
			if _, err := a.db.Exec("DROP TRIGGER fail_token_secret"); err != nil {
				t.Fatal(err)
			}
			var issued struct {
				Token string
				Item  APIToken
			}
			if status := client.do("POST", endpoint, body, &issued); status != wantStatus || issued.Token == "" || issued.Token == original.Token {
				t.Fatalf("retry status=%d", status)
			}
			var storedCorrectly bool
			if err := a.db.QueryRow("SELECT EXISTS(SELECT 1 FROM api_tokens WHERE id=? AND token_hash=?)", issued.Item.ID, hashToken(issued.Token)).Scan(&storedCorrectly); err != nil || !storedCorrectly {
				t.Errorf("new credential was not persisted: %v", err)
			}
		})
	}
}
