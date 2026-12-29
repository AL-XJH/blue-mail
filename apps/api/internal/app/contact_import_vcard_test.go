package app

import (
	"fmt"
	"slices"
	"strings"
	"testing"
)

func TestContactImportVCardPreviewApplyAndReplay(t *testing.T) {
	_, client, _ := newAdminPaginationTest(t)
	const path = "/api/me/contacts"
	var original Contact
	if status := client.do("POST", path, map[string]string{"email": "a@example.org", "name": "Original", "note": "retain"}, &original); status != 201 {
		t.Fatal(status)
	}
	// The web exporter folds UTF-8 lines at 75 bytes, including within escapes.
	prefix := strings.Repeat("名", 23) + "!"
	data := "\ufeffBEGIN:VCARD\r\nVERSION:4.0\r\nFN:" + prefix + "\\,\r\n 甲\\;乙\r\nEMAIL:O'Brien@example.org\r\nNOTE:" + prefix[:len(prefix)-1] + "\\\r\n nNext: a\\\\b\r\nEND:VCARD\r\n" +
		"\nbegin:vcard\nversion:3.0\nitem1.email;type=HOME,INTERNET:A@EXAMPLE.ORG\nEMAIL;PREF=2:b@exam\n\tple.org\nFN;ALTREP=\"cid:part;extra\";CHARSET=UTF-8:Group\nTEL:123\nend:vcard"
	run := func(dry bool, mode string, actions ...string) {
		t.Helper()
		var result contactImportResult
		status := client.do("POST", path, map[string]any{"vCard": data, "dryRun": dry, "onConflict": mode}, &result)
		if status != 200 || result.DryRun != dry || !slices.Equal(result.Actions, actions) || !slices.Equal(result.Emails, []string{"o'brien@example.org", "a@example.org", "b@example.org"}) {
			t.Fatalf("status=%d result=%+v", status, result)
		}
	}
	list := func() []Contact {
		t.Helper()
		var out struct{ Items []Contact }
		if status := client.do("GET", path+"?sortBy=email", nil, &out); status != 200 {
			t.Fatal(status)
		}
		return out.Items
	}
	run(true, "update", "create", "update", "create")
	if got := list(); len(got) != 1 || got[0] != original {
		t.Fatal("preview changed address book")
	}
	run(false, "", "create", "skip", "create")
	if got := list(); len(got) != 3 || got[0] != original || got[1].Name != "Group" || got[1].Note != "" || got[2].Name != prefix+",甲;乙" || got[2].Note != strings.Repeat("名", 23)+"\nNext: a\\b" {
		t.Fatalf("wrong contacts: %+v", got)
	}
	run(false, "update", "skip", "update", "skip")
	original.Name = "Group"
	if list()[0] != original {
		t.Fatal("omitted note or identity changed")
	}
	run(false, "update", "skip", "skip", "skip")
}

func TestContactImportVCardRejectsInvalidBatch(t *testing.T) {
	_, client, _ := newAdminPaginationTest(t)
	const path = "/api/me/contacts"
	const start = "BEGIN:VCARD\nVERSION:4.0\n"
	const end = "END:VCARD\n"
	const good = start + "EMAIL:a@example.org\n" + end
	const second = "EMAIL:b@example.org\n"
	for i, tail := range []string{
		"text", "BEGIN:VCARD\n" + second + end, start + second, start + end, start + "VERSION:4.0\n" + second + end,
		start + "BEGIN:VCARD\n" + second + end, start + "EMAIL:A@example.org\n" + end,
		start + "EMAIL:bad\n" + end, start + "EMAIL:a@example.org\\nextra\n" + end,
		start + "FN:bad\\nname\n" + second + end, start + "NOTE:bad\\x\n" + second + end,
		start + "FN:one\nFN:two\n" + second + end, start + "NOTE:one\nNOTE:two\n" + second + end,
		start + "FN;ENCODING=QUOTED-PRINTABLE:Name\n" + second + end,
		start + "NOTE;CHARSET=ISO-8859-1:text\n" + second + end,
		start + "NOTE;VALUE=uri:https://example.org/\n" + second + end,
		start + second + "NOTE:a\n " + strings.Repeat("x", 16384) + "\n" + end,
	} {
		if status := client.do("POST", path, map[string]any{"vCard": good + tail}, nil); status != 400 {
			t.Fatalf("case %d status=%d", i, status)
		}
	}
	for _, payload := range []map[string]any{
		{"vCard": ""}, {"vCard": " " + good}, {"vCard": good, "email": "other@example.org"}, {"vCard": good, "id": "missing"}, {"vCard": good, "items": []any{}},
	} {
		if status := client.do("POST", path, payload, nil); status != 400 {
			t.Fatal(status)
		}
	}
	var out struct{ Items []Contact }
	if status := client.do("GET", path, nil, &out); status != 200 || len(out.Items) != 0 {
		t.Fatal("partially imported invalid input")
	}
	var emails strings.Builder
	for i := range 500 {
		fmt.Fprintf(&emails, "EMAIL:item%d@example.org\n", i)
	}
	data := start + emails.String() + end
	if status := client.do("POST", path, map[string]any{"vCard": data + good}, nil); status != 400 {
		t.Fatal(status)
	}
	var result contactImportResult
	if status := client.do("POST", path, map[string]any{"vCard": data}, &result); status != 200 || result.Created != 500 {
		t.Fatal(status, result.Created)
	}
}

