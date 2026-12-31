package app

import (
	"fmt"
	"slices"
	"strings"
	"testing"
)

func TestContactImportCSVPreviewApplyAndReplay(t *testing.T) {
	_, client, _ := newAdminPaginationTest(t)
	const path = "/api/me/contacts"
	var prior Contact
	if code := client.do("POST", path, map[string]string{"email": "a@example.org", "name": "Original", "note": "keep"}, &prior); code != 201 {
		t.Fatal(code)
	}
	const data = "\ufeffName,Given Name,Family Name,E-mail 1 - Type,E-mail 1 - Value,Email 2 - Value,Notes\r\n" +
		"\"Last, First\",,,Home, A@EXAMPLE.ORG ,b@example.org,\r\n" +
		",Sam,Lee,,,c@example.org,\"first line\r\nnext \"\"quoted\"\" line\"\r\n"
	req := map[string]any{"csv": data, "dryRun": true, "onConflict": "update"}
	var preview contactImportResult
	if code := client.do("POST", path, req, &preview); code != 200 || !preview.DryRun || preview.PreviewRevision == "" || !slices.Equal(preview.Emails, []string{prior.Email, "b@example.org", "c@example.org"}) || !slices.Equal(preview.Actions, []string{"update", "create", "create"}) {
		t.Fatalf("invalid preview, status %d", code)
	}
	list := func() []Contact {
		t.Helper()
		var out struct{ Items []Contact }
		if code := client.do("GET", path+"?sortBy=email", nil, &out); code != 200 {
			t.Fatal(code)
		}
		return out.Items
	}
	req["dryRun"] = false
	req["previewRevision"] = preview.PreviewRevision
	req["csv"] = strings.Replace(data, "Sam", "Other", 1)
	if code := client.do("POST", path, req, nil); code != 409 || !slices.Equal(list(), []Contact{prior}) {
		t.Fatalf("stale preview status %d", code)
	}
	req["csv"] = data
	var result contactImportResult
	if code := client.do("POST", path, req, &result); code != 200 || result.Updated != 1 || result.Created != 2 || !slices.Equal(result.Emails, preview.Emails) {
		t.Fatal(code)
	}
	prior.Name = "Last, First"
	if got := list(); len(got) != 3 || got[0] != prior || got[1].Name != prior.Name || got[1].Note != "" || got[2].Name != "Sam Lee" || got[2].Note != "first line\nnext \"quoted\" line" {
		t.Fatal("CSV fields did not round trip")
	}
	delete(req, "previewRevision")
	if code := client.do("POST", path, req, &result); code != 200 || result.Skipped != 3 {
		t.Fatal(code)
	}
	req["csv"] = "备注,邮箱,姓名\n 新备注 ,a@example.org, \n"
	prior.Note = "新备注"
	if code := client.do("POST", path, req, &result); code != 200 || result.Updated != 1 || list()[0] != prior {
		t.Fatal("empty name erased existing field")
	}
}

func TestContactImportCSVNoteSeparators(t *testing.T) {
	owner, _ := searchTestUsers(t, newTestApp(t))
	t.Run("file", func(t *testing.T) {
		var data strings.Builder
		data.WriteString("email,notes\r\n")
		note := strings.Repeat(",", 50) + "\r\nsecond \"\"line\"\""
		for i := range maxContactImportRows {
			fmt.Fprintf(&data, "file%d@example.test,\"%s\"\r\n", i, note)
		}
		out := sendContactFile(t, owner, "text/csv", data.String(), 200)
		if out.Imported != maxContactImportRows || out.Failed != 0 {
			t.Fatalf("imported %d, failed %d", out.Imported, out.Failed)
		}
		want := strings.Repeat(",", 50) + "\nsecond \"line\""
		if got := importedContacts(t, owner)["file4999@example.test"].Note; got != want {
			t.Fatalf("last note = %q, want %q", got, want)
		}
	})
	t.Run("text", func(t *testing.T) {
		var data strings.Builder
		data.WriteString("email,notes\n")
		note := strings.Repeat(";", 260)
		for i := range maxContactImportItems {
			fmt.Fprintf(&data, "text%d@example.test,%s\n", i, note)
		}
		var result contactImportResult
		owner.check(t, "POST", contactPath, jsonEncode(map[string]string{"csv": data.String()}), 200, &result)
		if result.Created != maxContactImportItems || importedContacts(t, owner)["text499@example.test"].Note != note {
			t.Fatalf("created %d, expected all notes to be preserved", result.Created)
		}
	})
}

