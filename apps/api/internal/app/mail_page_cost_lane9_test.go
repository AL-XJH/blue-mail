package app

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"
)

// Capture the actual handler statements and bound SQLite values. Replaying them
// on the original connection keeps EXPLAIN outside both the timer and the count.
type lane9Read struct {
	statement string
	args      []any
}

type lane9Trace struct {
	base  driver.Driver
	dsn   string
	reads []lane9Read
}

func (tr *lane9Trace) Driver() driver.Driver { return tr.base }
func (tr *lane9Trace) Connect(context.Context) (driver.Conn, error) {
	c, err := tr.base.Open(tr.dsn)
	if err != nil {
		return nil, err
	}
	return &lane9ReadConn{c, tr}, nil
}

type lane9ReadConn struct {
	driver.Conn
	trace *lane9Trace
}

func (c *lane9ReadConn) QueryContext(ctx context.Context, q string, args []driver.NamedValue) (driver.Rows, error) {
	read := lane9Read{statement: q, args: make([]any, len(args))}
	for i, arg := range args {
		read.args[i] = arg.Value
	}
	c.trace.reads = append(c.trace.reads, read)
	return c.Conn.(driver.QueryerContext).QueryContext(ctx, q, args)
}
func lane9TraceReads(t *testing.T, a *App) (*lane9Trace, *sql.DB) {
	t.Helper()
	stopTestWorkers(a)
	db := a.db
	tr := &lane9Trace{base: db.Driver(), dsn: sqliteDSN(a.config().DBPath)}
	a.db = sql.OpenDB(tr)
	a.db.SetMaxOpenConns(1)
	t.Cleanup(func() { a.db.Close(); a.db = db })
	return tr, db
}
func (r lane9Read) plan(t *testing.T, db *sql.DB) string {
	t.Helper()
	rows, err := db.Query("EXPLAIN QUERY PLAN "+r.statement, r.args...)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var details []string
	for rows.Next() {
		var id, parent, unused int
		var detail string
		if err := rows.Scan(&id, &parent, &unused, &detail); err != nil {
			t.Fatal(err)
		}
		details = append(details, detail)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return strings.Join(details, " | ")
}

type lane9PageRoute struct {
	name, path string
	serve      http.HandlerFunc
	budget     int
}

func lane9PageRoutes(a *App, mb string) []lane9PageRoute {
	return []lane9PageRoute{
		{"inbox", "/api/mail/messages?mailboxId=" + mb + "&folder=Inbox", a.handleMailMessages, 5},
		{"open", "/api/open/v1/mailboxes/" + mb + "/messages?folder=Inbox", func(w http.ResponseWriter, r *http.Request) {
			a.handleOpenAPIMailboxMessages(w, withChiParam(r, "id", mb))
		}, 2},
		{"threads", "/api/mail/threads?mailboxId=" + mb, a.handleMailThreads, 3},
	}
}

func TestLane9MailboxPageQueryPlans(t *testing.T) {
	// benchSeed rotates through seven folders and groups four messages per thread.
	const n = 840
	a, ctx, mb := benchSeed(t, n)
	user := benchUser(t, a)
	stopTestWorkers(a)
	// Drop the generated welcome mail from this temporary database.
	if _, err := a.db.Exec("DELETE FROM messages WHERE id NOT LIKE 'bench-msg-%'"); err != nil {
		t.Fatal(err)
	}
	label, err := a.ensureLabel(ctx, mb, "triage", "#123456")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a.db.Exec("INSERT INTO message_labels SELECT id,?,'' FROM messages WHERE mailbox_id=?", label.ID, mb); err != nil {
		t.Fatal(err)
	}
	// Equal times across both page boundaries force the id part of the seek.
	// IDs >= 100 have equal width, so their lexicographic order is unchanged.
	tie := messageTimestamp(time.Date(2026, 2, 1, 0, 0, 0, 0, time.UTC))
	if _, err := a.db.Exec("UPDATE messages SET received_at=? WHERE mailbox_id=? AND received_at >= '2026-01-01T01:40:00Z'", tie, mb); err != nil {
		t.Fatal(err)
	}
	var inbox, threads []string
	for i := n - 1; i >= 0; i-- {
		id := fmt.Sprintf("bench-msg-%d", i)
		if i%7 == 0 {
			inbox = append(inbox, id)
		}
		if i%4 == 3 {
			threads = append(threads, id)
		}
	}
	tr, db := lane9TraceReads(t, a)
	for _, route := range lane9PageRoutes(a, mb) {
		t.Run(route.name, func(t *testing.T) {
			want := inbox
			if route.name == "threads" {
				want = threads
			}
			cursor := ""
			for start := 0; start < len(want); start += 50 {
				end := min(start+50, len(want))
				req := benchHandlerReq(t, user, route.path+"&limit=50&cursor="+url.QueryEscape(cursor))
				rec := httptest.NewRecorder()
				tr.reads = nil
				before := time.Now()
				route.serve(rec, req)
				elapsed := time.Since(before)
				var page mailMessagePage
				if err := json.Unmarshal(rec.Body.Bytes(), &page); err != nil || rec.Code != 200 {
					t.Fatalf("status=%d decode=%v", rec.Code, err)
				}
				assertMailMessageIDs(t, page.Items, want[start:end])
				if route.name == "inbox" && page.TotalCount != len(want) {
					t.Fatalf("total=%d, want %d", page.TotalCount, len(want))
				}
				for _, m := range page.Items {
					if m.ThreadCount != 4 {
						t.Fatalf("%s thread count=%d", m.ID, m.ThreadCount)
					}
					if route.name != "open" && (len(m.Labels) != 1 || m.Labels[0].ID != label.ID) {
						t.Fatalf("%s missing batched label", m.ID)
					}
				}
				if (end < len(want)) != (page.NextCursor != "") {
					t.Fatalf("wrong continuation at row %d", end)
				}
				t.Logf("rows=%d queries=%d elapsed=%v", len(page.Items), len(tr.reads), elapsed)
				if len(tr.reads) > route.budget {
					t.Errorf("got %d reads, budget %d", len(tr.reads), route.budget)
				}
				if start == 50 {
					lane9CheckPagePlan(t, db, tr.reads, route.name)
				}
				cursor = page.NextCursor
			}
		})
	}
}

func lane9CheckPagePlan(t *testing.T, db *sql.DB, reads []lane9Read, route string) {
	t.Helper()
	// Check the seek and related lookups in the SAME statement. A separate
	// total-count query can use the folder index even if the page regresses.
	seek := "mailbox_id=? AND (received_at,id)<"
	// Both Inbox routes resolve the unique folder ID before seeking the page.
	if route == "inbox" || route == "open" {
		seek = "mailbox_id=? AND folder_id=? AND (received_at,id)<"
	}
	var plans []string
	for _, read := range reads {
		plan := read.plan(t, db)
		plans = append(plans, plan)
		if !strings.Contains(plan, seek) {
			continue
		}
		// Threads need indexed lookups for both the latest visible member
		// and the visible count. Either lookup can be slow even with one SQL call.
		lookups := 1
		if route == "threads" {
			lookups++
		}
		if strings.Count(plan, "mailbox_id=? AND thread_id=?") < lookups || !strings.Contains(plan, "(local_message_id=?)") {
			t.Fatalf("unindexed conversation or import lookup: %s", plan)
		}
		return
	}
	t.Fatalf("no indexed cursor range %q in %v", seek, plans)
}

func BenchmarkLane9MailboxCursorPage(b *testing.B) {
	const n = 4200
	a, _, mb := benchSeed(b, n)
	stopTestWorkers(a)
	user := benchUser(b, a)
	// Same mid-mailbox boundary for the three views. Do not time seeding,
	// authentication or EXPLAIN, and do include response serialization.
	at := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC).Add(n / 2 * time.Minute)
	cursor := encodeMessageListCursor(at, fmt.Sprintf("bench-msg-%d", n/2))
	queries := countMailQueries(b, a)
	for _, route := range lane9PageRoutes(a, mb) {
		b.Run(route.name, func(b *testing.B) {
			req := benchHandlerReq(b, user, route.path+"&limit=50&cursor="+url.QueryEscape(cursor))
			queries.Store(0)
			b.ReportAllocs()
			var rec *httptest.ResponseRecorder
			for b.Loop() {
				rec = httptest.NewRecorder()
				route.serve(rec, req)
				if rec.Code != http.StatusOK {
					b.Fatalf("status=%d", rec.Code)
				}
			}
			var page mailMessagePage
			if err := json.Unmarshal(rec.Body.Bytes(), &page); err != nil || len(page.Items) != 50 {
				b.Fatalf("page rows=%d decode=%v", len(page.Items), err)
			}
			b.ReportMetric(float64(queries.Load())/float64(b.N), "queries/op")
		})
	}
}
