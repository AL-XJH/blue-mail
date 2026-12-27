package app

import (
	"context"
	"encoding/base64"
	"strings"
	"testing"
	"time"
)

// R2-273：游标编码必须是定宽 UTC。变宽小数（time.RFC3339Nano 会裁掉尾部零）
// 拿去和 received_at 列做字典序比较时，".12Z" 会排在 ".1Z" 之前，翻页跳信。
func TestMessageListCursorUsesFixedWidthUTC(t *testing.T) {
	early := time.Date(2026, 12, 5, 10, 0, 0, 100000000, time.UTC) // .1
	late := time.Date(2026, 12, 5, 10, 0, 0, 120000000, time.UTC)  // .12
	earlyStamp := messageTimestamp(early)
	lateStamp := messageTimestamp(late)
	if len(earlyStamp) != len(messageTimestampLayout) || !strings.HasSuffix(earlyStamp, "Z") {
		t.Fatalf("timestamp not fixed width: %q", earlyStamp)
	}
	if earlyStamp >= lateStamp {
		t.Fatalf("fixed-width stamps out of order: %q >= %q", earlyStamp, lateStamp)
	}

	encoded := encodeMessageListCursor(early, "mail_early")
	at, id, offset, err := parseMessageListCursor(encoded)
	if err != nil || offset != 0 {
		t.Fatalf("parse cursor err=%v offset=%d", err, offset)
	}
	if id != "mail_early" || at != earlyStamp {
		t.Fatalf("cursor round trip = %q/%q, want %q", at, id, earlyStamp)
	}
}

// R2-274：旧游标可能带时区偏移或变宽小数，解析后必须重排成定宽 UTC 再比较。
func TestMessageListCursorNormalizesLegacyOffsets(t *testing.T) {
	payload := `{"receivedAt":"2026-12-05T18:00:00.12+08:00","id":"mail_b"}`
	legacy := base64.RawURLEncoding.EncodeToString([]byte(payload))
	at, id, _, err := parseMessageListCursor(legacy)
	if err != nil {
		t.Fatalf("parse legacy cursor: %v", err)
	}
	if want := "2026-12-05T10:00:00.120000000Z"; at != want {
		t.Fatalf("normalized cursor = %q, want %q", at, want)
	}
	if id != "mail_b" {
		t.Fatalf("cursor id = %q", id)
	}
	if _, _, _, err := parseMessageListCursor(base64.RawURLEncoding.EncodeToString([]byte(`{"receivedAt":"not-a-time","id":"x"}`))); err == nil {
		t.Fatal("malformed cursor should be rejected")
	}
	if _, _, _, err := parseMessageListCursor(strings.Repeat("a", maxMessageListCursorLength+1)); err == nil {
		t.Fatal("oversized cursor should be rejected")
	}
}

// R2-022：规则 size 条件的溢出必须判为非法值，不能回绕成负数让条件恒真/恒假。
func TestParseRuleSizeValueRejectsOverflow(t *testing.T) {
	if _, ok := parseRuleSizeValue("9999999999999999999gb"); ok {
		t.Fatal("overflowing size value should be rejected")
	}
	if got, ok := parseRuleSizeValue("2mb"); !ok || got != 2*1024*1024 {
		t.Fatalf("2mb = %d/%v", got, ok)
	}
}

// R2-216：文件夹行已不存在时要报错，不能返回 0（那会让下次写入的 MODSEQ 回退）。
func TestBumpFolderModSeqReportsMissingFolder(t *testing.T) {
	a := newTestApp(t)
	if _, err := a.bumpFolderModSeq(context.Background(), "fld_missing"); err == nil {
		t.Fatal("bumping modseq on a missing folder should return an error")
	}
	if next, err := a.bumpFolderModSeq(context.Background(), ""); err != nil || next != 0 {
		t.Fatalf("empty folder should be a no-op, got %d/%v", next, err)
	}
}
