package app

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestClearMailFolderDeletesTrashAndSpamPermanently(t *testing.T) {
	a := newTestApp(t)
	ts := httptest.NewServer(a.Router())
	defer ts.Close()
	client := &testClient{t: t, server: ts}

	if code := client.do("POST", "/api/auth/login", map[string]string{"email": "admin@blue-mail.local", "password": "ChangeMe123!"}, nil); code != http.StatusOK {
		t.Fatalf("login code=%d", code)
	}
	_, mb := defaultAdminUserAndMailbox(t, a)
	ctx := context.Background()

	insertIn := func(folderName, subject string) string {
		folderID, err := a.ensureFolder(ctx, mb.ID, folderName)
		if err != nil {
			t.Fatal(err)
		}
		id, err := a.insertMessage(ctx, storedMessage{
			MailboxID:  mb.ID,
			FolderID:   folderID,
			MessageID:  "<" + subject + "@example.test>",
			Subject:    subject,
			From:       "sender@example.test",
			To:         []string{mb.Address},
			SentAt:     a.now(),
			ReceivedAt: a.now(),
			Snippet:    subject,
			BodyText:   subject,
		}, nil)
		if err != nil {
			t.Fatal(err)
		}
		return id
	}

	trash1 := insertIn("Trash", "trash-1")
	trash2 := insertIn("Trash", "trash-2")
	spam1 := insertIn("Spam", "spam-1")
	inbox1 := insertIn("Inbox", "inbox-keep")

	var folderResp struct {
		Items []MailFolder `json:"items"`
	}
	if code := client.do("GET", "/api/mail/folders?mailboxId="+mb.ID, nil, &folderResp); code != http.StatusOK {
		t.Fatalf("folders code=%d", code)
	}
	ids := map[string]string{}
	for _, f := range folderResp.Items {
		ids[f.Name] = f.ID
	}

	// 收件箱不允许清空
	var reject map[string]any
	if code := client.do("POST", "/api/mail/clear-folder", map[string]any{"mailboxId": mb.ID, "folderId": ids["Inbox"]}, &reject); code != http.StatusBadRequest {
		t.Fatalf("inbox clear code=%d want 400", code)
	}

	for _, folderName := range []string{"Trash", "Spam"} {
		var resp struct {
			Cleared   int `json:"cleared"`
			Remaining int `json:"remaining"`
		}
		if code := client.do("POST", "/api/mail/clear-folder", map[string]any{"mailboxId": mb.ID, "folderId": ids[folderName]}, &resp); code != http.StatusOK {
			t.Fatalf("clear %s code=%d", folderName, code)
		}
		want := 2
		if folderName == "Spam" {
			want = 1
		}
		if resp.Cleared != want || resp.Remaining != 0 {
			t.Fatalf("clear %s resp=%+v want cleared=%d remaining=0", folderName, resp, want)
		}
	}

	for _, id := range []string{trash1, trash2, spam1} {
		var n int
		if err := a.db.QueryRow(`SELECT COUNT(*) FROM messages WHERE id=?`, id).Scan(&n); err != nil || n != 0 {
			t.Fatalf("message %s still exists (n=%d err=%v)", id, n, err)
		}
	}
	var keep int
	_ = a.db.QueryRow(`SELECT COUNT(*) FROM messages WHERE id=?`, inbox1).Scan(&keep)
	if keep != 1 {
		t.Fatalf("inbox message affected: %d", keep)
	}
}

func TestClearMailFolderHonorsRequestedBatchLimit(t *testing.T) {
	a := newTestApp(t)
	ts := httptest.NewServer(a.Router())
	defer ts.Close()
	client := &testClient{t: t, server: ts}
	if code := client.do("POST", "/api/auth/login", map[string]string{"email": "admin@blue-mail.local", "password": "ChangeMe123!"}, nil); code != http.StatusOK {
		t.Fatal(code)
	}
	_, mb := defaultAdminUserAndMailbox(t, a)
	trash := reconcileTestFolder(t, a, mb.ID, "Trash", "trash")
	for i := 0; i < 3; i++ {
		if _, err := a.insertMessage(t.Context(), storedMessage{MailboxID: mb.ID, FolderID: trash, MessageID: fmt.Sprintf("<limit-%d@example.test>", i), Subject: "limit", From: "a@example.test", To: []string{mb.Address}, SentAt: a.now(), ReceivedAt: a.now()}, nil); err != nil {
			t.Fatal(err)
		}
	}
	var response struct{ Cleared, Remaining int }
	if code := client.do("POST", "/api/mail/clear-folder", map[string]any{"mailboxId": mb.ID, "folderId": trash, "limit": 1}, &response); code != http.StatusOK {
		t.Fatalf("clear code=%d", code)
	}
	if response.Cleared != 1 || response.Remaining != 2 {
		t.Fatalf("response=%+v, want one cleared and two remaining", response)
	}
}

