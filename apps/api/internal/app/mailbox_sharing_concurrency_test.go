package app

import (
	"database/sql"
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

func TestMailboxShareGrantRequiresAudit(t *testing.T) {
	for _, action := range []string{"create", "restore", "update"} {
		t.Run(action, func(t *testing.T) {
			a := newTestApp(t)
			owner, mb := defaultAdminUserAndMailbox(t, a)
			seedAdminTarget(t, a, 1)
			path := "/api/me/mailbox-shares"
			payload := map[string]any{"scope": "all", "allowAttachments": true, "mailboxId": mb.ID, "sharedWithUserId": "target"}
			if action != "create" {
				var revoked any
				if action == "restore" {
					revoked = queueTimestamp(a.now())
				} else {
					path += "/shared"
					payload = map[string]any{"scope": "all", "version": 1, "allowAttachments": true}
				}
				if _, err := a.db.Exec("INSERT INTO mailbox_shares(id,mailbox_id,owner_user_id,shared_with_user_id,scope,include_starred,allow_attachments,revoked_at,created_at,updated_at) VALUES('shared',?,?,'target','custom',1,0,?,'','')", mb.ID, owner.ID, revoked); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := a.db.Exec("CREATE TRIGGER audit_failure BEFORE INSERT ON mailbox_share_audit_events BEGIN SELECT RAISE(ABORT,'audit unavailable'); END"); err != nil {
				t.Fatal(err)
			}
			req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(jsonEncode(payload)))
			req.Header.Set("Content-Type", "application/json")
			cookie, err := a.insertSession(req, a.db, owner.ID)
			if err != nil {
				t.Fatal(err)
			}
			req.AddCookie(cookie)
			w := httptest.NewRecorder()
			a.Router().ServeHTTP(w, req)
			if w.Code != http.StatusInternalServerError {
				t.Errorf("status %d", w.Code)
			}
			var grants, notifications int
			if err := a.db.QueryRow("SELECT (SELECT COUNT(*) FROM mailbox_shares WHERE version<>1 OR scope='all' OR allow_attachments=1), (SELECT COUNT(*) FROM user_notifications WHERE user_id='target')").Scan(&grants, &notifications); err != nil || grants != 0 || notifications != 0 {
				t.Fatal(grants, notifications, err)
			}
		})
	}
}

func TestMailboxShareAccessAuditRetry(t *testing.T) {
	a := newTestApp(t)
	req := sharedLabelRequest(t, a)
	if _, err := a.db.Exec("CREATE TRIGGER audit_failure BEFORE INSERT ON mailbox_share_audit_events BEGIN SELECT RAISE(ABORT,'audit unavailable'); END"); err != nil {
		t.Fatal(err)
	}
	check := func(want int) {
		t.Helper()
		if _, err := a.mailboxReadAccessForRequest(req); err != nil {
			t.Fatal(err)
		}
		var stamps, events int
		if err := a.db.QueryRow("SELECT COUNT(last_accessed_at),(SELECT COUNT(*) FROM mailbox_share_audit_events WHERE share_id='share' AND event='accessed') FROM mailbox_shares WHERE id='share'").Scan(&stamps, &events); err != nil || stamps != want || events != want {
			t.Errorf("stamps=%d events=%d want=%d err=%v", stamps, events, want, err)
		}
	}
	check(0)
	if _, err := a.db.Exec("DROP TRIGGER audit_failure"); err != nil {
		t.Fatal(err)
	}
	check(1)
	check(1)
}

func TestMailboxShareListUsesOneSnapshot(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	owner, _ := defaultAdminUserAndMailbox(t, a)
	seedShareScopes(t, a)
	if _, err := a.db.Exec("INSERT INTO mailbox_share_folders VALUES('share','f000'); INSERT INTO mailbox_share_labels VALUES('share','l000')"); err != nil {
		t.Fatal(err)
	}
	// Another WAL connection replaces both lists after the version was read.
	reader := cloneTestApp(a)
	connector := &mailQueryConnector{inner: a.db.Driver(), dsn: sqliteDSN(a.config().DBPath), beforeQuery: func(n int64) {
		if n != 2 {
			return
		}
		if _, err := a.db.Exec(`BEGIN;
    UPDATE mailbox_shares SET version=version+1 WHERE id='share';
    UPDATE mailbox_share_folders SET folder_id='f001' WHERE share_id='share';
    UPDATE mailbox_share_labels SET label_id='l001' WHERE share_id='share';
    COMMIT`); err != nil {
			t.Fatal(err)
		}
	}}
	reader.db = sql.OpenDB(connector)
	reader.db.SetMaxOpenConns(1)
	defer reader.db.Close()
	for i, suffix := range []string{"000", "001"} {
		req := benchHandlerReq(t, owner, "/api/me/mailbox-shares")
		w := httptest.NewRecorder()
		reader.handleListMailboxShares(w, req)
		var out struct{ Items []MailboxShare }
		if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &out) != nil || len(out.Items) != 1 {
			t.Fatal(w.Code)
		}
		got := out.Items[0]
		if got.Version != i+1 || len(got.FolderIDs) != 1 || got.FolderIDs[0] != "f"+suffix || len(got.LabelIDs) != 1 || got.LabelIDs[0] != "l"+suffix {
			t.Errorf("read %d: version=%d folders=%v labels=%v", i, got.Version, got.FolderIDs, got.LabelIDs)
		}
	}
}

