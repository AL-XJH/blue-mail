package app

import (
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
)

func TestContactImportPreviewMergeAndReplay(t *testing.T) {
	_, client, _ := newAdminPaginationTest(t)
	const path = "/api/me/contacts"
	var first Contact
	if status := client.do("POST", path, map[string]string{"email": "first@example.org", "name": "Original", "note": "keep"}, &first); status != 201 {
		t.Fatal(status)
	}
	items := []map[string]string{{"email": " FIRST@example.org ", "name": " 新名字 "}, {"email": "two@example.org", "note": "line 1\nline 2"}}
	run := func(dry bool, mode string, want ...string) {
		t.Helper()
		payload := map[string]any{"items": items, "dryRun": dry}
		if mode != "" {
			payload["onConflict"] = mode
		}
		var result contactImportResult
		if status := client.do("POST", path, payload, &result); status != 200 || result.DryRun != dry || !slices.Equal(result.Actions, want) {
			t.Fatalf("status=%d result=%+v want=%v", status, result, want)
		}
		for _, action := range want {
			switch action {
			case "create":
				result.Created--
			case "update":
				result.Updated--
			case "skip":
				result.Skipped--
			}
		}
		if result.Created != 0 || result.Updated != 0 || result.Skipped != 0 {
			t.Fatalf("count differences %+v", result)
		}
	}
	verify := func(count int) {
		t.Helper()
		var list struct{ Items []Contact }
		if status := client.do("GET", path, nil, &list); status != 200 || len(list.Items) != count {
			t.Fatalf("status=%d list=%+v", status, list)
		}
		for _, item := range list.Items {
			switch item.Email {
			case first.Email:
				if item != first {
					t.Fatalf("got %+v, want %+v", item, first)
				}
			case "two@example.org":
				if item.Name != item.Email || item.Note != "line 1\nline 2" {
					t.Fatalf("second=%+v", item)
				}
			default:
				t.Fatal("unexpected row")
			}
		}
	}
	run(true, "update", "update", "create")
	verify(1)
	run(false, "", "skip", "create")
	verify(2)
	run(false, "update", "update", "skip")
	first.Name = "新名字"
	verify(2)
	run(false, "update", "skip", "skip")
	items[0] = map[string]string{"email": first.Email, "note": ""}
	run(false, "update", "update", "skip")
	first.Note = ""
	verify(2)
}

func TestContactImportValidationAndRollback(t *testing.T) {
	a, client, _ := newAdminPaginationTest(t)
	const path = "/api/me/contacts"
	first := map[string]string{"email": "one@example.org"}
	valid := []any{first}
	for i, payload := range []map[string]any{
		{"items": []any{}}, {"items": make([]any, 501)}, {"items": valid, "onConflict": "replace"}, {"items": valid, "email": "one@example.org"}, {"items": valid, "id": "a"}, {"dryRun": true, "email": "one@example.org"},
		{"items": []any{first, map[string]string{"email": " ONE@example.org "}}}, {"items": []any{first, map[string]string{"email": "bad"}}}, {"items": []any{first, map[string]string{"email": "two@example.org", "name": "bad\nname"}}}, {"items": []any{map[string]string{"email": "one@example.org", "unknown": ""}}},
	} {
		if status := client.do("POST", path, payload, nil); status != 400 {
			t.Fatalf("invalid case %d status=%d", i, status)
		}
	}
	if status := client.do("POST", path, map[string]any{"items": []any{map[string]string{"note": strings.Repeat("x", 4<<20)}}}, nil); status != 413 {
		t.Fatalf("oversize status=%d", status)
	}
	items := make([]map[string]string, 500)
	for i := range items {
		items[i] = map[string]string{"email": fmt.Sprintf("person%d@example.org", i)}
	}
	if _, err := a.db.Exec("CREATE TRIGGER abort_import BEFORE INSERT ON contacts WHEN NEW.email='person499@example.org' BEGIN SELECT RAISE(ABORT,'test failure'); END"); err != nil {
		t.Fatal(err)
	}
	payload := map[string]any{"items": items}
	if status := client.do("POST", path, payload, nil); status != 500 {
		t.Fatalf("failure status=%d", status)
	}
	var n int
	if err := a.db.QueryRow("SELECT COUNT(*) FROM contacts").Scan(&n); err != nil || n != 0 {
		t.Fatalf("partial write count=%d err=%v", n, err)
	}
	if _, err := a.db.Exec("DROP TRIGGER abort_import"); err != nil {
		t.Fatal(err)
	}
	var result contactImportResult
	if status := client.do("POST", path, payload, &result); status != 200 || result.Created != 500 {
		t.Fatalf("status=%d created=%d", status, result.Created)
	}
	if status := client.do("POST", path, payload, &result); status != 200 || result.Skipped != 500 {
		t.Fatalf("status=%d skipped=%d", status, result.Skipped)
	}
}

