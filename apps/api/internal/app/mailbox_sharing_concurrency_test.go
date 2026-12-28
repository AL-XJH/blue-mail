package app

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestMailboxShareGrantCannotOutliveTransfer(t *testing.T) {
	for _, scenario := range []string{"create", "renew", "revive", "unchanged"} {
		t.Run(scenario, func(t *testing.T) {
			a := newTestApp(t)
			owner, mb := defaultAdminUserAndMailbox(t, a)
			seedAdminTarget(t, a, 1)
			if _, err := a.db.Exec("INSERT INTO users(id,email,display_name,role,password_hash,created_at,updated_at) VALUES('next','next@example.test','Next','user','unused','','')"); err != nil {
				t.Fatal(err)
			}
			path := "/api/me/mailbox-shares"
			payload := map[string]any{"scope": "all", "expiresInDays": 7}
			if scenario == "create" || scenario == "unchanged" {
				payload["mailboxId"], payload["sharedWithUserId"] = mb.ID, "target"
			} else {
				var revoked any
				if scenario == "revive" {
					revoked = queueTimestamp(a.now())
				}
				if _, err := a.db.Exec("INSERT INTO mailbox_shares(id,mailbox_id,owner_user_id,shared_with_user_id,scope,created_at,updated_at,revoked_at) VALUES('shared',?,?,'target','all','','',?)", mb.ID, owner.ID, revoked); err != nil {
					t.Fatal(err)
				}
				path += "/shared"
				payload["version"] = 1
			}
			req := httptest.NewRequest("POST", path, strings.NewReader(jsonEncode(payload)))
			req.Header.Set("Content-Type", "application/json")
			cookie, err := a.insertSession(req, a.db, owner.ID)
			if err != nil {
				t.Fatal(err)
			}
			req.AddCookie(cookie)
			instance := interleaveBeforeTransaction(t, a, func() {
				if scenario == "unchanged" {
					return
				}
				transfer := httptest.NewRequest("POST", "/api/admin/mailboxes/"+mb.ID, strings.NewReader(jsonEncode(map[string]string{"userId": "next"})))
				transfer.Header.Set("Content-Type", "application/json")
				transfer.AddCookie(cookie)
				w := httptest.NewRecorder()
				a.Router().ServeHTTP(w, transfer)
				if w.Code != http.StatusOK {
					t.Fatalf("transfer: %d %s", w.Code, w.Body.String())
				}
			})
			w := httptest.NewRecorder()
			instance.Router().ServeHTTP(w, req)
			want, active := http.StatusNotFound, 0
			if scenario == "unchanged" {
				want, active = http.StatusCreated, 1
			}
			if w.Code != want {
				t.Fatalf("status %d want %d: %s", w.Code, want, w.Body.String())
			}
			for _, q := range []string{"SELECT COUNT(*) FROM mailbox_shares WHERE revoked_at IS NULL", "SELECT COUNT(*) FROM mailbox_share_audit_events", "SELECT COUNT(*) FROM user_notifications WHERE user_id='target'"} {
				var n int
				if err := a.db.QueryRow(q).Scan(&n); err != nil || n != active {
					t.Fatal(q, n, err)
				}
			}
			if scenario == "renew" {
				var version int
				if err := a.db.QueryRow("SELECT version FROM mailbox_shares WHERE id='shared'").Scan(&version); err != nil || version != 2 {
					t.Fatal("revocation did not advance version", version, err)
				}
			}
		})
	}
}