func TestContactCSVWidthBoundaries(t *testing.T) {
	for _, sep := range []string{",", ";", "\t"} {
		// The quoted field spans physical lines and contains escaped quotes.
		field := "\"first\"\"" + strings.Repeat(sep, 300) + "\r\n\r\nlast\""
		row := strings.Repeat(sep, 100) + field + strings.Repeat(sep, 155)
		if contactCSVTooWide(row+"\r\n"+row, sep[0], false) {
			t.Errorf("rejected two 256-column records with %q", sep)
		}
		wide := "\r\n" + row + sep
		if !contactCSVTooWide(wide, sep[0], true) {
			t.Errorf("accepted 257-column header with %q", sep)
		}
		if !contactCSVTooWide("bad\"quote\n\"bad\"quote\n"+wide, sep[0], false) {
			t.Errorf("missed wide row after malformed quotes with %q", sep)
		}
	}
	// A semicolon interpretation would accept this row. The comma header wins.
	data := "email,custom;email\n" + strings.Repeat(",", 130000) + ";a@example.test\n"
	if _, err := parseContactCSV(data); err == nil {
		t.Fatal("retried an excessively wide row with another delimiter")
	}
	note := strings.Repeat(";", 1300)
	data = "sep=;\nemail;notes\n" + strings.Repeat("a@example.test;\""+note+"\"\n", 100)
	if items, err := parseContactCSV(data); err != nil || len(items) != 100 || items[0].Note == nil || *items[0].Note != note {
		t.Fatalf("quoted separators changed CSV parsing: %d items, err=%v", len(items), err)
	}
}

func TestContactUploadCSVWideRowLimit(t *testing.T) {
	owner, _ := searchTestUsers(t, newTestApp(t))
	const good = "email,notes\nfirst@example.test,ok\n"
	sendContactFile(t, owner, "text/csv", good+strings.Repeat(",", 250001), 413)
	if len(importedContacts(t, owner)) != 0 {
		t.Fatal("rejected upload wrote contacts")
	}
	data := good + "bad\"quote\n" + strings.Repeat("dup@example.test,\"a\nb"+strings.Repeat(",", 110)+"\"\n", 2300) + "wrong,width,here\n"
	out := sendContactFile(t, owner, "text/csv", data, 200)
	want := []contactImportError{{3, "invalid CSV record"}, {4604, "invalid CSV record"}}
	if out.Imported != 2 || out.Duplicates != 2299 || !slices.Equal(out.Errors, want) {
		t.Fatalf("unexpected partial upload result: %+v", out)
	}
}

func TestContactImportCSVRejectsInvalidBatch(t *testing.T) {
	_, client, _ := newAdminPaginationTest(t)
	const path = "/api/me/contacts"
	const good = "email,name\na@example.org,A\n"
	for i, data := range []string{"", "email", "name,notes\nSam,hello", "email,邮箱\na@example.org,b@example.org", "email,name,Name\na@example.org,A,B", good + "b@example.org", good + "b@example.org,B,C", good + "b@example.org,\"unfinished", good + ",No address", good + "A@EXAMPLE.ORG,duplicate", good + "b@example.org,\"bad\nname\"", good + "\"b@example.org\n\",B", good + "b@example.org,\x00", good + strings.Repeat(",", 130000), good + strings.Repeat(";", 130000), good + strings.Repeat("\t", 130000), good + "bad,address"} {
		if code := client.do("POST", path, map[string]string{"csv": data}, nil); code != 400 {
			t.Fatalf("case %d status %d", i, code)
		}
	}
	for key, val := range map[string]any{"id": "a", "email": "a@example.org", "items": []any{}, "vCard": "", "note": "test"} {
		if code := client.do("POST", path, map[string]any{"csv": good, key: val}, nil); code != 400 {
			t.Fatal(key, code)
		}
	}
	var data strings.Builder
	data.WriteString("E-mail Address,E-mail 2 Address\n")
	for i := range 250 {
		fmt.Fprintf(&data, "p%d@example.org,q%d@example.org\n", i, i)
	}
	if code := client.do("POST", path, map[string]string{"csv": data.String() + ",extra@example.org\n"}, nil); code != 400 {
		t.Fatal(code)
	}
	var list struct{ Items []Contact }
	if code := client.do("GET", path, nil, &list); code != 200 || len(list.Items) != 0 {
		t.Fatal("invalid CSV wrote contacts")
	}
	var result contactImportResult
	if code := client.do("POST", path, map[string]string{"csv": data.String()}, &result); code != 200 || result.Created != 500 || len(result.Emails) != 500 {
		t.Fatal(code, result.Created)
	}
}

