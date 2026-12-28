package app

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func BenchmarkOpenAPIDeepPage(b *testing.B) {
	a, counts := countedAdminApp(b)
	user := benchUser(b, a)
	seedAdminAliasPage(b, a)
	seedAdminMailboxPages(b, a)
	if _, err := a.db.Exec(`WITH RECURSIVE seq(n) AS (VALUES(1) UNION ALL SELECT n+1 FROM seq WHERE n<30000)
 INSERT INTO domains(id,name,dkim_selector,dkim_public_key,dkim_private_key,created_at,updated_at)
 SELECT 'd'||n,printf('d%05d.test',n),'','','','','' FROM seq`); err != nil {
		b.Fatal(err)
	}
	for _, tc := range []struct {
		name, sort, id, first string
		handler               http.HandlerFunc
	}{
		{"domains", "d29000.test", "d29000", "d29001.test", a.handleOpenAPIListDomains},
		{"mailboxes", "box29000@bulk.test", "mb29000", "box29001@bulk.test", a.handleOpenAPIListMailboxes},
		{"aliases", "29000@busy.test", "a29000", "29001@busy.test", a.handleOpenAPIListAliases},
	} {
		b.Run(tc.name, func(b *testing.B) {
			req := benchHandlerReq(b, user, "/api/open/v1/"+tc.name+"?limit=20&cursor="+encodeOpenAPIListCursor(tc.sort, tc.id))
			*counts = adminSQLCounts{}
			for b.Loop() {
				w := httptest.NewRecorder()
				tc.handler(w, req)
				if w.Code != 200 || !strings.Contains(w.Body.String(), tc.first) {
					b.Fatal(w.Code)
				}
			}
			b.ReportMetric(float64(counts.reads)/float64(b.N), "reads/op")
		})
	}
}

func TestOpenAPICursorIndexSeek(t *testing.T) {
	a, _ := countedAdminApp(t)
	for _, tc := range []struct{ query, columns, table string }{
		{openAPIDomainsSelect, "name,id", "domains"},
		{openAPIMailboxesSelect, "mb.address,mb.id", "mb"},
		{openAPIAliasesSelect, "source,id", "aliases"},
	} {
		query, args := openAPIListPage(tc.query, tc.columns, "after", "last", 20)
		plan := adminDeliveryQueuePlan(t, a, query, args...)
		if !strings.Contains(plan, "SEARCH "+tc.table+" USING INDEX") || strings.Contains(plan, "TEMP B-TREE") {
			t.Errorf("%s: %s", tc.table, plan)
		}
		t.Log(plan)
	}
}

func BenchmarkOpenAPISendCursor(b *testing.B) {
	a, user, path := seedQueuePage(b, 20000, 32)
	if _, err := a.db.Exec(`UPDATE send_queue SET created_at='2026-01-01T00:00:00.001000123Z'`); err != nil {
		b.Fatal(err)
	}
	cursor := encodeSendQueueCursor(parseTime("2026-01-01T00:00:00.001000123Z"), "entry-001000")
	req := benchHandlerReq(b, user, strings.Replace(path, "/api/mail/send-queue", "/api/open/v1/send", 1)+"&cursor="+cursor)
	reads := countMailQueries(b, a)
	for b.Loop() {
		w := httptest.NewRecorder()
		a.handleOpenAPIListSends(w, req)
		if w.Code != 200 || !strings.Contains(w.Body.String(), "entry-000999") {
			b.Fatal(w.Code)
		}
	}
	b.ReportMetric(float64(reads.Load())/float64(b.N), "reads/op")
}

func TestOpenAPISendCursorFixedWidth(t *testing.T) {
	a, user, path := seedQueuePage(t, 5, 32)
	path = strings.Replace(path, "/api/mail/send-queue", "/api/open/v1/send", 1) + "&limit=1&cursor="
	base := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	if _, err := a.db.Exec("UPDATE send_queue SET created_at=? WHERE id IN ('entry-000003','entry-000004')", queueTimestamp(base.Add(100*time.Millisecond))); err != nil {
		t.Fatal(err)
	}
	if _, err := a.db.Exec("UPDATE send_queue SET created_at=? WHERE id='entry-000005'", queueTimestamp(base.Add(120*time.Millisecond))); err != nil {
		t.Fatal(err)
	}
	reads := countMailQueries(t, a)
	page := func(cursor, want string) string {
		t.Helper()
		reads.Store(0)
		w := httptest.NewRecorder()
		a.handleOpenAPIListSends(w, benchHandlerReq(t, user, path+cursor))
		var out struct {
			Items      []openAPISendStatus
			NextCursor string
		}
		if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &out) != nil || len(out.Items) != 1 || out.Items[0].QueueID != want || reads.Load() != 2 {
			t.Fatalf("want %s, got %d %s (%d reads)", want, w.Code, w.Body.String(), reads.Load())
		}
		return out.NextCursor
	}
	cursor := ""
	for i, id := range []string{"entry-000005", "entry-000004", "entry-000003", "entry-000002", "entry-000001"} {
		cursor = page(cursor, id)
		if (cursor == "") != (i == 4) {
			t.Fatalf("unexpected continuation at %s", id)
		}
	}
	page("2", "entry-000003")
}

