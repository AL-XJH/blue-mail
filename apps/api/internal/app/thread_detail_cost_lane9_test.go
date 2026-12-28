package app

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"
)

// Fill one long thread alongside unrelated messages. The viewer can read a
// folder and a label, but cannot read the other folder or see its private label.
func lane9ThreadDetailFixture(tb testing.TB, members int) (*App, *http.Request, []string, []string) {
	tb.Helper()
	a, _, mailbox := benchSeed(tb, members+2048)
	stopTestWorkers(a)
	seedShareScopes(tb, a)
	_, external := seedExternalIMAPUIDBatch(tb, a, 1)
	for _, change := range []struct {
		query string
		args  []any
	}{
		{"INSERT INTO mailbox_share_folders(share_id,folder_id) VALUES('share','f000')", nil},
		{"INSERT INTO mailbox_share_labels(share_id,label_id) VALUES('share','l000')", nil},
		{`UPDATE messages SET thread_id='review',folder_id=CASE WHEN CAST(substr(id,11) AS INTEGER)%3=0 THEN 'f000' ELSE 'f001' END,
			 subject=CASE WHEN CAST(substr(id,11) AS INTEGER)%19=0 OR id='bench-msg-7' THEN 'review follow-up' ELSE 'review' END
			 WHERE mailbox_id=? AND id LIKE 'bench-msg-%' AND CAST(substr(id,11) AS INTEGER)<?`, []any{mailbox, members}},
		{`INSERT INTO message_labels(message_id,label_id,created_at) SELECT id,'l000','' FROM messages WHERE thread_id='review' AND CAST(substr(id,11) AS INTEGER)%3=1`, nil},
		{`INSERT INTO message_labels(message_id,label_id,created_at) SELECT id,'l001','' FROM messages WHERE thread_id='review'`, nil},
		{`UPDATE external_imap_messages SET local_message_id='bench-msg-7' WHERE account_id=?`, []any{external.ID}},
	} {
		if _, err := a.db.Exec(change.query, change.args...); err != nil {
			tb.Fatal(err)
		}
	}
	var visible, matched []string
	for i := range members {
		if i%3 == 2 || i == 7 {
			continue
		}
		id := fmt.Sprintf("bench-msg-%d", i)
		visible = append(visible, id)
		if i%19 == 0 {
			matched = append(matched, id)
		}
	}
	const anchor = "bench-msg-0"
	req := benchHandlerReq(tb, &User{ID: "viewer"}, "/api/mail/messages/"+anchor+"/thread?subject=follow-up")
	return a, withChiParam(req, "id", anchor), visible, matched
}

func lane9CheckThreadDetail(tb testing.TB, rec *httptest.ResponseRecorder, visible, matched []string) {
	tb.Helper()
	var result struct {
		Items                []MailMessage
		MatchedMessageIDs    []string
		UnreadCount          int
		FirstUnreadMessageID string
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &result); err != nil || rec.Code != http.StatusOK {
		tb.Fatalf("thread status=%d decode=%v", rec.Code, err)
	}
	if len(result.Items) != len(visible) || !slices.Equal(result.MatchedMessageIDs, matched) {
		tb.Fatalf("visible=%d want=%d, matches=%v want=%v", len(result.Items), len(visible), result.MatchedMessageIDs, matched)
	}
	unread := 0
	for i, item := range result.Items {
		if item.ID != visible[i] || item.ThreadCount != len(visible) {
			tb.Fatalf("member %d: id=%s want=%s count=%d", i, item.ID, visible[i], item.ThreadCount)
		}
		if item.FolderID == "f000" {
			if len(item.Labels) != 0 || !item.IsRead {
				tb.Fatalf("folder member %s: labels=%v read=%v", item.ID, item.Labels, item.IsRead)
			}
		} else {
			if item.FolderID != "f001" || len(item.Labels) != 1 || item.Labels[0].ID != "l000" || item.IsRead {
				tb.Fatalf("label member %s: folder=%s labels=%v read=%v", item.ID, item.FolderID, item.Labels, item.IsRead)
			}
			unread++
		}
	}
	if result.UnreadCount != unread || result.FirstUnreadMessageID != "bench-msg-1" {
		tb.Fatalf("unread=%d want=%d first=%s", result.UnreadCount, unread, result.FirstUnreadMessageID)
	}
}

func TestLane9SharedThreadDetailQueryBudget(t *testing.T) {
	for _, tc := range []struct{ members, visible, batches int }{{751, 500, 1}, {752, 501, 2}} {
		t.Run(fmt.Sprintf("%d_visible", tc.visible), func(t *testing.T) {
			a, req, visible, matched := lane9ThreadDetailFixture(t, tc.members)
			if len(visible) != tc.visible {
				t.Fatalf("fixture has %d visible messages, want %d", len(visible), tc.visible)
			}
			trace, db := lane9TraceReads(t, a)
			rec := httptest.NewRecorder()
			start := time.Now()
			a.handleMailMessageThread(rec, req)
			t.Logf("visible=%d reads=%d handler=%v response=%d bytes", len(visible), len(trace.reads), time.Since(start), rec.Body.Len())
			lane9CheckThreadDetail(t, rec, visible, matched)
			if len(trace.reads) > 5+tc.batches {
				t.Fatalf("reads=%d, budget=%d", len(trace.reads), 5+tc.batches)
			}
			lane9CheckThreadDetailPlans(t, db, trace.reads, tc.batches)
		})
	}
}

func lane9CheckThreadDetailPlans(t *testing.T, db *sql.DB, reads []lane9Read, batches int) {
	t.Helper()
	var members, labels int
	for _, read := range reads {
		plan := read.plan(t, db)
		switch {
		case strings.Contains(plan, "(mailbox_id=? AND thread_id=?)"):
			members++
			t.Logf("thread plan: %s", plan)
			if strings.Contains(plan, "TEMP B-TREE FOR ORDER BY") || !strings.Contains(plan, "(local_message_id=?)") {
				t.Fatalf("thread must seek in display order and index import lookups: %s", plan)
			}
		case strings.Contains(plan, "mailbox_share_labels") && strings.Contains(plan, "LIST SUBQUERY"):
			labels++
			if !strings.Contains(plan, "SEARCH ml ") || !strings.Contains(plan, "message_id=?") || !strings.Contains(plan, "(share_id=?)") {
				t.Fatalf("label batch must index message and grant lookups: %s", plan)
			}
		}
	}
	if members != 1 || labels != batches {
		t.Fatalf("indexed member queries=%d want=1; indexed label queries=%d want=%d", members, labels, batches)
	}
}

func BenchmarkLane9SharedThreadDetail(b *testing.B) {
	for _, members := range []int{751, 3001} {
		b.Run(fmt.Sprintf("%d_members", members), func(b *testing.B) {
			a, req, visible, matched := lane9ThreadDetailFixture(b, members)
			reads := countMailQueries(b, a)
			b.ReportAllocs()
			var rec *httptest.ResponseRecorder
			for b.Loop() {
				rec = httptest.NewRecorder()
				a.handleMailMessageThread(rec, req)
				if rec.Code != http.StatusOK {
					b.Fatalf("status=%d", rec.Code)
				}
			}
			b.ReportMetric(float64(reads.Load())/float64(b.N), "reads/op")
			b.ReportMetric(float64(rec.Body.Len()), "response-B/op")
			lane9CheckThreadDetail(b, rec, visible, matched)
		})
	}
}
