package app

import (
	"bytes"
	"encoding/json"
	"fmt"
	"mime/multipart"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
)

const contactImportPath = contactPath + "/import"

func sendContactFile(t *testing.T, c searchClient, typ, body string, status int) contactUploadResult {
	t.Helper()
	req := httptest.NewRequest("POST", contactImportPath, strings.NewReader(body))
	req.AddCookie(c.cookie)
	req.Header.Set("Content-Type", typ)
	w := httptest.NewRecorder()
	c.router.ServeHTTP(w, req)
	if w.Code != status {
		t.Fatalf("upload: got %d want %d: %s", w.Code, status, w.Body)
	}
	var result contactUploadResult
	if status == 200 {
		if err := json.Unmarshal(w.Body.Bytes(), &result); err != nil {
			t.Fatal(err)
		}
		if result.Errors == nil || result.Total != result.Imported+result.Duplicates+result.Failed {
			t.Fatalf("inconsistent result: %+v", result)
		}
	}
	return result
}

func importedContacts(t *testing.T, c searchClient) map[string]Contact {
	t.Helper()
	w := c.request("GET", contactPath, "")
	var list struct{ Items []Contact }
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &list) != nil {
		t.Fatalf("read contacts: %d %s", w.Code, w.Body)
	}
	result := make(map[string]Contact)
	for _, item := range list.Items {
		result[item.Email] = item
	}
	if len(result) != len(list.Items) {
		t.Fatal("repeated address")
	}
	return result
}

func TestContactImportCSV(t *testing.T) {
	a := newTestApp(t)
	owner, other := searchTestUsers(t, a)
	old := createGroupedContactFixture(t, owner, "old@example.test")
	createGroupedContactFixture(t, other, "new@example.test")
	var group contactGroup
	owner.check(t, "POST", contactGroupPath, `{"name":"Target"}`, 201, &group)
	csv := "\ufeff姓名,电子邮件地址,备注,分组\r\n" +
		"\"陈, Li\", NEW@example.test ,\"line 1\r\nline 2\",Team;Friends\r\n" +
		"Duplicate,new@example.test,ignored,team\r\n" +
		"Replace,old@example.test,ignored,TEAM\r\n" +
		"Bad,broken,private,No\r\n" +
		"wrong,columns\r\n" +
		"Bad\u202etext,bad@example.test,,\r\n" +
		",last@example.test,,\r\n"
	body := jsonEncode(contactUpload{Format: "csv", Data: csv, GroupID: group.ID})
	other.check(t, "POST", contactImportPath, body, 404, nil)
	if len(importedContacts(t, other)) != 1 {
		t.Fatal("imported into another user's group")
	}
	out := sendContactFile(t, owner, "application/json", body, 200)
	if out.Total != 7 || out.Imported != 2 || out.Duplicates != 2 || out.Failed != 3 || out.GroupsCreated != 2 || out.MembershipsAdded != 6 || len(out.Errors) != 3 || out.Errors[0].Row != 6 || out.Errors[1].Row != 7 || out.Errors[2].Row != 8 || strings.Contains(jsonEncode(out), "private") {
		t.Fatalf("result: %+v", out)
	}
	items := importedContacts(t, owner)
	first := items["new@example.test"]
	if len(items) != 3 || items[old.Email] != old || first.Name != "陈, Li" || first.Note != "line 1\nline 2" || items["last@example.test"].Name != "last@example.test" {
		t.Fatal(items)
	}
	again := sendContactFile(t, owner, "application/json", body, 200)
	if again.Imported != 0 || again.Duplicates != 4 || again.MembershipsAdded != 0 || again.GroupsCreated != 0 {
		t.Fatal(again)
	}
	groups := searchTestList[contactGroup](t, owner, contactGroupPath)
	if len(groups) != 3 || len(groups[0].ContactIDs) != 3 || !slices.Equal(groups[1].ContactIDs, []string{first.ID, old.ID}) || !slices.Equal(groups[2].ContactIDs, []string{first.ID}) {
		t.Fatal(groups)
	}
}

