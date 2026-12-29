package app

import (
	"encoding/base64"
	"fmt"
	"maps"
	"mime"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
)

// Two reports share both name and length. Match them by their actual contents,
// since the detail endpoint orders by filename and ties have no defined order.
func TestLane9DraftDuplicateAttachmentReplacement(t *testing.T) {
	a, client, draft := draftConsistencyFixture(t)
	const original = "report.txt"
	const renamed = "西区.txt"
	const east = "East report"
	const west = "West report"
	const revised = "West update"
	file := func(name, body string) AttachmentInput {
		return AttachmentInput{Filename: name, ContentType: "text/plain", ContentBase64: base64.StdEncoding.EncodeToString([]byte(body))}
	}
	path := "/api/mail/drafts/" + draft.ID
	save := func(version int64, text string, wantStatus int, files ...AttachmentInput) MailMessage {
		t.Helper()
		input := map[string]any{"mailboxId": draft.MailboxID, "baseModseq": version, "subject": "Reports", "text": text}
		if files != nil {
			input["attachments"] = files
		}
		var saved MailMessage
		code := client.do("POST", path, input, &saved)
		if code != wantStatus {
			t.Fatalf("save %q: status=%d, want %d", text, code, wantStatus)
		}
		if code == http.StatusOK && (saved.ID != draft.ID || saved.IMAPModSeq <= version) {
			t.Fatalf("save %q: status=%d, version=%d (previous %d)", text, code, saved.IMAPModSeq, version)
		}
		return saved
	}
	download := func(id string, partial bool) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, "/api/mail/attachments/"+id, nil)
		req.AddCookie(client.cookie)
		if partial {
			req.Header.Set("Range", "bytes=0-3")
		}
		w := httptest.NewRecorder()
		client.server.Config.Handler.ServeHTTP(w, req)
		return w
	}
	check := func(saved MailMessage, text string, want map[string]string) map[string]string {
		t.Helper()
		var detail MailMessage
		if code := client.do("GET", "/api/mail/messages/"+draft.ID+"?markRead=0", nil, &detail); code != http.StatusOK || detail.IMAPModSeq != saved.IMAPModSeq || detail.BodyText != text || !detail.HasAttachments {
			t.Fatalf("detail: status=%d version=%d text=%q attachments=%v", code, detail.IMAPModSeq, detail.BodyText, detail.HasAttachments)
		}
		if len(detail.Attachments) != len(want) || len(saved.Attachments) != len(want) {
			t.Fatalf("attachment count: detail=%d receipt=%d", len(detail.Attachments), len(saved.Attachments))
		}
		receipts := map[string]string{}
		for _, part := range saved.Attachments {
			receipts[part.ID] = part.Filename
		}
		ids := map[string]string{}
		for _, part := range detail.Attachments {
			if part.ID == "" || part.MessageID != draft.ID || part.Filename == "" || receipts[part.ID] != part.Filename {
				t.Fatal("detail and save receipt disagree on attachment identity")
			}
			response := download(part.ID, false)
			body := response.Body.String()
			kind, params, err := mime.ParseMediaType(response.Header().Get("Content-Disposition"))
			if response.Code != http.StatusOK || err != nil || kind != "attachment" || params["filename"] != part.Filename || want[body] != part.Filename || int64(len(body)) != part.SizeBytes {
				t.Fatalf("download %q: status=%d disposition=%q body=%q err=%v", part.Filename, response.Code, params["filename"], body, err)
			}
			chunk := download(part.ID, true)
			if chunk.Code != http.StatusPartialContent || chunk.Body.String() != body[:4] || chunk.Header().Get("Content-Range") != fmt.Sprintf("bytes 0-3/%d", len(body)) {
				t.Fatalf("range did not identify %q: status=%d bytes=%q", body, chunk.Code, chunk.Body.String())
			}
			ids[body] = part.ID
		}
		if len(ids) != len(want) {
			t.Fatal("different attachments returned the same bytes")
		}
		entries, err := os.ReadDir(filepath.Join(a.config().DataDir, "attachments", draft.ID))
		if err != nil || len(entries) != len(want) {
			t.Fatalf("files on disk=%d err=%v", len(entries), err)
		}
		raw, err := os.ReadFile(trackedRawPath(t, a, draft.ID))
		if err != nil {
			t.Fatal(err)
		}
		message, parts, err := a.parseMaildirMessage(raw, "")
		if err != nil || message.BodyText != text || len(parts) != len(want) {
			t.Fatalf("Maildir text=%q parts=%d err=%v", message.BodyText, len(parts), err)
		}
		actual := map[string]string{}
		for _, part := range parts {
			data, err := part.contentBytes()
			if err != nil {
				t.Fatal(err)
			}
			actual[string(data)] = part.Filename
		}
		if !maps.Equal(actual, want) {
			t.Fatalf("Maildir attachments=%v want=%v", actual, want)
		}
		return ids
	}
	before := map[string]string{east: original, west: original}
	seeded := save(draft.IMAPModSeq, "first", http.StatusOK, file(original, east), file(original, west))
	ids := check(seeded, "first", before)
	edited := save(seeded.IMAPModSeq, "text only", http.StatusOK)
	if !maps.Equal(check(edited, "text only", before), ids) {
		t.Fatal("omitting attachments changed download IDs")
	}

	// Reject the second insert after the first new file has already been written.
	// Both old download links must survive; the same revision must still be retryable.
	if _, err := a.db.Exec(`CREATE TRIGGER reject_report BEFORE INSERT ON attachments
		WHEN EXISTS (SELECT 1 FROM attachments WHERE message_id=NEW.message_id)
		BEGIN SELECT RAISE(ABORT,'second report unavailable'); END`); err != nil {
		t.Fatal(err)
	}
	replacements := []AttachmentInput{file(original, east), file(renamed, revised)}
	save(edited.IMAPModSeq, "revised", http.StatusInternalServerError, replacements...)
	if !maps.Equal(check(edited, "text only", before), ids) {
		t.Fatal("failed update changed download IDs")
	}
	if _, err := a.db.Exec("DROP TRIGGER reject_report"); err != nil {
		t.Fatal(err)
	}
	updated := save(edited.IMAPModSeq, "revised", http.StatusOK, replacements...)
	check(updated, "revised", map[string]string{east: original, revised: renamed})
	for _, id := range ids {
		if response := download(id, true); response.Code != http.StatusNotFound {
			t.Fatalf("retired attachment still addressable: status=%d", response.Code)
		}
	}
}
