package app

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
)

func TestExternalIMAPOrderExternalDatabases(t *testing.T) {
	for _, driver := range []string{databaseDriverPostgres, databaseDriverMySQL} {
		t.Run(driver, func(t *testing.T) {
			a := labelFixture(t, driver)
			ctx := t.Context()
			exec := func(query string, args ...any) {
				t.Helper()
				if _, err := a.db.ExecContext(ctx, query, args...); err != nil {
					t.Fatal(err)
				}
			}
			checkAccounts := func(db *App, want ...string) {
				t.Helper()
				for _, list := range []struct {
					path    string
					handler http.HandlerFunc
				}{
					{"/api/me/external-imap-accounts", db.handleListExternalIMAPAccounts},
					{"/api/mail/external-accounts", db.handleMailExternalAccounts},
				} {
					userCtx := context.WithValue(ctx, userContextKey, &User{ID: "u"})
					req := httptest.NewRequestWithContext(userCtx, http.MethodGet, list.path, nil)
					rec := httptest.NewRecorder()
					list.handler(rec, req)
					var body struct{ Items []ExternalIMAPAccount }
					if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &body) != nil {
						t.Errorf("GET %s: HTTP %d: %s", list.path, rec.Code, rec.Body)
						continue
					}
					var got []string
					for _, item := range body.Items {
						got = append(got, item.ID)
					}
					if !slices.Equal(got, want) {
						t.Errorf("GET %s: account IDs %v, want %v", list.path, got, want)
					}
				}
			}
			checkAccounts(a)
			account := insertExternalIMAPPendingTestAccount(t, a, "first", "u", "a")
			insertExternalIMAPPendingTestAccount(t, a, "second", "u", "b")
			exec("UPDATE external_imap_accounts SET name=id,created_at=id")
			for _, f := range []struct {
				id, name string
				order    int
			}{{"mirror-archive", "Archive", 30}, {"mirror-projects", "Projects", 40}} {
				exec("INSERT INTO folders(id,mailbox_id,name,role,sort_order,created_at) VALUES(?,'a',?,'',?,'')", f.id, f.name, f.order)
				exec("INSERT INTO external_imap_folder_states(account_id,remote_folder,local_folder_id,created_at,updated_at) VALUES(?,?,?,'','')", account.ID, f.name, f.id)
			}
			saveFolders := func(body string) {
				t.Helper()
				userCtx := context.WithValue(ctx, userContextKey, &User{ID: "u"})
				route := chi.NewRouteContext()
				route.URLParams.Add("id", account.ID)
				req := httptest.NewRequestWithContext(context.WithValue(userCtx, chi.RouteCtxKey, route), http.MethodPost,
					"/api/me/external-imap-accounts/first/folder-order", strings.NewReader(body))
				rec := httptest.NewRecorder()
				a.handleSetExternalIMAPFolderOrder(rec, req)
				if rec.Code != http.StatusOK {
					t.Errorf("save folder order: HTTP %d: %s", rec.Code, rec.Body)
				}
			}
			saveOrders := func() {
				t.Helper()
				if code := saveTestIMAPAccountOrder(t, a, "u", `{"accountIds":["second","first"]}`); code != http.StatusOK {
					t.Errorf("save account order: HTTP %d", code)
				}
				saveFolders(`{"folders":["Projects","Archive"]}`)
			}
			checkOrders := func(db *App) {
				t.Helper()
				checkAccounts(db, "second", "first")
				if got := db.externalIMAPFolderOrder(ctx, account.ID); !slices.Equal(got, []string{"Projects", "Archive"}) {
					t.Errorf("folder order %v, want [Projects Archive]", got)
				}
				var order int
				if err := db.db.QueryRowContext(ctx, "SELECT sort_order FROM folders WHERE id='mirror-projects'").Scan(&order); err != nil || order != 30 {
					t.Errorf("mirror order=%d, want 30: %v", order, err)
				}
			}
			saveOrders()
			if t.Failed() {
				return
			}
			checkOrders(a)
			restore := func() *App {
				t.Helper()
				path := filepath.Join(t.TempDir(), "native.jsonl")
				const limit = 1 << 24
				cut, err := prepareNativeDatabaseCut(ctx, *a.config(), path, limit)
				if err != nil {
					t.Fatal("export:", err)
				}
				cut.Close()
				dst := labelTestDatabase(t, driver)
				if _, _, err := restoreNativeDatabaseRows(ctx, *dst.config(), path, limit); err != nil {
					t.Fatal("restore:", err)
				}
				return dst
			}
			checkOrders(restore())
			exec("DROP TABLE external_imap_account_order")
			exec("DROP TABLE external_imap_folder_order")
			legacy := restore()
			for _, table := range []string{"external_imap_account_order", "external_imap_folder_order"} {
				var count int
				if err := legacy.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM "+table).Scan(&count); err != nil || count != 0 {
					t.Fatalf("restored legacy table %s: count=%d error=%v", table, count, err)
				}
			}
			for restart := range 2 {
				if err := initializeExternalSchema(ctx, a.db, driver); err != nil {
					t.Fatal("restart:", err)
				}
				if restart == 0 {
					saveOrders()
				}
				checkOrders(a)
			}
			if code := saveTestIMAPAccountOrder(t, a, "u", `{"accountIds":[]}`); code != http.StatusOK {
				t.Errorf("clear account order: HTTP %d", code)
			}
			saveFolders(`{"folders":[]}`)
			for _, table := range []string{"external_imap_account_order", "external_imap_folder_order"} {
				var count int
				if err := a.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM "+table).Scan(&count); err != nil || count != 0 {
					t.Errorf("cleared table %s: count=%d error=%v", table, count, err)
				}
			}
		})
	}
}