func TestContactImportVCardStructuredNameFallback(t *testing.T) {
	_, client, _ := newAdminPaginationTest(t)
	const path = "/api/me/contacts"
	for _, fields := range []map[string]string{
		{"email": "z@example.org", "note": "Local note"},
		{"email": "saved@example.org", "name": "Saved name"},
	} {
		if status := client.do("POST", path, fields, nil); status != 201 {
			t.Fatal(status)
		}
	}
	card := func(version, body string) string {
		return "BEGIN:VCARD\nVERSION:" + version + "\n" + body + "\nEND:VCARD\n"
	}
	const structured = "item1.n;ALTREP=\"cid:part;extra\":Du\\;Pont;Anne\\,Marie;Jean,Luc;Dr.;Jr.\\\\\n\tIV"
	data := card("3.0", structured+"\nEMAIL:z@example.org\nEMAIL:a@example.org\nEMAIL:saved@example.org") +
		card("4.0", "N:Ng;Kai;;;\nFN:Chosen name\nEMAIL:formatted@example.org") +
		card("4.0", "N:Ng;Kai;;;\nFN:\nEMAIL:blank@example.org") +
		card("3.0", "N;CHARSET=ISO-8859-1:Ng;Kai;;;\nN:invalid\\q;ignored;;;\nEMAIL:opaque@example.org") +
		card("4.0", "N:Ng;Kai\\nOther;;;\nEMAIL:multiline@example.org") +
		card("4.0", "N:"+strings.Repeat("x", 121)+";;;;\nEMAIL:long@example.org") +
		card("4.0", "N:;Kai\nEMAIL:short@example.org") +
		card("4.0", "N:;;;;\nEMAIL:nameless@example.org") +
		card("4.0", "EMAIL:missing@example.org")
	req := map[string]any{"vCard": data, "dryRun": true, "onConflict": "fill"}
	wantEmails := []string{"z@example.org", "a@example.org", "saved@example.org", "formatted@example.org", "blank@example.org", "opaque@example.org", "multiline@example.org", "long@example.org", "short@example.org", "nameless@example.org", "missing@example.org"}
	wantActions := []string{"update", "create", "skip", "create", "create", "create", "create", "create", "create", "create", "create"}
	var plan contactImportResult
	if status := client.do("POST", path, req, &plan); status != 200 || plan.PreviewRevision == "" || !slices.Equal(plan.Emails, wantEmails) || !slices.Equal(plan.Actions, wantActions) {
		t.Fatalf("preview status=%d result=%+v", status, plan)
	}
	if len(plan.ChangedFields) != len(wantEmails) || !slices.Equal(plan.ChangedFields[0], []string{"name"}) || len(plan.ChangedFields[2]) != 0 {
		t.Fatalf("preview changed fields: %v", plan.ChangedFields)
	}
	list := func() map[string]Contact {
		t.Helper()
		var out struct{ Items []Contact }
		if status := client.do("GET", path, nil, &out); status != 200 {
			t.Fatal(status)
		}
		contacts := make(map[string]Contact, len(out.Items))
		for _, item := range out.Items {
			contacts[item.Email] = item
		}
		return contacts
	}
	if got := list(); len(got) != 2 || got["z@example.org"].Name != "z@example.org" {
		t.Fatal("preview wrote contacts")
	}
	delete(req, "dryRun")
	req["previewRevision"] = plan.PreviewRevision
	var applied contactImportResult
	if status := client.do("POST", path, req, &applied); status != 200 || !slices.Equal(applied.Actions, wantActions) {
		t.Fatalf("apply status=%d result=%+v", status, applied)
	}
	const name = "Dr. Anne,Marie Jean Luc Du;Pont Jr.\\IV"
	wantNames := []string{name, name, "Saved name", "Chosen name", "blank@example.org", "opaque@example.org", "multiline@example.org", "long@example.org", "Kai", "nameless@example.org", "missing@example.org"}
	got := list()
	if len(got) != len(wantNames) || got["z@example.org"].Note != "Local note" {
		t.Fatal("apply did not preserve the local note and expected contacts")
	}
	for i, email := range wantEmails {
		if got[email].Name != wantNames[i] {
			t.Errorf("contact %s name=%q want=%q", email, got[email].Name, wantNames[i])
		}
	}
	delete(req, "previewRevision")
	if status := client.do("POST", path, req, &applied); status != 200 || applied.Skipped != len(wantNames) {
		t.Fatalf("repeat status=%d result=%+v", status, applied)
	}
}

