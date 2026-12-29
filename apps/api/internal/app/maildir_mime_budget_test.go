package app

import (
	"bytes"
	"fmt"
	"mime/multipart"
	"net/textproto"
	"strings"
	"testing"
	"time"
)

func TestParseMailPartSkipsDeepMultipartNesting(t *testing.T) {
	header, body := nestedMultipartForTest(maxMIMEMultipartDepth+2, "synthetic deep body")
	var parsed parsedMail
	if err := parseMailPart(header, strings.NewReader(body), &parsed); err != nil {
		t.Fatal(err)
	}
	if parsed.Text != "" {
		t.Fatalf("deeply nested body was parsed: %q", parsed.Text)
	}

	header, body = nestedMultipartForTest(3, "synthetic shallow body")
	parsed = parsedMail{}
	if err := parseMailPart(header, strings.NewReader(body), &parsed); err != nil {
		t.Fatal(err)
	}
	if parsed.Text != "synthetic shallow body" {
		t.Fatalf("shallow body = %q", parsed.Text)
	}
}

func TestParseMailPartEnforcesPartBudget(t *testing.T) {
	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	for i := 0; i < maxMIMEParts+5; i++ {
		part, err := mw.CreatePart(textproto.MIMEHeader{
			"Content-Type":        {"application/octet-stream"},
			"Content-Disposition": {fmt.Sprintf(`attachment; filename="part-%d.bin"`, i)},
		})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := part.Write([]byte("synthetic")); err != nil {
			t.Fatal(err)
		}
	}
	if err := mw.Close(); err != nil {
		t.Fatal(err)
	}

	header := textproto.MIMEHeader{
		"Content-Type": {fmt.Sprintf(`multipart/mixed; boundary="%s"`, mw.Boundary())},
	}
	var parsed parsedMail
	if err := parseMailPart(header, &body, &parsed); err != nil {
		t.Fatal(err)
	}
	if len(parsed.Attachments) != maxMIMEParts {
		t.Fatalf("attachments = %d, want %d", len(parsed.Attachments), maxMIMEParts)
	}
}

func nestedMultipartForTest(depth int, leaf string) (textproto.MIMEHeader, string) {
	body := leaf
	contentType := `text/plain; charset="utf-8"`
	for i := 0; i < depth; i++ {
		boundary := fmt.Sprintf("nested-boundary-%d", i)
		body = fmt.Sprintf("--%s\r\nContent-Type: %s\r\n\r\n%s\r\n--%s--\r\n", boundary, contentType, body, boundary)
		contentType = fmt.Sprintf(`multipart/mixed; boundary="%s"`, boundary)
	}
	return textproto.MIMEHeader{"Content-Type": {contentType}}, body
}

func TestParseMailPartEnforcesAggregateDecodedByteBudget(t *testing.T) {
	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	for i, content := range []string{"1234", "5678", "9"} {
		part, err := mw.CreatePart(textproto.MIMEHeader{
			"Content-Type":        {"application/octet-stream"},
			"Content-Disposition": {fmt.Sprintf(`attachment; filename="part-%d.bin"`, i)},
		})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := part.Write([]byte(content)); err != nil {
			t.Fatal(err)
		}
	}
	if err := mw.Close(); err != nil {
		t.Fatal(err)
	}
	header := textproto.MIMEHeader{"Content-Type": {fmt.Sprintf(`multipart/mixed; boundary="%s"`, mw.Boundary())}}
	partsRemaining := maxMIMEParts
	bytesRemaining := int64(5)
	var parsed parsedMail
	if err := parseMailPartDepth(header, &body, &parsed, 0, &partsRemaining, &bytesRemaining, false, false); err != nil {
		t.Fatal(err)
	}
	if len(parsed.Attachments) != 1 || string(parsed.Attachments[0].decodedContent) != "1234" || parsed.DroppedParts != 2 || bytesRemaining != 0 {
		t.Fatalf("attachments=%d dropped=%d remaining=%d", len(parsed.Attachments), parsed.DroppedParts, bytesRemaining)
	}
}

