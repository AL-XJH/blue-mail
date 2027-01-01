package app

import (
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func TestAttachmentSearchEmptyMatchesAcrossDialects(t *testing.T) {
	for _, dialect := range []struct{ driver, env string }{
		{databaseDriverSQLite, ""},
		{databaseDriverPostgres, "BLUE_MAIL_TEST_SEARCH_POSTGRES_DSN"},
		{databaseDriverMySQL, "BLUE_MAIL_TEST_SEARCH_MYSQL_DSN"},
	} {
		t.Run(dialect.driver, func(t *testing.T) {
			ctx := t.Context()
			cfg := Config{DBDriver: dialect.driver, DBPath: filepath.Join(t.TempDir(), "search.db")}
			if dialect.env != "" {
				cfg.DBDSN = os.Getenv(dialect.env)
				if cfg.DBDSN == "" {
					t.Skip("isolated test database not configured")
				}
			}
			db, err := openDatabase(ctx, cfg)
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			conn, err := db.Conn(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer conn.Close()
			exec := func(query string, args ...any) {
				t.Helper()
				if _, err := conn.ExecContext(ctx, query, args...); err != nil {
					t.Fatal(err)
				}
			}
			exec(`CREATE TEMPORARY TABLE messages (id INTEGER PRIMARY KEY, subject TEXT)`)
			exec(`CREATE TEMPORARY TABLE attachments (
				message_id INTEGER, filename TEXT, content_type VARCHAR(255), content_id TEXT, size_bytes BIGINT
			)`)
			exec(`INSERT INTO messages VALUES (1,'visible'),(2,'visible'),(3,'other subject')`)
			for _, id := range []int{1, 3} {
				for _, attachment := range []struct{ filename, mime, cid string }{
					{"report.pdf", "application/pdf", ""},
					{"inline.png", "image/png", "inline-image"},
					{"invite.ics", "text/calendar", ""},
					{"contact.vcf", "text/vcard", ""},
					{"forwarded.eml", "message/rfc822", ""},
					{"delivery.dat", "message/delivery-status", ""},
					{"disposition.dat", "message/disposition-notification", ""},
					{"feedback.dat", "message/feedback-report", ""},
				} {
					exec(`INSERT INTO attachments VALUES (?,?,?,?,?)`, id, attachment.filename, attachment.mime, attachment.cid, 1024)
				}
			}
			a := newTestAppWithConfigValue(cfg)
			for _, mode := range []struct {
				name   string
				access *mailboxReadAccess
				empty  bool
			}{
				{"default", nil, false},
				{"owner", &mailboxReadAccess{Owner: true}, false},
				{"with-attachments", &mailboxReadAccess{AllowAttachments: true}, false},
				{"without-attachments", &mailboxReadAccess{}, true},
			} {
				t.Run(mode.name, func(t *testing.T) {
					check := func(t *testing.T, key, value string, negate bool) {
						t.Helper()
						values := url.Values{"subject": {"visible"}, key: {value}}
						where, args, _, err := a.mailListFilters(values, mode.access)
						if err != nil {
							t.Fatal(err)
						}
						want := []int{1}
						if mode.empty {
							want = nil
						}
						if negate {
							want = []int{2}
							if mode.empty {
								want = []int{1, 2}
							}
						}
						rows, err := conn.QueryContext(ctx, "SELECT m.id FROM messages m WHERE m.id>0"+where+" ORDER BY m.id LIMIT 10", args...)
						if err != nil {
							t.Fatal(err)
						}
						defer rows.Close()
						var got []int
						for rows.Next() {
							var id int
							if err := rows.Scan(&id); err != nil {
								t.Fatal(err)
							}
							got = append(got, id)
						}
						if err := rows.Err(); err != nil {
							t.Fatal(err)
						}
						if !slices.Equal(got, want) {
							t.Fatalf("matched IDs %v, want %v", got, want)
						}
						var total int
						if err := conn.QueryRowContext(ctx, "SELECT COUNT(*) FROM messages m WHERE m.id>0"+where, args...).Scan(&total); err != nil {
							t.Fatal(err)
						}
						if total != len(want) {
							t.Fatalf("total %d, want %d", total, len(want))
						}
					}
					for _, filter := range []struct{ field, value, param string }{
						{"attachment-larger", "512", "attachmentLarger"},
						{"attachment-smaller", "2048", "attachmentSmaller"},
						{"attachmentLarger", "512", ""},
						{"attachmentSmaller", "2048", ""},
						{"has", "report", ""},
						{"has", "delivery-report", ""},
						{"has", "disposition-notification", ""},
						{"has", "feedback-report", ""},
						{"has", "file", ""},
						{"has", "inline-image", ""},
						{"has", "calendar", ""},
						{"has", "contact", ""},
						{"has", "eml", ""},
						{"mime", "application/pdf", "mime"},
						{"mime", "message/*", "mime"},
						{"attachment", "report", "attachment"},
						{"filename", "report", ""},
						{"filetype", "pdf", "filetype"},
					} {
						query := filter.field + ":" + filter.value
						t.Run("q="+query, func(t *testing.T) { check(t, "q", query, false) })
						t.Run("q=-"+query, func(t *testing.T) { check(t, "q", "-"+query, true) })
						if filter.param != "" {
							t.Run(filter.param+"="+filter.value, func(t *testing.T) { check(t, filter.param, filter.value, false) })
						}
					}
				})
			}
		})
	}
}
