package app

import (
	"encoding/json"
	"io"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"strings"
	"testing"
)

func previousGoogleDictForm(texts []string) string {
	form := url.Values{}
	for _, text := range texts {
		form.Add("q", text)
	}
	return form.Encode()
}

func TestGoogleDictFormMatchesStandardEncoding(t *testing.T) {
	allBytes := make([]byte, 256)
	for i := range allBytes {
		allBytes[i] = byte(i)
	}
	cases := [][]string{
		nil, {}, {""}, {"", ""}, {"hello world", "~_-.*+&=/%?\r\n\t"},
		{strings.Repeat("中日한😀 +&=/%", 150), "", "same", "same"},
		{strings.Repeat(string(allBytes), 8)},
		{strings.Repeat("ASCII punctuation +&=/", 100)},
		{strings.Repeat("no_escape-_.~", 200)},
	}
	rng := rand.New(rand.NewPCG(13, 37))
	for range 100 {
		texts := make([]string, 1+rng.IntN(16))
		for i := range texts {
			data := make([]byte, rng.IntN(800))
			for j := range data {
				data[j] = byte(rng.Uint32())
			}
			texts[i] = string(data)
		}
		cases = append(cases, texts)
	}
	for i, texts := range cases {
		got, want := encodeGoogleDictForm(texts), previousGoogleDictForm(texts)
		if got != want {
			t.Errorf("case %d encoded bytes differ: got %d bytes, want %d", i, len(got), len(want))
		}
	}
}

func TestGoogleDictFormPreservesBatchesAndResponseOrder(t *testing.T) {
	texts := make([]string, 24)
	for i := range texts {
		texts[i] = strings.Repeat("中", 240) + string(rune('a'+i)) + " +&=%/?"
	}
	calls, offset := 0, 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		end := min(offset+16, len(texts))
		expected := texts[offset:end]
		raw, err := io.ReadAll(r.Body)
		if err != nil {
			t.Error(err)
		}
		if string(raw) != previousGoogleDictForm(expected) || r.ContentLength != int64(len(raw)) {
			t.Error("request form bytes or content length changed")
		}
		if r.Method != http.MethodPost || r.Header.Get("Content-Type") != "application/x-www-form-urlencoded" ||
			r.URL.Query().Get("client") != "dict-chrome-ex" || r.URL.Query().Get("sl") != "auto" || r.URL.Query().Get("tl") != "en" {
			t.Error("request method, content type or language parameters changed")
		}
		values, err := url.ParseQuery(string(raw))
		if err != nil || !reflect.DeepEqual(values["q"], expected) {
			t.Error("form values or their order changed")
		}
		out := make([][]string, len(expected))
		for i, text := range expected {
			out[i] = []string{"translated:" + text, "zh"}
		}
		json.NewEncoder(w).Encode(out)
		offset = end
	}))
	t.Cleanup(server.Close)
	overrideEndpoints(t, server.URL, "http://127.0.0.1:1/unused", "http://127.0.0.1:1/unused")
	out, err := googleDictTranslate(t.Context(), texts, "en")
	if err != nil {
		t.Fatal(err)
	}
	if calls != 2 || len(out) != len(texts) {
		t.Fatalf("calls=%d results=%d, want 2/%d", calls, len(out), len(texts))
	}
	for i, got := range out {
		if got.text != "translated:"+texts[i] || got.source != "zh" {
			t.Errorf("response %d changed", i)
		}
	}
}

var googleDictFormSink string

func BenchmarkGoogleDictFormEncoding(b *testing.B) {
	for _, tc := range []struct {
		name  string
		texts []string
	}{
		{"shortEnglish", []string{"Hello world", "Please review this message."}},
		{"longEnglish", repeatDictFormText(strings.Repeat("Please review this message. ", 9), 16)},
		{"CJK4000", repeatDictFormText(strings.Repeat("中", 250), 16)},
		{"mixed4000", repeatDictFormText(strings.Repeat("中A +&%/?", 31), 16)},
	} {
		b.Run(tc.name, func(b *testing.B) {
			for _, impl := range []struct {
				name   string
				encode func([]string) string
			}{{"previous", previousGoogleDictForm}, {"current", encodeGoogleDictForm}} {
				b.Run(impl.name, func(b *testing.B) {
					b.ReportAllocs()
					for b.Loop() {
						googleDictFormSink = impl.encode(tc.texts)
					}
				})
			}
		})
	}
}

func repeatDictFormText(text string, count int) []string {
	texts := make([]string, count)
	for i := range texts {
		texts[i] = text
	}
	return texts
}