func TestRemoveMessageLabelAcceptsAggregateAllPrefix(t *testing.T) {
	a := newTestApp(t)
	ts := httptest.NewServer(a.Router())
	defer ts.Close()
	client := &testClient{t: t, server: ts}
	if code := client.do("POST", "/api/auth/login", map[string]string{"email": "admin@blue-mail.local", "password": "ChangeMe123!"}, nil); code != http.StatusOK {
		t.Fatalf("login code=%d", code)
	}
	_, mb := defaultAdminUserAndMailbox(t, a)
	ctx := context.Background()
	folderID, err := a.ensureFolder(ctx, mb.ID, "Inbox")
	if err != nil {
		t.Fatal(err)
	}
	msgID, err := a.insertMessage(ctx, storedMessage{
		MailboxID: mb.ID, FolderID: folderID, MessageID: "<lbl@example.test>",
		Subject: "lbl", From: "a@b.test", To: []string{mb.Address}, SentAt: a.now(), ReceivedAt: a.now(),
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	// 打标签
	var addResp map[string]any
	if code := client.do("POST", "/api/mail/messages/"+msgID+"/labels", map[string]string{"name": "工作"}, &addResp); code != http.StatusOK {
		t.Fatalf("add label code=%d", code)
	}
	// 用聚合视图合成 ID all:工作 移除
	var rmResp struct {
		Labels []MailLabel `json:"labels"`
	}
	if code := client.do("DELETE", "/api/mail/messages/"+msgID+"/labels/all:"+url.PathEscape("工作"), nil, &rmResp); code != http.StatusOK {
		t.Fatalf("remove all: code=%d", code)
	}
	if len(rmResp.Labels) != 0 {
		t.Fatalf("expected 0 labels, got %+v", rmResp.Labels)
	}
}

func TestClearMailFolderRespectsExternalAccountScope(t *testing.T) {
	a := newTestApp(t)
	a.updateConfig(func(cfg *Config) { cfg.ExternalIMAPEnabled = true })
	ts := httptest.NewServer(a.Router())
	defer ts.Close()
	client := &testClient{t: t, server: ts}
	if code := client.do("POST", "/api/auth/login", map[string]string{"email": "admin@blue-mail.local", "password": "ChangeMe123!"}, nil); code != http.StatusOK {
		t.Fatal(code)
	}
	_, mb := defaultAdminUserAndMailbox(t, a)
	trash := reconcileTestFolder(t, a, mb.ID, "Trash", "trash")
	for _, id := range []string{"local", "ambiguous"} {
		reconcileTestMessage(t, a, mb.ID, trash, id)
	}
	for _, account := range []string{"clear_a", "clear_b"} {
		insertExternalIMAPPendingTestAccount(t, a, account, mb.UserID, mb.ID)
		reconcileTestState(t, a, account, "Trash", trash, 1)
		reconcileTestMapping(t, a, account, "Trash", 1, 1, "ambiguous")
	}
	clear := func(request map[string]string, wantCleared int) {
		t.Helper()
		var resp struct{ Cleared, Remaining int }
		if code := client.do("POST", "/api/mail/clear-folder", request, &resp); code != http.StatusOK || resp.Cleared != wantCleared || resp.Remaining != 1 {
			t.Fatalf("clear %v code=%d result=%+v, want cleared=%d remaining=1", request, code, resp, wantCleared)
		}
	}
	clear(map[string]string{"mailboxId": mb.ID, "externalAccountId": "clear_a", "remoteFolder": "Trash"}, 0)
	clear(map[string]string{"mailboxId": mb.ID, "folderId": trash}, 1)
	var mappings, tombstones int
	if err := a.db.QueryRow(`SELECT (SELECT COUNT(*) FROM external_imap_messages WHERE local_message_id='mail_ambiguous'),(SELECT COUNT(*) FROM external_imap_deleted_messages WHERE account_id IN ('clear_a','clear_b'))`).Scan(&mappings, &tombstones); err != nil || mappings != 2 || tombstones != 0 {
		t.Fatalf("mappings=%d tombstones=%d err=%v", mappings, tombstones, err)
	}
}

func TestClearMailFolderLimitsDeletionToSelectedRows(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	_, mb := defaultAdminUserAndMailbox(t, a)
	trash := reconcileTestFolder(t, a, mb.ID, "Trash", "trash")
	inbox := reconcileTestFolder(t, a, mb.ID, "Inbox", "inbox")
	const account = "clear_limit"
	insertExternalIMAPPendingTestAccount(t, a, account, mb.UserID, mb.ID)
	reconcileTestState(t, a, account, "Trash", trash, 1)
	for i, id := range []string{"a", "b"} {
		reconcileTestMessage(t, a, mb.ID, trash, id)
		reconcileTestMapping(t, a, account, "Trash", 1, uint32(i+1), id)
	}
	reconcileTestMessage(t, a, mb.ID, trash, "local")
	reconcileTestMessage(t, a, mb.ID, inbox, "keep")
	if _, err := a.db.Exec("UPDATE messages SET message_id='<same@example.test>' WHERE mailbox_id=?", mb.ID); err != nil {
		t.Fatal(err)
	}
	factory := &bulkDeleteBatchingFactory{client: &bulkDeleteBatchingClient{}}
	a.externalIMAP = factory
	cleared, remaining, err := a.clearMessagesInFolder(t.Context(), mb, &MailFolder{ID: trash, Name: "Trash"}, account, "Trash", 1)
	if err != nil || cleared != 1 || remaining != 1 || factory.opens != 1 {
		t.Errorf("cleared=%d remaining=%d connections=%d err=%v", cleared, remaining, factory.opens, err)
	}
	for id, want := range map[string]string{"mail_b": trash, "mail_local": trash, "mail_keep": inbox} {
		var got string
		if err := a.db.QueryRow("SELECT folder_id FROM messages WHERE id=?", id).Scan(&got); err != nil || got != want {
			t.Errorf("%s folder=%q want %q err=%v", id, got, want, err)
		}
	}
}

func TestClearExternalFolderDoesNotSubstituteAnotherTrashFolder(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	a.updateConfig(func(cfg *Config) { cfg.ExternalIMAPEnabled = true })
	ts := httptest.NewServer(a.Router())
	defer ts.Close()
	client := &testClient{t: t, server: ts}
	if code := client.do("POST", "/api/auth/login", map[string]string{"email": "admin@blue-mail.local", "password": "ChangeMe123!"}, nil); code != http.StatusOK {
		t.Fatal(code)
	}
	_, mb := defaultAdminUserAndMailbox(t, a)
	const account = "clear_exact_trash"
	trash := reconcileTestFolder(t, a, mb.ID, "Trash", "trash")
	insertExternalIMAPPendingTestAccount(t, a, account, mb.UserID, mb.ID)
	reconcileTestState(t, a, account, "Trash", trash, 1)
	reconcileTestMessage(t, a, mb.ID, trash, "preserve_trash")
	reconcileTestMapping(t, a, account, "Trash", 1, 17, "preserve_trash")
	a.saveExternalIMAPFolderSnapshot(t.Context(), account, []externalIMAPRemoteFolder{
		{Name: "Trash", Role: "Trash"},
		{Name: "Other Trash", Role: "Trash"},
	})
	factory := &bulkDeleteBatchingFactory{client: &bulkDeleteBatchingClient{}}
	a.externalIMAP = factory
	var resp struct{ Cleared, Remaining int }
	if code := client.do("POST", "/api/mail/clear-folder", map[string]string{
		"mailboxId": mb.ID, "externalAccountId": account, "remoteFolder": "Other Trash",
	}, &resp); code != http.StatusOK || resp.Cleared != 0 || resp.Remaining != 0 || factory.opens != 0 {
		t.Fatalf("clear unmapped folder: code=%d result=%+v remote connections=%d", code, resp, factory.opens)
	}
	var folderID string
	if err := a.db.QueryRow("SELECT folder_id FROM messages WHERE id=?", "mail_preserve_trash").Scan(&folderID); err != nil || folderID != trash {
		t.Fatalf("other folder changed: folder=%q err=%v", folderID, err)
	}
}

func TestClearExternalSpamKeepsMovedMessageInRemoteTrashMirror(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	ctx := t.Context()
	_, mb := defaultAdminUserAndMailbox(t, a)
	const account = "clear_spam_move"
	insertExternalIMAPPendingTestAccount(t, a, account, mb.UserID, mb.ID)
	spamName, trashName := "外部 · Test · 垃圾邮件", "外部 · Test · 已删除邮件"
	spam := reconcileTestFolder(t, a, mb.ID, spamName, "spam")
	trash := reconcileTestFolder(t, a, mb.ID, trashName, "trash")
	reconcileTestState(t, a, account, "Spam", spam, 1)
	reconcileTestState(t, a, account, "Trash", trash, 1)
	reconcileTestMessage(t, a, mb.ID, spam, "cleared_spam")
	reconcileTestMapping(t, a, account, "Spam", 1, 17, "cleared_spam")
	a.saveExternalIMAPFolderSnapshot(ctx, account, []externalIMAPRemoteFolder{
		{Name: "Spam", Role: "Spam"}, {Name: "Trash", Role: "Trash"},
	})
	factory := &bulkDeleteBatchingFactory{client: &bulkDeleteBatchingClient{}}
	a.externalIMAP = factory
	cleared, remaining, err := a.clearMessagesInFolder(ctx, mb, &MailFolder{ID: spam, Name: spamName, Role: "spam"}, account, "Spam", 1)
	if err != nil || cleared != 1 || remaining != 0 || len(factory.client.moves) != 1 || len(factory.client.deleteAll) != 0 {
		t.Fatalf("cleared=%d remaining=%d moved=%v deleted=%v err=%v", cleared, remaining, factory.client.moves, factory.client.deleteAll, err)
	}
	var localFolder string
	var uid uint32
	if err := a.db.QueryRowContext(ctx, `SELECT m.folder_id,em.uid FROM messages m JOIN external_imap_messages em ON em.local_message_id=m.id
		WHERE m.id='mail_cleared_spam' AND em.account_id=? AND em.remote_folder='Trash'`, account).Scan(&localFolder, &uid); err != nil || localFolder != trash || uid != 9017 {
		t.Fatalf("trash folder=%q uid=%d err=%v", localFolder, uid, err)
	}
	deleted, err := a.externalIMAPDeletedUIDs(ctx, account, "Trash", 1)
	if err != nil || deleted[9017] {
		t.Fatalf("live remote Trash UID was tombstoned: %v, err=%v", deleted, err)
	}
}

func TestClearExternalFolderSeparatesSharedMirrorNames(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	a.updateConfig(func(cfg *Config) { cfg.ExternalIMAPEnabled = true })
	client := audit118Client(t, a)
	_, mb := defaultAdminUserAndMailbox(t, a)
	const account = "clear_collision"
	insertExternalIMAPPendingTestAccount(t, a, account, mb.UserID, mb.ID)
	// Both names localize to 已删除邮件, producing the same local folder ID.
	mirror := reconcileTestFolder(t, a, mb.ID, "外部 · Test · 已删除邮件", "custom")
	for i, remote := range []string{"Trash", "Deleted"} {
		reconcileTestState(t, a, account, remote, mirror, 1)
		reconcileTestMessage(t, a, mb.ID, mirror, remote)
		reconcileTestMapping(t, a, account, remote, 1, uint32(i+1), remote)
	}
	reconcileTestMessage(t, a, mb.ID, mirror, "both")
	reconcileTestMapping(t, a, account, "Trash", 1, 3, "both")
	reconcileTestMapping(t, a, account, "Deleted", 1, 4, "both")
	a.saveExternalIMAPFolderSnapshot(t.Context(), account, []externalIMAPRemoteFolder{{Name: "Trash", Role: "Trash"}, {Name: "Deleted", Role: "Trash"}})
	factory := &bulkDeleteBatchingFactory{client: &bulkDeleteBatchingClient{}}
	a.externalIMAP = factory
	var preview struct {
		Preview                               bool
		Cleared, Remaining, Eligible, Skipped int
	}
	if code := client.do("POST", "/api/mail/clear-folder", map[string]any{"mailboxId": mb.ID, "externalAccountId": account, "remoteFolder": "Trash", "preview": true}, &preview); code != 200 || !preview.Preview || preview.Cleared != 0 || preview.Remaining != 2 || preview.Eligible != 1 || preview.Skipped != 1 || factory.opens != 0 {
		t.Fatalf("preview status=%d result=%+v connections=%d", code, preview, factory.opens)
	}
	var resp struct{ Cleared, Remaining int }
	code := client.do("POST", "/api/mail/clear-folder", map[string]string{"mailboxId": mb.ID, "externalAccountId": account, "remoteFolder": "Trash"}, &resp)
	deleted := factory.client.deleteAll
	if code != 200 || resp.Cleared != 1 || resp.Remaining != 1 || len(deleted) != 1 || len(deleted[0]) != 1 || deleted[0][0] != 1 {
		t.Errorf("status=%d response=%+v remote deletes=%v", code, resp, deleted)
	}
	var count int
	if err := a.db.QueryRow("SELECT COUNT(*) FROM external_imap_messages WHERE account_id=? AND local_message_id IN ('mail_Deleted','mail_both')", account).Scan(&count); err != nil || count != 3 {
		t.Errorf("preserved mappings=%d err=%v", count, err)
	}
}

func TestClearExternalFolderSkipsUnusableUIDsBeforeBatchLimit(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	a.updateConfig(func(cfg *Config) { cfg.ExternalIMAPEnabled = true })
	client := audit118Client(t, a)
	_, mb := defaultAdminUserAndMailbox(t, a)
	const account = "clear_unusable_uids"
	insertExternalIMAPPendingTestAccount(t, a, account, mb.UserID, mb.ID)
	mirror := reconcileTestFolder(t, a, mb.ID, "外部 · Test · Trash", "trash")
	reconcileTestState(t, a, account, "Trash", mirror, 2)
	for _, id := range []string{"a_stale", "b_duplicate", "c_current"} {
		reconcileTestMessage(t, a, mb.ID, mirror, id)
	}
	reconcileTestMapping(t, a, account, "Trash", 1, 1, "a_stale")
	reconcileTestMapping(t, a, account, "Trash", 2, 2, "b_duplicate")
	reconcileTestMapping(t, a, account, "Trash", 2, 3, "b_duplicate")
	reconcileTestMapping(t, a, account, "Trash", 2, 4, "c_current")
	a.saveExternalIMAPFolderSnapshot(t.Context(), account, []externalIMAPRemoteFolder{{Name: "Trash", Role: "Trash"}})
	factory := &bulkDeleteBatchingFactory{client: &bulkDeleteBatchingClient{}}
	a.externalIMAP = factory

	req := map[string]any{"mailboxId": mb.ID, "externalAccountId": account, "remoteFolder": "Trash", "limit": 1, "preview": true}
	var preview struct{ Remaining, Eligible, Skipped int }
	if code := client.do("POST", "/api/mail/clear-folder", req, &preview); code != 200 || preview.Remaining != 3 || preview.Eligible != 1 || preview.Skipped != 2 || factory.opens != 0 {
		t.Errorf("preview status=%d result=%+v connections=%d", code, preview, factory.opens)
	}
	delete(req, "preview")
	var result struct{ Cleared, Remaining int }
	if code := client.do("POST", "/api/mail/clear-folder", req, &result); code != 200 || result.Cleared != 1 || result.Remaining != 2 || fmt.Sprint(factory.client.deleteAll) != "[[4]]" {
		t.Fatalf("clear status=%d result=%+v remote deletes=%v", code, result, factory.client.deleteAll)
	}
}

// 历史自建目录能使用与外部镜像完全相同的名称。纯本地邮件仍须经过系统回收站。
func TestLocalMirrorNamesCannotPermanentlyDeleteMail(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	client := audit118Client(t, a)
	_, mb := defaultAdminUserAndMailbox(t, a)
	trash := reconcileTestFolder(t, a, mb.ID, "Trash", "trash")
	for _, name := range []string{"外部 · Work · Trash", "外部 · Work · 垃圾邮件"} {
		folder := reconcileTestFolder(t, a, mb.ID, name, "custom")
		one := insertRawMessageForTest(t, a, mb.ID, folder, "", "<one@example.test>", "body")
		two := insertRawMessageForTest(t, a, mb.ID, folder, "", "<two@example.test>", "body")
		if code := client.do("POST", "/api/mail/clear-folder", map[string]string{"mailboxId": mb.ID, "folderId": folder}, nil); code != http.StatusBadRequest {
			t.Fatalf("clear %q status=%d", name, code)
		}
		if code := client.do("DELETE", "/api/mail/messages/"+one, nil, nil); code != http.StatusOK {
			t.Fatal(code)
		}
		var resp struct{ Updated int }
		if code := client.do("POST", "/api/mail/messages/bulk", map[string]any{"ids": []string{two}, "action": "delete"}, &resp); code != http.StatusOK || resp.Updated != 1 {
			t.Fatalf("bulk status=%d result=%+v", code, resp)
		}
		for _, id := range []string{one, two} {
			if state, err := a.maildirMessageState(t.Context(), id); err != nil || state.FolderID != trash {
				t.Fatalf("delete in %s: state=%+v err=%v", name, state, err)
			}
		}
	}
}

func seedClearBatch(tb testing.TB, n int) (*App, *Mailbox, *MailFolder) {
	tb.Helper()
	a, ctx, mb := benchSeed(tb, n)
	stopTestWorkers(a)
	trash, err := a.ensureFolder(ctx, mb, "Trash")
	if err != nil {
		tb.Fatal(err)
	}
	if _, err := a.db.Exec("UPDATE messages SET folder_id=? WHERE id LIKE 'bench-msg-%'", trash); err != nil {
		tb.Fatal(err)
	}
	return a, &Mailbox{ID: mb}, &MailFolder{ID: trash, Name: "Trash", Role: "trash"}
}

func BenchmarkClearLocalTrash(b *testing.B) {
	a, mb, trash := seedClearBatch(b, 100)
	queries := countMailQueries(b, a)
	if _, err := a.db.Exec("CREATE TEMP TABLE originals AS SELECT * FROM messages WHERE folder_id=?", trash.ID); err != nil {
		b.Fatal(err)
	}
	for b.Loop() {
		cleared, remaining, err := a.clearMessagesInFolder(b.Context(), mb, trash, "", "", 100)
		if err != nil || cleared != 100 || remaining != 0 {
			b.Fatalf("cleared=%d remaining=%d err=%v", cleared, remaining, err)
		}
		b.StopTimer()
		if _, err := a.db.Exec("INSERT INTO messages SELECT * FROM originals"); err != nil {
			b.Fatal(err)
		}
		b.StartTimer()
	}
	b.ReportMetric(float64(queries.Load())/float64(b.N), "queries/op")
}

func TestClearLocalTrashBatchesOnlySelectedRows(t *testing.T) {
	a, mb, trash := seedClearBatch(t, 101)
	path, err := a.storeAttachmentBytesWithDB(t.Context(), a.db, "bench-msg-0", AttachmentInput{Filename: "test.txt"}, []byte("test"))
	if err != nil {
		t.Fatal(err)
	}
	seq := func() int64 {
		var n int64
		if err := a.db.QueryRow("SELECT highest_modseq FROM folders WHERE id=?", trash.ID).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	before := seq()
	queries := countMailQueries(t, a)
	cleared, remaining, err := a.clearMessagesInFolder(t.Context(), mb, trash, "", "", 100)
	if got := queries.Load(); err != nil || cleared != 100 || remaining != 1 || got != 3 {
		t.Fatalf("cleared=%d remaining=%d queries=%d err=%v", cleared, remaining, got, err)
	}
	if delta := seq() - before; delta != 100 {
		t.Fatalf("modseq delta=%d", delta)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("attachment not removed: %v", err)
	}
	var id string
	if err := a.db.QueryRow("SELECT id FROM messages WHERE folder_id=?", trash.ID).Scan(&id); err != nil || id != "bench-msg-99" {
		t.Fatalf("remaining id=%q err=%v", id, err)
	}
}

func TestClearLocalTrashRollsBackBeforeIndividualRetry(t *testing.T) {
	a, mb, trash := seedClearBatch(t, 4)
	for _, q := range []string{
		`INSERT INTO scheduled_sends(id,user_id,mailbox_id,draft_id,payload_json,send_at,status,created_at,updated_at)
 SELECT 'sched',user_id,id,'bench-msg-2','{}','','pending','','' FROM mailboxes WHERE id=(SELECT mailbox_id FROM messages WHERE id='bench-msg-2')`,
		`CREATE TRIGGER keep_message BEFORE DELETE ON messages WHEN OLD.id='bench-msg-1' BEGIN SELECT RAISE(IGNORE); END`,
	} {
		if _, err := a.db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	path, err := a.storeAttachmentBytesWithDB(t.Context(), a.db, "bench-msg-1", AttachmentInput{Filename: "keep.txt"}, []byte("keep"))
	if err != nil {
		t.Fatal(err)
	}
	cleared, remaining, err := a.clearMessagesInFolder(t.Context(), mb, trash, "", "", 4)
	if err != nil || cleared != 3 || remaining != 1 {
		t.Fatalf("cleared=%d remaining=%d err=%v", cleared, remaining, err)
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatal(err)
	}
	var status string
	if err := a.db.QueryRow("SELECT status FROM scheduled_sends WHERE id='sched'").Scan(&status); err != nil || status != "canceled" {
		t.Fatalf("status=%q err=%v", status, err)
	}
}

func TestClearMailFolderPreviewDoesNotDeleteOrApplyLimit(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	client := audit118Client(t, a)
	user, mb := defaultAdminUserAndMailbox(t, a)
	trash := reconcileTestFolder(t, a, mb.ID, "Trash", "trash")
	for i := 0; i < 3; i++ {
		insertBulkTestMessage(t, a, mb.ID, trash, fmt.Sprintf("preview%d", i), 9000+i, false, false)
	}
	const endpoint = "/api/mail/clear-folder"
	for _, tc := range []struct {
		suffix string
		want   int
	}{
		{`,"preview":null}`, 400}, {`,"preview":"true"}`, 400}, {`,"preview":true,"Preview":false}`, 400}, {`} {"preview":true}`, 400}, {`,"preview":true}`, 403},
	} {
		body := fmt.Sprintf(`{"mailboxId":%q,"folderId":%q%s`, mb.ID, trash, tc.suffix)
		req := httptest.NewRequest("POST", endpoint, strings.NewReader(body))
		rec := httptest.NewRecorder()
		actor := user
		if tc.want == 403 {
			actor = &User{ID: mb.UserID, Role: "user", Permissions: []string{PermissionMailOrganize}}
		}
		a.handleClearMailFolder(rec, req.WithContext(context.WithValue(req.Context(), userContextKey, actor)))
		if rec.Code != tc.want {
			t.Errorf("%s status=%d", body, rec.Code)
		}
	}
	var p struct {
		OK, Preview                                          bool
		Cleared, Remaining, Eligible, Skipped, EligibleBytes int
	}
	if code := client.do("POST", endpoint, map[string]any{"mailboxId": mb.ID, "folderId": trash, "preview": true, "limit": 1}, &p); code != 200 || !p.OK || !p.Preview || p.Cleared != 0 || p.Remaining != 3 || p.Eligible != 3 || p.Skipped != 0 || p.EligibleBytes != 3072 {
		t.Fatalf("code=%d result=%+v", code, p)
	}
	var remaining int
	if err := a.db.QueryRow("SELECT COUNT(*) FROM messages WHERE folder_id=?", trash).Scan(&remaining); err != nil || remaining != 3 {
		t.Fatalf("preview changed folder: count=%d err=%v", remaining, err)
	}
}

func TestClearFolderRejectsAmbiguousScopeBeforeDeleting(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	user, mb := defaultAdminUserAndMailbox(t, a)
	trash := reconcileTestFolder(t, a, mb.ID, "Trash", "trash")
	inbox := reconcileTestFolder(t, a, mb.ID, "Inbox", "inbox")
	insertBulkTestMessage(t, a, mb.ID, trash, "protected-trash", 9912, false, false)
	for _, scope := range []string{
		fmt.Sprintf(`"folderId":%q,"remoteFolder":"Spam"`, trash),
		fmt.Sprintf(`"folderId":%q,"FolderID":%q`, inbox, trash),
		fmt.Sprintf(`"folderId":%q,"externalAccountId":null`, trash),
		fmt.Sprintf(`"folderId":%q,"mailboxId":%q`, trash, mb.ID),
		fmt.Sprintf(`"folderId":%q,"externalAccountId":"remote","remoteFolder":"Trash"`, trash),
	} {
		body := fmt.Sprintf(`{"mailboxId":%q,%s}`, mb.ID, scope)
		req := httptest.NewRequest(http.MethodPost, "/api/mail/clear-folder", strings.NewReader(body))
		rec := httptest.NewRecorder()
		a.handleClearMailFolder(rec, req.WithContext(context.WithValue(req.Context(), userContextKey, user)))
		if rec.Code != http.StatusBadRequest {
			t.Errorf("%s status=%d response=%s", body, rec.Code, rec.Body)
		}
	}
	if state, err := a.maildirMessageState(t.Context(), "protected-trash"); err != nil || state.FolderID != trash {
		t.Fatalf("trash changed: %+v err=%v", state, err)
	}
}

func TestClearLocalFolderSkipsSingleAccountImports(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	a.updateConfig(func(c *Config) { c.ExternalIMAPEnabled = true })
	client := audit118Client(t, a)
	_, mb := defaultAdminUserAndMailbox(t, a)
	const account = "local_clear_isolation"
	insertExternalIMAPPendingTestAccount(t, a, account, mb.UserID, mb.ID)
	factory := &bulkDeleteBatchingFactory{client: &bulkDeleteBatchingClient{}}
	a.externalIMAP = factory
	for _, name := range []string{"Trash", "Spam"} {
		folder := reconcileTestFolder(t, a, mb.ID, name, strings.ToLower(name))
		reconcileTestState(t, a, account, name, folder, 1)
		remote := "a_import_" + name
		reconcileTestMessage(t, a, mb.ID, folder, remote)
		reconcileTestMapping(t, a, account, name, 1, 42, remote)
		local := "z_local_" + name
		reconcileTestMessage(t, a, mb.ID, folder, local)
		payload := map[string]any{"mailboxId": mb.ID, "folderId": folder, "preview": true, "limit": 1}
		var preview struct{ Remaining, Eligible, Skipped int }
		if code := client.do("POST", "/api/mail/clear-folder", payload, &preview); code != 200 || preview.Remaining != 2 || preview.Eligible != 1 || preview.Skipped != 1 {
			t.Errorf("%s preview status=%d result=%+v", name, code, preview)
		}
		delete(payload, "preview")
		for _, want := range []int{1, 0} {
			var result struct{ Cleared, Remaining int }
			if code := client.do("POST", "/api/mail/clear-folder", payload, &result); code != 200 || result.Cleared != want || result.Remaining != 1 || factory.opens != 0 {
				t.Errorf("%s status=%d result=%+v remote opens=%d", name, code, result, factory.opens)
			}
		}
		var kept, localRemaining int
		if err := a.db.QueryRow("SELECT COUNT(*),(SELECT COUNT(*) FROM messages WHERE id=?) FROM messages m JOIN external_imap_messages em ON em.local_message_id=m.id WHERE m.id=? AND m.folder_id=? AND em.account_id=? AND em.uid=42", "mail_"+local, "mail_"+remote, folder, account).Scan(&kept, &localRemaining); err != nil || kept != 1 || localRemaining != 0 {
			t.Fatalf("%s imports=%d local=%d err=%v", name, kept, localRemaining, err)
		}
	}
}

func TestClearExternalFolderUsesRequestedRemoteMapping(t *testing.T) {
	for _, tc := range []struct {
		name, remote, role string
		stale              bool
	}{
		{name: "second trash", remote: "Deleted", role: "trash"},
		{name: "second spam", remote: "Junk", role: "spam"},
		{name: "stale selected mapping", remote: "Deleted", role: "trash", stale: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := newTestApp(t)
			stopTestWorkers(a)
			ctx := t.Context()
			_, mb := defaultAdminUserAndMailbox(t, a)
			const account = "clear_selected_remote"
			insertExternalIMAPPendingTestAccount(t, a, account, mb.UserID, mb.ID)
			mirror := reconcileTestFolder(t, a, mb.ID, "外部 · Test · "+tc.role, tc.role)
			other := reconcileTestFolder(t, a, mb.ID, "外部 · Test · All Mail", "custom")
			trash := mirror
			dest := "Trash"
			if tc.role == "spam" {
				trash = reconcileTestFolder(t, a, mb.ID, "外部 · Test · Trash", "trash")
				// The destination mirror also has two remote names. The role resolves Trash.
				reconcileTestState(t, a, account, "Deleted", trash, 1)
			}
			reconcileTestState(t, a, account, dest, trash, 1)
			// An earlier folder name sharing this mirror must not affect UID selection.
			reconcileTestState(t, a, account, "A sibling", mirror, 1)
			validity := uint32(1)
			if tc.stale {
				validity++
			}
			reconcileTestState(t, a, account, tc.remote, mirror, validity)
			reconcileTestState(t, a, account, "All Mail", other, 1)
			reconcileTestMessage(t, a, mb.ID, mirror, "clear_selected")
			reconcileTestMapping(t, a, account, tc.remote, 1, 17, "clear_selected")
			reconcileTestMapping(t, a, account, "All Mail", 1, 71, "clear_selected")
			a.saveExternalIMAPFolderSnapshot(ctx, account, []externalIMAPRemoteFolder{
				{Name: dest, Role: "Trash"}, {Name: "All Mail", Role: "All"},
			})
			factory := &bulkDeleteBatchingFactory{client: &bulkDeleteBatchingClient{}}
			a.externalIMAP = factory
			cleared, remaining, err := a.clearMessagesInFolder(ctx, mb, &MailFolder{ID: mirror, Role: tc.role}, account, tc.remote, 1)
			if tc.stale {
				if err != nil || cleared != 0 || remaining != 1 || factory.opens != 0 {
					t.Fatalf("cleared=%d remaining=%d opens=%d err=%v", cleared, remaining, factory.opens, err)
				}
				return
			}
			if err != nil || cleared != 1 || remaining != 0 || factory.opens != 1 {
				t.Fatalf("cleared=%d remaining=%d opens=%d err=%v", cleared, remaining, factory.opens, err)
			}
			if tc.role == "trash" {
				if got := fmt.Sprint(factory.client.deleteAll); got != "[[17]]" {
					t.Fatalf("deleted UIDs %s, want [[17]]", got)
				}
				return
			}
			if got := fmt.Sprint(factory.client.moves); got != "[[17]]" {
				t.Fatalf("moved UIDs %s, want [[17]]", got)
			}
			var folder string
			if err := a.db.QueryRow("SELECT remote_folder FROM external_imap_messages WHERE account_id=? AND uid=9017", account).Scan(&folder); err != nil || folder != dest {
				t.Fatalf("destination=%q want %q err=%v", folder, dest, err)
			}
		})
	}
}

// Use a mixed batch with a Maildir-backed message between two runs of
// database-only rows. The original file still goes through normal deletion.
func seedMixedClearBatch(tb testing.TB) (*App, *Mailbox, *MailFolder, string) {
	tb.Helper()
	a, mb, trash := seedClearBatch(tb, 100)
	root := tb.TempDir()
	a.updateConfig(func(cfg *Config) { cfg.MaildirRoot = root })
	dir := filepath.Join(root, "blue-mail.local", "admin", "Maildir", ".Trash", "cur")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		tb.Fatal(err)
	}
	path := filepath.Join(dir, "backed:2,S")
	if err := os.WriteFile(path, []byte("message"), 0o600); err != nil {
		tb.Fatal(err)
	}
	if _, err := a.db.Exec("UPDATE messages SET raw_path=? WHERE id='bench-msg-50'", path); err != nil {
		tb.Fatal(err)
	}
	return a, mb, trash, path
}

func TestClearLocalTrashBatchesAroundMaildirFile(t *testing.T) {
	a, mb, trash, path := seedMixedClearBatch(t)
	seq := func() int64 {
		var n int64
		if err := a.db.QueryRow("SELECT highest_modseq FROM folders WHERE id=?", trash.ID).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	before := seq()
	queries := countMailQueries(t, a)
	cleared, remaining, err := a.clearMessagesInFolder(t.Context(), mb, trash, "", "", 99)
	if got := queries.Load(); err != nil || cleared != 99 || remaining != 1 || got != 10 {
		t.Fatalf("cleared=%d remaining=%d queries=%d err=%v", cleared, remaining, got, err)
	}
	if delta := seq() - before; delta != 99 {
		t.Fatalf("modseq delta=%d", delta)
	}
	if entries, err := os.ReadDir(filepath.Dir(path)); err != nil || len(entries) != 0 {
		t.Fatalf("Maildir not empty: %v (%v)", entries, err)
	}
	var id string
	if err := a.db.QueryRow("SELECT id FROM messages WHERE folder_id=?", trash.ID).Scan(&id); err != nil || id != "bench-msg-99" {
		t.Fatalf("remaining id=%q err=%v", id, err)
	}
}

func BenchmarkClearMixedLocalTrash(b *testing.B) {
	a, mb, trash, path := seedMixedClearBatch(b)
	queries := countMailQueries(b, a)
	if _, err := a.db.Exec("CREATE TEMP TABLE originals AS SELECT * FROM messages WHERE folder_id=?", trash.ID); err != nil {
		b.Fatal(err)
	}
	var totalQueries int64
	for b.Loop() {
		queries.Store(0)
		cleared, remaining, err := a.clearMessagesInFolder(b.Context(), mb, trash, "", "", 100)
		if err != nil || cleared != 100 || remaining != 0 {
			b.Fatalf("cleared=%d remaining=%d err=%v", cleared, remaining, err)
		}
		b.StopTimer()
		totalQueries += queries.Load()
		if _, err := a.db.Exec("INSERT INTO messages SELECT * FROM originals"); err != nil {
			b.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("message"), 0o600); err != nil {
			b.Fatal(err)
		}
		b.StartTimer()
	}
	b.ReportMetric(float64(totalQueries)/float64(b.N), "queries/op")
}
