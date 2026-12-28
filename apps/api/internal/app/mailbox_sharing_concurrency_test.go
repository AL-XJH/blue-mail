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

func TestMailboxShareWritesRecheckAuthorization(t *testing.T) {
	for _, tc := range []struct {
		action, change string
		want           int
	}{
		{"create", "logout", 401}, {"update", "logout", 401}, {"revoke", "logout", 401}, {"leave", "logout", 401},
		{"leave", "permissions", 403}, {"create", "permissions", 400}, {"revive", "disabled", 400},
	} {
		t.Run(tc.action+"/"+tc.change, func(t *testing.T) {
			a := newTestApp(t)
			owner, mb := defaultAdminUserAndMailbox(t, a)
			group := seedAdminTarget(t, a, 1)[0]
			path, method, actor := "/api/me/mailbox-shares", http.MethodPost, owner.ID
			payload := map[string]any{"scope": "all", "expiresInDays": 7}
			wantShares := 1
			if tc.action == "create" {
				wantShares = 0
				payload["mailboxId"], payload["sharedWithUserId"] = mb.ID, "target"
			} else {
				path += "/shared"
				payload["version"] = 1
				var revoked any
				if tc.action == "revive" {
					revoked = queueTimestamp(a.now())
				}
				if _, err := a.db.Exec("INSERT INTO mailbox_shares(id,mailbox_id,owner_user_id,shared_with_user_id,scope,created_at,updated_at,revoked_at) VALUES('shared',?,?,'target','all','','',?)", mb.ID, owner.ID, revoked); err != nil {
					t.Fatal(err)
				}
				if tc.action == "revoke" || tc.action == "leave" {
					method = http.MethodDelete
				}
				if tc.action == "leave" {
					path += "/leave"
					actor = "target"
				}
			}
			req := httptest.NewRequest(method, path, strings.NewReader(jsonEncode(payload)))
			req.Header.Set("Content-Type", "application/json")
			cookie, err := a.insertSession(req, a.db, actor)
			if err != nil {
				t.Fatal(err)
			}
			req.AddCookie(cookie)
			worker := interleaveBeforeTransaction(t, a, func() {
				var err error
				switch tc.change {
				case "logout":
					_, err = a.db.Exec("DELETE FROM sessions WHERE user_id=?", actor)
				case "permissions":
					_, err = a.db.Exec("UPDATE permission_groups SET permissions_json=? WHERE id=?", encodePermissions([]string{PermissionMailAccess}), group)
				case "disabled":
					_, err = a.db.Exec("UPDATE users SET disabled=1 WHERE id='target'")
				}
				if err != nil {
					t.Fatal(err)
				}
			})
			w := httptest.NewRecorder()
			worker.Router().ServeHTTP(w, req)
			if w.Code != tc.want {
				t.Errorf("got %d, want %d", w.Code, tc.want)
			}
			for query, want := range map[string]int{"SELECT COUNT(*) FROM mailbox_shares WHERE version=1": wantShares, "SELECT COUNT(*) FROM mailbox_share_audit_events": 0, "SELECT COUNT(*) FROM user_notifications": 0} {
				var n int
				if err := a.db.QueryRow(query).Scan(&n); err != nil || n != want {
					t.Errorf("%s got %d want %d err=%v", query, n, want, err)
				}
			}
		})
	}
}
