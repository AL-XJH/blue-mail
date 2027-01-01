package app

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

type inlineMigrationPage struct {
	rows, stringBytes int
	closed            bool
}

type inlineMigrationTrace struct {
	base     driver.Driver
	dsn      string
	pages    []*inlineMigrationPage
	failPage int
	failRows bool
	err      error
}

func (tr *inlineMigrationTrace) Driver() driver.Driver { return tr.base }
func (tr *inlineMigrationTrace) Connect(context.Context) (driver.Conn, error) {
	conn, err := tr.base.Open(tr.dsn)
	if err != nil {
		return nil, err
	}
	return &inlineMigrationConn{Conn: conn, trace: tr}, nil
}

type inlineMigrationConn struct {
	driver.Conn
	trace *inlineMigrationTrace
}

func (c *inlineMigrationConn) QueryContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Rows, error) {
	if !strings.HasPrefix(query, "SELECT id,raw_path,updated_at FROM messages") {
		return c.Conn.(driver.QueryerContext).QueryContext(ctx, query, args)
	}
	page := &inlineMigrationPage{}
	c.trace.pages = append(c.trace.pages, page)
	failing := len(c.trace.pages) == c.trace.failPage
	if failing && !c.trace.failRows {
		return nil, c.trace.err
	}
	rows, err := c.Conn.(driver.QueryerContext).QueryContext(ctx, query, args)
	if err != nil {
		return nil, err
	}
	var readErr error
	if failing {
		readErr = c.trace.err
	}
	return &inlineMigrationRows{Rows: rows, page: page, readErr: readErr}, nil
}

type inlineMigrationRows struct {
	driver.Rows
	page    *inlineMigrationPage
	readErr error
}

func (r *inlineMigrationRows) Next(dest []driver.Value) error {
	if r.readErr != nil && r.page.rows == 2 {
		return r.readErr
	}
	if err := r.Rows.Next(dest); err != nil {
		return err
	}
	r.page.rows++
	for _, value := range dest {
		if value, ok := value.(string); ok {
			r.page.stringBytes += len(value)
		}
	}
	return nil
}

func (r *inlineMigrationRows) Close() error {
	r.page.closed = true
	return r.Rows.Close()
}

func traceInlineMigration(t *testing.T, a *App) *inlineMigrationTrace {
	t.Helper()
	stopTestWorkers(a)
	original := a.db
	trace := &inlineMigrationTrace{base: original.Driver(), dsn: sqliteDSN(a.config().DBPath)}
	a.db = sql.OpenDB(trace)
	a.db.SetMaxOpenConns(1)
	t.Cleanup(func() {
		a.db.Close()
		a.db = original
	})
	return trace
}

