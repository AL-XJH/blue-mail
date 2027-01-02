package app

import (
	"encoding/json"
	"reflect"
	"strconv"
	"strings"
	"testing"
)

func checkJSONDecodeSlice(t testing.TB, input string) {
	t.Helper()
	var want []string
	if err := json.Unmarshal([]byte(input), &want); err != nil {
		want = nil
	}
	if got := jsonDecodeSlice(input); !reflect.DeepEqual(got, want) {
		t.Fatalf("input=%q: got %#v, want %#v", input, got, want)
	}
}

func TestJSONDecodeSliceMatchesStandardJSON(t *testing.T) {
	for _, input := range []string{
		"", "null", "[]", `[""]`, `["a"]`, `["reader@example.test"]`,
		`["  spaced address  "]`, `["o'brien@example.test"]`,
		`["a","b"]`, `[null]`, `["a",null]`, `["a",7]`,
		`["quote\"@example.test"]`, `["back\\slash@example.test"]`,
		`["\u0061@example.test"]`, `["\t"]`, `["非ASCII@example.test"]`,
		` ["a"] `, "[\n\"a\"\n]", `[ "a" ]`,
		`["a"] null`, `["a"][]`, `["a",]`, `["a"`, `"a"`, `{}`,
		`["` + strings.Repeat("x", 319) + `"]`,
		`["` + strings.Repeat("x", 320) + `"]`,
		`["` + strings.Repeat("x", 321) + `"]`,
	} {
		t.Run(strconv.Quote(input), func(t *testing.T) {
			checkJSONDecodeSlice(t, input)
		})
	}
	for i := range 256 {
		t.Run("raw-byte-"+strconv.Itoa(i), func(t *testing.T) {
			checkJSONDecodeSlice(t, `["`+string([]byte{byte(i)})+`"]`)
		})
	}
}

func TestJSONDecodeSliceResultsAreIndependent(t *testing.T) {
	const input = `["reader@example.test"]`
	first := jsonDecodeSlice(input)
	first[0] = "changed@example.test"
	if got := jsonDecodeSlice(input); !reflect.DeepEqual(got, []string{"reader@example.test"}) {
		t.Fatalf("another result changed: %v", got)
	}
}

func FuzzJSONDecodeSlice(f *testing.F) {
	for _, input := range []string{
		"", "null", "[]", `[""]`, `["reader@example.test"]`, `["a","b"]`,
		`["quote\"@example.test"]`, `["back\\slash@example.test"]`,
		`["非ASCII@example.test"]`, `["a",7]`, `[null]`, `["a"][]`,
		`["` + strings.Repeat("x", 320) + `"]`,
	} {
		f.Add(input)
	}
	f.Fuzz(func(t *testing.T, input string) {
		checkJSONDecodeSlice(t, input)
	})
}

var benchmarkJSONSliceResult []string

func BenchmarkJSONDecodeSlice(b *testing.B) {
	var single []string
	for i := range 256 {
		single = append(single, `["reader-`+strconv.Itoa(i)+`@example.test"]`)
	}
	for _, tc := range []struct {
		name   string
		inputs []string
	}{
		{"Empty", []string{""}},
		{"Null", []string{"null"}},
		{"EmptyArray", []string{"[]"}},
		{"SingleASCII", single},
		{"Escaped", []string{`["quote\"@example.test"]`}},
		{"Multiple", []string{`["first@example.test","second@example.test"]`}},
		{"Unicode", []string{`["非ASCII@example.test"]`}},
		{"Long", []string{`["` + strings.Repeat("x", 321) + `"]`}},
	} {
		b.Run(tc.name, func(b *testing.B) {
			b.ReportAllocs()
			i := 0
			for b.Loop() {
				benchmarkJSONSliceResult = jsonDecodeSlice(tc.inputs[i%len(tc.inputs)])
				i++
			}
		})
	}
}
