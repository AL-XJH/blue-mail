package nativedb

import (
	"bytes"
	"encoding/base64"
	"fmt"
	"reflect"
	"testing"
)

func TestCellBase64ValuesAndLimits(t *testing.T) {
	for _, tc := range []struct {
		name  string
		cell  Cell
		limit int
		want  []byte
		valid bool
	}{
		{"empty-binary", Cell{Kind: "binary"}, 1, []byte{}, true},
		{"empty-text", Cell{Kind: "utf8"}, 1, []byte{}, true},
		{"binary", Cell{Kind: "binary", Data: "AP8B"}, 3, []byte{0, 255, 1}, true},
		{"unicode", Cell{Kind: "utf8", Data: "6YKu5Lu2"}, 6, []byte("邮件"), true},
		{"padded", Cell{Kind: "utf8", Data: "YWI="}, 2, []byte("ab"), true},
		{"line-breaks", Cell{Kind: "utf8", Data: "YW\r\nJj"}, 6, []byte("abc"), true},
		{"encoded-limit", Cell{Kind: "utf8", Data: "YW\r\nJj"}, 3, nil, false},
		{"decoded-limit", Cell{Kind: "binary", Data: "YWJj"}, 2, nil, false},
		{"invalid-text", Cell{Kind: "utf8", Data: "/w=="}, 8, nil, false},
		{"non-ascii-encoding", Cell{Kind: "binary", Data: "邮件"}, 8, nil, false},
		{"invalid-encoding-text", Cell{Kind: "binary", Data: string([]byte{255})}, 8, nil, false},
		{"padding-bits-two", Cell{Kind: "binary", Data: "Zh=="}, 8, nil, false},
		{"padding-bits-one", Cell{Kind: "utf8", Data: "Zm9="}, 8, nil, false},
		{"truncated", Cell{Kind: "binary", Data: "YWI"}, 8, nil, false},
		{"trailing", Cell{Kind: "binary", Data: "YQ==AA"}, 8, nil, false},
		{"space", Cell{Kind: "binary", Data: "YW Jj"}, 8, nil, false},
		{"plain-invalid-text", Cell{Kind: "text", Data: string([]byte{255})}, 8, nil, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, materialize := range []bool{false, true} {
				got, err := tc.cell.decode(tc.limit, materialize)
				if !tc.valid {
					if err != ErrInvalid {
						t.Fatalf("materialize=%v: got %v, err=%v", materialize, got, err)
					}
					continue
				}
				var want any = tc.want
				if materialize && tc.cell.Kind == "utf8" {
					want = string(tc.want)
				}
				if err != nil || !reflect.DeepEqual(got, want) {
					t.Fatalf("materialize=%v: got %#v err=%v, want %#v", materialize, got, err, want)
				}
			}
		})
	}
}

func BenchmarkCellBase64Validation(b *testing.B) {
	for _, kind := range []string{"binary", "utf8"} {
		for _, size := range []int{64, 64 << 10, 1 << 20} {
			b.Run(fmt.Sprintf("%s/%d", kind, size), func(b *testing.B) {
				cell := Cell{Kind: kind, Data: base64.StdEncoding.EncodeToString(bytes.Repeat([]byte("mail"), size/4))}
				b.SetBytes(int64(size))
				b.ReportAllocs()
				b.ResetTimer()
				for b.Loop() {
					if _, err := cell.decode(size, false); err != nil {
						b.Fatal(err)
					}
				}
			})
		}
	}
}
