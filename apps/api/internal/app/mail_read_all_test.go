package app

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
)

// 「全部已读」必须覆盖整个文件夹，并且改掉 maildir 文件名的 S 标志：
// 只改库的话，下一轮 maildir 同步会按缺 S 把它们判回未读。
func TestReadAllFolderMarksWholeFolderAndKeepsMaildirFlags(t *testing.T) {
	a := newTestApp(t)
	a.updateConfig(func(cfg *Config) { cfg.MaildirRoot = t.TempDir() })
	ts := httptest.NewServer(a.Router())
	defer ts.Close()
	client := &testClient{t: t, server: ts}
	var login map[string]any
	if code := client.do("POST", "/api/auth/login", map[string]string{"email": "admin@blue-mail.local", "password": "ChangeMe123!"}, &login); code != http.StatusOK {
		t.Fatalf("login code=%d", code)
	}
	ctx := context.Background()
	mailboxID := adminMailboxIDForTest(t, a)
	mb, err := a.mailboxByID(ctx, mailboxID)
	if err != nil {
		t.Fatal(err)
	}
	inboxID, err := a.ensureFolder(ctx, mailboxID, "Inbox")
	if err != nil {
		t.Fatal(err)
	}
	ids := make([]string, 0, 3)
	for i := 0; i < 3; i++ {
		now := a.now().UTC()
		msg := storedMessage{
			MailboxID:  mailboxID,
			FolderID:   inboxID,
			MessageUID: newID("uid"),
			MessageID:  "<read-all-" + newID("x") + "@example.test>",
			Subject:    "unread",
			From:       "sender@example.test",
			To:         []string{mb.Address},
			SentAt:     now,
			ReceivedAt: now,
			Snippet:    "body",
			BodyText:   "body",
			IsRead:     false,
		}
		id, err := a.insertMessage(ctx, msg, nil)
		if err != nil {
			t.Fatal(err)
		}
		if err := a.writeStoredMessageToMaildir(ctx, id, msg, nil); err != nil {
			t.Fatal(err)
		}
		ids = append(ids, id)
	}

	var unreadBefore int
	if err := a.db.QueryRow(`SELECT COUNT(*) FROM messages WHERE mailbox_id=? AND folder_id=? AND is_read=0`, mailboxID, inboxID).Scan(&unreadBefore); err != nil {
		t.Fatal(err)
	}
	var preview struct {
		Preview            bool
		Updated, Remaining int
	}
	if code := client.do("POST", "/api/mail/read-all", map[string]any{"mailboxId": mailboxID, "folder": "Inbox", "preview": true, "limit": 1}, &preview); code != http.StatusOK || !preview.Preview || preview.Updated != 0 || preview.Remaining != unreadBefore {
		t.Fatalf("preview status=%d result=%+v want %d unread", code, preview, unreadBefore)
	}
	for _, id := range ids {
		state, err := a.maildirMessageState(ctx, id)
		if err != nil || state.IsRead || strings.Contains(state.RawPath, maildirFlagSeparator()+"S") {
			t.Fatalf("preview changed message %s: %+v err=%v", id, state, err)
		}
		if _, err := os.Stat(state.RawPath); err != nil {
			t.Fatal(err)
		}
	}
	var response struct {
		Updated   int `json:"updated"`
		Remaining int `json:"remaining"`
	}
	if code := client.do("POST", "/api/mail/read-all", map[string]any{"mailboxId": mailboxID, "folder": "Inbox"}, &response); code != http.StatusOK {
		t.Fatalf("read-all code=%d", code)
	}
	if response.Updated != unreadBefore || response.Remaining != 0 {
		t.Fatalf("read-all response = %+v, want updated=%d remaining=0", response, unreadBefore)
	}
	for _, id := range ids {
		var read int
		var rawPath string
		if err := a.db.QueryRow(`SELECT is_read,COALESCE(raw_path,'') FROM messages WHERE id=?`, id).Scan(&read, &rawPath); err != nil {
			t.Fatal(err)
		}
		if read != 1 {
			t.Fatalf("message %s is_read=%d, want 1", id, read)
		}
		if !strings.Contains(rawPath, maildirFlagSeparator()+"S") {
			t.Fatalf("message %s maildir path keeps no S flag: %s", id, rawPath)
		}
	}

	// 关键回归：同步一轮之后不能被判回未读。
	if _, err := a.syncMaildirOnce(ctx); err != nil {
		t.Fatal(err)
	}
	var unread int
	if err := a.db.QueryRow(`SELECT COUNT(*) FROM messages WHERE folder_id=? AND is_read=0`, inboxID).Scan(&unread); err != nil {
		t.Fatal(err)
	}
	if unread != 0 {
		t.Fatalf("maildir sync flipped %d messages back to unread", unread)
	}
}