func TestContactImportBatchedUpdates(t *testing.T) {
	a, counts := countedAdminApp(t)
	user := benchUser(t, a)
	cookie, err := a.insertSession(httptest.NewRequest("GET", "/", nil), a.db, user.ID)
	if err != nil {
		t.Fatal(err)
	}
	seedAdminTarget(t, a, 1)
	if _, err := a.db.Exec(contactInsert+contactValues, "other", "target", "Other", "person0@example.org", "private", "2026-01-01T00:00:00Z", "2026-01-01T00:00:00Z"); err != nil {
		t.Fatal(err)
	}
	items := make([]map[string]string, 500)
	for i := range items {
		items[i] = map[string]string{"email": fmt.Sprintf("person%d@example.org", i), "note": fmt.Sprintf("old%d", i)}
	}
	run := func(status, writes int) contactImportResult {
		t.Helper()
		r := adminMutationRequest(user, "/api/me/contacts", jsonEncode(map[string]any{"items": items, "onConflict": "update"}))
		r.AddCookie(cookie)
		w := httptest.NewRecorder()
		*counts = adminSQLCounts{}
		a.handleCreateContact(w, r)
		if w.Code != status || counts.writes != writes {
			t.Fatalf("status=%d writes=%d want=%d/%d", w.Code, counts.writes, status, writes)
		}
		var result contactImportResult
		if err := json.Unmarshal(w.Body.Bytes(), &result); err != nil {
			t.Fatal(err)
		}
		return result
	}
	if got := run(200, 5); got.Created != 500 {
		t.Fatalf("created=%d", got.Created)
	}
	for i, item := range items {
		item["name"] = fmt.Sprintf("Name %d", i)
		if i%2 == 0 {
			delete(item, "note")
		} else {
			item["note"] = fmt.Sprintf("new%d", i)
		}
	}
	if _, err := a.db.Exec("CREATE TRIGGER stop_updates BEFORE UPDATE ON contacts WHEN NEW.email='person499@example.org' BEGIN SELECT RAISE(ABORT,'test failure'); END"); err != nil {
		t.Fatal(err)
	}
	run(500, 5)
	var n int
	if err := a.db.QueryRow("SELECT COUNT(*) FROM contacts WHERE user_id=? AND name=email", user.ID).Scan(&n); err != nil || n != 500 {
		t.Fatalf("rolled back rows=%d err=%v", n, err)
	}
	if _, err := a.db.Exec("DROP TRIGGER stop_updates"); err != nil {
		t.Fatal(err)
	}
	if got := run(200, 5); got.Updated != 500 {
		t.Fatalf("updated=%d", got.Updated)
	}
	if got := run(200, 0); got.Skipped != 500 {
		t.Fatalf("skipped=%d", got.Skipped)
	}
	var note string
	if err := a.db.QueryRow("SELECT note FROM contacts WHERE user_id='target'").Scan(&note); err != nil || note != "private" {
		t.Fatal("foreign row changed", err)
	}
	rows, err := a.db.Query(contactSelect, user.ID)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	n = 0
	for rows.Next() {
		item, err := scanContact(rows)
		if err != nil {
			t.Fatal(err)
		}
		var i int
		if _, err := fmt.Sscanf(item.Email, "person%d@example.org", &i); err != nil {
			t.Fatal(err)
		}
		wantNote := fmt.Sprintf("old%d", i)
		if i%2 != 0 {
			wantNote = fmt.Sprintf("new%d", i)
		}
		if item.Name != fmt.Sprintf("Name %d", i) || item.Note != wantNote {
			t.Fatalf("row %d fields do not match", i)
		}
		n++
	}
	if err := rows.Err(); err != nil || n != 500 {
		t.Fatal(n, err)
	}
}

