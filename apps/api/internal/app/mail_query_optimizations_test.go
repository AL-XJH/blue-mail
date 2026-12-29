package app

import (
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// Only two folders are shared. The larger private folders also contain
// imported messages with duplicate remote mappings.
func seedCustomFolderCounts(tb testing.TB, n int) (*App, string) {
	tb.Helper()
	a, ctx, mb, _ := seedAttachmentTotals(tb, n, 101)
	for _, name := range []string{"Shared", "Empty"} {
		if _, err := a.ensureFolder(ctx, mb, name); err != nil {
			tb.Fatal(err)
		}
	}
	for _, q := range []string{
		"INSERT INTO users(id,email,display_name,role,password_hash,created_at,updated_at) VALUES('reader','reader@example.test','Reader','user','','','')",
		"INSERT INTO mailbox_shares(id,mailbox_id,owner_user_id,shared_with_user_id,scope,created_at,updated_at) SELECT 'limited',id,user_id,'reader','custom','','' FROM mailboxes WHERE id<>'other-mb'",
		"INSERT INTO mailbox_share_folders SELECT 'limited',id FROM folders WHERE name IN ('Shared','Empty')",
		"UPDATE messages SET folder_id=(SELECT id FROM folders WHERE name='Shared') WHERE id IN ('bench-msg-0','bench-msg-1','bench-msg-3')",
		"ANALYZE",
	} {
		if _, err := a.db.Exec(q); err != nil {
			tb.Fatal(err)
		}
	}
	return a, mb
}

func TestCustomFolderCountsOnlyVisibleLocalMessages(t *testing.T) {
	a, mb := seedCustomFolderCounts(t, 120)
	queries := countMailQueries(t, a)
	items, err := a.loadMailFolderCounts(t.Context(), mb, "limited", true)
	if err != nil || len(items) != 2 || queries.Load() != 1 {
		t.Fatalf("items=%d queries=%d err=%v", len(items), queries.Load(), err)
	}
	for _, f := range items {
		switch f.Name {
		case "Shared":
			if f.TotalCount != 2 || f.UnreadCount != 1 {
				t.Errorf("wrong counts %+v", f)
			}
		case "Empty":
			if f.TotalCount != 0 || f.UnreadCount != 0 {
				t.Errorf("wrong counts %+v", f)
			}
		default:
			t.Fatalf("private folder %q", f.Name)
		}
	}
	if _, err := a.db.Exec("DELETE FROM mailbox_share_folders WHERE share_id='limited'"); err != nil {
		t.Fatal(err)
	}
	if items, err := a.loadMailFolderCounts(t.Context(), mb, "limited", true); err != nil || len(items) != 0 {
		t.Fatalf("after removal: items=%d err=%v", len(items), err)
	}
}

func BenchmarkCustomFolderCounts(b *testing.B) {
	a, mb := seedCustomFolderCounts(b, 8000)
	queries := countMailQueries(b, a)
	for b.Loop() {
		items, err := a.loadMailFolderCounts(b.Context(), mb, "limited", true)
		if err != nil || len(items) != 2 {
			b.Fatalf("items=%d err=%v", len(items), err)
		}
	}
	b.ReportMetric(float64(queries.Load())/float64(b.N), "queries/op")
}

func BenchmarkMailboxQuota(b *testing.B) {
	a, ctx, mb := benchSeed(b, 8000)
	queries := countMailQueries(b, a)
	for _, quota := range []int{128, 0} {
		if _, err := a.db.Exec("UPDATE mailboxes SET quota_mb=? WHERE id=?", quota, mb); err != nil {
			b.Fatal(err)
		}
		name := "limited"
		if quota == 0 {
			name = "unlimited"
		}
		b.Run(name, func(b *testing.B) {
			queries.Store(0)
			for b.Loop() {
				if err := a.ensureMailboxQuotaAvailable(ctx, a.db, mb, 1024); err != nil {
					b.Fatal(err)
				}
			}
			b.ReportMetric(float64(queries.Load())/float64(b.N), "queries/op")
		})
	}
}

func TestMailboxQuotaUsagePlanAndLimits(t *testing.T) {
	a, ctx, mb, _ := seedAttachmentTotals(t, 12, 1)
	rows, err := a.db.Query("EXPLAIN QUERY PLAN "+mailboxQuotaSQL, mb)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var plan string
	for rows.Next() {
		var id, parent, unused int
		var detail string
		if err := rows.Scan(&id, &parent, &unused, &detail); err != nil {
			t.Fatal(err)
		}
		plan += detail + " | "
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(plan, "COVERING INDEX idx_messages_mailbox_usage") {
		t.Fatalf("usage plan: %s", plan)
	}
	if _, err := a.db.Exec("DELETE FROM messages WHERE id NOT LIKE 'bench-msg-%'"); err != nil {
		t.Fatal(err)
	}
	queries := countMailQueries(t, a)
	check := func(limit, add int64, want error) {
		t.Helper()
		if _, err := a.db.Exec("UPDATE mailboxes SET quota_mb=? WHERE id=?", limit, mb); err != nil {
			t.Fatal(err)
		}
		queries.Store(0)
		err := a.ensureMailboxQuotaAvailable(ctx, a.db, mb, add)
		if !errors.Is(err, want) || queries.Load() != 1 {
			t.Fatalf("limit=%d add=%d err=%v queries=%d", limit, add, err, queries.Load())
		}
	}
	// Eleven messages belong to this mailbox, including six with two import mappings each.
	const free = 1<<20 - 11*2048
	check(1, free, nil)
	check(1, free+1, errMailboxQuotaExceeded)
	check(0, 1<<30, nil)
	if _, err := a.db.Exec("UPDATE mailboxes SET status='disabled' WHERE id=?", mb); err != nil {
		t.Fatal(err)
	}
	check(0, 1, sql.ErrNoRows)
}

func TestMailListsRecheckGrantAtCount(t *testing.T) {
	for _, list := range []string{"folders", "labels"} {
		for _, change := range []string{"revoked", "narrowed", "mailbox disabled", "active"} {
			t.Run(list+"/"+change, func(t *testing.T) {
				a, mb := seedCustomFolderCounts(t, 24)
				if list == "labels" {
					for _, name := range []string{"first", "second", "private"} {
						l, err := a.ensureLabel(t.Context(), mb, name, "")
						if err != nil {
							t.Fatal(err)
						}
						if name != "private" {
							if _, err := a.db.Exec("INSERT INTO mailbox_share_labels VALUES('limited',?)", l.ID); err != nil {
								t.Fatal(err)
							}
						}
					}
				}
				user := &User{ID: "reader"}
				writer := a.db
				if change == "mailbox disabled" {
					user = benchUser(t, a)
				}
				if change == "narrowed" {
					if _, err := writer.Exec("UPDATE mailbox_shares SET scope='all' WHERE id='limited'"); err != nil {
						t.Fatal(err)
					}
				}
				// 在授权查询之后、统计查询之前，用另一条连接提交变更。
				checked := false
				connector := &mailQueryConnector{inner: writer.Driver(), dsn: sqliteDSN(a.config().DBPath), beforeQuery: func(n int64) {
					want := int64(3)
					if change == "mailbox disabled" {
						want = 2
					}
					if n != want {
						return
					}
					checked = true
					var err error
					switch change {
					case "revoked":
						_, err = writer.Exec("UPDATE mailbox_shares SET revoked_at='now' WHERE id='limited'")
					case "narrowed":
						_, err = writer.Exec("UPDATE mailbox_shares SET scope='custom',version=version+1 WHERE id='limited'")
					case "mailbox disabled":
						_, err = writer.Exec("UPDATE mailboxes SET status='disabled' WHERE id=?", mb)
					}
					if err != nil {
						t.Fatal(err)
					}
				}}
				a.db = sql.OpenDB(connector)
				a.db.SetMaxOpenConns(1)
				t.Cleanup(func() { a.db.Close(); a.db = writer })
				load := func() int {
					rec := httptest.NewRecorder()
					handler := a.handleMailFolders
					if list == "labels" {
						handler = a.handleMailLabels
					}
					handler(rec, benchHandlerReq(t, user, "/api/mail/"+list+"?mailboxId="+mb))
					var result struct{ Items []json.RawMessage }
					if err := json.Unmarshal(rec.Body.Bytes(), &result); err != nil || rec.Code != http.StatusOK {
						t.Fatalf("status=%d err=%v", rec.Code, err)
					}
					return len(result.Items)
				}
				want := 0
				if change == "active" {
					want = 2
				}
				if got := load(); !checked || got != want {
					t.Fatalf("checked=%v got %d items, want %d", checked, got, want)
				}
				if change == "narrowed" && load() != 2 {
					t.Fatal("new request did not see updated scope")
				}
			})
		}
	}
}