func BenchmarkParseMIMEDuplicateAlternatives(b *testing.B) {
	var raw bytes.Buffer
	mw := multipart.NewWriter(&raw)
	for _, body := range []string{"primary body", strings.Repeat("redundant alternative\r\n", 1<<18)} {
		part, err := mw.CreatePart(textproto.MIMEHeader{"Content-Type": {"text/plain"}})
		if err != nil {
			b.Fatal(err)
		}
		if _, err := fmt.Fprint(part, body); err != nil {
			b.Fatal(err)
		}
	}
	if err := mw.Close(); err != nil {
		b.Fatal(err)
	}
	header := textproto.MIMEHeader{"Content-Type": {fmt.Sprintf("multipart/alternative; boundary=%s", mw.Boundary())}}
	b.SetBytes(int64(raw.Len()))
	b.ReportAllocs()
	for b.Loop() {
		var parsed parsedMail
		if err := parseMailPart(header, bytes.NewReader(raw.Bytes()), &parsed); err != nil || parsed.Text != "primary body" || parsed.DroppedParts != 0 {
			b.Fatalf("text=%q dropped=%d err=%v", parsed.Text, parsed.DroppedParts, err)
		}
	}
}

func TestParseMIMEDuplicateAlternativesPreserveByteBudget(t *testing.T) {
	for _, tc := range []struct {
		name, encoded string
		budget        int64
		wantRemaining int64
		wantDropped   int
	}{
		{"valid", "YWJjZA==", 6, 2, 0},
		{"oversized", "YWJjZA==", 3, 0, 1},
		{"invalid", "!", 6, 6, 1},
		{"partially decodable", "YWJj!!!!", 6, 3, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			parsed := parsedMail{Text: "already selected"}
			header := textproto.MIMEHeader{"Content-Type": {"text/plain"}, "Content-Transfer-Encoding": {"base64"}}
			parts, remaining := maxMIMEParts, tc.budget
			if err := parseMailPartDepth(header, strings.NewReader(tc.encoded), &parsed, 0, &parts, &remaining, false, true); err != nil {
				t.Fatal(err)
			}
			if parsed.Text != "already selected" || parsed.DroppedParts != tc.wantDropped || remaining != tc.wantRemaining || len(parsed.Attachments) != 0 {
				t.Fatalf("result=%+v remaining=%d, want dropped=%d remaining=%d", parsed, remaining, tc.wantDropped, tc.wantRemaining)
			}
		})
	}
}

func TestParseMailPartBase64HorizontalWhitespace(t *testing.T) {
	header := textproto.MIMEHeader{"Content-Type": {"multipart/mixed; boundary=parts"}}
	body := strings.Join([]string{
		"--parts", "Content-Type: text/plain", "Content-Transfer-Encoding: base64", "",
		" \tSGVs \t", " bG8= ",
		"--parts", "Content-Type: application/octet-stream; name=data.bin", "Content-Transfer-Encoding: base64", "",
		strings.Repeat(" \t", 2048), "AA E\tC /w==\t",
		"--parts", "Content-Disposition: attachment; filename=invalid.bin", "Content-Transfer-Encoding: base64", "", "YWJj ! ! ! !",
		"--parts--", "",
	}, "\r\n")
	for _, tc := range []struct {
		budget         int64
		files, dropped int
	}{
		{8, 0, 2}, {9, 1, 1}, {12, 1, 1},
	} {
		budget := tc.budget
		parts, remaining := maxMIMEParts, budget
		var parsed parsedMail
		if err := parseMailPartDepth(header, strings.NewReader(body), &parsed, 0, &parts, &remaining, false, true); err != nil {
			t.Fatal(err)
		}
		if parsed.Text != "Hello" || remaining != 0 || len(parsed.Attachments) != tc.files || parsed.DroppedParts != tc.dropped {
			t.Fatalf("budget=%d remaining=%d text=%q attachments=%d dropped=%d", budget, remaining, parsed.Text, len(parsed.Attachments), parsed.DroppedParts)
		}
		if tc.files == 1 && !bytes.Equal(parsed.Attachments[0].decodedContent, []byte{0, 1, 2, 255}) {
			t.Errorf("attachment=%x", parsed.Attachments[0].decodedContent)
		}
	}
}

