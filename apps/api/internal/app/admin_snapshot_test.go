package app

import (
	"database/sql"
	"encoding/json"
	"net/http/httptest"
	"testing"
)

// Commit on a second SQLite WAL connection between two queries of the handler.
func adminSnapshotReader(t *testing.T, a *App, before int64, change func()) *App {
	t.Helper()
	reader := cloneTestApp(a)
	reader.db = sql.OpenDB(&mailQueryConnector{inner: a.db.Driver(), dsn: sqliteDSN(a.config().DBPath), beforeQuery: func(n int64) {
		if n == before {
			change()
		}
	}})
	reader.db.SetMaxOpenConns(1)
	t.Cleanup(func() { reader.db.Close() })
	return reader
}

func TestAdminListUsersMembershipSnapshot(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	actor, _ := defaultAdminUserAndMailbox(t, a)
	group := seedAdminTarget(t, a, 1)[0]
	reader := adminSnapshotReader(t, a, 2, func() {
		if _, err := a.db.Exec("DELETE FROM user_permission_groups WHERE user_id='target'"); err != nil {
			t.Fatal(err)
		}
	})
	for i := range 2 {
		req := benchHandlerReq(t, actor, "/api/admin/users?limit=1&groupId="+group)
		w := httptest.NewRecorder()
		reader.handleListUsers(w, req)
		var page struct{ Items []AdminUser }
		if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &page) != nil || len(page.Items) != 1-i {
			t.Fatalf("read %d: status=%d items=%d", i, w.Code, len(page.Items))
		}
		if i == 0 {
			item := page.Items[0]
			if item.ID != "target" || len(item.PermissionGroupIDs) != 1 || item.PermissionGroupIDs[0] != group || !userHasPermission(&item.User, PermissionUsersView) {
				t.Errorf("filtered by %s but got groups %v", group, item.PermissionGroupIDs)
			}
		}
	}
}

func TestAdminMessagesFolderRenameSnapshot(t *testing.T) {
	a, _, box := newAdminPaginationTest(t)
	id, err := a.ensureFolder(t.Context(), box.ID, "Before")
	if err != nil {
		t.Fatal(err)
	}
	insertAdminPaginationMessages(t, a, box.ID, id, a.now(), 1, "original")
	reader := adminSnapshotReader(t, a, 2, func() {
		if _, err := a.db.Exec("UPDATE folders SET name='After' WHERE id=?", id); err != nil {
			t.Fatal(err)
		}
	})
	for i, name := range []string{"Before", "Before", "After"} {
		w := httptest.NewRecorder()
		req := httptest.NewRequest("GET", "/api/admin/messages?mailboxId="+box.ID+"&folder="+name, nil)
		reader.handleAdminMessages(w, req)
		var page mailMessagePage
		if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &page) != nil {
			t.Fatal(w.Code)
		}
		if i == 1 {
			if len(page.Items) != 0 {
				t.Error("renamed folder still matched the original name")
			}
			continue
		}
		if len(page.Items) != 1 || page.Items[0].Folder != name || page.Items[0].FolderID != id {
			t.Errorf("read %d did not match its folder filter", i)
		}
	}
}
