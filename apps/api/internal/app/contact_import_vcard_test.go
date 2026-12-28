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
