package app

import (
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
)

func TestContactUploadVCardQuotedEncodings(t *testing.T) {
	cases := []struct{ label, fields, name, note, problem string }{
		{"quoted printable", `FN;CHARSET="UTF-8";ENCODING="QUOTED-PRINTABLE":=E6=B5=8B=` +
			"\n=E8=AF=95\n" + `NOTE;ENCODING="QUOTED-PRINTABLE":first=` + "\n second", "测试", "first second", ""},
		{"8bit", `FN;ENCODING="8BIT":名字` + "\n" + `NOTE;ENCODING="8BIT":备注\n下一行`, "名字", "备注\n下一行", ""},
		{"7bit", `FN;ENCODING="7BIT":Given Name` + "\n" + `NOTE;ENCODING="7BIT":first\nsecond`, "Given Name", "first\nsecond", ""},
		{"mixed case", `FN;eNcOdInG="qUoTeD-pRiNtAbLe":Given=20Name` + "\n" + `NOTE;encoding="8bit":literal=20`, "Given Name", "literal=20", ""},
		{"structured name", `N;ENCODING="QUOTED-PRINTABLE":Family;Given=` + "\n Name;;;\nNOTE:fallback", "Given Name Family", "fallback", ""},
		{"8bit trailing equals", `FN;ENCODING="8BIT":Name=` + "\n" + `NOTE;ENCODING="8BIT":Note=`, "Name=", "Note=", ""},
		{"unsupported encoding", `FN;ENCODING="BASE64":TmFtZQ==`, "", "", "unsupported vCard encoding"},
		{"unsupported charset", `FN;CHARSET="GBK";ENCODING="QUOTED-PRINTABLE":=C3=AB`, "", "", "unsupported vCard charset"},
		{"invalid UTF-8", `FN;ENCODING="QUOTED-PRINTABLE":=FF`, "", "", "invalid vCard encoding"},
	}
	for _, newline := range []struct{ label, value string }{{"LF", "\n"}, {"CRLF", "\r\n"}} {
		t.Run(newline.label, func(t *testing.T) {
			owner, _ := searchTestUsers(t, newTestApp(t))
			var data strings.Builder
			wantErrors := []contactImportError{}
			wantImported := 0
			for i, tc := range cases {
				row := strings.Count(data.String(), "\n") + 1
				fmt.Fprintf(&data, "BEGIN:VCARD\nVERSION:2.1\n%s\nEMAIL;ENCODING=\"7BIT\":card%d@example.test\nCATEGORIES;ENCODING=\"QUOTED-PRINTABLE\":W=6Frk\nEND:VCARD\n", tc.fields, i)
				if tc.problem == "" {
					wantImported++
				} else {
					wantErrors = append(wantErrors, contactImportError{Row: row, Error: tc.problem})
				}
			}
			body := strings.ReplaceAll(data.String(), "\n", newline.value)
			out := sendContactFile(t, owner, "text/vcard; charset=utf-8", body, 200)
			if out.Total != len(cases) || out.Imported != wantImported || out.Duplicates != 0 || out.Failed != len(wantErrors) || !slices.Equal(out.Errors, wantErrors) || out.GroupsCreated != 1 || out.MembershipsAdded != wantImported {
				t.Fatalf("upload = %+v, want %d imported and errors %v", out, wantImported, wantErrors)
			}
			items := importedContacts(t, owner)
			if len(items) != wantImported {
				t.Fatalf("saved %d contacts, want %d", len(items), wantImported)
			}
			var wantMembers []string
			for i, tc := range cases {
				email := fmt.Sprintf("card%d@example.test", i)
				item, ok := items[email]
				if tc.problem != "" {
					if ok {
						t.Errorf("%s: failed card was saved", tc.label)
					}
					continue
				}
				if !ok || item.Name != tc.name || item.Note != tc.note {
					t.Errorf("%s: saved name %q note %q, want %q %q", tc.label, item.Name, item.Note, tc.name, tc.note)
				}
				wantMembers = append(wantMembers, item.ID)
			}
			groups := searchTestList[contactGroup](t, owner, contactGroupPath)
			slices.Sort(wantMembers)
			if len(groups) != 1 {
				t.Fatalf("groups = %d, want only Work", len(groups))
			}
			members := slices.Clone(groups[0].ContactIDs)
			slices.Sort(members)
			if groups[0].Name != "Work" || !slices.Equal(members, wantMembers) {
				t.Error("group name or membership differs from imported cards")
			}
			again := sendContactFile(t, owner, "application/json", jsonEncode(contactUpload{Format: "vcard", Data: body}), 200)
			if again.Total != out.Total || again.Imported != 0 || again.Duplicates != wantImported || again.Failed != len(wantErrors) || !slices.Equal(again.Errors, wantErrors) || again.GroupsCreated != 0 || again.MembershipsAdded != 0 {
				t.Fatalf("replay = %+v", again)
			}
			if !maps.Equal(importedContacts(t, owner), items) {
				t.Error("replay changed saved contacts")
			}
		})
	}
}
