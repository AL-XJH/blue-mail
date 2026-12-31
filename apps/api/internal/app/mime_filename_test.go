package app

import (
	"bytes"
	"io"
	"mime"
	"mime/multipart"
	netmail "net/mail"
	"net/textproto"
	"strings"
	"testing"
	"time"
)

func TestBuildMIMEAttachmentFilenameQuotedPairsRoundTrip(t *testing.T) {
	for _, filename := range []string{`report "final" \2026.txt`, `report "final" \\2026.txt`, `report "final".txt`, `notes\sample.txt`, `附件「最终版」.txt`, "payload.txt"} {
		t.Run(filename, func(t *testing.T) {
			content := []byte{0, 1, 2, 0xff, 's', 'y', 'n', 't', 'h', 'e', 't', 'i', 'c'}
			raw, err := BuildMIME(MIMEMessage{From: "sender@example.test", To: []string{"recipient@example.test"}, Subject: "Synthetic quoted filename",
				Text: "Synthetic body", Date: time.Date(2026, 10, 29, 8, 0, 0, 0, time.UTC), MessageID: "<filename@example.test>",
				Attachments: []AttachmentInput{{Filename: filename, ContentType: "application/octet-stream", decodedContent: content, contentDecoded: true}}})
			if err != nil {
				t.Fatal(err)
			}
			assertBackupMIMEFilename(t, raw, filename)
			parser := App{policy: NewHTMLPolicy()}
			parser.setNow(time.Now)
			message, attachments, err := parser.parseMaildirMessage(raw, "unused@example.test")
			if err != nil || message.Subject != "Synthetic quoted filename" || message.BodyText != "Synthetic body" || len(attachments) != 1 {
				t.Fatal("MIME parser failed after quoted-pair encoding", err)
			}
			// Incoming MIME parsing intentionally applies the platform's basename
			// rule. Do not weaken that path-sanitization rule for Windows tests.
			if attachments[0].Filename != sanitizeAttachmentFilename(filename) {
				t.Fatalf("attachment filename changed: got %q want %q", attachments[0].Filename, sanitizeAttachmentFilename(filename))
			}
			actual, err := attachments[0].contentBytes()
			if err != nil || !bytes.Equal(actual, content) {
				t.Fatal("quoted filename changed attachment bytes", err)
			}
		})
	}
}

func TestBuildMIMEFoldsLongAttachmentFilenameParameters(t *testing.T) {
	// Include a legacy name longer than today's upload limit and mixed-width UTF-8
	// so segment boundaries also exercise percent-escape handling.
	for _, filename := range []string{
		strings.Repeat("项目资料", 16) + ".pdf",
		strings.Repeat("é-档案📎", 36) + ".pdf",
		strings.Repeat("%20 a*'文📎", 24) + ".txt",
		strings.Repeat("abcdef", 200) + ".txt",
	} {
		raw, err := BuildMIME(MIMEMessage{
			From: "sender@example.test", To: []string{"recipient@example.test"}, Text: "body", Date: time.Now(),
			Attachments: []AttachmentInput{{Filename: filename, ContentType: "application/octet-stream", ContentBase64: "YQ=="}},
		})
		if err != nil {
			t.Fatal(err)
		}
		assertBackupMIMEFilename(t, raw, filename)
		for line := range strings.SplitSeq(string(raw), "\r\n") {
			if len(line) > 998 {
				t.Errorf("MIME header exceeds RFC 5322 limit: %d octets", len(line))
			}
			if (strings.Contains(line, "filename*") || strings.Contains(line, "name*")) && len(line) > 78 {
				t.Errorf("extended filename parameter exceeds recommended line length: %d octets", len(line))
			}
		}
	}
}

