package app

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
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
	reads := countMailQueries(b, a)
	for _, tc := range []struct {
		name    string
		handler http.HandlerFunc
	}{{"summary", a.handleMailStatsSummary}, {"full", a.handleMailStats}} {
		req := allMailboxStatsRequest(owner, "/api/me/stats")
		b.Run(tc.name, func(b *testing.B) {
			reads.Store(0)
			for b.Loop() {
				rec := httptest.NewRecorder()
				tc.handler(rec, req)
				if rec.Code != 200 {
					b.Fatal(rec.Body.String())
				}
			}
			b.ReportMetric(float64(reads.Load())/float64(b.N), "reads/op")
		})
	}
}

func BenchmarkOwnedMailStatsHTTP(b *testing.B) {
	for _, n := range []int{0, 5000} {
		a, _, mb := benchSeed(b, n)
		stopTestWorkers(a)
		if n == 0 {
			// The fixture seeds a welcome message even with no benchmark mail.
			if _, err := a.db.Exec("DELETE FROM messages WHERE mailbox_id=?", mb); err != nil {
				b.Fatal(err)
			}
		}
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
	full := check(a.handleMailStats, user.ID, mb, 200, 2)
	for _, got := range []MailStats{summary, full} {
		if got.TotalMessages != want.TotalMessages || got.StarredMessages != want.StarredMessages || got.UnreadMessages != want.UnreadMessages || got.StorageBytes != want.StorageBytes || got.QuotaBytes != 1<<20 || got.QuotaUsedPct != float64(want.StorageBytes)*100/(1<<20) {
			t.Fatal(got)
		}
	}
	if full.AttachmentCount != attachments || full.AttachmentBytes != attachments*42 {
		t.Fatal(full)
	}
	all := check(a.handleMailStats, user.ID, "", 200, 2)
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
		if n == 2 {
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

func TestMailStatsTotalsAndFoldersUseSameSnapshot(t *testing.T) {
	for _, scope := range []string{"owned", "all"} {
		t.Run(scope, func(t *testing.T) {
			a, _, mb := benchSeed(t, 3)
			stopTestWorkers(a)
			mailboxID := mb
			if scope == "all" {
				mailboxID = ""
			}
			user := benchUser(t, a)
			writer := a.db
			connector := &mailQueryConnector{inner: writer.Driver(), dsn: sqliteDSN(a.config().DBPath), beforeQuery: func(n int64) {
				if n == 2 {
					if _, err := writer.Exec("UPDATE messages SET size_bytes=size_bytes+2000 WHERE id='bench-msg-0'"); err != nil {
						t.Fatal(err)
					}
				}
			}}
			a.db = sql.OpenDB(connector)
			a.db.SetMaxOpenConns(1)
			t.Cleanup(func() { a.db.Close(); a.db = writer })
			got := readDetailedMailStats(t, a, user.ID, mailboxID)
			var folderBytes int64
			for _, f := range got.ByFolder {
				folderBytes += f.Bytes
			}
			if folderBytes != got.StorageBytes {
				t.Fatalf("folders contain %d bytes while total is %d", folderBytes, got.StorageBytes)
			}
		})
	}
}

func TestMailStatsTotalsIncludeHiddenAndUnfiledLocalMessages(t *testing.T) {
	a, ctx, mb, attachments := seedAttachmentTotals(t, 12, 1)
	user := benchUser(t, a)
	hidden, err := a.ensureFolder(ctx, mb, "Mirror")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a.ensureFolder(ctx, mb, "Empty"); err != nil {
		t.Fatal(err)
	}
	if _, err := a.db.Exec(`INSERT INTO external_imap_folder_states(account_id,remote_folder,local_folder_id,created_at,updated_at)
 VALUES('stats-remote','Mirror',?,'','')`, hidden); err != nil {
		t.Fatal(err)
	}
	if _, err := a.db.Exec(`UPDATE messages SET folder_id=CASE WHEN id='bench-msg-3' THEN ? ELSE NULL END, is_read=0,
 is_starred=1, size_bytes=123 WHERE id IN ('bench-msg-0','bench-msg-3','bench-msg-5')`, hidden); err != nil {
		t.Fatal(err)
	}
	for _, scope := range []string{mb, ""} {
		want, err := a.mailStatsSummary(ctx, user.ID, scope)
		if err != nil {
			t.Fatal(err)
		}
		got := readDetailedMailStats(t, a, user.ID, scope)
		if got.TotalMessages != want.TotalMessages || got.UnreadMessages != want.UnreadMessages ||
			got.StorageBytes != want.StorageBytes || got.StarredMessages != want.StarredMessages {
			t.Fatalf("full=%+v summary=%+v", got, want)
		}
		excluded, excludedBytes, wantStars, wantAttachments := int64(2), int64(246), int64(4), attachments
		if scope == "" {
			// The other owned mailbox has one unfiled local message.
			excluded, excludedBytes, wantStars, wantAttachments = 3, 246+2048, 3, attachments+1
		}
		if got.StarredMessages != wantStars || got.AttachmentCount != wantAttachments || got.AttachmentBytes != wantAttachments*42 {
			t.Fatalf("stars=%d attachments=%d/%d", got.StarredMessages, got.AttachmentCount, got.AttachmentBytes)
		}
		var visible MailStatsFolderCount
		hasEmpty := false
		for _, f := range got.ByFolder {
			switch f.Folder {
			case "Mirror":
				t.Fatal("external mirror is visible in folder statistics")
			case "Empty":
				hasEmpty = f.Count == 0 && f.Unread == 0 && f.Bytes == 0
			}
			visible.Count += f.Count
			visible.Unread += f.Unread
			visible.Bytes += f.Bytes
		}
		if !hasEmpty || visible.Count+excluded != got.TotalMessages ||
			visible.Unread+excluded != got.UnreadMessages || visible.Bytes+excludedBytes != got.StorageBytes {
			t.Fatalf("visible=%+v full=%+v has empty folder=%v", visible, got, hasEmpty)
		}
	}
}

func TestMailStatsEmptyScopedMailboxAndNoMailboxes(t *testing.T) {
	a, _, mb := benchSeed(t, 0)
	stopTestWorkers(a)
	if _, err := a.db.Exec("DELETE FROM messages WHERE mailbox_id=?", mb); err != nil {
		t.Fatal(err)
	}
	if _, err := a.db.Exec("UPDATE mailboxes SET quota_mb=1 WHERE id=?", mb); err != nil {
		t.Fatal(err)
	}
	got := readDetailedMailStats(t, a, benchUser(t, a).ID, mb)
	if got.TotalMessages != 0 || got.UnreadMessages != 0 || got.StarredMessages != 0 || got.StorageBytes != 0 ||
		got.QuotaBytes != 1<<20 || got.QuotaUsedPct != 0 || len(got.ByFolder) == 0 {
		t.Fatalf("empty mailbox: %+v", got)
	}
	for _, f := range got.ByFolder {
		if f.Count != 0 || f.Unread != 0 || f.Bytes != 0 || f.Folder == "" {
			t.Fatal(f)
		}
	}
	noMailboxes := readDetailedMailStats(t, a, "no-mailboxes", "")
	if noMailboxes.ByFolder == nil || len(noMailboxes.ByFolder) != 0 || noMailboxes.TotalMessages != 0 {
		t.Fatalf("no mailboxes: %+v", noMailboxes)
	}
}

func TestMailStatsIncludesDeletedAndEmptyFolders(t *testing.T) {
	a, ctx, mailboxID := benchSeed(t, 0)
	stopTestWorkers(a)
	if _, err := a.db.ExecContext(ctx, "DELETE FROM messages WHERE mailbox_id=?", mailboxID); err != nil {
		t.Fatal(err)
	}
	user := benchUser(t, a)
	wantByFolder := map[string]int64{"Inbox": 1, "Trash": 2, "Deleted": 3, "已删除": 4, "Empty": 0}
	for name := range wantByFolder {
		if _, err := a.ensureFolder(ctx, mailboxID, name); err != nil {
			t.Fatal(err)
		}
	}
	for name, count := range wantByFolder {
		for i := int64(0); i < count; i++ {
			id, _, _ := insertInboxMessage(t, a, ctx, mailboxID, "<"+name+"-"+strconv.FormatInt(i, 10)+"@example.test>", false)
			if _, err := a.db.ExecContext(ctx, "UPDATE messages SET folder_id=(SELECT id FROM folders WHERE mailbox_id=? AND name=?),size_bytes=123 WHERE id=?", mailboxID, name, id); err != nil {
				t.Fatal(err)
			}
		}
	}
	for _, scope := range []string{mailboxID, ""} {
		got := readDetailedMailStats(t, a, user.ID, scope)
		if got.TotalMessages != 10 || got.StorageBytes != 10*123 {
			t.Fatalf("scope %q totals count=%d bytes=%d", scope, got.TotalMessages, got.StorageBytes)
		}
		seen := make(map[string]MailStatsFolderCount, len(got.ByFolder))
		for _, item := range got.ByFolder {
			seen[item.Folder] = item
		}
		for name, count := range wantByFolder {
			item, ok := seen[name]
			if !ok || item.Count != count || item.Unread != count || item.Bytes != count*123 {
				t.Errorf("scope %q folder %q = %+v present=%v, want count=%d bytes=%d", scope, name, item, ok, count, count*123)
			}
		}
	}
}

func TestMailStatsExternalDatabases(t *testing.T) {
	for _, driver := range []string{databaseDriverPostgres, databaseDriverMySQL} {
		t.Run(driver, func(t *testing.T) {
			var conn *sql.Conn
			if driver == databaseDriverPostgres {
				conn, _ = isolatedPostgresSchema(t)
			} else {
				conn = isolatedMySQLSchema(t)
			}
			ctx := t.Context()
			for _, stmt := range []string{
				`INSERT INTO users(id,email,display_name,role,password_hash,created_at,updated_at)
 VALUES ('owner','owner@example.test','Owner','user','unused','','')`,
				`INSERT INTO domains(id,name,dkim_selector,dkim_public_key,dkim_private_key,created_at,updated_at)
 VALUES ('domain','example.test','','','','','')`,
				`INSERT INTO mailboxes(id,user_id,domain_id,local_part,address,display_name,password_hash,quota_mb,created_at,updated_at)
 VALUES ('box','owner','domain','box','box@example.test','Box','unused',1,'',''),
 ('empty','owner','domain','empty','empty@example.test','Empty','unused',2,'','')`,
				`INSERT INTO folders(id,mailbox_id,name,role,created_at)
 VALUES ('inbox','box','Inbox','inbox',''),('empty-inbox','empty','Inbox','inbox','')`,
				`INSERT INTO messages(id,mailbox_id,folder_id,message_uid,message_id,subject,from_addr,to_addrs,sent_at,
 received_at,snippet,body_text,body_html,is_starred,size_bytes,created_at,updated_at)
 VALUES ('local','box','inbox','1','local','','','[]','','','','','',1,123,'',''),
 ('unfiled','box',NULL,'2','unfiled','','','[]','','','','','',0,45,'',''),
 ('imported','box','inbox','3','imported','','','[]','','','','','',1,67,'','')`,
				`INSERT INTO external_imap_accounts(id,user_id,mailbox_id,name,host,port,tls_mode,username,password_ciphertext,created_at,updated_at)
 VALUES ('remote','owner','box','Remote','imap.example.test',993,'tls','unused','unused','','')`,
				`INSERT INTO external_imap_messages(account_id,remote_folder,uid_validity,uid,local_message_id,created_at,updated_at)
 VALUES ('remote','Inbox',1,1,'imported','',''),('remote','All Mail',1,1,'imported','','')`,
				`INSERT INTO attachments(id,message_id,filename,content_type,size_bytes,storage_path,created_at)
 VALUES ('attachment','local','test.txt','text/plain',42,'',''),
 ('remote-attachment','imported','test.txt','text/plain',99,'','')`,
			} {
				if _, err := conn.ExecContext(ctx, stmt); err != nil {
					t.Fatal(err)
				}
			}
			a := newTestAppWithConfigValue(Config{DBDriver: driver})
			for _, tc := range []struct {
				scope                 string
				total, stars, quotaMB int64
			}{{"box", 2, 2, 1}, {"", 2, 1, 0}, {"empty", 0, 0, 2}} {
				got, err := a.mailStats(ctx, conn, "owner", tc.scope)
				if err != nil {
					t.Fatalf("scope %q: %v", tc.scope, err)
				}
				if got.TotalMessages != tc.total || got.UnreadMessages != tc.total || got.StarredMessages != tc.stars ||
					got.QuotaBytes != tc.quotaMB<<20 || got.AutoSpamCount != 0 || len(got.ByFolder) != 1 {
					t.Fatalf("scope %q: %+v", tc.scope, got)
				}
				want := MailStatsFolderCount{Folder: "Inbox", Role: "inbox"}
				if tc.total != 0 {
					want.Count, want.Unread, want.Bytes = 1, 1, 123
					if got.StorageBytes != 168 || got.AttachmentCount != 1 || got.AttachmentBytes != 42 {
						t.Fatalf("scope %q: %+v", tc.scope, got)
					}
				}
				if got.ByFolder[0] != want {
					t.Fatalf("scope %q: folder=%+v want=%+v", tc.scope, got.ByFolder[0], want)
				}
			}
			if _, err := a.mailStats(ctx, conn, "other", "box"); !errors.Is(err, sql.ErrNoRows) {
				t.Fatalf("foreign mailbox: %v", err)
			}
		})
	}
}

func readDetailedMailStats(t *testing.T, a *App, userID, mailboxID string) MailStats {
	t.Helper()
	w := httptest.NewRecorder()
	a.handleMailStats(w, allMailboxStatsRequest(userID, "/api/me/stats?mailboxId="+mailboxID))
	var got MailStats
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil || w.Code != http.StatusOK {
		t.Fatalf("status=%d decode=%v", w.Code, err)
	}
	return got
}
