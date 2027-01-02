package app

import (
	"fmt"
	"strings"
	"testing"

	"golang.org/x/net/html"
	"golang.org/x/net/html/atom"
)

func translatedIsolationTable(count int) (*html.Node, []*html.Node, map[*html.Node]bool) {
	table := &html.Node{Type: html.ElementNode, DataAtom: atom.Table, Data: "table", Attr: []html.Attribute{{Key: "dir", Val: "rtl"}}}
	cells := make([]*html.Node, 0, count)
	fullyTranslated := make(map[*html.Node]bool, count)
	for i := range count {
		if i%2 == 0 {
			table.AppendChild(&html.Node{Type: html.ElementNode, DataAtom: atom.Tr, Data: "tr"})
		}
		cell := &html.Node{Type: html.ElementNode, DataAtom: atom.Td, Data: "td", Attr: []html.Attribute{{Key: "lang", Val: "ar"}}}
		text := &html.Node{Type: html.TextNode, Data: fmt.Sprintf("Status %d!", i)}
		cell.AppendChild(text)
		table.LastChild.AppendChild(cell)
		cells = append(cells, cell)
		fullyTranslated[text] = true
	}
	return table, cells, fullyTranslated
}

func TestTranslatedMailIsolationKeepsIndependentCells(t *testing.T) {
	for _, count := range []int{1, 8, 9, 40, 48, 63, 64, 65, 80, 81, 2000} {
		t.Run(fmt.Sprint(count), func(t *testing.T) {
			table, cells, fullyTranslated := translatedIsolationTable(count)
			pool := translatedMailIsolationNodes{batch: count >= 64}
			seen := make(map[*html.Node]bool, count)
			for i, cell := range cells {
				markTranslatedMailLanguage(cell, "en", fullyTranslated, &pool)
				isolation := cell.FirstChild
				if isolation == nil || isolation != cell.LastChild || isolation.DataAtom != atom.Bdi || isolation.Parent != cell || seen[isolation] {
					t.Fatalf("cell %d lost its independent isolation node", i)
				}
				seen[isolation] = true
				if got := isolation.FirstChild; got == nil || got != isolation.LastChild || got.Parent != isolation || got.Data != fmt.Sprintf("Status %d!", i) {
					t.Fatalf("cell %d lost or moved its translated text", i)
				}
			}
			for i, cell := range cells {
				isolation := cell.FirstChild
				if len(isolation.Attr) != 1 || isolation.Attr[0].Key != "dir" || isolation.Attr[0].Val != "ltr" {
					t.Fatalf("cell %d lost its direction attribute", i)
				}
				// Reusing an existing isolated translation must not create a wrapper.
				fullyTranslated[isolation] = true
				markTranslatedMailLanguage(cell, "en", fullyTranslated, &pool)
				if cell.FirstChild != isolation || cell.LastChild != isolation {
					t.Errorf("cell %d acquired a second isolation layer", i)
				}
			}
			if count > 1 {
				cells[0].FirstChild.Attr[0].Val = "auto"
				if cells[1].FirstChild.Attr[0].Val != "ltr" {
					t.Error("two cells share the same mutable attribute")
				}
				cells[0].FirstChild.Attr[0].Val = "ltr"
			}
			var rendered strings.Builder
			if err := html.Render(&rendered, table); err != nil {
				t.Fatal(err)
			}
			clean := NewHTMLPolicy().Sanitize(rendered.String())
			if strings.Count(clean, `<bdi dir="ltr">`) != count || !strings.Contains(clean, `<table dir="rtl">`) {
				t.Error("rendered table lost cell isolation or original table direction")
			}
		})
	}
}

func TestTranslateHTMLLargeRTLTableKeepsCellLayout(t *testing.T) {
	a := &App{policy: NewHTMLPolicy()}
	translateCachePut(translateProviderBuiltin, "en", "旧值", "New!")
	body := `<table dir="rtl">` + strings.Repeat(`<tr><td>旧值</td><td>旧值</td></tr>`, 1000) + `</table>`
	result, err := a.translateHTMLTextNodes(t.Context(), a.policy, body, "en", 6000)
	if err != nil {
		t.Fatal(err)
	}
	if result == nil {
		t.Fatal("translation returned no content")
	}
	if result.Truncated || strings.Count(result.TranslatedHTML, `<bdi dir="ltr">New!</bdi>`) != 2000 ||
		strings.Count(result.TranslatedHTML, "<tr>") != 1000 || !strings.Contains(result.TranslatedHTML, `<table dir="rtl">`) {
		t.Errorf("translated table changed: truncated=%t cells=%d rows=%d", result.Truncated, strings.Count(result.TranslatedHTML, "<bdi"), strings.Count(result.TranslatedHTML, "<tr>"))
	}
	if strings.Count(result.TranslatedText, "New!") != 2000 || strings.Contains(result.TranslatedText, "旧值") {
		t.Error("translated text lost or duplicated cell contents")
	}
}

func BenchmarkTranslatedMailIsolation(b *testing.B) {
	for _, count := range []int{1, 8, 9, 48, 2000} {
		for _, pooled := range []bool{false, true} {
			b.Run(fmt.Sprintf("cells=%d/pooled=%t", count, pooled), func(b *testing.B) {
				_, cells, fullyTranslated := translatedIsolationTable(count)
				b.ReportAllocs()
				for b.Loop() {
					pool := translatedMailIsolationNodes{batch: pooled && count >= 64}
					for _, cell := range cells {
						markTranslatedMailLanguage(cell, "en", fullyTranslated, &pool)
					}
					for _, cell := range cells {
						isolation := cell.FirstChild
						text := isolation.FirstChild
						isolation.RemoveChild(text)
						cell.RemoveChild(isolation)
						cell.AppendChild(text)
					}
				}
			})
		}
	}
}
