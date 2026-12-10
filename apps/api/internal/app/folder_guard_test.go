package app

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
	"time"
)

func testServerClient(t *testing.T, a *App) (*httptest.Server, *testClient) {
	t.Helper()
	ts := httptest.NewServer(a.Router())
	t.Cleanup(ts.Close)
	client := &testClient{t: t, server: ts}
	if code := client.do("POST", "/api/auth/login", map[string]string{"email": "admin@blue-mail.local", "password": "ChangeMe123!"}, nil); code != http.StatusOK {
		t.Fatalf("login code=%d", code)
	}
	return ts, client
}

func insertRawMessageForTest(t *testing.T, a *App, mailboxID, folderID, recipientAddr, messageID, body string) string {
	t.Helper()
	id := newID("msg")
	now := time.Date(2026, time.November, 29, 12, 0, 0, 0, time.UTC).Format(time.RFC3339Nano)
	var mailboxValue any = mailboxID
	if mailboxID == "" {
		mailboxValue = nil
	}
	if _, err := a.db.Exec(`INSERT INTO messages(id,mailbox_id,folder_id,recipient_addr,message_uid,message_id,thread_id,subject,from_addr,from_name,to_addrs,cc_addrs,bcc_addrs,sent_at,received_at,snippet,body_text,body_html,is_read,is_starred,has_attachments,size_bytes,created_at,updated_at)
		VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,0,0,0,?,?,?)`,
		id, mailboxValue, folderID, recipientAddr, newID("uid"), messageID, "", "test subject", "sender@example.test", "", "[]", "[]", "[]", now, now, body, body, "", int64(len(body)), now, now); err != nil {
		t.Fatalf("insert message: %v", err)
	}
	return id
}

// 历史版本允许创建名为「已删除」的自定义文件夹；它是普通文件夹，删除邮件
// 必须进系统 Trash，不能按回收站语义把文件和数据库行一起删掉。
func TestDeleteMessageInLegacyCustomFolderNamedDeletedMovesToTrash(t *testing.T) {
	a := newTestApp(t)
	_, client := testServerClient(t, a)
	_, mailbox := defaultAdminUserAndMailbox(t, a)
	now := time.Date(2026, time.November, 29, 12, 0, 0, 0, time.UTC).Format(time.RFC3339Nano)
	folderID := newID("fld")
	if _, err := a.db.Exec(`INSERT INTO folders(id,mailbox_id,name,role,sort_order,uid_validity,uid_next,highest_modseq,created_at)
		VALUES(?,?,?,?,0,1,1,1,?)`, folderID, mailbox.ID, "已删除", "已删除", now); err != nil {
		t.Fatalf("insert legacy folder: %v", err)
	}
	messageID := insertRawMessageForTest(t, a, mailbox.ID, folderID, "", "<legacy-deleted@example.test>", "body")

	if code := client.do("DELETE", "/api/mail/messages/"+messageID, nil, nil); code != http.StatusOK {
		t.Fatalf("delete message code=%d", code)
	}
	var folderName string
	if err := a.db.QueryRow(`SELECT f.name FROM messages m JOIN folders f ON f.id=m.folder_id WHERE m.id=?`, messageID).Scan(&folderName); err != nil {
		t.Fatalf("message was permanently deleted from a user folder: %v", err)
	}
	if folderName != "Trash" {
		t.Fatalf("message folder=%q after delete, want Trash", folderName)
	}
}

