package app

import (
	"bytes"
	"context"
	"os"
	"testing"
)

// rewriteMessageMaildir / 草稿保存走 buildStoredMessageMIME 重建 raw 邮件。
// .177 把 In-Reply-To/References 写进了出站 MIME 和数据库，但这条重建路径
// 没有带上它们，Reply-To 更是完全没进 MIMEMessage —— IMAP 客户端看到的
// 草稿/已发送副本会丢线程头，备份恢复后 Reply-To 也会消失。
func TestStoredMaildirMIMEPreservesReplyAndThreadHeaders(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	a.updateConfig(func(c *Config) { c.MaildirRoot = t.TempDir() })
	_, mailbox := defaultAdminUserAndMailbox(t, a)
	ctx := context.Background()
	folderID, err := a.ensureFolder(ctx, mailbox.ID, "Inbox")
	if err != nil {
		t.Fatal(err)
	}
	id, err := a.insertMessage(ctx, storedMessage{
		MailboxID:  mailbox.ID,
		FolderID:   folderID,
		MessageUID: newID("uid"),
		MessageID:  "<mime-headers@example.test>",
		Subject:    "hello",
		From:       "sender@example.test",
		ReplyTo:    `"Support" <support@example.test>`,
		InReplyTo:  "<parent@example.test>",
		References: "<root@example.test> <parent@example.test>",
		To:         []string{mailbox.Address},
		SentAt:     a.now(),
		ReceivedAt: a.now(),
		Snippet:    "hello",
		BodyText:   "hello",
		BodyHTML:   "<p>hello</p>",
		IsRead:     true,
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := a.rewriteMessageMaildir(ctx, id); err != nil {
		t.Fatal(err)
	}
	var rawPath string
	if err := a.db.QueryRow(`SELECT raw_path FROM messages WHERE id=?`, id).Scan(&rawPath); err != nil {
		t.Fatal(err)
	}
	if rawPath == "" {
		t.Fatal("rewriteMessageMaildir did not write a raw file")
	}
	raw, err := os.ReadFile(rawPath)
	if err != nil {
		t.Fatal(err)
	}
	for _, header := range []string{
		`Reply-To: "Support" <support@example.test>`,
		"In-Reply-To: <parent@example.test>",
		"References: <root@example.test> <parent@example.test>",
	} {
		if !bytes.Contains(raw, []byte(header)) {
			t.Fatalf("raw maildir file is missing %q:\n%s", header, raw)
		}
	}
}
