package app

import (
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

func TestContactUploadVCardFoldedEncoding(t *testing.T) {
	const header = `FN;ALTREP="cid:abc;encoding=b;extra";ENCODING=QUOTED-PRINTABLE;PREF=1:`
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
