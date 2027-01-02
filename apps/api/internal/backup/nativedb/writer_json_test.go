package nativedb

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"strings"
	"testing"
)

func TestWriterJSONOutputMatchesMarshal(t *testing.T) {
	for name, body := range map[string]string{
		"empty":   "",
		"escaped": "<p title=\"quoted\">邮件 & text</p>\n\t\\ \u2028\u2029",
		"large":   strings.Repeat("long body & ", 100000),
	} {
		t.Run(name, func(t *testing.T) {
			header := headerFixture()
			var got bytes.Buffer
			w, err := NewWriter(&got, header, DefaultLimits())
			if err != nil {
				t.Fatal(err)
			}
			values := []Cell{{Kind: "text", Data: body}, {Kind: "int", Data: "42"}, {Kind: "null"}}
			if err := w.Row("messages", values); err != nil {
				t.Fatal(err)
			}
			if err := w.Row("messages", snapshotCells(1)); err != nil {
				t.Fatal(err)
			}
			if err := w.Close(); err != nil {
				t.Fatal(err)
			}
			var want bytes.Buffer
			appendRecord := func(record Record) {
				t.Helper()
				data, err := json.Marshal(record)
				if err != nil {
					t.Fatal(err)
				}
				want.Write(data)
				want.WriteByte('\n')
			}
			appendRecord(Record{Kind: "header", Header: &header})
			appendRecord(Record{Kind: "row", Table: "messages", Values: values})
			appendRecord(Record{Kind: "row", Table: "messages", Values: snapshotCells(1)})
			digest := sha256.Sum256(want.Bytes())
			appendRecord(Record{Kind: "complete", Rows: 2, SHA256: hex.EncodeToString(digest[:])})
			if !bytes.Equal(got.Bytes(), want.Bytes()) {
				t.Fatalf("JSONL output changed: got=%d want=%d bytes", got.Len(), want.Len())
			}
		})
	}
}

func TestWriterJSONBufferRetention(t *testing.T) {
	w, err := NewWriter(io.Discard, headerFixture(), DefaultLimits())
	if err != nil {
		t.Fatal(err)
	}
	for _, size := range []int{400, maxRetainedWriterRecordBytes + 1, 400} {
		if err := w.Row("messages", snapshotCells(size)); err != nil {
			t.Fatal(err)
		}
		if w.record.Cap() > maxRetainedWriterRecordBytes {
			t.Fatalf("retained %d bytes after %d byte field", w.record.Cap(), size)
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
}

func BenchmarkWriterLargeRecords(b *testing.B) {
	values := snapshotCells(128 << 10)
	b.SetBytes(32 * (128 << 10))
	b.ReportAllocs()
	for b.Loop() {
		w, err := NewWriter(io.Discard, headerFixture(), DefaultLimits())
		if err != nil {
			b.Fatal(err)
		}
		for range 32 {
			if err := w.Row("messages", values); err != nil {
				b.Fatal(err)
			}
		}
		if err := w.Close(); err != nil {
			b.Fatal(err)
		}
	}
}
