package app

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

func TestContactWritesRollBackWhenSessionExpires(t *testing.T) {
	for _, action := range []string{"edit", "import", "delete"} {
		t.Run(action, func(t *testing.T) {
			a, counts := countedAdminApp(t)
			user, _ := defaultAdminUserAndMailbox(t, a)
			now := a.now()
			a.setNow(func() time.Time { return now })
			cookie, err := a.insertSession(httptest.NewRequest(http.MethodGet, "/", nil), a.db, user.ID)
			if err != nil {
				t.Fatal(err)
			}
			const path = "/api/me/contacts"
			router := a.Router()
			call := func(method, path, body string) *httptest.ResponseRecorder {
				t.Helper()
				r := httptest.NewRequest(method, path, strings.NewReader(body))
				r.Header.Set("Content-Type", "application/json")
				r.AddCookie(cookie)
				w := httptest.NewRecorder()
				router.ServeHTTP(w, r)
				return w
			}
			w := call(http.MethodPost, path, `{"email":"one@example.org","name":"Original"}`)
			var original contactView
			if err := json.Unmarshal(w.Body.Bytes(), &original); err != nil || w.Code != http.StatusCreated || original.ID == "" {
				t.Fatalf("initial save status=%d body=%s err=%v", w.Code, w.Body, err)
			}
			method, target, body := http.MethodPost, path, ""
			switch action {
			case "edit":
				body = jsonEncode(map[string]string{"id": original.ID, "revision": original.Revision, "name": "Changed"})
			case "import":
				body = `{"items":[{"email":"one@example.org","name":"Imported"},{"email":"two@example.org"}],"onConflict":"update"}`
			case "delete":
				method, target = http.MethodDelete, path+"/"+original.ID+"?revision="+original.Revision
			}
			deadline := counts.writes + 1
			a.setNow(func() time.Time {
				if counts.writes >= deadline {
					return cookie.Expires
				}
				return now
			})
			w = call(method, target, body)
			if counts.writes < deadline || w.Code != http.StatusUnauthorized || w.Header().Get("X-BlueMail-Session") != "expired" {
				t.Errorf("status=%d expiry header=%q writes=%d, want at least %d", w.Code, w.Header().Get("X-BlueMail-Session"), counts.writes, deadline)
			}
			var n int
			if err := a.db.QueryRow("SELECT COUNT(*) FROM contacts WHERE user_id=?", user.ID).Scan(&n); err != nil || n != 1 {
				t.Errorf("stored contacts=%d err=%v", n, err)
			}
			item, err := scanContact(a.db.QueryRow(contactSelect+" AND id=?", user.ID, original.ID))
			if err != nil || item != original.Contact {
				t.Errorf("expired request changed contact: %+v err=%v", item, err)
			}
		})
	}
}

func TestContactSearchAndValidation(t *testing.T) {
	_, client, _ := newAdminPaginationTest(t)
	const path = "/api/me/contacts"
	for _, tc := range []struct {
		name, email, note string
		want              int
	}{
		{"Alpha", "first@example.org", "Budget 20%!_\nsecond line", 201},
		{"Beta", "other@example.org", "Budget 200", 201},
		{"Bad\nName", "first@example.org", "", 400},
		{"Alpha", "first@example.org", "bad\x00note", 400},
		{strings.Repeat("名", 121), "first@example.org", "", 400},
	} {
		if status := client.do("POST", path, map[string]string{"name": tc.name, "email": tc.email, "note": tc.note}, nil); status != tc.want {
			t.Fatalf("create %q status=%d want=%d", tc.name, status, tc.want)
		}
	}
	for _, q := range []string{"aLPHa", "FIRST@", "20%", "!_", "_", "second line"} {
		var out struct{ Items []Contact }
		if status := client.do("GET", path+"?q="+url.QueryEscape(q), nil, &out); status != 200 || len(out.Items) != 1 || out.Items[0].Email != "first@example.org" {
			t.Fatalf("q=%q status=%d items=%+v", q, status, out.Items)
		}
	}
	if status := client.do("GET", path+"?q="+strings.Repeat("a", 201), nil, nil); status != 400 {
		t.Fatalf("long query status=%d", status)
	}
}

