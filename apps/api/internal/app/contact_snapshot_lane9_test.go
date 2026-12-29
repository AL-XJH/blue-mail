package app

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"sync"
	"testing"
	"time"
)

type lane9ContactSnapshotConnector struct {
	base     driver.Driver
	dsn      string
	firstRow func(context.Context) error
}

func (c lane9ContactSnapshotConnector) Driver() driver.Driver { return c.base }

func (c lane9ContactSnapshotConnector) Connect(context.Context) (driver.Conn, error) {
	conn, err := c.base.Open(c.dsn)
	if err != nil {
		return nil, err
	}
	return lane9ContactSnapshotConn{conn, c.firstRow}, nil
}

type lane9ContactSnapshotConn struct {
	driver.Conn
	firstRow func(context.Context) error
}

func (c lane9ContactSnapshotConn) QueryContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Rows, error) {
	rows, err := c.Conn.(driver.QueryerContext).QueryContext(ctx, query, args)
	if err != nil {
		return nil, err
	}
	return &lane9ContactSnapshotRows{rows, func() error { return c.firstRow(ctx) }}, nil
}

type lane9ContactSnapshotRows struct {
	driver.Rows
	firstRow func() error
}

func (r *lane9ContactSnapshotRows) Next(dest []driver.Value) error {
	err := r.Rows.Next(dest)
	if err == nil && r.firstRow != nil {
		firstRow := r.firstRow
		r.firstRow = nil
		return firstRow()
	}
	return err
}

func TestLane9ContactSearchKeepsSnapshotDuringConcurrentEdits(t *testing.T) {
	a, client, _ := newAdminPaginationTest(t)
	user, _ := defaultAdminUserAndMailbox(t, a)
	const path = "/api/me/contacts"
	const marker = "20%!_"
	search := path + "?q=" + url.QueryEscape(marker)
	save := func(email, name, note string) Contact {
		t.Helper()
		var contact Contact
		body := map[string]string{"email": email, "name": name, "note": note}
		if code := client.do(http.MethodPost, path, body, &contact); code != http.StatusCreated || contact.ID == "" || contact.Email != email || contact.Name != name || contact.Note != note {
			t.Fatalf("saving %q: status=%d contact=%+v", name, code, contact)
		}
		return contact
	}
	anchor := save("anchor@example.test", "Anchor", marker)
	departing := save("departing@example.test", "Bravo", marker)
	replaced := save("replaced@example.test", "Charlie", marker)
	joining := save("joining@example.test", "Delta", "20X!Z")

	// Stop after the actual SQLite cursor has yielded its first row. A separate
	// connection accepts the HTTP edits while the search still has rows to scan.
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	reached, release, done := make(chan struct{}), make(chan struct{}), make(chan struct{})
	resume := sync.OnceFunc(func() { close(release) })
	reader := cloneTestApp(a)
	reader.db = sql.OpenDB(lane9ContactSnapshotConnector{
		base: a.db.Driver(), dsn: sqliteDSN(a.config().DBPath),
		firstRow: func(ctx context.Context) error {
			close(reached)
			select {
			case <-release:
				return nil
			case <-ctx.Done():
				return ctx.Err()
			}
		},
	})
	defer reader.db.Close()
	req := httptest.NewRequestWithContext(context.WithValue(ctx, userContextKey, user), http.MethodGet, search, nil)
	rec := httptest.NewRecorder()
	go func() {
		defer close(done)
		reader.handleListContacts(rec, req)
	}()
	defer func() { resume(); <-done }()
	select {
	case <-reached:
	case <-done:
		t.Fatalf("reader finished before SQLite returned a row: HTTP %d", rec.Code)
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	updated := save(departing.Email, "Bravo updated", "20X!Z")
	if code := client.do(http.MethodDelete, path+"/"+replaced.ID, nil, nil); code != http.StatusOK {
		t.Fatalf("delete before replacement: HTTP %d", code)
	}
	replacement := save(replaced.Email, "Echo", marker+" new shift")
	matched := save(joining.Email, "Foxtrot", marker+" additions")
	if updated.ID != departing.ID || matched.ID != joining.ID || replacement.ID == replaced.ID {
		t.Fatal("updates must retain identity and a replacement must get a fresh ID")
	}

	resume()
	<-done
	var before, after struct{ Items []Contact }
	if err := json.Unmarshal(rec.Body.Bytes(), &before); rec.Code != http.StatusOK || err != nil {
		t.Fatalf("in-flight search: HTTP %d, %v", rec.Code, err)
	}
	if want := []Contact{anchor, departing, replaced}; !slices.Equal(before.Items, want) {
		t.Fatalf("in-flight search mixed directory states: got %+v, want %+v", before.Items, want)
	}
	if code := client.do(http.MethodGet, search, nil, &after); code != http.StatusOK {
		t.Fatalf("fresh search: HTTP %d", code)
	}
	if want := []Contact{anchor, replacement, matched}; !slices.Equal(after.Items, want) {
		t.Fatalf("fresh search returned stale matches: got %+v, want %+v", after.Items, want)
	}
}
