package app

import (
	"bytes"
	"fmt"
	"mime/multipart"
	"net/textproto"
	"strings"
	"testing"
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
	preferred := strings.Repeat("redundant alternative\r\n", 1<<18)
	for _, body := range []string{"primary body", preferred} {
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
		if err := parseMailPart(header, bytes.NewReader(raw.Bytes()), &parsed); err != nil || parsed.Text != preferred || parsed.DroppedParts != 0 {
			b.Fatalf("text length=%d dropped=%d err=%v", len(parsed.Text), parsed.DroppedParts, err)
		}
	}
}

func TestParseMIMESkippedBodyPreservesByteBudget(t *testing.T) {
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
			if remaining != tc.remaining || parsed.DroppedParts != tc.dropped || parsed.Text != "" || parsed.HTML != "" {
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

func TestMIMEMixedPreservesInlineBodies(t *testing.T) {
	for _, tc := range []struct {
		media, first, last string
	}{
		{"text/plain", "first", "last"},
		{"text/html", "<span>first</span>", "<span>last</span><script>bad()</script>"},
	} {
		t.Run(tc.media, func(t *testing.T) {
			raw := []byte(strings.Join([]string{
				"Content-Type: multipart/mixed; boundary=parts", "",
				"--parts", "Content-Type: " + tc.media, "", tc.first,
				"--parts", "Content-Type: " + tc.media, "Content-Disposition: attachment; filename=note", "", "download",
				"--parts", "Content-Type: " + tc.media, "Content-Disposition: inline", "", tc.last,
				"--parts--", "",
			}, "\r\n"))
			msg, files, err := parseExternalIMAPRawForSnippet(raw)
			if err != nil || strings.Join(strings.Fields(msg.BodyText), " ") != "first last" || msg.Snippet != "first last" {
				t.Fatalf("text=%q snippet=%q err=%v", msg.BodyText, msg.Snippet, err)
			}
			if !strings.Contains(msg.BodyHTML, "first") || !strings.Contains(msg.BodyHTML, "last") || strings.Contains(msg.BodyHTML, "bad()") || strings.Contains(msg.BodyHTML, "download") {
				t.Errorf("html=%q", msg.BodyHTML)
			}
			if len(files) != 1 || files[0].Filename != "note" || string(files[0].decodedContent) != "download" {
				t.Errorf("attachments=%v", files)
			}
		})
	}
}

func TestMIMEMixedKeepsNestedAlternativeSelection(t *testing.T) {
	raw := []byte(strings.Replace(alternativeWithRelatedResources(), "--mixed\r\n", strings.Join([]string{
		"--mixed", "Content-Type: text/plain", "", "intro",
		"--mixed", "Content-Type: text/html", "", "<p>intro</p>", "--mixed", "",
	}, "\r\n"), 1))
	a := &App{policy: NewHTMLPolicy()}
	msg, files, err := a.parseMaildirMessage(raw, "")
	if err != nil || msg.BodyText != "intro\r\nplain fallback" || !strings.Contains(msg.BodyHTML, "<p>intro</p><br><p>complete</p>") || strings.Contains(msg.BodyHTML, "basic") {
		t.Fatalf("text=%q html=%q err=%v", msg.BodyText, msg.BodyHTML, err)
	}
	if len(files) != 4 || files[2].Filename != "complete.png" {
		t.Fatalf("attachments=%v", files)
	}
	for _, selection := range []mimeSelection{mimeHTMLOnly, mimeHTMLWithCID} {
		got, err := a.imageRepairParts(raw, selection)
		if err != nil || got.HTML != msg.BodyHTML || got.Text != "" || got.DroppedParts != 2 {
			t.Errorf("selection=%d got=%+v err=%v", selection, got, err)
		}
	}
}

func TestMIMEMixedInlineBodyBudget(t *testing.T) {
	header := textproto.MIMEHeader{"Content-Type": {"multipart/mixed; boundary=b"}}
	body := strings.Join([]string{
		"--b", "", "one", "--b", "Content-Type: text/plain", "", " ",
		"--b", "Content-Type: text/plain; format=flowed; delsp=yes", "", "tw ", "o",
		"--b", "", "three", "--b--", "",
	}, "\r\n")
	parts, remaining := maxMIMEParts, int64(10)
	var got parsedMail
	if err := parseMailPartDepth(header, strings.NewReader(body), &got, 0, &parts, &remaining, false, true); err != nil ||
		got.Text != "one\r\ntwo" || got.DroppedParts != 1 || remaining != 0 || parts != maxMIMEParts-4 {
		t.Fatalf("text=%q dropped=%d bytes=%d parts=%d err=%v", got.Text, got.DroppedParts, remaining, parts, err)
	}
}

func BenchmarkParseMIMEMixedInlineBodies(b *testing.B) {
	header := textproto.MIMEHeader{"Content-Type": {"multipart/mixed; boundary=b"}}
	body := strings.Repeat("--b\r\nContent-Type: text/plain\r\n\r\n"+strings.Repeat("x", 1024)+"\r\n", 100) + "--b--\r\n"
	b.SetBytes(int64(len(body)))
	for b.Loop() {
		var got parsedMail
		if err := parseMailPart(header, strings.NewReader(body), &got); err != nil || got.DroppedParts != 0 {
			b.Fatalf("dropped=%d err=%v", got.DroppedParts, err)
		}
	}
}

func TestMIMEBlankAlternativesDoNotHideLaterBody(t *testing.T) {
	raw := strings.Join([]string{
		"Content-Type: multipart/alternative; boundary=alt", "",
		"--alt", "Content-Type: text/plain; charset=utf-8", "Content-Transfer-Encoding: base64", "", "IAk=",
		"--alt", "Content-Type: text/html; charset=utf-8", "", "\ufeff  \t",
		"--alt", "Content-Type: text/plain; format=flowed", "", "first ", "body",
		"--alt", "Content-Type: text/html", "", "<p>visible</p>",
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

func alternativeWithRelatedResources() string {
	return strings.Join([]string{
		"Content-Type: multipart/mixed; boundary=mixed", "",
		"--mixed", "Content-Type: image/png; name=outer.png", "Content-ID: <outer@example.test>", "", "outer resource",
		"--mixed", "Content-Type: multipart/alternative; boundary=alt", "",
		"--alt", "Content-Type: text/plain", "", "plain fallback",
		"--alt", "Content-Type: multipart/related; boundary=basic", "",
		"--basic", "Content-Type: text/html", "", "<p>basic</p><img src=\"cid:logo@example.test\">",
		"--basic", "Content-Type: image/png; name=basic.png", "Content-ID: <logo@example.test>", "", "basic resource", "--basic--",
		"--alt", "Content-Type: text/calendar", "", "BEGIN:VCALENDAR", "END:VCALENDAR",
		"--alt", "Content-Type: multipart/related; boundary=complete; start=\"<root@example.test>\"", "",
		"--complete", "Content-Type: image/png; name=complete.png", "Content-ID: <logo@example.test>", "", "complete resource",
		"--complete", "Content-Type: text/html", "Content-ID: <root@example.test>", "", "<p>complete</p><img src=\"cid:logo@example.test\">", "--complete--",
		"--alt", "Content-Type: multipart/related; boundary=blank", "",
		"--blank", "Content-Type: text/html", "", "  ",
		"--blank", "Content-Type: image/png; name=blank.png", "Content-ID: <logo@example.test>", "Content-Transfer-Encoding: base64", "", "!!!!", "--blank--",
		"--alt", "Content-Type: text/html", "Content-Transfer-Encoding: base64", "", "!!!!",
		"--alt--",
		"--mixed", "Content-Type: application/octet-stream; name=download.bin", "", "download",
		"--mixed--", "",
	}, "\r\n")
}

func TestMIMEAlternativePrefersLaterBodyAndMatchingResources(t *testing.T) {
	raw := []byte(alternativeWithRelatedResources())
	a := &App{policy: NewHTMLPolicy()}
	msg, files, err := a.parseMaildirMessage(raw, "")
	if err != nil || msg.BodyText != "plain fallback" || !strings.Contains(msg.BodyHTML, "<p>complete</p>") {
		t.Fatalf("text=%q html=%q err=%v", msg.BodyText, msg.BodyHTML, err)
	}
	for _, tc := range []struct {
		selection mimeSelection
		filenames []string
	}{
		{mimeFullMessage, []string{"outer.png", "invite.ics", "complete.png", "download.bin"}},
		{mimeHTMLWithCID, []string{"outer.png", "complete.png"}},
		{mimeHTMLOnly, nil},
	} {
		got, err := a.imageRepairParts(raw, tc.selection)
		if err != nil || got.HTML != msg.BodyHTML || got.DroppedParts != 2 || len(got.Attachments) != len(tc.filenames) {
			t.Fatalf("selection=%d html=%q dropped=%d files=%v err=%v", tc.selection, got.HTML, got.DroppedParts, got.Attachments, err)
		}
		for i, want := range tc.filenames {
			att := got.Attachments[i]
			if att.Filename != want || (want == "complete.png" && (att.ContentID != "logo@example.test" || string(att.decodedContent) != "complete resource")) {
				t.Errorf("selection=%d file %d = %+v, want %q", tc.selection, i, att, want)
			}
		}
	}
	if len(files) != 4 {
		t.Fatalf("full import files=%v", files)
	}
}

func TestMIMEAlternativePrefersLaterPlainWithinBudget(t *testing.T) {
	header := textproto.MIMEHeader{"Content-Type": {"multipart/alternative; boundary=alt"}}
	body := strings.Join([]string{
		"--alt", "Content-Type: text/plain", "", "first",
		"--alt", "Content-Type: text/plain; format=flowed; delsp=yes", "", "seco ", "nd",
		"--alt", "Content-Type: text/plain", "", "third",
		"--alt--", "",
	}, "\r\n")
	for _, tc := range []struct {
		budget  int64
		text    string
		dropped int
	}{
		{18, "second", 1},
		{19, "third", 0},
		{13, "first", 2},
	} {
		parts, remaining := maxMIMEParts, tc.budget
		var got parsedMail
		if err := parseMailPartDepth(header, strings.NewReader(body), &got, 0, &parts, &remaining, false, true); err != nil ||
			got.Text != tc.text || got.DroppedParts != tc.dropped || remaining != 0 || parts != maxMIMEParts-3 {
			t.Errorf("budget=%d remaining=%d parts=%d text=%q dropped=%d err=%v", tc.budget, remaining, parts, got.Text, got.DroppedParts, err)
		}
	}
}
