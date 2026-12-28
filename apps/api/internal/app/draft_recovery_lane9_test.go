package app

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"os"
	"slices"
	"testing"
)

// 同一批排期中，只有第一条直接关联草稿。验证超限拒绝、正文补存和
// 明确清空附件三条路径都能让其余收件人的快照与草稿一致。
func TestLane9Draft413FallbackAndClearAcrossScheduledBatch(t *testing.T) {
	a, client, draft := draftConsistencyFixture(t)
	a.updateConfig(func(c *Config) { c.SubmissionMaxMessageMB = 1 })
	recipients := []string{"first@example.test", "second@example.test"}
	batch := createScheduledBatch(t, a, client, draft.MailboxID, draft.ID, recipients, "fallback-batch")
	path := "/api/mail/drafts/" + draft.ID
	original := AttachmentInput{Filename: "original.bin", ContentType: "application/octet-stream", ContentBase64: base64.StdEncoding.EncodeToString([]byte{0, 1, 2, 255})}
	input := map[string]any{"mailboxId": draft.MailboxID, "to": recipients, "subject": "batch update", "text": "before", "baseModseq": draft.IMAPModSeq, "attachments": []AttachmentInput{original}}
	var seeded MailMessage
	if code := client.do("POST", path, input, &seeded); code != http.StatusOK || len(seeded.Attachments) != 1 {
		t.Fatalf("seed status=%d attachments=%d", code, len(seeded.Attachments))
	}
	var file string
	if err := a.db.QueryRow("SELECT storage_path FROM attachments WHERE message_id=?", draft.ID).Scan(&file); err != nil {
		t.Fatal(err)
	}

	check := func(version int64, body string, keep bool) {
		t.Helper()
		saved, err := a.messageByID(t.Context(), draft.ID, true)
		if err != nil {
			t.Fatal(err)
		}
		if saved.IMAPModSeq != version || saved.BodyText != body || saved.HasAttachments != keep {
			t.Fatalf("stored modseq=%d body=%q hasAttachments=%v", saved.IMAPModSeq, saved.BodyText, saved.HasAttachments)
		}
		raw, err := os.ReadFile(trackedRawPath(t, a, draft.ID))
		if err != nil {
			t.Fatal(err)
		}
		parsed, files, err := a.parseMaildirMessage(raw, "")
		if err != nil || parsed.BodyText != body {
			t.Fatalf("Maildir body=%q err=%v", parsed.BodyText, err)
		}
		data, err := os.ReadFile(file)
		if keep {
			if len(saved.Attachments) != 1 || saved.Attachments[0].ID != seeded.Attachments[0].ID || len(files) != 1 {
				t.Fatal("preserved attachment identity changed")
			}
			content, decodeErr := files[0].contentBytes()
			if err != nil || decodeErr != nil || !bytes.Equal(content, data) || base64.StdEncoding.EncodeToString(data) != original.ContentBase64 {
				t.Fatalf("attachment bytes changed, read=%v decode=%v", err, decodeErr)
			}
		} else if !os.IsNotExist(err) || len(files) != 0 || len(saved.Attachments) != 0 {
			t.Fatalf("attachment survived clear: file error=%v MIME=%d rows=%d", err, len(files), len(saved.Attachments))
		}
		for i, item := range batch {
			var raw string
			if err := a.db.QueryRow("SELECT payload_json FROM scheduled_sends WHERE id=? AND status='pending'", item.ID).Scan(&raw); err != nil {
				t.Fatal(err)
			}
			var payload scheduledSendPayload
			if err := json.Unmarshal([]byte(raw), &payload); err != nil {
				t.Fatal(err)
			}
			if payload.Text != body || !slices.Equal(payload.To, []string{recipients[i]}) {
				t.Fatalf("schedule %d: body=%q to=%v", i, payload.Text, payload.To)
			}
			if keep {
				if len(payload.Attachments) != 1 || payload.Attachments[0].Filename != original.Filename || payload.Attachments[0].ContentBase64 != original.ContentBase64 {
					t.Fatalf("schedule %d lost original", i)
				}
			} else if len(payload.Attachments) != 0 {
				t.Fatalf("schedule %d retained deleted file", i)
			}
		}
	}
	input["baseModseq"] = seeded.IMAPModSeq
	input["text"] = "after"
	// 原始字节不足 1 MiB，MIME 编码后才超限。
	input["attachments"] = []AttachmentInput{{Filename: "large.bin", ContentBase64: base64.StdEncoding.EncodeToString(make([]byte, 800<<10))}}
	if code := client.do("POST", path, input, nil); code != http.StatusRequestEntityTooLarge {
		t.Fatalf("large update status=%d", code)
	}
	check(seeded.IMAPModSeq, "before", true)
	delete(input, "attachments")
	var recovered MailMessage
	if code := client.do("POST", path, input, &recovered); code != http.StatusOK || recovered.IMAPModSeq <= seeded.IMAPModSeq {
		t.Fatalf("text retry status=%d modseq=%d", code, recovered.IMAPModSeq)
	}
	check(recovered.IMAPModSeq, "after", true)
	input["attachments"] = []AttachmentInput{}
	if code := client.do("POST", path, input, nil); code != http.StatusConflict {
		t.Fatalf("stale deletion status=%d", code)
	}
	check(recovered.IMAPModSeq, "after", true)
	input["baseModseq"] = recovered.IMAPModSeq
	var cleared MailMessage
	if code := client.do("POST", path, input, &cleared); code != http.StatusOK || cleared.IMAPModSeq <= recovered.IMAPModSeq {
		t.Fatalf("clear status=%d modseq=%d", code, cleared.IMAPModSeq)
	}
	check(cleared.IMAPModSeq, "after", false)
}