func TestMailboxShareRemovalRejectsReplacedGrant(t *testing.T) {
	for _, action := range []string{"revoke", "leave"} {
		t.Run(action, func(t *testing.T) {
			a := newTestApp(t)
			owner, mb := defaultAdminUserAndMailbox(t, a)
			seedAdminTarget(t, a, 1)
			if _, err := a.db.Exec("INSERT INTO mailbox_shares(id,mailbox_id,owner_user_id,shared_with_user_id,scope,created_at,updated_at) VALUES('shared',?,?,'target','all','','')", mb.ID, owner.ID); err != nil {
				t.Fatal(err)
			}
			path, actor := "/api/me/mailbox-shares/shared", owner.ID
			if action == "leave" {
				path += "/leave"
				actor = "target"
			}
			req := httptest.NewRequest("DELETE", path, nil)
			cookie, err := a.insertSession(req, a.db, actor)
			if err != nil {
				t.Fatal(err)
			}
			req.AddCookie(cookie)
			instance := interleaveBeforeTransaction(t, a, func() {
				if _, err := a.db.Exec("UPDATE mailbox_shares SET version=version+2,allow_attachments=0 WHERE id='shared'"); err != nil {
					t.Fatal(err)
				}
			})
			w := httptest.NewRecorder()
			instance.Router().ServeHTTP(w, req)
			var n int
			if err := a.db.QueryRow("SELECT COUNT(*) FROM mailbox_shares WHERE id='shared' AND version=3 AND revoked_at IS NULL AND left_at IS NULL").Scan(&n); err != nil || n != 1 || w.Code != http.StatusConflict {
				t.Fatal("replacement changed", w.Code, n, err)
			}
		})
	}
}

func TestMailboxShareExpiryDuringSave(t *testing.T) {
	for _, scenario := range []string{"create", "keep", "replace", "permanent"} {
		t.Run(scenario, func(t *testing.T) {
			a := newTestApp(t)
			owner, mb := defaultAdminUserAndMailbox(t, a)
			seedAdminTarget(t, a, 1)
			now := a.now().UTC()
			deadline := now.Add(time.Minute)
			path := "/api/me/mailbox-shares"
			payload := map[string]any{"scope": "all", "allowAttachments": false}
			original := deadline
			if scenario == "create" {
				payload["mailboxId"], payload["sharedWithUserId"] = mb.ID, "target"
				payload["expiresAt"] = queueTimestamp(deadline)
			} else {
				path += "/shared"
				payload["version"] = 1
				switch scenario {
				case "replace":
					original = deadline.Add(time.Hour)
					payload["expiresAt"] = queueTimestamp(deadline)
				case "permanent":
					payload["expiresInDays"] = 0
				}
				if _, err := a.db.Exec("INSERT INTO mailbox_shares(id,mailbox_id,owner_user_id,shared_with_user_id,scope,allow_attachments,expires_at,created_at,updated_at) VALUES('shared',?,?,'target','all',1,?,'','')", mb.ID, owner.ID, queueTimestamp(original)); err != nil {
					t.Fatal(err)
				}
			}
			req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(jsonEncode(payload)))
			req.Header.Set("Content-Type", "application/json")
			cookie, err := a.insertSession(req, a.db, owner.ID)
			if err != nil {
				t.Fatal(err)
			}
			req.AddCookie(cookie)
			instance := interleaveBeforeTransaction(t, a, func() { now = deadline })
			instance.setNow(func() time.Time { return now })
			w := httptest.NewRecorder()
			instance.Router().ServeHTTP(w, req)
			want, events := http.StatusBadRequest, 0
			if scenario == "permanent" {
				want, events = http.StatusOK, 1
			}
			if w.Code != want {
				t.Errorf("status %d want %d: %s", w.Code, want, w.Body.String())
			}
			for _, q := range []string{"SELECT COUNT(*) FROM mailbox_share_audit_events", "SELECT COUNT(*) FROM user_notifications WHERE user_id='target'"} {
				var n int
				if err := a.db.QueryRow(q).Scan(&n); err != nil || n != events {
					t.Error(q, n, err)
				}
			}
			if scenario == "create" {
				var n int
				if err := a.db.QueryRow("SELECT COUNT(*) FROM mailbox_shares").Scan(&n); err != nil || n != 0 {
					t.Fatal("shares", n, err)
				}
				return
			}
			share, err := a.mailboxShareByID(t.Context(), "shared", owner.ID)
			if err != nil {
				t.Fatal(err)
			}
			if scenario == "permanent" {
				if share.Version != 2 || share.ExpiresAt != nil || share.AllowAttachments {
					t.Fatalf("permanent share: %+v", share)
				}
			} else if share.Version != 1 || share.ExpiresAt == nil || !share.ExpiresAt.Equal(original) || !share.AllowAttachments {
				t.Fatalf("original share changed: %+v", share)
			}
		})
	}
}

