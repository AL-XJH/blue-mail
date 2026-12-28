package app

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

const savedSearchURL = "/api/me/saved-searches"

type searchClient struct {
	router http.Handler
	cookie *http.Cookie
}

func searchTestUsers(t *testing.T, a *App) (searchClient, searchClient) {
	t.Helper()
	stopTestWorkers(a)
	owner, _ := defaultAdminUserAndMailbox(t, a)
	now := messageTimestamp(a.now())
	_, err := a.db.Exec(`INSERT INTO users(id,email,display_name,role,password_hash,created_at,updated_at)
		VALUES('search_user','search@example.test','Other','user','unused',?,?)`, now, now)
	if err != nil {
		t.Fatal(err)
	}
	router := a.Router()
	client := func(userID string) searchClient {
		cookie, err := a.insertSession(httptest.NewRequest("POST", "/", nil), a.db, userID)
		if err != nil {
			t.Fatal(err)
		}
		return searchClient{router, cookie}
	}
	return client(owner.ID), client("search_user")
}

func (c searchClient) request(method, path, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	if c.cookie != nil {
		req.AddCookie(c.cookie)
	}
	w := httptest.NewRecorder()
	c.router.ServeHTTP(w, req)
	return w
}

func (c searchClient) check(t *testing.T, method, path, body string, status int, dst any) {
	t.Helper()
	w := c.request(method, path, body)
	if w.Code != status {
		t.Fatalf("%s %s got %d, want %d: %s", method, path, w.Code, status, w.Body)
	}
	if status < 300 && strings.HasPrefix(path, "/api/me/") && !strings.Contains(w.Header().Get("Cache-Control"), "no-store") {
		t.Fatal("search response can be cached")
	}
	if dst != nil {
		if err := json.Unmarshal(w.Body.Bytes(), dst); err != nil {
			t.Fatal(err)
		}
	}
}

func searchTestList[T any](t *testing.T, c searchClient, path string) []T {
	t.Helper()
	var list struct {
		Items []T `json:"items"`
	}
	c.check(t, "GET", path, "", 200, &list)
	if list.Items == nil {
		t.Fatal("expected an items array")
	}
	return list.Items
}

func TestSavedSearchLifecycle(t *testing.T) {
	a := newTestApp(t)
	owner, other := searchTestUsers(t, a)
	if got := searchTestList[savedSearch](t, owner, savedSearchURL); len(got) != 0 {
		t.Fatal(got)
	}
	const query = `subject:"季度  报告" -from:bot`
	body := jsonEncode(map[string]string{"name": "  Reports ", "query": "  " + query + " ", "filter": "Unread"})
	var item, retry, second savedSearch
	owner.check(t, "POST", savedSearchURL, body, 201, &item)
	if item.ID == "" || item.Name != "Reports" || item.Query != query || item.Filter != "unread" || item.CreatedAt.IsZero() || item.CreatedAt != item.UpdatedAt {
		t.Fatalf("unexpected receipt: %+v", item)
	}
	owner.check(t, "POST", savedSearchURL, body, 200, &retry)
	if retry != item {
		t.Fatalf("retry changed receipt: %+v", retry)
	}
	owner.check(t, "POST", savedSearchURL, `{"name":"reports","query":"other"}`, 409, nil)
	owner.check(t, "POST", savedSearchURL, `{"name":"待办","query":"has:attachment"}`, 201, &second)
	if second.Filter != "all" {
		t.Fatal(second)
	}
	// Re-run the idempotent schema initialization against populated storage.
	owner.router = a.Router()
	got := searchTestList[savedSearch](t, owner, savedSearchURL)
	if len(got) != 2 || got[0] != second || got[1] != item {
		t.Fatalf("saved list after reinitialization: %+v", got)
	}
	if got := searchTestList[savedSearch](t, other, savedSearchURL); len(got) != 0 {
		t.Fatal(got)
	}
	other.check(t, "DELETE", savedSearchURL+"/"+item.ID, "", 404, nil)
	other.check(t, "POST", savedSearchURL, body, 201, nil)
	owner.check(t, "DELETE", savedSearchURL+"/"+item.ID, "", 200, nil)
	owner.check(t, "DELETE", savedSearchURL+"/"+item.ID, "", 404, nil)
	if got := searchTestList[savedSearch](t, owner, savedSearchURL); len(got) != 1 || got[0] != second {
		t.Fatal(got)
	}
	if got := searchTestList[savedSearch](t, other, savedSearchURL); len(got) != 1 || got[0].ID == item.ID {
		t.Fatal(got)
	}
	if _, err := a.db.Exec("DELETE FROM users WHERE id='search_user'"); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := a.db.QueryRow("SELECT COUNT(*) FROM saved_searches WHERE user_id='search_user'").Scan(&n); err != nil || n != 0 {
		t.Fatalf("orphaned list: n=%d err=%v", n, err)
	}
}

