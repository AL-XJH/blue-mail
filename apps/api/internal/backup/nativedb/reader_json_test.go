package nativedb

import (
	"bytes"
	"strings"
	"testing"
)

func TestNativeReadJSONLineBoundaries(t *testing.T) {
	row := `{"kind":"row","table":"one","values":[{"kind":"text","data":"line\\n and \"quoted\""}]}`
	for _, tc := range []struct {
		name, line string
		valid      bool
	}{
		{"ordinary", row, true},
		{"leading spaces", " \t" + row, true},
		{"trailing whitespace", row + " \t\r", true},
		{"long trailing whitespace", row + strings.Repeat(" \t", 40000), true},
		{"empty line", "", false},
		{"whitespace line", " \t\r", false},
		{"null record", "null", false},
		{"second object", row + " {}", false},
		{"second null", row + " null", false},
		{"second number", row + " 1", false},
		{"incomplete suffix", row + " {", false},
		{"non-JSON whitespace", row + "\u00a0", false},
		{"unknown field", strings.Replace(row, `"table":`, `"extra":1,"table":`, 1), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			input := readerCellsInput(t, tc.line, row)
			for _, callback := range []bool{false, true} {
				var onRow func(string, []Cell) error
				var calls int
				if callback {
					onRow = func(string, []Cell) error { calls++; return nil }
				}
				_, n, err := Read(t.Context(), bytes.NewReader(input), DefaultLimits(), nil, onRow)
				if tc.valid {
					if err != nil || n != 2 || callback && calls != 2 {
						t.Errorf("callback=%t rows=%d calls=%d err=%v, want two complete rows", callback, n, calls, err)
					}
				} else if err != ErrInvalid || n != 0 || calls != 0 {
					t.Errorf("callback=%t rows=%d calls=%d err=%v, want format error before row callback", callback, n, calls, err)
				}
			}
		})
	}
}

func TestNativeReadAlternatingJSONRecordSizes(t *testing.T) {
	var data bytes.Buffer
	w, err := NewWriter(&data, readerCellsHeader(), DefaultLimits())
	if err != nil {
		t.Fatal(err)
	}
	values := []string{"first", strings.Repeat("large row ", 220000), "middle", strings.Repeat("another row ", 210000), "last"}
	for _, value := range values {
		if err := w.Row("one", []Cell{{Kind: "text", Data: value}}); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	for _, callback := range []bool{false, true} {
		var onRow func(string, []Cell) error
		var calls int
		if callback {
			onRow = func(table string, cells []Cell) error {
				if table != "one" || len(cells) != 1 || cells[0].Data != values[calls] {
					t.Errorf("row %d content differs", calls)
				}
				calls++
				return nil
			}
		}
		if _, n, err := Read(t.Context(), bytes.NewReader(data.Bytes()), DefaultLimits(), nil, onRow); err != nil || n != int64(len(values)) || callback && calls != len(values) {
			t.Errorf("callback=%t rows=%d calls=%d err=%v", callback, n, calls, err)
		}
	}
}
