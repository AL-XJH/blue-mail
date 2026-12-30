package app

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"
)

func TestPostgresMailPaginationReadSnapshot(t *testing.T) {
	dsn := os.Getenv("BLUE_MAIL_TEST_PAGINATION_POSTGRES_DSN")
	if dsn == "" {
		t.Skip("isolated PostgreSQL test database not configured")
	}
	cfg, err := pgx.ParseConfig(dsn)
	if err != nil {
		t.Fatal("invalid PostgreSQL test configuration")
	}
	ctx := t.Context()
	writer, err := pgx.ConnectConfig(ctx, cfg)
	if err != nil {
		t.Fatal("cannot connect to PostgreSQL test database")
	}
	defer writer.Close(ctx)
	exec := func(query string) {
		t.Helper()
		if _, err := writer.Exec(ctx, query); err != nil {
			t.Fatal(err)
		}
	}
	schema := pgx.Identifier{newID("test_pagination")}.Sanitize()
	exec("CREATE SCHEMA " + schema)
	defer func() {
		if _, err := writer.Exec(ctx, "DROP SCHEMA "+schema+" CASCADE"); err != nil {
			t.Error(err)
		}
	}()
	exec("SET search_path TO " + schema)
	// Use only the columns read by this handler to isolate its behavior from schema upgrades.
	exec(`CREATE TABLE messages (
		id text PRIMARY KEY, mailbox_id text DEFAULT 'mailbox', folder_id text DEFAULT 'inbox',
		message_uid text DEFAULT '', imap_uid bigint DEFAULT 0, imap_modseq bigint DEFAULT 0,
		message_id text DEFAULT '', thread_id text DEFAULT '', subject text DEFAULT '',
		from_addr text DEFAULT '', from_name text DEFAULT '', to_addrs text DEFAULT '[]',
		cc_addrs text DEFAULT '[]', bcc_addrs text DEFAULT '[]', sent_at text DEFAULT '',
		received_at text DEFAULT '2026-01-02T03:04:05Z', snippet text DEFAULT '',
		is_read integer DEFAULT 0, is_starred integer DEFAULT 0, has_attachments integer DEFAULT 0,
		size_bytes bigint DEFAULT 0, body_text text DEFAULT ''
	)`)
	exec(`CREATE TABLE folders (id text, name text)`)
	exec(`CREATE TABLE external_imap_messages (local_message_id text)`)
	exec(`CREATE TABLE mail_labels (id text, mailbox_id text, name text, color text, sort_order integer, created_at text)`)
	exec(`CREATE TABLE message_labels (message_id text REFERENCES messages(id) ON DELETE CASCADE, label_id text)`)
	exec(`INSERT INTO messages (id) SELECT 'message-' || n FROM generate_series(10, 30) n`)
	exec(`INSERT INTO mail_labels VALUES ('label', 'mailbox', 'Original', '#000000', 0, '')`)
	exec(`INSERT INTO message_labels VALUES ('message-30', 'label')`)

	tracer := &paginationCountTracer{beforeCount: func() {
		// The page SELECT has been consumed. Commit from a separate connection
		// before the handler asks for the total or the page's labels.
		exec(`DELETE FROM messages WHERE id <> 'message-10'`)
	}}
	cfg = cfg.Copy()
	cfg.RuntimeParams["search_path"] = schema
	cfg.RuntimeParams["default_transaction_isolation"] = "read committed"
	cfg.Tracer = tracer
	a := newTestAppWithConfigValue(Config{DBDriver: databaseDriverPostgres})
	a.db = sql.OpenDB(rebindingConnector{inner: stdlib.GetConnector(*cfg)})
	defer a.db.Close()

	read := func() mailMessagePage {
		t.Helper()
		w := httptest.NewRecorder()
		r := httptest.NewRequest(http.MethodGet, "/api/mail/messages?limit=20", nil)
		a.respondMailMessageList(w, r, nil, "m.mailbox_id=? AND m.folder_id=?", []any{"mailbox", "inbox"})
		var page mailMessagePage
		if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &page) != nil {
			t.Fatalf("mail page response HTTP %d: %s", w.Code, w.Body)
		}
		return page
	}
	page := read()
	if tracer.beforeCount != nil || len(page.Items) != 20 || page.TotalCount != 21 || page.NextCursor == "" {
		t.Errorf("page has %d items, total %d, cursor present %t, writer ran %t; want 20 items, total 21, a cursor and a committed deletion",
			len(page.Items), page.TotalCount, page.NextCursor != "", tracer.beforeCount == nil)
	}
	if len(page.Items) == 0 || page.Items[0].ID != "message-30" || len(page.Items[0].Labels) != 1 || page.Items[0].Labels[0].Name != "Original" {
		t.Error("first message lost its label from the page snapshot")
	}
	page = read()
	if len(page.Items) != 1 || page.Items[0].ID != "message-10" || page.TotalCount != 1 || page.NextCursor != "" {
		t.Error("a new request did not see the committed deletion")
	}
}

type paginationCountTracer struct{ beforeCount func() }

func (p *paginationCountTracer) TraceQueryStart(ctx context.Context, _ *pgx.Conn, q pgx.TraceQueryStartData) context.Context {
	if p.beforeCount != nil && strings.HasPrefix(q.SQL, "SELECT COUNT(*) FROM messages m WHERE ") {
		beforeCount := p.beforeCount
		p.beforeCount = nil
		beforeCount()
	}
	return ctx
}

func (*paginationCountTracer) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}