func TestContactEditByID(t *testing.T) {
	_, client, _ := newAdminPaginationTest(t)
	const path = "/api/me/contacts"
	save := func(payload map[string]any, want int) Contact {
		t.Helper()
		var item Contact
		if status := client.do("POST", path, payload, &item); status != want {
			t.Fatalf("status=%d want=%d", status, want)
		}
		return item
	}
	first := save(map[string]any{"email": "a@example.org", "name": "甲", "note": "keep"}, 201)
	second := save(map[string]any{"email": "b@example.org"}, 201)
	group := createPermissionGroupAsAdmin(t, client, "通讯录", []string{PermissionMailContacts})
	createUserWithGroups(t, client, "other@example.org", []string{group})
	other := loginAs(t, client.server, "other@example.org", "Password123!")
	if code := other.do("POST", path, map[string]string{"id": first.ID, "email": "other@example.org"}, nil); code != 404 {
		t.Fatalf("foreign edit status=%d", code)
	}
	if code := other.do("POST", path, map[string]string{"email": first.Email}, nil); code != 201 {
		t.Fatalf("other owner status=%d", code)
	}
	for _, id := range []any{nil, "", " ", 1} {
		save(map[string]any{"id": id, "email": first.Email}, 400)
	}
	save(map[string]any{"id": first.ID}, 400)
	save(map[string]any{"id": first.ID, "name": "bad\nname"}, 400)
	save(map[string]any{"id": first.ID, "email": "bad"}, 400)
	save(map[string]any{"id": first.ID, "email": "B@example.org", "note": "lost"}, 409)
	edited := save(map[string]any{"id": first.ID, "email": " New@example.org "}, 200)
	first.Email = "new@example.org"
	if edited != first {
		t.Fatalf("edit=%+v want=%+v", edited, first)
	}
	edited = save(map[string]any{"id": first.ID, "note": ""}, 200)
	first.Note = ""
	if edited != first {
		t.Fatalf("clear=%+v", edited)
	}
	renamed := save(map[string]any{"id": second.ID, "email": "c@example.org"}, 200)
	if renamed.Name != "c@example.org" || renamed.ID != second.ID {
		t.Fatalf("default name=%+v", renamed)
	}
	legacy := save(map[string]any{"email": first.Email, "name": "legacy"}, 201)
	if legacy.ID != first.ID || legacy.Name != "legacy" {
		t.Fatalf("legacy=%+v", legacy)
	}
	var list struct{ Items []Contact }
	if status := client.do("GET", path, nil, &list); status != 200 || len(list.Items) != 2 {
		t.Fatalf("list=%+v status=%d", list, status)
	}
}

func TestContactExternalRecipients(t *testing.T) {
	_, client, _ := newAdminPaginationTest(t)
	const path = "/api/me/contacts"
	for _, email := range []string{"o'brien@example.org", "obrien@example.org", "sales&support@example.org", "一，二@example.org"} {
		var item Contact
		if code := client.do("POST", path, map[string]string{"email": " " + strings.ToUpper(email) + " "}, &item); code != 201 || item.Email != email {
			t.Fatalf("%q status=%d got=%q", email, code, item.Email)
		}
		got, err := dedupeRecipientAddressesStrict([]string{item.Email})
		if err != nil || len(got) != 1 || got[0] != email {
			t.Fatalf("recipient round trip: %v %v", got, err)
		}
	}
	for _, email := range []string{".a@example.org", "a.@example.org", "a@example.org.", "a@exa mple.org", "Two <a@example.org>", "a@example.org,b@example.org", "a\r\nb@example.org", "a@example.org\n", "a\u200bb@example.org", "a\u202eb@example.org", "a\u2028b@example.org", "a@-example.org"} {
		if code := client.do("POST", path, map[string]string{"email": email}, nil); code != 400 {
			t.Fatalf("invalid address %q status=%d", email, code)
		}
	}
	var list struct{ Items []Contact }
	if code := client.do("GET", path, nil, &list); code != 200 || len(list.Items) != 4 {
		t.Fatalf("distinct contacts status=%d count=%d", code, len(list.Items))
	}
}

