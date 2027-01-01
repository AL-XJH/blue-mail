package app

import (
	"fmt"
	"slices"
	"strings"
	"testing"
)

func TestContactImportVCard(t *testing.T) {
	owner, _ := searchTestUsers(t, newTestApp(t))
	data := strings.Join([]string{
		"\ufeffBEGIN:VCARD", "VERSION:4.0", `FN:Li\, 陈`, "  😀",
		`item1.EMAIL;TYPE="work,internet";ALTID="urn:one":PERSON@EXAMPLE.TEST`,
		"email;pref=2:two@example.test", "EMAIL:bad", `NOTE:a\;b\\c\npart`, "\t two",
		`CATEGORIES:Group\,One,A\;B,Work\\team`, "PHOTO:https://example.invalid/ignored", "END:VCARD",
		"begin:vcard", "VERSION:3.0", `N:Smith;Sam;;Dr.;Jr.`, "EMAIL:person@example.test", "EMAIL:sam@example.test", "CATEGORIES:a\\;b", "end:vcard",
		"BEGIN:VCARD", "VERSION:2.1", "FN;CHARSET=UTF-8;ENCODING=QUOTED-PRINTABLE:=E6=B5=8B=", "=E8=AF=95", "EMAIL;INTERNET:qp@example.test", "END:VCARD", "",
	}, "\r\n")
	out := sendContactFile(t, owner, "text/vcard; charset=utf-8", data, 200)
	if out.Total != 6 || out.Imported != 4 || out.Duplicates != 1 || out.Failed != 1 || len(out.Errors) != 1 || out.Errors[0].Row != 1 || out.GroupsCreated != 3 || out.MembershipsAdded != 7 {
		t.Fatal(out)
	}
	items := importedContacts(t, owner)
	first := items["person@example.test"]
	if first.Name != "Li, 陈 😀" || first.Note != "a;b\\c\npart two" || items["two@example.test"].Name != first.Name || items["sam@example.test"].Name != "Dr. Sam Smith Jr." || items["qp@example.test"].Name != "测试" {
		t.Fatal(items)
	}
	groups := searchTestList[contactGroup](t, owner, contactGroupPath)
	if len(groups) != 3 || groups[0].Name != "Group,One" || groups[1].Name != "A;B" || groups[2].Name != `Work\team` || !slices.Contains(groups[1].ContactIDs, items["sam@example.test"].ID) {
		t.Fatal(groups)
	}
	if got := sendContactFile(t, owner, "application/octet-stream", data, 200); got.Duplicates != 5 || got.MembershipsAdded != 0 {
		t.Fatal(got)
	}
}

func TestContactUploadVCardQuotedParameters(t *testing.T) {
	owner, _ := searchTestUsers(t, newTestApp(t))
	data := strings.Join([]string{
		"BEGIN:VCARD", "VERSION:4.0",
		`FN;ALTREP="https://example.test/name;encoding=base64;lang=en":原名`,
		"EMAIL:one@example.test", "EMAIL:two@example.test", "END:VCARD",
		"BEGIN:VCARD", "VERSION:2.1",
		`FN;ALTREP="cid:other;name";ENCODING=QUOTED-PRINTABLE:=E6=B5=8B=`,
		"=E8=AF=95", "EMAIL:qp@example.test", "END:VCARD",
		"BEGIN:VCARD", "VERSION:4.0",
		`FN;ALTREP="cid:other;name";ENCODING=b:VGVzdA==`,
		"EMAIL:bad@example.test", "END:VCARD",
	}, "\r\n")
	out := sendContactFile(t, owner, "text/vcard", data, 200)
	if out.Imported != 3 || out.Failed != 1 || len(out.Errors) != 1 || out.Errors[0].Row != 13 || out.Errors[0].Error != "unsupported vCard encoding" {
		t.Errorf("upload = %+v", out)
	}
	items := importedContacts(t, owner)
	if len(items) != 3 || items["one@example.test"].Name != "原名" || items["two@example.test"].Name != "原名" || items["qp@example.test"].Name != "测试" {
		t.Errorf("imported names = %q, %q, %q", items["one@example.test"].Name, items["two@example.test"].Name, items["qp@example.test"].Name)
	}
}

