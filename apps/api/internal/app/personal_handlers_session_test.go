package app

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestPersonalWritesRecheckSessionBeforeMutation(t *testing.T) {
	a, client, box := newAdminPaginationTest(t)
	create := func(path string, body map[string]string) string {
		t.Helper()
		var item struct{ ID string }
		if code := client.do("POST", "/api/me/"+path, body, &item); code != 201 || item.ID == "" {
			t.Fatalf("seed %s: %d", path, code)
		}
		return item.ID
	}
	sig := create("signatures", map[string]string{"name": "original", "content": "text"})
	contact := create("contacts", map[string]string{"email": "contact@example.test"})
	blocked := create("blocked-senders", map[string]string{"email": "block@example.test"})
	allowed := create("allowed-senders", map[string]string{"email": "allow@example.test"})
	for _, tc := range []struct{ method, path, body string }{
		{"POST", "signatures", `{"name":"new","content":"text"}`},
		{"POST", "signatures/" + sig, `{"name":"changed"}`},
		{"POST", "signatures/" + sig + "/default", ""},
		{"POST", "blocked-senders", `{"email":"allow@example.test"}`},
		{"POST", "allowed-senders", `{"email":"block@example.test"}`},
		{"DELETE", "contacts/" + contact, ""},
		{"DELETE", "signatures/" + sig, ""},
		{"DELETE", "blocked-senders/" + blocked, ""},
		{"DELETE", "allowed-senders/" + allowed, ""},
	} {
		t.Run(tc.method+"/"+tc.path, func(t *testing.T) {
			req := httptest.NewRequest(tc.method, "/api/me/"+tc.path, strings.NewReader(tc.body))
			req.Header.Set("Content-Type", "application/json")
			cookie, err := a.insertSession(req, a.db, box.UserID)
			if err != nil {
				t.Fatal(err)
			}
			req.AddCookie(cookie)
			revoked := false
			worker := interleaveBeforeTransaction(t, a, func() {
				if _, err := a.db.Exec("DELETE FROM sessions WHERE token_hash=?", hashToken(cookie.Value)); err != nil {
					t.Fatal(err)
				}
				revoked = true
			})
			w := httptest.NewRecorder()
			worker.Router().ServeHTTP(w, req)
			if !revoked || w.Code != http.StatusUnauthorized || w.Header().Get("X-BlueMail-Session") != "expired" {
				t.Errorf("revoked=%v status=%d", revoked, w.Code)
			}
		})
	}
	var signatures, unchanged, contacts, blocks, allows int
	err := a.db.QueryRow(`SELECT (SELECT COUNT(*) FROM mail_signatures),
  (SELECT COUNT(*) FROM mail_signatures WHERE id=? AND name='original' AND is_default=0),
  (SELECT COUNT(*) FROM contacts WHERE id=?), (SELECT COUNT(*) FROM blocked_senders WHERE id=?),
  (SELECT COUNT(*) FROM allowed_senders WHERE id=?)`, sig, contact, blocked, allowed).Scan(&signatures, &unchanged, &contacts, &blocks, &allows)
	if err != nil || signatures != 1 || unchanged != 1 || contacts != 1 || blocks != 1 || allows != 1 {
		t.Fatalf("unexpected persisted state %d/%d/%d/%d/%d err=%v", signatures, unchanged, contacts, blocks, allows, err)
	}
	for _, path := range []string{"signatures/" + sig, "contacts/" + contact, "blocked-senders/" + blocked, "allowed-senders/" + allowed} {
		for _, want := range []int{200, 404} {
			if code := client.do("DELETE", "/api/me/"+path, nil, nil); code != want {
				t.Fatalf("delete %s: status=%d want=%d", path, code, want)
			}
		}
	}
}

