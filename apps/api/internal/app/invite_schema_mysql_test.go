package app

import (
	"errors"
	"path/filepath"
	"slices"
	"testing"

	"blue-mail-api/internal/backup/nativedb"
)

func TestMySQLInviteSnapshotSchemaGuards(t *testing.T) {
	header := func(col nativedb.Column) nativedb.Header {
		return nativedb.Header{Driver: databaseDriverMySQL, SchemaVersion: 14, Tables: []nativedb.Table{{
			Name: "registration_invites", Columns: []nativedb.Column{{Name: "id", Type: "varchar"}, col},
		}}}
	}
	current := nativedb.Column{Name: "permission_group_ids_json", Type: "longtext", MaxLength: 4294967295, Collation: "utf8mb4_bin"}
	legacy := nativedb.Column{Name: current.Name, Type: "text", MaxLength: 65535, Collation: current.Collation}
	target, archive := header(current), header(legacy)
	if matches, backfill := compareNativeSnapshotSchema(target, archive); !matches || backfill {
		t.Fatal("expected v9 TEXT to restore into LONGTEXT without a label backfill")
	}
	if target.Tables[0].Columns[1] != current || archive.Tables[0].Columns[1] != legacy {
		t.Fatal("comparison altered input headers")
	}
	if matches, _ := compareNativeSnapshotSchema(archive, target); matches {
		t.Fatal("accepted narrowing LONGTEXT to TEXT")
	}
	for name, mutate := range map[string]func(*nativedb.Header){
		"length":       func(h *nativedb.Header) { h.Tables[0].Columns[1].MaxLength-- },
		"collation":    func(h *nativedb.Header) { h.Tables[0].Columns[1].Collation = "utf8mb4_general_ci" },
		"nullable":     func(h *nativedb.Header) { h.Tables[0].Columns[1].Nullable = true },
		"generated":    func(h *nativedb.Header) { h.Tables[0].Columns[1].Generated = true },
		"other column": func(h *nativedb.Header) { h.Tables[0].Columns[0].Type = "text" },
	} {
		bad := header(legacy)
		mutate(&bad)
		if matches, _ := compareNativeSnapshotSchema(target, bad); matches {
			t.Errorf("accepted unexpected %s change", name)
		}
	}
	target.Driver, archive.Driver = databaseDriverPostgres, databaseDriverPostgres
	if matches, _ := compareNativeSnapshotSchema(target, archive); matches {
		t.Fatal("applied MySQL exception to PostgreSQL")
	}
}

func TestMySQLInviteSnapshotRejectsUnexpectedSource(t *testing.T) {
	ctx := t.Context()
	src := labelTestDatabase(t, databaseDriverMySQL)
	if err := initializeExternalSchema(ctx, src.db, databaseDriverMySQL); err != nil {
		t.Fatal(err)
	}
	if _, err := src.db.ExecContext(ctx, "ALTER TABLE registration_invites MODIFY COLUMN permission_group_ids_json MEDIUMTEXT NOT NULL DEFAULT ('[]')"); err != nil {
		t.Fatal(err)
	}
	cut, err := prepareNativeDatabaseCut(ctx, *src.config(), filepath.Join(t.TempDir(), "unsupported.jsonl"), 1<<20)
	if cut != nil {
		cut.Close()
	}
	if !errors.Is(err, errNativeDatabaseBackup) {
		t.Fatalf("expected rejection of unexpected source column type, got %v", err)
	}
}

func TestMySQLInviteNativeSnapshotCompatibility(t *testing.T) {
	const driver = databaseDriverMySQL
	for _, fixture := range []string{"legacy archive", "existing v14", "upgrade from v8"} {
		t.Run(fixture, func(t *testing.T) {
			ctx := t.Context()
			src := labelTestDatabase(t, driver)
			restart := func() {
				t.Helper()
				if err := initializeExternalSchema(ctx, src.db, driver); err != nil {
					t.Fatal(err)
				}
			}
			exec := func(stmt string) {
				t.Helper()
				if _, err := src.db.ExecContext(ctx, stmt); err != nil {
					t.Fatal(err)
				}
			}
			restart()
			if fixture == "upgrade from v8" {
				// Recreate the v8 table set and remove the column added in v9.
				for _, table := range externalAdditiveTables {
					exec("DROP TABLE " + table.name)
				}
				for _, table := range []string{outboundOutboxTable, outboundSettingsTable, "mailbox_push_requests", "domain_collection_audit", "domain_collections", "local_delivery_jobs", "mailbox_creation_events"} {
					exec("DROP TABLE " + table)
				}
				exec("DELETE FROM schema_migrations WHERE version>8")
				exec("ALTER TABLE registration_invites DROP COLUMN permission_group_ids_json")
			} else {
				exec("ALTER TABLE registration_invites MODIFY COLUMN permission_group_ids_json TEXT NOT NULL DEFAULT ('[]')")
			}
			exec("INSERT INTO registration_invites(id,code,max_uses,created_at,updated_at) VALUES('default','default-code',1,'','')")
			if fixture == "upgrade from v8" {
				restart()
			}
			const groups = `["group-test"]`
			if _, err := src.db.ExecContext(ctx, "INSERT INTO registration_invites(id,code,max_uses,permission_group_ids_json,created_at,updated_at) VALUES('bound','bound-code',1,?,'','')", groups); err != nil {
				t.Fatal(err)
			}
			if fixture == "existing v14" {
				restart()
				restart()
			}

			const limit = 1 << 20
			path := filepath.Join(t.TempDir(), "native.jsonl")
			cut, err := prepareNativeDatabaseCut(ctx, *src.config(), path, limit)
			if err != nil {
				t.Fatalf("export: %v", err)
			}
			cut.Close()
			dst := labelTestDatabase(t, driver)
			if _, _, err := restoreNativeDatabaseRows(ctx, *dst.config(), path, limit); err != nil {
				t.Fatalf("restore: %v", err)
			}
			wantSourceType := "longtext"
			if fixture == "legacy archive" {
				wantSourceType = "text"
			}
			if got := mysqlInviteTestColumn(t, cut.Header).Type; got != wantSourceType {
				t.Fatalf("exported column type=%q, want %q", got, wantSourceType)
			}
			header, err := nativeSchemaHeader(ctx, dst.db, driver)
			if err != nil || mysqlInviteTestColumn(t, header).Type != "longtext" {
				t.Fatalf("restored schema: %v", err)
			}
			if _, err := dst.db.ExecContext(ctx, "INSERT INTO registration_invites(id,code,max_uses,created_at,updated_at) VALUES('new','new-code',1,'','')"); err != nil {
				t.Fatal(err)
			}
			for id, want := range map[string]string{"default": "[]", "new": "[]", "bound": groups} {
				var got string
				if err := dst.db.QueryRowContext(ctx, "SELECT permission_group_ids_json FROM registration_invites WHERE id=?", id).Scan(&got); err != nil || got != want {
					t.Errorf("invite %s: groups=%q, want %q, err=%v", id, got, want, err)
				}
			}
		})
	}
}

func mysqlInviteTestColumn(t *testing.T, header nativedb.Header) nativedb.Column {
	t.Helper()
	for _, table := range header.Tables {
		if table.Name == "registration_invites" {
			if i := slices.IndexFunc(table.Columns, func(col nativedb.Column) bool { return col.Name == "permission_group_ids_json" }); i >= 0 {
				return table.Columns[i]
			}
		}
	}
	t.Fatal("registration_invites.permission_group_ids_json missing from snapshot")
	return nativedb.Column{}
}