func TestContactUploadVCardCharsets(t *testing.T) {
	owner, _ := searchTestUsers(t, newTestApp(t))
	cases := []struct {
		label, fields, emailProperty, name, note string
		failed                                   int
	}{
		{label: "unspecified", fields: "FN:原名\nNOTE:备注", name: "原名", note: "备注"},
		{label: "UTF-8", fields: "FN;CHARSET=UTF-8;ENCODING=QUOTED-PRINTABLE:=E6=B5=8B=E8=AF=95\nNOTE;CHARSET=UTF-8:备注", name: "测试", note: "备注"},
		{label: "quoted mixed case", fields: "FN;CHARSET=\"uTf-8\":原名\nNOTE;CHARSET=\"UTF-8\":备注\nCATEGORIES;CHARSET=\"utf-8\":Team", emailProperty: "EMAIL;CHARSET=\"UTF-8\"", name: "原名", note: "备注"},
		{label: "ignored properties and quoted parameter contents", fields: `FN;ALTREP="cid:part;CHARSET=GBK":原名` + "\nX-TEXT;CHARSET=GBK:ignored", name: "原名"},
		{label: "GBK name with two addresses", fields: "FN;CHARSET=GBK;ENCODING=QUOTED-PRINTABLE:=C3=AB\nEMAIL:extra@example.test", failed: 2},
		{label: "quoted charset in structured name", fields: "N;CHARSET=\"GBK\";ENCODING=QUOTED-PRINTABLE:=C3=AB;Given;;;", failed: 1},
		{label: "encoded note", fields: "FN:Original\nNOTE;ENCODING=QUOTED-PRINTABLE;CHARSET=ISO-8859-1:=C3=AB", failed: 1},
		{label: "unencoded note", fields: "FN:Original\nNOTE;CHARSET=GBK:plain", failed: 1},
		{label: "email", fields: "FN:Original", emailProperty: "EMAIL;CHARSET=GBK", failed: 1},
		{label: "categories", fields: "FN:Original\nCATEGORIES;CHARSET=GBK:Ignored", failed: 1},
		{label: "empty charset", fields: "FN;CHARSET=:Original", failed: 1},
		{label: "valid card after failures", fields: "FN;CHARSET=UTF-8:后续", name: "后续"},
	}
	var data strings.Builder
	var wantErrors []contactImportError
	row, failed, imported := 1, 0, 0
	for i, tc := range cases {
		emailProperty := tc.emailProperty
		if emailProperty == "" {
			emailProperty = "EMAIL"
		}
		card := fmt.Sprintf("BEGIN:VCARD\nVERSION:2.1\n%s\n%s:card%d@example.test\nEND:VCARD\n", tc.fields, emailProperty, i)
		data.WriteString(card)
		for range tc.failed {
			wantErrors = append(wantErrors, contactImportError{Row: row, Error: "unsupported vCard charset"})
		}
		failed += tc.failed
		if tc.failed == 0 {
			imported++
		}
		row += strings.Count(card, "\n")
	}
	out := sendContactFile(t, owner, "text/vcard; charset=utf-8", data.String(), 200)
	if out.Total != imported+failed || out.Imported != imported || out.Failed != failed || out.Duplicates != 0 || !slices.Equal(out.Errors, wantErrors) || out.GroupsCreated != 1 || out.MembershipsAdded != 1 {
		t.Errorf("upload = %+v, want %d imported and %d failed with errors %+v", out, imported, failed, wantErrors)
	}
	items := importedContacts(t, owner)
	if len(items) != imported {
		t.Errorf("saved %d contacts, want %d", len(items), imported)
	}
	for i, tc := range cases {
		item, ok := items[fmt.Sprintf("card%d@example.test", i)]
		if tc.failed > 0 {
			if ok {
				t.Errorf("%s: saved a contact from a rejected card", tc.label)
			}
		} else if !ok || item.Name != tc.name || item.Note != tc.note {
			t.Errorf("%s: saved name %q note %q, want %q %q", tc.label, item.Name, item.Note, tc.name, tc.note)
		}
	}
	if _, ok := items["extra@example.test"]; ok {
		t.Error("saved the second address from a rejected card")
	}
	groups := searchTestList[contactGroup](t, owner, contactGroupPath)
	if len(groups) != 1 || groups[0].Name != "Team" || !slices.Equal(groups[0].ContactIDs, []string{items["card2@example.test"].ID}) {
		t.Errorf("groups = %+v", groups)
	}
	if again := sendContactFile(t, owner, "text/vcard", data.String(), 200); again.Imported != 0 || again.Duplicates != imported || again.Failed != failed || !slices.Equal(again.Errors, wantErrors) || again.GroupsCreated != 0 || again.MembershipsAdded != 0 {
		t.Errorf("replay = %+v", again)
	}
	corrected := "BEGIN:VCARD\nVERSION:2.1\nFN;CHARSET=UTF-8:毛\nEMAIL:card4@example.test\nEMAIL:extra@example.test\nEND:VCARD\n"
	if retry := sendContactFile(t, owner, "text/vcard", corrected, 200); retry.Imported != 2 || retry.Failed != 0 || retry.Duplicates != 0 {
		t.Errorf("corrected upload = %+v", retry)
	}
	items = importedContacts(t, owner)
	for _, email := range []string{"card4@example.test", "extra@example.test"} {
		if items[email].Name != "毛" {
			t.Errorf("corrected name for %s = %q, want 毛", email, items[email].Name)
		}
	}
}

