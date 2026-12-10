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