func BenchmarkOpenAPIFolderPage(b *testing.B) {
	a, ctx, mb := benchSeed(b, 10000)
	stopTestWorkers(a)
	user := benchUser(b, a)
	rare, err := a.ensureFolder(ctx, mb, "Rare")
	if err != nil {
		b.Fatal(err)
	}
	if _, err := a.db.Exec("UPDATE messages SET folder_id=? WHERE id='bench-msg-1'", rare); err != nil {
		b.Fatal(err)
	}
	reads := countMailQueries(b, a)
	for _, folder := range []string{"Rare", "Missing", "Inbox", "all"} {
		b.Run(folder, func(b *testing.B) {
			req := withChiParam(benchHandlerReq(b, user, "/api/open/v1/mailboxes/"+mb+"/messages?folder="+folder), "id", mb)
			reads.Store(0)
			for b.Loop() {
				w := httptest.NewRecorder()
				a.handleOpenAPIMailboxMessages(w, req)
				if w.Code != 200 || (folder == "Rare" && !strings.Contains(w.Body.String(), "bench-msg-1")) {
					b.Fatal(w.Code)
				}
			}
			b.ReportMetric(float64(reads.Load())/float64(b.N), "reads/op")
		})
	}
}

func TestOpenAPIFolderPageSelection(t *testing.T) {
	a, _, mb := benchSeed(t, 8)
	stopTestWorkers(a)
	if _, err := a.db.Exec("DELETE FROM messages WHERE mailbox_id=? AND id NOT LIKE 'bench-msg-%'", mb); err != nil {
		t.Fatal(err)
	}
	if _, err := a.db.Exec("UPDATE messages SET received_at=? WHERE mailbox_id=?", messageTimestamp(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)), mb); err != nil {
		t.Fatal(err)
	}
	user := benchUser(t, a)
	reads := countMailQueries(t, a)
	page := func(actor *User, params string, status int, n int64) ([]MailMessage, string) {
		t.Helper()
		reads.Store(0)
		w := httptest.NewRecorder()
		req := withChiParam(benchHandlerReq(t, actor, "/api/open/v1/mailboxes/"+mb+"/messages?"+params), "id", mb)
		a.handleOpenAPIMailboxMessages(w, req)
		var out struct {
			Items      []MailMessage
			NextCursor string
		}
		if w.Code != status || reads.Load() != n || json.Unmarshal(w.Body.Bytes(), &out) != nil || (out.Items != nil) != (status == 200) {
			t.Fatalf("%s: status=%d reads=%d", params, w.Code, reads.Load())
		}
		return out.Items, out.NextCursor
	}
	page(&User{ID: "other"}, "folder=Missing", 404, 1)
	page(user, "folder=Missing&cursor=bad", 400, 1)
	page(user, "folder=Missing&q=%00", 400, 1)
	if items, next := page(user, "folder=Missing", 200, 1); len(items) != 0 || next != "" {
		t.Fatal("missing folder returned data")
	}
	first, next := page(user, "limit=1", 200, 2)
	if len(first) != 1 || next == "" {
		t.Fatal("expected another inbox page")
	}
	second, last := page(user, "folder=iNbOx&limit=1&cursor="+next, 200, 2)
	if len(second) != 1 || last != "" || first[0].ID == second[0].ID {
		t.Fatalf("second page length=%d hasMore=%t firstID=%s", len(second), last != "", first[0].ID)
	}
	if _, err := a.db.Exec("INSERT INTO folders(id,mailbox_id,name,role,created_at) VALUES('legacy',?,'INBOX','custom','')", mb); err != nil {
		t.Fatal(err)
	}
	if _, err := a.db.Exec("UPDATE messages SET folder_id='legacy' WHERE id='bench-msg-1'"); err != nil {
		t.Fatal(err)
	}
	if items, _ := page(user, "folder=Inbox", 200, 2); len(items) != 3 {
		t.Fatalf("case variants returned %d messages", len(items))
	}
	if items, _ := page(user, "folder=ALL", 200, 2); len(items) != 8 {
		t.Fatalf("all returned %d messages", len(items))
	}
}

func TestOpenAPIFolderPageIndexes(t *testing.T) {
	a, _, mb := benchSeed(t, 300)
	stopTestWorkers(a)
	for filter, index := range map[string]string{"": "idx_messages_mailbox_received_id", " AND m.folder_id='one'": "idx_messages_mailbox_folder_received_id"} {
		plan := adminDeliveryQueuePlan(t, a, "SELECT m.id,m.subject,f.name"+openAPIMessageFrom+filter+" ORDER BY m.received_at DESC,m.id DESC LIMIT ?", mb, mb, benchUser(t, a).ID, 31)
		if !strings.Contains(plan, index) || strings.Contains(plan, "TEMP B-TREE") {
			t.Fatal(plan)
		}
	}
}
