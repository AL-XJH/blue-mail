package app

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestSendQueueFixedWidthPaginationAndBounds(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	a.updateConfig(func(cfg *Config) { cfg.SMTPHost = "127.0.0.1" })
	client := audit118Client(t, a)
	user, mb := defaultAdminUserAndMailbox(t, a)
	base := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	var ids []string
	for _, ms := range []int{0, 100, 120} {
		id, err := a.enqueueSend(t.Context(), sendQueueInput{UserID: user.ID, MailboxID: mb.ID, MessageID: "<" + newID("stamp") + "@example.test>", Source: sendSourceWebmail, MailFrom: mb.Address, HeaderFrom: mb.Address, Recipients: []string{"recipient@example.test"}, MIMEBytes: []byte("Subject: test\r\n\r\nbody"), Now: base.Add(time.Duration(ms) * time.Millisecond)})
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, id)
	}
	check := func(query string, want string, total int) string {
		t.Helper()
		var page struct {
			Items      []SendQueueEntry
			NextCursor string
			Total      int
		}
		code := client.do("GET", "/api/mail/send-queue?limit=1&"+query, nil, &page)
		if code != http.StatusOK || page.Total != total || len(page.Items) != 1 || page.Items[0].ID != want {
			t.Errorf("query=%s status=%d page=%+v want %s total=%d", query, code, page, want, total)
		}
		return page.NextCursor
	}
	cursor := check("", ids[2], 3)
	cursor = check("cursor="+cursor, ids[1], 3)
	if next := check("cursor="+cursor, ids[0], 3); next != "" {
		t.Error("unexpected continuation")
	}
	check("from=2026-01-01T00:00:00Z&to=2026-01-01T00:00:00.1Z", ids[1], 2)
	check("from=2026-01-01T08:00:00.1%2B08:00", ids[2], 2)
}

func seedQueuePage(tb testing.TB, n, size int) (*App, *User, string) {
	tb.Helper()
	a, _, mb := benchSeed(tb, 0)
	stopTestWorkers(a)
	user := benchUser(tb, a)
	if _, err := a.db.Exec(`WITH RECURSIVE q(i) AS (VALUES(1) UNION ALL SELECT i+1 FROM q WHERE i<?)
 INSERT INTO send_queue(id,user_id,mailbox_id,sent_message_id,message_id,source,mail_from,header_from,recipients_json,mime_base64,status,next_attempt_at,created_at,updated_at)
 SELECT printf('entry-%06d',i),?,?,'sent-'||i,'<m'||i||'@example.test>','webmail','from@example.test','from@example.test','["to@example.test"]',
 CASE WHEN i%2=0 THEN '' ELSE ? END, CASE WHEN i%2=0 THEN 'delivered' ELSE 'failed' END,'','2026-01-01T00:00:00.000000000Z','' FROM q`, n, user.ID, mb, strings.Repeat("A", size)); err != nil {
		tb.Fatal(err)
	}
	return a, user, "/api/mail/send-queue?mailboxId=" + mb
}

func BenchmarkSendQueuePage(b *testing.B) {
	for _, tc := range []struct {
		name    string
		n, size int
	}{{"large-payload", 16, 1 << 20}, {"history", 5000, 32}} {
		b.Run(tc.name, func(b *testing.B) {
			a, user, path := seedQueuePage(b, tc.n, tc.size)
			req := benchHandlerReq(b, user, path)
			queries := countMailQueries(b, a)
			b.ReportAllocs()
			for b.Loop() {
				rec := httptest.NewRecorder()
				a.handleSendQueue(rec, req)
				if rec.Code != 200 {
					b.Fatal(rec.Body.String())
				}
			}
			b.ReportMetric(float64(queries.Load())/float64(b.N), "queries/op")
		})
	}
}

func TestSendQueuePageCountsAndPayload(t *testing.T) {
	a, user, path := seedQueuePage(t, 6, 1<<16)
	queries := countMailQueries(t, a)
	for _, tc := range []struct {
		suffix       string
		total, items int
	}{{"", 6, 6}, {"&limit=2", 6, 2}, {"&cursor=6", 6, 0}, {"&status=delivered", 3, 3}, {"&q=m1", 1, 1}, {"&q=m&limit=1", 6, 1}, {"&messageId=sent-3&cursor=1", 1, 0}, {"&messageId=sent-3", 1, 1}, {"&q=absent", 0, 0}} {
		queries.Store(0)
		rec := httptest.NewRecorder()
		a.handleSendQueue(rec, benchHandlerReq(t, user, path+tc.suffix))
		var page struct {
			Items              []SendQueueEntry
			Total, ActiveCount int
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &page); err != nil || rec.Code != 200 || page.Total != tc.total || page.ActiveCount != 3 || len(page.Items) != tc.items {
			t.Fatalf("%s status=%d body=%s err=%v", tc.suffix, rec.Code, rec.Body.String(), err)
		}
		for _, item := range page.Items {
			if item.PayloadAvailable != (item.Status == "failed") {
				t.Fatalf("payload flag %+v", item)
			}
		}
		if n := queries.Load(); n > 4 {
			t.Fatalf("%s queries=%d, want <= 4", tc.suffix, n)
		}
	}
}
