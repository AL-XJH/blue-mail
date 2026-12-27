package app

import (
	"reflect"
	"strings"
	"testing"
)

func TestMessageMetadataMatchesFullMessage(t *testing.T) {
	a, ctx, mb := benchSeed(t, 1)
	stopTestWorkers(a)
	label, err := a.ensureLabel(ctx, mb, "Work", "#123456")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a.db.Exec("INSERT INTO message_labels(message_id,label_id,created_at) VALUES('bench-msg-0',?,'2026-01-01')", label.ID); err != nil {
		t.Fatal(err)
	}
	full, err := a.messageByID(ctx, "bench-msg-0", true)
	if err != nil {
		t.Fatal(err)
	}
	if full.BodyText != "body text" || full.BodyHTML != "<p>body</p>" || len(full.Labels) != 1 {
		t.Fatalf("incomplete full message %+v", full)
	}
	full.BodyText, full.BodyHTML, full.Attachments = "", "", nil
	meta, err := a.messageByID(ctx, "bench-msg-0", false)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(meta, full) {
		t.Fatalf("metadata = %+v, want %+v", meta, full)
	}
}

func BenchmarkMessageMetadata(b *testing.B) {
	a, ctx, _ := benchSeed(b, 1)
	stopTestWorkers(a)
	if _, err := a.db.Exec("UPDATE messages SET body_html=? WHERE id='bench-msg-0'", strings.Repeat("x", 2<<20)); err != nil {
		b.Fatal(err)
	}
	for b.Loop() {
		if _, err := a.messageByID(ctx, "bench-msg-0", false); err != nil {
			b.Fatal(err)
		}
	}
}
