package app

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

func jsonSliceListItems(count int) []string {
	items := make([]string, count)
	for i := range items {
		items[i] = fmt.Sprintf("reader-%03d@example.test", i)
	}
	return items
}

func TestJSONDecodeSliceAddressLists(t *testing.T) {
	for _, count := range []int{0, 1, 15, 16, 32, 100, 255, 256, 257, 500} {
		t.Run(fmt.Sprint(count), func(t *testing.T) {
			items := jsonSliceListItems(count)
			compact := jsonEncode(items)
			spaced, err := json.MarshalIndent(items, "", " ")
			if err != nil {
				t.Fatal(err)
			}
			for _, data := range []string{compact, string(spaced), compact + " null",
				strings.TrimSuffix(compact, "]") + ",null]",
				strings.TrimSuffix(compact, "]") + ",7]",
			} {
				checkJSONDecodeSlice(t, data)
			}
		})
	}
	items := jsonSliceListItems(100)
	items[0] = "literal\","
	items[1] = "back\\slash"
	items[2] = "非 ASCII 地址"
	items[3] = "line\nbreak"
	items[4] = items[5]
	encoded := jsonEncode(items)
	checkJSONDecodeSlice(t, encoded)
	checkJSONDecodeSlice(t, strings.Replace(encoded, "reader-006", string([]byte{255})+"reader-006", 1))
	first := jsonDecodeSlice(encoded)
	first[0] = "changed@example.test"
	if got := jsonDecodeSlice(encoded); len(got) != len(items) || got[0] != items[0] {
		t.Fatalf("another result changed: %v", got)
	}
}

func BenchmarkJSONDecodeSliceAddressLists(b *testing.B) {
	for _, count := range []int{1, 4, 16, 32, 100, 256, 500} {
		b.Run(fmt.Sprint(count), func(b *testing.B) {
			input := jsonEncode(jsonSliceListItems(count))
			b.ReportAllocs()
			b.ResetTimer()
			for b.Loop() {
				benchmarkJSONSliceResult = jsonDecodeSlice(input)
			}
		})
	}
	spaced, _ := json.MarshalIndent(jsonSliceListItems(100), "", " ")
	for _, tc := range []struct{ name, input string }{
		{"LongSingle", jsonEncode([]string{strings.Repeat("x", 64<<10)})},
		{"Spaced100", string(spaced)},
	} {
		b.Run(tc.name, func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				benchmarkJSONSliceResult = jsonDecodeSlice(tc.input)
			}
		})
	}
}
