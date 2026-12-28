package app

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"
)

func allMailboxStatsRequest(userID, path string) *http.Request {
	ctx := context.WithValue(context.Background(), userContextKey, &User{ID: userID})
	return httptest.NewRequestWithContext(ctx, "GET", path, nil)
}

func TestAllMailboxStatsExcludeDuplicateImports(t *testing.T) {
	a, account, mb, now := newExternalCountTestApp(t)
	ctx := t.Context()
	// 使用真实的导入映射，一封外部邮件可同时关联两个远端文件夹。
	local, _, _ := insertInboxMessage(t, a, ctx, mb.ID, "<local-stat@example.test>", false)
	imported, _, _ := insertInboxMessage(t, a, ctx, mb.ID, "<imported-stat@example.test>", false)
	if _, err := a.db.Exec("UPDATE messages SET is_read=0,is_starred=1,size_bytes=123 WHERE id IN (?,?)", local, imported); err != nil {
		t.Fatal(err)
	}
	for _, folder := range []string{"INBOX", "All Mail"} {
		if _, err := a.db.Exec("INSERT INTO external_imap_messages(account_id,remote_folder,uid_validity,uid,local_message_id,created_at,updated_at) VALUES(?,?,1,1,?,?,?)", account, folder, imported, now, now); err != nil {
			t.Fatal(err)
		}
	}
	var want MailStats
	if err := a.db.QueryRow("SELECT COUNT(*),COALESCE(SUM(1-is_read),0),COALESCE(SUM(is_starred),0),COALESCE(SUM(size_bytes),0) FROM messages WHERE mailbox_id=? AND id<>?", mb.ID, imported).Scan(&want.TotalMessages, &want.UnreadMessages, &want.StarredMessages, &want.StorageBytes); err != nil {
		t.Fatal(err)
	}
	for name, handler := range map[string]http.HandlerFunc{"/api/me/stats": a.handleMailStats, "/api/me/stats/summary": a.handleMailStatsSummary} {
		for _, owner := range []string{mb.UserID, "another-user"} {
			rec := httptest.NewRecorder()
			handler(rec, allMailboxStatsRequest(owner, name))
			var got MailStats
			if rec.Code != 200 || json.Unmarshal(rec.Body.Bytes(), &got) != nil {
				t.Fatalf("%s: %d %s", name, rec.Code, rec.Body.String())
			}
			expected := want
			if owner != mb.UserID {
				expected = MailStats{}
			}
			if got.TotalMessages != expected.TotalMessages || got.UnreadMessages != expected.UnreadMessages || got.StarredMessages != expected.StarredMessages || got.StorageBytes != expected.StorageBytes {
				t.Fatalf("%s user=%s got=%+v want=%+v", name, owner, got, expected)
			}
		}
	}
}

func BenchmarkAllMailboxStatsHTTP(b *testing.B) {
	a, ctx, mb := benchSeed(b, 10000)
	stopTestWorkers(a)
	var owner string
	if err := a.db.QueryRow("SELECT user_id FROM mailboxes WHERE id=?", mb).Scan(&owner); err != nil {
		b.Fatal(err)
	}
	if _, err := a.db.ExecContext(ctx, "INSERT INTO external_imap_accounts(id,user_id,mailbox_id,name,host,port,tls_mode,username,password_ciphertext,created_at,updated_at) VALUES('stats',?,?,'test','imap.example.test',993,?,'test','cipher','','')", owner, mb, externalIMAPTLS); err != nil {
		b.Fatal(err)
	}
	if _, err := a.db.ExecContext(ctx, "INSERT INTO external_imap_messages(account_id,remote_folder,uid_validity,uid,local_message_id,created_at,updated_at) SELECT 'stats','INBOX',1,row_number() OVER (ORDER BY id),id,'','' FROM messages WHERE mailbox_id=? ORDER BY id LIMIT 2000", mb); err != nil {
		b.Fatal(err)
	}
	if _, err := a.db.Exec("ANALYZE"); err != nil {
		b.Fatal(err)
	}
	for _, tc := range []struct {
		name    string
		handler http.HandlerFunc
	}{{"summary", a.handleMailStatsSummary}, {"full", a.handleMailStats}} {
		req := allMailboxStatsRequest(owner, "/api/me/stats")
		b.Run(tc.name, func(b *testing.B) {
			for i := 0; i < b.N; i++ {
				rec := httptest.NewRecorder()
				tc.handler(rec, req)
				if rec.Code != 200 {
					b.Fatal(rec.Body.String())
				}
			}
		})
	}
}