func TestContactUploadVCardFoldedCharset(t *testing.T) {
	for _, charset := range []string{"UTF-8", "GBK"} {
		header := `FN;ALTREP="cid:part;CHARSET=GBK";CHARSET="` + charset + `";ENCODING=QUOTED-PRINTABLE:`
		for i := 1; i < len(header); i++ {
			data := strings.Join([]string{"BEGIN:VCARD", "VERSION:2.1", header[:i], " " + header[i:] + "=C3=AB", "EMAIL:test@example.test", "END:VCARD"}, "\r\n")
			var batch contactImportBatch
			if err := parseContactUploadVCards(data, &batch); err != nil {
				t.Fatal(err)
			}
			if charset == "UTF-8" {
				if len(batch.entries) != 1 || batch.entries[0].name != "ë" || batch.result.Failed != 0 {
					t.Errorf("%s fold at %d: entries = %+v, result = %+v", charset, i, batch.entries, batch.result)
				}
			} else if len(batch.entries) != 0 || batch.result.Failed != 1 || !slices.Equal(batch.result.Errors, []contactImportError{{Row: 1, Error: "unsupported vCard charset"}}) {
				t.Errorf("%s fold at %d: entries = %+v, result = %+v", charset, i, batch.entries, batch.result)
			}
		}
	}
}

func TestContactUploadVCardFoldedEncoding(t *testing.T) {
	for _, encoding := range []string{"QUOTED-PRINTABLE", `"QUOTED-PRINTABLE"`} {
		t.Run(encoding, func(t *testing.T) {
			header := `FN;ALTREP="cid:abc;encoding=b;extra";ENCODING=` + encoding + `;PREF=1:`
			for i := 1; i < len(header); i++ {
				data := strings.Join([]string{
					"BEGIN:VCARD", "VERSION:2.1", header[:i], " " + header[i:] + "=E6=B5=8B=",
					"=E8=AF=95", "EMAIL:test@example.test", "END:VCARD",
				}, "\r\n")
				var batch contactImportBatch
				if err := parseContactUploadVCards(data, &batch); err != nil {
					t.Fatal(err)
				}
				if len(batch.entries) != 1 || batch.entries[0].name != "测试" {
					t.Errorf("fold at %d: entries = %+v, errors = %+v", i, batch.entries, batch.result.Errors)
				}
			}
		})
	}
}

