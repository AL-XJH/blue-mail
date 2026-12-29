package app

import (
	"encoding/json"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"
)

func BenchmarkAdminAuditMessageLookup(b *testing.B) {
	a, user, _ := seedQueuePage(b, 15000, 32)
	if _, err := a.db.Exec(`INSERT INTO send_audit_events(id,queue_id,mailbox_id,sent_message_id,source,event,status,created_at)
 SELECT 'audit-'||id,id,mailbox_id,sent_message_id,source,'queued',status,created_at FROM send_queue`); err != nil {
		b.Fatal(err)
	}
	reads := countMailQueries(b, a)
	req := benchHandlerReq(b, user, "/api/admin/send-audit?messageId="+url.QueryEscape("<m1@example.test>"))
	for b.Loop() {
		w := httptest.NewRecorder()
		a.handleAdminSendAudit(w, req)
		if w.Code != 200 || !strings.Contains(w.Body.String(), "audit-entry-000001") {
			b.Fatal(w.Code)
		}
	}
	b.ReportMetric(float64(reads.Load())/float64(b.N), "reads/op")
}

func TestAdminSendAuditMessagePages(t *testing.T) {
	a, user, _ := seedQueuePage(t, 55, 32)
	if _, err := a.db.Exec(`INSERT INTO send_audit_events(id,queue_id,mailbox_id,sent_message_id,source,event,status,created_at)
 SELECT 'audit-'||id,id,mailbox_id,'one-copy',source,'queued',status,
 CASE WHEN id='entry-000001' THEN '2026-01-01T00:00:00.12Z' ELSE '2026-01-01T00:00:00.1Z' END FROM send_queue`); err != nil {
		t.Fatal(err)
	}
	reads := countMailQueries(t, a)
	page := func(query string, n int) sendAuditPage {
		t.Helper()
		reads.Store(0)
		w := httptest.NewRecorder()
		a.handleAdminSendAudit(w, benchHandlerReq(t, user, "/api/admin/send-audit?messageId=one-copy&event=queued&"+query))
		var out sendAuditPage
		if w.Code != 200 || reads.Load() != 1 || json.Unmarshal(w.Body.Bytes(), &out) != nil || len(out.Items) != n {
			t.Fatalf("code=%d reads=%d rows=%d want=%d", w.Code, reads.Load(), len(out.Items), n)
		}
		return out
	}
	first := page("", 50)
	if first.Items[0].ID != "audit-entry-000001" || first.NextCursor == "" {
		t.Fatal("wrong first page")
	}
	last := page("cursor="+first.NextCursor, 5)
	legacy := page("cursor=50", 5)
	for i, item := range last.Items {
		if item.ID != legacy.Items[i].ID || item.ID >= first.Items[49].ID {
			t.Fatal("unstable audit page")
		}
	}
	page("from=2026-01-01T00:00:00.11Z", 1)
	page("from=2026-01-02", 0)
}

func TestAdminSendAuditMessageSources(t *testing.T) {
	a, user, _ := seedQueuePage(t, 3, 32)
	if _, err := a.db.Exec(`INSERT INTO messages(id,mailbox_id,message_uid,message_id,subject,from_addr,to_addrs,sent_at,received_at,snippet,body_text,body_html,created_at,updated_at)
	 SELECT 'copy',mailbox_id,'uid',message_id,'','','[]','','','','','','','' FROM send_queue WHERE id='entry-000001';
	 INSERT INTO send_audit_events(id,queue_id,sent_message_id,source,event,status,created_at) VALUES
	 ('a','entry-000001','missing','webmail','queued','queued','2026-01-01T00:00:00Z'),
	 ('b','gone','copy','webmail','queued','queued','2026-01-01T00:00:00Z'),
	 ('c','entry-000001','copy','webmail','queued','queued','2026-01-01T00:00:00Z'),
	 ('d','entry-000002','copy','webmail','queued','queued','2026-01-01T00:00:00Z'),
	 ('e','entry-000003','unrelated','webmail','queued','queued','2026-01-01T00:00:00Z')`); err != nil {
		t.Fatal(err)
	}
	const message = "<m1@example.test>"
	plan := adminDeliveryQueuePlan(t, a, "SELECT sae.id FROM send_audit_events sae WHERE "+adminAuditMessageFilter, message, message, message)
	if !strings.Contains(plan, "idx_send_queue_message_id") || !strings.Contains(plan, "SEARCH copy_msg") {
		t.Fatal(plan)
	}
	reads := countMailQueries(t, a)
	for _, tc := range []struct{ key, extra, want string }{
		{message, "", "dcba"}, {message, "&queueId=entry-000002", "d"}, {"copy", "", "dcb"}, {"missing", "", "a"},
	} {
		w := httptest.NewRecorder()
		reads.Store(0)
		a.handleAdminSendAudit(w, benchHandlerReq(t, user, "/api/admin/send-audit?messageId="+url.QueryEscape(tc.key)+tc.extra))
		var out sendAuditPage
		if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &out) != nil || reads.Load() != 1 {
			t.Fatal(w.Code, reads.Load())
		}
		var ids string
		for _, event := range out.Items {
			ids += event.ID
			if event.ID == "d" && event.MessageID != "<m2@example.test>" || event.ID == "b" && event.MessageID != message {
				t.Errorf("unexpected displayed Message-ID for %s", event.ID)
			}
		}
		if ids != tc.want {
			t.Errorf("%s%s got %s, want %s", tc.key, tc.extra, ids, tc.want)
		}
	}
}

