package app

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestLane9SparseAdminAuditFiltersUseIndexedPages(t *testing.T) {
	const history = 8192
	a, _, mailbox := benchSeed(t, 0)
	user := benchUser(t, a)
	stopTestWorkers(a)
	// Each filter matches fewer than 100 events. Use variable fractional
	// precision and tied timestamps to exercise the handler's chronological sort.
	if _, err := a.db.Exec(
		`WITH RECURSIVE seq(i) AS (VALUES(1) UNION ALL SELECT i+1 FROM seq WHERE i<?)
		 INSERT INTO send_audit_events(id, mailbox_id, source, event, status, created_at)
		 SELECT printf('audit-%05d', i), CASE WHEN i%97=0 THEN ? ELSE '' END, 'webmail',
		   CASE WHEN i%89=0 THEN 'failed' ELSE 'queued' END,
		   CASE WHEN i%89=0 THEN 'failed' ELSE 'queued' END,
		   strftime('%Y-%m-%dT%H:%M:%S', '2026-01-01', printf('+%d seconds', i/256)) ||
		   CASE WHEN i%256<64 THEN 'Z' WHEN i%256<128 THEN '.1Z' ELSE '.120Z' END
		 FROM seq`, history, mailbox,
	); err != nil {
		t.Fatal(err)
	}
	if _, err := a.db.Exec("ANALYZE"); err != nil {
		t.Fatal(err)
	}
	tr, db := lane9TraceReads(t, a)
	for _, tc := range []struct {
		param, value, column string
		spacing              int
	}{
		{"mailboxId", mailbox, "mailbox_id", 97},
		{"event", "failed", "event", 89},
	} {
		t.Run(tc.param, func(t *testing.T) {
			const limit = 17
			params := url.Values{tc.param: {tc.value}, "limit": {strconv.Itoa(limit)}}
			var want []string
			for i := history / tc.spacing * tc.spacing; i > 0; i -= tc.spacing {
				want = append(want, fmt.Sprintf("audit-%05d", i))
			}
			for start := 0; start < len(want); start += limit {
				end := min(start+limit, len(want))
				req := benchHandlerReq(t, user, "/api/admin/send-audit?"+params.Encode())
				rec := httptest.NewRecorder()
				tr.reads = nil
				before := time.Now()
				a.handleAdminSendAudit(rec, req)
				elapsed := time.Since(before)
				var page sendAuditPage
				if err := json.Unmarshal(rec.Body.Bytes(), &page); err != nil || rec.Code != http.StatusOK {
					t.Fatalf("HTTP %d decode=%v", rec.Code, err)
				}
				assertSendAuditIDs(t, page.Items, want[start:end])
				if (page.NextCursor != "") != (end < len(want)) {
					t.Fatalf("unexpected continuation after items %d–%d", start, end)
				}
				t.Logf("page=%d rows=%d reads=%d elapsed=%v", start/limit+1, len(page.Items), len(tr.reads), elapsed)
				if len(tr.reads) != 1 {
					t.Fatalf("want one read, got %d", len(tr.reads))
				}
				// Check both searches in SQLite's actual plan. The main query
				// bounds the exact sort; the subquery finds the boundary second.
				plan := tr.reads[0].plan(t, db)
				seek := "(" + tc.column + "=?"
				if strings.Count(plan, seek) < 2 || !strings.Contains(plan, seek+" AND created_at>?") ||
					(start > 0 && strings.Count(plan, "created_at<?") < 2) {
					t.Fatalf("page at %d lacks scoped range searches: %s", start, plan)
				}
				if start == limit {
					t.Log(plan)
				}
				params.Set("cursor", page.NextCursor)
			}
		})
	}
}