func TestContactUploadVCardSoftBreakWhitespace(t *testing.T) {
	cases := []struct{ label, fields, name, note string }{
		{"space", "FN;ENCODING=QUOTED-PRINTABLE:Given=\n Name\nNOTE;ENCODING=QUOTED-PRINTABLE:first=\n second", "Given Name", "first second"},
		{"multiple spaces", "FN;ENCODING=QUOTED-PRINTABLE:Given=\n  Name\nNOTE;ENCODING=QUOTED-PRINTABLE:first=\n  second=\n third", "Given  Name", "first  second third"},
		{"tab", "FN:Given Name\nNOTE;ENCODING=QUOTED-PRINTABLE:first=\n\tsecond", "Given Name", "first\tsecond"},
		{"unindented", "FN;ENCODING=QUOTED-PRINTABLE:=E5=90=8D=\n=E5=AD=97\nNOTE;ENCODING=QUOTED-PRINTABLE:first=20=\nsecond", "名字", "first second"},
		{"ordinary folds", "FN:Given \n Name\nNOTE:first \n\tsecond", "Given Name", "first second"},
		{"mixed folds", "FN;ENCODING=QUOTED-PRINTABLE:Given=\n Na\n me\nNOTE;ENCODING=QUOTED-PRINTABLE:first=\n se\n cond", "Given Name", "first second"},
		{"folded encoding parameter", "FN;ENCODING=\n QUOTED-PRINTABLE:Given=\n Name\nNOTE:header", "Given Name", "header"},
		{"structured name", "N;ENCODING=QUOTED-PRINTABLE:Family;Given=\n Name;;;\nNOTE:fallback", "Given Name Family", "fallback"},
	}
	for _, newline := range []struct{ label, value string }{{"LF", "\n"}, {"CRLF", "\r\n"}} {
		t.Run(newline.label, func(t *testing.T) {
			owner, _ := searchTestUsers(t, newTestApp(t))
			var data strings.Builder
			for i, tc := range cases {
				fmt.Fprintf(&data, "BEGIN:VCARD\nVERSION:2.1\n%s\nEMAIL:card%d@example.test\nEND:VCARD\n", tc.fields, i)
			}
			body := strings.ReplaceAll(data.String(), "\n", newline.value)
			out := sendContactFile(t, owner, "text/vcard; charset=utf-8", body, 200)
			if out.Total != len(cases) || out.Imported != len(cases) || out.Duplicates != 0 || out.Failed != 0 {
				t.Fatalf("upload = %+v", out)
			}
			checkSaved := func() {
				t.Helper()
				items := importedContacts(t, owner)
				if len(items) != len(cases) {
					t.Fatalf("saved %d contacts, want %d", len(items), len(cases))
				}
				for i, tc := range cases {
					got := items[fmt.Sprintf("card%d@example.test", i)]
					if got.Name != tc.name || got.Note != tc.note {
						t.Errorf("%s: saved name %q note %q, want %q %q", tc.label, got.Name, got.Note, tc.name, tc.note)
					}
				}
			}
			checkSaved()
			if out := sendContactFile(t, owner, "text/vcard", body, 200); out.Imported != 0 || out.Duplicates != len(cases) || out.Failed != 0 {
				t.Fatalf("replay = %+v", out)
			}
			checkSaved()
		})
	}
}

