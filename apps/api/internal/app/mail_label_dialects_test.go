package app

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"blue-mail-api/internal/backup/nativedb"
	"github.com/go-chi/chi/v5"
	"github.com/go-sql-driver/mysql"
)

// Each pool (including independently opened backup connections) must use only
// the disposable namespace. Never initialize or restore into the supplied DB.
func labelTestDatabase(t *testing.T, driver string) *App {
	t.Helper()
	cfg := Config{DBDriver: driver, DBDSN: os.Getenv("BLUE_MAIL_TEST_SCHEMA_" + strings.ToUpper(driver) + "_DSN")}
	if cfg.DBDSN == "" {
		t.Skip("isolated database not configured")
	}
	admin, err := openDatabase(t.Context(), cfg)
	if err != nil {
		t.Fatal("cannot open isolated database")
	}
	t.Cleanup(func() { admin.Close() })
	name := strings.ToLower(strings.ReplaceAll(newID("labels"), "-", "_"))
	create, drop := "CREATE SCHEMA "+name, "DROP SCHEMA "+name+" CASCADE"
	if driver == databaseDriverMySQL {
		dsn, err := mysql.ParseDSN(cfg.DBDSN)
		if err != nil {
			t.Fatal("invalid MySQL test configuration")
		}
		dsn.DBName = name
		cfg.DBDSN = dsn.FormatDSN()
		create, drop = "CREATE DATABASE "+name, "DROP DATABASE "+name
	} else if strings.HasPrefix(cfg.DBDSN, "postgres://") || strings.HasPrefix(cfg.DBDSN, "postgresql://") {
		u, err := url.Parse(cfg.DBDSN)
		if err != nil {
			t.Fatal("invalid PostgreSQL test configuration")
		}
		q := u.Query()
		q.Set("search_path", name)
		u.RawQuery = q.Encode()
		cfg.DBDSN = u.String()
	} else {
		cfg.DBDSN += " search_path=" + name
	}
	if _, err := admin.Exec(create); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if _, err := admin.Exec(drop); err != nil {
			t.Error(err)
		}
	})
	a := newTestAppWithConfigValue(cfg)
	a.db, err = openDatabase(t.Context(), cfg)
	if err != nil {
		t.Fatal("cannot open test schema")
	}
	t.Cleanup(func() { a.db.Close() })
	return a
}

func labelFixture(t *testing.T, driver string) *App {
	t.Helper()
	a := labelTestDatabase(t, driver)
	if err := initializeExternalSchema(t.Context(), a.db, driver); err != nil {
		t.Fatal(err)
	}
	for _, stmt := range []string{
		"INSERT INTO users(id,email,display_name,role,password_hash,created_at,updated_at) VALUES('u','u@example.test','','user','','','')",
		"INSERT INTO domains(id,name,dkim_selector,dkim_public_key,dkim_private_key,created_at,updated_at) VALUES('d','example.test','','','','','')",
		"INSERT INTO mailboxes(id,user_id,domain_id,local_part,address,display_name,password_hash,created_at,updated_at) VALUES('a','u','d','a','a@example.test','','','',''),('b','u','d','b','b@example.test','','','','')",
		"INSERT INTO folders(id,mailbox_id,name,role,created_at) VALUES('f','a','Inbox','inbox','')",
		"INSERT INTO messages(id,mailbox_id,folder_id,message_uid,message_id,subject,from_addr,to_addrs,sent_at,received_at,snippet,body_text,body_html,created_at,updated_at) VALUES('m','a','f','uid','mid','','','[]','','','','','','','')",
	} {
		if _, err := a.db.Exec(stmt); err != nil {
			t.Fatal(err)
		}
	}
	return a
}

