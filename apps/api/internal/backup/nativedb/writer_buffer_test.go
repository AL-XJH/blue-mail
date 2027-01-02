package nativedb

import (
	"bytes"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

var errSnapshotOutput = errors.New("snapshot output unavailable")

type snapshotOutput struct {
	bytes.Buffer
	calls int
	err   error
	short bool
}

func (s *snapshotOutput) Write(data []byte) (int, error) {
	s.calls++
	if s.err != nil {
		return 0, s.err
	}
	if s.short {
		return len(data) - 1, nil
	}
	return s.Buffer.Write(data)
}

func snapshotCells(size int) []Cell {
	return []Cell{{Kind: "text", Data: strings.Repeat("a", size)}, {Kind: "int", Data: "42"}, {Kind: "null"}}
}

func TestWriterBatchesSmallRecordsAndClosesComplete(t *testing.T) {
	var output snapshotOutput
	w, err := NewWriter(&output, headerFixture(), DefaultLimits())
	if err != nil {
		t.Fatal(err)
	}
	const rows = 10000
	values := snapshotCells(400)
	for range rows {
		if err := w.Row("messages", values); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	if output.calls >= rows/8 {
		t.Errorf("%d rows required %d underlying writes", rows, output.calls)
	}
	_, count, err := Read(t.Context(), bytes.NewReader(output.Bytes()), DefaultLimits(), nil, nil)
	if err != nil || count != rows {
		t.Fatalf("completed output: rows=%d err=%v", count, err)
	}
	t.Logf("rows=%d bytes=%d writes=%d", rows, output.Len(), output.calls)
}

func TestWriterOutputFailuresRemainFailures(t *testing.T) {
	for _, stage := range []string{"header", "row", "close"} {
		for _, short := range []bool{false, true} {
			t.Run(stage+map[bool]string{false: "/error", true: "/short"}[short], func(t *testing.T) {
				var output snapshotOutput
				fail := func() {
					output.short = short
					if !short {
						output.err = errSnapshotOutput
					}
				}
				want := errSnapshotOutput
				if short {
					want = io.ErrShortWrite
				}
				if stage == "header" {
					fail()
				}
				w, err := NewWriter(&output, headerFixture(), DefaultLimits())
				if stage == "header" {
					if !errors.Is(err, want) {
						t.Fatalf("header err=%v, want %v", err, want)
					}
					return
				}
				if err != nil {
					t.Fatal(err)
				}
				fail()
				if stage == "row" {
					err = w.Row("messages", snapshotCells(128<<10))
				} else {
					if err := w.Row("messages", snapshotCells(100)); err != nil {
						t.Fatal(err)
					}
					err = w.Close()
				}
				if !errors.Is(err, want) {
					t.Fatalf("%s err=%v, want %v", stage, err, want)
				}
				calls := output.calls
				if err := w.Row("messages", snapshotCells(1)); err == nil {
					t.Error("row after output failure succeeded")
				}
				if err := w.Close(); err == nil {
					t.Error("close after output failure succeeded")
				}
				if output.calls != calls {
					t.Error("failed writer retried output")
				}
			})
		}
	}
}

func TestWriterClosesFileOutputBeforeSync(t *testing.T) {
	path := filepath.Join(t.TempDir(), "snapshot.jsonl")
	file, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { file.Close() })
	w, err := NewWriter(file, headerFixture(), DefaultLimits())
	if err != nil {
		t.Fatal(err)
	}
	if err := w.Row("messages", snapshotCells(128<<10)); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	if err := file.Sync(); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, rows, err := Read(t.Context(), bytes.NewReader(data), DefaultLimits(), nil, nil); err != nil || rows != 1 {
		t.Fatalf("closed file output: rows=%d err=%v", rows, err)
	}
}

func TestWriterBufferRetainsOutputLimits(t *testing.T) {
	for _, name := range []string{"rows", "bytes", "record", "cell"} {
		t.Run(name, func(t *testing.T) {
			limits := DefaultLimits()
			switch name {
			case "rows":
				limits.MaxRows = 2
			case "bytes":
				limits.MaxBytes = 1024
			case "record":
				limits.MaxRecordBytes = 512
			case "cell":
				limits.MaxCellBytes = 399
			}
			var output snapshotOutput
			w, err := NewWriter(&output, headerFixture(), limits)
			if err != nil {
				t.Fatal(err)
			}
			values := snapshotCells(400)
			for range 3 {
				err = w.Row("messages", values)
				if err != nil {
					break
				}
			}
			if !errors.Is(err, ErrInvalid) {
				t.Fatalf("buffering bypassed %s limit: %v", name, err)
			}
		})
	}
}

type snapshotCountWriter struct{ calls int }

func (s *snapshotCountWriter) Write(data []byte) (int, error) {
	s.calls++
	return len(data), nil
}

func BenchmarkWriterSmallRecords(b *testing.B) {
	for _, kind := range []string{"count", "file"} {
		b.Run(kind, func(b *testing.B) {
			var counter snapshotCountWriter
			var dst io.Writer = &counter
			var file *os.File
			if kind == "file" {
				var err error
				file, err = os.Create(filepath.Join(b.TempDir(), "snapshot.jsonl"))
				if err != nil {
					b.Fatal(err)
				}
				defer file.Close()
				dst = file
			}
			values := snapshotCells(400)
			limits := DefaultLimits()
			for b.Loop() {
				if file != nil {
					if _, err := file.Seek(0, io.SeekStart); err != nil {
						b.Fatal(err)
					}
				}
				w, err := NewWriter(dst, headerFixture(), limits)
				if err != nil {
					b.Fatal(err)
				}
				for range 1000 {
					if err := w.Row("messages", values); err != nil {
						b.Fatal(err)
					}
				}
				if err := w.Close(); err != nil {
					b.Fatal(err)
				}
			}
			if kind == "count" {
				b.ReportMetric(float64(counter.calls)/float64(b.N), "writes/snapshot")
			}
		})
	}
}
