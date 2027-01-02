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
	"testing"
)

type mailDetailReadFault struct {
	adminCountingConnector
	stage string
	err   error
	hits  int
}

func (f *mailDetailReadFault) Connect(ctx context.Context) (driver.Conn, error) {
	conn, err := f.adminCountingConnector.Connect(ctx)
	if err != nil {
		return nil, err
	}
	return &mailDetailReadFaultConn{Conn: conn, fault: f}, nil
}

type mailDetailReadFaultConn struct {
	driver.Conn
	fault *mailDetailReadFault
}

func (c *mailDetailReadFaultConn) ExecContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Result, error) {
	return c.Conn.(driver.ExecerContext).ExecContext(ctx, query, args)
}

func (c *mailDetailReadFaultConn) QueryContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Rows, error) {
	f := c.fault
	attachments := strings.HasPrefix(query, "SELECT id,message_id,filename,")
	labels := strings.HasPrefix(query, "SELECT l.id,l.mailbox_id,l.name,")
	match := attachments && strings.HasPrefix(f.stage, "attachments-") || labels && strings.HasPrefix(f.stage, "labels-")
	if f.err == nil || !match {
		return c.Conn.(driver.QueryerContext).QueryContext(ctx, query, args)
	}
	f.hits++
	if strings.HasSuffix(f.stage, "-query") {
		return nil, f.err
	}
	rows, err := c.Conn.(driver.QueryerContext).QueryContext(ctx, query, args)
	if err != nil {
		return nil, err
	}
	return &mailDetailReadFaultRows{Rows: rows, err: f.err}, nil
}

func (c *mailDetailReadFaultConn) Begin() (driver.Tx, error) {
	tx, err := c.Conn.Begin()
	if err != nil {
		return nil, err
	}
	return &mailDetailReadFaultTx{Tx: tx, fault: c.fault}, nil
}

type mailDetailReadFaultRows struct {
	driver.Rows
	err error
}

func (r *mailDetailReadFaultRows) Next([]driver.Value) error { return r.err }

type mailDetailReadFaultTx struct {
	driver.Tx
	fault *mailDetailReadFault
}

func (tx *mailDetailReadFaultTx) Commit() error {
	if tx.fault.err != nil && tx.fault.stage == "commit" {
		tx.fault.hits++
		// A failed read-only commit must also finish the underlying transaction.
		if err := tx.Tx.Rollback(); err != nil {
			return err
		}
		return tx.fault.err
	}
	return tx.Tx.Commit()
}

func TestMailDetailReportsReadFailures(t *testing.T) {
	for _, stage := range []string{"attachments-query", "attachments-rows", "labels-query", "labels-rows", "commit"} {
		t.Run(stage, func(t *testing.T) {
			a, ctx, mailboxID := benchSeed(t, 1)
			stopTestWorkers(a)
			user := benchUser(t, a)
			const id = "bench-msg-0"
			if _, err := a.db.ExecContext(ctx, `INSERT INTO attachments(id,message_id,filename,content_type,size_bytes,storage_path,created_at) VALUES('detail-file',?,'report.txt','text/plain',4,'','')`, id); err != nil {
				t.Fatal(err)
			}
			label, err := a.ensureLabel(ctx, mailboxID, "Detail label", "#123456")
			if err != nil {
				t.Fatal(err)
			}
			if _, err := a.db.ExecContext(ctx, `INSERT INTO message_labels(message_id,label_id,created_at) VALUES(?,?,'')`, id, label.ID); err != nil {
				t.Fatal(err)
			}
			original := a.db
			fault := &mailDetailReadFault{
				adminCountingConnector: adminCountingConnector{original.Driver(), sqliteDSN(a.config().DBPath), &adminSQLCounts{}},
				stage:                  stage, err: errors.New("temporary message detail read failure"),
			}
			a.db = sql.OpenDB(fault)
			a.db.SetMaxOpenConns(1)
			t.Cleanup(func() { a.db.Close(); a.db = original })
			load := func(messageID string) *httptest.ResponseRecorder {
				req := withChiParam(benchHandlerReq(t, user, "/api/mail/messages/"+messageID+"?markRead=0"), "id", messageID)
				rec := httptest.NewRecorder()
				a.handleMailMessage(rec, req)
				return rec
			}
			failed := load(id)
			if fault.hits != 1 {
				t.Fatalf("read fault hits=%d want=1", fault.hits)
			}
			if failed.Code != http.StatusInternalServerError {
				t.Errorf("read failure status=%d body=%s, want 500", failed.Code, failed.Body.String())
			}
			if strings.Contains(failed.Body.String(), "body text") {
				t.Error("failed read returned partial message content")
			}
			if got := a.db.Stats().InUse; got != 0 {
				t.Fatalf("connections still in use after failure: %d", got)
			}
			fault.err = nil
			retried := load(id)
			if retried.Code != http.StatusOK {
				t.Fatalf("retry status=%d body=%s", retried.Code, retried.Body.String())
			}
			var msg MailMessage
			if err := json.Unmarshal(retried.Body.Bytes(), &msg); err != nil {
				t.Fatal(err)
			}
			if msg.ID != id || msg.BodyText != "body text" || len(msg.Attachments) != 1 || len(msg.Labels) != 1 {
				t.Errorf("retry lost details: id=%q body=%q attachments=%d labels=%d", msg.ID, msg.BodyText, len(msg.Attachments), len(msg.Labels))
			}
			if missing := load("missing-detail-message"); missing.Code != http.StatusNotFound {
				t.Errorf("missing message status=%d, want 404", missing.Code)
			}
		})
	}
}
