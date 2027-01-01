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
	const good = start + "FN;LANGUAGE=zh:原名\nFN;LANGUAGE=en:Name\nEMAIL:a@example.org\n" + end
	const second = "EMAIL:b@example.org\n"
	for i, tail := range []string{
		"text", "BEGIN:VCARD\n" + second + end, start + second, start + end, start + "VERSION:4.0\n" + second + end,
		start + "BEGIN:VCARD\n" + second + end, start + "EMAIL:A@example.org\n" + end,
		start + "EMAIL:bad\n" + end, start + "EMAIL:a@example.org\\nextra\n" + end,
		start + "FN:bad\\nname\n" + second + end, start + "NOTE:bad\\x\n" + second + end,
		start + "NOTE:one\nNOTE:two\n" + second + end,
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

func TestContactImportVCardPreferredNamePreviewApplyAndReplay(t *testing.T) {
	_, client, _ := newAdminPaginationTest(t)
	const path = "/api/me/contacts"
	var original Contact
	if status := client.do("POST", path, map[string]string{"email": "preferred@example.org", "name": "Original", "note": "keep"}, &original); status != 201 {
		t.Fatal(status)
	}
	data := strings.Join([]string{
		"BEGIN:VCARD", "VERSION:4.0",
		"item1.FN;LANGUAGE=zh;pref=1:首选", "FN;PREF=2;LANGUAGE=en:Other",
		"EMAIL:preferred@example.org", "EMAIL:alternate@example.org", "END:VCARD",
		"BEGIN:VCARD", "VERSION:4.0",
		"FN;PREF=2;LANGUAGE=en:Other", "FN;PRE", " F=1;LANGUAGE=zh:后选",
		"EMAIL:later@example.org", "END:VCARD",
		"BEGIN:VCARD", "VERSION:4.0", "FN;PREF=100:Next card",
		"EMAIL:next@example.org", "END:VCARD",
		"BEGIN:VCARD", "VERSION:3.0", "FN:Single name",
		"EMAIL:single@example.org", "END:VCARD",
	}, "\r\n")
	wantEmails := []string{"preferred@example.org", "alternate@example.org", "later@example.org", "next@example.org", "single@example.org"}
	wantActions := []string{"update", "create", "create", "create", "create"}
	list := func() []Contact {
		t.Helper()
		var out struct{ Items []Contact }
		if status := client.do("GET", path+"?sortBy=email", nil, &out); status != 200 {
			t.Fatal(status)
		}
		return out.Items
	}
	req := map[string]any{"vCard": data, "dryRun": true, "onConflict": "update"}
	var preview contactImportResult
	if status := client.do("POST", path, req, &preview); status != 200 || !preview.DryRun || preview.PreviewRevision == "" || !slices.Equal(preview.Emails, wantEmails) || !slices.Equal(preview.Actions, wantActions) {
		t.Fatalf("preview status=%d result=%+v", status, preview)
	}
	if got := list(); len(got) != 1 || got[0] != original {
		t.Fatal("preview changed contacts")
	}
	delete(req, "dryRun")
	req["previewRevision"] = preview.PreviewRevision
	var applied contactImportResult
	if status := client.do("POST", path, req, &applied); status != 200 || applied.Created != 4 || applied.Updated != 1 || !slices.Equal(applied.Actions, wantActions) || !slices.Equal(applied.Emails, wantEmails) {
		t.Fatalf("apply status=%d result=%+v", status, applied)
	}
	wantNames := map[string]string{
		"preferred@example.org": "首选",
		"alternate@example.org": "首选",
		"later@example.org":     "后选",
		"next@example.org":      "Next card",
		"single@example.org":    "Single name",
	}
	saved := list()
	if len(saved) != len(wantNames) {
		t.Fatalf("saved %d contacts, want %d", len(saved), len(wantNames))
	}
	for _, item := range saved {
		if want, ok := wantNames[item.Email]; !ok || item.Name != want {
			t.Errorf("contact %s name=%q want=%q", item.Email, item.Name, want)
		}
		if item.Email == original.Email && (item.ID != original.ID || item.Note != original.Note) {
			t.Error("updating the name changed identity or the omitted note")
		}
	}
	delete(req, "previewRevision")
	if status := client.do("POST", path, req, &applied); status != 200 || applied.Created != 0 || applied.Updated != 0 || applied.Skipped != len(saved) {
		t.Fatalf("replay status=%d result=%+v", status, applied)
	}
	if !slices.Equal(list(), saved) {
		t.Error("replay changed contacts")
	}
}

func TestContactImportVCardNamePreferenceBounds(t *testing.T) {
	for _, tc := range []struct{ label, fields, want string }{
		{"no preference", "FN:First\nFN:Last", "First"},
		{"equal rank", "FN;PREF=9:First\nFN;PREF=9:Last", "First"},
		{"preferred first", "FN;PREF=1:First\nFN;PREF=2:Last", "First"},
		{"preferred last", "FN;PREF=2:First\nFN;PREF=1:Last", "Last"},
		{"invalid ranks", "FN;PREF=0:Zero\nFN;PREF=101:High\nFN;PREF=x:Text\nFN;PREF=100:Valid\nFN:Last", "Valid"},
		{"all invalid ranks", "FN;PREF=-1:First\nFN;PREF=001:Last", "First"},
		{"empty preferred", "FN;PREF=1:  \nFN;PREF=2: Second \nFN;PREF=1:", "Second"},
		{"empty later", "FN;PREF=2:First\nFN;PREF=1:", "First"},
		{"explicit empty", "N:Family;Given;;;\nFN:", ""},
		{"quoted text", "FN;ALTREP=\"cid:name;PREF=1;lang=en\":Other\nFN;PREF=2:Chosen", "Chosen"},
		{"folded parameter", "FN;PRE\n F=3:First\nFN;PREF=5:Other", "First"},
		{"group and case", "item1.fn;pref=1;language=zh:首选\nFN;PREF=2:Other", "首选"},
		{"quoted preference", "FN;PREF=\"1\":First\nFN;PREF=2:Last", "First"},
	} {
		t.Run(tc.label, func(t *testing.T) {
			data := "BEGIN:VCARD\nVERSION:4.0\n" + tc.fields + "\nEMAIL:one@example.org\nEMAIL:two@example.org\nEND:VCARD"
			items, err := parseContactVCards(data)
			if err != nil {
				t.Fatal(err)
			}
			if len(items) != 2 {
				t.Fatalf("parsed %d contacts, want 2", len(items))
			}
			for i, item := range items {
				if item.Name == nil || *item.Name != tc.want {
					t.Errorf("contact %d name=%v want=%q", i, item.Name, tc.want)
				}
			}
		})
	}
}
