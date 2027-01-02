package app

import (
	"fmt"
	"slices"
	"strings"
	"testing"
)

func TestContactUploadVCardStructuredNames(t *testing.T) {
	cases := []struct {
		label, fields, name string
		failed              bool
	}{
		{"component lists", "N:Family;Given;Middle,Extra;Dr.,Prof.;Jr.,III", "Dr. Prof. Given Middle Extra Family Jr. III", false},
		{"escaped punctuation", "N:Family\\;Name;Given\\,Name;Middle,Extra;Dr.;Jr.\\\\IV", "Dr. Given,Name Middle Extra Family;Name Jr.\\IV", false},
		{"folded list", "N:Family;Given;Middle,\n Extra;;", "Given Middle Extra Family", false},
		{"quoted printable", "N;ENCODING=QUOTED-PRINTABLE:Family;Given;Middle=2CExtra;;", "Given Middle Extra Family", false},
		{"formatted name first", "FN:Chosen\nN:Family;Given;Middle,Extra;;", "Chosen", false},
		{"formatted name last", "N:Family;Given;Middle,Extra;;\nFN:Chosen", "Chosen", false},
		{"empty components", "N: ; Given ; ,Middle,, Extra, ; ; ", "Given Middle Extra", false},
		{"name boundary", "N:;" + strings.Repeat("名", 120) + ";;;", strings.Repeat("名", 120), false},
		{"overlong fallback", "N:;" + strings.Repeat("名", 121) + ";;;", "", true},
		{"formatted name overrides long fallback", "N:;" + strings.Repeat("x", 121) + ";;;\nFN:Chosen", "Chosen", false},
	}
	for _, newline := range []string{"\n", "\r\n"} {
		t.Run(fmt.Sprintf("newline %q", newline), func(t *testing.T) {
			owner, _ := searchTestUsers(t, newTestApp(t))
			var data strings.Builder
			var wantErrors []contactImportError
			row, imported := 1, 0
			for i, tc := range cases {
				card := fmt.Sprintf("BEGIN:VCARD\nVERSION:4.0\n%s\nEMAIL:name%d@example.test\nNOTE:kept\nCATEGORIES:Names\nEND:VCARD\n", tc.fields, i)
				data.WriteString(strings.ReplaceAll(card, "\n", newline))
				if tc.failed {
					wantErrors = append(wantErrors, contactImportError{Row: row, Error: "invalid name"})
				} else {
					imported++
				}
				row += strings.Count(card, "\n")
			}
			out := sendContactFile(t, owner, "text/vcard; charset=utf-8", data.String(), 200)
			if out.Total != len(cases) || out.Imported != imported || out.Failed != len(wantErrors) || !slices.Equal(out.Errors, wantErrors) || out.GroupsCreated != 1 || out.MembershipsAdded != imported {
				t.Fatalf("upload result = %+v", out)
			}
			contacts := importedContacts(t, owner)
			for i, tc := range cases {
				item, ok := contacts[fmt.Sprintf("name%d@example.test", i)]
				if tc.failed {
					if ok {
						t.Errorf("%s: rejected fallback was saved", tc.label)
					}
				} else if !ok || item.Name != tc.name || item.Note != "kept" {
					t.Errorf("%s: saved name = %q, note = %q, want name = %q", tc.label, item.Name, item.Note, tc.name)
				}
			}
			groups := searchTestList[contactGroup](t, owner, contactGroupPath)
			if len(groups) != 1 || groups[0].Name != "Names" || len(groups[0].ContactIDs) != imported {
				t.Fatalf("groups = %+v", groups)
			}
			again := sendContactFile(t, owner, "application/json", jsonEncode(contactUpload{Format: "vcard", Data: data.String()}), 200)
			if again.Imported != 0 || again.Duplicates != imported || again.Failed != len(wantErrors) || !slices.Equal(again.Errors, wantErrors) || again.GroupsCreated != 0 || again.MembershipsAdded != 0 {
				t.Fatalf("replay result = %+v", again)
			}
		})
	}
}