func TestContactUploadVCardPreferredName(t *testing.T) {
	owner, _ := searchTestUsers(t, newTestApp(t))
	data := strings.Join([]string{
		"BEGIN:VCARD", "VERSION:4.0",
		"item1.FN;LANGUAGE=zh;pref=1:首选", "FN;PREF=2;LANGUAGE=en:Other",
		"EMAIL:one@example.test", "EMAIL:two@example.test", "END:VCARD",
		"BEGIN:VCARD", "VERSION:4.0",
		"FN;PREF=2;LANGUAGE=en:Other", "FN;PREF=1;LANGUAGE=zh:首选",
		"EMAIL:three@example.test", "END:VCARD",
	}, "\r\n")
	if out := sendContactFile(t, owner, "text/vcard", data, 200); out.Imported != 3 || out.Failed != 0 {
		t.Fatal(out)
	}
	if out := sendContactFile(t, owner, "text/vcard", strings.ReplaceAll(data, "首选", "替换"), 200); out.Duplicates != 3 {
		t.Fatal(out)
	}
	items := importedContacts(t, owner)
	for _, email := range []string{"one@example.test", "two@example.test", "three@example.test"} {
		if got := items[email].Name; got != "首选" {
			t.Errorf("%s name = %q, want 首选", email, got)
		}
	}
}

func TestContactUploadVCardNamePreferenceBounds(t *testing.T) {
	for _, tc := range []struct{ label, fields, want string }{
		{"no preference", "FN:First\nFN:Last", "First"},
		{"equal rank", "FN;PREF=9:First\nFN;PREF=9:Last", "First"},
		{"invalid ranks", "FN;PREF=0:Zero\nFN;PREF=101:High\nFN;PREF=x:Text\nFN;PREF=100:Valid\nFN:Last", "Valid"},
		{"empty preferred", "FN;PREF=1:  \nFN;PREF=2: Second \nFN;PREF=1:", "Second"},
		{"fallback", "FN;PREF=1:\nN:Family;Given;;;", "Given Family"},
		{"quoted text", `FN;ALTREP="cid:name;PREF=1;lang=en":Other` + "\nFN;PREF=2:Chosen", "Chosen"},
		{"quoted preference", "FN;PREF=\"1\":First\nFN;PREF=2:Last", "First"},
		{"folded parameter", "FN;PRE\n F=3:First\nFN;PREF=5:Other", "First"},
	} {
		t.Run(tc.label, func(t *testing.T) {
			data := "BEGIN:VCARD\nVERSION:4.0\n" + tc.fields + "\nEMAIL:name@example.test\nEND:VCARD"
			var batch contactImportBatch
			if err := parseContactUploadVCards(data, &batch); err != nil {
				t.Fatal(err)
			}
			if len(batch.entries) != 1 || batch.entries[0].name != tc.want {
				t.Errorf("entries = %+v, want name %q", batch.entries, tc.want)
			}
		})
	}
}

func TestContactImportVCardErrors(t *testing.T) {
	owner, _ := searchTestUsers(t, newTestApp(t))
	data := "BEGIN:VCARD\nFN:no address\nEND:VCARD\n" +
		"BEGIN:VCARD\nEMAIL:lost@example.test\n" +
		"BEGIN:VCARD\nEMAIL:ok@example.test\nEND:VCARD\n" +
		"BEGIN:VCARD\nFN:Header\\nInjected\nEMAIL:bad@example.test\nEND:VCARD\n" +
		"BEGIN:VCARD\nFN;ENCODING=b:VGVzdA==\nEMAIL:encoded@example.test\nEND:VCARD\n" +
		"BEGIN:VCARD\nEMAIL:partial@example.test"
	out := sendContactFile(t, owner, "application/json", jsonEncode(contactUpload{Format: "vcf", Data: data}), 200)
	if out.Imported != 1 || out.Failed != 5 || len(out.Errors) != 5 {
		t.Fatal(out)
	}
	for i, row := range []int{1, 4, 9, 13, 17} {
		if out.Errors[i].Row != row {
			t.Fatal(out.Errors)
		}
	}
	if items := importedContacts(t, owner); len(items) != 1 || items["ok@example.test"].Name != "ok@example.test" {
		t.Fatal(items)
	}
	sendContactFile(t, owner, "text/x-vcard", "invalid\n", 400)
	sendContactFile(t, owner, "text/vcard", "BEGIN:VCARD\n"+strings.Repeat("EMAIL:a@example.test\n", maxContactImportRows+1)+"END:VCARD", 413)
}