func TestContactImportCSVDetectsSpreadsheetDelimiters(t *testing.T) {
	for _, tc := range []struct {
		name, data, email, displayName, note string
	}{
		{
			name: "semicolon", data: "name;email;notes\r\n\"Smith, Jane\";jane@example.org;from spreadsheet\r\n",
			email: "jane@example.org", displayName: "Smith, Jane", note: "from spreadsheet",
		},
		{
			name: "tab", data: "name\temail\tnotes\nLee, Sam\tsam@example.org\tfrom spreadsheet\n",
			email: "sam@example.org", displayName: "Lee, Sam", note: "from spreadsheet",
		},
		{
			name: "comma with semicolons in custom header", data: "email,name,Custom; one; two; three\njane@example.org,Jane,ignored\n",
			email: "jane@example.org", displayName: "Jane",
		},
		{
			name: "semicolon after blank lines", data: "\ufeff\r\n\r\nname;email;notes\r\nJane;jane@example.org;from spreadsheet\r\n",
			email: "jane@example.org", displayName: "Jane", note: "from spreadsheet",
		},
		{
			name: "tab with commas in custom header", data: "name\temail\tCustom, one, two, three\nSam\tsam@example.org\tignored\n",
			email: "sam@example.org", displayName: "Sam",
		},
		{
			name: "tab with unnamed column", data: "email\t\nsam@example.org\tignored\n",
			email: "sam@example.org", displayName: "sam@example.org",
		},
		{
			name: "single email column", data: "email\njane@example.org\n",
			email: "jane@example.org", displayName: "jane@example.org",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, client, _ := newAdminPaginationTest(t)
			var result contactImportResult
			if code := client.do("POST", "/api/me/contacts", map[string]string{"csv": tc.data}, &result); code != 200 || result.Created != 1 || !slices.Equal(result.Emails, []string{tc.email}) {
				t.Fatalf("import status=%d result=%+v", code, result)
			}
			var listed struct{ Items []Contact }
			if code := client.do("GET", "/api/me/contacts", nil, &listed); code != 200 || len(listed.Items) != 1 {
				t.Fatalf("list status=%d contacts=%+v", code, listed.Items)
			}
			if got := listed.Items[0]; got.Email != tc.email || got.Name != tc.displayName || got.Note != tc.note {
				t.Fatalf("imported contact=%+v", listed.Items[0])
			}
		})
	}
}

func TestContactImportCSVDoesNotRetryInvalidRowsWithAnotherDelimiter(t *testing.T) {
	_, client, _ := newAdminPaginationTest(t)
	const path = "/api/me/contacts"
	// Both comma and semicolon can expose an email column in this header.
	// The last row is invalid for the chosen comma format.
	const data = "email,notes;email\r\njane@example.org,ignored;another@example.org\r\nignored;sam@example.org\r\n"
	if code := client.do("POST", path, map[string]string{"csv": data}, nil); code != 400 {
		t.Fatalf("import status=%d, want 400", code)
	}
	var listed struct{ Items []Contact }
	if code := client.do("GET", path, nil, &listed); code != 200 || len(listed.Items) != 0 {
		t.Fatalf("list status=%d, want 200 with no contacts, got %d contacts", code, len(listed.Items))
	}
}

func TestContactImportCSVHonorsSeparatorDeclaration(t *testing.T) {
	_, client, _ := newAdminPaginationTest(t)
	const path = "/api/me/contacts"
	// This header also exposes an email column when parsed as comma-separated.
	const data = "\ufeffsep=;\r\nemail,custom;email;name\r\nignored, value;user@example.org;Display Name\r\n"
	req := map[string]any{"csv": data, "dryRun": true}
	var result contactImportResult
	if code := client.do("POST", path, req, &result); code != 200 || result.Created != 1 || !result.DryRun || result.PreviewRevision == "" || !slices.Equal(result.Emails, []string{"user@example.org"}) {
		t.Fatalf("preview status=%d result=%+v", code, result)
	}
	var list struct{ Items []Contact }
	if code := client.do("GET", path, nil, &list); code != 200 || len(list.Items) != 0 {
		t.Fatalf("preview wrote contacts, status=%d items=%+v", code, list.Items)
	}
	req["dryRun"] = false
	req["previewRevision"] = result.PreviewRevision
	result = contactImportResult{}
	if code := client.do("POST", path, req, &result); code != 200 || result.Created != 1 || result.DryRun {
		t.Fatalf("apply status=%d result=%+v", code, result)
	}
	delete(req, "previewRevision")
	result = contactImportResult{}
	if code := client.do("POST", path, req, &result); code != 200 || result.Skipped != 1 {
		t.Fatalf("repeat status=%d result=%+v", code, result)
	}
	if code := client.do("GET", path, nil, &list); code != 200 || len(list.Items) != 1 || list.Items[0].Email != "user@example.org" || list.Items[0].Name != "Display Name" {
		t.Fatalf("list status=%d items=%+v", code, list.Items)
	}
}

