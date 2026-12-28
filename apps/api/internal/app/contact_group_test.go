package app

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
)

const contactGroupPath = "/api/me/contact-groups"
const contactPath = "/api/me/contacts"

func createGroupedContactFixture(t *testing.T, c searchClient, email string) Contact {
	t.Helper()
	w := c.request("POST", contactPath, jsonEncode(map[string]string{"email": email, "name": "Original", "note": "keep"}))
	var contact Contact
	if w.Code != 201 || json.Unmarshal(w.Body.Bytes(), &contact) != nil || contact.ID == "" {
		t.Fatalf("create contact: %d %s", w.Code, w.Body)
	}
	return contact
}

func TestContactGroupLifecycle(t *testing.T) {
	a := newTestApp(t)
	owner, other := searchTestUsers(t, a)
	first := createGroupedContactFixture(t, owner, "first@example.test")
	second := createGroupedContactFixture(t, owner, "second@example.test")
	foreign := createGroupedContactFixture(t, other, "first@example.test")
	var g contactGroup
	owner.check(t, "POST", contactGroupPath, jsonEncode(map[string]any{"name": "  Friends 好友  ", "contactIds": []string{first.ID, first.ID}}), 201, &g)
	if g.ID == "" || g.Name != "Friends 好友" || !slices.Equal(g.ContactIDs, []string{first.ID}) {
		t.Fatal(g)
	}
	path := contactGroupPath + "/" + g.ID
	owner.check(t, "POST", contactGroupPath, `{"name":"FRIENDS 好友"}`, 409, nil)
	other.check(t, "POST", contactGroupPath, `{"name":"Friends 好友"}`, 201, nil)
	for _, method := range []string{"GET", "POST", "DELETE"} {
		other.check(t, method, path, `{"name":"private"}`, 404, nil)
	}
	owner.check(t, "POST", path, jsonEncode(map[string]any{"name": "rejected", "addContactIds": []string{second.ID, foreign.ID}}), 400, nil)
	owner.router = a.Router() // a second router re-runs the migration
	owner.check(t, "GET", path, "", 200, &g)
	if g.Name != "Friends 好友" || !slices.Equal(g.ContactIDs, []string{first.ID}) {
		t.Fatal(g)
	}
	owner.check(t, "POST", path, jsonEncode(map[string]any{"name": "New", "addContactIds": []string{second.ID, first.ID}}), 200, &g)
	if g.Name != "New" || !slices.Equal(g.ContactIDs, []string{first.ID, second.ID}) {
		t.Fatal(g)
	}
	owner.check(t, "POST", path, jsonEncode(map[string]any{"removeContactIds": []string{first.ID}}), 200, &g)
	if !slices.Equal(g.ContactIDs, []string{second.ID}) {
		t.Fatal(g)
	}
	owner.check(t, "POST", path, `{"contactIds":[]}`, 200, &g)
	if g.ContactIDs == nil || len(g.ContactIDs) != 0 {
		t.Fatal(g)
	}
	owner.check(t, "POST", path, jsonEncode(map[string]any{"contactIds": []string{first.ID}}), 200, nil)
	if createGroupedContactFixture(t, owner, first.Email).ID != first.ID {
		t.Fatal("upsert replaced id")
	}
	if w := owner.request("DELETE", contactPath+"/"+first.ID, ""); w.Code != 200 {
		t.Fatal(w.Body)
	}
	createGroupedContactFixture(t, owner, first.Email)
	groups := searchTestList[contactGroup](t, owner, contactGroupPath)
	if len(groups) != 1 || len(groups[0].ContactIDs) != 0 {
		t.Fatal(groups)
	}
	owner.check(t, "POST", path, jsonEncode(map[string]any{"contactIds": []string{second.ID}}), 200, nil)
	owner.check(t, "DELETE", path, "", 200, nil)
	owner.check(t, "GET", path, "", 404, nil)
	if len(searchTestList[contactGroup](t, owner, contactGroupPath)) != 0 {
		t.Fatal("group retained")
	}
	if w := owner.request("GET", contactPath, ""); w.Code != 200 || !strings.Contains(w.Body.String(), second.ID) {
		t.Fatal("deleted contact with its group")
	}
}

func TestContactGroupAccessAndValidation(t *testing.T) {
	a := newTestApp(t)
	owner, other := searchTestUsers(t, a)
	if _, err := a.db.Exec("UPDATE permission_groups SET permissions_json='[]' WHERE id=?", PermissionGroupRegular); err != nil {
		t.Fatal(err)
	}
	for _, method := range []string{"GET", "POST", "DELETE"} {
		path := contactGroupPath + "/unknown"
		searchClient{router: owner.router}.check(t, method, path, "", 401, nil)
		other.check(t, method, path, "", 403, nil)
	}
	for _, name := range []string{"  ", "a\nb", "a\u202eb", strings.Repeat("测", 81)} {
		owner.check(t, "POST", contactGroupPath, jsonEncode(map[string]string{"name": name}), 400, nil)
	}
	for _, body := range []string{`{}`, `{"name":"a","contactIds":[],"addContactIds":[]}`, `{"name":"a","contactIds":["missing"]}`, `{"name":"a","userId":"other"}`} {
		owner.check(t, "POST", contactGroupPath, body, 400, nil)
	}
	if len(searchTestList[contactGroup](t, owner, contactGroupPath)) != 0 {
		t.Fatal("invalid edits persisted")
	}
}