func TestContactListOptionalPages(t *testing.T) {
	_, client, _ := newAdminPaginationTest(t)
	const path = "/api/me/contacts"
	items := []map[string]string{
		{"email": "z@example.org", "name": "Alpha", "note": "Desk_1"},
		{"email": "a@example.org", "name": "Beta"},
		{"email": "c@example.org", "name": "ALPHA", "note": "Desk_2"},
	}
	if status := client.do("POST", path, map[string]any{"items": items}, nil); status != 200 {
		t.Fatal(status)
	}
	for _, tc := range []struct {
		query, want string
		more        bool
	}{
		{"", "cza", false}, {"limit=1", "c", true}, {"limit=1&offset=1", "z", true}, {"limit=1&offset=2", "a", false}, {"limit=1&offset=3", "", false},
		{"hasNote=true&q=desk_&sortOrder=desc&limit=1", "z", true}, {"hasNote=false", "a", false}, {"sortBy=email&limit=2", "ac", true}, {"sortBy=name&sortOrder=desc", "azc", false},
	} {
		var out struct {
			Items   []Contact
			HasMore *bool
		}
		status := client.do("GET", path+"?"+tc.query, nil, &out)
		got := ""
		for _, item := range out.Items {
			got += strings.Split(item.Email, "@")[0]
		}
		if status != 200 || out.Items == nil || got != tc.want || (out.HasMore != nil) != strings.Contains(tc.query, "limit=") || out.HasMore != nil && *out.HasMore != tc.more {
			t.Fatalf("query=%s status=%d got=%s page=%+v", tc.query, status, got, out)
		}
	}
	for _, q := range []string{"limit=0", "limit=501", "offset=1", "limit=1&offset=-1", "sortBy=unknown", "hasNote=maybe", "sortOrder=descending", "q=%00", "sortBy=email&sortBy=name"} {
		if code := client.do("GET", path+"?"+q, nil, nil); code != 400 {
			t.Fatalf("%q status=%d", q, code)
		}
	}
}

func TestContactSaveVerifiesStoredFields(t *testing.T) {
	a, client, _ := newAdminPaginationTest(t)
	const path = "/api/me/contacts"
	var item Contact
	if status := client.do("POST", path, map[string]string{"email": "one@example.org", "name": "Original", "note": "keep"}, &item); status != 201 {
		t.Fatal(status)
	}
	if _, err := a.db.Exec("CREATE TRIGGER skip_edit BEFORE UPDATE ON contacts WHEN NEW.name='Skip' BEGIN SELECT RAISE(IGNORE); END"); err != nil {
		t.Fatal(err)
	}
	if _, err := a.db.Exec("CREATE TRIGGER rewrite_edit AFTER UPDATE ON contacts WHEN NEW.name='Rewrite' BEGIN UPDATE contacts SET note='wrong' WHERE id=NEW.id; END"); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"Skip", "Rewrite"} {
		for key, value := range map[string]string{"id": item.ID, "email": item.Email} {
			payload := map[string]string{"name": name, key: value}
			if status := client.do("POST", path, payload, nil); status != 500 {
				t.Errorf("%s %s status=%d", name, key, status)
			}
			var list struct{ Items []Contact }
			if status := client.do("GET", path, nil, &list); status != 200 || len(list.Items) != 1 || list.Items[0] != item {
				t.Fatalf("unexpected saved contact after %s %s, status=%d", name, key, status)
			}
		}
	}
	var saved Contact
	if status := client.do("POST", path, map[string]string{"id": item.ID, "name": item.Name}, &saved); status != 200 || saved != item {
		t.Fatalf("unchanged edit status=%d", status)
	}
}

