package nativedb

import (
	"bytes"
	"encoding/base64"
	"fmt"
	"reflect"
	"testing"
)

func TestEncodeCellBase64BytesAndLimits(t *testing.T) {
	for _, kind := range []string{"string", "text-bytes", "binary"} {
		for _, size := range []int{0, 1, 2, 3, (32 << 10) - 1, 32 << 10, (32 << 10) + 1, (1 << 20) + 1} {
			t.Run(fmt.Sprintf("%s/%d", kind, size), func(t *testing.T) {
				raw := bytes.Repeat([]byte("邮件🙂"), size/10)
				raw = append(raw, bytes.Repeat([]byte("x"), size%10)...)
				if kind == "binary" && size > 0 {
					raw[0] = 255
				}
				var input any = raw
				var wantValue any = bytes.Clone(raw)
				wantKind := "binary"
				if kind == "string" {
					input = string(raw)
				}
				if kind != "binary" {
					wantValue, wantKind = string(raw), "utf8"
				}
				limit := max(size, 1)
				wantData := base64.StdEncoding.EncodeToString(raw)
				cell, err := EncodeCell(input, kind == "text-bytes", limit)
				if err != nil || cell.Kind != wantKind || cell.Data != wantData {
					t.Fatalf("kind=%s bytes=%d err=%v", cell.Kind, len(cell.Data), err)
				}
				value, err := cell.Value(limit)
				if err != nil || !reflect.DeepEqual(value, wantValue) {
					t.Fatalf("roundtrip type=%T err=%v", value, err)
				}
				if size > 0 {
					if _, err := EncodeCell(input, kind == "text-bytes", size-1); err != ErrInvalid {
						t.Fatalf("field limit err=%v", err)
					}
				}
				if _, err := EncodeCell(bytes.Repeat([]byte("z"), size), false, limit); err != nil {
					t.Fatal(err)
				}
				if cell.Data != wantData {
					t.Fatal("later cell changed retained output")
				}
			})
		}
	}
}

func BenchmarkEncodeCellBase64(b *testing.B) {
	for _, kind := range []string{"string", "text-bytes", "binary"} {
		for _, size := range []int{64, 64 << 10, 1 << 20} {
			b.Run(fmt.Sprintf("%s/%d", kind, size), func(b *testing.B) {
				var input any = bytes.Repeat([]byte("mail"), size/4)
				if kind == "string" {
					input = string(input.([]byte))
				}
				b.SetBytes(int64(size))
				b.ReportAllocs()
				b.ResetTimer()
				for b.Loop() {
					cell, err := EncodeCell(input, kind == "text-bytes", size)
					if err != nil || len(cell.Data) == 0 {
						b.Fatal(err)
					}
				}
			})
		}
	}
}