func TestMailboxShareReadbackFailureRollsBackGrant(t *testing.T) {
	a := newTestApp(t)
	owner, mb := defaultAdminUserAndMailbox(t, a)
	seedAdminTarget(t, a, 1)
	// An all-mail grant doesn't write labels. Fail only the response readback.
	if _, err := a.db.Exec("DROP TABLE mailbox_share_labels"); err != nil {
		t.Fatal(err)
	}
	req := adminMutationRequest(owner, "/api/me/mailbox-shares", jsonEncode(map[string]any{"mailboxId": mb.ID, "sharedWithUserId": "target", "scope": "all"}))
	cookie, err := a.insertSession(req, a.db, owner.ID)
	if err != nil {
		t.Fatal(err)
	}
	req.AddCookie(cookie)
	w := httptest.NewRecorder()
	a.handleCreateMailboxShare(w, req)
	var shares, events, notifications int
	if err := a.db.QueryRow(`SELECT (SELECT COUNT(*) FROM mailbox_shares), (SELECT COUNT(*) FROM mailbox_share_audit_events), (SELECT COUNT(*) FROM user_notifications WHERE user_id='target')`).Scan(&shares, &events, &notifications); err != nil || w.Code != http.StatusInternalServerError || shares+events+notifications != 0 {
		t.Fatal(w.Code, shares, events, notifications, err)
	}
}

func TestMailboxShareWritesRejectRevokedSession(t *testing.T) {
	for _, action := range []string{"create", "update", "revoke", "leave"} {
		t.Run(action, func(t *testing.T) {
			a := newTestApp(t)
			owner, box := defaultAdminUserAndMailbox(t, a)
			seedAdminTarget(t, a, 1)
			path, method, actor := "/api/me/mailbox-shares", http.MethodPost, owner.ID
			body := jsonEncode(map[string]any{"mailboxId": box.ID, "sharedWithUserId": "target", "scope": "all"})
			wantShares := 0
			if action != "create" {
				wantShares = 1
				if _, err := a.db.Exec("INSERT INTO mailbox_shares(id,mailbox_id,owner_user_id,shared_with_user_id,scope,created_at,updated_at) VALUES('shared',?,?,'target','all','','')", box.ID, owner.ID); err != nil {
					t.Fatal(err)
				}
				path += "/shared"
				body = `{"scope":"custom","includeStarred":true,"version":1}`
				switch action {
				case "revoke":
					method, body = http.MethodDelete, ""
				case "leave":
					path, method, actor, body = path+"/leave", http.MethodDelete, "target", ""
				}
			}
			req := httptest.NewRequest(method, path, strings.NewReader(body))
			req.Header.Set("Content-Type", "application/json")
			cookie, err := a.insertSession(req, a.db, actor)
			if err != nil {
				t.Fatal(err)
			}
			req.AddCookie(cookie)
			worker := interleaveBeforeTransaction(t, a, func() {
				if _, err := a.db.Exec("DELETE FROM sessions WHERE token_hash=?", hashToken(cookie.Value)); err != nil {
					t.Fatal(err)
				}
			})
			w := httptest.NewRecorder()
			worker.Router().ServeHTTP(w, req)
			if w.Code != http.StatusUnauthorized || w.Header().Get("X-BlueMail-Session") != "expired" {
				t.Errorf("unexpected response %d: %s", w.Code, w.Body.String())
			}
			var shares, changes, events, notifications int
			err = a.db.QueryRow(`SELECT (SELECT COUNT(*) FROM mailbox_shares), (SELECT COUNT(*) FROM mailbox_shares WHERE version<>1 OR revoked_at IS NOT NULL OR left_at IS NOT NULL), (SELECT COUNT(*) FROM mailbox_share_audit_events), (SELECT COUNT(*) FROM user_notifications)`).Scan(&shares, &changes, &events, &notifications)
			if err != nil || shares != wantShares || changes+events+notifications != 0 {
				t.Fatalf("shares=%d changes=%d events=%d notifications=%d err=%v", shares, changes, events, notifications, err)
			}
		})
	}
}

func TestMailboxShareWritesRollBackWhenSessionExpires(t *testing.T) {
	a, counts := countedAdminApp(t)
	owner, box := defaultAdminUserAndMailbox(t, a)
	seedAdminTarget(t, a, 1)
	call := sessionWriteRequests(t, a, counts, owner.ID)
	body := jsonEncode(map[string]any{"mailboxId": box.ID, "sharedWithUserId": "target", "scope": "all"})
	call(http.MethodPost, "/api/me/mailbox-shares", body, true)
	var n int
	if err := a.db.QueryRow(`SELECT (SELECT COUNT(*) FROM mailbox_shares)+(SELECT COUNT(*) FROM mailbox_share_audit_events)+(SELECT COUNT(*) FROM user_notifications)`).Scan(&n); err != nil || n != 0 {
		t.Fatal("persisted share side effects", n, err)
	}
	if w := call(http.MethodPost, "/api/me/mailbox-shares", body, false); w.Code != http.StatusCreated {
		t.Fatal(w.Code, w.Body.String())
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
