package app

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

type scheduledPreviewFaultConnector struct {
	inner            driver.Connector
	mode             string
	batch, failBatch int
}

func (c *scheduledPreviewFaultConnector) Driver() driver.Driver { return c.inner.Driver() }
func (c *scheduledPreviewFaultConnector) Connect(ctx context.Context) (driver.Conn, error) {
	conn, err := c.inner.Connect(ctx)
	if err != nil {
		return nil, err
	}
	return &scheduledPreviewFaultConn{Conn: conn, state: c}, nil
}

type scheduledPreviewFaultConn struct {
	driver.Conn
	state *scheduledPreviewFaultConnector
}

var errScheduledPreviewRead = errors.New("injected scheduled preview read failure")

func (c *scheduledPreviewFaultConn) QueryContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Rows, error) {
	preview := strings.HasPrefix(query, "SELECT id,payload_json FROM scheduled_sends")
	if preview {
		c.state.batch++
		if c.state.mode == "query" && c.state.batch == c.state.failBatch {
			return nil, errScheduledPreviewRead
		}
	}
	rows, err := c.Conn.(driver.QueryerContext).QueryContext(ctx, query, args)
	if err == nil && preview && c.state.batch == c.state.failBatch {
		rows = &scheduledPreviewFaultRows{Rows: rows, mode: c.state.mode}
	}
	return rows, err
}

type scheduledPreviewFaultRows struct {
	driver.Rows
	mode string
	read int
}

func (r *scheduledPreviewFaultRows) Next(dest []driver.Value) error {
	if r.read == 1 {
		switch r.mode {
		case "iterate":
			return errScheduledPreviewRead
		case "canceled":
			return context.Canceled
		}
	}
	err := r.Rows.Next(dest)
	if err == nil {
		r.read++
		if r.mode == "scan" && r.read == 2 {
			dest[1] = nil
		}
	}
	return err
}

func (r *scheduledPreviewFaultRows) Close() error {
	err := r.Rows.Close()
	if r.mode == "close" {
		return errScheduledPreviewRead
	}
	return err
}

func TestScheduledSendListReportsPreviewReadFailures(t *testing.T) {
	for _, mode := range []string{"query", "scan", "iterate", "close", "canceled"} {
		t.Run(mode, func(t *testing.T) {
			a := benchNewApp(t)
			stopTestWorkers(a)
			user, mailbox := defaultAdminUserAndMailbox(t, a)
			stamp := queueTimestamp(a.now())
			const payload = `{"subject":"scheduled subject","to":["recipient@example.test"],"text":"scheduled body"}`
			count := scheduledSendPreviewBatchSize + 2
			for i := range count {
				if _, err := a.db.Exec(`INSERT INTO scheduled_sends(id,user_id,mailbox_id,payload_json,send_at,status,created_at,updated_at) VALUES(?,?,?,?,?,'pending',?,?)`,
					fmt.Sprintf("preview-%03d", i), user.ID, mailbox.ID, payload, stamp, stamp, stamp); err != nil {
					t.Fatal(err)
				}
			}
			original := a.db
			state := &scheduledPreviewFaultConnector{
				inner: adminCountingConnector{original.Driver(), sqliteDSN(a.config().DBPath), &adminSQLCounts{}},
				mode:  mode, failBatch: 2,
			}
			a.db = sql.OpenDB(state)
			a.db.SetMaxOpenConns(1)
			t.Cleanup(func() { a.db.Close(); a.db = original })
			request := func() *httptest.ResponseRecorder {
				rec := httptest.NewRecorder()
				req := benchHandlerReq(t, user, "/api/mail/scheduled-sends?mailboxId="+mailbox.ID)
				a.handleScheduledSends(rec, req)
				return rec
			}
			rec := request()
			if rec.Code != http.StatusInternalServerError || strings.Contains(rec.Body.String(), "scheduled subject") || strings.Contains(rec.Body.String(), `"items"`) {
				t.Errorf("preview %s failure returned status %d or partial items", mode, rec.Code)
			}
			if state.batch != 2 || a.db.Stats().InUse != 0 {
				t.Fatalf("preview batches=%d connections held=%d", state.batch, a.db.Stats().InUse)
			}
			state.mode = ""
			state.batch = 0
			rec = request()
			var out struct {
				Items []ScheduledSend `json:"items"`
			}
			if err := json.NewDecoder(rec.Body).Decode(&out); err != nil || rec.Code != http.StatusOK || len(out.Items) != count {
				t.Fatalf("retry status=%d items=%d err=%v", rec.Code, len(out.Items), err)
			}
			for _, item := range out.Items {
				if item.Subject != "scheduled subject" || len(item.To) != 1 || item.To[0] != "recipient@example.test" {
					t.Error("successful retry lost its preview fields")
				}
			}
		})
	}
}
