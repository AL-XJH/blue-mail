package app

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"net/http/httptest"
	"slices"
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

// 用另一条 WAL 连接在授权后撤销访问，或在读到正文、会话 ID 后删除邮件。
func TestMessageDetailReadSnapshot(t *testing.T) {
	for _, mode := range []string{"thread", "legacy", "detail", "revoked", "revised", "disabled"} {
		t.Run(mode, func(t *testing.T) {
			a, mb, _ := seedSharedLabels(t)
			user := benchUser(t, a)
			const id = "bench-msg-0"
			writer := a.db
			if mode == "revoked" || mode == "revised" {
				user = &User{ID: "guest"}
			}
			if mode == "legacy" {
				if _, err := writer.Exec("UPDATE messages SET thread_id='' WHERE id=?", id); err != nil {
					t.Fatal(err)
				}
			}
			if mode == "detail" {
				if _, err := writer.Exec("INSERT INTO attachments(id,message_id,filename,content_type,size_bytes,storage_path,created_at) VALUES('file',?,'before.pdf','application/pdf',10,'','')", id); err != nil {
					t.Fatal(err)
				}
			}
			changed := false
			connector := &mailQueryConnector{inner: writer.Driver(), dsn: sqliteDSN(a.config().DBPath), beforeQuery: func(n int64) {
				// 第一次查授权，第二次在事务内复核并读取邮件，第三次加载关联数据。
				want := int64(3)
				if mode == "disabled" || mode == "revoked" || mode == "revised" {
					want = 2
				}
				if n != want {
					return
				}
				query, arg := "DELETE FROM messages WHERE id=?", id
				if mode == "revised" {
					query, arg = "UPDATE mailbox_shares SET allow_attachments=0,version=version+1 WHERE id=?", "shared"
				}
				if mode == "revoked" {
					query, arg = "UPDATE mailbox_shares SET revoked_at='now',version=version+1 WHERE id=?", "shared"
				}
				if mode == "disabled" {
					query, arg = "UPDATE mailboxes SET status='disabled' WHERE id=?", mb
				}
				res, err := writer.Exec(query, arg)
				if err != nil {
					t.Fatal(err)
				}
				rows, err := res.RowsAffected()
				if err != nil || rows != 1 {
					t.Fatalf("rows=%d err=%v", rows, err)
				}
				changed = true
			}}
			a.db = sql.OpenDB(connector)
			a.db.SetMaxOpenConns(1)
			t.Cleanup(func() { a.db.Close(); a.db = writer })
			load := func() *httptest.ResponseRecorder {
				req := withChiParam(benchHandlerReq(t, user, "/api/mail/messages/"+id+"?markRead=0&q=subject"), "id", id)
				rec := httptest.NewRecorder()
				switch mode {
				case "detail", "disabled":
					a.handleMailMessage(rec, req)
				case "legacy":
					req.URL.RawQuery = ""
					a.handleMailMessageThread(rec, req)
				default:
					a.handleMailMessageThread(rec, req)
				}
				return rec
			}
			rec := load()
			if !changed {
				t.Fatal("writer did not run")
			}
			if mode == "revoked" || mode == "revised" || mode == "disabled" {
				if rec.Code != 404 {
					t.Errorf("stale authorization status=%d", rec.Code)
				}
				return
			}
			if rec.Code != 200 {
				t.Fatalf("status=%d", rec.Code)
			}
			if mode == "detail" {
				var msg MailMessage
				if err := json.Unmarshal(rec.Body.Bytes(), &msg); err != nil || msg.ID != id || len(msg.Attachments) != 1 || msg.Attachments[0].Filename != "before.pdf" || len(msg.Labels) != 3 {
					t.Errorf("attachments=%d labels=%d err=%v", len(msg.Attachments), len(msg.Labels), err)
				}
			} else {
				var page struct {
					Items             []MailMessage
					MatchedMessageIDs []string
				}
				if err := json.Unmarshal(rec.Body.Bytes(), &page); err != nil {
					t.Fatal(err)
				}
				found := false
				for _, m := range page.Items {
					if m.ID == id && len(m.Labels) == 3 {
						found = true
					}
				}
				if !found || mode == "thread" && !slices.Contains(page.MatchedMessageIDs, id) {
					t.Errorf("anchor with labels=%t items=%d matches=%v", found, len(page.Items), page.MatchedMessageIDs)
				}
			}
			if next := load(); next.Code != 404 {
				t.Errorf("deleted message still visible: %d", next.Code)
			}
		})
	}
}

// Change the grant on a second WAL connection immediately before the page
// query. A previously authorized request must not read the new snapshot
// using its old folder, attachment or starred scope.
func TestMailPageRechecksAccessInSnapshot(t *testing.T) {
	for _, tc := range []struct {
		name, change string
		owner        bool
		query        int64
	}{
		{"folder", "UPDATE mailbox_shares SET revoked_at='now' WHERE id='shared'", false, 4},
		{"starred", "UPDATE mailbox_shares SET include_starred=0,version=version+1 WHERE id='shared'", false, 3},
		{"threads", "UPDATE mailbox_shares SET scope='custom',version=version+1 WHERE id='shared'", false, 3},
		{"owner", "UPDATE mailboxes SET status='disabled'", true, 3},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a, mb, _ := seedSharedLabels(t)
			if _, err := a.db.Exec("UPDATE mailbox_shares SET scope='all',include_starred=1 WHERE id='shared'"); err != nil {
				t.Fatal(err)
			}
			if _, err := a.db.Exec("UPDATE messages SET folder_id=(SELECT id FROM folders WHERE mailbox_id=? AND name='Inbox'),is_starred=1,thread_id=id,imap_uid=rowid+1000 WHERE mailbox_id=?", mb, mb); err != nil {
				t.Fatal(err)
			}
			user := &User{ID: "guest"}
			if tc.owner {
				user = benchUser(t, a)
			}
			handle := a.handleMailMessages
			if tc.name == "threads" {
				handle = a.handleMailThreads
			} else if tc.name == "starred" {
				handle = a.handleStarredMessages
			}
			load := func() mailMessagePage {
				req := benchHandlerReq(t, user, "/?mailboxId="+mb+"&q=subject&limit=20")
				rec := httptest.NewRecorder()
				handle(rec, req)
				var page mailMessagePage
				if err := json.Unmarshal(rec.Body.Bytes(), &page); err != nil || rec.Code != 200 {
					t.Fatalf("status=%d err=%v", rec.Code, err)
				}
				return page
			}
			if page := load(); len(page.Items) != 20 || page.NextCursor == "" {
				t.Fatal("missing initial page")
			}
			writer := a.db
			changed := false
			connector := &mailQueryConnector{inner: writer.Driver(), dsn: sqliteDSN(a.config().DBPath), beforeQuery: func(n int64) {
				if n == tc.query {
					if _, err := writer.Exec(tc.change); err != nil {
						t.Fatal(err)
					}
					changed = true
				}
			}}
			a.db = sql.OpenDB(connector)
			a.db.SetMaxOpenConns(1)
			t.Cleanup(func() { a.db.Close(); a.db = writer })
			page := load()
			if !changed || len(page.Items) != 0 || page.NextCursor != "" || page.TotalCount != 0 {
				t.Fatalf("changed=%v stale items=%d total=%d cursor=%v", changed, len(page.Items), page.TotalCount, page.NextCursor != "")
			}
		})
	}
}
