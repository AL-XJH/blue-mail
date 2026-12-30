package app

import (
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"testing"
)

// Run predicates as bound SQL against each server, including MySQL's default
// string-literal rules. Temporary tables keep the fixture isolated.
func TestWebmailSearchLikeDialects(t *testing.T) {
	for _, tc := range []struct{ driver, env string }{
		{databaseDriverSQLite, ""},
		{databaseDriverPostgres, "BLUE_MAIL_TEST_SEARCH_POSTGRES_DSN"},
		{databaseDriverMySQL, "BLUE_MAIL_TEST_SEARCH_MYSQL_DSN"},
	} {
		t.Run(tc.driver, func(t *testing.T) {
			ctx := t.Context()
			cfg := Config{DBDriver: tc.driver, DBPath: filepath.Join(t.TempDir(), "search.db")}
			if tc.env != "" {
				cfg.DBDSN = os.Getenv(tc.env)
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
			if tc.driver == databaseDriverMySQL {
				exec("SET SESSION sql_mode = DEFAULT")
			}
			exec(`CREATE TEMPORARY TABLE messages (
				id INTEGER PRIMARY KEY, subject TEXT, body_text TEXT, from_addr TEXT, from_name TEXT,
				reply_to TEXT, to_addrs TEXT, cc_addrs TEXT, bcc_addrs TEXT, recipient_addr TEXT, snippet TEXT
			)`)
			exec(`CREATE TEMPORARY TABLE attachments (
				message_id INTEGER, filename TEXT, content_type VARCHAR(255)
			)`)
			literals := []string{`Team_100%!\Blue`, `TeamX100%!\Blue`, `Team_100X!\Blue`, `Team_100%\Blue`, `Team_100%!Blue`}
			for i, value := range literals {
				addr := value + "@example.test"
				exec(`INSERT INTO messages VALUES (?,?,?,?,?,?,?,?,?,?,?)`,
					i+1, value, value, addr, value, addr, jsonEncode([]string{addr}), "[]", "[]", addr, "")
				exec("INSERT INTO attachments VALUES (?,?,?)", i+1, value+".tar.gz", "x_test!/plain")
			}
			exec(`UPDATE attachments SET content_type='xttest!/plain' WHERE message_id<>1`)
			a := newTestAppWithConfigValue(cfg)
			for _, tc := range []struct {
				key, value string
				want       []int
			}{
				{"q", "ordinary", nil},
				{"q", literals[0], []int{1}},
				{"q", "subject:" + literals[0], []int{1}},
				{"q", "filename:" + literals[0], []int{1}},
				{"subject", literals[0], []int{1}},
				{"body", literals[0], []int{1}},
				{"from", literals[0], []int{1}},
				{"to", literals[0], []int{1}},
				{"replyTo", literals[0], []int{1}},
				{"attachment", literals[0], []int{1}},
				{"mime", "x_test!/*", []int{1}},
				{"filetype", "tar.gz", []int{1, 2, 3, 4, 5}},
			} {
				t.Run(tc.key+"="+tc.value, func(t *testing.T) {
					where, args, _, err := a.mailListFilters(url.Values{tc.key: {tc.value}}, nil)
					if err != nil {
						t.Fatal(err)
					}
					rows, err := conn.QueryContext(t.Context(), "SELECT m.id FROM messages m WHERE m.id>0"+where+" ORDER BY m.id", args...)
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
					if !slices.Equal(got, tc.want) {
						t.Fatalf("matched IDs %v, want %v", got, tc.want)
					}
				})
			}
		})
	}
}
