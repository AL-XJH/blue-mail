package app

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"
)

func TestLane9SendListBatchedReceipts(t *testing.T) {
	const history = 2048
	a, user, webPath := seedQueuePage(t, history, 128)
	openPath := strings.Replace(webPath, "/api/mail/send-queue", "/api/open/v1/send", 1)
	// Half the queue has no sent copy. Every third envelope also has a
	// permanently rejected recipient. The successful address is deliberately
	// shared across all envelopes, with an older transient event to supersede.
	// Tie the rows at full nanosecond precision so both APIs exercise the ID tie-breaker.
	for _, statement := range []string{
		`UPDATE send_queue SET status='delivered', created_at='2026-01-01T00:00:00.123456789Z',
 sent_message_id=CASE WHEN CAST(substr(id,7) AS INTEGER)%2=0 THEN '' ELSE sent_message_id END,
 recipients_json=CASE WHEN CAST(substr(id,7) AS INTEGER)%3=0 THEN '["to@example.test","bad@example.test"]' ELSE recipients_json END`,
		`INSERT INTO delivery_events(id,external_id,provider,queue_id,sent_message_id,recipient,status,reason,occurred_at,created_at)
 SELECT 'old-'||id,'old-'||id,'smtp',id,sent_message_id,'to@example.test','deferred','pending',created_at,created_at FROM send_queue
 UNION ALL SELECT 'done-'||id,'done-'||id,'smtp',id,sent_message_id,'to@example.test','delivered',id,'2026-01-02T00:00:00.000000000Z',created_at FROM send_queue
 UNION ALL SELECT 'reject-'||id,'reject-'||id,'smtp',id,sent_message_id,'bad@example.test','rejected',id,'2026-01-03T00:00:00.000000000Z',created_at FROM send_queue WHERE CAST(substr(id,7) AS INTEGER)%3=0`,
	} {
		if _, err := a.db.Exec(statement); err != nil {
			t.Fatal(err)
		}
	}
	tr, db := lane9TraceReads(t, a)
	fetch := func(path string, handler http.HandlerFunc, out any, limit int, cursor string, budget int) {
		t.Helper()
		req := benchHandlerReq(t, user, fmt.Sprintf("%s&limit=%d&cursor=%s", path, limit, url.QueryEscape(cursor)))
		rec := httptest.NewRecorder()
		tr.reads = nil
		start := time.Now()
		handler(rec, req)
		elapsed := time.Since(start)
		if err := json.Unmarshal(rec.Body.Bytes(), out); err != nil || rec.Code != 200 {
			t.Fatalf("%s: HTTP %d decode=%v", req.URL.Path, rec.Code, err)
		}
		t.Logf("%s limit=%d reads=%d elapsed=%v", req.URL.Path, limit, len(tr.reads), elapsed)
		if len(tr.reads) > budget {
			t.Errorf("%s reads=%d, want <=%d", req.URL.Path, len(tr.reads), budget)
		}
		if limit == 100 {
			for _, read := range tr.reads {
				t.Log(read.plan(t, db))
			}
		}
	}
	var webCursor, openCursor string
	seen := 0
	for _, limit := range []int{1, 100, 30} {
		var web struct {
			Items              []SendQueueEntry
			NextCursor         string
			Total, ActiveCount int
		}
		var open struct {
			Items      []openAPISendStatus
			NextCursor string
		}
		fetch(webPath, a.handleSendQueue, &web, limit, webCursor, 4)
		fetch(openPath, a.handleOpenAPIListSends, &open, limit, openCursor, 2)
		if len(web.Items) != limit || len(open.Items) != limit || web.Total != history || web.ActiveCount != 0 || web.NextCursor == "" || open.NextCursor == "" {
			t.Fatalf("limit=%d web=%d open=%d total=%d active=%d", limit, len(web.Items), len(open.Items), web.Total, web.ActiveCount)
		}
		for i, w := range web.Items {
			seq := history - seen - i
			id := fmt.Sprintf("entry-%06d", seq)
			o := open.Items[i]
			if w.ID != id || o.QueueID != id {
				t.Fatalf("position %d web=%s open=%s want=%s", seen+i, w.ID, o.QueueID, id)
			}
			if o.MessageID != w.SentMessageID || (o.MessageID == "") != (seq%2 == 0) || w.Status != "delivered" || o.QueueStatus != w.Status {
				t.Fatalf("wrong envelope for %s", id)
			}
			rejected := seq%3 == 0
			want := 1
			status := "delivered"
			if rejected {
				want++
				status = "partial"
			}
			if len(w.RejectedRecipients) != want-1 || len(o.RecipientStatuses) != want || o.Status != status {
				t.Fatalf("%s rejected=%d receipts=%d status=%s", id, len(w.RejectedRecipients), len(o.RecipientStatuses), o.Status)
			}
			delivered := o.RecipientStatuses[want-1]
			if delivered.Recipient != "to@example.test" || delivered.Status != "delivered" || delivered.Reason != id {
				t.Fatalf("wrong latest receipt for %s", id)
			}
			if rejected {
				r, bad := w.RejectedRecipients[0], o.RecipientStatuses[0]
				if r.Recipient != "bad@example.test" || r.Reason != id || bad.Status != "rejected" || bad.Recipient != r.Recipient || bad.Reason != r.Reason || !bad.OccurredAt.Equal(r.OccurredAt) {
					t.Fatalf("mismatched rejection for %s", id)
				}
			}
		}
		webCursor, openCursor = web.NextCursor, open.NextCursor
		seen += limit
	}
}