func TestContactImportVCard21MobileAddressBook(t *testing.T) {
	_, client, _ := newAdminPaginationTest(t)
	const path = "/api/me/contacts"
	const data = "BEGIN:VCARD\r\nVERSION:2.1\r\n" +
		"N;CHARSET=UTF-8;ENCODING=QUOTED-PRINTABLE:Other;Name;;;\r\n" +
		"FN;CHARSET=UTF-8;ENCODING=QUOTED-PRINTABLE:=E5=BC=\r\n=A0=E4=B8=\r\n=89\r\n" +
		"EMAIL;HOME;INTERNET;PREF:A@EXAMPLE.ORG\r\n" +
		"item2.email;internet;work;encoding=quoted-printable:b=40example.org\r\n" +
		"NOTE;ENCODING=QUOTED-PRINTABLE;CHARSET=utf-8:before=0D=0Aafter=3D=5Cn\r\nEND:VCARD\r\n" +
		"BEGIN:VCARD\nVERSION:2.1\nN;ENCODING=QUOTED-PRINTABLE:Du=3bPont;Anne=2CMarie;;;\n" +
		"NOTE;ALTREP=\"cid:ENCODING=QUOTED-PRINTABLE\":literal=\nEMAIL:c@example.org\nEND:VCARD\n" +
		"BEGIN:VCARD\nVERSION:4.0\nFN:Modern=3D\nEMAIL:d@example.org\nEND:VCARD"
	req := map[string]any{"vCard": data, "dryRun": true}
	var preview contactImportResult
	if status := client.do("POST", path, req, &preview); status != 200 || preview.PreviewRevision == "" || preview.Created != 4 ||
		!slices.Equal(preview.SourceRecords, []int{1, 1, 2, 3}) || !slices.Equal(preview.Emails, []string{"a@example.org", "b@example.org", "c@example.org", "d@example.org"}) {
		t.Fatalf("preview status=%d result=%+v", status, preview)
	}
	delete(req, "dryRun")
	req["previewRevision"] = preview.PreviewRevision
	req["vCard"] = strings.Replace(data, "=89", "=80", 1)
	if status := client.do("POST", path, req, nil); status != 409 {
		t.Fatalf("changed name status=%d", status)
	}
	req["vCard"] = data
	var result contactImportResult
	if status := client.do("POST", path, req, &result); status != 200 || result.Created != 4 {
		t.Fatalf("apply status=%d", status)
	}
	delete(req, "previewRevision")
	if status := client.do("POST", path, req, &result); status != 200 || result.Skipped != 4 {
		t.Fatalf("replay status=%d", status)
	}
	var list struct{ Items []Contact }
	if status := client.do("GET", path+"?sortBy=email", nil, &list); status != 200 || len(list.Items) != 4 {
		t.Fatal("unexpected list")
	}
	for i, c := range list.Items {
		wantName := []string{"张三", "张三", "Anne,Marie Du;Pont", "Modern=3D"}[i]
		wantNote := []string{"before\r\nafter=\\n", "before\r\nafter=\\n", "literal=", ""}[i]
		if c.Email != preview.Emails[i] || c.Name != wantName || c.Note != wantNote {
			t.Errorf("contact %d=%+v", i, c)
		}
	}
}

