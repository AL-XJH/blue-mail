package app

import (
	"bytes"
	"net/textproto"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestImageRepairMIMEKeepsSelectedParts(t *testing.T) {
	a := &App{policy: NewHTMLPolicy()}
	a.setNow(time.Now)
	raw := imageRepairMessage(t, 4096)
	full, files, err := a.parseMaildirMessage(raw, "")
	if err != nil {
		t.Fatal(err)
	}
	if len(files) != 2 || full.BodyText != "plain alternative" ||
		!strings.Contains(full.BodyHTML, "cid:logo@example.test") || strings.Contains(full.BodyHTML, "bad()") {
		t.Fatalf("full parse body=%q text=%q files=%d", full.BodyHTML, full.BodyText, len(files))
	}
	for _, tc := range []struct {
		name      string
		selection mimeSelection
		files     int
	}{
		{"CID migration", mimeHTMLWithCID, 1},
		{"data URI migration", mimeHTMLOnly, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := a.imageRepairParts(raw, tc.selection)
			if err != nil || got.HTML != full.BodyHTML || got.Text != "" || len(got.Attachments) != tc.files {
				t.Fatalf("body=%q text=%q files=%d err=%v", got.HTML, got.Text, len(got.Attachments), err)
			}
			if tc.files != 0 {
				p := got.Attachments[0]
				data, err := p.contentBytes()
				if p.ContentID != "logo@example.test" || p.Filename != "logo.png" || p.ContentType != "image/png" ||
					!slices.Equal(data, []byte("logo")) || err != nil {
					t.Errorf("CID part=%+v err=%v", p, err)
				}
			}
		})
	}
}

func TestImageRepairMIMEPreservesDecodedBudget(t *testing.T) {
	header := textproto.MIMEHeader{"Content-Type": {"multipart/mixed; boundary=b"}}
	// The 8 base64 characters decode to 4 bytes. Together with the text
	// alternative, they leave just enough room for HTML with a budget of 15.
	body := strings.Join([]string{
		"--b", "Content-Type: application/octet-stream; name=download.bin",
		"Content-Transfer-Encoding: base64", "", "YWJjZA==",
		"--b", "Content-Type: text/plain", "", "abc",
		"--b", "Content-Type: text/html", "", "<p>x</p>",
		"--b--", "",
	}, "\r\n")
	for _, tc := range []struct {
		name    string
		budget  int64
		html    string
		dropped int
	}{
		{"too small", 14, "", 1},
		{"exact fit", 15, "<p>x</p>", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, selection := range []mimeSelection{mimeFullMessage, mimeHTMLOnly, mimeHTMLWithCID} {
				parsed := parsedMail{selection: selection}
				parts, budget := maxMIMEParts, tc.budget
				err := parseMailPartDepth(header, strings.NewReader(body), &parsed, 0, &parts, &budget, false, true)
				if err != nil || parts != maxMIMEParts-3 || budget != 0 ||
					parsed.HTML != tc.html || parsed.DroppedParts != tc.dropped {
					t.Errorf("selection=%d parts=%d budget=%d HTML=%q dropped=%d err=%v",
						selection, parts, budget, parsed.HTML, parsed.DroppedParts, err)
				}
			}
		})
	}
}

func TestImageRepairMIMEReportsCorruptDownload(t *testing.T) {
	raw := []byte(strings.Join([]string{
		"Content-Type: multipart/mixed; boundary=b", "",
		"--b", "Content-Type: application/octet-stream; name=download.bin",
		"Content-Transfer-Encoding: base64", "", "YWJj!!!!",
		"--b", "Content-Type: text/html", "", `<img src="cid:logo@example.test">`,
		"--b--", "",
	}, "\r\n"))
	a := &App{policy: NewHTMLPolicy()}
	for _, selection := range []mimeSelection{mimeFullMessage, mimeHTMLOnly, mimeHTMLWithCID} {
		p, err := a.imageRepairParts(raw, selection)
		if err != nil || p.DroppedParts != 1 || len(p.Attachments) != 0 || !strings.Contains(p.HTML, "cid:logo@example.test") {
			t.Errorf("selection=%d body=%q dropped=%d files=%d err=%v", selection, p.HTML, p.DroppedParts, len(p.Attachments), err)
		}
	}
}

func TestImageRepairMIMEDoesNotRestoreMarkupFromPlainText(t *testing.T) {
	a := &App{policy: NewHTMLPolicy()}
	raw := []byte("Content-Type: text/plain\r\n\r\n<img src=\"cid:logo@example.test\">")
	for _, selection := range []mimeSelection{mimeHTMLOnly, mimeHTMLWithCID} {
		p, err := a.imageRepairParts(raw, selection)
		if err != nil || p.HTML != "" || p.Text != "" || len(p.Attachments) != 0 {
			t.Errorf("selection=%d body=%q text=%q files=%d err=%v", selection, p.HTML, p.Text, len(p.Attachments), err)
		}
	}
}

func imageRepairMessage(tb testing.TB, downloadSize int) []byte {
	tb.Helper()
	raw, err := BuildMIME(MIMEMessage{
		From: "sender@example.test", To: []string{"reader@example.test"},
		Text: "plain alternative",
		HTML: `<p>Photo</p><img src="cid:logo@example.test"><script>bad()</script>`,
		Attachments: []AttachmentInput{
			{Filename: "download.bin", ContentType: "application/octet-stream", decodedContent: bytes.Repeat([]byte{'x'}, downloadSize), contentDecoded: true},
			{Filename: "logo.png", ContentType: "image/png", ContentID: "logo@example.test", decodedContent: []byte("logo"), contentDecoded: true},
		},
	})
	if err != nil {
		tb.Fatal(err)
	}
	return raw
}

func BenchmarkImageRepairMIME(b *testing.B) {
	a := &App{policy: NewHTMLPolicy()}
	a.setNow(time.Now)
	raw := imageRepairMessage(b, 4<<20)
	b.Run("full", func(b *testing.B) {
		b.SetBytes(int64(len(raw)))
		for b.Loop() {
			msg, files, err := a.parseMaildirMessage(raw, "")
			if err != nil || len(files) != 2 || !strings.Contains(msg.BodyHTML, "cid:logo@example.test") {
				b.Fatalf("files=%d err=%v", len(files), err)
			}
		}
	})
	for _, tc := range []struct {
		name      string
		selection mimeSelection
		files     int
	}{{"CID", mimeHTMLWithCID, 1}, {"dataURI", mimeHTMLOnly, 0}} {
		b.Run(tc.name, func(b *testing.B) {
			b.SetBytes(int64(len(raw)))
			for b.Loop() {
				p, err := a.imageRepairParts(raw, tc.selection)
				if err != nil || len(p.Attachments) != tc.files || !strings.Contains(p.HTML, "cid:logo@example.test") {
					b.Fatalf("files=%d err=%v", len(p.Attachments), err)
				}
			}
		})
	}
}
