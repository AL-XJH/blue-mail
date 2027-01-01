package app

import (
	"encoding/base64"
	"net/textproto"
	"net/url"
	"strings"
	"testing"
	"time"
)

func TestParseFlowedPlainText(t *testing.T) {
	for _, tc := range []struct{ name, params, body, want string }{
		{"default", "", "one \r\ntwo\r\nthree\r\n", "one two\r\nthree\r\n"},
		{"delsp", "; DelSp=Yes", "验 \n证 \n码 123456\nword  \nbreak", "验证码 123456\nword break"},
		{"quotes", "", "> quoted \n> more\n>> deeper \n>> quote\n> reply\nend", "> quoted more\n>> deeper quote\n> reply\nend"},
		{"stuffing", "", " From here\n >literal\n  indent\n> >literal", "From here\n>literal\n indent\n> >literal"},
		{"signature", "; delsp=yes", "hello \r\n-- \r\nAlice\r\n> -- \r\n> Bob", "hello \r\n-- \r\nAlice\r\n> -- \r\n> Bob"},
		{"boundaries", "", "a \n> b \n\nc \n\nd \n", "a \n> b \n\nc \n\nd \n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var p parsedMail
			h := textproto.MIMEHeader{"Content-Type": {"text/plain; charset=utf-8; format=Flowed" + tc.params}}
			if err := parseMailPart(h, strings.NewReader(tc.body), &p); err != nil || p.Text != tc.want {
				t.Fatalf("text=%q want=%q err=%v", p.Text, tc.want, err)
			}
		})
	}
}

func TestParseFlowedPlainTextBOM(t *testing.T) {
	for _, tc := range []struct{ name, params, body, want string }{
		{"quoted delsp", "; delsp=yes", "\ufeff> re \r\n> port\r\n", "> report\r\n"},
		{"quoted default", "", "\ufeff> first \n> second", "> first second"},
		{"nested quote", "; delsp=yes", "\ufeff>> re \n>> port", ">> report"},
		{"stuffed greater than", "", "\ufeff >literal \n continued", ">literal continued"},
		{"stuffed From", "", "\ufeff From here \n onward", "From here onward"},
		{"stuffed indent", "", "\ufeff  indented \n continued", " indented continued"},
		{"quote depth change", "; delsp=yes", "\ufeff> first \n>> second", "> first \n>> second"},
		{"signature", "; delsp=yes", "\ufeff> -- \r\n> signature", "> -- \r\n> signature"},
		{"interior BOM", "; delsp=yes", "\ufeff> re \n> port\ufeffkept\n\ufefflater", "> report\ufeffkept\n\ufefflater"},
		{"BOM only", "", "\ufeff", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var p parsedMail
			h := textproto.MIMEHeader{"Content-Type": {"text/plain; charset=utf-8; format=flowed" + tc.params}}
			if err := parseMailPart(h, strings.NewReader(tc.body), &p); err != nil || p.Text != tc.want {
				t.Fatalf("text=%q want=%q err=%v", p.Text, tc.want, err)
			}
		})
	}
}

func TestFlowedMailBOMThroughImportAndSearch(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	client := audit118Client(t, a)
	_, mb := defaultAdminUserAndMailbox(t, a)
	inbox := reconcileTestFolder(t, a, mb.ID, "Inbox", "inbox")
	const original = "\ufeff> re \r\n> port\r\n\r\nmiddle\ufeffmark"
	encoded := base64.StdEncoding.EncodeToString([]byte(original))
	raw := strings.Join([]string{
		"From: notes@example.test", "Message-ID: <flowed-bom@example.test>",
		"Content-Type: multipart/mixed; boundary=flowed-bom", "",
		"--flowed-bom", "Content-Type: text/plain; charset=utf-8; format=flowed; delsp=yes",
		"Content-Transfer-Encoding: base64", "", encoded,
		"--flowed-bom", "Content-Type: text/plain; charset=utf-8; format=flowed; delsp=yes",
		"Content-Disposition: attachment; filename=original.txt", "Content-Transfer-Encoding: base64", "", encoded,
		"--flowed-bom--", "",
	}, "\r\n")
	msg, files, err := a.parseMaildirMessage([]byte(raw), mb.Address)
	if err != nil {
		t.Fatal(err)
	}
	const want = "> report\r\n\r\nmiddle\ufeffmark"
	const wantSnippet = "> report middle\ufeffmark"
	if msg.BodyText != want || msg.Snippet != wantSnippet {
		t.Errorf("body=%q snippet=%q", msg.BodyText, msg.Snippet)
	}
	if len(files) != 1 {
		t.Fatalf("attachments=%d, want 1", len(files))
	}
	if data, err := files[0].contentBytes(); err != nil || string(data) != original {
		t.Errorf("attachment=%q err=%v", data, err)
	}
	msg.MailboxID, msg.FolderID = mb.ID, inbox
	id, err := a.insertMessage(t.Context(), msg, files)
	if err != nil {
		t.Fatal(err)
	}
	page := getMailMessagePage(t, client, "/api/mail/messages?mailboxId="+mb.ID+"&q="+url.QueryEscape("body:report"))
	if len(page.Items) != 1 {
		t.Fatalf("search returned %d messages, want 1", len(page.Items))
	}
	if page.Items[0].ID != id || page.Items[0].Snippet != wantSnippet {
		t.Errorf("search returned id=%q snippet=%q", page.Items[0].ID, page.Items[0].Snippet)
	}
}

func TestFlowedMailDecodesOnlyDeclaredPlainBody(t *testing.T) {
	parser := App{policy: NewHTMLPolicy()}
	parser.setNow(time.Now)
	raw := strings.Join([]string{"From: sender@example.test", "Content-Type: multipart/mixed; boundary=flow", "",
		"--flow", "Content-Type: text/plain; format=flowed; delsp=yes; charset=utf-8", "Content-Transfer-Encoding: quoted-printable", "", "https://example.=20", "test/file",
		"--flow", "Content-Type: text/plain; format=flowed", "Content-Disposition: attachment; filename=raw.txt", "", "one ", "two",
		"--flow--", ""}, "\r\n")
	msg, files, err := parser.parseMaildirMessage([]byte(raw), "owner@example.test")
	if err != nil || msg.BodyText != "https://example.test/file" || !strings.Contains(msg.Snippet, "example.test/file") || len(files) != 1 {
		t.Fatalf("body=%q snippet=%q files=%d err=%v", msg.BodyText, msg.Snippet, len(files), err)
	}
	if data, err := files[0].contentBytes(); err != nil || string(data) != "one \r\ntwo" {
		t.Fatalf("attachment=%q err=%v", data, err)
	}
	for _, typ := range []string{"text/plain", "text/plain; format=fixed; delsp=yes", "text/html; format=flowed"} {
		for _, original := range []string{"line \r\ncontinued", "\ufeff> re \r\n> port"} {
			var p parsedMail
			if err := parseMailPart(textproto.MIMEHeader{"Content-Type": {typ}}, strings.NewReader(original), &p); err != nil || p.Text+p.HTML != original {
				t.Errorf("%s changed: %+v err=%v", typ, p, err)
			}
		}
	}
}