func TestReadAllFilteredMatchesLocalListAcrossBatches(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	client := audit118Client(t, a)
	_, mb := defaultAdminUserAndMailbox(t, a)
	clearMailboxMessagesForTest(t, a, mb.ID)
	inbox := reconcileTestFolder(t, a, mb.ID, "Inbox", "inbox")
	archive := reconcileTestFolder(t, a, mb.ID, "Archive", "archive")
	pdf := AttachmentInput{Filename: "scan.bin", ContentType: "application/pdf", ContentBase64: "YQ=="}
	insert := func(folder, subject string, files ...AttachmentInput) string {
		t.Helper()
		return insertSearchProbeMessage(t, a, mb.ID, folder, "<"+newID("batch")+"@example.test>", subject, nil, files)
	}
	first := insert(inbox, "Invoice A", pdf)
	second := insert(inbox, "Invoice B", pdf)
	noFile := insert(inbox, "Invoice C")
	other := insert(inbox, "Report", pdf)
	imported := insert(inbox, "Invoice D", pdf)
	archived := insert(archive, "Invoice E", pdf)
	if _, err := a.db.Exec("UPDATE messages SET is_starred=1 WHERE mailbox_id=?", mb.ID); err != nil {
		t.Fatal(err)
	}
	unstarred := insert(inbox, "Invoice F", pdf)
	account := insertExternalIMAPPendingTestAccount(t, a, "read_all_import", mb.UserID, mb.ID)
	if _, err := a.db.Exec(`INSERT INTO external_imap_messages(account_id,remote_folder,uid_validity,uid,message_id,local_message_id,is_read,created_at,updated_at)
		VALUES(?,'INBOX',1,1,'',?,0,'','')`, account.ID, imported); err != nil {
		t.Fatal(err)
	}
	const endpoint = "/api/mail/read-all"
	req := map[string]any{"mailboxId": mb.ID, "folder": "Inbox", "filter": "starred", "q": "in:inbox invoice mime:application/pdf", "limit": 1}
	req["preview"] = true
	for range 2 {
		var preview struct {
			Preview            bool
			Updated, Remaining int
		}
		if code := client.do("POST", endpoint, req, &preview); code != http.StatusOK || !preview.Preview || preview.Updated != 0 || preview.Remaining != 2 {
			t.Fatalf("filtered preview status=%d got=%+v", code, preview)
		}
	}
	req["preview"] = false
	for _, want := range []struct{ Updated, Remaining int }{{1, 1}, {1, 0}, {0, 0}} {
		var resp struct{ Updated, Remaining int }
		if code := client.do("POST", endpoint, req, &resp); code != http.StatusOK || resp != want {
			t.Fatalf("read-all status=%d got=%+v want=%+v", code, resp, want)
		}
		page := getMailMessagePage(t, client, "/api/mail/messages?mailboxId="+mb.ID+"&folder=Inbox&filter=starred&q=invoice+mime:application/pdf+is:unread")
		if page.TotalCount != resp.Remaining {
			t.Fatalf("list has %d matches, remaining=%d", page.TotalCount, resp.Remaining)
		}
	}
	check := func(read bool, ids ...string) {
		t.Helper()
		for _, id := range ids {
			state, err := a.maildirMessageState(t.Context(), id)
			if err != nil || state.IsRead != read {
				t.Fatalf("message %s want read=%v state=%+v err=%v", id, read, state, err)
			}
		}
	}
	check(true, first, second)
	check(false, noFile, other, unstarred, imported, archived)
	var resp struct{ Updated, Remaining int }
	req = map[string]any{"mailboxId": mb.ID, "folder": "Inbox", "filter": "attachments"}
	if code := client.do("POST", endpoint, req, &resp); code != http.StatusOK || resp.Updated != 2 || resp.Remaining != 0 {
		t.Fatalf("attachments status=%d result=%+v", code, resp)
	}
	check(true, other, unstarred)
	check(false, noFile, imported, archived)
}

func TestReadAllRejectsInvalidOrUnauthorizedFilters(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	client := audit118Client(t, a)
	_, mb := defaultAdminUserAndMailbox(t, a)
	clearMailboxMessagesForTest(t, a, mb.ID)
	inbox := reconcileTestFolder(t, a, mb.ID, "Inbox", "inbox")
	id := insertSearchProbeMessage(t, a, mb.ID, inbox, "<scope@example.test>", "Invoice", nil, nil)
	const endpoint = "/api/mail/read-all"
	for _, tc := range []struct {
		key   string
		value any
	}{
		{"read", nil}, {"read", "false"}, {"read", 0},
		{"threadId", nil}, {"threadId", " "}, {"threadId", 1}, {"threadId", "bad\x00id"},
		{"labelId", nil}, {"labelId", "  "}, {"labelId", 1}, {"preview", nil}, {"preview", "true"}, {"preview", 1}, {"filter", "star"}, {"filter", ""}, {"filter", nil}, {"q", nil}, {"q", "  "}, {"q", `""`},
		{"q", "bad\x00query"}, {"limit", -1}, {"limit", 0}, {"limit", readAllFolderBatch + 1},
	} {
		req := map[string]any{"mailboxId": mb.ID, "folder": "Inbox", tc.key: tc.value}
		if code := client.do("POST", endpoint, req, nil); code != http.StatusBadRequest {
			t.Errorf("%v status=%d", req, code)
		}
	}
	for _, fields := range []string{`"read":true,"Read":false`, `"threadId":"one","ThreadID":"two"`, `"preview":true,"Preview":false`, `"after":"2025-03-09","After":"2025-03-10"`, fmt.Sprintf(`"MailboxID":%q`, mb.ID)} {
		body := fmt.Sprintf(`{"mailboxId":%q,"folder":"Inbox",%s}`, mb.ID, fields)
		r := httptest.NewRequest("POST", endpoint, strings.NewReader(body))
		rec := httptest.NewRecorder()
		a.handleReadAllFolder(rec, r)
		if rec.Code != http.StatusBadRequest {
			t.Errorf("duplicate fields %s status=%d", fields, rec.Code)
		}
	}
	user := &User{ID: mb.UserID, Role: "user", Permissions: []string{PermissionMailOrganize}}
	for _, field := range []string{`"read":false`, `"q":"Invoice"`, `"filter":"unread"`, `"preview":true`, `"labelId":"private"`, `"threadId":"private"`, `"on":"2025-03-09"`, `"after":"2025-03-09","receivedTimeZone":"America/New_York"`} {
		body := fmt.Sprintf(`{"mailboxId":%q,"folder":"Inbox",%s}`, mb.ID, field)
		r := httptest.NewRequest("POST", endpoint, strings.NewReader(body))
		rec := httptest.NewRecorder()
		a.handleReadAllFolder(rec, r.WithContext(context.WithValue(r.Context(), userContextKey, user)))
		if rec.Code != http.StatusForbidden {
			t.Errorf("%s status=%d", field, rec.Code)
		}
	}
	if state, err := a.maildirMessageState(t.Context(), id); err != nil || state.IsRead {
		t.Fatalf("message must remain unread: state=%+v err=%v", state, err)
	}
}