func TestContactImportRejectsShortWrites(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	user, _ := defaultAdminUserAndMailbox(t, a)
	cookie, err := a.insertSession(httptest.NewRequest("GET", "/", nil), a.db, user.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a.db.Exec(contactInsert+contactValues, "existing", user.ID, "Original", "existing@example.org", "keep", "", ""); err != nil {
		t.Fatal(err)
	}
	// Even when SQLite reports no SQL error, a suppressed row must abort the
	// entire import, including every earlier 100-row batch.
	items := make([]map[string]string, 102)
	for i := range 101 {
		items[i] = map[string]string{"email": fmt.Sprintf("new%d@example.org", i)}
	}
	items[101] = map[string]string{"email": "existing@example.org", "name": "Changed"}
	for _, tc := range []struct{ op, email string }{{"INSERT", "new100@example.org"}, {"UPDATE", "existing@example.org"}} {
		t.Run(tc.op, func(t *testing.T) {
			if _, err := a.db.Exec("CREATE TRIGGER skip_contact BEFORE " + tc.op + " ON contacts WHEN NEW.email='" + tc.email + "' BEGIN SELECT RAISE(IGNORE); END"); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				if _, err := a.db.Exec("DROP TRIGGER skip_contact; DELETE FROM contacts WHERE id<>'existing'; UPDATE contacts SET name='Original' WHERE id='existing'"); err != nil {
					t.Error(err)
				}
			})
			req := adminMutationRequest(user, "/api/me/contacts", jsonEncode(map[string]any{"items": items, "onConflict": "update"}))
			req.AddCookie(cookie)
			w := httptest.NewRecorder()
			a.handleCreateContact(w, req)
			var n int
			var name string
			if err := a.db.QueryRow("SELECT COUNT(*),MIN(name) FROM contacts WHERE user_id=?", user.ID).Scan(&n, &name); err != nil || w.Code != 500 || n != 1 || name != "Original" {
				t.Errorf("status=%d count=%d name=%q err=%v", w.Code, n, name, err)
			}
		})
	}
}

func TestContactImportPreviewRevision(t *testing.T) {
	_, client, _ := newAdminPaginationTest(t)
	const path = "/api/me/contacts"
	save := func(email, note string) {
		t.Helper()
		if code := client.do("POST", path, map[string]string{"email": email, "note": note}, nil); code != 201 {
			t.Fatal(code)
		}
	}
	save("one@example.org", "before")
	first := map[string]string{"email": "one@example.org", "note": "from file"}
	second := map[string]string{"email": "two@example.org"}
	items := []map[string]string{first, second}
	request := map[string]any{"items": items, "onConflict": "update"}
	preview := func() string {
		t.Helper()
		delete(request, "previewRevision")
		request["dryRun"] = true
		var result contactImportResult
		if code := client.do("POST", path, request, &result); code != 200 || result.PreviewRevision == "" || result.Updated != 1 || result.Created != 1 {
			t.Fatalf("preview status=%d", code)
		}
		delete(request, "dryRun")
		request["previewRevision"] = result.PreviewRevision
		return result.PreviewRevision
	}
	check := func(want int) {
		t.Helper()
		if code := client.do("POST", path, request, nil); code != want {
			t.Fatalf("apply status=%d want=%d", code, want)
		}
	}
	rev := preview()
	for _, invalid := range []any{nil, 1, "", "short", strings.Repeat("x", 64)} {
		request["previewRevision"] = invalid
		check(400)
	}
	request["previewRevision"] = rev
	request["dryRun"] = true
	check(400)
	delete(request, "dryRun")
	request["onConflict"] = "skip"
	check(409)
	request["onConflict"] = "update"
	request["items"] = []map[string]string{second, first}
	check(409)
	request["items"] = items
	second["name"] = "unexpected"
	check(409)
	delete(second, "name")
	if preview() != rev {
		t.Fatal("unchanged preview was unstable")
	}
	// The plan is still update/create after a concurrent edit, but confirming
	// it must not clobber the new note or create the second contact.
	save("one@example.org", "edited elsewhere")
	check(409)
	var list struct{ Items []Contact }
	if code := client.do("GET", path, nil, &list); code != 200 || len(list.Items) != 1 || list.Items[0].Note != "edited elsewhere" {
		t.Fatal("stale preview changed contacts")
	}
	if preview() == rev {
		t.Fatal("preview did not capture changed note")
	}
	save("unrelated@example.org", "unrelated")
	check(200)
	check(409)
	if code := client.do("GET", path+"?sortBy=email", nil, &list); code != 200 || len(list.Items) != 3 || list.Items[0].Note != "from file" || list.Items[1].Email != "two@example.org" {
		t.Fatal("confirmed import failed")
	}
}