func TestSavedSearchReplayAndInput(t *testing.T) {
	a := newTestApp(t)
	owner, _ := searchTestUsers(t, a)
	var terms []string
	for i := range 65 {
		terms = append(terms, fmt.Sprint(i))
	}
	for _, body := range []string{
		`{}`, `{"name":" ","query":"x"}`, `{"name":"x","query":" "}`, `{"name":"x","query":"\"\""}`,
		`{"name":"x","query":"a\u0000b"}`, `{"name":"a\u202eb","query":"x"}`,
		`{"name":"x","query":"x","userId":"search_user"}`, `{"name":"x","query":"a","filter":"invalid"}`,
		`{"name":"x","query":"x"}{}`, `{"name":"x","query":"x"}` + strings.Repeat(" ", maxSearchBodyBytes),
		jsonEncode(map[string]string{"name": strings.Repeat("字", 81), "query": "x"}),
		jsonEncode(map[string]string{"name": "x", "query": strings.Repeat("字", 257)}),
		jsonEncode(map[string]string{"name": "x", "query": strings.Join(terms, " ")}),
	} {
		owner.check(t, "POST", savedSearchURL, body, 400, nil)
	}
	if got := searchTestList[savedSearch](t, owner, savedSearchURL); len(got) != 0 {
		t.Fatal(got)
	}
	_, mailbox := defaultAdminUserAndMailbox(t, a)
	folder, err := a.ensureFolder(t.Context(), mailbox.ID, "Inbox")
	if err != nil {
		t.Fatal(err)
	}
	insertSearchProbeMessage(t, a, mailbox.ID, folder, "<match@example.test>", "July report", nil, nil)
	insertSearchProbeMessage(t, a, mailbox.ID, folder, "<skip@example.test>", "July report draft", nil, nil)
	owner.check(t, "POST", savedSearchURL, `{"name":"报表","query":"subject:\"July report\" -subject:draft","filter":"unread"}`, 201, nil)
	item := searchTestList[savedSearch](t, owner, savedSearchURL)[0]
	params := url.Values{"mailboxId": {mailbox.ID}, "q": {item.Query}, "filter": {item.Filter}}
	var page mailMessagePage
	owner.check(t, "GET", "/api/mail/messages?"+params.Encode(), "", 200, &page)
	if len(page.Items) != 1 || !pageHasMessageID(page, "<match@example.test>") {
		t.Fatalf("replayed query matched wrong messages: %+v", page.Items)
	}
}

func TestSavedSearchAccess(t *testing.T) {
	a := newTestApp(t)
	owner, other := searchTestUsers(t, a)
	anonymous := searchClient{router: owner.router}
	if _, err := a.db.Exec("UPDATE permission_groups SET permissions_json=? WHERE id=?", jsonEncode([]string{PermissionMailAccess}), PermissionGroupRegular); err != nil {
		t.Fatal(err)
	}
	for _, method := range []string{"GET", "POST", "DELETE"} {
		path := savedSearchURL
		if method == "DELETE" {
			path += "/unknown"
		}
		anonymous.check(t, method, path, "", 401, nil)
		other.check(t, method, path, "", 403, nil)
	}
}