func inlineMigrationBatchFixture(t *testing.T, count int) *App {
	t.Helper()
	a, ctx, _ := benchSeed(t, count)
	stopTestWorkers(a)
	a.updateConfig(func(cfg *Config) { cfg.MaildirRoot = t.TempDir() })
	rootPath := a.config().MaildirRoot
	for i := range count {
		rawPath := filepath.Join(rootPath, "bench-msg-"+strconv.Itoa(i)+".eml")
		if err := os.WriteFile(rawPath, []byte(inlineImageRawMail), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	parsed, err := a.imageRepairParts([]byte(inlineImageRawMail), mimeHTMLWithCID)
	if err != nil || len(parsed.Attachments) != 1 {
		t.Fatalf("attachments=%d err=%v", len(parsed.Attachments), err)
	}
	part := parsed.Attachments[0]
	content, err := part.contentBytes()
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(a.config().DataDir, "attachments")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	storagePath := filepath.Join(dir, "legacy-image.bin")
	if err := os.WriteFile(storagePath, content, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := a.db.ExecContext(ctx, `UPDATE messages SET raw_path=?||id||'.eml',has_attachments=1,body_html='<p>legacy</p>'
		WHERE id LIKE 'bench-msg-%'`, rootPath+string(filepath.Separator)); err != nil {
		t.Fatal(err)
	}
	if _, err := a.db.ExecContext(ctx, `INSERT INTO attachments(id,message_id,filename,content_type,size_bytes,storage_path,content_id,created_at)
		SELECT 'batch-'||id,id,?,?,?,?, '',created_at FROM messages WHERE id LIKE 'bench-msg-%'`,
		part.Filename, part.ContentType, len(content), storagePath); err != nil {
		t.Fatal(err)
	}
	if _, err := a.db.ExecContext(ctx, `DELETE FROM system_settings WHERE key=?`, inlineImageMigrationMarker); err != nil {
		t.Fatal(err)
	}
	return a
}

func inlineMigrationRepairedCount(t *testing.T, a *App) int {
	t.Helper()
	var count int
	if err := a.db.QueryRow(`SELECT COUNT(*) FROM messages m JOIN attachments a ON a.message_id=m.id
		WHERE m.id LIKE 'bench-msg-%' AND m.body_html LIKE '%src="cid:logo@example.test"%' AND a.content_id='logo@example.test'`).Scan(&count); err != nil {
		t.Fatal(err)
	}
	return count
}

func TestInlineImageMigrationBatchesLegacyRows(t *testing.T) {
	for _, count := range []int{200, 417} {
		t.Run(strconv.Itoa(count), func(t *testing.T) {
			a := inlineMigrationBatchFixture(t, count)
			trace := traceInlineMigration(t, a)
			ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
			defer cancel()
			if err := a.migrateInlineImageContentIDs(ctx); err != nil {
				t.Fatal(err)
			}
			if got := inlineMigrationRepairedCount(t, a); got != count {
				t.Fatalf("repaired=%d, want %d", got, count)
			}
			rows, maxRows, maxBytes := 0, 0, 0
			for _, page := range trace.pages {
				rows += page.rows
				maxRows = max(maxRows, page.rows)
				maxBytes = max(maxBytes, page.stringBytes)
				if !page.closed {
					t.Fatal("candidate query left open")
				}
			}
			t.Logf("candidates=%d pages=%d max_rows=%d max_string_bytes=%d", rows, len(trace.pages), maxRows, maxBytes)
			if rows != count || maxRows > 200 || len(trace.pages) > count/200+1 {
				t.Fatalf("candidate rows=%d max_rows=%d pages=%d, want %d rows in batches of at most 200 without an extra partial-page query",
					rows, maxRows, len(trace.pages), count)
			}
			var marker string
			if err := a.db.QueryRow(`SELECT value FROM system_settings WHERE key=?`, inlineImageMigrationMarker).Scan(&marker); err != nil || marker != "v1" {
				t.Fatalf("marker=%q err=%v", marker, err)
			}
			queries := len(trace.pages)
			if err := a.migrateInlineImageContentIDs(ctx); err != nil || len(trace.pages) != queries {
				t.Fatalf("completed migration queried candidates again: pages=%d err=%v", len(trace.pages), err)
			}
		})
	}
}

func TestInlineImageMigrationBatchesPastSkippedMessages(t *testing.T) {
	a := inlineMigrationBatchFixture(t, 417)
	rows, err := a.db.Query(`SELECT raw_path FROM messages WHERE id LIKE 'bench-msg-%' ORDER BY id LIMIT 400`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var path string
		if err := rows.Scan(&path); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("Subject: no inline images\r\n\r\nplain body\r\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	rows.Close()
	trace := traceInlineMigration(t, a)
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	if err := a.migrateInlineImageContentIDs(ctx); err != nil {
		t.Fatal(err)
	}
	if got := inlineMigrationRepairedCount(t, a); got != 17 {
		t.Fatalf("repaired after two skipped batches=%d, want 17", got)
	}
	count := 0
	for _, page := range trace.pages {
		count += page.rows
		if page.rows > 200 || !page.closed {
			t.Fatalf("candidate page: %+v", page)
		}
	}
	if count != 417 {
		t.Fatalf("candidates=%d, want 417", count)
	}
}

func TestInlineImageMigrationBatchReadFailureCanResume(t *testing.T) {
	for _, rowFailure := range []bool{false, true} {
		name := "query"
		if rowFailure {
			name = "rows"
		}
		t.Run(name, func(t *testing.T) {
			a := inlineMigrationBatchFixture(t, 417)
			trace := traceInlineMigration(t, a)
			trace.failPage, trace.failRows, trace.err = 2, rowFailure, errors.New("candidate read interrupted")
			ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
			defer cancel()
			if err := a.migrateInlineImageContentIDs(ctx); !errors.Is(err, trace.err) {
				t.Fatalf("migration error=%v, want %v", err, trace.err)
			}
			var marker string
			if err := a.db.QueryRow(`SELECT value FROM system_settings WHERE key=?`, inlineImageMigrationMarker).Scan(&marker); !errors.Is(err, sql.ErrNoRows) {
				t.Fatalf("incomplete migration marker=%q err=%v", marker, err)
			}
			if got := inlineMigrationRepairedCount(t, a); got != 200 {
				t.Fatalf("repaired before retry=%d, want 200", got)
			}
			trace.failPage = 0
			if err := a.migrateInlineImageContentIDs(ctx); err != nil {
				t.Fatal(err)
			}
			if got := inlineMigrationRepairedCount(t, a); got != 417 {
				t.Fatalf("repaired after retry=%d, want 417", got)
			}
			if err := a.db.QueryRow(`SELECT value FROM system_settings WHERE key=?`, inlineImageMigrationMarker).Scan(&marker); err != nil || marker != "v1" {
				t.Fatalf("resumed migration marker=%q err=%v", marker, err)
			}
			for _, page := range trace.pages {
				if page.rows > 0 && !page.closed {
					t.Fatal("candidate query left open after retry")
				}
			}
		})
	}
}
