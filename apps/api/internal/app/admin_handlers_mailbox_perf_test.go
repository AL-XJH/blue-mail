package app

import (
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
)

func seedAdminMailboxPages(tb testing.TB, a *App) {
	tb.Helper()
	_, err := a.db.Exec(`INSERT INTO users(id,email,display_name,role,password_hash,created_at,updated_at) VALUES('busy','busy@test.invalid','','user','','','');
 INSERT INTO domains(id,name,dkim_selector,dkim_public_key,dkim_private_key,created_at,updated_at) VALUES('bulk','bulk.test','','','','','');
 WITH RECURSIVE seq(n) AS (VALUES(1) UNION ALL SELECT n+1 FROM seq WHERE n<30000)
 INSERT INTO mailboxes(id,user_id,domain_id,local_part,address,display_name,password_hash,created_at,updated_at)
 SELECT 'mb'||n,'busy','bulk',printf('box%05d',n),printf('box%05d@bulk.test',n),'','','','' FROM seq`)
	if err != nil {
		tb.Fatal(err)
	}
}

func BenchmarkAdminMailboxPage(b *testing.B) {
	a, counts := countedAdminApp(b)
	user := benchUser(b, a)
	seedAdminMailboxPages(b, a)
	for _, q := range []string{"userId=busy", "domainId=bulk"} {
		b.Run(q, func(b *testing.B) {
			req := benchHandlerReq(b, user, "/api/admin/mailboxes?limit=20&offset=10&"+q)
			*counts = adminSQLCounts{}
			for b.Loop() {
				w := httptest.NewRecorder()
				a.handleListMailboxes(w, req)
				if w.Code != 200 || !strings.Contains(w.Body.String(), "box00011@bulk.test") {
					b.Fatal(w.Code)
				}
			}
			b.ReportMetric(float64(counts.reads)/float64(b.N), "reads/op")
		})
	}
}

func TestAdminMailboxPageIndexes(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	ctx := t.Context()
	const drop = "DROP INDEX idx_mailboxes_user_page; DROP INDEX idx_mailboxes_domain_page"
	if _, err := a.db.Exec(drop); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := a.migrate(ctx); err != nil {
			t.Fatal(err)
		}
	}
	conn, err := a.db.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	check := func(column, index string) {
		t.Helper()
		rows, err := conn.QueryContext(ctx, `EXPLAIN QUERY PLAN SELECT mb.id,mb.user_id,u.email,mb.domain_id,mb.local_part,mb.address,mb.display_name,mb.quota_mb,mb.status,mb.created_at
 FROM mailboxes mb JOIN users u ON u.id=mb.user_id WHERE mb.`+column+`=? AND mb.status=? ORDER BY mb.address,mb.id LIMIT ? OFFSET ?`, "bulk", "active", 21, 10)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		var plan []string
		for rows.Next() {
			var n, parent, unused int
			var detail string
			if err := rows.Scan(&n, &parent, &unused, &detail); err != nil {
				t.Fatal(err)
			}
			plan = append(plan, detail)
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		joined := strings.Join(plan, " ")
		if !strings.Contains(joined, "SEARCH mb USING INDEX "+index) || strings.Contains(joined, "TEMP B-TREE") {
			t.Fatal(joined)
		}
	}
	check("user_id", "idx_mailboxes_user_page")
	check("domain_id", "idx_mailboxes_domain_page")
	if _, err := conn.ExecContext(ctx, drop); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := ensureAdminPageIndexes(ctx, conn, databaseDriverPostgres); err != nil {
			t.Fatal(err)
		}
	}
	check("user_id", "idx_mailboxes_user_page")
	check("domain_id", "idx_mailboxes_domain_page")
}

