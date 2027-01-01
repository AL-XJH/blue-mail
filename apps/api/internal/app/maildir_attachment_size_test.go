package app

import (
	"bytes"
	"encoding/base64"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestDraftSavePreservesMIMEOnAttachmentSizeMismatch(t *testing.T) {
	for _, tc := range []struct {
		name, changed string
	}{
		{"shorter", "part"},
		{"empty", ""},
		{"longer", "complete attachment with appended bytes"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a, client, draft := draftConsistencyFixture(t)
			const original = "complete attachment"
			if code := client.do(http.MethodPost, "/api/mail/drafts/"+draft.ID, map[string]any{
				"mailboxId": draft.MailboxID, "subject": "attachment original", "text": "original body",
				"attachments": []AttachmentInput{{Filename: "payload.bin", ContentType: "application/octet-stream", ContentBase64: base64.StdEncoding.EncodeToString([]byte(original))}},
			}, nil); code != http.StatusOK {
				t.Fatalf("initial save status = %d", code)
			}
			var attachmentPath string
			var expectedSize int64
			if err := a.db.QueryRow("SELECT storage_path,size_bytes FROM attachments WHERE message_id=?", draft.ID).Scan(&attachmentPath, &expectedSize); err != nil {
				t.Fatal(err)
			}
			if expectedSize != int64(len(original)) {
				t.Fatalf("stored attachment size = %d", expectedSize)
			}
			beforePath := trackedRawPath(t, a, draft.ID)
			before, err := os.ReadFile(beforePath)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(attachmentPath, []byte(tc.changed), 0600); err != nil {
				t.Fatal(err)
			}
			edit := map[string]any{
				"mailboxId": draft.MailboxID, "subject": "edited draft", "text": "edited body",
			}
			if code := client.do(http.MethodPost, "/api/mail/drafts/"+draft.ID, edit, nil); code != http.StatusInternalServerError {
				t.Errorf("save with changed attachment status = %d, want 500", code)
			}
			if afterPath := trackedRawPath(t, a, draft.ID); afterPath != beforePath {
				t.Errorf("failed save replaced the original MIME path")
			}
			after, err := os.ReadFile(beforePath)
			if err != nil || !bytes.Equal(after, before) {
				t.Fatalf("failed save changed the original MIME: %v", err)
			}
			var remaining, storedSize int64
			if err := a.db.QueryRow("SELECT COUNT(*),SUM(size_bytes) FROM attachments WHERE message_id=? AND storage_path=?", draft.ID, attachmentPath).Scan(&remaining, &storedSize); err != nil || remaining != 1 || storedSize != expectedSize {
				t.Fatalf("attachment metadata changed: rows=%d size=%d err=%v", remaining, storedSize, err)
			}
			entries, err := os.ReadDir(filepath.Dir(beforePath))
			if err != nil || len(entries) != 1 {
				t.Fatalf("failed save left %d MIME files: %v", len(entries), err)
			}
			// Restoring the attachment permits the same body edit to be retried.
			if err := os.WriteFile(attachmentPath, []byte(original), 0600); err != nil {
				t.Fatal(err)
			}
			if code := client.do(http.MethodPost, "/api/mail/drafts/"+draft.ID, edit, nil); code != http.StatusOK {
				t.Fatalf("retry save status = %d", code)
			}
			if _, err := os.Stat(beforePath); !os.IsNotExist(err) {
				t.Fatalf("successful retry did not replace original MIME: %v", err)
			}
			raw, err := os.ReadFile(trackedRawPath(t, a, draft.ID))
			if err != nil {
				t.Fatal(err)
			}
			msg, parts, err := a.parseMaildirMessage(raw, "owner@example.test")
			if err != nil || strings.TrimSpace(msg.BodyText) != "edited body" || len(parts) != 1 {
				t.Fatalf("retry MIME: body=%q parts=%d err=%v", msg.BodyText, len(parts), err)
			}
			data, err := parts[0].contentBytes()
			if err != nil || string(data) != original {
				t.Fatalf("retry attachment = %q: %v", data, err)
			}
		})
	}
}

func TestStoredAttachmentReaderChecksRecordedSize(t *testing.T) {
	a, _, draft := draftConsistencyFixture(t)
	input := AttachmentInput{Filename: "stored.bin", ContentType: "application/octet-stream", ContentID: "inline@example.test"}
	path, err := a.storeAttachmentBytesWithDB(t.Context(), a.db, draft.ID, input, []byte("data"))
	if err != nil {
		t.Fatal(err)
	}
	queries := countMailQueries(t, a)
	for _, tc := range []struct {
		name, actual string
		size         int64
		wantErr      bool
	}{
		{"nonempty", "data", 4, false},
		{"zero_length", "", 0, false},
		{"shorter", "da", 4, true},
		{"empty", "", 4, true},
		{"longer", "data-extra", 4, true},
		{"recorded_empty", "data", 0, true},
		{"invalid_size", "data", -1, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := a.db.Exec("UPDATE attachments SET size_bytes=? WHERE message_id=?", tc.size, draft.ID); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, []byte(tc.actual), 0600); err != nil {
				t.Fatal(err)
			}
			for _, raw := range []bool{false, true} {
				load := a.attachmentInputsForMessage
				if raw {
					load = a.attachmentInputsForMessageRaw
				}
				queries.Store(0)
				parts, err := load(t.Context(), draft.ID)
				if got := queries.Load(); got != 1 {
					t.Errorf("raw=%v read issued %d queries, want 1", raw, got)
				}
				if inUse := a.db.Stats().InUse; inUse != 0 {
					t.Errorf("raw=%v read left %d connections in use", raw, inUse)
				}
				if tc.wantErr {
					if err == nil || len(parts) != 0 {
						t.Errorf("raw=%v mismatched attachment returned %d parts, err=%v", raw, len(parts), err)
					}
					continue
				}
				if err != nil || len(parts) != 1 {
					t.Fatalf("raw=%v read returned %d parts: %v", raw, len(parts), err)
				}
				part := parts[0]
				data, err := part.contentBytes()
				if err != nil || string(data) != tc.actual || part.Filename != input.Filename || part.ContentType != input.ContentType || part.ContentID != input.ContentID {
					t.Errorf("raw=%v attachment metadata or content changed: %v", raw, err)
				}
				if raw && (!part.contentDecoded || part.ContentBase64 != "") {
					t.Errorf("raw attachment was not returned as decoded bytes")
				}
				if !raw && part.ContentBase64 != base64.StdEncoding.EncodeToString(data) {
					t.Errorf("encoded attachment changed")
				}
			}
		})
	}
}
