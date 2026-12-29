package app

import (
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

// A delete is still in flight when another tab deletes the same ID and two
// editors re-add the address. Hold the original DELETE at the SQLite boundary.
func TestLane9DelayedContactDeleteDuringConcurrentRecreation(t *testing.T) {
	a, client, _ := newAdminPaginationTest(t)
	user, _ := defaultAdminUserAndMailbox(t, a)
	const path = "/api/me/contacts"
	const email = "desk@example.test"
	var old Contact
	if code := client.do("POST", path, map[string]string{"email": email, "name": "Former"}, &old); code != http.StatusCreated || old.ID == "" {
		t.Fatalf("seed: %d", code)
	}
	deletePath := path + "/" + old.ID
	reached, release, done := make(chan struct{}), make(chan struct{}), make(chan struct{})
	slow := cloneTestApp(a)
	slow.db = sql.OpenDB(lane9BeforeWrite{base: a.db.Driver(), dsn: sqliteDSN(a.config().DBPath), run: sync.OnceFunc(func() { close(reached); <-release })})
	defer slow.db.Close()
	rec := httptest.NewRecorder()
	req := withChiParam(adminMutationRequest(user, deletePath, ""), "id", old.ID)
	req.Method = http.MethodDelete
	go func() { defer close(done); slow.handleDeleteContact(rec, req) }()
	finish := sync.OnceFunc(func() { close(release); <-done })
	defer finish()
	select {
	case <-reached:
	case <-done:
		t.Fatalf("delete completed before writing: %d", rec.Code)
	case <-t.Context().Done():
		t.Fatal(t.Context().Err())
	}
	var receipt struct{ OK bool }
	if code := client.do("DELETE", deletePath, nil, &receipt); code != http.StatusOK || !receipt.OK {
		t.Fatalf("other tab delete: %d", code)
	}

	// No fixed winner. Both requests must resolve to one new identity, and
	// name and note must always belong to the same submitted version.
	versions := []map[string]string{
		{"email": strings.ToUpper(email), "name": "Day", "note": "Morning"},
		{"email": email, "name": "Night", "note": "Evening"},
	}
	start := make(chan struct{})
	var wg sync.WaitGroup
	responses := make([]*httptest.ResponseRecorder, len(versions))
	for i, version := range versions {
		r := adminMutationRequest(user, path, jsonEncode(version))
		responses[i] = httptest.NewRecorder()
		wg.Add(1)
		go func() { defer wg.Done(); <-start; a.handleCreateContact(responses[i], r) }()
	}
	close(start)
	wg.Wait()
	var replacement Contact
	check := func(item Contact) {
		t.Helper()
		if item.Email != email || item.ID == "" || item.ID == old.ID || item.CreatedAt.IsZero() {
			t.Fatal("missing or reused identity after re-creation")
		}
		if replacement.ID != "" && (item.ID != replacement.ID || !item.CreatedAt.Equal(replacement.CreatedAt)) {
			t.Fatal("concurrent saves split the contact identity")
		}
		for _, v := range versions {
			if item.Name == v["name"] && item.Note == v["note"] {
				return
			}
		}
		t.Fatalf("unexpected name/note pair %q/%q", item.Name, item.Note)
	}
	for _, w := range responses {
		var item Contact
		if err := json.Unmarshal(w.Body.Bytes(), &item); w.Code != http.StatusCreated || err != nil {
			t.Fatalf("recreate: %d %v", w.Code, err)
		}
		check(item)
		replacement = item
	}
	finish()
	if rec.Code != http.StatusNotFound {
		t.Fatalf("delayed delete: %d", rec.Code)
	}
	var list struct{ Items []Contact }
	if code := client.do("GET", path, nil, &list); code != http.StatusOK || len(list.Items) != 1 {
		t.Fatalf("directory: %d count=%d", code, len(list.Items))
	}
	check(list.Items[0])
}
