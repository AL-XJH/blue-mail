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
