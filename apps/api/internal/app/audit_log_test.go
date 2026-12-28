package app

import (
	"context"
	"database/sql"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"
)

const auditLogsURL = "/api/admin/audit-logs"

func readAuditPage(t *testing.T, client *testClient, query string) adminAuditPage {
	t.Helper()
	var page adminAuditPage
	if code := client.do("GET", auditLogsURL+"?"+query, nil, &page); code != http.StatusOK || page.Items == nil {
		t.Fatalf("audit query %q: status=%d page=%+v", query, code, page)
	}
	return page
}

func TestAdminAuditPages(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	ts := httptest.NewServer(a.Router())
	defer ts.Close()
	admin := loginAs(t, ts, "admin@blue-mail.local", "ChangeMe123!")
	query := "action=user.update&actorId=operator&targetId=subject&source=session&from=2026-02-01&to=2026-02-01&limit=2"
	if page := readAuditPage(t, admin, query); len(page.Items) != 0 || page.NextCursor != "" {
		t.Fatalf("first read: %+v", page)
	}
	now := time.Date(2026, 2, 1, 0, 0, 0, 0, time.UTC)
	a.setNow(func() time.Time { return now })
	actor := &User{ID: "operator", Role: "user", Permissions: []string{PermissionUsersUpdate}}
	req := httptest.NewRequest("POST", "/ignored?token=secret", nil)
	ctx, cancel := context.WithCancel(context.WithValue(req.Context(), userContextKey, actor))
	cancel()
	req = req.WithContext(ctx)
	req.RemoteAddr = "192.0.2.31:4711"
	a.auditAdmin(req, "user.update", "subject", "role")
	now = now.Add(time.Nanosecond)
	a.auditAdmin(req, "user.update", "subject", "disabled")
	a.auditAdmin(req, "user.update", "subject", "permissionGroupIds")
	a.auditAdmin(req, "user.update", "other")
	a.auditAdmin(req, "user.delete", "subject")
	a.recordAdminEvents(req, &User{ID: "other", Role: "admin"}, "session", adminAuditEvent{action: "user.update", targetID: "subject"})
	a.recordAdminEvents(req, actor, "api_token", adminAuditEvent{action: "user.update", targetID: "subject"})
	a.recordAdminEvents(req, &User{ID: "ordinary", Role: "user"}, "session", adminAuditEvent{action: "user.update", targetID: "subject"})
	now = now.Add(24 * time.Hour)
	a.auditAdmin(req, "user.update", "subject")
	now = now.Add(-24 * time.Hour)
	first := readAuditPage(t, admin, query)
	if len(first.Items) != 2 || first.NextCursor == "" || first.Items[0].Fields[0] != "permissionGroupIds" || first.Items[1].Fields[0] != "disabled" {
		t.Fatalf("first page: %+v", first)
	}
	ref := first.Items[0].ClientRef
	if len(ref) != 16 || strings.Contains(jsonEncode(first), "192.0.2.31") || first.Items[0].ActorRole != "user" {
		t.Fatalf("unexpected actor metadata: %+v", first)
	}
	// Insertion at the same instant must not shift a following page.
	a.auditAdmin(req, "user.update", "subject", "displayName")
	second := readAuditPage(t, admin, query+"&cursor="+url.QueryEscape(first.NextCursor))
	if len(second.Items) != 1 || second.NextCursor != "" || second.Items[0].Fields[0] != "role" {
		t.Fatalf("second page: %+v", second)
	}
	exact := readAuditPage(t, admin, "clientRef="+ref+"&to=2026-02-01T08:00:00%2B08:00")
	if len(exact.Items) != 1 || exact.Items[0].ID != second.Items[0].ID {
		t.Fatalf("time boundary: %+v", exact)
	}
	if got := readAuditPage(t, admin, "actorId=ordinary"); len(got.Items) != 0 {
		t.Fatalf("ordinary user recorded: %+v", got)
	}
	if got := readAuditPage(t, admin, "actorId="+url.QueryEscape("operator' OR '1'='1")); len(got.Items) != 0 {
		t.Fatal("filter did not match literally")
	}
}

func TestAdminAuditAccessAndValidation(t *testing.T) {
	a := newTestApp(t)
	ts := httptest.NewServer(a.Router())
	defer ts.Close()
	guest := &testClient{t: t, server: ts}
	if code := guest.do("GET", auditLogsURL, nil, nil); code != 401 {
		t.Fatalf("anonymous status=%d", code)
	}
	admin := loginAs(t, ts, "admin@blue-mail.local", "ChangeMe123!")
	group := createPermissionGroupAsAdmin(t, admin, "support", []string{PermissionSettingsView, PermissionUsersView})
	email := "support@blue-mail.local"
	id := createUserWithGroups(t, admin, email, []string{group})
	support := loginAs(t, ts, email, "Password123!")
	if code := support.do("GET", auditLogsURL, nil, nil); code != 403 {
		t.Fatalf("delegated status=%d", code)
	}
	if _, err := a.db.Exec("DELETE FROM user_permission_groups WHERE user_id=?", id); err != nil {
		t.Fatal(err)
	}
	if code := support.do("GET", auditLogsURL, nil, nil); code != 403 {
		t.Fatalf("ordinary status=%d", code)
	}
	for _, q := range []string{"limit=0", "limit=101", "limit=9999999999999999999999", "actorId=a&actorId=b", "targetId=x%00", "action=%ZZ", "source=", "unknown=1", "from=yesterday", "from=2026-02-02&to=2026-02-01", "cursor=123", "cursor=bad", "cursor=" + encodeSendQueueCursor(time.Now(), "bad")} {
		if code := admin.do("GET", auditLogsURL+"?"+q, nil, nil); code != 400 {
			t.Errorf("query %q status=%d", q, code)
		}
	}
	req := httptest.NewRequest("GET", auditLogsURL, nil)
	req.AddCookie(admin.cookie)
	w := httptest.NewRecorder()
	a.Router().ServeHTTP(w, req)
	if w.Code != 200 || w.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("status=%d headers=%v", w.Code, w.Header())
	}
}

func TestAdminAuditExternalStoreIsolation(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	// Exercise the PostgreSQL ON CONFLICT form against SQLite's compatible
	// system_settings table and an actual independently reopened SQLite journal.
	a.updateConfig(func(c *Config) { c.DBDriver = databaseDriverPostgres })
	ctx := t.Context()
	path, err := a.externalAuditPath(ctx)
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest("POST", "/", nil)
	a.recordAdminEvents(req, &User{ID: "admin", Role: "admin"}, "session", adminAuditEvent{action: "settings.update"})
	if info, err := os.Stat(path); err != nil || info.Mode().Perm()&0077 != 0 {
		t.Fatalf("unexpected store permissions: %v %v", info, err)
	}
	checkCount := func(want int) {
		t.Helper()
		err := a.withAdminAuditDB(ctx, func(db *sql.DB) error {
			var n int
			if err := db.QueryRow("SELECT count(*) FROM admin_audit_logs").Scan(&n); err != nil {
				return err
			}
			if n != want {
				t.Fatalf("journal count=%d want %d", n, want)
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	checkCount(1)
	if _, err := a.db.Exec("DELETE FROM system_settings WHERE key='adminAuditStoreId'"); err != nil {
		t.Fatal(err)
	}
	checkCount(0)
}