func TestMailLabelExternalSchema(t *testing.T) {
	for _, driver := range []string{databaseDriverPostgres, databaseDriverMySQL} {
		t.Run(driver, func(t *testing.T) {
			ctx := t.Context()
			a := labelFixture(t, driver)
			readPage := func(want int) {
				t.Helper()
				w := httptest.NewRecorder()
				r := httptest.NewRequest(http.MethodGet, "/api/mail/messages", nil)
				a.respondMailMessageList(w, r, nil, "m.mailbox_id=?", []any{"a"})
				var page mailMessagePage
				if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &page) != nil || len(page.Items) != 1 || len(page.Items[0].Labels) != want {
					t.Errorf("page HTTP %d, want one message with %d labels", w.Code, want)
				}
			}
			readPage(0)
			for _, stmt := range []string{
				"ALTER TABLE mail_labels DROP COLUMN sort_order",
				"INSERT INTO mail_labels(id,mailbox_id,name,created_at,updated_at) VALUES ('z','a','Old','1',''),('a','a','First','1',''),('b','b','Other','2',''),('c','a','Last','2','')",
				"INSERT INTO message_labels(message_id,label_id,created_at) VALUES ('m','z','')",
			} {
				if _, err := a.db.Exec(stmt); err != nil {
					t.Fatal(err)
				}
			}
			check := func(db *sql.DB, want string) {
				t.Helper()
				rows, err := db.Query("SELECT id,sort_order FROM mail_labels ORDER BY mailbox_id,sort_order,id")
				if err != nil {
					t.Fatal(err)
				}
				defer rows.Close()
				got := ""
				for rows.Next() {
					var id string
					var order int
					if err := rows.Scan(&id, &order); err != nil {
						t.Fatal(err)
					}
					if len(got) >= 4 || order != []int{1, 2, 3, 1}[len(got)] {
						t.Errorf("label %s: order %d", id, order)
					}
					got += id
				}
				if rows.Err() != nil || got != want {
					t.Fatal(got, rows.Err())
				}
			}
			restore := func(want string) {
				t.Helper()
				path := filepath.Join(t.TempDir(), "labels.jsonl")
				const limit = 1 << 25
				cut, err := prepareNativeDatabaseCut(ctx, *a.config(), path, limit)
				if err != nil {
					t.Fatal("export", err)
				}
				cut.Close()
				dst := labelTestDatabase(t, driver)
				if _, _, err := restoreNativeDatabaseRows(ctx, *dst.config(), path, limit); err != nil {
					t.Fatal("restore", err)
				}
				check(dst.db, want)
			}
			restore("azcb")
			if err := initializeExternalSchema(ctx, a.db, driver); err != nil {
				t.Fatal(err)
			}
			check(a.db, "azcb")
			readPage(1)
			if _, err := a.db.Exec("UPDATE mail_labels SET sort_order=CASE id WHEN 'c' THEN 1 WHEN 'a' THEN 3 ELSE sort_order END"); err != nil {
				t.Fatal(err)
			}
			if err := initializeExternalSchema(ctx, a.db, driver); err != nil {
				t.Fatal(err)
			}
			check(a.db, "czab")
			restore("czab")
			if driver == databaseDriverMySQL {
				// Simulate a committed ALTER followed by an interrupted backfill.
				for _, stmt := range []string{"UPDATE mail_labels SET sort_order=0 WHERE id='a'", "DROP INDEX idx_outbound_webhook_due ON outbound_webhook_outbox"} {
					if _, err := a.db.Exec(stmt); err != nil {
						t.Fatal(err)
					}
				}
				if err := initializeExternalSchema(ctx, a.db, driver); err != nil {
					t.Fatal(err)
				}
				check(a.db, "czab")
				if _, err := a.db.Exec("DROP INDEX idx_outbound_webhook_due ON outbound_webhook_outbox"); err != nil {
					t.Fatal(err)
				}
			}
		})
	}
}

