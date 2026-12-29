package app

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestLane9ShareAuditQueryBudget(t *testing.T) {
	a := lane9ShareMatrix(t, 8)
	// Interleave unrelated histories at the same timestamps. Alternate saved
	// actor snapshots with legacy entries that require a lookup of the user.
	const events = 128
	if _, err := a.db.Exec(`WITH RECURSIVE seq(i) AS (VALUES(0) UNION ALL SELECT i+1 FROM seq WHERE i+1<?)
 INSERT INTO mailbox_share_audit_events(id,share_id,mailbox_id,actor_user_id,actor_email,event,details_json,created_at)
 SELECT id||'-'||i,id,mailbox_id,shared_with_user_id,
 CASE WHEN i%2=0 THEN 'previous@example.test' ELSE '' END,'accessed',json_object('sequence',i),
 strftime('%Y-%m-%dT%H:%M:%SZ','2026-02-01','+'||i||' seconds')
 FROM mailbox_shares CROSS JOIN seq WHERE id!='owner0-reader1' OR i=0`, events); err != nil {
		t.Fatal(err)
	}
	tr, db := lane9TraceReads(t, a)
	for _, tc := range []struct {
		name, actor, share string
		count              int
	}{
		{"single", "owner0", "owner0-reader1", 1},
		{"long", "owner0", "owner0-reader0", events},
		{"recipient", "reader0", "owner0-reader0", 0},
		{"other_owner", "owner2", "owner0-reader0", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := benchHandlerReq(t, &User{ID: tc.actor}, "/api/me/mailbox-shares/"+tc.share+"/audit")
			req = withChiParam(req, "id", tc.share)
			rec := httptest.NewRecorder()
			tr.reads = nil
			start := time.Now()
			a.handleMailboxShareAudit(rec, req)
			t.Logf("events=%d reads=%d elapsed=%v bytes=%d", tc.count, len(tr.reads), time.Since(start), rec.Body.Len())
			if tc.count == 0 {
				if rec.Code != http.StatusNotFound || len(tr.reads) > 1 || strings.Contains(rec.Body.String(), "@example.test") {
					t.Fatalf("unauthorized audit: status=%d reads=%d", rec.Code, len(tr.reads))
				}
				return
			}
			var result struct{ Items []MailboxShareAuditEvent }
			if err := json.Unmarshal(rec.Body.Bytes(), &result); err != nil || rec.Code != http.StatusOK || len(result.Items) != tc.count {
				t.Fatalf("status=%d events=%d decode=%v", rec.Code, len(result.Items), err)
			}
			for pos, event := range result.Items {
				n := tc.count - pos - 1
				email := "previous@example.test"
				if n%2 == 1 {
					email = "reader0@example.test"
				}
				if event.ShareID != tc.share || event.ID != fmt.Sprintf("%s-%d", tc.share, n) || event.Details["sequence"] != float64(n) || event.ActorEmail != email {
					t.Fatalf("event %d: id=%s timestamp=%s, want sequence %d", pos, event.ID, event.CreatedAt, n)
				}
			}
			// Owner check, two scope reads and one ordered history query, including
			// actor resolution. A separate actor query per legacy event is too costly.
			if len(tr.reads) > 4 {
				t.Fatalf("%d reads, budget 4", len(tr.reads))
			}
			var indexed bool
			for _, read := range tr.reads {
				plan := read.plan(t, db)
				if !strings.Contains(read.statement, "mailbox_share_audit_events") {
					continue
				}
				t.Log(plan)
				if !strings.Contains(plan, "(share_id=?") || strings.Contains(plan, "TEMP B-TREE") || strings.Contains(plan, "SCAN ") {
					t.Fatalf("audit requires sorting or scanning users: %s", plan)
				}
				indexed = true
			}
			if !indexed {
				t.Fatal("missing indexed audit history lookup by share")
			}
		})
	}
}
