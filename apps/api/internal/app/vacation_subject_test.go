package app

import (
	"mime"
	"net/mail"
	"os"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

func TestVacationReplySubjectKeepsTemplateText(t *testing.T) {
	const suffix = "（休假中，下周一回复）"
	const sender = "sender@sender.example"
	const mailbox = "away@example.test"
	const endAt = "2027-01-04T00:00:00Z"
	longSubject := strings.Repeat("原", 240)
	longFixed := strings.Repeat("假", 179)
	oneRuneRemaining := strings.Repeat("假", 168)
	repeatedFixed := " / " + suffix
	repeatedOriginal := strings.Repeat("原", (200-utf8.RuneCountInString(repeatedFixed))/2)
	otherFields := sender + " | " + mailbox + " | " + endAt + suffix
	cases := []struct {
		name     string
		template string
		original string
		sender   string
		want     string
	}{
		{"ASCII suffix", "{{subject}} (away)", strings.Repeat("x", 200), sender, strings.Repeat("x", 193) + " (away)"},
		{"suffix", "{{subject}}" + suffix, longSubject, sender, strings.Repeat("原", 200-utf8.RuneCountInString(suffix)) + suffix},
		{"prefix and suffix", "休假：{{subject}}" + suffix, longSubject, sender, "休假：" + strings.Repeat("原", 197-utf8.RuneCountInString(suffix)) + suffix},
		{"repeated subject", "{{subject}} / {{subject}}" + suffix, longSubject, sender, repeatedOriginal + " / " + repeatedOriginal + suffix},
		{"other variables", "{{sender}}{{subject}} | {{mailbox}} | {{endAt}}" + suffix, longSubject, sender, sender + strings.Repeat("原", 200-utf8.RuneCountInString(otherFields)) + " | " + mailbox + " | " + endAt + suffix},
		{"no subject budget", "{{subject}}{{sender}}" + longFixed, longSubject, sender, sender + longFixed},
		{"budget below occurrence count", "{{subject}}{{sender}}{{subject}}" + oneRuneRemaining, longSubject, strings.Repeat("s", 16) + "@sender.example", strings.Repeat("s", 16) + "@sender.example" + oneRuneRemaining},
		{"short subject", "{{subject}}" + suffix, "Meeting", sender, "Meeting" + suffix},
		{"exact boundary", "{{subject}}" + suffix, strings.Repeat("原", 200-utf8.RuneCountInString(suffix)), sender, strings.Repeat("原", 200-utf8.RuneCountInString(suffix)) + suffix},
		{"fixed subject", strings.Repeat("假", 200), longSubject, sender, strings.Repeat("假", 200)},
		{"single replacement pass", "{{subject}}" + suffix, "Meeting {{sender}}", sender, "Meeting {{sender}}" + suffix},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s := vacationSettings{Subject: tc.template, Body: "Original: {{subject}}", EndAt: endAt}
			if err := s.validate(); err != nil {
				t.Fatalf("valid template rejected: %v", err)
			}
			reply := s.replyTo(storedMessage{Subject: tc.original}, mailbox, tc.sender, time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC))
			if reply.Subject != tc.want {
				t.Errorf("subject = %q, want %q", reply.Subject, tc.want)
			}
			if !utf8.ValidString(reply.Subject) || utf8.RuneCountInString(reply.Subject) > 200 {
				t.Errorf("invalid subject length or encoding: %q", reply.Subject)
			}
			wantOriginal := tc.original
			if len([]rune(wantOriginal)) > 200 {
				wantOriginal = string([]rune(wantOriginal)[:200])
			}
			if reply.BodyText != "Original: "+wantOriginal {
				t.Errorf("body = %q, want original subject with its existing limit", reply.BodyText)
			}
		})
	}
}

func TestVacationLongSubjectLocalDelivery(t *testing.T) {
	a, ts, admin := vacationFixture(t)
	_, from := defaultAdminUserAndMailbox(t, a)
	const password = "VacationSubject42!"
	to := createTestMailbox(t, admin, from.DomainID, "subject-away", "Subject Away", password, nil)
	away := loginAs(t, ts, to.Address, password)
	const suffix = "（休假中，下周一回复）"
	settings := vacationSettings{Enabled: true, Subject: "{{subject}}" + suffix, Body: "Original: {{subject}}"}
	var saved vacationSettings
	if code := away.do("POST", vacationPath, settings, &saved); code != 200 {
		t.Fatalf("save vacation settings: %d", code)
	}
	root := t.TempDir()
	a.updateConfig(func(cfg *Config) { cfg.SMTPHost = ""; cfg.MaildirRoot = root })
	original := strings.Repeat("原", 200)
	var sent MailMessage
	if code := admin.do("POST", "/api/mail/send", map[string]any{
		"mailboxId": from.ID, "to": []string{to.Address}, "subject": original, "text": "Meeting request",
	}, &sent); code != 201 {
		t.Fatalf("send incoming message: %d", code)
	}
	var subject, body, path string
	if err := a.db.QueryRow(`SELECT subject,body_text,raw_path FROM messages WHERE mailbox_id=? AND from_addr=?`, from.ID, to.Address).Scan(&subject, &body, &path); err != nil {
		t.Fatal(err)
	}
	want := strings.Repeat("原", 200-utf8.RuneCountInString(suffix)) + suffix
	if subject != want || body != "Original: "+original {
		t.Errorf("delivered reply subject=%q body=%q, want subject=%q and full original in body", subject, body, want)
	}
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	raw, err := mail.ReadMessage(f)
	if err != nil {
		t.Fatal(err)
	}
	headerSubject, err := new(mime.WordDecoder).DecodeHeader(raw.Header.Get("Subject"))
	if err != nil || headerSubject != want {
		t.Errorf("Maildir subject = %q, want %q, err=%v", headerSubject, want, err)
	}
	checkVacationCount(t, a, 1, "SELECT count(*) FROM vacation_replies")
	checkVacationCount(t, a, 1, "SELECT count(*) FROM messages WHERE mailbox_id=? AND subject=?", to.ID, original)
	var after vacationSettings
	if code := away.do("GET", vacationPath, nil, &after); code != 200 || after != saved {
		t.Errorf("settings changed after delivery: code=%d got=%+v want=%+v", code, after, saved)
	}
}
