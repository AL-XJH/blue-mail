package nativedb

import (
	"bytes"
	"context"
	"math"
	"strings"
	"testing"
	"time"
)

func headerFixture() Header {
	return Header{Version: 1, Driver: "mysql", Family: "mysql:8.4", SchemaVersion: 12, Tables: []Table{{Name: "messages", Columns: []Column{{Name: "body", Type: "text"}, {Name: "id", Type: "bigint"}, {Name: "optional", Type: "text", Nullable: true}}}}}
}

func validFixture(t *testing.T) []byte {
	t.Helper()
	var output bytes.Buffer
	writer, err := NewWriter(&output, headerFixture(), DefaultLimits())
	if err != nil {
		t.Fatal(err)
	}
	if err := writer.Row("messages", []Cell{{Kind: "text", Data: "合成邮件\n'); DROP TABLE users;--"}, {Kind: "int", Data: "9223372036854775807"}, {Kind: "null"}}); err != nil {
		t.Fatal(err)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	return output.Bytes()
}

func TestTypedSnapshotRoundTripPreservesValuesWithoutSQL(t *testing.T) {
	input := validFixture(t)
	rows := 0
	header, count, err := Read(t.Context(), bytes.NewReader(input), DefaultLimits(), nil, func(table string, values []Cell) error {
		rows++
		if table != "messages" || values[0].Data != "合成邮件\n'); DROP TABLE users;--" {
			t.Fatal("text was interpreted or changed")
		}
		value, err := values[1].Value(1024)
		if err != nil || value != int64(math.MaxInt64) {
			t.Fatal("64-bit integer lost precision")
		}
		return nil
	})
	if err != nil || header.Driver != "mysql" || count != 1 || rows != 1 {
		t.Fatal("native format roundtrip", err)
	}
	for _, value := range []any{nil, []byte{0, 255, 1}, "", int64(math.MinInt64), true, false, 0.25, time.Date(2026, 10, 31, 1, 2, 3, 123, time.UTC)} {
		cell, err := EncodeCell(value, false, 1024)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := cell.Value(1024); err != nil {
			t.Fatal(err)
		}
	}
}

func TestSnapshotRejectsIncompleteTamperedOrUnboundedRecords(t *testing.T) {
	input := validFixture(t)
	for name, data := range map[string][]byte{
		"truncated":      input[:len(input)-1],
		"missing-footer": input[:bytes.LastIndex(input, []byte(`{"kind":"complete"`))],
		"trailing":       append(append([]byte{}, input...), []byte("{}\n")...),
		"changed-row":    bytes.Replace(input, []byte("9223372036854775807"), []byte("9223372036854775806"), 1),
		"unknown-field":  bytes.Replace(input, []byte(`"kind":"row"`), []byte(`"kind":"row","sql":"DROP TABLE users"`), 1),
	} {
		t.Run(name, func(t *testing.T) {
			if _, _, err := Read(t.Context(), bytes.NewReader(data), DefaultLimits(), nil, nil); err == nil {
				t.Fatal("invalid snapshot accepted")
			}
		})
	}
	for _, limits := range []Limits{{MaxBytes: 10, MaxRows: 1, MaxRecordBytes: 100, MaxCellBytes: 10}, {MaxBytes: 1 << 20, MaxRows: 1, MaxRecordBytes: 16, MaxCellBytes: 10}} {
		if _, _, err := Read(t.Context(), bytes.NewReader(input), limits, nil, nil); err == nil {
			t.Fatal("resource limit bypassed")
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, _, err := Read(ctx, bytes.NewReader(input), DefaultLimits(), nil, nil); err == nil {
		t.Fatal("cancelled validation continued")
	}
}

func TestFormatRejectsUnsafeSchemaAndCells(t *testing.T) {
	for _, name := range []string{"../messages", "messages;DROP TABLE users", "UserTable", strings.Repeat("a", 65)} {
		header := headerFixture()
		header.Tables[0].Name = name
		if header.Validate() == nil {
			t.Fatal("unsafe identifier accepted")
		}
	}
	for _, cell := range []Cell{{Kind: "int", Data: "9223372036854775808"}, {Kind: "float", Data: "NaN"}, {Kind: "binary", Data: "not-base64"}, {Kind: "bool", Data: "yes"}, {Kind: "null", Data: "payload"}, {Kind: "sql", Data: "SELECT 1"}} {
		if _, err := cell.Value(1024); err == nil {
			t.Fatal("invalid cell accepted")
		}
	}
	if _, err := EncodeCell(string([]byte{0xff}), true, 1024); err == nil {
		t.Fatal("invalid UTF-8 was silently normalized")
	}
}

func TestFormatRejectsTimesOutsideRFC3339Years(t *testing.T) {
	for _, value := range []time.Time{time.Date(-1, 1, 1, 0, 0, 0, 0, time.UTC), time.Date(10000, 1, 1, 0, 0, 0, 0, time.UTC), time.Date(294276, 12, 31, 0, 0, 0, 0, time.UTC)} {
		if _, err := EncodeCell(value, false, 1024); err != ErrInvalid {
			t.Fatal("out-of-range time accepted")
		}
	}
	cell, err := EncodeCell(time.Date(9999, 12, 31, 23, 59, 59, 999999999, time.UTC), false, 1024)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := cell.Value(1); err != nil {
		t.Fatal("uppermost RFC3339 time rejected")
	}
}

func TestFormatAppliesCellLimitPerKind(t *testing.T) {
	limits := Limits{MaxBytes: 1 << 20, MaxRows: 10, MaxRecordBytes: 1 << 16, MaxCellBytes: 1}
	var output bytes.Buffer
	writer, err := NewWriter(&output, headerFixture(), limits)
	if err != nil {
		t.Fatal(err)
	}
	values := []Cell{{Kind: "text", Data: "x"}, {Kind: "int", Data: "-9223372036854775808"}, {Kind: "time", Data: "2026-10-31T01:02:03.000000123Z"}}
	if err := writer.Row("messages", values); err != nil {
		t.Fatal("ordinary value rejected under small cell limit", err)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	rows := 0
	if _, _, err := Read(t.Context(), bytes.NewReader(output.Bytes()), limits, nil, func(table string, values []Cell) error {
		rows++
		return nil
	}); err != nil || rows != 1 {
		t.Fatal("small cell limit broke read", err)
	}
}

func nativeMessages(tb testing.TB, size, n int) []byte {
	tb.Helper()
	var data bytes.Buffer
	limits := DefaultLimits()
	w, err := NewWriter(&data, headerFixture(), limits)
	if err != nil {
		tb.Fatal(err)
	}
	body, err := EncodeCell(strings.Repeat("test", size/4), true, limits.MaxCellBytes)
	if err != nil {
		tb.Fatal(err)
	}
	for range n {
		if err := w.Row("messages", []Cell{body, {Kind: "int", Data: "1"}, {Kind: "null"}}); err != nil {
			tb.Fatal(err)
		}
	}
	if err := w.Close(); err != nil {
		tb.Fatal(err)
	}
	return data.Bytes()
}

func BenchmarkNativeRead(b *testing.B) {
	for _, tc := range []struct {
		name    string
		size, n int
	}{{"small", 1024, 512}, {"large", 128 << 10, 8}} {
		b.Run(tc.name, func(b *testing.B) {
			input := nativeMessages(b, tc.size, tc.n)
			b.SetBytes(int64(len(input)))
			for b.Loop() {
				if _, n, err := Read(b.Context(), bytes.NewReader(input), DefaultLimits(), nil, nil); err != nil || n != int64(tc.n) {
					b.Fatal(n, err)
				}
			}
		})
	}
}

func TestNativeReadSpanningBuffers(t *testing.T) {
	input := nativeMessages(t, 128<<10, 3)
	lines := bytes.Split(input, []byte{'\n'})
	limits := DefaultLimits()
	limits.MaxRecordBytes = len(lines[1]) + 1
	var retained []Cell
	_, n, err := Read(t.Context(), bytes.NewReader(input), limits, nil, func(table string, cells []Cell) error { retained = append(retained, cells[0]); return nil })
	if err != nil || n != 3 || len(retained) != 3 {
		t.Fatal(n, err)
	}
	for _, cell := range retained {
		value, err := cell.Value(limits.MaxCellBytes)
		if err != nil || value != strings.Repeat("test", (128<<10)/4) {
			t.Fatal("changed body", err)
		}
	}
	limits.MaxRecordBytes--
	if _, _, err := Read(t.Context(), bytes.NewReader(input), limits, nil, nil); err != ErrInvalid {
		t.Fatal("excess record accepted", err)
	}
}

func TestFormatUTF8ValidationWithoutMaterializing(t *testing.T) {
	var data bytes.Buffer
	writer, err := NewWriter(&data, headerFixture(), DefaultLimits())
	if err != nil {
		t.Fatal(err)
	}
	cells := []Cell{{Kind: "utf8", Data: "/w=="}, {Kind: "int", Data: "1"}, {Kind: "null"}}
	if err := writer.Row("messages", cells); err != ErrInvalid {
		t.Fatal("invalid UTF-8 accepted", err)
	}
	cells[0].Kind = "binary"
	if err := writer.Row("messages", cells); err != nil {
		t.Fatal(err)
	}
	cells[0] = Cell{Kind: "utf8", Data: "bWFpbA=="}
	if value, err := cells[0].Value(4); err != nil || value != "mail" {
		t.Fatal("text was not materialized", err)
	}
}

func TestSQLRowMatchesTypedSnapshot(t *testing.T) {
	header := headerFixture()
	header.Tables = append(header.Tables, Table{Name: "parts", Columns: []Column{
		{Name: "blob", Type: "bytea"}, {Name: "derived", Type: "text", Generated: true}, {Name: "flag", Type: "boolean"}, {Name: "ratio", Type: "float"}, {Name: "stamp", Type: "timestamp"},
	}})
	limits := DefaultLimits()
	var old, updated bytes.Buffer
	reference, err := NewWriter(&old, header, limits)
	if err != nil {
		t.Fatal(err)
	}
	writer, err := NewWriter(&updated, header, limits)
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range []struct {
		table  string
		values []any
	}{
		{"messages", []any{[]byte("合成邮件\n"), int64(math.MaxInt64), nil}},
		{"parts", []any{[]byte{0xff, 0, 1}, true, 1.25, time.Date(2026, 1, 1, 0, 0, 0, 123, time.UTC)}},
		{"messages", []any{"", []byte("123"), "附件"}},
	} {
		cells := make([]Cell, len(row.values))
		for i, v := range row.values {
			cells[i], err = EncodeCell(v, row.table == "messages" && i != 1, limits.MaxCellBytes)
			if err != nil {
				t.Fatal(err)
			}
		}
		if err := reference.Row(row.table, cells); err != nil {
			t.Fatal(err)
		}
		if err := writer.SQLRow(row.table, row.values); err != nil {
			t.Fatal(err)
		}
	}
	if writer.Close() != nil || reference.Close() != nil || !bytes.Equal(old.Bytes(), updated.Bytes()) {
		t.Fatal("SQL rows changed the snapshot encoding or digest")
	}
	if _, n, err := Read(t.Context(), bytes.NewReader(updated.Bytes()), limits, nil, nil); err != nil || n != 3 {
		t.Fatal(n, err)
	}
}

func TestSQLRowRejectsInvalidValues(t *testing.T) {
	limits := DefaultLimits()
	limits.MaxRows = 1
	limits.MaxCellBytes = 4
	var output bytes.Buffer
	w, err := NewWriter(&output, headerFixture(), limits)
	if err != nil {
		t.Fatal(err)
	}
	valid := []any{"good", int64(1), nil}
	size := output.Len()
	for _, row := range [][]any{nil, valid[:2], {nil, int64(1), nil}, {[]byte{0xff}, int64(1), nil}, {"large", int64(1), nil}, {"abc", []byte("large"), nil}, {"abc", math.NaN(), nil}, {"abc", time.Time{}, nil}, {"abc", struct{}{}, nil}} {
		if err := w.SQLRow("messages", row); err != ErrInvalid {
			t.Fatal("accepted invalid database row")
		}
	}
	if w.SQLRow("unknown", valid) != ErrInvalid || output.Len() != size {
		t.Fatal("invalid rows modified the snapshot")
	}
	if w.SQLRow("messages", valid) != nil || w.SQLRow("messages", valid) != ErrInvalid || w.Close() != nil {
		t.Fatal("row limit or footer failed")
	}
	if _, n, err := Read(t.Context(), bytes.NewReader(output.Bytes()), limits, nil, nil); err != nil || n != 1 {
		t.Fatal(n, err)
	}
}