// Inspect both raw MIME parameters before the application's intentional basename
// sanitization. This proves full metadata survives even when Windows treats a
// backslash in an incoming filename as a path separator.
func assertBackupMIMEFilename(t *testing.T, raw []byte, expected string) {
	t.Helper()
	message, err := netmail.ReadMessage(bytes.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	_, params, err := mime.ParseMediaType(message.Header.Get("Content-Type"))
	if err != nil || params["boundary"] == "" {
		t.Fatal("top-level MIME boundary missing", err)
	}
	reader := multipart.NewReader(message.Body, params["boundary"])
	count := 0
	for {
		part, err := reader.NextPart()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		if part.Header.Get("Content-Disposition") != "" {
			count++
			for _, field := range []struct{ header, parameter string }{{"Content-Disposition", "filename"}, {"Content-Type", "name"}} {
				_, values, err := mime.ParseMediaType(part.Header.Get(field.header))
				if err != nil || decodeMIMEHeader(values[field.parameter]) != expected {
					t.Fatalf("%s lost original filename: got %q want %q error=%v", field.header, values[field.parameter], expected, err)
				}
			}
		}
		part.Close()
	}
	if count != 1 {
		t.Fatalf("expected one attachment, got %d", count)
	}
}

func TestMailParsePreservesUnnamedAttachments(t *testing.T) {
	a := newTestApp(t)
	_, mb := defaultAdminUserAndMailbox(t, a)
	raw := strings.Join([]string{
		"From: sender@example.test", "Content-Type: multipart/mixed; boundary=parts", "",
		"--parts", "Content-Type: text/plain", "", "body",
		"--parts", "Content-Type: text/plain", "Content-Disposition: attachment", "", "note",
		"--parts", "Content-Type: text/calendar", "Content-Disposition: attachment", "", "event",
		"--parts", "Content-Type: application/octet-stream", "Content-Disposition: attachment", "", "",
		"--parts", "Content-Type: application/pdf", `Content-Disposition: attachment; filename="///"`, "", "pdf",
		"--parts--", ""}, "\r\n")
	msg, files, err := a.parseMaildirMessage([]byte(raw), mb.Address)
	if err != nil || msg.BodyText != "body" || len(files) != 4 {
		t.Fatalf("body=%q attachments=%d err=%v", msg.BodyText, len(files), err)
	}
	msg.MailboxID = mb.ID
	msg.FolderID = reconcileTestFolder(t, a, mb.ID, "Inbox", "inbox")
	id, err := a.insertMessage(t.Context(), msg, files)
	if err != nil {
		t.Fatal(err)
	}
	stored, err := a.attachmentInputsForMessageRaw(t.Context(), id)
	if err != nil || len(stored) != 4 {
		t.Fatalf("stored=%d err=%v", len(stored), err)
	}
	want := map[string]string{"text/plain": "note", "text/calendar": "event", "application/octet-stream": "", "application/pdf": "pdf"}
	for _, part := range stored {
		content, err := part.contentBytes()
		expected, ok := want[part.ContentType]
		if err != nil || !ok || part.Filename != "attachment.bin" || string(content) != expected {
			t.Errorf("part %s %q content=%q err=%v", part.ContentType, part.Filename, content, err)
		}
		delete(want, part.ContentType)
	}
}

func TestMailParseCountsPartiallyDecodedAttachment(t *testing.T) {
	header := textproto.MIMEHeader{}
	header.Set("Content-Type", "application/octet-stream")
	header.Set("Content-Transfer-Encoding", "base64")
	header.Set("Content-Disposition", "attachment")
	var p parsedMail
	if err := parseMailPart(header, strings.NewReader("YWJj!!!!"), &p); err != nil || p.DroppedParts != 1 || len(p.Attachments) != 0 {
		t.Fatalf("parsed=%+v err=%v", p, err)
	}
}

func TestMailParseCalendarContactsAndForwardedMail(t *testing.T) {
	parser := App{policy: NewHTMLPolicy()}
	parser.setNow(time.Now)
	const event = "BEGIN:VCALENDAR\r\nMETHOD:REQUEST\r\nEND:VCALENDAR"
	const card = "BEGIN:VCARD\r\nFN:Alice\r\nEND:VCARD"
	const forwarded = "Subject: Forwarded\r\n\r\nNested body"
	raw := strings.Join([]string{
		"From: sender@example.test", "Content-Type: multipart/mixed; boundary=parts", "",
		"--parts", "Content-Type: multipart/alternative; boundary=alt", "",
		"--alt", "Content-Type: text/plain", "", "Meeting",
		"--alt", "Content-Type: text/calendar; method=REQUEST; charset=utf-8", "", event, "--alt--",
		"--parts", "Content-Type: text/x-vcard", "Content-Disposition: inline", "", card,
		"--parts", "Content-Type: message/rfc822", "", forwarded,
		"--parts", "Content-Type: text/calendar; name=updated.ics", "", event,
		"--parts", "Content-Type: text/calendar", "", "",
		"--parts", "Content-Type: text/calendar", "Content-Transfer-Encoding: base64", "", "YWJj!!!!",
		"--parts--", ""}, "\r\n")
	msg, files, err := parser.parseMaildirMessage([]byte(raw), "owner@example.test")
	if err != nil || msg.BodyText != "Meeting" || len(files) != 4 {
		t.Fatalf("body=%q attachments=%d err=%v", msg.BodyText, len(files), err)
	}
	for i, want := range []struct{ name, content string }{{"invite.ics", event}, {"contact.vcf", card}, {"message.eml", forwarded}, {"updated.ics", event}} {
		got, err := files[i].contentBytes()
		if err != nil || files[i].Filename != want.name || string(got) != want.content {
			t.Fatalf("part %d name=%q content=%q err=%v", i, files[i].Filename, got, err)
		}
	}
}

func TestBuildMIMEPreservesTextAttachmentsWithContentID(t *testing.T) {
	parser := App{policy: NewHTMLPolicy()}
	parser.setNow(time.Now)
	for _, mediaType := range []string{"text/plain", "text/html"} {
		t.Run(mediaType, func(t *testing.T) {
			const payload = "not the body"
			const cid = "file@example.test"
			raw, err := BuildMIME(MIMEMessage{From: "sender@example.test", To: []string{"recipient@example.test"}, Date: time.Now(), Attachments: []AttachmentInput{{Filename: "note", ContentType: mediaType + "; charset=utf-8", ContentID: cid, decodedContent: []byte(payload), contentDecoded: true}}})
			if err != nil {
				t.Fatal(err)
			}
			msg, files, err := parser.parseMaildirMessage(raw, "recipient@example.test")
			if err != nil || msg.BodyText != "" || msg.BodyHTML != "" || len(files) != 1 {
				t.Fatalf("text=%q html=%q files=%d err=%v", msg.BodyText, msg.BodyHTML, len(files), err)
			}
			content, err := files[0].contentBytes()
			if err != nil || string(content) != payload || files[0].ContentID != cid || files[0].ContentType != mediaType || files[0].Filename != "note" {
				t.Fatalf("attachment=%+v content=%q err=%v", files[0], content, err)
			}
		})
	}
}

func TestMailParseKeepsAttachmentsOutOfBody(t *testing.T) {
	parser := App{policy: NewHTMLPolicy()}
	parser.setNow(time.Now)
	for _, tc := range []struct{ name, media, disposition, content, filename string }{
		{"bad disposition parameter", "text/plain", "attachment; filename=report 2026.txt", "private notes", "attachment.bin"},
		{"bad media parameter", "application/pdf; name=report 2026.pdf", "", "pdf data", "attachment.bin"},
		{"conflicting filenames", "text/plain", "ATTACHMENT; filename=one; filename=two", "private notes", "attachment.bin"},
		{"conflicting type parameters", "application/pdf; name=a.pdf; name=b.pdf", "", "pdf data", "attachment.bin"},
		{"conflicting multipart disposition", "multipart/mixed; boundary=inner", "attachment; filename=a; filename=b", "--inner\r\nContent-Type: text/plain\r\n\r\nprivate notes\r\n--inner--", "attachment.bin"},
		{"attached multipart", "multipart/alternative; boundary=inner", "attachment; filename=parts.mime", "--inner\r\nContent-Type: text/plain\r\n\r\nprivate notes\r\n--inner--", "parts.mime"},
		{"unquoted spaces", "text/plain", "inline; filename=report 2026.txt", "private notes", "attachment.bin"},
		{"invalid extended name", "text/html; NaMe*=utf-8''report%XX.html", "", "<p>private notes</p>", "attachment.bin"},
		{"ambiguous name", "text/plain; name=a.txt; name=b.txt", "", "private notes", "attachment.bin"},
		{"unsupported filename charset", "text/plain", "inline; FILENAME*=unknown''text.txt", "private notes", "attachment.bin"},
		{"ambiguous multipart name", "multipart/mixed; boundary=inner", "inline; filename=a; filename=b", "--inner\r\nContent-Type: text/plain\r\n\r\nprivate notes\r\n--inner--", "attachment.bin"},
		{"named inline text", "text/plain", "inline; filename=notes.txt", "private notes", "notes.txt"},
		{"legacy named HTML", "text/html; name=report.html", "", "<p>private notes</p>", "report.html"},
		{"named multipart", "multipart/alternative; boundary=inner; name=parts.mime", "", "--inner\r\nContent-Type: text/plain\r\n\r\nprivate notes\r\n--inner--", "parts.mime"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			raw := strings.Join([]string{"From: sender@example.test", "Content-Type: multipart/mixed; boundary=outer", "", "--outer", "Content-Type: " + tc.media, "Content-Disposition: " + tc.disposition, "", tc.content, "--outer", "Content-Type: text/plain", "", "visible body", "--outer--", ""}, "\r\n")
			msg, files, err := parser.parseMaildirMessage([]byte(raw), "owner@example.test")
			if err != nil || msg.BodyText != "visible body" || len(files) != 1 {
				t.Fatalf("text=%q attachments=%d err=%v", msg.BodyText, len(files), err)
			}
			data, err := files[0].contentBytes()
			if err != nil || string(data) != tc.content || files[0].Filename != tc.filename || files[0].ContentType != strings.Split(tc.media, ";")[0] {
				t.Errorf("type=%s bytes=%q err=%v", files[0].ContentType, data, err)
			}
		})
	}
}