func BenchmarkParseMIMEBase64Attachment(b *testing.B) {
	data := bytes.Repeat([]byte{0, 1, 2, 255}, 1<<20)
	var encoded bytes.Buffer
	if err := writeBase64(&encoded, bytes.NewReader(data)); err != nil {
		b.Fatal(err)
	}
	header := textproto.MIMEHeader{"Content-Type": {"application/octet-stream; name=file.bin"}, "Content-Transfer-Encoding": {"base64"}}
	b.SetBytes(int64(len(data)))
	for b.Loop() {
		var parsed parsedMail
		if err := parseMailPart(header, bytes.NewReader(encoded.Bytes()), &parsed); err != nil || len(parsed.Attachments) != 1 || !bytes.Equal(parsed.Attachments[0].decodedContent, data) {
			b.Fatalf("parts=%d err=%v", len(parsed.Attachments), err)
		}
	}
}

func BenchmarkParseMIMEIgnoredText(b *testing.B) {
	body := strings.Repeat("<tag>unused</tag>\r\n", 1<<18)
	header := textproto.MIMEHeader{"Content-Type": {"text/xml; charset=utf-8"}}
	b.SetBytes(int64(len(body)))
	for b.Loop() {
		var parsed parsedMail
		if err := parseMailPart(header, strings.NewReader(body), &parsed); err != nil || len(parsed.Attachments) != 0 || parsed.DroppedParts != 0 {
			b.Fatal(err)
		}
	}
}

func BenchmarkParseMIMEManyAttachments(b *testing.B) {
	var raw bytes.Buffer
	mw := multipart.NewWriter(&raw)
	for i := 0; i < 100; i++ {
		part, err := mw.CreatePart(textproto.MIMEHeader{"Content-Type": {"application/octet-stream; name=sample.dat"}, "Content-Disposition": {"attachment; filename*=utf-8''report%20attachment.dat"}})
		if err != nil {
			b.Fatal(err)
		}
		if _, err := part.Write([]byte("test")); err != nil {
			b.Fatal(err)
		}
	}
	if err := mw.Close(); err != nil {
		b.Fatal(err)
	}
	header := textproto.MIMEHeader{"Content-Type": {"multipart/mixed; boundary=" + mw.Boundary()}}
	for b.Loop() {
		var parsed parsedMail
		if err := parseMailPart(header, bytes.NewReader(raw.Bytes()), &parsed); err != nil || len(parsed.Attachments) != 100 || parsed.Attachments[0].Filename != "report attachment.dat" {
			b.Fatalf("attachments=%d err=%v", len(parsed.Attachments), err)
		}
	}
}