// 自定义文件夹不能沿用系统文件夹的中英文别名：否则侧栏出现两个「已删除」，
// 回收站/垃圾邮件/归档语义还会按名字误判。同名（大小写不敏感）必须 409，
// 不能复用旧行却返回 201「已创建」。
func TestCreateMailFolderRejectsReservedNamesAndDuplicates(t *testing.T) {
	a := newTestApp(t)
	_, client := testServerClient(t, a)
	_, mailbox := defaultAdminUserAndMailbox(t, a)
	for _, name := range []string{"已删除", "垃圾邮件", "收件箱", "归档", "Trash", "Deleted"} {
		if code := client.do("POST", "/api/mail/folders", map[string]any{"name": name}, nil); code != http.StatusBadRequest {
			t.Fatalf("create reserved folder %q code=%d, want 400", name, code)
		}
	}
	var created MailFolder
	if code := client.do("POST", "/api/mail/folders", map[string]any{"name": "Work"}, &created); code != http.StatusCreated {
		t.Fatalf("create Work code=%d", code)
	}
	if code := client.do("POST", "/api/mail/folders", map[string]any{"name": "work"}, nil); code != http.StatusConflict {
		t.Fatalf("duplicate folder code=%d, want 409", code)
	}
	var count int
	if err := a.db.QueryRow(`SELECT COUNT(*) FROM folders WHERE mailbox_id=? AND lower(name)='work'`, mailbox.ID).Scan(&count); err != nil {
		t.Fatalf("count work folders: %v", err)
	}
	if count != 1 {
		t.Fatalf("work folders=%d, want 1", count)
	}
}

// 删除文件夹时，扫描之后仍有行指向该文件夹（并发投递或历史上 mailbox_id 为空
// 的坏行）不能被 ON DELETE CASCADE 直接删掉。条件删除应该返回 409 并保留两者。
func TestDeleteMailFolderKeepsFolderWhenMessageStillReferencesIt(t *testing.T) {
	a := newTestApp(t)
	_, client := testServerClient(t, a)
	var folder MailFolder
	if code := client.do("POST", "/api/mail/folders", map[string]any{"name": "Guarded"}, &folder); code != http.StatusCreated {
		t.Fatalf("create folder code=%d", code)
	}
	// mailbox_id 为 NULL 的行不会被 handler 的 mailbox_id=? 扫描到，但外键级联会删它。
	messageID := insertRawMessageForTest(t, a, "", folder.ID, "", "<unowned@example.test>", "body")

	if code := client.do("DELETE", "/api/mail/folders/"+folder.ID, nil, nil); code != http.StatusConflict {
		t.Fatalf("delete folder code=%d, want 409", code)
	}
	var folderCount, messageCount int
	if err := a.db.QueryRow(`SELECT COUNT(*) FROM folders WHERE id=?`, folder.ID).Scan(&folderCount); err != nil {
		t.Fatalf("count folder: %v", err)
	}
	if err := a.db.QueryRow(`SELECT COUNT(*) FROM messages WHERE id=?`, messageID).Scan(&messageCount); err != nil {
		t.Fatalf("count message: %v", err)
	}
	if folderCount != 1 || messageCount != 1 {
		t.Fatalf("after guarded delete folder=%d message=%d, want 1/1", folderCount, messageCount)
	}
}

// 2 字搜索走 LIKE 回退，列集必须与 FTS 一致：envelope 收件人只在 recipient_addr
// 里时也要能搜到（密送/未公开收件人）。
func TestShortSearchMatchesEnvelopeRecipient(t *testing.T) {
	a := newTestApp(t)
	_, client := testServerClient(t, a)
	_, mailbox := defaultAdminUserAndMailbox(t, a)
	folderID, err := a.ensureFolder(context.Background(), mailbox.ID, "Inbox")
	if err != nil {
		t.Fatalf("ensure inbox: %v", err)
	}
	messageID, err := a.insertMessage(context.Background(), storedMessage{
		MailboxID:     mailbox.ID,
		FolderID:      folderID,
		RecipientAddr: "zq-envelope@example.test",
		MessageUID:    newID("uid"),
		MessageID:     "<zq-envelope@example.test>",
		Subject:       "hello",
		From:          "sender@example.test",
		To:            []string{"someone@example.test"},
		SentAt:        time.Date(2026, time.November, 29, 12, 0, 0, 0, time.UTC),
		ReceivedAt:    time.Date(2026, time.November, 29, 12, 0, 0, 0, time.UTC),
		Snippet:       "hello",
		BodyText:      "hello",
	}, nil)
	if err != nil {
		t.Fatalf("insert message: %v", err)
	}
	assertSearchResult(t, client, "/api/mail/messages?folder=Inbox&q="+url.QueryEscape("zq"), messageID)
}
