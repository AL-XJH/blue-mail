package app

import (
	"net/textproto"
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
		var p parsedMail
		const original = "line \r\ncontinued"
		if err := parseMailPart(textproto.MIMEHeader{"Content-Type": {typ}}, strings.NewReader(original), &p); err != nil || p.Text+p.HTML != original {
			t.Errorf("%s changed: %+v err=%v", typ, p, err)
		}
	}
}