func TestParseIgnoredMIMETextBudgetAndAttachmentExceptions(t *testing.T) {
	for _, tc := range []struct {
		name, mediaType, disposition, encoded string
		related                               bool
		budget, remaining                     int64
		dropped                               int
		filename                              string
	}{
		{"ignored", "text/xml", "", "YWJj", false, 5, 2, 0, ""},
		{"over budget", "text/xml", "", "YWJj", false, 2, 0, 1, ""},
		{"broken", "text/xml", "", "!!!!", false, 5, 5, 1, ""},
		{"partial", "text/xml", "", "YWJj!!!!", false, 5, 2, 0, ""},
		{"related", "text/xml", "", "YWJj", true, 5, 2, 0, "attachment.bin"},
		{"explicit", "text/xml", "attachment", "YWJj", false, 5, 2, 0, "attachment.bin"},
		{"filename fallback", "text/xml; name=data.xml", "inline; filename=a; filename=b", "YWJj", false, 5, 2, 0, "data.xml"},
		{"filename priority", "text/xml; name=data.xml", "inline; filename=other.xml", "YWJj", false, 5, 2, 0, "other.xml"},
		{"markdown over budget", "text/markdown", "", "YWJj", false, 2, 0, 1, ""},
		{"markdown attachment", "text/markdown", "attachment", "YWJj", false, 5, 2, 0, "notes.md"},
		{"markdown resource corrupt", "text/markdown", "", "YWJj!!!!", true, 5, 2, 1, ""},
		{"csv", "text/csv", "", "YWJj", false, 5, 2, 0, "report.csv"},
		{"tsv", "text/tab-separated-values", "inline", "YWJj", false, 5, 2, 0, "report.tsv"},
		{"csv over budget", "text/csv", "", "YWJj", false, 2, 0, 1, ""},
		{"tsv partial", "text/tab-separated-values", "", "YWJj!!!!", false, 5, 2, 1, ""},
		{"vcard", "text/x-vcard", "", "YWJj", false, 5, 2, 0, "contact.vcf"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			header := textproto.MIMEHeader{"Content-Type": {tc.mediaType}, "Content-Disposition": {tc.disposition}, "Content-Transfer-Encoding": {"base64"}}
			parts, remaining := maxMIMEParts, tc.budget
			var parsed parsedMail
			if err := parseMailPartDepth(header, strings.NewReader(tc.encoded), &parsed, 0, &parts, &remaining, tc.related, true); err != nil {
				t.Fatal(err)
			}
			if remaining != tc.remaining || parsed.DroppedParts != tc.dropped || parsed.Text != "" || parsed.HTML != "" || parsed.Markdown != "" {
				t.Fatalf("remaining=%d parsed=%+v", remaining, parsed)
			}
			if tc.filename == "" {
				if len(parsed.Attachments) != 0 {
					t.Fatal("unexpected attachment")
				}
			} else if len(parsed.Attachments) != 1 || parsed.Attachments[0].Filename != tc.filename || string(parsed.Attachments[0].decodedContent) != "abc" {
				t.Fatalf("attachments=%+v", parsed.Attachments)
			}
		})
	}
}

func TestMIMEBlankAlternativesDoNotHideLaterBody(t *testing.T) {
	raw := strings.Join([]string{
		"Content-Type: multipart/alternative; boundary=alt", "",
		"--alt", "Content-Type: text/plain; charset=utf-8", "Content-Transfer-Encoding: base64", "", "IAk=",
		"--alt", "Content-Type: text/html; charset=utf-8", "", "\ufeff  \t",
		"--alt", "Content-Type: text/plain; format=flowed", "", "first ", "body",
		"--alt", "Content-Type: text/html", "", "<p>visible</p>",
		"--alt", "Content-Type: text/plain", "", "late text",
		"--alt", "Content-Type: text/html", "", "<p>late HTML</p>",
		"--alt", "Content-Type: text/plain", "Content-Disposition: attachment; filename=spaces.txt", "", " \t",
		"--alt--", ""}, "\r\n")
	msg, files, err := parseExternalIMAPRawForSnippet([]byte(raw))
	if err != nil || msg.BodyText != "first body" || msg.Snippet != "first body" || msg.BodyHTML != "<p>visible</p>" {
		t.Fatalf("text=%q html=%q snippet=%q err=%v", msg.BodyText, msg.BodyHTML, msg.Snippet, err)
	}
	if len(files) != 1 || string(files[0].decodedContent) != " \t" {
		t.Fatalf("attachment changed: %+v", files)
	}
}

func migrationMIMEFixture(tb testing.TB, size int) []byte {
	tb.Helper()
	raw, err := BuildMIME(MIMEMessage{
		From: "sender@example.test", To: []string{"reader@example.test"},
		Text: "text alternative", HTML: "<p>Photo</p><script>unsafe()</script><img src=\"cid:logo@example.test\">",
		Attachments: []AttachmentInput{
			{Filename: "download.bin", ContentType: "application/octet-stream", decodedContent: make([]byte, size), contentDecoded: true},
			{Filename: "logo.png", ContentType: "image/png", ContentID: "logo@example.test", decodedContent: []byte("logo"), contentDecoded: true},
		},
	})
	if err != nil {
		tb.Fatal(err)
	}
	return raw
}