// raw_path 不在 Maildir 根目录下时不能只改数据库：文件没改名，库却显示
// 已读，下一轮同步会按文件名把它翻回未读。这里必须保留未读并让 remaining
// 如实反映。
func TestReadAllFolderSkipsUnsafeMaildirPath(t *testing.T) {
	a := newTestApp(t)
	root := t.TempDir()
	a.updateConfig(func(cfg *Config) { cfg.MaildirRoot = root })
	ctx := context.Background()
	mailboxID := adminMailboxIDForTest(t, a)
	mb, err := a.mailboxByID(ctx, mailboxID)
	if err != nil {
		t.Fatal(err)
	}
	inboxID, err := a.ensureFolder(ctx, mailboxID, "Inbox")
	if err != nil {
		t.Fatal(err)
	}
	// 隔离掉测试账号初始化时可能自带的欢迎邮件。
	if _, err := a.db.ExecContext(ctx, `UPDATE messages SET is_read=1 WHERE mailbox_id=? AND folder_id=?`, mailboxID, inboxID); err != nil {
		t.Fatal(err)
	}
	now := a.now().UTC()
	msg := storedMessage{
		MailboxID:  mailboxID,
		FolderID:   inboxID,
		MessageUID: newID("uid"),
		MessageID:  "<unsafe-path-" + newID("x") + "@example.test>",
		Subject:    "unread",
		From:       "sender@example.test",
		To:         []string{mb.Address},
		SentAt:     now,
		ReceivedAt: now,
		Snippet:    "body",
		BodyText:   "body",
		IsRead:     false,
	}
	id, err := a.insertMessage(ctx, msg, nil)
	if err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(t.TempDir(), "outside.eml")
	if _, err := a.db.ExecContext(ctx, `UPDATE messages SET raw_path=? WHERE id=?`, outside, id); err != nil {
		t.Fatal(err)
	}
	updated, err := a.markFolderRead(ctx, mailboxID, inboxID)
	if err != nil {
		t.Fatal(err)
	}
	if updated != 0 {
		t.Fatalf("updated=%d, want 0 for unsafe path", updated)
	}
	var read int
	var rawPath string
	if err := a.db.QueryRowContext(ctx, `SELECT is_read,COALESCE(raw_path,'') FROM messages WHERE id=?`, id).Scan(&read, &rawPath); err != nil {
		t.Fatal(err)
	}
	if read != 0 {
		t.Fatalf("is_read=%d, want 0 when maildir file was not renamed", read)
	}
	if rawPath != outside {
		t.Fatalf("raw_path=%q, want unchanged %q", rawPath, outside)
	}
	var remaining int
	if err := a.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM messages WHERE mailbox_id=? AND folder_id=? AND is_read=0`, mailboxID, inboxID).Scan(&remaining); err != nil {
		t.Fatal(err)
	}
	if remaining != 1 {
		t.Fatalf("remaining=%d, want 1", remaining)
	}
}

func seedReadAllBatch(tb testing.TB) (*App, string, string) {
	a, ctx, mb := benchSeed(tb, 100)
	stopTestWorkers(a)
	folder, err := a.ensureFolder(ctx, mb, "BatchRead")
	if err != nil {
		tb.Fatal(err)
	}
	if _, err := a.db.Exec("UPDATE messages SET folder_id=?,is_read=0 WHERE id LIKE 'bench-msg-%'", folder); err != nil {
		tb.Fatal(err)
	}
	return a, mb, folder
}

func BenchmarkReadAllBatch(b *testing.B) {
	a, mb, folder := seedReadAllBatch(b)
	queries := countMailQueries(b, a)
	b.ReportAllocs()
	for b.Loop() {
		b.StopTimer()
		if _, err := a.db.Exec("UPDATE messages SET is_read=0 WHERE folder_id=?", folder); err != nil {
			b.Fatal(err)
		}
		b.StartTimer()
		if n, err := a.markFolderRead(b.Context(), mb, folder); err != nil || n != 100 {
			b.Fatalf("updated=%d err=%v", n, err)
		}
	}
	b.ReportMetric(float64(queries.Load())/float64(b.N), "queries/op")
}

func TestReadAllBatchQueryCountAndModSeq(t *testing.T) {
	a, mb, folder := seedReadAllBatch(t)
	if _, err := a.db.Exec("UPDATE folders SET highest_modseq=700 WHERE id=?", folder); err != nil {
		t.Fatal(err)
	}
	queries := countMailQueries(t, a)
	if n, err := a.markFolderRead(t.Context(), mb, folder); err != nil || n != 100 || queries.Load() > 4 {
		t.Fatalf("updated=%d queries=%d err=%v", n, queries.Load(), err)
	}
	var total, seqs, first, last, high, wrongStars int
	err := a.db.QueryRow(`SELECT COUNT(*),COUNT(DISTINCT imap_modseq),MIN(imap_modseq),MAX(imap_modseq),highest_modseq,SUM(is_starred<>(CAST(substr(m.id,11) AS INTEGER)%11=0)) FROM messages m JOIN folders f ON f.id=m.folder_id WHERE m.folder_id=? AND is_read=1`, folder).Scan(&total, &seqs, &first, &last, &high, &wrongStars)
	if err != nil || total != 100 || seqs != 100 || first != 701 || last != 800 || high != 800 || wrongStars != 0 {
		t.Fatalf("total=%d seqs=%d first=%d last=%d high=%d stars=%d err=%v", total, seqs, first, last, high, wrongStars, err)
	}
}

func TestReadAllBatchRollsBackBeforePartialRetry(t *testing.T) {
	a, mb, folder := seedReadAllBatch(t)
	var before, after int
	if err := a.db.QueryRow("SELECT highest_modseq FROM folders WHERE id=?", folder).Scan(&before); err != nil {
		t.Fatal(err)
	}
	if _, err := a.db.Exec(`CREATE TRIGGER skip_read BEFORE UPDATE OF is_read ON messages WHEN OLD.id='bench-msg-1' BEGIN SELECT RAISE(IGNORE); END`); err != nil {
		t.Fatal(err)
	}
	updated, err := a.markFolderMessagesRead(t.Context(), unreadFolderScope(mb, folder), []string{"bench-msg-0", "bench-msg-1", "bench-msg-2"})
	if err == nil || len(updated) != 1 || updated[0] != "bench-msg-0" {
		t.Fatalf("updated=%v err=%v", updated, err)
	}
	var count int
	if err := a.db.QueryRow("SELECT highest_modseq,(SELECT SUM(is_read) FROM messages WHERE folder_id=?) FROM folders WHERE id=?", folder, folder).Scan(&after, &count); err != nil || count != 1 || after != before+1 {
		t.Fatalf("read=%d modseq=%d -> %d err=%v", count, before, after, err)
	}
}

func seedMixedReadBatch(tb testing.TB) (*App, string, string, []string, string) {
	tb.Helper()
	a, mb, folder := seedReadAllBatch(tb)
	root := tb.TempDir()
	a.updateConfig(func(c *Config) { c.MaildirRoot = root })
	path := filepath.Join(root, "cur", "sample"+maildirFlagSeparator()+"R")
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		tb.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("mail"), 0600); err != nil {
		tb.Fatal(err)
	}
	ids := make([]string, flagBatchSize)
	for i := range ids {
		ids[i] = fmt.Sprintf("bench-msg-%d", i)
	}
	if _, err := a.db.Exec("UPDATE messages SET raw_path=?,is_starred=0 WHERE id=?", path, ids[len(ids)/2]); err != nil {
		tb.Fatal(err)
	}
	return a, mb, folder, ids, path
}

func TestMixedReadBatchMaintainsSequence(t *testing.T) {
	a, mb, folder, ids, path := seedMixedReadBatch(t)
	if _, err := a.db.Exec("UPDATE folders SET highest_modseq=700 WHERE id=?", folder); err != nil {
		t.Fatal(err)
	}
	queries := countMailQueries(t, a)
	updated, err := a.markFolderMessagesRead(t.Context(), unreadFolderScope(mb, folder), ids)
	if err != nil || !slices.Equal(updated, ids) || queries.Load() > 4 {
		t.Fatalf("updated=%v queries=%d err=%v", updated, queries.Load(), err)
	}
	for i, id := range ids {
		state, err := a.maildirMessageState(t.Context(), id)
		if err != nil || !state.IsRead || state.IMAPModSeq != int64(701+i) {
			t.Fatalf("%s state=%+v err=%v", id, state, err)
		}
		if i == len(ids)/2 {
			if state.RawPath != path+"S" {
				t.Fatalf("path=%q", state.RawPath)
			}
			if _, err := os.Stat(state.RawPath); err != nil {
				t.Fatal(err)
			}
		}
	}
}

func BenchmarkMixedReadBatch(b *testing.B) {
	a, mb, folder, ids, path := seedMixedReadBatch(b)
	queries := countMailQueries(b, a)
	for b.Loop() {
		updated, err := a.markFolderMessagesRead(b.Context(), unreadFolderScope(mb, folder), ids)
		if err != nil || len(updated) != len(ids) {
			b.Fatalf("updated=%d err=%v", len(updated), err)
		}
		b.StopTimer()
		if err := os.Rename(path+"S", path); err != nil {
			b.Fatal(err)
		}
		if _, err := a.db.Exec("UPDATE messages SET is_read=0,raw_path=CASE WHEN id=? THEN ? ELSE '' END WHERE folder_id=?", ids[len(ids)/2], path, folder); err != nil {
			b.Fatal(err)
		}
		b.StartTimer()
	}
	b.ReportMetric(float64(queries.Load())/float64(b.N), "queries/op")
}

func TestFilteredReadAllRechecksMatchesAfterLockWait(t *testing.T) {
	a, mb, folder := seedReadAllBatch(t)
	user := benchUser(t, a)
	account := insertExternalIMAPPendingTestAccount(t, a, "new_import", user.ID, mb)
	label, err := a.ensureLabel(t.Context(), mb, "Urgent", "#123456")
	if err != nil {
		t.Fatal(err)
	}
	ids := []string{"bench-msg-0", "bench-msg-1", "bench-msg-2", "bench-msg-3", "bench-msg-4"}
	for _, id := range ids {
		if _, err := a.db.Exec("UPDATE messages SET is_starred=1 WHERE id=?", id); err != nil {
			t.Fatal(err)
		}
		if _, err := a.db.Exec("INSERT INTO message_labels(message_id,label_id,created_at) VALUES(?,?,'')", id, label.ID); err != nil {
			t.Fatal(err)
		}
	}
	// 在选中五封邮件后，模拟前一位写者取消星标、移除标签和新增外部映射。
	unlock := sync.OnceFunc(a.lockMaildirMessage(ids[0]))
	defer unlock()
	body := jsonEncode(map[string]any{"mailboxId": mb, "folder": "BatchRead", "q": "label:Urgent subject:subject", "filter": "starred"})
	req := httptest.NewRequest(http.MethodPost, "/api/mail/read-all", strings.NewReader(body))
	rec := httptest.NewRecorder()
	done := make(chan struct{})
	go func() {
		defer close(done)
		a.handleReadAllFolder(rec, req.WithContext(context.WithValue(req.Context(), userContextKey, user)))
	}()
	waitForMaildirLockWaiters(t, a, ids[0], 1)
	state, err := a.maildirMessageState(t.Context(), ids[0])
	if err != nil {
		t.Fatal(err)
	}
	if err := a.persistMaildirFlagsLocked(t.Context(), ids[0], state, false, false); err != nil {
		t.Fatal(err)
	}
	if _, err := a.db.Exec("DELETE FROM message_labels WHERE message_id=?", ids[1]); err != nil {
		t.Fatal(err)
	}
	if _, err := a.db.Exec(`INSERT INTO external_imap_messages(account_id,remote_folder,uid_validity,uid,message_id,local_message_id,is_read,created_at,updated_at) VALUES(?,'INBOX',1,1,'',?,0,'','')`, account.ID, ids[2]); err != nil {
		t.Fatal(err)
	}
	var before int64
	if err := a.db.QueryRow("SELECT highest_modseq FROM folders WHERE id=?", folder).Scan(&before); err != nil {
		t.Fatal(err)
	}
	unlock()
	<-done
	var resp struct{ Updated, Remaining int }
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil || rec.Code != 200 || resp.Updated != 2 || resp.Remaining != 0 {
		t.Errorf("status=%d response=%s", rec.Code, rec.Body)
	}
	for i, id := range ids {
		state, err := a.maildirMessageState(t.Context(), id)
		if err != nil || state.IsRead != (i >= 3) || state.IsStarred != (i != 0) {
			t.Errorf("%s: state=%+v err=%v", id, state, err)
		}
	}
	var after int64
	if err := a.db.QueryRow("SELECT highest_modseq FROM folders WHERE id=?", folder).Scan(&after); err != nil || after != before+2 {
		t.Fatalf("modseq %d -> %d err=%v", before, after, err)
	}
}

func TestReadAllLabelAcrossLocalFolders(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	client := audit118Client(t, a)
	user, mb := defaultAdminUserAndMailbox(t, a)
	ctx := t.Context()
	inbox := reconcileTestFolder(t, a, mb.ID, "Inbox", "inbox")
	archive := reconcileTestFolder(t, a, mb.ID, "Archive", "archive")
	label, err := a.ensureLabel(ctx, mb.ID, "Project Alpha", "#123456")
	if err != nil {
		t.Fatal(err)
	}
	other := createTestMailbox(t, client, mustDefaultDomainID(t, a), "second-read-label", "Second", "", map[string]any{"userId": user.ID})
	foreign, err := a.ensureLabel(ctx, other.ID, label.Name, "#123456")
	if err != nil {
		t.Fatal(err)
	}
	for i, entry := range []struct {
		id, folder string
		starred    bool
	}{
		{"first", inbox, true}, {"second", archive, true}, {"third", archive, true}, {"unstarred", archive, false}, {"plain", inbox, true}, {"import", inbox, true},
	} {
		id := "mail_" + entry.id
		insertBulkTestMessage(t, a, mb.ID, entry.folder, id, 9000+i, entry.starred, false)
		if entry.id != "plain" {
			if _, err := a.db.Exec("INSERT INTO message_labels(message_id,label_id,created_at) VALUES(?,?,'')", id, label.ID); err != nil {
				t.Fatal(err)
			}
		}
	}
	insertExternalIMAPPendingTestAccount(t, a, "label_import", mb.UserID, mb.ID)
	reconcileTestMapping(t, a, "label_import", "INBOX", 1, 1, "import")
	const endpoint = "/api/mail/read-all"
	for _, tc := range []struct {
		params map[string]any
		code   int
	}{
		{map[string]any{"labelId": foreign.ID, "folder": "Inbox"}, 404},
		{map[string]any{"labelId": "missing"}, 404},
		{map[string]any{"labelId": label.ID, "folder": nil}, 400},
		{map[string]any{"labelId": label.ID, "folder": " "}, 400},
		{map[string]any{"q": "subject"}, 400},
	} {
		tc.params["mailboxId"] = mb.ID
		if code := client.do("POST", endpoint, tc.params, nil); code != tc.code {
			t.Fatalf("%v status=%d", tc.params, code)
		}
	}
	req := map[string]any{"mailboxId": mb.ID, "labelId": label.ID, "preview": true, "limit": 1, "filter": "starred", "q": "subject:subject"}
	check := func(updated, remaining int) {
		t.Helper()
		var res struct {
			Updated, Remaining int
			Preview            bool
		}
		if code := client.do("POST", endpoint, req, &res); code != http.StatusOK || res.Updated != updated || res.Remaining != remaining || res.Preview != req["preview"] {
			t.Fatalf("%v status=%d result=%+v", req, code, res)
		}
	}
	check(0, 3)
	req["folder"] = "Archive"
	check(0, 2)
	req["preview"] = false
	check(1, 1)
	if state, err := a.maildirMessageState(ctx, "mail_first"); err != nil || state.IsRead {
		t.Fatalf("inbox changed: %+v %v", state, err)
	}
	delete(req, "folder")
	req["limit"] = 10
	check(2, 0)
	check(0, 0)
	for _, name := range []string{"first", "second", "third", "unstarred", "plain", "import"} {
		want := name == "first" || name == "second" || name == "third"
		if state, err := a.maildirMessageState(ctx, "mail_"+name); err != nil || state.IsRead != want {
			t.Fatalf("%s state=%+v err=%v", name, state, err)
		}
	}
}

func TestReadAllLabelRechecksAfterLockWait(t *testing.T) {
	a, mb, _ := seedReadAllBatch(t)
	user := benchUser(t, a)
	label, err := a.ensureLabel(t.Context(), mb, "Urgent", "#123456")
	if err != nil {
		t.Fatal(err)
	}
	const id = "bench-msg-0"
	if _, err := a.db.Exec("INSERT INTO message_labels(message_id,label_id,created_at) VALUES(?,?,'')", id, label.ID); err != nil {
		t.Fatal(err)
	}
	checkReadAllScopeAfterLockWait(t, a, user, id, map[string]any{"mailboxId": mb, "labelId": label.ID}, func() {
		if _, err := a.db.Exec("DELETE FROM message_labels WHERE message_id=? AND label_id=?", id, label.ID); err != nil {
			t.Fatal(err)
		}
	})
}

func TestReadAllThreadRechecksAfterLockWait(t *testing.T) {
	a, mb, _ := seedReadAllBatch(t)
	const id = "bench-msg-0"
	if _, err := a.db.Exec("UPDATE messages SET thread_id='before' WHERE id=?", id); err != nil {
		t.Fatal(err)
	}
	checkReadAllScopeAfterLockWait(t, a, benchUser(t, a), id, map[string]any{"mailboxId": mb, "threadId": "before"}, func() {
		if _, err := a.db.Exec("UPDATE messages SET thread_id='after' WHERE id=?", id); err != nil {
			t.Fatal(err)
		}
	})
}

func checkReadAllScopeAfterLockWait(t *testing.T, a *App, user *User, id string, body map[string]any, changeScope func()) {
	t.Helper()
	unlock := sync.OnceFunc(a.lockMaildirMessage(id))
	defer unlock()
	req := httptest.NewRequest("POST", "/api/mail/read-all", strings.NewReader(jsonEncode(body)))
	rec := httptest.NewRecorder()
	done := make(chan struct{})
	go func() {
		defer close(done)
		a.handleReadAllFolder(rec, req.WithContext(context.WithValue(req.Context(), userContextKey, user)))
	}()
	waitForMaildirLockWaiters(t, a, id, 1)
	changeScope()
	unlock()
	<-done
	var res struct{ Updated, Remaining int }
	if err := json.Unmarshal(rec.Body.Bytes(), &res); err != nil || rec.Code != 200 || res.Updated != 0 || res.Remaining != 0 {
		t.Fatalf("status=%d response=%s", rec.Code, rec.Body)
	}
	if state, err := a.maildirMessageState(t.Context(), id); err != nil || state.IsRead {
		t.Fatalf("out-of-scope message changed: %+v err=%v", state, err)
	}
}

func TestReadAllFilelessFilteredBatchLimit(t *testing.T) {
	a, ctx, mb := benchSeed(t, readAllFolderBatch+1)
	stopTestWorkers(a)
	folder, err := a.ensureFolder(ctx, mb, "ReadLimit")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = a.db.Exec("UPDATE messages SET folder_id=?,is_read=0 WHERE id LIKE 'bench-msg-%'", folder); err != nil {
		t.Fatal(err)
	}
	scope := unreadFolderScope(mb, folder)
	scope.localOnly = true
	scope.where += " AND m.from_addr=? AND NOT EXISTS (SELECT 1 FROM external_imap_messages em WHERE em.local_message_id=m.id)"
	scope.args = append(scope.args, "sender@example.test")
	queries := countMailQueries(t, a)
	if n, err := a.markFolderReadBatch(ctx, scope, readAllFolderBatch); err != nil || n != readAllFolderBatch || queries.Load() != 7 {
		t.Fatalf("updated=%d queries=%d err=%v", n, queries.Load(), err)
	}
	var distinct, unread int
	if err := a.db.QueryRow("SELECT COUNT(DISTINCT CASE WHEN is_read=1 THEN imap_modseq END),SUM(is_read=0) FROM messages WHERE folder_id=?", folder).Scan(&distinct, &unread); err != nil || distinct != readAllFolderBatch || unread != 1 {
		t.Fatalf("sequences=%d unread=%d err=%v", distinct, unread, err)
	}
}

func TestFilteredReadAllRechecksScopeBetweenWrites(t *testing.T) {
	a, mb, folder, ids, path := seedMixedReadBatch(t)
	// The first write completes after the batch snapshot. Remove the label from
	// the file-backed row and one row in the subsequent fileless group.
	file := ids[len(ids)/2]
	selected := []string{ids[0], file, ids[1], ids[2]}
	label, err := a.ensureLabel(t.Context(), mb, "Urgent", "#123456")
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range selected {
		if _, err := a.db.Exec("INSERT INTO message_labels(message_id,label_id,created_at) VALUES(?,?,'')", id, label.ID); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := a.db.Exec(fmt.Sprintf(`CREATE TRIGGER remove_later_labels AFTER UPDATE OF is_read ON messages WHEN OLD.id='%s' BEGIN DELETE FROM message_labels WHERE message_id IN ('%s','%s'); END`, ids[0], file, ids[1])); err != nil {
		t.Fatal(err)
	}
	scope := unreadFolderScope(mb, folder)
	scope.localOnly = true
	filters, args, _, err := a.webmailSearchFilter("label:Urgent", nil, a.now())
	if err != nil {
		t.Fatal(err)
	}
	scope.where += filters
	scope.args = append(scope.args, args...)
	updated, err := a.markFolderMessagesRead(t.Context(), scope, selected)
	if err != nil || !slices.Equal(updated, []string{ids[0], ids[2]}) {
		t.Errorf("updated=%v err=%v", updated, err)
	}
	for _, id := range []string{file, ids[1]} {
		if state, err := a.maildirMessageState(t.Context(), id); err != nil || state.IsRead || (id == file && state.RawPath != path) {
			t.Errorf("id=%s state=%+v err=%v", id, state, err)
		}
	}
	if _, err := os.Stat(path); err != nil {
		t.Error(err)
	}
}

func TestReadAllThreadAcrossLocalFolders(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	client := audit118Client(t, a)
	user, mb := defaultAdminUserAndMailbox(t, a)
	other := createTestMailbox(t, client, mustDefaultDomainID(t, a), "second-read-thread", "Second", "", map[string]any{"userId": user.ID})
	inbox := reconcileTestFolder(t, a, mb.ID, "Inbox", "inbox")
	archive := reconcileTestFolder(t, a, mb.ID, "Archive", "archive")
	otherInbox := reconcileTestFolder(t, a, other.ID, "Inbox", "inbox")
	const thread = "team_1@example.test"
	for i, entry := range []struct {
		name, box, folder, threadID string
		starred, read               bool
	}{
		{"first", mb.ID, inbox, thread, true, false},
		{"second", mb.ID, archive, thread, true, false},
		{"third", mb.ID, archive, thread, false, false},
		{"seen", mb.ID, inbox, thread, true, true},
		{"different", mb.ID, inbox, "teamX1@example.test", true, false},
		{"import", mb.ID, inbox, thread, true, false},
		{"other", other.ID, otherInbox, thread, true, false},
	} {
		id := "mail_" + entry.name
		insertBulkTestMessage(t, a, entry.box, entry.folder, id, 9000+i, entry.starred, entry.read)
		if _, err := a.db.Exec("UPDATE messages SET thread_id=? WHERE id=?", entry.threadID, id); err != nil {
			t.Fatal(err)
		}
	}
	insertExternalIMAPPendingTestAccount(t, a, "thread_import", mb.UserID, mb.ID)
	reconcileTestMapping(t, a, "thread_import", "INBOX", 1, 1, "import")
	req := map[string]any{"mailboxId": mb.ID, "threadId": thread, "preview": true, "limit": 1}
	check := func(updated, remaining int) {
		t.Helper()
		var res struct {
			Updated, Remaining int
			Preview            bool
		}
		if code := client.do("POST", "/api/mail/read-all", req, &res); code != http.StatusOK || res.Updated != updated || res.Remaining != remaining || res.Preview != req["preview"] {
			t.Fatalf("%v status=%d result=%+v", req, code, res)
		}
	}
	check(0, 3)
	req["folder"] = "Archive"
	check(0, 2)
	req["filter"] = "starred"
	req["preview"] = false
	check(1, 0)
	if state, err := a.maildirMessageState(t.Context(), "mail_second"); err != nil || !state.IsRead || !state.IsStarred {
		t.Fatalf("starred archive message: %+v err=%v", state, err)
	}
	delete(req, "folder")
	delete(req, "filter")
	check(1, 1)
	check(1, 0)
	check(0, 0)
	for _, name := range []string{"first", "second", "third", "seen", "different", "import", "other"} {
		want := name == "first" || name == "second" || name == "third" || name == "seen"
		if state, err := a.maildirMessageState(t.Context(), "mail_"+name); err != nil || state.IsRead != want {
			t.Fatalf("%s state=%+v err=%v", name, state, err)
		}
	}
}

func TestReadAllMarkUnreadLocalBatches(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	client := audit118Client(t, a)
	_, mb := defaultAdminUserAndMailbox(t, a)
	clearMailboxMessagesForTest(t, a, mb.ID)
	inbox := reconcileTestFolder(t, a, mb.ID, "Inbox", "inbox")
	archive := reconcileTestFolder(t, a, mb.ID, "Archive", "archive")
	for i, name := range []string{"first", "second", "third", "unread", "import", "other"} {
		insertBulkTestMessage(t, a, mb.ID, inbox, "mail_"+name, 100+i, name != "other", name != "unread")
	}
	insertBulkTestMessage(t, a, mb.ID, archive, "mail_archived", 107, true, true)
	insertExternalIMAPPendingTestAccount(t, a, "unread_import", mb.UserID, mb.ID)
	reconcileTestMapping(t, a, "unread_import", "INBOX", 1, 1, "import")
	req := map[string]any{"mailboxId": mb.ID, "folder": "Inbox", "read": false, "limit": 2, "preview": true}
	check := func(updated, remaining int) {
		t.Helper()
		var res struct {
			Updated, Remaining int
			Preview            bool
		}
		if code := client.do("POST", "/api/mail/read-all", req, &res); code != http.StatusOK || res.Updated != updated || res.Remaining != remaining || res.Preview != req["preview"] {
			t.Fatalf("%v status=%d result=%+v want updated=%d remaining=%d", req, code, res, updated, remaining)
		}
	}
	check(0, 4)
	req["filter"] = "read"
	req["q"] = "is:starred"
	check(0, 3)
	req["preview"] = false
	check(2, 1)
	page := getMailMessagePage(t, client, "/api/mail/messages?mailboxId="+mb.ID+"&folder=Inbox&filter=read&q=is:starred")
	if page.TotalCount != 1 {
		t.Fatalf("read list count=%d, want 1", page.TotalCount)
	}
	check(1, 0)
	check(0, 0)
	if state, err := a.maildirMessageState(t.Context(), "mail_other"); err != nil || !state.IsRead {
		t.Fatalf("unstarred mail changed: %+v err=%v", state, err)
	}
	delete(req, "filter")
	delete(req, "q")
	check(1, 0)
	check(0, 0)
	for _, name := range []string{"first", "second", "third", "unread", "other", "import", "archived"} {
		state, err := a.maildirMessageState(t.Context(), "mail_"+name)
		if err != nil || state.IsRead != (name == "import" || name == "archived") || state.IsStarred != (name != "other") {
			t.Fatalf("%s state=%+v err=%v", name, state, err)
		}
	}
}

func TestReadAllMarkUnreadMaildirFlags(t *testing.T) {
	a, mb, folder, _, _ := maildirCrashFixture(t)
	stopTestWorkers(a)
	client := audit118Client(t, a)
	id, _ := insertCrashFixtureMessage(t, a, mb, folder, "<back-to-unread@example.test>")
	seen, starred := true, true
	if err := a.updateMessageMaildirFlags(t.Context(), id, &seen, &starred); err != nil {
		t.Fatal(err)
	}
	before, err := a.maildirMessageState(t.Context(), id)
	if err != nil || !strings.HasSuffix(before.RawPath, maildirFlagSeparator()+"FS") {
		t.Fatalf("before=%+v err=%v", before, err)
	}
	req := map[string]any{"mailboxId": mb, "folder": "Inbox", "read": false, "q": "subject:crash"}
	var seq int64
	for _, want := range []int{1, 0} {
		var res struct{ Updated, Remaining int }
		if code := client.do("POST", "/api/mail/read-all", req, &res); code != 200 || res.Updated != want || res.Remaining != 0 {
			t.Fatalf("status=%d result=%+v", code, res)
		}
		if _, err := a.syncMaildirOnce(t.Context()); err != nil {
			t.Fatal(err)
		}
		after, err := a.maildirMessageState(t.Context(), id)
		if err != nil || after.IsRead || !after.IsStarred || after.RawPath != strings.TrimSuffix(before.RawPath, "S") || after.IMAPModSeq <= before.IMAPModSeq || (want == 0 && after.IMAPModSeq != seq) {
			t.Fatalf("before=%+v after=%+v err=%v", before, after, err)
		}
		seq = after.IMAPModSeq
		if _, err := os.Stat(after.RawPath); err != nil {
			t.Fatal(err)
		}
	}
}
