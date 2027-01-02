package nativedb

import (
	"bytes"
	"encoding/base64"
	"fmt"
	"strings"
	"testing"
)

func TestRowBase64ValidationMatchesValues(t *testing.T) {
	comparisons := 0
	check := func(data string, limit int) {
		t.Helper()
		for _, kind := range []string{"binary", "utf8"} {
			cell := Cell{Kind: kind, Data: data}
			_, want := cell.Value(limit)
			for _, nullable := range []bool{false, true} {
				comparisons++
				got := validateRow([]Column{{Name: "a", Nullable: nullable}}, []Cell{cell}, limit)
				if got != want {
					t.Fatalf("kind=%s bytes=%d limit=%d nullable=%t: validation=%v value=%v", kind, len(data), limit, nullable, got, want)
				}
			}
		}
	}
	for _, size := range []int{0, 1, 2, 3, 767, 768, 769, 3071, 3072, 3073, 32767, 32768, 32769, 65535, 65536} {
		for _, pattern := range [][]byte{[]byte("plain mail "), []byte("邮件😀"), {0xff, 0xfe, 0, 0x80}} {
			payload := bytes.Repeat(pattern, size/len(pattern)+1)[:size]
			encoded := base64.StdEncoding.EncodeToString(payload)
			for _, limit := range []int{size, size + 8, max(0, size-1)} {
				check(encoded, limit)
			}
			check("\r\n"+encoded+"\r\n", size+8)
			for _, suffix := range []string{"=", "AA==", "YQ==", "\nYQ==", " ", "\t", "!", "é"} {
				check(encoded+suffix, size+16)
			}
			if len(encoded) > 4 {
				for _, at := range []int{0, len(encoded) / 2, len(encoded) - 2} {
					for _, replacement := range []string{"=", "!", "\n", "\r\n"} {
						check(encoded[:at]+replacement+encoded[at+1:], size+16)
					}
					check(encoded[:at]+"\r\n"+encoded[at:], size+16)
				}
				check(encoded[:len(encoded)-1], size+8)
			}
		}
	}
	// Exercise multi-byte UTF-8 units split across consecutive decode buffers.
	for _, at := range []int{767, 768, 769, 3070, 3071, 3072, 12286, 12287, 12288, 12289} {
		for _, value := range []string{"é", "邮", "😀", string([]byte{0xf0, 0x9f, 0x98}), string([]byte{0xe9, 0x80}), string([]byte{0xc3})} {
			payload := strings.Repeat("a", at) + value + strings.Repeat("z", 65536)
			check(base64.StdEncoding.EncodeToString([]byte(payload)), len(payload))
		}
	}
	// A short padded value followed by a long stream must still fail.
	check("YQ=="+strings.Repeat("YWFh", 20000), 100000)
	for _, block := range []int{1024, 2048, 16384, 32768} {
		check(strings.Repeat("YWFh", block/4-1)+"YQ=="+strings.Repeat("YWFh", 20000), 100000)
	}
	t.Logf("compared %d row checks with materialized values", comparisons)
}

func BenchmarkRowBase64Validation(b *testing.B) {
	for _, kind := range []string{"binary", "utf8"} {
		for _, size := range []int{64, 64 << 10, 1 << 20} {
			b.Run(fmt.Sprintf("%s/%d", kind, size), func(b *testing.B) {
				values := []Cell{{Kind: kind, Data: base64.StdEncoding.EncodeToString(bytes.Repeat([]byte("mail"), size/4))}}
				columns := []Column{{Name: "a"}}
				b.SetBytes(int64(size))
				b.ReportAllocs()
				for b.Loop() {
					if err := validateRow(columns, values, size); err != nil {
						b.Fatal(err)
					}
				}
			})
		}
	}
}