func TestMailParseDigestPreservesImplicitMessageAttachments(t *testing.T) {
	const first = "From: first@example.test\r\nSubject: First\r\n\r\nPrivate text"
	const second = "From: second@example.test\r\nSubject: Second\r\n\r\nNext body"
	raw := strings.Join([]string{
		"From: digest@example.test", "Content-Type: multipart/mixed; boundary=outer", "",
		"--outer", "Content-Type: multipart/digest; boundary=inner", "",
		"--inner", "", first,
		"--inner", "Content-Disposition: attachment; filename=second.eml", "", second,
		"--inner", "Content-Type: text/plain; charset=utf-8", "", "Digest summary", "--inner--",
		"--outer", "Content-Type: application/pdf; name=report.pdf", "", "pdf", "--outer--", "",
	}, "\r\n")
	msg, files, err := parseExternalIMAPRawForSnippet([]byte(raw))
	if err != nil || msg.BodyText != "Digest summary" || msg.Snippet != "Digest summary" || len(files) != 3 {
		t.Fatalf("text=%q snippet=%q files=%d err=%v", msg.BodyText, msg.Snippet, len(files), err)
	}
	for i, want := range []struct{ name, media, body string }{{"message.eml", "message/rfc822", first}, {"second.eml", "message/rfc822", second}, {"report.pdf", "application/pdf", "pdf"}} {
		data, err := files[i].contentBytes()
		if err != nil || string(data) != want.body || files[i].Filename != want.name || files[i].ContentType != want.media {
			t.Errorf("part %d name=%q type=%q data=%q err=%v", i, files[i].Filename, files[i].ContentType, data, err)
		}
	}
	plain, files, err := parseExternalIMAPRawForSnippet([]byte("Content-Type: multipart/mixed; boundary=normal\r\n\r\n--normal\r\n\r\nPlain\r\n--normal--\r\n"))
	if err != nil || plain.BodyText != "Plain" || len(files) != 0 {
		t.Errorf("mixed text=%q files=%d err=%v", plain.BodyText, len(files), err)
	}
}

