package app

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestReorderMailFoldersBatchRollback(t *testing.T) {
	a := newTestApp(t)
	user, mb := defaultAdminUserAndMailbox(t, a)
	const size = 501
	ids := make([]string, size)
	tx, err := a.db.BeginTx(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	for i := range ids {
		id := fmt.Sprintf("batch-%03d", i)
		ids[size-1-i] = id
		if _, err := tx.Exec(`INSERT INTO folders(id,mailbox_id,name,role,sort_order,created_at) VALUES(?,?,?,?,1,'')`, id, mb.ID, id, id); err != nil {
			t.Fatal(err)
		}
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	check := func(wantCode, wantUnchanged int) {
		t.Helper()
		r := adminMutationRequest(user, "/api/mail/folders/reorder?mailboxId="+mb.ID, jsonEncode(map[string][]string{"folderIds": ids}))
		w := httptest.NewRecorder()
		a.handleReorderMailFolders(w, r)
		if w.Code != wantCode {
			t.Fatalf("HTTP %d, want %d", w.Code, wantCode)
		}
		var unchanged int
		if err := a.db.QueryRow("SELECT COUNT(*) FROM folders WHERE mailbox_id=? AND id LIKE 'batch-%' AND sort_order=1", mb.ID).Scan(&unchanged); err != nil || unchanged != wantUnchanged {
			t.Fatalf("unchanged folders=%d, want %d, err=%v", unchanged, wantUnchanged, err)
		}
	}
	// ID 倒序提交，首项按 ID 取锁时在第二批。
	last := ids[0]
	ids[0] = "missing"
	check(http.StatusBadRequest, size)
	ids[0] = last
	check(http.StatusOK, 0)
}

func TestReorderMailFoldersExternalDatabases(t *testing.T) {
	for _, driver := range []string{databaseDriverMySQL, databaseDriverPostgres} {
		t.Run(driver, func(t *testing.T) {
			a := labelFixture(t, driver)
			for i, id := range []string{"one", "two", "three"} {
				if _, err := a.db.Exec(`INSERT INTO folders(id,mailbox_id,name,role,sort_order,created_at) VALUES(?,'a',?,?,?,'')`,
					id, id, id, customFolderDefaultSortOrderBase+i+1); err != nil {
					t.Fatal(err)
				}
			}
			check := func(step, body string, wantCode int, want [3]int) {
				t.Helper()
				r := adminMutationRequest(&User{ID: "u"}, "/api/mail/folders/reorder?mailboxId=a", body)
				w := httptest.NewRecorder()
				a.handleReorderMailFolders(w, r)
				if w.Code != wantCode {
					t.Errorf("%s: HTTP %d, want %d", step, w.Code, wantCode)
				}
				for i, id := range []string{"one", "two", "three"} {
					var got int
					if err := a.db.QueryRow("SELECT sort_order FROM folders WHERE id=?", id).Scan(&got); err != nil {
						t.Fatal(err)
					}
					if got != want[i] {
						t.Errorf("%s: %s position %d, want %d", step, id, got, want[i])
					}
				}
			}
			const swap = `{"folderIds":["two","one","three"]}`
			const base = customFolderDefaultSortOrderBase
			swapped := [3]int{base + 2, base + 1, base + 3}
			check("unchanged last folder", swap, http.StatusOK, swapped)
			check("retry", swap, http.StatusOK, swapped)
			check("missing folder", `{"folderIds":["one","missing"]}`, http.StatusBadRequest, swapped)
			const partial = `{"folders":[{"id":"one","sortOrder":500},{"id":"two","sortOrder":800}]}`
			explicit := [3]int{500, 800, base + 3}
			check("partial", partial, http.StatusOK, explicit)
			check("partial retry", partial, http.StatusOK, explicit)
		})
	}
}