func BenchmarkAdminAuditHistory(b *testing.B) {
	a, user, _ := seedQueuePage(b, 12000, 32)
	for _, tc := range []struct{ name, stamp, params string }{
		{"recent", "strftime('%Y-%m-%dT%H:%M:%SZ', 1767225600+rowid, 'unixepoch')", ""},
		{"offset", "strftime('%Y-%m-%dT%H:%M:%SZ', 1767225600+rowid, 'unixepoch')", "?cursor=10000"},
		{"burst", "created_at", ""},
	} {
		b.Run(tc.name, func(b *testing.B) {
			if _, err := a.db.Exec(`DELETE FROM send_audit_events;
   INSERT INTO send_audit_events(id,queue_id,mailbox_id,sent_message_id,source,event,status,created_at)
   SELECT 'audit-'||id,id,mailbox_id,sent_message_id,source,'queued',status,` + tc.stamp + ` FROM send_queue`); err != nil {
				b.Fatal(err)
			}
			req := benchHandlerReq(b, user, "/api/admin/send-audit"+tc.params)
			for b.Loop() {
				w := httptest.NewRecorder()
				a.handleAdminSendAudit(w, req)
				if w.Code != 200 || !strings.Contains(w.Body.String(), "@example.test") {
					b.Fatal(w.Code)
				}
			}
		})
	}
}

func TestAdminSendAuditMixedPrecisionPages(t *testing.T) {
	a, user, _ := seedQueuePage(t, 1, 32)
	if _, err := a.db.Exec(`INSERT INTO send_audit_events(id,queue_id,source,event,status,created_at) VALUES
 ('a','entry-000001','webmail','queued','queued','2026-01-01T00:00:00Z'),
 ('b','entry-000001','webmail','queued','queued','2026-01-01T00:00:00.000000000Z'),
 ('c','entry-000001','webmail','queued','queued','2026-01-01T00:00:00.1Z'),
 ('d','entry-000001','webmail','queued','queued','2026-01-01T00:00:00.100000000Z'),
 ('e','entry-000001','webmail','queued','queued','2026-01-01T00:00:00.100000001Z')`); err != nil {
		t.Fatal(err)
	}
	reads := countMailQueries(t, a)
	page := func(cursor, want string) string {
		t.Helper()
		w := httptest.NewRecorder()
		reads.Store(0)
		a.handleAdminSendAudit(w, benchHandlerReq(t, user, "/api/admin/send-audit?limit=2&cursor="+url.QueryEscape(cursor)))
		var out sendAuditPage
		if w.Code != 200 || reads.Load() != 1 || json.Unmarshal(w.Body.Bytes(), &out) != nil {
			t.Fatal(w.Code, reads.Load())
		}
		var got string
		for _, item := range out.Items {
			if item.MessageID != "<m1@example.test>" {
				t.Fatal("missing display join")
			}
			got += item.ID
		}
		if got != want {
			t.Fatalf("got %q want %q", got, want)
		}
		return out.NextCursor
	}
	next := page("", "ed")
	next = page(next, "cb")
	if page(next, "a") != "" {
		t.Fatal("unexpected trailing cursor")
	}
	page("2", "cb")
}

func TestAdminSendAuditOffsetAcrossSeconds(t *testing.T) {
	a, user, _ := seedQueuePage(t, 1, 32)
	_, err := a.db.Exec(`WITH RECURSIVE seq(n) AS (VALUES(0) UNION ALL SELECT n+1 FROM seq WHERE n<76)
 INSERT INTO send_audit_events(id,queue_id,source,event,status,created_at)
 SELECT printf('audit-%03d',n),'entry-000001','webmail','queued','queued',
 printf('2026-01-01T00:00:%02d',n/11)||CASE n%4 WHEN 0 THEN 'Z' WHEN 1 THEN '.2Z' WHEN 2 THEN '.200000000Z' ELSE '.000000001Z' END FROM seq`)
	if err != nil {
		t.Fatal(err)
	}
	reads := countMailQueries(t, a)
	read := func(q string) sendAuditPage {
		t.Helper()
		w := httptest.NewRecorder()
		reads.Store(0)
		a.handleAdminSendAudit(w, benchHandlerReq(t, user, "/api/admin/send-audit?"+q))
		var page sendAuditPage
		if w.Code != 200 || reads.Load() != 1 || json.Unmarshal(w.Body.Bytes(), &page) != nil {
			t.Fatalf("%s status=%d queries=%d", q, w.Code, reads.Load())
		}
		return page
	}
	all := read("limit=100").Items
	if len(all) != 77 {
		t.Fatal(len(all))
	}
	for _, offset := range []int{8, 11, 21, 33, 56, 69, 70, 76, 77, 10000} {
		page := read("limit=7&cursor=" + strconv.Itoa(offset))
		want := all[min(offset, len(all)):min(offset+7, len(all))]
		if len(page.Items) != len(want) || (page.NextCursor != "") != (offset+7 < len(all)) {
			t.Fatalf("offset=%d count=%d", offset, len(page.Items))
		}
		for i, item := range want {
			if item.ID != page.Items[i].ID {
				t.Fatalf("offset=%d index=%d got=%s want=%s", offset, i, page.Items[i].ID, item.ID)
			}
		}
	}
}