func TestParseRelatedMIMEResourcesDoNotSupplyBody(t *testing.T) {
	for _, tc := range []struct {
		name, start   string
		resourceFirst bool
	}{
		{name: "default root"},
		{name: "start selects later root", start: `; start="<root@example.test>"`, resourceFirst: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := []string{"--parts", "Content-Type: text/html", "Content-ID: <root@example.test>", "", "<p>Visible message</p>"}
			resource := []string{"--parts", "Content-Type: text/plain", "Content-ID: <resource@example.test>", "Content-Disposition: inline; filename=resource.txt", "", "Resource text"}
			lines := []string{"Content-Type: multipart/related; boundary=parts" + tc.start, ""}
			if tc.resourceFirst {
				root, resource = resource, root
			}
			lines = append(lines, root...)
			lines = append(lines, resource...)
			lines = append(lines, "--parts--", "")
			msg, files, err := parseExternalIMAPRawForSnippet([]byte(strings.Join(lines, "\r\n")))
			if err != nil || msg.BodyText != "Visible message" || !strings.Contains(msg.BodyHTML, "Visible message") {
				t.Fatalf("body text=%q html=%q err=%v", msg.BodyText, msg.BodyHTML, err)
			}
			if len(files) != 1 || files[0].Filename != "resource.txt" || files[0].ContentID != "resource@example.test" || string(files[0].decodedContent) != "Resource text" {
				t.Fatalf("related resource lost: %+v", files)
			}
		})
	}
}

