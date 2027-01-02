package app

import (
	"encoding/base64"
	"fmt"
	"mime"
	netmail "net/mail"
	"reflect"
	"strings"
	"testing"

	"golang.org/x/text/encoding"
	"golang.org/x/text/encoding/japanese"
	"golang.org/x/text/encoding/simplifiedchinese"
)

func parseAddressHeaderIndependentWords(value string) ([]*netmail.Address, error) {
	parser := netmail.AddressParser{WordDecoder: &mime.WordDecoder{CharsetReader: headerCharsetReader}}
	return parser.ParseList(value)
}

func addressHeaderEncodedWord(tb testing.TB, charset string, enc encoding.Encoding, value string) string {
	tb.Helper()
	data, err := enc.NewEncoder().String(value)
	if err != nil {
		tb.Fatal(err)
	}
	return "=?" + charset + "?B?" + base64.StdEncoding.EncodeToString([]byte(data)) + "?="
}

func TestAddressHeaderCharsetReuse(t *testing.T) {
	gbk := func(value string) string {
		return addressHeaderEncodedWord(t, "gbk", simplifiedchinese.GBK, value)
	}
	gbkTag := addressHeaderEncodedWord(t, "gb2312*zh-CN", simplifiedchinese.GBK, "其他, 团队")
	jis := addressHeaderEncodedWord(t, "shift_jis", japanese.ShiftJIS, "日本語")
	hz := addressHeaderEncodedWord(t, "hz-gb-2312", simplifiedchinese.HZGB2312, "中文")
	longWord := gbk(strings.Repeat("a", 1025) + "中文")
	for _, tc := range []struct {
		name  string
		value string
	}{
		{"repeated differing sizes", gbk("很长的名字, 团队") + " <first@example.test>, " + gbk("短") + " <second@example.test>, " + gbk("中等姓名") + " <third@example.test>"},
		{"mixed charsets", gbk("中文") + " <first@example.test>, " + jis + " <second@example.test>, " + gbkTag + " <third@example.test>"},
		{"adjacent words", gbk("名字,") + "\r\n\t" + gbk(" 团队") + " <first@example.test>"},
		{"stateful words", hz + " =?hz-gb-2312?B?QVNDSUk=?= <first@example.test>, " + hz + " <second@example.test>"},
		{"long word fallback", gbk("短") + " <first@example.test>, " + longWord + " <second@example.test>, " + gbk("中文") + " <third@example.test>"},
		{"unknown charset", gbk("中文") + " <first@example.test>, =?unknown-charset?B?YWJj?= <second@example.test>"},
		{"invalid transfer", gbk("中文") + " <first@example.test>, =?gbk?B?%%%?= <second@example.test>"},
		{"quoted literal", `"=?gbk?B?suLK1A==?=" <first@example.test>`},
		{"plain", "Person <first@example.test>, second@example.test"},
		{"utf8", "=?utf-8?Q?Caf=C3=A9?= <first@example.test>"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			want, wantErr := parseAddressHeaderIndependentWords(tc.value)
			got, gotErr := parseAddressHeader(tc.value)
			if fmt.Sprint(gotErr) != fmt.Sprint(wantErr) || !reflect.DeepEqual(got, want) {
				t.Fatalf("address parsing changed: got=%v err=%v want=%v err=%v", got, gotErr, want, wantErr)
			}
		})
	}
}

func BenchmarkAddressHeaderCharsetReuse(b *testing.B) {
	for _, charset := range []string{"gbk", "ascii", "utf-8"} {
		var fields []string
		for i := range 50 {
			name := "Example team"
			if charset == "gbk" {
				name = addressHeaderEncodedWord(b, charset, simplifiedchinese.GBK, "测试团队, 成员")
			} else if charset == "utf-8" {
				name = mime.BEncoding.Encode(charset, "测试团队, 成员")
			}
			fields = append(fields, fmt.Sprintf("%s <person%d@example.test>", name, i))
		}
		header := strings.Join(fields, ", ")
		b.Run(charset, func(b *testing.B) {
			for _, parser := range []struct {
				name  string
				parse func(string) ([]*netmail.Address, error)
			}{{"independent", parseAddressHeaderIndependentWords}, {"reused", parseAddressHeader}} {
				b.Run(parser.name, func(b *testing.B) {
					b.ReportAllocs()
					for b.Loop() {
						items, err := parser.parse(header)
						if err != nil || len(items) != 50 {
							b.Fatalf("items=%d err=%v", len(items), err)
						}
					}
				})
			}
		})
	}
}
