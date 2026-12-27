package app

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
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
