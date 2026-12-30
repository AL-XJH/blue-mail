package app

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestExternalAllowedSendersSchemaRepair(t *testing.T) {
	for _, driver := range []string{databaseDriverPostgres, databaseDriverMySQL} {
		t.Run(driver, func(t *testing.T) {
			a := labelFixture(t, driver)
			ctx := t.Context()
			var count int
			if err := a.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM allowed_senders").Scan(&count); err != nil || count != 0 {
				t.Fatalf("fresh allowed sender table: count=%d err=%v", count, err)
			}
			if _, err := a.db.ExecContext(ctx, "DROP TABLE allowed_senders"); err != nil {
				t.Fatal(err)
			}
			if err := initializeExternalSchema(ctx, a.db, driver); err != nil {
				t.Fatalf("repair existing database: %v", err)
			}
			a.log = slog.Default()
			a.updateConfig(func(cfg *Config) { cfg.SessionTTLHours, cfg.CookieName = 24, "test_session" })
			if _, err := a.db.ExecContext(ctx, "UPDATE users SET role='admin' WHERE id='u'"); err != nil {
				t.Fatal(err)
			}
			cookie, err := a.insertSession(httptest.NewRequest(http.MethodGet, "/", nil), a.db, "u")
			if err != nil {
				t.Fatal(err)
			}
			call := func(handler http.HandlerFunc, method, body string, want int) *httptest.ResponseRecorder {
				t.Helper()
				actor := context.WithValue(ctx, userContextKey, &User{ID: "u", Role: "admin"})
				r := httptest.NewRequestWithContext(actor, method, "/", strings.NewReader(body))
				r.AddCookie(cookie)
				w := httptest.NewRecorder()
				handler(w, r)
				if w.Code != want {
					t.Fatalf("HTTP %d, want %d: %s", w.Code, want, w.Body)
				}
				return w
			}
			save := func(handler http.HandlerFunc, mailboxID, reason string, removed bool) BlockedSender {
				t.Helper()
				w := call(handler, http.MethodPost, jsonEncode(map[string]string{"email": "sender@example.test", "mailboxId": mailboxID, "reason": reason}), http.StatusCreated)
				var item BlockedSender
				if err := json.Unmarshal(w.Body.Bytes(), &item); err != nil || item.ID == "" || item.Reason != reason || item.RemovedOpposite != removed {
					t.Fatalf("saved rule=%+v err=%v", item, err)
				}
				return item
			}
			save(a.handleCreateBlockedSender, "all", "blocked", false)
			first := save(a.handleCreateAllowedSender, "a", "allowed", true)
			updated := save(a.handleCreateAllowedSender, "a", "updated", false)
			if updated.ID != first.ID {
				t.Fatal("upsert replaced the sender rule ID")
			}
			w := call(a.handleListAllowedSenders, http.MethodGet, "", http.StatusOK)
			var list struct{ Items []AllowedSender }
			if err := json.Unmarshal(w.Body.Bytes(), &list); err != nil || len(list.Items) != 1 || list.Items[0].ID != first.ID || list.Items[0].Reason != "updated" {
				t.Fatalf("allowed sender list=%+v err=%v", list, err)
			}
		})
	}
}
