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

func TestLane9SparseUnreadInboxCursorCost(t *testing.T) {
	const messages, stride, limit = 4800, 100, 20
	a, ctx, mailbox := benchSeed(t, messages)
	stopTestWorkers(a)
	user := benchUser(t, a)
	inbox, err := a.ensureFolder(ctx, mailbox, "Inbox")
	if err != nil {
		t.Fatal(err)
	}
	// All but 1% of Inbox is read. Leave one unread message in Sent so a
	// lost folder constraint changes both the page and its total.
	if _, err := a.db.Exec("UPDATE messages SET is_read=1 WHERE mailbox_id=?", mailbox); err != nil {
		t.Fatal(err)
	}
	if _, err := a.db.Exec(`UPDATE messages SET folder_id=?,is_read=(CAST(substr(id,11) AS INTEGER)%?<>?)
		WHERE mailbox_id=? AND id LIKE 'bench-msg-%' AND id<>'bench-msg-1'`, inbox, stride, stride/2, mailbox); err != nil {
		t.Fatal(err)
	}
	if _, err := a.db.Exec("UPDATE messages SET is_read=0 WHERE id='bench-msg-1'"); err != nil {
		t.Fatal(err)
	}
	// Both sides of the first page boundary have the same received time.
	// All affected IDs have four digits, so descending ID breaks the tie.
	tie := time.Date(2026, 1, 2, 23, 30, 0, 0, time.UTC) // Seed minute 2850.
	if _, err := a.db.Exec(`UPDATE messages SET received_at=? WHERE folder_id=? AND is_read=0
		AND CAST(substr(id,11) AS INTEGER) BETWEEN 2650 AND 2850`, messageTimestamp(tie), inbox); err != nil {
		t.Fatal(err)
	}
	if _, err := a.db.Exec("ANALYZE"); err != nil {
		t.Fatal(err)
	}

	var want []string
	for i := messages - stride/2; i >= stride/2; i -= stride {
		want = append(want, fmt.Sprintf("bench-msg-%d", i))
	}
	trace, db := lane9TraceReads(t, a)
	for _, tc := range []struct{ name, filter string }{
		{"filter", "filter=unread"},
		{"search", "q=is%3Aunread"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const index = "idx_messages_unread_folder_received_id"
			const rangeKey = "mailbox_id=? AND folder_id=?"
			const seekKey = rangeKey + " AND (received_at,id)<"
			cursor := ""
			for start := 0; ; start += limit {
				end := min(start+limit, len(want))
				query := fmt.Sprintf("/api/mail/messages?mailboxId=%s&folder=Inbox&limit=%d&%s&cursor=%s", mailbox, limit, tc.filter, url.QueryEscape(cursor))
				req := benchHandlerReq(t, user, query)
				rec := httptest.NewRecorder()
				trace.reads = nil
				before := time.Now()
				a.handleMailMessages(rec, req)
				elapsed := time.Since(before)
				var page mailMessagePage
				if err := json.Unmarshal(rec.Body.Bytes(), &page); err != nil || rec.Code != http.StatusOK {
					t.Fatalf("status=%d decode=%v body=%s", rec.Code, err, rec.Body.String())
				}
				assertMailMessageIDs(t, page.Items, want[min(start, len(want)):end])
				if page.TotalCount != len(want) || (page.NextCursor != "") != (end < len(want)) {
					t.Fatalf("page at %d: total=%d has cursor=%t", start, page.TotalCount, page.NextCursor != "")
				}
				t.Logf("page at %d: rows=%d reads=%d handler=%v", start, len(page.Items), len(trace.reads), elapsed)
				budget := 5 // Mailbox, folder, page, count, batched labels.
				if len(page.Items) == 0 {
					budget-- // No label query on an empty page.
				}
				if len(trace.reads) > budget {
					t.Errorf("page at %d: %d reads, budget %d", start, len(trace.reads), budget)
				}
				if start == limit {
					var pageIndexed, countIndexed bool
					var plans []string
					for _, read := range trace.reads {
						plan := read.plan(t, db)
						plans = append(plans, plan)
						// The cursor needs time ordering. The separate count can also
						// seek exactly the unread range on the covering usage index.
						counting := strings.HasPrefix(read.statement, "SELECT COUNT(*) FROM messages m WHERE ")
						for _, step := range strings.Split(plan, " | ") {
							const partial = "SEARCH m USING COVERING INDEX " + index + " ("
							const usage = "SEARCH m USING COVERING INDEX idx_messages_mailbox_usage ("
							if counting {
								countIndexed = countIndexed || step == partial+rangeKey+")" || step == usage+rangeKey+" AND is_read=?)"
							} else {
								pageIndexed = pageIndexed || strings.HasPrefix(step, partial+seekKey)
							}
						}
					}
					if !pageIndexed || !countIndexed {
						t.Fatalf("covering range missing for page=%t or count=%t: %v", !pageIndexed, !countIndexed, plans)
					}
				}
				if len(page.Items) == 0 {
					break
				}
				cursor = page.NextCursor
				if cursor == "" {
					// Simulate following a stale cursor after older matches were
					// removed. An empty page still reports the full filter total.
					last := page.Items[len(page.Items)-1]
					cursor = encodeMessageListCursor(last.ReceivedAt, last.ID)
				}
			}
		})
	}
}

// Compare the two covering ranges SQLite may use for the count. The page
// still needs the partial index because it also seeks on received_at and id.
func BenchmarkUnreadFolderCountRanges(b *testing.B) {
	a, mb, inbox := seedSparseFolderFilters(b, 8000)
	for _, index := range []string{"idx_messages_unread_folder_received_id", "idx_messages_mailbox_usage"} {
		b.Run(index, func(b *testing.B) {
			query := `SELECT COUNT(*) FROM messages m INDEXED BY ` + index + ` WHERE m.mailbox_id=? AND m.folder_id=? AND m.is_read=0 AND ` + localListMessageSQLite
			stmt, err := a.db.Prepare(query)
			if err != nil {
				b.Fatal(err)
			}
			defer stmt.Close()
			for b.Loop() {
				var n int
				if err := stmt.QueryRow(mb, inbox).Scan(&n); err != nil || n != 80 {
					b.Fatal(n, err)
				}
			}
		})
	}
}