func TestContactImportVCardPreviewScopedToOwner(t *testing.T) {
	_, client, _ := newAdminPaginationTest(t)
	const path = "/api/me/contacts"
	group := createPermissionGroupAsAdmin(t, client, "Contacts", []string{PermissionMailContacts})
	createUserWithGroups(t, client, "other@example.org", []string{group})
	other := loginAs(t, client.server, "other@example.org", "Password123!")
	req := map[string]any{"vCard": "BEGIN:VCARD\nVERSION:4.0\nEMAIL:new@example.org\nEND:VCARD", "dryRun": true}
	var preview contactImportResult
	if code := client.do("POST", path, req, &preview); code != 200 || preview.PreviewRevision == "" {
		t.Fatal(code)
	}
	req["dryRun"] = false
	req["previewRevision"] = preview.PreviewRevision
	if code := other.do("POST", path, req, nil); code != 409 {
		t.Fatal(code)
	}
	req["onConflict"] = "skip"
	if code := client.do("POST", path, req, nil); code != 200 {
		t.Fatal(code)
	}
	var list struct{ Items []Contact }
	if code := other.do("GET", path, nil, &list); code != 200 || len(list.Items) != 0 {
		t.Fatal("foreign preview wrote contacts")
	}
}

func TestContactImportVerifiesFinalRows(t *testing.T) {
	a, client, _ := newAdminPaginationTest(t)
	const path = "/api/me/contacts"
	var old Contact
	if status := client.do("POST", path, map[string]string{"email": "old@example.org", "name": "Old", "note": "keep"}, &old); status != 201 {
		t.Fatal(status)
	}
	items := []map[string]string{{"email": "new@example.org"}, {"email": old.Email, "name": "New"}}
	for _, tc := range []struct{ op, change string }{
		{"INSERT", "UPDATE contacts SET note='rewritten' WHERE id=NEW.id"},
		{"UPDATE", "UPDATE contacts SET id='replacement' WHERE id=NEW.id"},
		{"UPDATE", "DELETE FROM contacts WHERE email='new@example.org'"},
		{"INSERT", "UPDATE contacts SET note='rewritten' WHERE email='old@example.org'"},
	} {
		if _, err := a.db.Exec("CREATE TRIGGER rewrite_contact AFTER " + tc.op + " ON contacts BEGIN " + tc.change + "; END"); err != nil {
			t.Fatal(err)
		}
		mode := "update"
		if tc.op == "INSERT" {
			mode = "skip"
		}
		status := client.do("POST", path, map[string]any{"items": items, "onConflict": mode}, nil)
		if _, err := a.db.Exec("DROP TRIGGER rewrite_contact"); err != nil {
			t.Fatal(err)
		}
		var list struct{ Items []Contact }
		if code := client.do("GET", path, nil, &list); status != 500 || code != 200 || !slices.Equal(list.Items, []Contact{old}) {
			t.Fatalf("%s rewrite: import=%d list=%d rows=%d", tc.op, status, code, len(list.Items))
		}
	}
}

