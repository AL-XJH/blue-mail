package app

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestDomainCollectionReferenceWinsConcurrentAdminMutation(t *testing.T) {
	for _, action := range []string{"disable-user", "disable-mailbox", "transfer", "delete-mailbox", "delete-user"} {
		t.Run(action, func(t *testing.T) {
			a := newTestApp(t)
			actor, mb := defaultAdminUserAndMailbox(t, a)
			seedAdminTarget(t, a, 0)
			if _, err := a.db.Exec("UPDATE mailboxes SET user_id='target' WHERE id=?", mb.ID); err != nil {
				t.Fatal(err)
			}
			method, path := http.MethodPost, "/api/admin/mailboxes/"+mb.ID
			body := map[string]any{"status": "disabled"}
			switch action {
			case "disable-user":
				path = "/api/admin/users/target"
				body = map[string]any{"disabled": true}
			case "transfer":
				body = map[string]any{"userId": actor.ID}
			case "delete-mailbox", "delete-user":
				if action == "delete-user" {
					path = "/api/admin/users/target"
				}
				method = http.MethodDelete
				body = map[string]any{"currentPassword": a.config().AdminPassword}
			}
			req := httptest.NewRequest(method, path, strings.NewReader(jsonEncode(body)))
			req.Header.Set("Content-Type", "application/json")
			cookie, err := a.insertSession(req, a.db, actor.ID)
			if err != nil {
				t.Fatal(err)
			}
			req.AddCookie(cookie)
			// Each instance has its own collectionMu. Bind the mailbox after preflight
			// on the first connection and before the mutation on the second.
			worker := interleaveBeforeTransaction(t, a, func() {
				bind := httptest.NewRequest(http.MethodPost, "/api/admin/domains/"+mb.DomainID+"/collection", strings.NewReader(jsonEncode(domainCollection{Enabled: true, TargetMailboxID: mb.ID})))
				bind.Header.Set("Content-Type", "application/json")
				bind.AddCookie(cookie)
				w := httptest.NewRecorder()
				a.Router().ServeHTTP(w, bind)
				if w.Code != http.StatusOK {
					t.Fatal("bind", w.Code)
				}
			})
			w := httptest.NewRecorder()
			worker.Router().ServeHTTP(w, req)
			if w.Code != http.StatusConflict {
				t.Errorf("mutation status %d, want 409", w.Code)
			}
			var count int
			err = a.db.QueryRow(`SELECT COUNT(*) FROM domain_collections c JOIN mailboxes m ON m.id=c.target_mailbox_id JOIN users u ON u.id=m.user_id
 WHERE c.domain_id=? AND m.id=? AND m.status='active' AND u.id='target' AND u.disabled=0`, mb.DomainID, mb.ID).Scan(&count)
			if err != nil || count != 1 {
				t.Fatal("collection target changed", count, err)
			}
		})
	}
}