func BenchmarkOwnedMailStatsHTTP(b *testing.B) {
	for _, n := range []int{0, 5000} {
		a, _, mb := benchSeed(b, n)
		user := benchUser(b, a)
		reads := countMailQueries(b, a)
		for _, tc := range []struct {
			name    string
			handler http.HandlerFunc
		}{{"summary", a.handleMailStatsSummary}, {"full", a.handleMailStats}} {
			req := benchHandlerReq(b, user, "/api/me/stats?mailboxId="+mb)
			b.Run(tc.name+"/"+strconv.Itoa(n), func(b *testing.B) {
				reads.Store(0)
				for b.Loop() {
					w := httptest.NewRecorder()
					tc.handler(w, req)
					if w.Code != 200 {
						b.Fatal(w.Code)
					}
				}
				b.ReportMetric(float64(reads.Load())/float64(b.N), "reads/op")
			})
		}
	}
}

func TestOwnedMailStatsReadsAndVisibility(t *testing.T) {
	a, ctx, mb, attachments := seedAttachmentTotals(t, 12, 1)
	user := benchUser(t, a)
	if _, err := a.db.Exec("UPDATE mailboxes SET quota_mb=1 WHERE id=?", mb); err != nil {
		t.Fatal(err)
	}
	want, err := a.loadMailboxTotals(ctx, mb)
	if err != nil {
		t.Fatal(err)
	}
	reads := countMailQueries(t, a)
	check := func(handler http.HandlerFunc, owner, id string, status int, queries int64) MailStats {
		t.Helper()
		reads.Store(0)
		w := httptest.NewRecorder()
		handler(w, allMailboxStatsRequest(owner, "/api/me/stats?mailboxId="+id))
		var got MailStats
		if w.Code != status || reads.Load() != queries || json.Unmarshal(w.Body.Bytes(), &got) != nil {
			t.Fatalf("status=%d reads=%d want=%d/%d", w.Code, reads.Load(), status, queries)
		}
		return got
	}
	summary := check(a.handleMailStatsSummary, user.ID, mb, 200, 1)
	full := check(a.handleMailStats, user.ID, mb, 200, 4)
	for _, got := range []MailStats{summary, full} {
		if got.TotalMessages != want.TotalMessages || got.StarredMessages != want.StarredMessages || got.UnreadMessages != want.UnreadMessages || got.StorageBytes != want.StorageBytes || got.QuotaBytes != 1<<20 || got.QuotaUsedPct != float64(want.StorageBytes)*100/(1<<20) {
			t.Fatal(got)
		}
	}
	if full.AttachmentCount != attachments || full.AttachmentBytes != attachments*42 {
		t.Fatal(full)
	}
	all := check(a.handleMailStats, user.ID, "", 200, 3)
	if all.AttachmentCount != attachments+1 || all.TotalMessages != want.TotalMessages+1 || all.StarredMessages != 1 {
		t.Fatal(all)
	}
	check(a.handleMailStatsSummary, "other", mb, 404, 1)
	check(a.handleMailStats, "other", mb, 404, 1)
	if _, err := a.db.Exec("UPDATE domains SET status='disabled'"); err != nil {
		t.Fatal(err)
	}
	check(a.handleMailStatsSummary, user.ID, mb, 404, 1)
	check(a.handleMailStats, user.ID, mb, 404, 1)
}

func TestOwnedMailStatsRecheckAfterTransfer(t *testing.T) {
	a, _, mb := benchSeed(t, 3)
	stopTestWorkers(a)
	user := benchUser(t, a)
	seedAdminTarget(t, a, 0)
	writer := a.db
	connector := &mailQueryConnector{inner: writer.Driver(), dsn: sqliteDSN(a.config().DBPath), beforeQuery: func(n int64) {
		if n == 3 {
			if _, err := writer.Exec("UPDATE mailboxes SET user_id='target' WHERE id=?", mb); err != nil {
				t.Fatal(err)
			}
		}
	}}
	a.db = sql.OpenDB(connector)
	a.db.SetMaxOpenConns(1)
	t.Cleanup(func() { a.db.Close(); a.db = writer })
	w := httptest.NewRecorder()
	a.handleMailStats(w, allMailboxStatsRequest(user.ID, "/api/me/stats?mailboxId="+mb))
	if w.Code != 404 {
		t.Fatalf("mailbox transferred during stats: status %d", w.Code)
	}
}
