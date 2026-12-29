package app

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"
)

// Each owner shares a different mailbox with every reader. An owner sees one
// row of this matrix, a recipient sees a column. Both must get only their own
// labels, even when every folder has the same display name across mailboxes.
func lane9ShareMatrix(tb testing.TB, size int) *App {
	tb.Helper()
	a := benchNewApp(tb)
	stopTestWorkers(a)
	tx, err := a.db.Begin()
	if err != nil {
		tb.Fatal(err)
	}
	defer tx.Rollback()
	exec := func(q string, args ...any) {
		tb.Helper()
		if _, err := tx.Exec(q, args...); err != nil {
			tb.Fatal(err)
		}
	}
	exec(`WITH RECURSIVE seq(i) AS (VALUES(0) UNION ALL SELECT i+1 FROM seq WHERE i+1<?)
 INSERT INTO users(id,email,display_name,role,password_hash,created_at,updated_at)
 SELECT kind||i,kind||i||'@example.test',kind||i,'user','unused','',''
 FROM seq CROSS JOIN (SELECT 'owner' kind UNION ALL SELECT 'reader')`, size)
	exec(`INSERT INTO mailboxes(id,user_id,domain_id,local_part,address,display_name,password_hash,created_at,updated_at)
 SELECT 'box-'||id,id,(SELECT id FROM domains LIMIT 1),id,email,display_name,'unused','','' FROM users WHERE id LIKE 'owner%'`)
	exec(`INSERT INTO mailbox_shares(id,mailbox_id,owner_user_id,shared_with_user_id,scope,created_at,updated_at)
 SELECT m.user_id||'-'||u.id,m.id,m.user_id,u.id,
 CASE WHEN m.user_id='owner1' OR u.id='reader1' THEN 'all' ELSE 'custom' END,
 strftime('%Y-%m-%dT%H:%M:%SZ','2026-01-01','+'||(substr(m.user_id,6)*?+substr(u.id,7))||' seconds'),''
 FROM mailboxes m CROSS JOIN users u WHERE m.id LIKE 'box-%' AND u.id LIKE 'reader%'`, size)
	exec(`INSERT INTO folders(id,mailbox_id,name,sort_order,role,created_at)
 SELECT id||name,id,name,position,'custom','' FROM mailboxes CROSS JOIN
 (SELECT 'Archive A' name,2 position UNION ALL SELECT 'Review',1) WHERE id LIKE 'box-%'`)
	exec(`INSERT INTO mailbox_share_folders(share_id,folder_id)
 SELECT s.id,f.id FROM mailbox_shares s JOIN folders f ON f.mailbox_id=s.mailbox_id WHERE s.scope='custom'`)
	exec(`INSERT INTO mail_labels(id,mailbox_id,name,created_at,updated_at)
 SELECT 'label-'||id,mailbox_id,shared_with_user_id,'','' FROM mailbox_shares WHERE scope='custom'`)
	exec(`INSERT INTO mailbox_share_labels(share_id,label_id) SELECT id,'label-'||id FROM mailbox_shares WHERE scope='custom'`)
	if err := tx.Commit(); err != nil {
		tb.Fatal(err)
	}
	return a
}

