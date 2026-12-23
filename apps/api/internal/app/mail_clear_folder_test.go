package app

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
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
