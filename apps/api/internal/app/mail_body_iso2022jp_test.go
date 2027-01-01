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
	"unicode/utf8"

	"golang.org/x/text/encoding/japanese"
)

func TestMailBodyHTMLISO2022JPMeta(t *testing.T) {
	const want = "日本語のメール本文"
	encoded, err := japanese.ISO2022JP.NewEncoder().String(want)
	if err != nil {
		t.Fatal(err)
	}
	if !utf8.ValidString(encoded) || !strings.ContainsRune(encoded, '\x1b') {
		t.Fatal("fixture must contain ISO-2022-JP switches in valid UTF-8 bytes")
	}
	for _, declaration := range []struct{ name, html string }{
		{"charset", "<meta charset=\"ISO-2022-JP\">"},
		{"http equiv", "<META HTTP-EQUIV=\"Content-Type\" CONTENT=\"text/html; charset=iso-2022-jp\">"},
		{"alias", "<meta charset=csISO2022JP>"},
	} {
		for _, transfer := range []string{"7bit", "base64"} {
			t.Run(declaration.name+"/"+transfer, func(t *testing.T) {
				payload := declaration.html + "<p>" + encoded + "</p>"
				if transfer == "base64" {
					payload = base64.StdEncoding.EncodeToString([]byte(payload))
				}
				raw := "Content-Type: text/html\r\nContent-Transfer-Encoding: " + transfer + "\r\n\r\n" + payload
				msg, files, err := parseExternalIMAPRawForSnippet([]byte(raw))
				if err != nil {
					t.Fatal(err)
				}
				if len(files) != 0 || msg.BodyText != want || msg.Snippet != want || !strings.Contains(msg.BodyHTML, want) || strings.ContainsRune(msg.BodyHTML, '\x1b') {
					t.Errorf("text=%q snippet=%q html=%q files=%d, want %q", msg.BodyText, msg.Snippet, msg.BodyHTML, len(files), want)
				}
			})
		}
	}
}

func TestMailBodyISO2022JPCharsetPriority(t *testing.T) {
	const meta = "<meta charset=iso-2022-jp>"
	const text = "日本語のメール本文"
	encoded, err := japanese.ISO2022JP.NewEncoder().String(text)
	if err != nil {
		t.Fatal(err)
	}
	html := meta + "<p>" + encoded + "</p>"
	for _, tc := range []struct{ name, media, charset, body, want string }{
		{"UTF-8 with stale meta", "text/html", "", meta + text, meta + text},
		{"UTF-8 with escape and stale meta", "text/html", "", meta + "\x1b$B" + text + "\x1b(B", meta + "\x1b$B" + text + "\x1b(B"},
		{"ASCII without escape", "text/html", "", meta + "<p>ASCII text</p>", meta + "<p>ASCII text</p>"},
		{"escape without declaration", "text/html", "", "<p>" + encoded + "</p>", "<p>" + encoded + "</p>"},
		{"unrelated declaration", "text/html", "", "<meta charset=gbk><p>" + encoded + "</p>", "<meta charset=gbk><p>" + encoded + "</p>"},
		{"plain text", "text/plain", "", html, html},
		{"explicit UTF-8", "text/html", "utf-8", html, html},
		{"explicit ASCII", "text/html", "us-ascii", html, html},
		{"explicit ISO-2022-JP", "text/html", "iso-2022-jp", "<meta charset=utf-8><p>" + encoded + "</p>", "<meta charset=utf-8><p>" + text + "</p>"},
		{"incomplete escape", "text/html", "", meta + "<p>text</p>\x1b$", meta + "<p>text</p>\x1b$"},
		{"invalid JIS character", "text/html", "", meta + "<p>\x1b$B \x1b(B</p>", meta + "<p>\x1b$B \x1b(B</p>"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := decodeMIMEBody([]byte(tc.body), tc.charset, tc.media); got != tc.want {
				t.Errorf("decoded body=%q, want %q", got, tc.want)
			}
		})
	}
}

func TestMaildirImportHTMLISO2022JP(t *testing.T) {
	a, mailbox, dir := prepareIncrementalMaildirTest(t)
	stopTestWorkers(a)
	_, client := testServerClient(t, a)
	const want = "日本語のメール本文"
	encoded, err := japanese.ISO2022JP.NewEncoder().String("<meta charset=iso-2022-jp><p>" + want + "</p>")
	if err != nil {
		t.Fatal(err)
	}
	const messageID = "<iso2022jp-body@example.test>"
	raw := []byte("From: sender@example.test\r\nTo: " + mailbox.Address + "\r\nSubject: Japanese HTML\r\nMessage-ID: " + messageID + "\r\n" +
		"Content-Type: text/html\r\nContent-Transfer-Encoding: base64\r\n\r\n" + base64.StdEncoding.EncodeToString([]byte(encoded)))
	if err := os.WriteFile(filepath.Join(dir, "iso2022jp-body.eml"), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	for scan, wantImported := range []int{1, 0} {
		counts, err := a.syncMaildirOnceDetailed(t.Context())
		if err != nil || counts.Imported != wantImported || counts.FileErrors != 0 {
			t.Fatalf("scan %d: counts=%+v err=%v", scan, counts, err)
		}
	}
	var id, text, html, snippet string
	if err := a.db.QueryRowContext(t.Context(), "SELECT id,body_text,body_html,snippet FROM messages WHERE mailbox_id=? AND message_id=?", mailbox.ID, messageID).
		Scan(&id, &text, &html, &snippet); err != nil {
		t.Fatal(err)
	}
	if text != want || snippet != want || !strings.Contains(html, want) {
		t.Errorf("stored text=%q snippet=%q html=%q, want %q", text, snippet, html, want)
	}
	var page mailMessagePage
	code := client.do(http.MethodGet, "/api/mail/messages?mailboxId="+mailbox.ID+"&q="+url.QueryEscape("日本語"), nil, &page)
	if code != http.StatusOK || page.TotalCount != 1 || len(page.Items) != 1 || page.Items[0].ID != id || page.Items[0].Snippet != want {
		t.Errorf("search HTTP %d total=%d items=%d, want one decoded message", code, page.TotalCount, len(page.Items))
	}
	var detail MailMessage
	if code := client.do(http.MethodGet, "/api/mail/messages/"+id+"?markRead=0", nil, &detail); code != http.StatusOK || detail.BodyText != want || !strings.Contains(detail.BodyHTML, want) {
		t.Errorf("detail HTTP %d text=%q html=%q, want %q", code, detail.BodyText, detail.BodyHTML, want)
	}
	if storedRaw, err := os.ReadFile(trackedRawPath(t, a, id)); err != nil || !bytes.Equal(storedRaw, raw) {
		t.Errorf("import changed original MIME: %v", err)
	}
}
