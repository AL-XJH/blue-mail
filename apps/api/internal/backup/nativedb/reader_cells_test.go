package nativedb

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"testing"
)

func readerCellsHeader() Header {
	return Header{Version: 1, Driver: "postgres", Family: "postgres:16", SchemaVersion: 1, Tables: []Table{
		{Name: "one", Columns: []Column{{Name: "a", Type: "text", Nullable: true}}},
		{Name: "three", Columns: []Column{{Name: "a", Type: "text", Nullable: true}, {Name: "b", Type: "text", Nullable: true}, {Name: "c", Type: "text", Nullable: true}}},
	}}
}

func readerCellsInput(t *testing.T, rows ...string) []byte {
	t.Helper()
	var data bytes.Buffer
	if err := json.NewEncoder(&data).Encode(Record{Kind: "header", Header: new(readerCellsHeader())}); err != nil {
		t.Fatal(err)
	}
	for _, row := range rows {
		data.WriteString(row)
		data.WriteByte('\n')
	}
	digest := sha256.Sum256(data.Bytes())
	fmt.Fprintf(&data, `{"kind":"complete","rows":%d,"sha256":"%x"}`+"\n", len(rows), digest)
	return data.Bytes()
}

func TestNativeReadClearsCellsBetweenRecords(t *testing.T) {
	first := `{"kind":"row","table":"three","values":[{"kind":"text","data":"first"},{"kind":"text","data":"second"},{"kind":"text","data":"third"}]}`
	for _, tc := range []struct {
		name, next string
		valid      bool
	}{
		{"shorter array", `{"kind":"row","table":"one","values":[{"kind":"null"}]}`, true},
		{"omitted data", `{"kind":"row","table":"three","values":[{"kind":"text"},{"kind":"null"},{"kind":"null"}]}`, true},
		{"omitted kind", `{"table":"three","values":[{"kind":"null"},{"kind":"null"},{"kind":"null"}]}`, false},
		{"omitted table", `{"kind":"row","values":[{"kind":"null"},{"kind":"null"},{"kind":"null"}]}`, false},
		{"omitted values", `{"kind":"row","table":"three"}`, false},
		{"empty values", `{"kind":"row","table":"three","values":[]}`, false},
		{"null values", `{"kind":"row","table":"three","values":null}`, false},
		{"duplicate arrays replace content", `{"kind":"row","table":"one","values":[{"kind":"text","data":"same record"}],"values":[{"kind":"text","data":"last"}]}`, true},
		{"duplicate arrays preserve decoder behavior", `{"kind":"row","table":"one","values":[{"kind":"text","data":"same record"}],"values":[{"kind":"null"}]}`, false},
		{"null then array", `{"kind":"row","table":"one","values":null,"values":[{"kind":"null"}]}`, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, callback := range []bool{false, true} {
				var onRow func(string, []Cell) error
				if callback {
					onRow = func(string, []Cell) error { return nil }
				}
				_, n, err := Read(t.Context(), bytes.NewReader(readerCellsInput(t, first, tc.next)), DefaultLimits(), nil, onRow)
				if tc.valid {
					if err != nil || n != 2 {
						t.Errorf("callback=%t rows=%d err=%v, want 2 rows", callback, n, err)
					}
				} else if !errors.Is(err, ErrInvalid) || n != 1 {
					t.Errorf("callback=%t rows=%d err=%v, want format error after first row", callback, n, err)
				}
			}
		})
	}
}

func TestNativeReadCallbackRetainsIndependentCellArrays(t *testing.T) {
	input := readerCellsInput(t,
		`{"kind":"row","table":"three","values":[{"kind":"text","data":"first"},{"kind":"text","data":"second"},{"kind":"text","data":"third"}]}`,
		`{"kind":"row","table":"one","values":[{"kind":"null"}]}`,
		`{"kind":"row","table":"three","values":[{"kind":"text"},{"kind":"text","data":"last"},{"kind":"null"}]}`,
	)
	var retained [][]Cell
	_, n, err := Read(t.Context(), bytes.NewReader(input), DefaultLimits(), nil, func(_ string, cells []Cell) error {
		retained = append(retained, cells)
		return nil
	})
	want := [][]Cell{
		{{Kind: "text", Data: "first"}, {Kind: "text", Data: "second"}, {Kind: "text", Data: "third"}},
		{{Kind: "null"}},
		{{Kind: "text"}, {Kind: "text", Data: "last"}, {Kind: "null"}},
	}
	if err != nil || n != 3 || !reflect.DeepEqual(retained, want) {
		t.Fatalf("retained=%v rows=%d err=%v", retained, n, err)
	}
}

func BenchmarkNativeReadCellArrays(b *testing.B) {
	for _, width := range []int{4, 24, 128} {
		b.Run(fmt.Sprintf("columns-%d", width), func(b *testing.B) {
			header := readerCellsHeader()
			header.Tables = header.Tables[:1]
			columns := make([]Column, width)
			values := make([]Cell, width)
			for i := range width {
				columns[i] = Column{Name: fmt.Sprintf("c%03d", i), Type: "text"}
				values[i] = Cell{Kind: "text", Data: "synthetic field"}
			}
			header.Tables[0].Columns = columns
			var data bytes.Buffer
			w, err := NewWriter(&data, header, DefaultLimits())
			if err != nil {
				b.Fatal(err)
			}
			const rows = 1000
			for range rows {
				if err := w.Row("one", values); err != nil {
					b.Fatal(err)
				}
			}
			if err := w.Close(); err != nil {
				b.Fatal(err)
			}
			b.ReportAllocs()
			b.SetBytes(int64(data.Len()))
			for b.Loop() {
				if _, n, err := Read(b.Context(), bytes.NewReader(data.Bytes()), DefaultLimits(), nil, nil); err != nil || n != rows {
					b.Fatal(n, err)
				}
			}
		})
	}
}
