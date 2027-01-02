package app

import (
	"bytes"
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func ruleForwardAttachmentFixture(tb testing.TB, size int) (*App, storedMessage, []byte) {
	tb.Helper()
	a := newTestAppWithConfigValue(Config{DataDir: tb.TempDir()})
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		tb.Fatal(err)
	}
	tb.Cleanup(func() { _ = db.Close() })
	db.SetMaxOpenConns(1)
	a.db = db
	if _, err := db.Exec(`CREATE TABLE messages(id TEXT,reply_to TEXT,in_reply_to TEXT,msg_references TEXT);
CREATE TABLE attachments(message_id TEXT,filename TEXT,content_type TEXT,storage_path TEXT,content_id TEXT,size_bytes INTEGER);
INSERT INTO messages(id) VALUES('forward-attachment')`); err != nil {
		tb.Fatal(err)
	}
	data := bytes.Repeat([]byte{0, 255, 'a', '\r', '\n', 'b'}, (size+5)/6)[:size]
	root := filepath.Join(a.config().DataDir, "attachments")
	if err := os.MkdirAll(root, 0o700); err != nil {
		tb.Fatal(err)
	}
	file := filepath.Join(root, "file.bin")
	if err := os.WriteFile(file, data, 0o600); err != nil {
		tb.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO attachments VALUES(?,?,?,?,?,?)`, "forward-attachment", "file.bin", "application/octet-stream", file, "", size); err != nil {
		tb.Fatal(err)
	}
	msg := storedMessage{From: "from@example.test", To: []string{"to@example.test"}, Subject: "Forwarded attachment",
		MessageID: "<forward-attachment@example.test>", BodyText: "Forward me", ReceivedAt: time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)}
	return a, msg, data
}

func TestRuleForwardRebuildAttachmentBytes(t *testing.T) {
	a, msg, want := ruleForwardAttachmentFixture(t, 64<<10)
	wire, skipped, err := a.ruleForwardMIME(t.Context(), "forward-attachment", msg, "forwarder@example.test")
	if err != nil || skipped {
		t.Fatalf("skipped=%v err=%v", skipped, err)
	}
	parsed, attachments, err := a.parseMaildirMessage(wire, "to@example.test")
	if err != nil {
		t.Fatal(err)
	}
	if len(attachments) != 1 || !strings.Contains(parsed.BodyText, msg.BodyText) {
		t.Fatalf("attachments=%d body=%q", len(attachments), parsed.BodyText)
	}
	attachment := &attachments[0]
	got, err := attachment.contentBytes()
	if err != nil || !bytes.Equal(got, want) || attachment.Filename != "file.bin" || attachment.ContentType != "application/octet-stream" {
		t.Fatalf("attachment=%s type=%s bytes=%d err=%v", attachment.Filename, attachment.ContentType, len(got), err)
	}
}

func BenchmarkRuleForwardRebuildAttachment(b *testing.B) {
	for _, size := range []int{64 << 10, 4 << 20, 15 << 20} {
		b.Run(fmt.Sprint(size), func(b *testing.B) {
			a, msg, _ := ruleForwardAttachmentFixture(b, size)
			b.SetBytes(int64(size))
			b.ReportAllocs()
			b.ResetTimer()
			for b.Loop() {
				wire, skipped, err := a.ruleForwardMIME(b.Context(), "forward-attachment", msg, "forwarder@example.test")
				if err != nil || skipped || len(wire) < size {
					b.Fatalf("bytes=%d skipped=%v err=%v", len(wire), skipped, err)
				}
			}
		})
	}
}
