package app

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"net/http/httptest"
	"sync/atomic"
	"testing"
)

// 在实际 SQLite 连接上统计 QueryContext（包括 QueryRow），不计建库和准备数据的查询。
type mailQueryConnector struct {
	inner       driver.Driver
	dsn         string
	queries     atomic.Int64
	beforeQuery func(int64)
}

func (c *mailQueryConnector) Driver() driver.Driver { return c.inner }
func (c *mailQueryConnector) Connect(context.Context) (driver.Conn, error) {
	conn, err := c.inner.Open(c.dsn)
	if err != nil {
		return nil, err
	}
	return &mailQueryConn{Conn: conn, queries: &c.queries, beforeQuery: c.beforeQuery}, nil
}

type mailQueryConn struct {
	driver.Conn
	queries     *atomic.Int64
	beforeQuery func(int64)
}

func (c *mailQueryConn) QueryContext(ctx context.Context, q string, args []driver.NamedValue) (driver.Rows, error) {
	n := c.queries.Add(1)
	if c.beforeQuery != nil {
		c.beforeQuery(n)
	}
	return c.Conn.(driver.QueryerContext).QueryContext(ctx, q, args)
}
func countMailQueries(tb testing.TB, a *App) *atomic.Int64 {
	tb.Helper()
	stopTestWorkers(a)
	original := a.db
	c := &mailQueryConnector{inner: original.Driver(), dsn: sqliteDSN(a.config().DBPath)}
	a.db = sql.OpenDB(c)
	a.db.SetMaxOpenConns(1)
	tb.Cleanup(func() { a.db.Close(); a.db = original })
	return &c.queries
}

func seedSharedLabels(tb testing.TB) (*App, string, *mailboxReadAccess) {
	tb.Helper()
	a, ctx, mb := benchSeed(tb, 30)
	stopTestWorkers(a)
	if _, err := a.db.Exec(`INSERT INTO users(id,email,display_name,role,password_hash,created_at,updated_at) VALUES('guest','guest@example.test','Guest','user','','','')`); err != nil {
		tb.Fatal(err)
	}
	if _, err := a.db.Exec(`INSERT INTO mailbox_shares(id,mailbox_id,owner_user_id,shared_with_user_id,scope,created_at,updated_at) SELECT 'shared',id,user_id,'guest','custom','','' FROM mailboxes WHERE id=?`, mb); err != nil {
		tb.Fatal(err)
	}
	for _, name := range []string{"first", "private", "last"} {
		l, err := a.ensureLabel(ctx, mb, name, "#123456")
		if err != nil {
			tb.Fatal(err)
		}
		if _, err := a.db.Exec("INSERT INTO message_labels SELECT id,?,'' FROM messages WHERE id LIKE 'bench-msg-%'", l.ID); err != nil {
			tb.Fatal(err)
		}
		if name != "private" {
			if _, err := a.db.Exec("INSERT INTO mailbox_share_labels VALUES('shared',?)", l.ID); err != nil {
				tb.Fatal(err)
			}
		}
	}
	return a, mb, &mailboxReadAccess{Mailbox: &Mailbox{ID: mb}, ShareID: "shared", Scope: "custom"}
}

func TestSharedPageFiltersLabelsInBulk(t *testing.T) {
	a, mb, access := seedSharedLabels(t)
	queries := countMailQueries(t, a)
	user := &User{ID: "guest"}
	req := benchHandlerReq(t, user, "/api/mail/messages?mailboxId="+mb)
	rec := httptest.NewRecorder()
	a.respondMailMessageList(rec, req, access, "m.mailbox_id=? AND m.id LIKE 'bench-msg-%'", []any{mb})
	var page mailMessagePage
	if err := json.Unmarshal(rec.Body.Bytes(), &page); err != nil || rec.Code != 200 || len(page.Items) != 30 {
		t.Fatalf("page %d %v %d", rec.Code, err, len(page.Items))
	}
	for _, m := range page.Items {
		if len(m.Labels) != 2 || m.Labels[0].Name != "first" || m.Labels[1].Name != "last" {
			t.Fatalf("labels %s %+v", m.ID, m.Labels)
		}
	}
	if n := queries.Swap(0); n != 2 {
		t.Fatalf("message page queries = %d, want 2", n)
	}
	rec = httptest.NewRecorder()
	a.handleMailLabels(rec, benchHandlerReq(t, user, "/api/mail/labels?mailboxId="+mb))
	var sidebar struct{ Items []MailLabel }
	if err := json.Unmarshal(rec.Body.Bytes(), &sidebar); err != nil || rec.Code != 200 || len(sidebar.Items) != 2 || sidebar.Items[0].Name != "first" || sidebar.Items[1].Name != "last" || sidebar.Items[0].MessageCount != 30 {
		t.Fatalf("sidebar %d %v %s", rec.Code, err, rec.Body.String())
	}
	if n := queries.Load(); n > 3 {
		t.Fatalf("sidebar queries = %d, want <= 3", n)
	}
}

