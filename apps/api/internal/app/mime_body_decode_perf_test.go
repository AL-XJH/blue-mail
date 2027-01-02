package app

import (
	"bytes"
	"encoding/base64"
	"io"
	"strconv"
	"strings"
	"testing"

	"golang.org/x/text/encoding"
	"golang.org/x/text/encoding/charmap"
	"golang.org/x/text/encoding/japanese"
	"golang.org/x/text/encoding/simplifiedchinese"
	textunicode "golang.org/x/text/encoding/unicode"
)

func TestDecodeMIMEBodyLargeCharsets(t *testing.T) {
	for _, tc := range []struct {
		label, text string
		codec       encoding.Encoding
	}{
		{"gbk", "中文账单 Budget 42\n", simplifiedchinese.GBK},
		{"gb2312", "中文账单 Budget 42\n", simplifiedchinese.GBK},
		{"windows-1252", "Café invoice £42\n", charmap.Windows1252},
		{"utf-16le", "ASCII invoice 42\n", textunicode.UTF16(textunicode.LittleEndian, textunicode.IgnoreBOM)},
		{"utf-16", "中文与 emoji 📩\n", textunicode.UTF16(textunicode.BigEndian, textunicode.UseBOM)},
		{"iso-2022-jp", "日本語のメール本文\n", japanese.ISO2022JP},
	} {
		for _, repeat := range []int{1, 8192, 65536} {
			t.Run(tc.label+"/"+strconv.Itoa(repeat), func(t *testing.T) {
				want := strings.Repeat(tc.text, repeat)
				body, err := tc.codec.NewEncoder().Bytes([]byte(want))
				if err != nil {
					t.Fatal(err)
				}
				before := bytes.Clone(body)
				if got := decodeMIMEBody(body, tc.label, "text/plain"); got != want {
					t.Errorf("decoded length=%d want=%d or contents differ", len(got), len(want))
				}
				if !bytes.Equal(body, before) {
					t.Error("source bytes changed during decoding")
				}
			})
		}
	}
}

func TestDecodeMIMEBodyLargeMalformedTailsMatchReader(t *testing.T) {
	for _, label := range []string{"gbk", "windows-1252", "utf-16le", "iso-2022-jp", "hz-gb-2312", "unknown-test-charset"} {
		t.Run(label, func(t *testing.T) {
			body := append(bytes.Repeat([]byte("invoice "), 8192), 0x81, 0x1b, '$')
			want := string(body)
			reader, err := charsetReader(label, bytes.NewReader(body))
			if err == nil {
				decoded, err := io.ReadAll(reader)
				if err == nil {
					want = string(decoded)
				}
			}
			if got := decodeMIMEBody(body, label, "text/plain"); got != want {
				t.Errorf("decoded length=%d want=%d or fallback differs", len(got), len(want))
			}
		})
	}
}

func TestDecodeMIMEBodyLargeGBKMessage(t *testing.T) {
	want := strings.TrimSpace(strings.Repeat("中文邮件正文 Budget 42 ", 8192))
	body, err := simplifiedchinese.GBK.NewEncoder().Bytes([]byte(want))
	if err != nil {
		t.Fatal(err)
	}
	raw := "Content-Type: text/plain; charset=gb2312\r\nContent-Transfer-Encoding: base64\r\n\r\n" + base64.StdEncoding.EncodeToString(body)
	msg, attachments, err := parseExternalIMAPRawForSnippet([]byte(raw))
	if err != nil || len(attachments) != 0 || msg.BodyText != want {
		t.Fatalf("body length=%d want=%d attachments=%d err=%v", len(msg.BodyText), len(want), len(attachments), err)
	}
}

var mimeBodyDecodeBenchmarkResult string

func BenchmarkDecodeMIMEBodyCharset(b *testing.B) {
	for _, tc := range []struct {
		label, text string
		codec       encoding.Encoding
	}{
		{"gbk", "中文邮件正文 Budget 42 ", simplifiedchinese.GBK},
		{"windows-1252", "Café invoice £42 ", charmap.Windows1252},
		{"utf-16le", "ASCII invoice 42 ", textunicode.UTF16(textunicode.LittleEndian, textunicode.IgnoreBOM)},
	} {
		for _, size := range []int{1024, 64 << 10, 512 << 10} {
			b.Run(tc.label+"/"+strconv.Itoa(size), func(b *testing.B) {
				want := strings.Repeat(tc.text, size/len(tc.text))
				body, err := tc.codec.NewEncoder().Bytes([]byte(want))
				if err != nil {
					b.Fatal(err)
				}
				b.SetBytes(int64(len(body)))
				b.ReportAllocs()
				b.ResetTimer()
				for b.Loop() {
					mimeBodyDecodeBenchmarkResult = decodeMIMEBody(body, tc.label, "text/plain")
				}
			})
		}
	}
}