func TestContactRevisionProtectsEditsAndDeletes(t *testing.T) {
	_, client, _ := newAdminPaginationTest(t)
	const path = "/api/me/contacts"
	save := func(payload map[string]any, want int) contactView {
		t.Helper()
		var out contactView
		if code := client.do("POST", path, payload, &out); code != want {
			t.Fatalf("save status=%d want=%d", code, want)
		}
		return out
	}
	read := func(query string) contactView {
		t.Helper()
		var list struct{ Items []contactView }
		if code := client.do("GET", path+query, nil, &list); code != 200 || len(list.Items) != 1 {
			t.Fatalf("list status=%d count=%d", code, len(list.Items))
		}
		return list.Items[0]
	}
	first := save(map[string]any{"email": "a@example.org", "name": "Name", "createOnly": true}, 201)
	if len(first.Revision) != 64 || first != read("?includeRevision=true&limit=1") || read("").Revision != "" || read("?includeRevision=false").Revision != "" {
		t.Fatal("unexpected list revision")
	}
	save(map[string]any{"email": " A@EXAMPLE.ORG ", "name": "Overwrite", "createOnly": true}, 409)
	next := save(map[string]any{"id": first.ID, "revision": first.Revision, "note": "changed"}, 200)
	if first.Revision == next.Revision || next.Name != first.Name || next.Note != "changed" || next.ID != first.ID {
		t.Fatal("guarded edit did not preserve identity")
	}
	save(map[string]any{"id": first.ID, "revision": first.Revision, "email": "stale@example.org"}, 409)
	remove := func(rev string, want int) {
		t.Helper()
		if code := client.do("DELETE", path+"/"+first.ID+"?revision="+rev, nil, nil); code != want {
			t.Fatalf("delete status=%d want=%d", code, want)
		}
	}
	remove(first.Revision, 409)
	if got := read("?includeRevision=true"); got != next {
		t.Fatal("stale requests changed saved contact")
	}
	if code := client.do("POST", path, map[string]any{"csv": "email,name\na@example.org,Imported", "onConflict": "update"}, nil); code != 200 {
		t.Fatal(code)
	}
	remove(next.Revision, 409)
	current := read("?includeRevision=true")
	if current.Name != "Imported" || current.Note != "changed" || current.Revision == next.Revision {
		t.Fatal("import did not invalidate revision")
	}
	remove(current.Revision, 200)
	remove(current.Revision, 404)
	save(map[string]any{"id": first.ID, "revision": current.Revision, "name": "stale"}, 404)
}

func TestContactRevisionValidationAndIsolation(t *testing.T) {
	_, client, _ := newAdminPaginationTest(t)
	const path = "/api/me/contacts"
	var item contactView
	if status := client.do("POST", path, map[string]string{"email": "one@example.org", "note": "keep"}, &item); status != 201 {
		t.Fatal(status)
	}
	for _, query := range []string{"includeRevision=1", "includeRevision=", "includeRevision=true&includeRevision=false"} {
		if status := client.do("GET", path+"?"+query, nil, nil); status != 400 {
			t.Fatal(status)
		}
	}
	for _, req := range []map[string]any{
		{"email": item.Email, "revision": item.Revision}, {"id": item.ID, "name": "bad", "revision": nil}, {"id": item.ID, "name": "bad", "revision": ""}, {"id": item.ID, "name": "bad", "revision": strings.Repeat("z", 64)},
		{"id": item.ID, "name": "bad", "createOnly": true}, {"email": item.Email, "createOnly": nil}, {"email": item.Email, "createOnly": "true"},
		{"csv": "email\none@example.org", "createOnly": true}, {"csv": "email\none@example.org", "revision": item.Revision},
	} {
		if status := client.do("POST", path, req, nil); status != 400 {
			t.Fatal(status)
		}
	}
	del := path + "/" + item.ID + "?revision="
	for _, rev := range []string{"", "bad", strings.Repeat("z", 64), item.Revision + "&revision=" + item.Revision, item.Revision + ";x"} {
		if status := client.do("DELETE", del+rev, nil, nil); status != 400 {
			t.Fatal(status)
		}
	}
	group := createPermissionGroupAsAdmin(t, client, "Contacts", []string{PermissionMailContacts})
	createUserWithGroups(t, client, "other@example.org", []string{group})
	other := loginAs(t, client.server, "other@example.org", "Password123!")
	if status := other.do("POST", path, map[string]any{"email": item.Email, "createOnly": true}, nil); status != 201 {
		t.Fatal(status)
	}
	if status := other.do("DELETE", del+item.Revision, nil, nil); status != 404 {
		t.Fatal(status)
	}
	if status := other.do("POST", path, map[string]string{"id": item.ID, "revision": item.Revision, "note": "foreign"}, nil); status != 404 {
		t.Fatal(status)
	}
	var out struct{ Items []contactView }
	if code := client.do("GET", path+"?includeRevision=true", nil, &out); code != 200 || len(out.Items) != 1 || out.Items[0] != item {
		t.Fatal("guard failure changed owner record")
	}
	if status := client.do("DELETE", path+"/"+item.ID, nil, nil); status != 200 {
		t.Fatal(status)
	}
}