func BenchmarkSharedLabelsPage(b *testing.B) {
	a, mb, access := seedSharedLabels(b)
	req := benchHandlerReq(b, &User{ID: "guest"}, "/api/mail/messages?mailboxId="+mb)
	queries := countMailQueries(b, a)
	for b.Loop() {
		rec := httptest.NewRecorder()
		a.respondMailMessageList(rec, req, access, "m.mailbox_id=? AND m.id LIKE 'bench-msg-%'", []any{mb})
		if rec.Code != 200 {
			b.Fatal(rec.Code)
		}
	}
	b.ReportMetric(float64(queries.Load())/float64(b.N), "queries/op")
}

func TestMailSearchPageSharesSnapshotWithCountAndLabels(t *testing.T) {
	for _, filter := range []string{"subject=subject", "q=subject"} {
		t.Run(filter, func(t *testing.T) {
			a, ctx, mb := benchSeed(t, 31)
			stopTestWorkers(a)
			user := benchUser(t, a)
			label, err := a.ensureLabel(ctx, mb, "before", "")
			if err != nil {
				t.Fatal(err)
			}
			writer := a.db
			if _, err := writer.Exec("INSERT INTO message_labels SELECT id,?,'' FROM messages WHERE id LIKE 'bench-msg-%'", label.ID); err != nil {
				t.Fatal(err)
			}
			// 第一条查询完成后，另一条 WAL 连接在统计或加载标签前删除整页。
			var deleted int64
			connector := &mailQueryConnector{inner: writer.Driver(), dsn: sqliteDSN(a.config().DBPath), beforeQuery: func(n int64) {
				if n != 2 {
					return
				}
				res, err := writer.Exec("DELETE FROM messages WHERE id LIKE 'bench-msg-%'")
				if err != nil {
					t.Fatal(err)
				}
				deleted, err = res.RowsAffected()
				if err != nil {
					t.Fatal(err)
				}
			}}
			a.db = sql.OpenDB(connector)
			a.db.SetMaxOpenConns(1)
			t.Cleanup(func() { a.db.Close(); a.db = writer })
			load := func() mailMessagePage {
				t.Helper()
				req := benchHandlerReq(t, user, "/api/mail/messages?limit=20&"+filter)
				rec := httptest.NewRecorder()
				a.respondMailMessageList(rec, req, nil, "m.mailbox_id=? AND m.id LIKE 'bench-msg-%'", []any{mb})
				var page mailMessagePage
				if err := json.Unmarshal(rec.Body.Bytes(), &page); err != nil || rec.Code != 200 {
					t.Fatalf("%d %v", rec.Code, err)
				}
				return page
			}
			page := load()
			if deleted != 31 || len(page.Items) != 20 || page.TotalCount != 31 || page.NextCursor == "" {
				t.Fatalf("deleted=%d items=%d total=%d", deleted, len(page.Items), page.TotalCount)
			}
			for _, msg := range page.Items {
				if len(msg.Labels) != 1 || msg.Labels[0].ID != label.ID {
					t.Fatalf("%s labels=%+v", msg.ID, msg.Labels)
				}
			}
			if next := load(); next.TotalCount != 0 || len(next.Items) != 0 {
				t.Fatalf("next request still sees %d messages", next.TotalCount)
			}
		})
	}
}
