package app

import (
	"bytes"
	"encoding/base64"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func partialMIMEBodyForTest(mediaType, value string, broken bool) string {
	encoded := base64.StdEncoding.EncodeToString([]byte(value))
	if broken {
		encoded += "!!!!"
	}
	return "Content-Type: " + mediaType + "; charset=utf-8\r\nContent-Transfer-Encoding: base64\r\n\r\n" + encoded
}

func partialMIMEMultipartForTest(kind, boundary string, parts ...string) string {
	return "Content-Type: multipart/" + kind + "; boundary=" + boundary + "\r\n\r\n--" + boundary + "\r\n" +
		strings.Join(parts, "\r\n--"+boundary+"\r\n") + "\r\n--" + boundary + "--\r\n"
}

func TestMIMEAlternativePrefersCompleteDecodedBody(t *testing.T) {
	parser := &App{policy: NewHTMLPolicy()}
	for _, mediaType := range []string{"text/plain", "text/html"} {
		t.Run(mediaType, func(t *testing.T) {
			value := func(s string) string {
				if mediaType == "text/html" {
					return "<p>" + s + "</p>"
				}
				return s
			}
			complete := partialMIMEBodyForTest(mediaType, value("complete"), false)
			preferred := partialMIMEBodyForTest(mediaType, value("preferred"), false)
			partial := partialMIMEBodyForTest(mediaType, value("partial"), true)
			laterPartial := partialMIMEBodyForTest(mediaType, value("later partial"), true)
			invalid := partialMIMEBodyForTest(mediaType, "", true)
			for _, tc := range []struct {
				name    string
				parts   []string
				want    string
				dropped int
			}{
				{"complete then partial", []string{complete, partial}, "complete", 1},
				{"partial then complete", []string{partial, complete}, "complete", 1},
				{"later complete", []string{complete, partial, preferred}, "preferred", 1},
				{"later partial fallback", []string{partial, laterPartial}, "later partial", 2},
				{"partial before invalid", []string{partial, invalid}, "partial", 2},
				{"complete before invalid", []string{complete, invalid}, "complete", 1},
				{"single partial", []string{partial}, "partial", 1},
			} {
				t.Run(tc.name, func(t *testing.T) {
					raw := []byte(partialMIMEMultipartForTest("alternative", "alt", tc.parts...))
					selections := []mimeSelection{mimeFullMessage}
					if mediaType == "text/html" {
						selections = append(selections, mimeHTMLOnly, mimeHTMLWithCID)
					}
					for _, selection := range selections {
						got, err := parser.imageRepairParts(raw, selection)
						if err != nil {
							t.Fatal(err)
						}
						body := got.Text
						if mediaType == "text/html" {
							body = got.HTML
						}
						if body != value(tc.want) || got.DroppedParts != tc.dropped || len(got.Attachments) != 0 {
							t.Errorf("selection=%d body=%q dropped=%d attachments=%d, want body=%q dropped=%d",
								selection, body, got.DroppedParts, len(got.Attachments), value(tc.want), tc.dropped)
						}
					}
				})
			}
		})
	}
}

func TestMIMEAlternativeTracksEachBodyCompleteness(t *testing.T) {
	parser := &App{policy: NewHTMLPolicy()}
	plain := partialMIMEMultipartForTest("mixed", "plain",
		partialMIMEBodyForTest("text/plain", "complete text", false),
		partialMIMEBodyForTest("text/html", "<p>partial HTML</p>", true))
	html := partialMIMEMultipartForTest("mixed", "html",
		partialMIMEBodyForTest("text/plain", "partial text", true),
		partialMIMEBodyForTest("text/html", "<p>complete HTML</p>", false))
	for _, parts := range [][]string{{plain, html}, {html, plain}} {
		raw := []byte(partialMIMEMultipartForTest("alternative", "outer", parts...))
		for _, selection := range []mimeSelection{mimeFullMessage, mimeHTMLOnly, mimeHTMLWithCID} {
			got, err := parser.imageRepairParts(raw, selection)
			if err != nil || got.HTML != "<p>complete HTML</p>" || got.DroppedParts != 2 {
				t.Errorf("selection=%d html=%q dropped=%d err=%v", selection, got.HTML, got.DroppedParts, err)
			}
			if selection == mimeFullMessage && got.Text != "complete text" {
				t.Errorf("text=%q, want complete text", got.Text)
			}
		}
	}
}

func TestMIMEPartialNestedAlternativeKeepsMatchingResources(t *testing.T) {
	parser := &App{policy: NewHTMLPolicy()}
	for _, kind := range []string{"alternative", "mixed"} {
		t.Run(kind, func(t *testing.T) {
			complete := partialMIMEMultipartForTest("related", "complete",
				partialMIMEBodyForTest("text/html", `<p>complete</p><img src="cid:logo@example.test">`, false),
				"Content-Type: image/png; name=complete.png\r\nContent-ID: <logo@example.test>\r\n\r\ncomplete image")
			partial := partialMIMEMultipartForTest("related", "partial",
				partialMIMEBodyForTest("text/html", `<p>partial</p><img src="cid:logo@example.test">`, true),
				"Content-Type: image/png; name=partial.png\r\nContent-ID: <logo@example.test>\r\n\r\npartial image")
			nested := partialMIMEMultipartForTest(kind, "nested", partial)
			if kind == "mixed" {
				nested = partialMIMEMultipartForTest(kind, "nested", partialMIMEBodyForTest("text/html", "<p>intro</p>", false), partial)
			}
			raw := []byte(partialMIMEMultipartForTest("alternative", "outer", complete, nested))
			for _, selection := range []mimeSelection{mimeFullMessage, mimeHTMLOnly, mimeHTMLWithCID} {
				got, err := parser.imageRepairParts(raw, selection)
				if err != nil {
					t.Fatal(err)
				}
				if !strings.Contains(got.HTML, "complete") || strings.Contains(got.HTML, "partial") || strings.Contains(got.HTML, "intro") || got.DroppedParts != 1 {
					t.Errorf("selection=%d html=%q dropped=%d, want complete HTML and one decoding error", selection, got.HTML, got.DroppedParts)
				}
				if selection == mimeHTMLOnly {
					if len(got.Attachments) != 0 {
						t.Errorf("HTML-only parse returned %d attachments", len(got.Attachments))
					}
					continue
				}
				if len(got.Attachments) != 1 || got.Attachments[0].Filename != "complete.png" ||
					got.Attachments[0].ContentID != "logo@example.test" || string(got.Attachments[0].decodedContent) != "complete image" {
					t.Errorf("selection=%d attachments=%+v, want complete.png", selection, got.Attachments)
				}
			}
		})
	}
}

func TestMaildirImportKeepsCompleteAlternativeBody(t *testing.T) {
	for _, mediaType := range []string{"text/plain", "text/html"} {
		t.Run(mediaType, func(t *testing.T) {
			a := newTestApp(t)
			stopTestWorkers(a)
			_, client := testServerClient(t, a)
			_, mailbox := defaultAdminUserAndMailbox(t, a)
			root := t.TempDir()
			a.updateConfig(func(cfg *Config) { cfg.MaildirRoot = root })
			local, domain, ok := strings.Cut(mailbox.Address, "@")
			if !ok {
				t.Fatal("test mailbox has no domain")
			}
			dir := filepath.Join(root, domain, local, "Maildir", "new")
			if err := os.MkdirAll(dir, 0o755); err != nil {
				t.Fatal(err)
			}
			const fullText = "Complete message preservedtail"
			full, partial := fullText, "Partial"
			if mediaType == "text/html" {
				full, partial = "<p>"+full+"</p>", "<p>"+partial+"</p>"
			}
			raw := []byte("From: sender@example.test\r\nTo: " + mailbox.Address + "\r\nSubject: Complete alternative\r\nMessage-ID: <partial-body@example.test>\r\n" +
				partialMIMEMultipartForTest("alternative", "alt",
					partialMIMEBodyForTest(mediaType, full, false), partialMIMEBodyForTest(mediaType, partial, true)))
			path := filepath.Join(dir, "complete-alternative")
			if err := os.WriteFile(path, raw, 0o600); err != nil {
				t.Fatal(err)
			}
			for scan := 0; scan < 2; scan++ {
				if _, err := a.syncMaildirOnce(t.Context()); err != nil {
					t.Fatal(err)
				}
			}
			var id, text, snippet string
			if err := a.db.QueryRowContext(t.Context(), "SELECT id,body_text,snippet FROM messages WHERE mailbox_id=? AND message_id=?",
				mailbox.ID, "<partial-body@example.test>").Scan(&id, &text, &snippet); err != nil {
				t.Fatal(err)
			}
			if text != fullText || snippet != fullText {
				t.Errorf("stored body=%q snippet=%q, want %q", text, snippet, fullText)
			}
			var page mailMessagePage
			code := client.do(http.MethodGet, "/api/mail/messages?mailboxId="+mailbox.ID+"&q="+url.QueryEscape("preservedtail"), nil, &page)
			if code != http.StatusOK || page.TotalCount != 1 || len(page.Items) != 1 || page.Items[0].ID != id || page.Items[0].Snippet != fullText {
				t.Errorf("search HTTP %d total=%d items=%d, want one complete message", code, page.TotalCount, len(page.Items))
			}
			var detail MailMessage
			if code := client.do(http.MethodGet, "/api/mail/messages/"+id, nil, &detail); code != http.StatusOK || detail.BodyText != fullText {
				t.Errorf("detail HTTP %d body=%q, want %q", code, detail.BodyText, fullText)
			}
			if storedRaw, err := os.ReadFile(trackedRawPath(t, a, id)); err != nil || !bytes.Equal(storedRaw, raw) {
				t.Errorf("import changed original MIME: %v", err)
			}
		})
	}
}
