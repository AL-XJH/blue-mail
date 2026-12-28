package app

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"
)

const lane9HistoryQueue = "entry-000001"

// Keep the target sparse in both histories. Pairs share a timestamp, including
// across page boundaries, so ordering on timestamp alone is insufficient.
func lane9SeedHistory(tb testing.TB, background, events int) (*App, *User) {
	tb.Helper()
	a, user, _ := seedQueuePage(tb, background, 32)
	exec := func(stmt string, args ...any) {
		tb.Helper()
		if _, err := a.db.Exec(stmt, args...); err != nil {
			tb.Fatal(err)
		}
	}
	exec(`INSERT INTO send_audit_events(id,queue_id,mailbox_id,sent_message_id,source,event,status,recipients_json,created_at)
 SELECT 'other-'||id,id,mailbox_id,sent_message_id,source,'queued','queued',recipients_json,created_at FROM send_queue WHERE id<>?`, lane9HistoryQueue)
	exec(`WITH RECURSIVE seq(i) AS (VALUES(1) UNION ALL SELECT i+1 FROM seq WHERE i<?)
 INSERT INTO send_audit_events(id,queue_id,mailbox_id,sent_message_id,source,event,status,recipients_json,created_at)
 SELECT printf('retry-%04d',i),id,mailbox_id,sent_message_id,source,'retry','queued',recipients_json,
 printf('2026-01-01T00:00:%02d.%09dZ',(i-1)/10,((i-1)/2)%5*100000000) FROM seq JOIN send_queue ON id=?`, events, lane9HistoryQueue)
	exec(`INSERT INTO delivery_events(id,external_id,provider,queue_id,sent_message_id,recipient,status,occurred_at,created_at)
 SELECT id,id,'smtp',queue_id,sent_message_id,'to@example.test','deferred',created_at,created_at FROM send_audit_events`)
	return a, user
}

