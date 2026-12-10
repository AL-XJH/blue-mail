package app

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// 搜索列集以前在 FTS 与 LIKE 回退之间分叉：FTS 没有 cc_addrs/bcc_addrs，
// 而正常长度的查询都走 FTS，所以在「抄送地址」上搜索永远命中不了，
// 只有 1–2 个字符的查询落到 LIKE 才碰巧能搜到。
func TestMessageSearchFindsCCRecipient(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	if !a.messageSearchFTS {
		t.Skip("FTS unavailable in this build")
	}
	ts := httptest.NewServer(a.Router())
	defer ts.Close()
	admin := &testClient{t: t, server: ts}
	if code := admin.do("POST", "/api/auth/login", map[string]string{"email": "admin@blue-mail.local", "password": "ChangeMe123!"}, nil); code != http.StatusOK {
		t.Fatalf("login=%d", code)
	}
	_, mailbox := defaultAdminUserAndMailbox(t, a)
	ctx := context.Background()
	folderID, err := a.ensureFolder(ctx, mailbox.ID, "Inbox")
	if err != nil {
		t.Fatal(err)
	}
	now := a.now().UTC()
	if _, err := a.insertMessage(ctx, storedMessage{
		MailboxID:  mailbox.ID,
		FolderID:   folderID,
		MessageUID: newID("uid"),
		MessageID:  "<cc-search@example.test>",
		Subject:    "quarterly numbers",
		From:       "sender@example.test",
		To:         []string{mailbox.Address},
		CC:         []string{"colleague-only-cc@example.test"},
		SentAt:     now,
		ReceivedAt: now,
		Snippet:    "synthetic",
		BodyText:   "synthetic body",
	}, nil); err != nil {
		t.Fatal(err)
	}

	var listed struct {
		Items []MailMessage `json:"items"`
	}
	target := "/api/mail/messages?mailboxId=" + mailbox.ID + "&folder=Inbox&q=colleague-only-cc@example.test"
	if code := admin.do("GET", target, nil, &listed); code != http.StatusOK {
		t.Fatalf("search code=%d", code)
	}
	if len(listed.Items) != 1 || listed.Items[0].MessageID != "<cc-search@example.test>" {
		t.Fatalf("search by Cc recipient returned %d items, want the one message", len(listed.Items))
	}
}

// 旧库里的 messages_fts 列集是旧定义，升级后必须整表换成含 cc/bcc 的新列集
// 并重建索引，否则老邮件按 Cc 搜索仍然搜不到。
func TestEnsureMessageSearchFTSUpgradesLegacyColumnSet(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	ctx := context.Background()
	_, mailbox := defaultAdminUserAndMailbox(t, a)
	folderID, err := a.ensureFolder(ctx, mailbox.ID, "Inbox")
	if err != nil {
		t.Fatal(err)
	}
	now := a.now().UTC()
	if _, err := a.insertMessage(ctx, storedMessage{
		MailboxID: mailbox.ID, FolderID: folderID, MessageUID: newID("uid"),
		MessageID: "<legacy-cc@example.test>", Subject: "legacy", From: "sender@example.test",
		To: []string{mailbox.Address}, CC: []string{"legacy-cc-only@example.test"},
		SentAt: now, ReceivedAt: now, BodyText: "legacy body",
	}, nil); err != nil {
		t.Fatal(err)
	}
	// 还原成升级前那份索引：没有 cc_addrs/bcc_addrs 列。
	for _, stmt := range []string{
		`DROP TRIGGER IF EXISTS messages_fts_ai`,
		`DROP TRIGGER IF EXISTS messages_fts_ad`,
		`DROP TRIGGER IF EXISTS messages_fts_au`,
		`DROP TABLE messages_fts`,
		`CREATE VIRTUAL TABLE messages_fts USING fts5(subject, from_addr, from_name, to_addrs, recipient_addr, snippet, body_text, content='messages', content_rowid='rowid', tokenize='trigram')`,
		`CREATE TRIGGER messages_fts_ai AFTER INSERT ON messages BEGIN
			INSERT INTO messages_fts(rowid,subject,from_addr,from_name,to_addrs,recipient_addr,snippet,body_text)
			VALUES(new.rowid,new.subject,new.from_addr,new.from_name,new.to_addrs,new.recipient_addr,new.snippet,new.body_text); END`,
		`INSERT INTO messages_fts(messages_fts) VALUES('rebuild')`,
	} {
		if _, err := a.db.ExecContext(ctx, stmt); err != nil {
			t.Fatalf("%s: %v", stmt, err)
		}
	}
	a.messageSearchFTS = false
	if err := a.ensureMessageSearchFTS(ctx); err != nil {
		t.Fatalf("ensure search index: %v", err)
	}
	var schemaSQL string
	if err := a.db.QueryRowContext(ctx, `SELECT sql FROM sqlite_master WHERE type='table' AND name='messages_fts'`).Scan(&schemaSQL); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(schemaSQL, "cc_addrs") || !strings.Contains(schemaSQL, "bcc_addrs") {
		t.Fatalf("rebuilt index is missing cc/bcc columns: %s", schemaSQL)
	}
	var hits int
	if err := a.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM messages_fts WHERE messages_fts MATCH ?`,
		messageFTSLiteralQuery("legacy-cc-only@example.test", messageSearchColumnList)).Scan(&hits); err != nil {
		t.Fatalf("match: %v", err)
	}
	if hits != 1 {
		t.Fatalf("rebuilt index matched %d rows for a Cc-only address, want 1", hits)
	}
}
