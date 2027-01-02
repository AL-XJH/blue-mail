package app

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

type contactListTimingConnector struct {
	inner     driver.Driver
	dsn       string
	held      atomic.Int64
	failClose bool
}

func (c *contactListTimingConnector) Driver() driver.Driver { return c.inner }
func (c *contactListTimingConnector) Connect(context.Context) (driver.Conn, error) {
	conn, err := c.inner.Open(c.dsn)
	if err != nil {
		return nil, err
	}
	return &contactListTimingConn{Conn: conn, state: c}, nil
}

type contactListTimingConn struct {
	driver.Conn
	state *contactListTimingConnector
}

func (c *contactListTimingConn) QueryContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Rows, error) {
	rows, err := c.Conn.(driver.QueryerContext).QueryContext(ctx, query, args)
	if err == nil && strings.HasPrefix(query, contactSelect) {
		rows = &contactListTimingRows{Rows: rows, state: c.state, start: time.Now()}
	}
	return rows, err
}

type contactListTimingRows struct {
	driver.Rows
	state *contactListTimingConnector
	start time.Time
}

func (r *contactListTimingRows) Close() error {
	err := r.Rows.Close()
	r.state.held.Add(int64(time.Since(r.start)))
	if r.state.failClose {
		return errors.New("injected contact result close failure")
	}
	return err
}

func timedContactListApp(tb testing.TB) (*App, *User, *contactListTimingConnector) {
	tb.Helper()
	a := benchNewApp(tb)
	stopTestWorkers(a)
	user := benchUser(tb, a)
	original := a.db
	state := &contactListTimingConnector{inner: original.Driver(), dsn: sqliteDSN(a.config().DBPath)}
	a.db = sql.OpenDB(state)
	a.db.SetMaxOpenConns(1)
	tb.Cleanup(func() { a.db.Close(); a.db = original })
	return a, user, state
}

func TestContactListRevisionSnapshotAndErrors(t *testing.T) {
	a, user, state := timedContactListApp(t)
	seedSparseContactBook(t, a, user.ID, 5)
	if _, err := a.db.Exec(`UPDATE contacts SET name=id, note='visible note'`); err != nil {
		t.Fatal(err)
	}
	for _, query := range []string{"", "&limit=2&offset=1", "&hasNote=false"} {
		for _, revision := range []string{"false", "true"} {
			target := "/api/me/contacts?includeRevision=" + revision + query
			rec := httptest.NewRecorder()
			a.handleListContacts(rec, benchHandlerReq(t, user, target))
			var out struct {
				Items   []contactView `json:"items"`
				HasMore bool          `json:"hasMore"`
			}
			if err := json.Unmarshal(rec.Body.Bytes(), &out); rec.Code != http.StatusOK || err != nil || out.Items == nil {
				t.Fatalf("query=%s status=%d err=%v", target, rec.Code, err)
			}
			want := 5
			if query == "&limit=2&offset=1" {
				want = 2
				if !out.HasMore {
					t.Error("lost lookahead pagination state")
				}
			} else if query == "&hasNote=false" {
				want = 0
			}
			if len(out.Items) != want {
				t.Fatalf("query=%s got %d contacts, want %d", target, len(out.Items), want)
			}
			for _, item := range out.Items {
				wantRevision := ""
				if revision == "true" {
					wantRevision = contactRevision(item.Contact)
				}
				if item.Revision != wantRevision {
					t.Error("revision differs from the returned contact snapshot")
				}
			}
		}
	}
	state.failClose = true
	rec := httptest.NewRecorder()
	a.handleListContacts(rec, benchHandlerReq(t, user, "/api/me/contacts?includeRevision=true"))
	if rec.Code != http.StatusInternalServerError || strings.Contains(rec.Body.String(), "visible note") {
		t.Errorf("close failure returned contact data: status=%d", rec.Code)
	}
}

func BenchmarkContactListRevisionConnection(b *testing.B) {
	a, user, state := timedContactListApp(b)
	seedSparseContactBook(b, a, user.ID, 2000)
	if _, err := a.db.Exec("UPDATE contacts SET note=?", strings.Repeat("note ", 205)); err != nil {
		b.Fatal(err)
	}
	for _, target := range []string{"/api/me/contacts?includeRevision=false", "/api/me/contacts?includeRevision=true", "/api/me/contacts?includeRevision=true&limit=50"} {
		b.Run(strings.TrimPrefix(target, "/api/me/contacts?"), func(b *testing.B) {
			req := benchHandlerReq(b, user, target)
			state.held.Store(0)
			b.ReportAllocs()
			for b.Loop() {
				rec := httptest.NewRecorder()
				a.handleListContacts(rec, req)
				if rec.Code != http.StatusOK {
					b.Fatalf("status=%d", rec.Code)
				}
			}
			b.ReportMetric(float64(state.held.Load())/float64(b.N), "connection-ns/op")
		})
	}
}