func TestContactUploadCSVHeaders(t *testing.T) {
	owner, _ := searchTestUsers(t, newTestApp(t))
	t.Run("display name", func(t *testing.T) {
		out := sendContactFile(t, owner, "text/csv", "显示名称,邮箱\n示例,display@example.test\n", 200)
		if got := importedContacts(t, owner)["display@example.test"].Name; out.Imported != 1 || got != "示例" {
			t.Fatalf("name = %q, result = %+v", got, out)
		}
	})
	t.Run("numbered addresses", func(t *testing.T) {
		const data = "Name,E-mail 1 - Value,E-mail 4 - Value,Email 256 Address,Groups\n" +
			"Team,one@example.test,four@example.test,,Work\n" +
			"Other,,invalid,last@example.test,Work\n"
		out := sendContactFile(t, owner, "text/csv", data, 200)
		wantErrors := []contactImportError{{Row: 3, Error: "invalid email"}}
		if out.Total != 4 || out.Imported != 3 || out.Failed != 1 || !slices.Equal(out.Errors, wantErrors) || out.GroupsCreated != 1 || out.MembershipsAdded != 3 {
			t.Fatalf("result = %+v", out)
		}
		items := importedContacts(t, owner)
		if items["one@example.test"].Name != "Team" || items["four@example.test"].Name != "Team" || items["last@example.test"].Name != "Other" {
			t.Fatal("missing address or incorrect name after import")
		}
		again := sendContactFile(t, owner, "text/csv", data, 200)
		if again.Duplicates != 3 || again.Imported != 0 || again.MembershipsAdded != 0 || !slices.Equal(again.Errors, wantErrors) {
			t.Fatalf("replay = %+v", again)
		}
	})
	t.Run("upload aliases", func(t *testing.T) {
		const data = "电子邮件,邮箱地址,标签\nfirst@example.test,second@example.test,Friends\n"
		out := sendContactFile(t, owner, "text/csv", data, 200)
		if out.Imported != 2 || out.GroupsCreated != 1 || out.MembershipsAdded != 2 {
			t.Fatalf("result = %+v", out)
		}
	})
}

func TestContactUploadRejectedAddresses(t *testing.T) {
	for _, tc := range []struct {
		typ, data, imported string
		want                []contactImportError
	}{
		{
			typ: "text/csv",
			data: "Email 1,Email 2,Note\n" +
				"a@example.test,b@example.test\n" +
				"   ,c@example.test,note,extra@example.test\n" +
				"   \n" +
				"d@example.test,e@example.test,bad\"quote\n" +
				"csv@example.test,,ok\n",
			imported: "csv@example.test",
			want: []contactImportError{
				{2, "invalid CSV record"}, {2, "invalid CSV record"},
				{3, "invalid CSV record"}, {4, "invalid CSV record"},
				{5, "invalid CSV record"},
			},
		},
		{
			typ: "text/vcard",
			data: "BEGIN:VCARD\nFN;ENCODING=b:VGVzdA==\nEMAIL:a@example.test\nEMAIL:b@example.test\nEND:VCARD\n" +
				"BEGIN:VCARD\nEMAIL:c@example.test\nEMAIL:d@example.test\n" +
				"BEGIN:VCARD\nEMAIL:card@example.test\nEND:VCARD\n" +
				"BEGIN:VCARD\nEMAIL:e@example.test\nEMAIL:f@example.test",
			imported: "card@example.test",
			want: []contactImportError{
				{1, "unsupported vCard encoding"}, {1, "unsupported vCard encoding"},
				{6, "unterminated vCard"}, {6, "unterminated vCard"},
				{12, "unterminated vCard"}, {12, "unterminated vCard"},
			},
		},
	} {
		t.Run(tc.typ, func(t *testing.T) {
			owner, _ := searchTestUsers(t, newTestApp(t))
			out := sendContactFile(t, owner, tc.typ, tc.data, 200)
			if out.Total != len(tc.want)+1 || out.Imported != 1 || out.Failed != len(tc.want) || out.ErrorsTruncated || !slices.Equal(out.Errors, tc.want) {
				t.Fatalf("result = %+v, want errors %v", out, tc.want)
			}
			if _, ok := importedContacts(t, owner)[tc.imported]; !ok {
				t.Fatal("valid record missing after rejected records")
			}
		})
	}
}