func TestParseRelatedMIMEBodyWithAttachmentDisposition(t *testing.T) {
	const text = "Visible related body"
	const html = "<p>" + text + "</p><img src=\"cid:logo@example.test\">"
	const start = "; start=\"<root@example.test>\""
	for _, tc := range []struct {
		name, start, rootType, filename, body string
		resourceFirst                         bool
	}{
		{"explicit HTML root", start, "text/html", "body.html", html, true},
		{"implicit HTML root", "", "text/html", "body.html", html, false},
		{"multipart root", start, "multipart/alternative; boundary=body", "body.mime", strings.Join([]string{
			"--body", "Content-Type: text/plain", "", text,
			"--body", "Content-Type: text/html", "", html, "--body--",
		}, "\r\n"), true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := []string{"--related", "Content-Type: " + tc.rootType, "Content-ID: <root@example.test>",
				"Content-Disposition: attachment; filename=" + tc.filename, "", tc.body}
			logo := []string{"--related", "Content-Type: image/png", "Content-ID: <logo@example.test>",
				"Content-Disposition: attachment; filename=logo.png", "", "logo"}
			lines := []string{"Content-Type: multipart/mixed; boundary=mixed", "",
				"--mixed", "Content-Type: multipart/related; boundary=related" + tc.start, ""}
			if tc.resourceFirst {
				lines = append(lines, logo...)
				lines = append(lines, root...)
			} else {
				lines = append(lines, root...)
				lines = append(lines, logo...)
			}
			lines = append(lines, "--related--", "--mixed", "Content-Type: text/html",
				"Content-Disposition: attachment; filename=notes.html", "", "<p>Separate download</p>", "--mixed--", "")
			raw := []byte(strings.Join(lines, "\r\n"))
			parser := App{policy: imapSnippetPolicy()}
			msg, files, err := parser.parseMaildirMessage(raw, "")
			if err != nil || msg.BodyText != text || msg.Snippet != text || !strings.Contains(msg.BodyHTML, html) {
				t.Errorf("text=%q snippet=%q HTML=%q err=%v", msg.BodyText, msg.Snippet, msg.BodyHTML, err)
			}
			if len(files) != 2 || files[0].Filename != "logo.png" || files[0].ContentID != "logo@example.test" ||
				string(files[0].decodedContent) != "logo" || files[1].Filename != "notes.html" ||
				string(files[1].decodedContent) != "<p>Separate download</p>" {
				t.Errorf("want logo and separate HTML download, got %d attachments", len(files))
			}
			for _, selection := range []mimeSelection{mimeHTMLOnly, mimeHTMLWithCID} {
				got, err := parser.imageRepairParts(raw, selection)
				if err != nil || !strings.Contains(got.HTML, html) {
					t.Errorf("selection=%d HTML=%q err=%v", selection, got.HTML, err)
				}
				if (selection == mimeHTMLOnly && len(got.Attachments) != 0) ||
					(selection == mimeHTMLWithCID && (len(got.Attachments) != 1 || got.Attachments[0].ContentID != "logo@example.test")) {
					t.Errorf("selection=%d got %d attachments", selection, len(got.Attachments))
				}
			}
		})
	}
}

func TestMailParseUnnamedCalendarVariants(t *testing.T) {
	for _, event := range []string{"\ufeffBEGIN:VCALENDAR\r\nEND:VCALENDAR", "begin:vcalendar\r\nend:vcalendar", "\ufeffBeGiN:VCalendar\r\nEnd:VCalendar"} {
		raw := strings.Join([]string{"Content-Type: multipart/alternative; boundary=parts", "", "--parts", "Content-Type: text/plain", "", "Meeting", "--parts", "Content-Type: text/calendar; method=REQUEST; charset=utf-8", "", event, "--parts--", ""}, "\r\n")
		msg, files, err := parseExternalIMAPRawForSnippet([]byte(raw))
		if err != nil || msg.BodyText != "Meeting" || len(files) != 1 || files[0].Filename != "invite.ics" || string(files[0].decodedContent) != event {
			t.Errorf("event=%q text=%q files=%v err=%v", event, msg.BodyText, files, err)
		}
	}
}