func TestLane9SendHistoryQueryPlans(t *testing.T) {
	const n = 109
	a, user := lane9SeedHistory(t, 4096, n)
	tr, db := lane9TraceReads(t, a)
	ids := make([]string, n)
	for i := range ids {
		ids[i] = fmt.Sprintf("retry-%04d", i+1)
	}
	fetch := func(path, id string, handler http.HandlerFunc, out any, budget int) string {
		t.Helper()
		req := benchHandlerReq(t, user, path)
		if id != "" {
			req = withChiParam(req, "id", id)
		}
		rec := httptest.NewRecorder()
		tr.reads = nil
		start := time.Now()
		handler(rec, req)
		elapsed := time.Since(start)
		if err := json.Unmarshal(rec.Body.Bytes(), out); err != nil || rec.Code != http.StatusOK {
			t.Fatalf("%s status=%d decode=%v", req.URL.Path, rec.Code, err)
		}
		t.Logf("%s reads=%d elapsed=%v bytes=%d", req.URL.Path, len(tr.reads), elapsed, rec.Body.Len())
		if len(tr.reads) > budget {
			t.Errorf("%s reads=%d budget=%d", req.URL.Path, len(tr.reads), budget)
		}
		var plans []string
		for _, read := range tr.reads {
			plans = append(plans, read.plan(t, db))
		}
		return strings.Join(plans, "\n")
	}
	// A rejected-recipient lookup may also use queue_id and sort its results.
	// Check ordering on the statement that actually loads each history.
	ordered := func(plans, table, key string) {
		t.Helper()
		for _, p := range strings.Split(plans, "\n") {
			if strings.Contains(p, "SEARCH "+table+" ") && strings.Contains(p, "("+key+"=?)") && !strings.Contains(p, "TEMP B-TREE") {
				return
			}
		}
		t.Fatalf("missing ordered %s lookup by %s: %s", table, key, plans)
	}
	var web sendAuditPage
	plan := fetch("/api/mail/send-queue/"+lane9HistoryQueue+"/audit", lane9HistoryQueue, a.handleSendQueueAudit, &web, 2)
	assertSendAuditIDs(t, web.Items, ids)
	ordered(plan, "send_audit_events", "queue_id")
	for _, id := range []string{lane9HistoryQueue, "sent-1"} {
		var open struct {
			AuditEvents    []SendAuditEvent
			DeliveryEvents []DeliveryEvent
		}
		plan := fetch("/api/open/v1/send/"+id+"/events", id, a.handleOpenAPISendEvents, &open, 4)
		assertSendAuditIDs(t, open.AuditEvents, ids)
		if len(open.DeliveryEvents) != n {
			t.Fatalf("%s delivery events=%d", id, len(open.DeliveryEvents))
		}
		for i, d := range open.DeliveryEvents {
			if d.ID != ids[i] || d.QueueID != lane9HistoryQueue || d.MessageID != "sent-1" || !d.OccurredAt.Equal(web.Items[i].CreatedAt) {
				t.Fatalf("%s wrong receipt at %d", id, i)
			}
		}
		ordered(plan, "send_audit_events", "queue_id")
		ordered(plan, "delivery_events", "sent_message_id")
	}
	// Admin history runs in reverse. Purging the live queue between requests
	// must only remove the join metadata, never the historical recipients.
	slices.Reverse(ids)
	cursor := ""
	messageID := "<m1@example.test>"
	for start := 0; start < n; {
		limit := 100
		if start == 0 {
			limit = 2
		}
		var page sendAuditPage
		plan := fetch(fmt.Sprintf("/api/admin/send-audit?queueId=%s&limit=%d&cursor=%s", lane9HistoryQueue, limit, url.QueryEscape(cursor)), "", a.handleAdminSendAudit, &page, 1)
		end := min(start+limit, n)
		assertSendAuditIDs(t, page.Items, ids[start:end])
		for _, event := range page.Items {
			if event.QueueID != lane9HistoryQueue || event.SentMessageID != "sent-1" || event.MailboxAddress == "" || !slices.Equal(event.Recipients, []string{"to@example.test"}) || event.MessageID != messageID {
				t.Fatalf("wrong historical envelope %s", event.ID)
			}
		}
		if (end < n) != (page.NextCursor != "") {
			t.Fatalf("wrong continuation at %d", end)
		}
		// Both the page and its boundary subquery must seek within the target queue.
		if strings.Count(plan, "(queue_id=?") < 2 || !strings.Contains(plan, "queue_id=? AND created_at>?") || (start > 0 && strings.Count(plan, "created_at<?") < 2) {
			t.Fatalf("unbounded audit page at %d: %s", start, plan)
		}
		if start == 0 {
			if _, err := db.Exec("DELETE FROM send_queue WHERE id=?", lane9HistoryQueue); err != nil {
				t.Fatal(err)
			}
			messageID = ""
		}
		cursor = page.NextCursor
		start = end
	}
}

func BenchmarkLane9SendHistory(b *testing.B) {
	for _, size := range []int{128, 16384} {
		b.Run(fmt.Sprintf("queues_%d", size), func(b *testing.B) {
			a, user := lane9SeedHistory(b, size, 109)
			reads := countMailQueries(b, a)
			for _, tc := range []struct {
				name, path string
				handler    http.HandlerFunc
			}{
				{"open", "/api/open/v1/send/" + lane9HistoryQueue + "/events", a.handleOpenAPISendEvents},
				{"admin", "/api/admin/send-audit?queueId=" + lane9HistoryQueue, a.handleAdminSendAudit},
			} {
				b.Run(tc.name, func(b *testing.B) {
					req := benchHandlerReq(b, user, tc.path)
					if tc.name == "open" {
						req = withChiParam(req, "id", lane9HistoryQueue)
					}
					reads.Store(0)
					b.ReportAllocs()
					var rec *httptest.ResponseRecorder
					for b.Loop() {
						rec = httptest.NewRecorder()
						tc.handler(rec, req)
						if rec.Code != http.StatusOK {
							b.Fatal(rec.Code)
						}
					}
					var response struct{ Items, AuditEvents, DeliveryEvents []json.RawMessage }
					if err := json.Unmarshal(rec.Body.Bytes(), &response); err != nil {
						b.Fatal(err)
					}
					if tc.name == "open" && (len(response.AuditEvents) != 109 || len(response.DeliveryEvents) != 109) || tc.name == "admin" && len(response.Items) != adminSendAuditPageSize {
						b.Fatal("incomplete history")
					}
					b.ReportMetric(float64(reads.Load())/float64(b.N), "queries/op")
				})
			}
		})
	}
}