func TestParseContactCSVSeparatorDeclaration(t *testing.T) {
	for _, data := range []string{
		"sep=,\nemail,name\na@example.org,Display Name\n",
		"SEP=\t\nemail\tname\na@example.org\tDisplay Name\n",
	} {
		items, err := parseContactCSV(data)
		if err != nil || len(items) != 1 || items[0].Email == nil || *items[0].Email != "a@example.org" || items[0].Name == nil || *items[0].Name != "Display Name" {
			t.Errorf("parse %q: items=%+v err=%v", data, items, err)
		}
	}
	for _, data := range []string{
		"sep=;\nemail,name\na@example.org,Display Name\n", // Do not infer comma.
		"sep=;\nemail;name\na@example.org;Display Name;extra\n",
		"sep=|\nemail|name\na@example.org|Display Name\n",
		"sep=,\n",
	} {
		if _, err := parseContactCSV(data); err == nil {
			t.Errorf("expected rejection of %q", data)
		}
	}
}

func TestContactImportCSVThunderbirdEmailColumns(t *testing.T) {
	_, client, _ := newAdminPaginationTest(t)
	const path = "/api/me/contacts"
	const data = "First Name,Last Name,Display Name,Nickname,Primary Email,Secondary Email,Notes\r\n" +
		"Jane,Doe,Jane Doe,,jane@example.org,other@example.org,Imported\r\n" +
		"Sam,Lee,,,,sam@example.org,\r\n"
	wantEmails := []string{"jane@example.org", "other@example.org", "sam@example.org"}
	list := func() []Contact {
		t.Helper()
		var response struct{ Items []Contact }
		if code := client.do("GET", path+"?sortBy=email", nil, &response); code != 200 {
			t.Fatalf("list status=%d", code)
		}
		return response.Items
	}
	var preview contactImportResult
	if code := client.do("POST", path, map[string]any{"csv": data, "dryRun": true}, &preview); code != 200 || !preview.DryRun || preview.Created != 3 || preview.PreviewRevision == "" || !slices.Equal(preview.Emails, wantEmails) {
		t.Fatalf("preview status=%d result=%+v", code, preview)
	}
	if got := list(); len(got) != 0 {
		t.Fatalf("preview saved %d contacts", len(got))
	}
	var applied contactImportResult
	if code := client.do("POST", path, map[string]string{"csv": data, "previewRevision": preview.PreviewRevision}, &applied); code != 200 || applied.DryRun || applied.Created != 3 || !slices.Equal(applied.Emails, wantEmails) {
		t.Fatalf("apply status=%d result=%+v", code, applied)
	}
	var replay contactImportResult
	if code := client.do("POST", path, map[string]string{"csv": data}, &replay); code != 200 || replay.Skipped != 3 || replay.Created != 0 {
		t.Fatalf("repeat status=%d result=%+v", code, replay)
	}
	got := list()
	if len(got) != 3 {
		t.Fatalf("listed %d contacts", len(got))
	}
	for i, item := range got {
		wantName, wantNote := "Jane Doe", "Imported"
		if i == 2 {
			wantName, wantNote = "Sam Lee", ""
		}
		if item.Email != wantEmails[i] || item.Name != wantName || item.Note != wantNote {
			t.Errorf("contact %d = %+v", i, item)
		}
	}
	for _, header := range []string{"Email,Primary Email", "Email 2,Secondary Email"} {
		if code := client.do("POST", path, map[string]string{"csv": header + "\na@example.org,b@example.org\n"}, nil); code != 400 {
			t.Errorf("conflicting columns %q status=%d", header, code)
		}
	}
}