func TestContactImportVCard21RejectsBrokenTextAtomically(t *testing.T) {
	_, client, _ := newAdminPaginationTest(t)
	const path = "/api/me/contacts"
	const first = "BEGIN:VCARD\nVERSION:2.1\nEMAIL;INTERNET:a@example.org\nEND:VCARD\n"
	const qp = ";ENCODING=QUOTED-PRINTABLE:"
	for i, field := range []string{
		"FN" + qp + "=GG", "FN" + qp + "=FF", "NOTE" + qp + "=C2", "NOTE" + qp + "=00", "NOTE" + qp + "=A",
		"FN" + qp + "A=0AB", "EMAIL" + qp + "x@example.org=0D=0A", "EMAIL;BASE64:invalid",
		"NOTE;CHARSET=UTF-16" + qp + "=E9", "FN;ENCODING=BASE64:YWJj", "NOTE;ENCODING=QUOTED-PRINTABLE" + qp + "note",
		"NOTE;CHARSET=ISO-8859-1:é", "NOTE;CHARSET=WINDOWS-1252" + qp + "=81", "NOTE;CHARSET=ISO-8859-1" + qp + "é",
		"FN;CHARSET=ISO-8859-1;CHARSET=UTF-8" + qp + "=E9", "NOTE;CHARSET=ISO-8859-1" + qp + "=00",
		"NOTE" + qp + strings.Repeat("ab=\n", 8193) + "end",
	} {
		data := first + "BEGIN:VCARD\nVERSION:2.1\n" + field + "\nEMAIL:b@example.org\nEND:VCARD"
		if status := client.do("POST", path, map[string]string{"vCard": data}, nil); status != 400 {
			t.Errorf("invalid case %d status=%d", i, status)
		}
	}
	for _, version := range []string{"3.0", "4.0"} {
		for _, field := range []string{"FN" + qp + "=41", "NOTE;CHARSET=WINDOWS-1252" + qp + "=E9", "EMAIL;INTERNET:c@example.org"} {
			data := first + "BEGIN:VCARD\nVERSION:" + version + "\n" + field + "\nEMAIL:b@example.org\nEND:VCARD"
			if status := client.do("POST", path, map[string]string{"vCard": data}, nil); status != 400 {
				t.Errorf("legacy parameter in %s status=%d", version, status)
			}
		}
	}
	var list struct{ Items []Contact }
	if status := client.do("GET", path, nil, &list); status != 200 || len(list.Items) != 0 {
		t.Fatal("invalid file wrote contacts")
	}
}

func TestContactImportVCard21WesternCharacterSets(t *testing.T) {
	_, client, _ := newAdminPaginationTest(t)
	const path = "/api/me/contacts"
	const data = "BEGIN:VCARD\r\nVERSION:2.1\r\n" +
		"FN;CHARSET=iso-8859-1;ENCODING=QUOTED-PRINTABLE:Jos=E9 =\r\nM=FCller\r\n" +
		"NOTE;ENCODING=QUOTED-PRINTABLE;CHARSET=\"Windows-1252\":Caf=E9 =96 =80\r\n" +
		"EMAIL;INTERNET:one@example.org\r\nEND:VCARD\r\n" +
		"BEGIN:VCARD\nVERSION:2.1\n" +
		"N;ENCODING=QUOTED-PRINTABLE;CHARSET=ISO-8859-1:Du=3BPont;Andr=E9;;;\n" +
		"EMAIL:two@example.org\nEND:VCARD\n" +
		"BEGIN:VCARD\nVERSION:4.0\nFN:UTF-8 你好\nEMAIL:three@example.org\nEND:VCARD"
	var preview contactImportResult
	if status := client.do("POST", path, map[string]any{"vCard": data, "dryRun": true}, &preview); status != 200 || preview.Created != 3 || preview.PreviewRevision == "" || !slices.Equal(preview.SourceRecords, []int{1, 2, 3}) {
		t.Fatalf("preview status=%d created=%d", status, preview.Created)
	}
	var result contactImportResult
	if status := client.do("POST", path, map[string]any{"vCard": data, "previewRevision": preview.PreviewRevision}, &result); status != 200 || result.Created != 3 {
		t.Fatalf("apply status=%d created=%d", status, result.Created)
	}
	var out struct{ Items []Contact }
	if status := client.do("GET", path+"?sortBy=email", nil, &out); status != 200 || len(out.Items) != 3 {
		t.Fatalf("list status=%d count=%d", status, len(out.Items))
	}
	for i, want := range []struct{ email, name, note string }{
		{"one@example.org", "José Müller", "Café – €"},
		{"three@example.org", "UTF-8 你好", ""},
		{"two@example.org", "André Du;Pont", ""},
	} {
		if got := out.Items[i]; got.Email != want.email || got.Name != want.name || got.Note != want.note {
			t.Errorf("unexpected decoded contact at position %d", i)
		}
	}
	if status := client.do("POST", path, map[string]any{"vCard": data}, &result); status != 200 || result.Skipped != 3 {
		t.Fatalf("replay status=%d skipped=%d", status, result.Skipped)
	}
}

