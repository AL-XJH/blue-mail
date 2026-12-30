package app

import (
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"net/url"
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

// A whole-second string sorts after its fractional variants in the raw
// index. Use the known chronological order, including ties broken by ID.
func TestAdminSendAuditLegacyOffsetWindow(t *testing.T) {
	a, user, _ := seedQueuePage(t, 1, 32)
	var ids []string
	for second := 12; second >= 0; second-- {
		for _, part := range []struct{ id, frac string }{{"a", ".100000001"}, {"d", ".1"}, {"c", ".100000000"}, {"f", ""}, {"b", ".000000000"}} {
			id := fmt.Sprintf("%02d-%s", second, part.id)
			stamp := fmt.Sprintf("2026-02-01T11:59:%02d%sZ", second, part.frac)
			if _, err := a.db.Exec(`INSERT INTO send_audit_events(id,queue_id,source,event,status,created_at) VALUES(?,'entry-000001','webmail','queued','queued',?)`, id, stamp); err != nil {
				t.Fatal(err)
			}
			ids = append(ids, id)
		}
	}
	trace, db := lane9TraceReads(t, a)
	const limit = 6
	for _, offset := range []int{0, 6, 7, 9, 10, 11, 38, 58, 59, 61, 64, 65, 99999} {
		req := benchHandlerReq(t, user, fmt.Sprintf("/api/admin/send-audit?limit=%d&cursor=%d", limit, offset))
		w := httptest.NewRecorder()
		trace.reads = nil
		a.handleAdminSendAudit(w, req)
		var page sendAuditPage
		if w.Code != 200 || len(trace.reads) != 1 || json.Unmarshal(w.Body.Bytes(), &page) != nil {
			t.Fatalf("offset %d: status %d, %d reads", offset, w.Code, len(trace.reads))
		}
		end := min(offset+limit, len(ids))
		assertSendAuditIDs(t, page.Items, ids[min(offset, end):end])
		if (page.NextCursor != "") != (end < len(ids)) {
			t.Fatalf("wrong continuation at %d", offset)
		}
		if offset > limit {
			plan := trace.reads[0].plan(t, db)
			if !strings.Contains(plan, "idx_send_audit_events_created_id (created_at>? AND created_at<?)") {
				t.Fatalf("offset %d lacks a bounded page: %s", offset, plan)
			}
		}
	}
}