func TestContactLongEmailCanBeItsDisplayName(t *testing.T) {
	_, client, _ := newAdminPaginationTest(t)
	const path = "/api/me/contacts"
	domain := strings.Repeat("d", 60) + ".example.org"
	address := func(letter string) string { return strings.Repeat(letter, 60) + "@" + domain }
	var saved contactView
	if code := client.do("POST", path, map[string]string{"email": address("a"), "note": "keep"}, &saved); code != 201 || saved.Name != address("a") || saved.Revision == "" {
		t.Fatalf("save status=%d contact=%+v", code, saved)
	}
	var edited contactView
	if code := client.do("POST", path, map[string]string{"id": saved.ID, "revision": saved.Revision, "email": address("b")}, &edited); code != 200 || edited.ID != saved.ID || edited.Email != address("b") || edited.Name != edited.Email || edited.Note != "keep" {
		t.Fatalf("edit status=%d contact=%+v", code, edited)
	}
	// The vCard exporter writes the email fallback as an explicit FN.
	exported := "BEGIN:VCARD\r\nVERSION:4.0\r\nFN:" + address("c") + "\r\nEMAIL:" + address("c") + "\r\nEND:VCARD\r\n"
	var imported contactImportResult
	if code := client.do("POST", path, map[string]string{"vCard": exported}, &imported); code != 200 || imported.Created != 1 {
		t.Fatalf("import status=%d result=%+v", code, imported)
	}
	if code := client.do("POST", path, map[string]string{"email": address("b"), "name": address("c")}, nil); code != 400 {
		t.Fatalf("overlong custom name status=%d", code)
	}
	var listed struct{ Items []Contact }
	if code := client.do("GET", path+"?sortBy=email", nil, &listed); code != 200 || len(listed.Items) != 2 || listed.Items[0] != edited.Contact || listed.Items[1].Email != address("c") || listed.Items[1].Name != address("c") {
		t.Fatalf("list status=%d contacts=%+v", code, listed.Items)
	}
}

func TestContactVCardDownloadRoundTrip(t *testing.T) {
	_, client, _ := newAdminPaginationTest(t)
	const path = "/api/me/contacts"
	group := createPermissionGroupAsAdmin(t, client, "Export contacts", []string{PermissionMailContacts})
	createUserWithGroups(t, client, "other@example.org", []string{group})
	other := loginAs(t, client.server, "other@example.org", "Password123!")
	if status := other.do("POST", path, map[string]string{"email": "foreign@example.org", "note": "Other user"}, nil); status != 201 {
		t.Fatal(status)
	}
	name := strings.Repeat("名", 23) + "🙂,A;B\\C"
	note := strings.Repeat("甲", 30) + "\r\nEND:VCARD\nEMAIL:extra@example.org\nLiteral \\n,;\tmore"
	for _, contact := range []map[string]string{
		{"email": "a@example.org", "name": name, "note": note},
		{"email": "b@example.org", "name": "Another"},
		{"email": "c@example.net", "note": "Separate"},
	} {
		if status := client.do("POST", path, contact, nil); status != 201 {
			t.Fatal(status)
		}
	}
	download := func(query, more string) string {
		t.Helper()
		req, err := http.NewRequest(http.MethodGet, client.server.URL+path+"?format=vcard"+query, nil)
		if err != nil {
			t.Fatal(err)
		}
		req.AddCookie(client.cookie)
		resp, err := client.server.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		data, err := io.ReadAll(resp.Body)
		if err != nil || resp.StatusCode != 200 || resp.ContentLength != int64(len(data)) {
			t.Fatalf("status=%d length=%d read=%d err=%v", resp.StatusCode, resp.ContentLength, len(data), err)
		}
		h := resp.Header
		if h.Get("Content-Type") != "text/vcard" || !strings.Contains(h.Get("Content-Disposition"), "blue-mail-contacts.vcf") ||
			!strings.Contains(h.Get("Cache-Control"), "no-store") || h.Get("X-Content-Type-Options") != "nosniff" ||
			h.Get("X-BlueMail-Has-More") != more {
			t.Fatal("unexpected download headers")
		}
		body := string(data)
		for _, line := range strings.Split(body, "\r\n") {
			if !utf8.ValidString(line) || len(line) > 75 || strings.ContainsAny(line, "\r\n") {
				t.Fatalf("invalid physical line of %d bytes", len(line))
			}
		}
		return body
	}
	all := download("&sortBy=email", "")
	if got := download("&q=Separate&hasNote=true&limit=1", "false"); !strings.Contains(got, "FN:c@example.net") || strings.Contains(got, "Separate") {
		t.Fatal("note search must work without exporting the matching note")
	}
	if strings.Count(all, "BEGIN:VCARD") != 3 || strings.Contains(all, "NOTE:") || strings.Contains(all, "foreign") ||
		!strings.Contains(all, "\r\n 🙂\\,A\\;B\\\\C") || !strings.Contains(all, "FN:c@example.net") {
		t.Fatal("wrong contacts, escaping or notes in default export")
	}
	const search = "&q=example.org&sortBy=email&sortOrder=desc&limit=1"
	if got := download(search, "true"); got != "BEGIN:VCARD\r\nVERSION:4.0\r\nFN:Another\r\nEMAIL:b@example.org\r\nEND:VCARD\r\n" {
		t.Fatal("first page included an extra row or metadata")
	}
	data := download(search+"&offset=1&includeNotes=true", "false")
	if !strings.Contains(data, "NOTE:") || strings.Count(data, "\r\nEND:VCARD\r\n") != 1 || strings.Count(data, "\r\nEMAIL:") != 1 {
		t.Fatal("note became extra properties")
	}
	if got := download("&hasNote=true&q=example.org&includeNotes=true", ""); got != data {
		t.Fatal("filters changed exported card")
	}
	if got := download("&q=notfound", ""); got != "" {
		t.Fatal("unexpected contacts in empty export")
	}
	var result contactImportResult
	if status := other.do("POST", path, map[string]string{"vCard": data}, &result); status != 200 || result.Created != 1 {
		t.Fatalf("reimport status=%d", status)
	}
	var list struct{ Items []contactView }
	if status := other.do("GET", path+"?format=json&includeRevision=true&q=a%40example.org", nil, &list); status != 200 || len(list.Items) != 1 {
		t.Fatalf("list status=%d", status)
	}
	got := list.Items[0]
	if got.Name != name || got.Email != "a@example.org" || got.Revision == "" || got.Note != strings.ReplaceAll(note, "\r\n", "\n") {
		t.Fatal("contact did not round trip")
	}
}