func TestMailboxShareScopeReceiptBeforeCommit(t *testing.T) {
	a := newTestApp(t)
	owner, mb := defaultAdminUserAndMailbox(t, a)
	seedShareScopes(t, a)
	if _, err := a.db.Exec("DELETE FROM mailbox_shares"); err != nil {
		t.Fatal(err)
	}
	path := "/api/me/mailbox-shares"
	payload := map[string]any{"mailboxId": mb.ID, "sharedWithUserId": "viewer", "scope": "custom", "folderIds": []string{"f003", "f001"}, "labelIds": []string{"l002"}}
	cookie, err := a.insertSession(httptest.NewRequest("GET", "/", nil), a.db, owner.ID)
	if err != nil {
		t.Fatal(err)
	}
	save := func(want int) MailboxShare {
		t.Helper()
		req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(jsonEncode(payload)))
		req.Header.Set("Content-Type", "application/json")
		req.AddCookie(cookie)
		w := httptest.NewRecorder()
		a.Router().ServeHTTP(w, req)
		var item MailboxShare
		if w.Code != want || json.Unmarshal(w.Body.Bytes(), &item) != nil {
			t.Fatalf("save %s: %d %s", path, w.Code, w.Body.String())
		}
		return item
	}
	// Simulate a changed selection after the scope inserts, before the receipt.
	for i := range 2 {
		if _, err := a.db.Exec("CREATE TRIGGER change_scope AFTER INSERT ON user_notifications BEGIN UPDATE mailbox_share_labels SET label_id='l099'; END"); err != nil {
			t.Fatal(err)
		}
		save(http.StatusConflict)
		for _, table := range []string{"mailbox_shares", "user_notifications", "mailbox_share_audit_events", "mailbox_share_labels"} {
			var n int
			if err := a.db.QueryRow("SELECT count(*) FROM " + table).Scan(&n); err != nil || n != i {
				t.Fatalf("%s: n=%d err=%v", table, n, err)
			}
		}
		if _, err := a.db.Exec("DROP TRIGGER change_scope"); err != nil {
			t.Fatal(err)
		}
		if i == 0 {
			item := save(http.StatusCreated)
			if item.Version != 1 || strings.Join(item.FolderIDs, ",") != "f001,f003" || strings.Join(item.LabelIDs, ",") != "l002" {
				t.Fatalf("receipt: %+v", item)
			}
			path += "/" + item.ID
			payload = map[string]any{"version": 1, "scope": "custom", "labelIds": []string{"l003"}}
		} else {
			item := save(http.StatusOK)
			if item.Version != 2 || len(item.FolderIDs) != 0 || strings.Join(item.LabelIDs, ",") != "l003" {
				t.Fatalf("receipt: %+v", item)
			}
		}
	}
}

func TestMailboxShareRemovalReviewedVersion(t *testing.T) {
	a := newTestApp(t)
	owner := seedExpiringShares(t, a, 2)
	if _, err := a.db.Exec("UPDATE mailbox_shares SET version=3"); err != nil {
		t.Fatal(err)
	}
	for _, action := range []struct{ actor, path string }{
		{owner, "/api/me/mailbox-shares/share-view1"},
		{"view2", "/api/me/mailbox-shares/share-view2/leave"},
	} {
		cookie, err := a.insertSession(httptest.NewRequest("GET", "/", nil), a.db, action.actor)
		if err != nil {
			t.Fatal(err)
		}
		remove := func(query string, want int) {
			t.Helper()
			req := httptest.NewRequest(http.MethodDelete, action.path+"?"+query, nil)
			req.AddCookie(cookie)
			w := httptest.NewRecorder()
			a.Router().ServeHTTP(w, req)
			if w.Code != want {
				t.Fatalf("%s %s got %d %s", action.path, query, w.Code, w.Body.String())
			}
		}
		for _, q := range []string{"version=0", "version=", "version=3&version=3", "version=-1", "version=3;version=1", "version=unknown", "version=99999999999999999999"} {
			remove(q, 400)
		}
		remove("version=2", 409)
		remove("version=3", 200)
		remove("version=3", 409)
	}
	for _, q := range []string{"SELECT count(*) FROM mailbox_shares WHERE version=4 AND (revoked_at IS NOT NULL OR left_at IS NOT NULL)", "SELECT count(*) FROM user_notifications", "SELECT count(*) FROM mailbox_share_audit_events"} {
		var n int
		if err := a.db.QueryRow(q).Scan(&n); err != nil || n != 2 {
			t.Fatal(q, n, err)
		}
	}
}
