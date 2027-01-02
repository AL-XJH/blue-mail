package app

import (
	"fmt"
	"net/url"
	"strings"
	"testing"
)

func TestMailImportKeepsTextWithEmptyHTMLAlternative(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	client := audit118Client(t, a)
	_, mailbox := defaultAdminUserAndMailbox(t, a)
	inbox := reconcileTestFolder(t, a, mailbox.ID, "Inbox", "inbox")
	for i, bodyHTML := range []string{
		"<p><br></p>",
		"<div> <p> </p><br></div>",
		"<!-- layout only --><p>&nbsp;</p>",
		"<style>@media screen { p { color: red; } }</style><p><br></p>",
	} {
		t.Run(fmt.Sprint(i), func(t *testing.T) {
			marker := fmt.Sprintf("plainreleasecase%d", i)
			text := "发布说明 " + marker + "：\n@media screen { .sample { color: red; } }\n保留独立纯文本说明。"
			raw := "From: notes@example.test\r\nMIME-Version: 1.0\r\n" +
				fmt.Sprintf("Message-ID: <plain-alternative-%d@example.test>\r\n", i) +
				"Content-Type: multipart/alternative; boundary=alternatives\r\n\r\n" +
				"--alternatives\r\nContent-Type: text/plain; charset=utf-8\r\n\r\n" + text + "\r\n" +
				"--alternatives\r\nContent-Type: text/html; charset=utf-8\r\n\r\n" + bodyHTML + "\r\n" +
				"--alternatives--\r\n"
			message, files, err := a.parseMaildirMessage([]byte(raw), mailbox.Address)
			if err != nil {
				t.Fatal(err)
			}
			if message.BodyText != text || !strings.Contains(message.Snippet, marker) {
				t.Errorf("text=%q snippet=%q; want original plain text", message.BodyText, message.Snippet)
			}
			message.MailboxID, message.FolderID = mailbox.ID, inbox
			id, err := a.insertMessage(t.Context(), message, files)
			if err != nil {
				t.Fatal(err)
			}
			var saved string
			if err := a.db.QueryRow("SELECT body_text FROM messages WHERE id=?", id).Scan(&saved); err != nil || saved != text {
				t.Errorf("stored text=%q err=%v", saved, err)
			}
			page := getMailMessagePage(t, client, "/api/mail/messages?mailboxId="+mailbox.ID+"&q="+url.QueryEscape("body:"+marker))
			if len(page.Items) != 1 || page.Items[0].ID != id || !strings.Contains(page.Items[0].Snippet, marker) {
				t.Errorf("plain text missing from search: %+v", page.Items)
			}
		})
	}
}

func TestMaildirMessageBodiesHTMLFallback(t *testing.T) {
	const css = "p { font-family: monospace; color: red !important; }"
	for _, tc := range []struct{ name, text, html, want string }{
		{"visible HTML replaces CSS", css, "<p>Visible</p>", "Visible"},
		{"empty HTML keeps CSS", css, "<p><br></p>", css},
		{"visible HTML fills missing text", "", "<p>Visible</p>", "Visible"},
		{"ordinary plain text kept", "Original", "<p>Other</p>", "Original"},
		{"both empty", "", "<p><br></p>", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			text, bodyHTML := maildirMessageBodies(tc.text, tc.html)
			if text != tc.want || bodyHTML != tc.html {
				t.Errorf("text=%q html=%q; want %q and %q", text, bodyHTML, tc.want, tc.html)
			}
		})
	}
}
