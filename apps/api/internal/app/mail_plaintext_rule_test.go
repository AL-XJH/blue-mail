package app

import (
	"net/url"
	"testing"
)

func TestMailPlainTextHorizontalRules(t *testing.T) {
	for _, tc := range []struct{ source, want string }{
		{"12<hr>34", "12\n34"},
		{"A<HR />B", "A\nB"},
		{"12<hr><hr>34", "12\n34"},
		{"<hr>12<hr>", "12"},
		{"<hr>", ""},
		{"<p>12</p><hr><p>34</p>", "12\n\n34"},
		{"<b>12</b><hr><em>34</em>", "12\n34"},
		{"12<hr style=\"display:none\">34", "1234"},
		{"12<hr hidden>34", "1234"},
	} {
		if got := htmlToPlainText(tc.source); got != tc.want {
			t.Errorf("htmlToPlainText(%q) = %q, want %q", tc.source, got, tc.want)
		}
		if got := emailPlainBody("", tc.source, ""); got != tc.want {
			t.Errorf("emailPlainBody(%q) = %q, want %q", tc.source, got, tc.want)
		}
	}
}

func TestMailHorizontalRulesKeepNumbersThroughImportAndSearch(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	client := audit118Client(t, a)
	_, mb := defaultAdminUserAndMailbox(t, a)
	inbox := reconcileTestFolder(t, a, mb.ID, "Inbox", "inbox")
	raw := "From: numbers@example.test\r\nMessage-ID: <rule-values@example.test>\r\nContent-Type: text/html; charset=utf-8\r\n\r\n12<hr>34"
	msg, files, err := a.parseMaildirMessage([]byte(raw), mb.Address)
	if err != nil {
		t.Fatal(err)
	}
	if msg.BodyText != "12\n34" || msg.Snippet != "12 34" {
		t.Errorf("body=%q snippet=%q", msg.BodyText, msg.Snippet)
	}
	if got := emailPlainBody(msg.BodyText, msg.BodyHTML, msg.Snippet); got != "12\n34" {
		t.Errorf("notification body=%q", got)
	}
	msg.MailboxID, msg.FolderID = mb.ID, inbox
	id, err := a.insertMessage(t.Context(), msg, files)
	if err != nil {
		t.Fatal(err)
	}
	base := "/api/mail/messages?mailboxId=" + mb.ID + "&q="
	for _, text := range []string{"12", "34"} {
		page := getMailMessagePage(t, client, base+url.QueryEscape("body:"+text))
		if len(page.Items) != 1 || page.Items[0].ID != id || page.Items[0].Snippet != "12 34" {
			t.Errorf("search %q did not return the original numbers with their boundary", text)
		}
	}
	if page := getMailMessagePage(t, client, base+url.QueryEscape("body:1234")); page.TotalCount != 0 {
		t.Errorf("joined number matched %d messages", page.TotalCount)
	}
}