func TestImageMigrationKeepsOnlySelectedParts(t *testing.T) {
	a := &App{policy: NewHTMLPolicy()}
	raw := migrationMIMEFixture(t, 4096)
	a.setNow(time.Now)
	msg, files, err := a.parseMaildirMessage(raw, "")
	if err != nil || len(files) != 2 || msg.BodyText != "text alternative" || strings.Contains(msg.BodyHTML, "unsafe") || !strings.Contains(msg.BodyHTML, "cid:logo@example.test") {
		t.Fatalf("ordinary parse: %q files=%d err=%v", msg.BodyHTML, len(files), err)
	}
	for _, mode := range []mailPartSelection{mailHTMLOnly, mailHTMLAndCID} {
		body, parts, err := a.parseImageMigration(raw, mode)
		if err != nil || body != msg.BodyHTML {
			t.Fatalf("mode=%d body=%q err=%v", mode, body, err)
		}
		if mode == mailHTMLOnly && len(parts) != 0 {
			t.Fatal("retained attachments during data URI migration")
		}
		if mode == mailHTMLAndCID && (len(parts) != 1 || parts[0].ContentID != "logo@example.test" || string(parts[0].decodedContent) != "logo") {
			t.Fatal("wrong CID parts")
		}
	}
}

func TestImageMigrationChargesDiscardedParts(t *testing.T) {
	header := textproto.MIMEHeader{"Content-Type": {"multipart/mixed; boundary=b"}}
	body := strings.Join([]string{"--b", "Content-Type: application/octet-stream; name=x.bin", "Content-Transfer-Encoding: base64", "", "YWJjZA==", "--b", "Content-Type: text/plain", "", "abc", "--b", "Content-Type: text/html", "", "<p>x</p>", "--b--", ""}, "\r\n")
	for _, mode := range []mailPartSelection{mailHTMLOnly, mailHTMLAndCID} {
		for _, budget := range []int64{14, 15} {
			parts, remaining := maxMIMEParts, budget
			parsed := parsedMail{selection: mode}
			if err := parseMailPartDepth(header, strings.NewReader(body), &parsed, 0, &parts, &remaining, false, true); err != nil {
				t.Fatal(err)
			}
			if remaining != 0 || len(parsed.Attachments) != 0 || parsed.Text != "" || (budget == 14 && (parsed.HTML != "" || parsed.DroppedParts != 1)) || (budget == 15 && (parsed.HTML != "<p>x</p>" || parsed.DroppedParts != 0)) {
				t.Fatalf("mode=%d budget=%d remaining=%d result=%+v", mode, budget, remaining, parsed)
			}
		}
	}
}

func BenchmarkImageMigrationMIME(b *testing.B) {
	a := &App{policy: NewHTMLPolicy()}
	a.setNow(time.Now)
	raw := migrationMIMEFixture(b, 4<<20)
	for _, tc := range []struct {
		name string
		mode mailPartSelection
		want int
	}{{"full", allMailParts, 2}, {"cid", mailHTMLAndCID, 1}, {"dataURI", mailHTMLOnly, 0}} {
		b.Run(tc.name, func(b *testing.B) {
			b.SetBytes(int64(len(raw)))
			for b.Loop() {
				var body string
				var files []AttachmentInput
				var err error
				if tc.mode == allMailParts {
					var msg storedMessage
					msg, files, err = a.parseMaildirMessage(raw, "")
					body = msg.BodyHTML
				} else {
					body, files, err = a.parseImageMigration(raw, tc.mode)
				}
				if err != nil || !strings.Contains(body, "cid:logo@example.test") || len(files) != tc.want {
					b.Fatalf("files=%d err=%v", len(files), err)
				}
			}
		})
	}
}