func TestMailParseIgnoresFilenameTextInsideQuotedParameter(t *testing.T) {
	raw := strings.Join([]string{"Content-Type: multipart/mixed; boundary=parts", "", "--parts",
		`Content-Type: text/plain; description="notes; name=not-a-file"`,
		`Content-Disposition: inline; title="one \"two; filename=not-a-file"`,
		"", "visible message", "--parts--", ""}, "\r\n")
	msg, files, err := parseExternalIMAPRawForSnippet([]byte(raw))
	if err != nil || msg.BodyText != "visible message" || len(files) != 0 {
		t.Fatalf("body=%q files=%v err=%v", msg.BodyText, files, err)
	}
}

func TestMailLegacyExtendedAttachmentNames(t *testing.T) {
	for _, tc := range []struct{ name, media, disposition, want string }{
		{"GB2312 before ASCII fallback", "text/plain; name=legacy.txt", "attachment; filename=backup.txt; filename*=GB2312'zh'%D6%D0%CE%C4+1.txt", "中文+1.txt"},
		{"Latin-1 in type", "text/plain; NAME*=ISO-8859-1''caf%E9.txt", "inline", "café.txt"},
		{"folded split character", "text/plain", "attachment; filename*2=.txt;\r\n filename*0*=gbk''%D6; filename*1*=%D0%CE%C4", "中文.txt"},
		{"quoted path", "text/plain", `attachment; filename*="gbk''..%5C%D6%D0%CE%C4%0A.txt"`, "中文.txt"},
		{"quoted decoy", "text/plain", `attachment; title="x; filename*=gbk''%D6%D0"; filename=actual.txt`, "actual.txt"},
		{"invalid escape", "text/plain", "attachment; filename*=gbk''%ZZ.txt; filename=backup.txt", "backup.txt"},
		{"split unknown", "text/plain", "attachment; filename*0*=unknown''%D6; filename*1=.txt", "attachment.bin"},
		{"missing segment", "text/plain", "attachment; filename=backup.txt; filename*0*=gbk''%D6%D0; filename*2=.txt", "backup.txt"},
		{"collision", "text/plain", "attachment; filename*=gbk''%D6%D0; filename*=gbk''%CE%C4", "attachment.bin"},
		{"literal encoded word", "text/plain", "attachment; filename*=UTF-8''%3D%3Futf-8%3FQ%3Fnotes%3F%3D.txt", "=?utf-8?Q?notes?=.txt"},
		{"plain continuations", "text/plain", `attachment; filename*0="=?utf-8?Q?notes?="; filename*1=.txt`, "notes.txt"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			raw := strings.Join([]string{"Content-Type: multipart/mixed; boundary=parts", "", "--parts", "Content-Type: " + tc.media, "Content-Disposition: " + tc.disposition, "", "file bytes", "--parts", "Content-Type: text/plain", "", "body", "--parts--", ""}, "\r\n")
			msg, files, err := parseExternalIMAPRawForSnippet([]byte(raw))
			if err != nil || msg.BodyText != "body" || len(files) != 1 {
				t.Fatalf("text=%q files=%d err=%v", msg.BodyText, len(files), err)
			}
			data, err := files[0].contentBytes()
			if err != nil || string(data) != "file bytes" || files[0].Filename != tc.want {
				t.Errorf("filename=%q want %q data=%q err=%v", files[0].Filename, tc.want, data, err)
			}
		})
	}
}

func BenchmarkMIMEFilenameHeaders(b *testing.B) {
	for _, tc := range []struct{ name, filename string }{
		{"simple", "invoice.pdf"},
		{"unicode", strings.Repeat("合同 50%📎", 12) + ".pdf"},
		{"legacy", strings.Repeat("abcdef", 200) + ".txt"},
	} {
		b.Run(tc.name, func(b *testing.B) {
			m := MIMEMessage{Text: "hello", Attachments: []AttachmentInput{{Filename: tc.filename, ContentType: "application/octet-stream", contentDecoded: true}}}
			for b.Loop() {
				if _, err := BuildMIME(m); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}