func TestMailLabelExternalWrites(t *testing.T) {
	for _, driver := range []string{databaseDriverPostgres, databaseDriverMySQL} {
		t.Run(driver, func(t *testing.T) {
			a := labelFixture(t, driver)
			ctx := t.Context()
			request := func(handler http.HandlerFunc, user, name string, want int) {
				t.Helper()
				r := httptest.NewRequest(http.MethodPost, "/?mailboxId=a", strings.NewReader(`{"name":"`+name+`"}`))
				route := chi.NewRouteContext()
				route.URLParams.Add("id", "m")
				route.URLParams.Add("labelID", "all:Work")
				c := context.WithValue(ctx, userContextKey, &User{ID: user})
				w := httptest.NewRecorder()
				handler(w, r.WithContext(context.WithValue(c, chi.RouteCtxKey, route)))
				if w.Code != want {
					t.Errorf("HTTP %d, want %d", w.Code, want)
				}
			}
			request(a.handleCreateMailLabel, "u", " ", 400)
			request(a.handleCreateMailLabel, "u", "Work", 201)
			if _, err := a.db.Exec("INSERT INTO mail_labels(id,mailbox_id,name,created_at,updated_at,sort_order) VALUES('r','a','Rule','','',2)"); err != nil {
				t.Fatal(err)
			}
			request(a.handleAddMessageLabel, "other", "Work", 404)
			for range 2 {
				request(a.handleAddMessageLabel, "u", "Work", 200)
				if err := a.applyRuleLabel(ctx, "a", "m", MailRuleAction{LabelID: "r"}); err != nil {
					t.Error(err)
				}
			}
			labels, err := a.labelsForMessage(ctx, "m")
			if err != nil || len(labels) != 2 || labels[0].Name != "Work" || labels[1].Name != "Rule" {
				t.Errorf("got %d labels, err=%v", len(labels), err)
			}
			request(a.handleRemoveMessageLabel, "u", "", 200)
			labels, err = a.labelsForMessage(ctx, "m")
			if err != nil || len(labels) != 1 || labels[0].ID != "r" {
				t.Fatal("wrong remaining labels", err)
			}
			if _, err := a.db.Exec("ALTER TABLE mail_labels DROP COLUMN sort_order"); err != nil {
				t.Fatal(err)
			}
			request(a.handleCreateMailLabel, "u", "New", 500)
			request(a.handleAddMessageLabel, "u", "Work", 500)
		})
	}
}

func TestLegacyLabelSnapshotCompatibility(t *testing.T) {
	header := func(columns ...string) nativedb.Header {
		table := nativedb.Table{Name: "mail_labels"}
		for _, name := range columns {
			table.Columns = append(table.Columns, nativedb.Column{Name: name})
		}
		return nativedb.Header{SchemaVersion: 14, Tables: []nativedb.Table{table}}
	}
	current := header("id", "name", "sort_order", "updated_at")
	old := header("id", "name", "updated_at")
	if matches, backfill := compareNativeSnapshotSchema(current, old); !matches || !backfill {
		t.Fatal("legacy layout rejected")
	}
	if matches, backfill := compareNativeSnapshotSchema(current, current); !matches || backfill {
		t.Fatal("current layout must match without backfilling labels")
	}
	for _, other := range []nativedb.Header{header("id", "name"), header("id", "name", "unexpected", "updated_at"), header("name", "id", "updated_at")} {
		if matches, _ := compareNativeSnapshotSchema(current, other); matches {
			t.Fatal("unexpected layout accepted")
		}
	}
	old.Tables[0].Columns[0].Nullable = true
	if matches, _ := compareNativeSnapshotSchema(current, old); matches || len(current.Tables[0].Columns) != 4 {
		t.Fatal("metadata mismatch accepted or target mutated")
	}
}

func TestLegacySnapshotWithoutAllowedSendersTable(t *testing.T) {
	current := nativedb.Header{
		SchemaVersion: 14,
		Tables: []nativedb.Table{
			{Name: externalAllowedSendersTable, Columns: []nativedb.Column{{Name: "email"}}},
			{Name: "users", Columns: []nativedb.Column{{Name: "id"}}},
		},
	}
	legacy := nativedb.Header{SchemaVersion: 14, Tables: []nativedb.Table{{Name: "users", Columns: []nativedb.Column{{Name: "id"}}}}}
	if matches, _ := compareNativeSnapshotSchema(current, legacy); !matches {
		t.Fatal("v14 snapshot without the additive allowed sender table was rejected")
	}
}
