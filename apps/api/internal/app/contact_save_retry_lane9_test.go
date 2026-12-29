package app

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"
)

// The connector runs the handler's SQLite write normally and allows the test
// to interrupt the receipt read after the write has committed.
type lane9ContactReceiptConnector struct {
	base       driver.Driver
	dsn        string
	beforeRead func(context.Context) error
}

func (c lane9ContactReceiptConnector) Driver() driver.Driver { return c.base }

func (c lane9ContactReceiptConnector) Connect(context.Context) (driver.Conn, error) {
	conn, err := c.base.Open(c.dsn)
	if err != nil {
		return nil, err
	}
	return lane9ContactReceiptConn{Conn: conn, beforeRead: c.beforeRead}, nil
}

type lane9ContactReceiptConn struct {
	driver.Conn
	beforeRead func(context.Context) error
}

func (c lane9ContactReceiptConn) QueryContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Rows, error) {
	if err := c.beforeRead(ctx); err != nil {
		return nil, err
	}
	return c.Conn.(driver.QueryerContext).QueryContext(ctx, query, args)
}

func TestLane9ContactSaveRetryAfterLostReceipt(t *testing.T) {
	a, client, _ := newAdminPaginationTest(t)
	user, _ := defaultAdminUserAndMailbox(t, a)
	const path = "/api/me/contacts"
	const address = "dispatch@example.test"
	const name = "Dispatch night shift"
	const marker = "20%!_"
	const note = "Call first\nBudget " + marker
	payload := map[string]string{"email": strings.ToUpper(address), "name": name, "note": note}

	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	atReceipt, done := make(chan struct{}), make(chan struct{})
	saver := cloneTestApp(a)
	saver.db = sql.OpenDB(lane9ContactReceiptConnector{
		base: a.db.Driver(), dsn: sqliteDSN(a.config().DBPath),
		beforeRead: func(ctx context.Context) error {
			close(atReceipt)
			<-ctx.Done()
			return ctx.Err()
		},
	})
	defer saver.db.Close()
	req := httptest.NewRequestWithContext(context.WithValue(ctx, userContextKey, user), http.MethodPost, path, strings.NewReader(jsonEncode(payload)))
	response := httptest.NewRecorder()
	go func() {
		defer close(done)
		saver.handleCreateContact(response, req)
	}()
	defer func() { cancel(); <-done }()
	select {
	case <-atReceipt:
	case <-done:
		t.Fatalf("save returned before receipt read: HTTP %d", response.Code)
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}

	// A separate HTTP request sees the committed contact before the saver has
	// a receipt. Its identity must survive a retry using a normalized address.
	read := func(query string) Contact {
		t.Helper()
		var directory struct{ Items []Contact }
		if code := client.do(http.MethodGet, path+query, nil, &directory); code != http.StatusOK || len(directory.Items) != 1 {
			t.Fatalf("directory: HTTP %d, %d contacts", code, len(directory.Items))
		}
		return directory.Items[0]
	}
	committed := read("")
	if committed.ID == "" || committed.CreatedAt.IsZero() || committed.Email != address || committed.Name != name || committed.Note != note {
		t.Fatalf("unexpected committed contact: %+v", committed)
	}
	cancel()
	<-done
	if response.Code == http.StatusCreated {
		t.Fatal("interrupted receipt was reported as a successful save")
	}

	// Use different clock values so an accidental insert or created_at rewrite
	// cannot pass merely because both requests ran under the same fixture clock.
	a.setNow(func() time.Time { return committed.CreatedAt.Add(time.Minute) })
	payload["email"] = address
	var retry Contact
	if code := client.do(http.MethodPost, path, payload, &retry); code != http.StatusCreated || retry != committed {
		t.Fatalf("retry: HTTP %d, got %+v, want %+v", code, retry, committed)
	}
	if current := read("?q=" + url.QueryEscape(marker)); current != committed {
		t.Fatalf("search after retry: got %+v, want %+v", current, committed)
	}
}
