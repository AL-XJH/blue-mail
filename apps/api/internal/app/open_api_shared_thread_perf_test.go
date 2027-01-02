package app

import (
	"encoding/json"
	"net/http/httptest"
	"net/url"
	"testing"
)

func TestOpenAPISharedThreadPagePreservesCountsAndCursor(t *testing.T) {
	a, _, mailbox := benchSeed(t, 12)
	stopTestWorkers(a)
	user := benchUser(t, a)
	if _, err := a.db.Exec(`DELETE FROM messages WHERE mailbox_id=? AND id NOT LIKE 'bench-msg-%'`, mailbox); err != nil {
		t.Fatal(err)
	}
	if _, err := a.db.Exec(`UPDATE messages SET thread_id=CASE
		WHEN id IN ('bench-msg-0','bench-msg-1') THEN 'second'
		WHEN id='bench-msg-2' THEN '' ELSE 'first' END WHERE mailbox_id=?`, mailbox); err != nil {
		t.Fatal(err)
	}
	if _, err := a.db.Exec(`UPDATE messages SET subject='selected' WHERE id IN ('bench-msg-0','bench-msg-7','bench-msg-10')`); err != nil {
		t.Fatal(err)
	}
	account, inbox, _ := seedMirrorAccount(t, a, user.ID, mailbox)
	external := insertExternalMappedMessage(t, a, mailbox, inbox, account, "INBOX", "subject external")
	if _, err := a.db.Exec(`UPDATE messages SET thread_id='first' WHERE id=?`, external); err != nil {
		t.Fatal(err)
	}
	wantCounts := map[string]int{"first": 9, "second": 2, "": 0}
	for _, tc := range []struct {
		query string
		want  int
	}{{"folder=all", 13}, {"folder=Inbox", 2}, {"folder=all&q=selected", 3}} {
		t.Run(tc.query, func(t *testing.T) {
			seen := make(map[string]bool)
			cursor := ""
			for page := 0; ; page++ {
				if page > tc.want {
					t.Fatal("pagination did not finish")
				}
				req := withChiParam(benchHandlerReq(t, user, "/api/open/v1/mailboxes/"+mailbox+"/messages?limit=2&"+tc.query+"&cursor="+url.QueryEscape(cursor)), "id", mailbox)
				w := httptest.NewRecorder()
				a.handleOpenAPIMailboxMessages(w, req)
				var out struct {
					Items      []MailMessage
					NextCursor string
				}
				if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &out) != nil || len(out.Items) > 2 {
					t.Fatalf("page=%d status=%d", page, w.Code)
				}
				for _, item := range out.Items {
					want, ok := wantCounts[item.ThreadID]
					if !ok || item.ThreadCount != want || seen[item.ID] || item.MailboxID != mailbox {
						t.Fatalf("thread=%q count=%d want=%d duplicate=%t", item.ThreadID, item.ThreadCount, want, seen[item.ID])
					}
					seen[item.ID] = true
				}
				if out.NextCursor == "" {
					break
				}
				cursor = out.NextCursor
			}
			if len(seen) != tc.want {
				t.Fatalf("returned %d messages, want %d", len(seen), tc.want)
			}
		})
	}
}

func BenchmarkOpenAPISharedThreadPage(b *testing.B) {
	for _, shared := range []bool{true, false} {
		name := "distinct"
		if shared {
			name = "shared"
		}
		b.Run(name, func(b *testing.B) {
			a, _, mailbox := benchSeed(b, 10000)
			stopTestWorkers(a)
			if _, err := a.db.Exec(`DELETE FROM messages WHERE mailbox_id=? AND id NOT LIKE 'bench-msg-%'`, mailbox); err != nil {
				b.Fatal(err)
			}
			expression, want := "id", 1
			if shared {
				expression, want = "'shared'", 10000
			}
			if _, err := a.db.Exec("UPDATE messages SET thread_id="+expression+" WHERE mailbox_id=?", mailbox); err != nil {
				b.Fatal(err)
			}
			req := withChiParam(benchHandlerReq(b, benchUser(b, a), "/api/open/v1/mailboxes/"+mailbox+"/messages?folder=all&limit=100"), "id", mailbox)
			checkPage := func(b *testing.B) {
				w := httptest.NewRecorder()
				a.handleOpenAPIMailboxMessages(w, req)
				var out struct{ Items []MailMessage }
				if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &out) != nil || len(out.Items) != 100 {
					b.Fatalf("status=%d items=%d", w.Code, len(out.Items))
				}
				for _, item := range out.Items {
					if item.ThreadCount != want {
						b.Fatalf("threadCount=%d want=%d", item.ThreadCount, want)
					}
				}
			}
			// The other-driver branch retains the original portable SELECT.
			// Compare both query shapes on this same SQLite connection and data.
			for _, query := range []struct{ name, driver string }{
				{"row_count", databaseDriverMySQL}, {"group_count", databaseDriverSQLite},
			} {
				b.Run(query.name, func(b *testing.B) {
					a.updateConfig(func(cfg *Config) { cfg.DBDriver = query.driver })
					checkPage(b)
					b.ReportAllocs()
					for b.Loop() {
						checkPage(b)
					}
				})
			}
		})
	}
}