func lane9CheckShares(tb testing.TB, rec *httptest.ResponseRecorder, size int, received bool) {
	tb.Helper()
	var out struct{ Items []MailboxShare }
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil || rec.Code != http.StatusOK || out.Items == nil || len(out.Items) != size {
		tb.Fatalf("status=%d items=%d want=%d decode=%v", rec.Code, len(out.Items), size, err)
	}
	for i, s := range out.Items {
		n := size - 1 - i
		owner, reader := "owner0", fmt.Sprintf("reader%d", n)
		if received {
			owner, reader = fmt.Sprintf("owner%d", n), "reader0"
		}
		box := "box-" + owner
		if s.ID != owner+"-"+reader || s.MailboxID != box || s.OwnerUserID != owner || s.SharedWithUserID != reader || s.Status != "active" {
			tb.Fatalf("wrong share at %d: %s (%s, %s)", i, s.ID, s.MailboxID, s.Status)
		}
		if s.FolderIDs == nil || s.FolderNames == nil || s.LabelIDs == nil || s.LabelNames == nil {
			tb.Fatalf("nil scope arrays for %s", s.ID)
		}
		if n == 1 {
			if s.Scope != "all" || len(s.FolderIDs)+len(s.FolderNames)+len(s.LabelIDs)+len(s.LabelNames) != 0 {
				tb.Fatalf("unexpected custom grants for %s", s.ID)
			}
			continue
		}
		if s.Scope != "custom" || !slices.Equal(s.FolderIDs, []string{box + "Review", box + "Archive A"}) || !slices.Equal(s.FolderNames, []string{"Review", "Archive A"}) || !slices.Equal(s.LabelIDs, []string{"label-" + s.ID}) || !slices.Equal(s.LabelNames, []string{reader}) {
			tb.Fatalf("scope mismatch for %s: folders=%v labels=%v", s.ID, s.FolderIDs, s.LabelIDs)
		}
	}
}

func TestLane9ShareDirectoryQueryBudget(t *testing.T) {
	const size = 32
	a := lane9ShareMatrix(t, size)
	tr, db := lane9TraceReads(t, a)
	const path = "/api/me/mailbox-shares"
	for _, tc := range []struct {
		name, user, seek string
		count            int
		received         bool
	}{
		{"empty", "reader0", "owner_user_id", 0, false},
		{"sent", "owner0", "owner_user_id", size, false},
		{"received", "reader0", "shared_with_user_id", size, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			handler, target := a.handleListMailboxShares, path
			if tc.received {
				handler, target = a.handleListReceivedMailboxShares, path+"/received"
			}
			req := benchHandlerReq(t, &User{ID: tc.user}, target)
			rec := httptest.NewRecorder()
			tr.reads = nil
			start := time.Now()
			handler(rec, req)
			t.Logf("shares=%d reads=%d elapsed=%v bytes=%d", tc.count, len(tr.reads), time.Since(start), rec.Body.Len())
			lane9CheckShares(t, rec, tc.count, tc.received)
			budget := 1
			if tc.count > 0 {
				budget += 2
			}
			if len(tr.reads) > budget {
				t.Fatalf("%d reads, budget %d", len(tr.reads), budget)
			}
			var plans []string
			for _, read := range tr.reads {
				plans = append(plans, read.plan(t, db))
			}
			plan := strings.Join(plans, " | ")
			t.Log(plan)
			if !strings.Contains(plan, "("+tc.seek+"=?") {
				t.Fatalf("missing indexed user lookup: %s", plan)
			}
			if tc.count > 0 && strings.Count(plan, "(share_id=?") < 2 {
				t.Fatalf("expected indexed folder and label lookups: %s", plan)
			}
		})
	}
}

func BenchmarkLane9ReceivedShares(b *testing.B) {
	for _, size := range []int{8, 64} {
		b.Run(fmt.Sprintf("%d_of_%d", size, size*size), func(b *testing.B) {
			a := lane9ShareMatrix(b, size)
			req := benchHandlerReq(b, &User{ID: "reader0"}, "/api/me/mailbox-shares/received")
			reads := countMailQueries(b, a)
			var rec *httptest.ResponseRecorder
			for b.Loop() {
				rec = httptest.NewRecorder()
				a.handleListReceivedMailboxShares(rec, req)
				if rec.Code != http.StatusOK {
					b.Fatal(rec.Code)
				}
			}
			b.ReportMetric(float64(reads.Load())/float64(b.N), "reads/op")
			b.ReportMetric(float64(rec.Body.Len()), "response-B/op")
			lane9CheckShares(b, rec, size, true)
		})
	}
}
