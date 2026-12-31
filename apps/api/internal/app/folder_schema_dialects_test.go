package app

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"blue-mail-api/internal/backup/nativedb"
)

func TestExternalFolderRoleWidth(t *testing.T) {
	for _, driver := range []string{databaseDriverPostgres, databaseDriverMySQL} {
		t.Run(driver, func(t *testing.T) {
			mutate := func(t *testing.T, a *App, id, name string, want int) MailFolder {
				t.Helper()
				path := "/api/mail/folders"
				if id != "" {
					path += "/" + id
				}
				r := adminMutationRequest(&User{ID: "u"}, path+"?mailboxId=a", jsonEncode(map[string]string{"name": name}))
				w := httptest.NewRecorder()
				if id == "" {
					a.handleCreateMailFolder(w, r)
				} else {
					a.handleRenameMailFolder(w, withChiParam(r, "id", id))
				}
				if w.Code != want {
					t.Fatalf("folder %q: HTTP %d, want %d", name, w.Code, want)
				}
				var f MailFolder
				if want == http.StatusCreated || want == http.StatusOK {
					if err := json.Unmarshal(w.Body.Bytes(), &f); err != nil || f.ID == "" || (id != "" && f.ID != id) || f.Name != name || f.Role != strings.ToLower(name) {
						t.Fatalf("folder = %+v, err=%v", f, err)
					}
				}
				return f
			}
			long := strings.Repeat("A界", 24)
			t.Run("fresh", func(t *testing.T) {
				a := labelFixture(t, driver)
				mutate(t, a, "", long+"Z", http.StatusBadRequest)
				mutate(t, a, "", strings.Repeat("B", 33), http.StatusCreated)
				mutate(t, a, "", long, http.StatusCreated)
			})
			t.Run("mirror", func(t *testing.T) {
				a := labelFixture(t, driver)
				ctx := t.Context()
				account := externalIMAPAccountRecord{ExternalIMAPAccount: ExternalIMAPAccount{ID: "remote", MailboxID: "a", Name: "Team"}}
				name := a.externalIMAPLocalFolderName(ctx, account, strings.Repeat("Report", 30))
				id, err := a.ensureFolder(ctx, account.MailboxID, name)
				if err != nil {
					t.Fatal(err)
				}
				f, err := a.folderByID(ctx, id, account.MailboxID)
				if err != nil || f.Name != name || f.Role != strings.ToLower(name) {
					t.Fatalf("mirror = %+v, err=%v", f, err)
				}
			})
			t.Run("legacy", func(t *testing.T) {
				a := labelFixture(t, driver)
				ctx := t.Context()
				ddl := "ALTER TABLE folders ALTER COLUMN role TYPE VARCHAR(32)"
				if driver == databaseDriverMySQL {
					ddl = "ALTER TABLE folders MODIFY COLUMN role VARCHAR(32) NOT NULL"
				}
				if _, err := a.db.ExecContext(ctx, ddl); err != nil {
					t.Fatal(err)
				}
				old := mutate(t, a, "", strings.Repeat("C", 32), http.StatusCreated)
				const limit = 1 << 24
				path := filepath.Join(t.TempDir(), "folders.jsonl")
				cut, err := prepareNativeDatabaseCut(ctx, *a.config(), path, limit)
				if err != nil {
					t.Fatal(err)
				}
				cut.Close()
				check := func(t *testing.T, app *App) {
					t.Helper()
					f, err := app.folderByID(ctx, old.ID, "a")
					if err != nil || f.Name != old.Name || f.Role != old.Role || f.UIDValidity != old.UIDValidity {
						t.Fatalf("legacy folder = %+v, err=%v", f, err)
					}
					mutate(t, app, old.ID, long, http.StatusOK)
				}
				t.Run("restore", func(t *testing.T) {
					dst := labelTestDatabase(t, driver)
					if _, _, err := restoreNativeDatabaseRows(ctx, *dst.config(), path, limit); err != nil {
						t.Fatal(err)
					}
					check(t, dst)
				})
				t.Run("upgrade", func(t *testing.T) {
					// Startup uses a fresh pool, with no cached PostgreSQL result
					// descriptors for the old role width.
					restarted := newTestAppWithConfigValue(*a.config())
					db, err := openDatabase(ctx, *restarted.config())
					if err != nil {
						t.Fatal(err)
					}
					defer db.Close()
					restarted.db = db
					for range 2 {
						if err := initializeExternalSchema(ctx, db, driver); err != nil {
							t.Fatal(err)
						}
					}
					check(t, restarted)
				})
			})
		})
	}
}

func TestFolderRoleSnapshotSchema(t *testing.T) {
	for _, driver := range []string{databaseDriverPostgres, databaseDriverMySQL} {
		header := func(width int64) nativedb.Header {
			col := nativedb.Column{Name: "role", Type: "character varying", MaxLength: width}
			if driver == databaseDriverMySQL {
				col.Type, col.Collation = "varchar", "utf8mb4_bin"
			}
			return nativedb.Header{Driver: driver, SchemaVersion: 14, Tables: []nativedb.Table{{Name: "folders", Columns: []nativedb.Column{col}}}}
		}
		target, legacy := header(255), header(32)
		if ok, backfill := compareNativeSnapshotSchema(target, legacy); !ok || backfill {
			t.Errorf("%s: legacy folder role rejected", driver)
		}
		if target.Tables[0].Columns[0].MaxLength != 255 || legacy.Tables[0].Columns[0].MaxLength != 32 {
			t.Fatal("comparison mutated a header")
		}
		if ok, _ := compareNativeSnapshotSchema(legacy, target); ok {
			t.Fatal("accepted narrowing role")
		}
		other := header(32)
		other.Tables[0].Columns[0].Nullable = true
		for _, bad := range []nativedb.Header{header(31), header(256), other} {
			if ok, _ := compareNativeSnapshotSchema(target, bad); ok {
				t.Fatal("accepted unexpected folder schema change")
			}
		}
	}
}