func TestContactVCardDownloadValidation(t *testing.T) {
	_, client, _ := newAdminPaginationTest(t)
	const path = "/api/me/contacts?"
	for _, q := range []string{"format=invalid", "format=vcard&format=json", "includeNotes=true", "format=vcard&includeNotes=yes", "format=vcard&includeNotes=true&includeNotes=false", "format=vcard&includeRevision=true", "format=vcard&offset=1"} {
		if status := client.do("GET", path+q, nil, nil); status != 400 {
			t.Fatalf("query=%s status=%d", q, status)
		}
	}
	guest := &testClient{t: t, server: client.server}
	if status := guest.do("GET", path+"format=vcard&includeNotes=true", nil, nil); status != 401 {
		t.Fatalf("unauthenticated download status=%d", status)
	}
}

func BenchmarkContactRead(b *testing.B) {
	a, counts := countedAdminApp(b)
	user := benchUser(b, a)
	_, err := a.db.Exec(`WITH RECURSIVE seq(n) AS (VALUES(1) UNION ALL SELECT n+1 FROM seq WHERE n<5000)
 INSERT INTO contacts(id,user_id,name,email,note,created_at,updated_at)
 SELECT 'id'||n,?,printf('Person %05d',5001-n),printf('person%05d@example.test',n),?, '2026-01-01T00:00:00Z','' FROM seq`, user.ID, strings.Repeat("note", 500))
	if err != nil {
		b.Fatal(err)
	}
	for _, tc := range []struct{ name, query, match string }{
		{"page", "limit=20", "Person 00001"},
		{"deep", "limit=20&offset=4000", "Person 04001"},
		{"vcard", "format=vcard", "FN:Person 05000"},
	} {
		b.Run(tc.name, func(b *testing.B) {
			req := benchHandlerReq(b, user, "/api/me/contacts?"+tc.query)
			*counts = adminSQLCounts{}
			for b.Loop() {
				w := httptest.NewRecorder()
				a.handleListContacts(w, req)
				if w.Code != 200 || !bytes.Contains(w.Body.Bytes(), []byte(tc.match)) {
					b.Fatal(w.Code)
				}
			}
			b.ReportMetric(float64(counts.reads)/float64(b.N), "reads/op")
		})
	}
}