// Advance the clock only after the SQLite driver has seen a write. This
// distinguishes expiry during a transaction from rejection by middleware.
func sessionWriteRequests(t *testing.T, a *App, counts *adminSQLCounts, userID string) func(method, path, body string, expire bool) *httptest.ResponseRecorder {
	t.Helper()
	now := a.now()
	a.setNow(func() time.Time { return now })
	cookie, err := a.insertSession(httptest.NewRequest(http.MethodGet, "/", nil), a.db, userID)
	if err != nil {
		t.Fatal(err)
	}
	router := a.Router()
	return func(method, path, body string, expire bool) *httptest.ResponseRecorder {
		t.Helper()
		before := counts.writes
		a.setNow(func() time.Time {
			if expire && counts.writes > before {
				return cookie.Expires
			}
			return now
		})
		defer a.setNow(func() time.Time { return now })
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.AddCookie(cookie)
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		if expire && (counts.writes == before || w.Code != http.StatusUnauthorized || w.Header().Get("X-BlueMail-Session") != "expired") {
			t.Errorf("%s %s: writes=%d status=%d session=%q", method, path, counts.writes-before, w.Code, w.Header().Get("X-BlueMail-Session"))
		}
		return w
	}
}

func TestPersonalWritesRollBackWhenSessionExpires(t *testing.T) {
	a, counts := countedAdminApp(t)
	a.updateConfig(func(cfg *Config) { cfg.MaildirRoot = t.TempDir() })
	user, box := defaultAdminUserAndMailbox(t, a)
	call := sessionWriteRequests(t, a, counts, user.ID)
	seed := func(path, body string) string {
		t.Helper()
		w := call("POST", "/api/me/"+path, body, false)
		var item struct{ ID string }
		if err := json.Unmarshal(w.Body.Bytes(), &item); err != nil || item.ID == "" || w.Code != 201 {
			t.Fatalf("seed %s: status=%d err=%v", path, w.Code, err)
		}
		return item.ID
	}
	first := seed("signatures", `{"name":"first","content":"original","isDefault":true}`)
	second := seed("signatures", `{"name":"second","content":"other"}`)
	seed("allowed-senders", `{"email":"allow@example.test"}`)
	seed("blocked-senders", `{"email":"block@example.test"}`)
	rule := seed("rules", `{"subjectContains":"initial","action":"star"}`)
	inbox, err := a.ensureFolder(t.Context(), box.ID, "Inbox")
	if err != nil {
		t.Fatal(err)
	}
	msg := seedRuleMessage(t, a, box.ID, inbox, "sender@example.test", "Sender")
	for _, tc := range []struct{ method, path, body string }{
		{"POST", "signatures", `{"name":"third","content":"new","isDefault":true}`},
		{"POST", "signatures/" + first, `{"content":"changed"}`},
		{"POST", "signatures/" + second + "/default", ""},
		{"POST", "blocked-senders", `{"email":"allow@example.test"}`},
		{"POST", "allowed-senders", `{"email":"block@example.test"}`},
		{"POST", "rules", `{"subjectContains":"hello","action":"star","applyToExisting":true}`},
		{"DELETE", "rules/" + rule, ""},
	} {
		call(tc.method, "/api/me/"+tc.path, tc.body, true)
	}
	var total, unchanged, other, rules, original, starred int
	err = a.db.QueryRow(`SELECT (SELECT COUNT(*) FROM mail_signatures),
 (SELECT COUNT(*) FROM mail_signatures WHERE id=? AND is_default=1 AND content='original'),
 (SELECT COUNT(*) FROM mail_signatures WHERE id=? AND is_default=0),
 (SELECT COUNT(*) FROM mail_rules), (SELECT COUNT(*) FROM mail_rules WHERE id=?),
 is_starred FROM messages WHERE id=?`, first, second, rule, msg).Scan(&total, &unchanged, &other, &rules, &original, &starred)
	if err != nil || total != 2 || unchanged != 1 || other != 1 || rules != 1 || original != 1 || starred != 0 {
		t.Errorf("signatures=%d/%d/%d rules=%d/%d starred=%d err=%v", total, unchanged, other, rules, original, starred, err)
	}
	for addr, want := range map[string]bool{"allow@example.test": true, "block@example.test": false} {
		_, allow, block := a.inboundSenderPolicy(t.Context(), box.ID, addr)
		if allow != want || block == want {
			t.Errorf("%s: allow=%v block=%v", addr, allow, block)
		}
	}
}