func BenchmarkAdminMailboxCreation(b *testing.B) {
	a, counts := countedAdminApp(b)
	userID := benchUser(b, a).ID
	var domainID string
	if err := a.db.QueryRow("SELECT id FROM domains LIMIT 1").Scan(&domainID); err != nil {
		b.Fatal(err)
	}
	*counts = adminSQLCounts{}
	for b.Loop() {
		tx, err := a.db.BeginTx(b.Context(), nil)
		if err != nil {
			b.Fatal(err)
		}
		_, err = a.createMailboxWithPasswordHashTx(b.Context(), tx, userID, domainID, "newbox", "", "unused", 1024, "active", nil)
		if rollbackErr := tx.Rollback(); rollbackErr != nil {
			b.Fatal(rollbackErr)
		}
		if err != nil {
			b.Fatal(err)
		}
	}
	b.ReportMetric(float64(counts.reads+counts.writes)/float64(b.N), "statements/op")
}

func TestAdminMailboxFolderBatch(t *testing.T) {
	a, counts := countedAdminApp(t)
	userID := benchUser(t, a).ID
	var domainID string
	if err := a.db.QueryRow("SELECT id FROM domains LIMIT 1").Scan(&domainID); err != nil {
		t.Fatal(err)
	}
	*counts = adminSQLCounts{}
	id, err := a.createMailboxWithPasswordHash(t.Context(), userID, domainID, "newbox", "", "unused", 1024, "active", nil)
	if err != nil || counts.reads+counts.writes > 8 {
		t.Fatal(err, *counts)
	}
	var count, distinct int
	if err := a.db.QueryRow("SELECT count(*),count(distinct uid_validity) FROM folders WHERE mailbox_id=? AND uid_validity>0 AND uid_next=1 AND highest_modseq=1 AND sort_order=0 AND lower(name)=role", id).Scan(&count, &distinct); err != nil || count != len(defaultFolderDefs()) || distinct != 1 {
		t.Fatal(count, distinct, err)
	}
}

func TestPostgresFolderUIDValidity(t *testing.T) {
	cfg := Config{DBDriver: databaseDriverPostgres, DBDSN: os.Getenv("BLUE_MAIL_TEST_NATIVE_POSTGRES_SOURCE_DSN")}
	if cfg.DBDSN == "" {
		t.Skip("isolated PostgreSQL DSN not configured")
	}
	ctx := t.Context()
	db, err := openDatabase(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	for _, stmt := range []string{"CREATE TEMP TABLE folders(uid_validity bigint)", "CREATE TEMP TABLE system_settings(key text primary key,value text,updated_at text)", "INSERT INTO folders VALUES(3000000000)"} {
		if _, err := tx.ExecContext(ctx, stmt); err != nil {
			t.Fatal(err)
		}
	}
	a := &App{}
	a.setConfig(cfg)
	a.setNow(func() time.Time { return time.Unix(10, 0) })
	for _, want := range []int64{3000000001, 3000000002} {
		if got, err := a.folderUIDValidity(ctx, tx); err != nil || got != want {
			t.Fatal(got, err)
		}
	}
}

func BenchmarkAdminMailboxTransfer(b *testing.B) {
	a, counts := countedAdminApp(b)
	admin := benchUser(b, a)
	seedAdminTarget(b, a, 0)
	box, err := a.mailboxForUser(b.Context(), admin.ID)
	if err != nil {
		b.Fatal(err)
	}
	path := "/api/admin/mailboxes/" + box.ID
	cookie, err := a.insertSession(adminMutationRequest(admin, path, ""), a.db, admin.ID)
	if err != nil {
		b.Fatal(err)
	}
	router := chi.NewRouter()
	router.Post("/api/admin/mailboxes/{id}", a.handleUpdateMailbox)
	owner, next := admin.ID, "target"
	*counts = adminSQLCounts{}
	for b.Loop() {
		r := adminMutationRequest(admin, path, jsonEncode(map[string]string{"userId": next}))
		r.Header.Set("Content-Type", "application/json")
		r.AddCookie(cookie)
		w := httptest.NewRecorder()
		router.ServeHTTP(w, r)
		if w.Code != 200 || !strings.Contains(w.Body.String(), `"userId":"`+next+`"`) {
			b.Fatalf("unexpected transfer response, status=%d", w.Code)
		}
		owner, next = next, owner
	}
	b.ReportMetric(float64(counts.reads)/float64(b.N), "reads/op")
	b.ReportMetric(float64(counts.writes)/float64(b.N), "writes/op")
}