func TestContactImportVCardSkipsLargePhotos(t *testing.T) {
	_, client, _ := newAdminPaginationTest(t)
	const path = "/api/me/contacts"
	const start = "BEGIN:VCARD\r\nVERSION:"
	const end = "\r\nEND:VCARD\r\n"
	chunk := strings.Repeat("abcd", 18)
	data := start + "2.1\r\nPHOTO;ENCODING=BASE64;JPEG:\r\n" + strings.Repeat(chunk+"\r\n", 300) + "AA==\r\nEMAIL;INTERNET:a@example.org" + end +
		start + "3.0\r\nFN:Second\r\nitem1.photo;ENCODING=b;TYPE=JPEG:" + strings.Repeat("\r\n "+chunk, 300) + "\r\n EMAIL:folded@example.org\r\nEMAIL:b@example.org" + end +
		start + "4.0\r\nEMAIL:c@example.org\r\nPHOTO:data:image/png;base64," + strings.Repeat(chunk, 300) + "\r\nNOTE:After photo" + end
	var plan contactImportResult
	if status := client.do("POST", path, map[string]any{"vCard": data, "dryRun": true}, &plan); status != 200 || plan.Created != 3 || plan.PreviewRevision == "" || !slices.Equal(plan.Emails, []string{"a@example.org", "b@example.org", "c@example.org"}) {
		t.Fatalf("preview status=%d plan=%+v", status, plan)
	}
	for _, bad := range []string{
		"PHOTO:data\r\n" + data,
		data + start + "4.0\r\nPHOTO:data\r\nEMAIL:invalid" + end,
		data + start + "2.1\r\nPHOTO;ENCODING=BASE64:\r\n" + chunk + "\r\nBEGIN:VCARD\r\nEMAIL:d@example.org" + end,
		data + start + "4.0\r\nEMAIL:d@example.org\r\nNOTE:PHOTO:" + strings.Repeat(chunk, 300) + end,
	} {
		if status := client.do("POST", path, map[string]string{"vCard": bad}, nil); status != 400 {
			t.Fatalf("invalid photo boundary status=%d", status)
		}
	}
	if status := client.do("POST", path, map[string]string{"vCard": data, "previewRevision": plan.PreviewRevision}, nil); status != 200 {
		t.Fatalf("confirmation status=%d", status)
	}
	var list struct{ Items []Contact }
	if status := client.do("GET", path+"?sortBy=email", nil, &list); status != 200 || len(list.Items) != 3 || list.Items[1].Name != "Second" || list.Items[2].Note != "After photo" {
		t.Fatal("lost contact data around photo")
	}
}

func TestContactImportVCard21IgnoredPropertySoftBreaks(t *testing.T) {
	_, client, _ := newAdminPaginationTest(t)
	const path = "/api/me/contacts"
	const start = "BEGIN:VCARD\r\nVERSION:2.1\r\n"
	const end = "\r\nEND:VCARD\r\n"
	for _, tc := range []struct{ field, email string }{
		{"ADR;HOME;ENCODING=QUOTED-PRINTABLE:;;Line=\r\nEMAIL:continuation@example.org", "one@example.org"},
		{"item1.ORG;encoding=\"quoted-printable\":First=\r\nSecond=\r\nThird", "two@example.org"},
		{"TITLE;X-LABEL=\"a;ENCODING=QUOTED-PRINTABLE:b\":literal=", "three@example.org"},
	} {
		data := start + tc.field + "\r\nEMAIL:" + tc.email + end
		var plan contactImportResult
		if status := client.do("POST", path, map[string]any{"vCard": data, "dryRun": true}, &plan); status != 200 || plan.Created != 1 || !slices.Equal(plan.Emails, []string{tc.email}) {
			t.Errorf("status=%d emails=%v want only %s", status, plan.Emails, tc.email)
		}
	}
}
