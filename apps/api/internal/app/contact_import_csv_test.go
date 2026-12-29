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
		items, err := new(contactImportSource).parseContactCSV(data)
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
		if _, err := new(contactImportSource).parseContactCSV(data); err == nil {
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

func TestContactImportCSVOutlookLocalizedAddresses(t *testing.T) {
	_, client, _ := newAdminPaginationTest(t)
	const path = "/api/me/contacts"
	const data = "电子邮件 2 地址,电子邮件2显示名称,电子邮件地址,电子邮件显示名称,电子邮件 3 地址,姓名,备注\r\n" +
		"b@example.org,工作,a@example.org,家庭,c@example.org,,第一组\r\n" +
		",,d@example.org,忽略,,指定姓名,第二组\r\n"
	req := map[string]any{"csv": data, "dryRun": true}
	var plan contactImportResult
	if status := client.do("POST", path, req, &plan); status != 200 || plan.Created != 4 || plan.PreviewRevision == "" ||
		!slices.Equal(plan.Emails, []string{"b@example.org", "a@example.org", "c@example.org", "d@example.org"}) ||
		!slices.Equal(plan.SourceRecords, []int{2, 2, 2, 3}) {
		t.Fatalf("preview status=%d plan=%+v", status, plan)
	}
	delete(req, "dryRun")
	req["previewRevision"] = plan.PreviewRevision
	req["csv"] = strings.Replace(data, "工作", "改名", 1)
	if status := client.do("POST", path, req, nil); status != 409 {
		t.Fatalf("changed address label status=%d", status)
	}
	req["csv"] = data
	var result contactImportResult
	if status := client.do("POST", path, req, &result); status != 200 || result.Created != 4 {
		t.Fatalf("apply status=%d", status)
	}
	for _, csv := range []string{
		"電子郵件地址;電子郵件 3 地址;電子郵件3顯示名稱;備註\n;e@example.org;友人;記錄\n",
		"E-mail Address,E-mail Display Name,E-mail 2 Address,E-mail 2 Display Name\nf@example.org,Home,g@example.org,Office\n",
	} {
		if status := client.do("POST", path, map[string]string{"csv": csv}, nil); status != 200 {
			t.Fatalf("import status=%d", status)
		}
	}
	for _, csv := range []string{
		"电子邮件 2 地址,Secondary Email\nh@example.org,i@example.org\n",
		"电子邮件地址,电子邮件 3 地址\nh@example.org,invalid\n",
		"電子郵件 2 顯示名稱,電子郵件 2 類型\nh@example.org,SMTP\n",
	} {
		if status := client.do("POST", path, map[string]string{"csv": csv}, nil); status != 400 {
			t.Fatalf("invalid CSV status=%d", status)
		}
	}
	var listed struct{ Items []Contact }
	if status := client.do("GET", path+"?sortBy=email", nil, &listed); status != 200 || len(listed.Items) != 7 {
		t.Fatalf("list status=%d count=%d", status, len(listed.Items))
	}
	for i, item := range listed.Items {
		wantName := []string{"家庭", "工作", "c@example.org", "指定姓名", "友人", "Home", "Office"}[i]
		wantNote := []string{"第一组", "第一组", "第一组", "第二组", "記錄", "", ""}[i]
		if item.Name != wantName || item.Note != wantNote {
			t.Errorf("contact %d got=%+v", i, item)
		}
	}
}
