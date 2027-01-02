package app

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"fmt"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
)

type contactGroupRowsConnector struct {
	inner driver.Driver
	dsn   string
	read  atomic.Int64
}

func (c *contactGroupRowsConnector) Driver() driver.Driver { return c.inner }
func (c *contactGroupRowsConnector) Connect(context.Context) (driver.Conn, error) {
	conn, err := c.inner.Open(c.dsn)
	if err != nil {
		return nil, err
	}
	return &contactGroupRowsConn{Conn: conn, read: &c.read}, nil
}

type contactGroupRowsConn struct {
	driver.Conn
	read *atomic.Int64
}

func (c *contactGroupRowsConn) QueryContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Rows, error) {
	rows, err := c.Conn.(driver.QueryerContext).QueryContext(ctx, query, args)
	if err == nil && strings.HasPrefix(query, "SELECT id FROM contacts WHERE user_id=") {
		rows = &contactGroupCountRows{Rows: rows, read: c.read}
	}
	return rows, err
}

type contactGroupCountRows struct {
	driver.Rows
	read *atomic.Int64
}

func (r *contactGroupCountRows) Next(values []driver.Value) error {
	err := r.Rows.Next(values)
	if err == nil {
		r.read.Add(1)
	}
	return err
}

func seedSparseContactBook(tb testing.TB, a *App, userID string, count int) {
	tb.Helper()
	tx, err := a.db.Begin()
	if err != nil {
		tb.Fatal(err)
	}
	defer tx.Rollback()
	stmt, err := tx.Prepare("INSERT INTO contacts(id,user_id,email,name,note,created_at,updated_at) VALUES(?,?,?,'Unused','','','')")
	if err != nil {
		tb.Fatal(err)
	}
	defer stmt.Close()
	for i := range count {
		if _, err := stmt.Exec(fmt.Sprintf("sparse-%d", i), userID, fmt.Sprintf("sparse-%d@example.test", i)); err != nil {
			tb.Fatal(err)
		}
	}
	if err := tx.Commit(); err != nil {
		tb.Fatal(err)
	}
}

func TestContactGroupsReadOnlyReferencedContacts(t *testing.T) {
	a := newTestApp(t)
	owner, _ := searchTestUsers(t, a)
	actor, _ := defaultAdminUserAndMailbox(t, a)
	seedSparseContactBook(t, a, actor.ID, 3000)
	var first, second contactGroup
	owner.check(t, "POST", contactGroupPath, jsonEncode(contactGroupEdit{Name: new("First"), ContactIDs: []string{"sparse-0", "sparse-1"}}), 201, &first)
	owner.check(t, "POST", contactGroupPath, jsonEncode(contactGroupEdit{Name: new("Second"), ContactIDs: []string{"sparse-2"}}), 201, &second)
	if _, err := a.db.Exec("DELETE FROM contacts WHERE id='sparse-1'"); err != nil {
		t.Fatal(err)
	}
	original := a.db
	counter := &contactGroupRowsConnector{inner: original.Driver(), dsn: sqliteDSN(a.config().DBPath)}
	a.db = sql.OpenDB(counter)
	a.db.SetMaxOpenConns(1)
	t.Cleanup(func() { a.db.Close(); a.db = original })
	path := contactGroupPath + "/" + first.ID
	checkRows := func(want int64) {
		t.Helper()
		if got := counter.read.Swap(0); got != want {
			t.Errorf("read %d contact IDs; want %d referenced live IDs", got, want)
		}
	}
	var got contactGroup
	owner.check(t, "GET", path, "", 200, &got)
	if !slices.Equal(got.ContactIDs, []string{"sparse-0"}) {
		t.Fatal(got)
	}
	checkRows(1)
	if groups := searchTestList[contactGroup](t, owner, contactGroupPath); len(groups) != 2 {
		t.Fatal(groups)
	}
	checkRows(2)
	owner.check(t, "POST", path, jsonEncode(contactGroupEdit{Name: new("Renamed")}), 200, &got)
	checkRows(2)
	owner.check(t, "POST", path, jsonEncode(contactGroupEdit{Add: []string{"sparse-3"}}), 200, &got)
	if !slices.Equal(got.ContactIDs, []string{"sparse-0", "sparse-3"}) {
		t.Fatal(got)
	}
	checkRows(3)
	owner.check(t, "POST", path, jsonEncode(contactGroupEdit{Remove: []string{"sparse-4"}}), 200, nil)
	checkRows(4)
	want := make([]string, 1001)
	for i := range want {
		want[i] = fmt.Sprintf("sparse-%d", i+10)
	}
	owner.check(t, "POST", path, jsonEncode(contactGroupEdit{ContactIDs: want}), 200, &got)
	if !slices.Equal(got.ContactIDs, want) {
		t.Fatal("batched replacement changed member order")
	}
	checkRows(1004)
	owner.check(t, "GET", contactGroupPath+"/"+second.ID, "", 200, &got)
	if !slices.Equal(got.ContactIDs, []string{"sparse-2"}) {
		t.Fatal("changed the other group")
	}
	checkRows(1)
}

func BenchmarkContactGroupsSparseBook(b *testing.B) {
	for _, count := range []int{100, 10000} {
		b.Run(fmt.Sprint(count), func(b *testing.B) {
			a := benchNewApp(b)
			stopTestWorkers(a)
			var userID string
			if err := a.db.QueryRow("SELECT id FROM users ORDER BY created_at LIMIT 1").Scan(&userID); err != nil {
				b.Fatal(err)
			}
			seedSparseContactBook(b, a, userID, count)
			if _, err := a.db.Exec("CREATE TABLE IF NOT EXISTS contact_groups (user_id TEXT PRIMARY KEY NOT NULL REFERENCES users(id) ON DELETE CASCADE, value TEXT NOT NULL, updated_at TEXT NOT NULL)"); err != nil {
				b.Fatal(err)
			}
			groups := []contactGroup{{ID: "one", Name: "One", ContactIDs: []string{"sparse-0", "sparse-1"}}, {ID: "two", Name: "Two", ContactIDs: []string{"sparse-2"}}}
			if _, err := a.db.Exec("INSERT INTO contact_groups(user_id,value,updated_at) VALUES(?,?,'')", userID, jsonEncode(groups)); err != nil {
				b.Fatal(err)
			}
			b.ReportAllocs()
			b.ResetTimer()
			for b.Loop() {
				if groups, _, err := a.loadContactGroups(b.Context(), a.db, userID, "", nil); err != nil || len(groups) != 2 {
					b.Fatalf("groups=%v err=%v", groups, err)
				}
			}
		})
	}
}
