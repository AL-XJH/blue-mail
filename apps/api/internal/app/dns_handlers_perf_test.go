package app

import (
	"database/sql"
	"strings"
	"testing"
)

func BenchmarkDMARCReportAddress(b *testing.B) {
	a, counts := countedAdminApp(b)
	seedAdminMailboxPages(b, a)
	d := &Domain{ID: "bulk", Name: "bulk.test"}
	for _, tc := range []struct{ name, update, want string }{
		{"oldest", "UPDATE mailboxes SET created_at='1' WHERE domain_id='bulk' AND id<>'mb2'", "box00002@bulk.test"},
		{"postmaster", "UPDATE mailboxes SET local_part='postmaster',address='postmaster@bulk.test' WHERE id='mb3'", "postmaster@bulk.test"},
	} {
		if _, err := a.db.Exec(tc.update); err != nil {
			b.Fatal(err)
		}
		b.Run(tc.name, func(b *testing.B) {
			*counts = adminSQLCounts{}
			for b.Loop() {
				if got := a.dmarcReportAddressContext(b.Context(), d); got != tc.want {
					b.Fatal(got)
				}
			}
			b.ReportMetric(float64(counts.reads)/float64(b.N), "reads/op")
		})
	}
}

func TestDMARCReportAddressSelection(t *testing.T) {
	a, counts := countedAdminApp(t)
	d := &Domain{ID: "bulk", Name: "bulk.test."}
	if _, err := a.db.Exec(`INSERT INTO users(id,email,display_name,role,password_hash,created_at,updated_at) VALUES('owner','owner@bulk.test','','user','','','');
 INSERT INTO domains(id,name,dkim_selector,dkim_public_key,dkim_private_key,created_at,updated_at) VALUES('bulk','bulk.test','','','','','');
 INSERT INTO mailboxes(id,user_id,domain_id,local_part,address,display_name,password_hash,created_at,updated_at) VALUES
 ('a','owner','bulk','aaa','aaa@bulk.test','','','2',''),
 ('b','owner','bulk','bbb','bbb@bulk.test','','','1',''),
 ('p','owner','bulk','postmaster','postmaster@bulk.test','','','3','');`); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ id, want string }{{"p", "postmaster@bulk.test"}, {"b", "bbb@bulk.test"}, {"a", "aaa@bulk.test"}, {"", "postmaster@bulk.test"}} {
		*counts = adminSQLCounts{}
		got := a.dmarcReportAddressContext(t.Context(), d)
		if got != tc.want || counts.reads != 1 {
			t.Fatalf("got %q, want %q, reads=%d", got, tc.want, counts.reads)
		}
		if _, err := a.db.Exec("UPDATE mailboxes SET status='disabled' WHERE id=?", tc.id); err != nil {
			t.Fatal(err)
		}
	}
}

func TestDMARCReportAddressIndex(t *testing.T) {
	a, _ := countedAdminApp(t)
	check := func() {
		t.Helper()
		plan := adminDeliveryQueuePlan(t, a, dmarcReportAddressSQL, "bulk", "bulk")
		if strings.Contains(plan, "TEMP B-TREE") || strings.Count(plan, "SEARCH mailboxes") != 2 || !strings.Contains(plan, "idx_mailboxes_domain_status_created") {
			t.Fatal(plan)
		}
	}
	check()
	if _, err := a.db.Exec("DROP INDEX idx_mailboxes_domain_status_created"); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := a.migrate(t.Context()); err != nil {
			t.Fatal(err)
		}
		check()
	}
}

func TestDMARCExternalIndex(t *testing.T) {
	for _, driver := range []string{databaseDriverPostgres, databaseDriverMySQL} {
		t.Run(driver, func(t *testing.T) {
			var conn *sql.Conn
			drop := "DROP INDEX idx_mailboxes_domain_status_created"
			if driver == databaseDriverPostgres {
				conn, _ = isolatedPostgresSchema(t)
			} else {
				conn = isolatedMySQLSchema(t)
				drop += " ON mailboxes"
			}
			ctx := t.Context()
			for range 2 {
				var address sql.NullString
				if err := conn.QueryRowContext(ctx, dmarcReportAddressSQL, "empty", "empty").Scan(&address); err != nil || address.Valid {
					t.Fatal(address, err)
				}
				if _, err := conn.ExecContext(ctx, drop); err != nil {
					t.Fatal(err)
				}
				if err := initializeExternalSchemaOnConn(ctx, conn, driver, false); err != nil {
					t.Fatal(err)
				}
			}
		})
	}
}
