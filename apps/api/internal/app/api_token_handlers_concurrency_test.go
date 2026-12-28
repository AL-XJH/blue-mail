package app

import (
	"github.com/go-chi/chi/v5"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestAPITokenMaintenanceRejectsRevokedSession(t *testing.T) {
	for _, action := range []string{"rename", "disable", "narrow", "shorten", "delete"} {
		t.Run(action, func(t *testing.T) {
			a := newTestApp(t)
			stopTestWorkers(a)
			user, _ := defaultAdminUserAndMailbox(t, a)
			now := a.now().UTC()
			expiry := now.Add(24 * time.Hour).Format(time.RFC3339Nano)
			scopes := jsonEncode([]string{"messages:read", "aliases:read"})
			if _, err := a.db.Exec("INSERT INTO api_tokens(id,user_id,name,token_hash,expires_at,disabled,scopes_json,created_at,updated_at) VALUES('test',?,'original',?,?,0,?,'','')", user.ID, hashToken(randomToken()), expiry, scopes); err != nil {
				t.Fatal(err)
			}
			method := http.MethodPost
			payload := map[string]any{}
			switch action {
			case "rename":
				payload["name"] = "new"
			case "disable":
				payload["disabled"] = true
			case "narrow":
				payload["scopes"] = []string{"messages:read"}
			case "shorten":
				payload["expiresAt"] = now.Add(time.Hour)
			case "delete":
				method = http.MethodDelete
			}
			r := httptest.NewRequest(method, "/api/me/api-tokens/test", strings.NewReader(jsonEncode(payload)))
			r.Header.Set("Content-Type", "application/json")
			cookie, err := a.insertSession(r, a.db, user.ID)
			if err != nil {
				t.Fatal(err)
			}
			r.AddCookie(cookie)
			router := chi.NewRouter()
			router.Post("/api/me/api-tokens/{id}", a.handleUpdateAPIToken)
			router.Delete("/api/me/api-tokens/{id}", a.handleDeleteAPIToken)
			w := httptest.NewRecorder()
			a.requireAuth(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if _, err := a.db.Exec("DELETE FROM sessions WHERE token_hash=?", hashToken(cookie.Value)); err != nil {
					t.Fatal(err)
				}
				router.ServeHTTP(w, r)
			})).ServeHTTP(w, r)
			if w.Code != http.StatusUnauthorized || w.Header().Get("X-BlueMail-Session") != "expired" {
				t.Errorf("status=%d, want expired session", w.Code)
			}
			var count int
			if err := a.db.QueryRow("SELECT COUNT(*) FROM api_tokens WHERE id='test' AND name='original' AND disabled=0 AND expires_at=? AND scopes_json=? AND updated_at=''", expiry, scopes).Scan(&count); err != nil || count != 1 {
				t.Fatal("token changed after logout", err)
			}
		})
	}
}