func TestSavedSearchEditAtLimit(t *testing.T) {
	a := newTestApp(t)
	owner, other := searchTestUsers(t, a)
	var first savedSearch
	owner.check(t, "POST", savedSearchURL, `{"name":"old","query":"from:alice","filter":"starred"}`, 201, &first)
	for i := 1; i < maxSavedSearches; i++ {
		owner.check(t, "POST", savedSearchURL, fmt.Sprintf(`{"name":"Other%d","query":"query%d"}`, i, i), 201, nil)
	}
	const extra = `{"name":"extra","query":"x"}`
	owner.check(t, "POST", savedSearchURL, extra, 409, nil)
	other.check(t, "POST", savedSearchURL, extra, 201, nil)
	path := savedSearchURL + "/" + first.ID
	other.check(t, "POST", path, `{"name":"overwrite"}`, 404, nil)
	owner.check(t, "POST", path, `{"name":"other1"}`, 409, nil)
	for _, body := range []string{`{}`, `{"name":""}`, `{"query":" "}`, `{"filter":"unknown"}`, `{"id":"other"}`} {
		owner.check(t, "POST", path, body, 400, nil)
	}
	items := searchTestList[savedSearch](t, owner, savedSearchURL)
	if len(items) != maxSavedSearches || items[len(items)-1] != first {
		t.Fatalf("rejected write changed list (%d items)", len(items))
	}
	var edited, retried savedSearch
	owner.check(t, "POST", path, `{"name":" Updated "}`, 200, &edited)
	if edited.ID != first.ID || edited.Name != "Updated" || edited.searchCriteria != first.searchCriteria || edited.CreatedAt != first.CreatedAt || !edited.UpdatedAt.After(first.UpdatedAt) {
		t.Fatalf("partial rename: %+v", edited)
	}
	owner.check(t, "POST", path, `{"name":"Updated"}`, 200, &retried)
	if retried != edited {
		t.Fatalf("retry changed update receipt: %+v", retried)
	}
	owner.check(t, "POST", path, `{"filter":"attachments","query":"newer_than:7d"}`, 200, &edited)
	if edited.Name != "Updated" || edited.Filter != "attachments" || edited.Query != "newer_than:7d" {
		t.Fatal(edited)
	}
	items = searchTestList[savedSearch](t, owner, savedSearchURL)
	if len(items) != maxSavedSearches || items[0] != edited {
		t.Fatal("edited item should move to front without evicting other entries")
	}
	owner.check(t, "DELETE", path, "", 200, nil)
	owner.check(t, "POST", path, extra, 404, nil)
	owner.check(t, "POST", savedSearchURL, extra, 201, nil)
}

func TestSavedSearchConcurrentEdit(t *testing.T) {
	a := newTestApp(t)
	owner, _ := searchTestUsers(t, a)
	var item savedSearch
	owner.check(t, "POST", savedSearchURL, `{"name":"old","query":"old"}`, 201, &item)
	path := savedSearchURL + "/" + item.ID
	worker := interleaveBeforeTransaction(t, a, func() {
		owner.check(t, "POST", path, `{"query":"new","filter":"read"}`, 200, nil)
	})
	tab := searchClient{worker.Router(), owner.cookie}
	tab.check(t, "POST", path, `{"name":"renamed"}`, 200, &item)
	if item.Name != "renamed" || item.Query != "new" || item.Filter != "read" {
		t.Fatalf("rename overwrote concurrent edit: %+v", item)
	}
}

func TestSavedSearchAmbiguousFields(t *testing.T) {
	a := newTestApp(t)
	owner, _ := searchTestUsers(t, a)
	var saved savedSearch
	owner.check(t, "POST", savedSearchURL, `{"name":"Work","query":"original","filter":"read"}`, 201, &saved)
	path := savedSearchURL + "/" + saved.ID
	for _, tc := range []struct{ path, body string }{
		{savedSearchURL, `{"name":"A","name":"B","query":"x"}`},
		{savedSearchURL, `{"name":"C","query":"x","filter":null}`},
		{path, `{"name":"renamed","query":null}`},
		{path, `{"name":null,"query":"edited"}`},
		{path, `{"filter":"unread","Filter":"all"}`},
		{path, `{"query":"first","qu\u0065ry":"second"}`},
		{historyURL, `{"query":"first","query":"second"}`},
		{historyURL, `{"query":"first","QUERY":null}`},
		{historyURL, `{"query":"first","filter":null}`},
		{historyURL, `{"query":"first","filter":"read","filter":""}`},
	} {
		if w := owner.request("POST", tc.path, tc.body); w.Code != http.StatusBadRequest {
			t.Errorf("ambiguous fields %s returned %d", tc.body, w.Code)
		}
	}
	if items := searchTestList[savedSearch](t, owner, savedSearchURL); len(items) != 1 || items[0] != saved {
		t.Error("invalid requests changed saved searches")
	}
	if items := searchTestList[searchHistoryItem](t, owner, historyURL); len(items) != 0 {
		t.Error("invalid requests changed history")
	}
}
