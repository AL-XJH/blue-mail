package app

import (
	"net/url"
	"testing"
)

func TestMailPlainTextInlineBlockBoundaries(t *testing.T) {
	for _, tc := range []struct{ name, source, want string }{
		{"adjacent blocks", `<span style="display:block">12</span><span style="display:block">34</span>`, "12\n34"},
		{"surrounding text", `A<span style="display:block">X</span>B`, "A\nX\nB"},
		{"inline children", `A<span style="display:block"><b>12</b><i>34</i></span>B`, "A\n1234\nB"},
		{"nested blocks", `A<span style="display:block"><span style="display:block">12</span><span style="display:block">34</span></span>B`, "A\n12\n34\nB"},
		{"block parent", `<div><span style="display:block">12</span><span style="display:block">34</span></div>`, "12\n34"},
		{"ordered list markers", `<ol><li><span style="display:block">One</span></li><li><span style="display:block">Two</span></li></ol>`, "1. One\n2. Two"},
		{"empty ordered block", `<ol><li><span style="display:block"></span>One</li></ol>`, "1. One"},
		{"nested empty ordered blocks", `<ol><li><span style="display:block"><span style="display:block"></span></span>One</li></ol>`, "1. One"},
		{"block link", `A<a href="https://example.test/open" style="display:block">Open</a>B`, "A\nOpen (https://example.test/open)\nB"},
		{"empty block", `A<span style="display:block"></span>B`, "A\nB"},
		{"default inline", `<span>12</span><span>34</span>`, "1234"},
		{"inline block", `<span style="display:inline-block">12</span><span>34</span>`, "1234"},
		{"last inline wins", `<span style="display:block;display:inline">12</span><span>34</span>`, "1234"},
		{"last block wins", `<span style="display:inline;display:block">12</span><span>34</span>`, "12\n34"},
		{"important block wins", `<span style="display:block!important;display:none">12</span><span>34</span>`, "12\n34"},
		{"important inline wins", `<span style="display:block!important;display:inline!important">12</span><span>34</span>`, "1234"},
		{"important hidden wins", `<span style="display:none!important;display:block">12</span><span>34</span>`, "34"},
		{"case and whitespace", `<span style=" DISPLAY : BLOCK ! important ">12</span><span>34</span>`, "12\n34"},
		{"other declaration", `<span style="font-family:'display:block'">12</span><span>34</span>`, "1234"},
		{"hidden attribute", `<span hidden style="display:block">12</span><span>34</span>`, "34"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := htmlToPlainText(tc.source); got != tc.want {
				t.Errorf("text = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestMailInlineBlocksKeepNumbersThroughImportAndSearch(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	client := audit118Client(t, a)
	_, mb := defaultAdminUserAndMailbox(t, a)
	inbox := reconcileTestFolder(t, a, mb.ID, "Inbox", "inbox")
	const rich = `<span style="display:block">12</span><span style="display:block">34</span>`
	raw := "From: numbers@example.test\r\nMessage-ID: <block-values@example.test>\r\nContent-Type: text/html; charset=utf-8\r\n\r\n" + rich
	msg, files, err := a.parseMaildirMessage([]byte(raw), mb.Address)
	if err != nil {
		t.Fatal(err)
	}
	const want = "12\n34"
	if msg.BodyText != want || msg.Snippet != "12 34" {
		t.Errorf("body = %q, snippet = %q", msg.BodyText, msg.Snippet)
	}
	for _, text := range []string{msg.BodyText, ""} {
		if got := emailPlainBody(text, msg.BodyHTML, msg.Snippet); got != want {
			t.Errorf("notification for body %q = %q, want %q", text, got, want)
		}
	}
	msg.MailboxID, msg.FolderID = mb.ID, inbox
	id, err := a.insertMessage(t.Context(), msg, files)
	if err != nil {
		t.Fatal(err)
	}
	base := "/api/mail/messages?mailboxId=" + mb.ID + "&q="
	for _, value := range []string{"12", "34"} {
		page := getMailMessagePage(t, client, base+url.QueryEscape("body:"+value))
		if len(page.Items) != 1 {
			t.Errorf("search %q returned %d messages, want 1", value, len(page.Items))
		} else if page.Items[0].ID != id || page.Items[0].Snippet != "12 34" {
			t.Errorf("search %q returned id = %q, snippet = %q", value, page.Items[0].ID, page.Items[0].Snippet)
		}
	}
	if page := getMailMessagePage(t, client, base+url.QueryEscape("body:1234")); page.TotalCount != 0 {
		t.Errorf("joined number matched %d messages", page.TotalCount)
	}
}