func TestContactUploadRejectedAddressLimits(t *testing.T) {
	for _, tc := range []struct{ typ, header, valid, rejected string }{
		{"text/csv", "Email 1,Email 2,Note\n", "ok@example.test,,ok\n", "a@example.test,b@example.test\n"},
		{"text/vcard", "", "BEGIN:VCARD\nEMAIL:ok@example.test\nEND:VCARD\n", "BEGIN:VCARD\nFN;ENCODING=b:VGVzdA==\nEMAIL:a@example.test\nEMAIL:b@example.test\nEND:VCARD\n"},
	} {
		t.Run(tc.typ, func(t *testing.T) {
			owner, _ := searchTestUsers(t, newTestApp(t))
			bad := strings.Repeat(tc.rejected, maxContactImportRows/2)
			out := sendContactFile(t, owner, tc.typ, tc.header+bad, 200)
			if out.Total != maxContactImportRows || out.Failed != maxContactImportRows || len(out.Errors) != maxContactImportErrors || !out.ErrorsTruncated {
				t.Errorf("total=%d failed=%d errors=%d truncated=%v", out.Total, out.Failed, len(out.Errors), out.ErrorsTruncated)
			}
			sendContactFile(t, owner, tc.typ, tc.header+tc.valid+bad, 413)
			if len(importedContacts(t, owner)) != 0 {
				t.Fatal("over-limit upload wrote contacts")
			}
		})
	}
}

func TestContactImportMultipartAndLimits(t *testing.T) {
	owner, _ := searchTestUsers(t, newTestApp(t))
	var buf bytes.Buffer
	form := multipart.NewWriter(&buf)
	file, err := form.CreateFormFile("file", "contacts.csv")
	if err != nil {
		t.Fatal(err)
	}
	fmt.Fprintln(file, "First Name,Last Name,E-mail 1 - Value,E-mail 2 - Value")
	for i := 0; i < 105; i++ {
		fmt.Fprintf(file, "Test,Person,a%d@example.test,b%d@example.test\n", i, i)
	}
	if err := form.Close(); err != nil {
		t.Fatal(err)
	}
	out := sendContactFile(t, owner, form.FormDataContentType(), buf.String(), 200)
	if out.Imported != 210 || importedContacts(t, owner)["b104@example.test"].Name != "Test Person" {
		t.Fatal(out)
	}
	out = sendContactFile(t, owner, "text/csv; charset=utf-8", "email\n"+strings.Repeat("bad\n", 64), 200)
	if out.Failed != 64 || !out.ErrorsTruncated || len(out.Errors) != maxContactImportErrors {
		t.Fatal(out)
	}
	sendContactFile(t, owner, "text/csv", "email\n"+strings.Repeat("x@example.test\n", maxContactImportRows+1), 413)
	sendContactFile(t, owner, "text/csv", strings.Repeat("a", maxContactImportBytes+1), 413)
	for _, csv := range []string{"", "email\n", "name\nA\n", "email\n\xff", "name,name,email\na,b,x@example.test"} {
		sendContactFile(t, owner, "text/csv", csv, 400)
	}
	if len(importedContacts(t, owner)) != 210 {
		t.Fatal("rejected upload wrote contacts")
	}
}

func TestContactImportRollbackAndAccess(t *testing.T) {
	a := newTestApp(t)
	owner, other := searchTestUsers(t, a)
	searchClient{router: owner.router}.check(t, "POST", contactImportPath, "", 401, nil)
	if _, err := a.db.Exec("UPDATE permission_groups SET permissions_json='[]' WHERE id=?", PermissionGroupRegular); err != nil {
		t.Fatal(err)
	}
	other.check(t, "POST", contactImportPath, "", 403, nil)
	owner.check(t, "GET", contactGroupPath, "", 200, nil)
	if _, err := a.db.Exec(`CREATE TRIGGER fail_groups BEFORE INSERT ON contact_groups BEGIN SELECT RAISE(ABORT,'group write failed'); END`); err != nil {
		t.Fatal(err)
	}
	csv := "email,groups\na@example.test,Work\n"
	sendContactFile(t, owner, "text/csv", csv, 500)
	if len(importedContacts(t, owner)) != 0 {
		t.Fatal("contacts survived group failure")
	}
	if _, err := a.db.Exec("DROP TRIGGER fail_groups"); err != nil {
		t.Fatal(err)
	}
	var data strings.Builder
	data.WriteString("email,groups\n")
	for i := 0; i <= maxContactGroups; i++ {
		fmt.Fprintf(&data, "user%d@example.test,team%d\n", i, i)
	}
	sendContactFile(t, owner, "text/csv", data.String(), 409)
	if len(importedContacts(t, owner)) != 0 || len(searchTestList[contactGroup](t, owner, contactGroupPath)) != 0 {
		t.Fatal("quota failure committed partial import")
	}
}