func TestContactImportFillAndChangedFields(t *testing.T) {
	_, client, _ := newAdminPaginationTest(t)
	const path = "/api/me/contacts"
	seed := []map[string]string{
		{"email": "a@example.org", "note": "local"},
		{"email": "b@example.org", "name": "Saved"},
		{"email": "c@example.org", "name": "Keep", "note": "Keep"},
		{"email": "d@example.org"},
	}
	if code := client.do("POST", path, map[string]any{"items": seed}, nil); code != 200 {
		t.Fatal(code)
	}
	list := func() []Contact {
		t.Helper()
		var out struct{ Items []Contact }
		if code := client.do("GET", path+"?sortBy=email", nil, &out); code != 200 {
			t.Fatal(code)
		}
		return out.Items
	}
	before := list()
	items := []map[string]string{
		{"email": "a@example.org", "name": "New", "note": "overwrite"},
		{"email": "b@example.org", "name": "Other", "note": "imported"},
		{"email": "c@example.org", "name": "", "note": ""},
		{"email": "d@example.org", "name": "Name", "note": "Note"},
		{"email": "e@example.org", "note": "added"},
	}
	req := map[string]any{"items": items, "onConflict": "fill", "dryRun": true}
	var plan contactImportResult
	if code := client.do("POST", path, req, &plan); code != 200 || plan.PreviewRevision == "" || plan.Created != 1 || plan.Updated != 3 || plan.Skipped != 1 || !slices.Equal(plan.Actions, []string{"update", "update", "skip", "update", "create"}) {
		t.Fatal(code, plan.Actions)
	}
	want := [][]string{{"name"}, {"note"}, {}, {"name", "note"}, {"email", "name", "note"}}
	if jsonEncode(plan.ChangedFields) != jsonEncode(want) {
		t.Fatal(plan.ChangedFields)
	}
	req["dryRun"] = false
	req["previewRevision"] = plan.PreviewRevision
	for _, mode := range []string{"skip", "update"} {
		req["onConflict"] = mode
		if code := client.do("POST", path, req, nil); code != 409 {
			t.Fatal(mode, code)
		}
	}
	if !slices.Equal(before, list()) {
		t.Fatal("preview or conflicting policies wrote data")
	}
	req["onConflict"] = "fill"
	var result contactImportResult
	if code := client.do("POST", path, req, &result); code != 200 || !slices.Equal(result.Actions, plan.Actions) || result.ChangedFields != nil {
		t.Fatal(code)
	}
	before[0].Name = "New"
	before[1].Note = "imported"
	before[3].Name = "Name"
	before[3].Note = "Note"
	if got := list(); len(got) != 5 || !slices.Equal(got[:4], before) || got[4].Name != "e@example.org" || got[4].Note != "added" {
		t.Fatal("fill did not preserve existing fields and identities")
	}
	delete(req, "previewRevision")
	if code := client.do("POST", path, req, &result); code != 200 || result.Skipped != 5 {
		t.Fatal(code)
	}
	req["dryRun"] = true
	req["onConflict"] = "update"
	if code := client.do("POST", path, req, &plan); code != 200 || jsonEncode(plan.ChangedFields) != jsonEncode([][]string{{"note"}, {"name"}, {"name", "note"}, {}, {}}) {
		t.Fatal(code, plan.ChangedFields)
	}
}

func TestContactImportFillFiles(t *testing.T) {
	_, client, _ := newAdminPaginationTest(t)
	const path = "/api/me/contacts"
	for _, body := range []map[string]string{
		{"csv": "email,name\na@example.org,Original\nb@example.org,\n", "onConflict": "fill"},
		{"vCard": "BEGIN:VCARD\nVERSION:4.0\nFN:Both\nEMAIL:a@example.org\nEMAIL:b@example.org\nNOTE:text\nEND:VCARD", "onConflict": "fill"},
		{"csv": "email,name,note\na@example.org,Replace,Changed\nb@example.org,Replace,Changed\n", "onConflict": "fill"},
	} {
		if code := client.do("POST", path, body, nil); code != 200 {
			t.Fatal(code)
		}
	}
	var list struct{ Items []Contact }
	if code := client.do("GET", path+"?sortBy=email", nil, &list); code != 200 || len(list.Items) != 2 || list.Items[0].Name != "Original" || list.Items[1].Name != "Both" || list.Items[0].Note != "text" || list.Items[1].Note != "text" {
		t.Fatal("file merge changed populated fields")
	}
}
