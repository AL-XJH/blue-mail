package app

import (
	"bytes"
	"net/mail"
	"strings"
	"testing"
	"time"
)

func TestVacationSuppressesAutomatedMail(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	const owner = "away@blue-mail.local"
	parse := func(from, visible, extra string) storedMessage {
		t.Helper()
		raw := "From: " + from + "\r\n" + visible + extra + "\r\n\r\nHello"
		msg, _, err := a.parseMaildirMessage([]byte(raw), owner)
		if err != nil {
			t.Fatal(err)
		}
		return msg
	}
	const direct = "To: " + owner + "\r\n"
	const sender = "Human@example.test"
	for _, h := range []string{
		"Auto-Submitted: auto-replied", "Auto-Submitted: auto-generated; foo=bar", "AUTO-SUBMITTED: no\r\nauto-submitted: auto-replied",
		"X-Auto-Response-Suppress: OOF, AutoReply", "X-Autoreply: Yes", "X-Autorespond: 1", "X-Loop: yes", "X-BlueMail-Auto-Forwarded: other@example.test",
		"Precedence: Bulk", "Precedence: normal\r\nPrecedence: LIST (automated)", "Precedence: junk", "List-Id: group.example", "List-Unsubscribe: <https://example.test>",
		"Return-Path: <>", "Return-path: <other@example.test>", "Return-Path: <Human@example.test>\r\nReturn-Path: <>",
		"X-Failed-Recipients: user@example.test", "Content-Type: message/delivery-status",
		"From: extra@example.test", "X-Spam-Status: Yes, score=10", "X-Spam-Flag: YES",
	} {
		if got := vacationSender(parse(sender, direct, h), owner); got != "" {
			t.Errorf("header %q would reply to %q", h, got)
		}
	}
	if !vacationHeadersSuppressed(mail.Header{"From": {sender}, "Content-Type": {"multipart/report; report-type=delivery-status"}}, sender) {
		t.Error("delivery report not suppressed")
	}
	for _, from := range []string{owner, "AWAY+tag@blue-mail.local", "Mailer-DAEMON@example.test", "postmaster@example.test",
		"bounce+address@example.test", "no-reply@example.test", "list-request@example.test", "owner-group@example.test",
		"<>", sender + ", evil@example.test"} {
		if got := vacationSender(parse(from, direct, ""), owner); got != "" {
			t.Errorf("unexpected sender %q for %q", got, from)
		}
	}
	for _, hidden := range []string{"", "Bcc: " + owner + "\r\n", "To: elsewhere@example.test\r\n", "To: undisclosed-recipients:;\r\n"} {
		if got := vacationSender(parse(sender, hidden, ""), owner); got != "" {
			t.Errorf("hidden target %q would reply to %q", hidden, got)
		}
	}
	for _, visible := range []string{direct, "Cc: Away+tag@blue-mail.local\r\n"} {
		msg := parse("Person <"+sender+">", visible, "Return-Path: <Human@example.test>\r\nAuto-Submitted: no\r\nReply-To: other@example.test")
		if got := vacationSender(msg, owner); got != sender {
			t.Errorf("direct message: got %q", got)
		}
	}
}

func TestVacationTemplateMIME(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	s := vacationSettings{Subject: "休假 {{subject}}", Body: "{{sender}}，您好！\n{{mailbox}} 休假至 {{endAt}}。", EndAt: "2027-01-01T00:00:00Z"}
	msg := storedMessage{Subject: "Hi {{sender}}\r\nBcc: other@example.test", MessageID: "<human@example.test>", BodyText: "private incoming text"}
	const owner = "owner@blue-mail.local"
	const sender = "human@example.test"
	reply := s.replyTo(msg, owner, sender, time.Now().UTC())
	raw, err := a.buildStoredMessageMIME(t.Context(), reply, nil)
	if err != nil {
		t.Fatal(err)
	}
	wire, err := mail.ReadMessage(bytes.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	for key, want := range map[string]string{"Auto-Submitted": "auto-replied", "X-Auto-Response-Suppress": "All", "To": sender, "Bcc": "", "In-Reply-To": msg.MessageID, "References": msg.MessageID} {
		if got := wire.Header.Get(key); got != want {
			t.Errorf("%s=%q want %q", key, got, want)
		}
	}
	parsed, _, err := a.parseMaildirMessage(raw, sender)
	if err != nil || parsed.From != owner || parsed.Subject != "休假 Hi {{sender}}  Bcc: other@example.test" ||
		!strings.Contains(parsed.BodyText, owner+" 休假至 "+s.EndAt) || !strings.Contains(parsed.BodyText, sender+"，您好") ||
		strings.Contains(parsed.BodyText, msg.BodyText) || vacationSender(parsed, sender) != "" || vacationSender(reply, sender) != "" {
		t.Fatalf("round trip: %+v err=%v", parsed, err)
	}
}

func TestVacationReplyHTMLRoundTrip(t *testing.T) {
	a := &App{policy: NewHTMLPolicy()}
	a.setNow(time.Now)
	const sender = "reader@example.test"
	msg := storedMessage{Subject: "A & B </p><img src=x><script>bad()</script>"}
	for _, tc := range []struct{ name, body, dir, font string }{
		{"personal", "您好，\r\n\r\n  {{subject}}\n祝好", "ltr", "system-ui"},
		{"rtl", "شكراً على رسالتك\n{{subject}}", "rtl", "system-ui"},
		{"columns", "Day\tTime\nMon\t09:00\nTue\t17:00", "ltr", "monospace"},
		{"link", "如需帮助，请访问 https://example.test/help?q=a&lang=zh", "ltr", "system-ui"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			settings := vacationSettings{Subject: "Away", Body: tc.body}
			reply := settings.replyTo(msg, "office@example.test", sender, a.now())
			raw, err := a.buildStoredMessageMIME(t.Context(), reply, nil)
			if err != nil {
				t.Fatal(err)
			}
			got, _, err := a.parseMaildirMessage(raw, sender)
			if err != nil {
				t.Fatal(err)
			}
			want := strings.ReplaceAll(tc.body, "{{subject}}", msg.Subject)
			if got.BodyText != want || reply.Snippet != snippetFrom(want, "") {
				t.Fatal("plain text or snippet changed")
			}
			if mailHTMLText(got.BodyHTML, false) != mailHTMLText(plainMailHTML(want), false) || strings.Contains(got.BodyHTML, "<img") || strings.Contains(got.BodyHTML, "<script") {
				t.Error("letter must contain only the original reply as text")
			}
			if tc.name == "link" {
				if strings.Contains(got.BodyHTML, "<a ") || !strings.Contains(got.BodyHTML, "https://example.test/help?q=a&amp;lang=zh") {
					t.Error("URLs must remain plain text until the reader links them")
				}
				for _, style := range []string{".bm-away-letter a {", "light-dark(#154da1,#9dc5ff)", "text-decoration:underline", ".bm-away-letter a:focus-visible"} {
					if !strings.Contains(got.BodyHTML, style) {
						t.Errorf("reader link style lost on import: %q", style)
					}
				}
			}
			for _, part := range []string{"dir=\"" + tc.dir + "\"", tc.font, "pre-wrap", "light-dark(", "border-radius", "max-width", "padding:clamp(", "text-align:start", "tab-size:4"} {
				if !strings.Contains(got.BodyHTML, part) {
					t.Errorf("missing %q after import", part)
				}
			}
		})
	}
}
