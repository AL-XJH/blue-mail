package app

import (
	"fmt"
	"net/http/httptest"
	"testing"
	"time"
)

const historyURL = "/api/me/search-history"

func TestSearchHistoryLifecycle(t *testing.T) {
	a := newTestApp(t)
	owner, other := searchTestUsers(t, a)
	_, box := defaultAdminUserAndMailbox(t, a)
	owner.check(t, "GET", "/api/mail/messages?mailboxId="+box.ID+"&q=private", "", 200, nil)
	owner.check(t, "POST", savedSearchURL, `{"name":"work","query":"private"}`, 201, nil)
	if got := searchTestList[searchHistoryItem](t, owner, historyURL); len(got) != 0 {
		t.Fatalf("implicit history: %+v", got)
	}
	start := a.now().UTC()
	a.setNow(func() time.Time { return start })
	var first, filtered, repeated, theirs searchHistoryItem
	const body = `{"query":"  subject:\"two  words\" "}`
	owner.check(t, "POST", historyURL, body, 201, &first)
	if first.ID == "" || first.Query != `subject:"two  words"` || first.Filter != "all" || first.UseCount != 1 || !first.LastUsedAt.Equal(start) {
		t.Fatal(first)
	}
	owner.check(t, "POST", historyURL, `{"query":"subject:\"two  words\"","filter":"read"}`, 201, &filtered)
	other.check(t, "POST", historyURL, body, 201, &theirs)
	a.setNow(func() time.Time { return start.Add(time.Minute) })
	owner.check(t, "POST", historyURL, `{"query":"subject:\"two  words\"","filter":"ALL"}`, 200, &repeated)
	if repeated.ID != first.ID || repeated.UseCount != 2 || !repeated.LastUsedAt.Equal(start.Add(time.Minute)) {
		t.Fatalf("expected refresh of same query: %+v", repeated)
	}
	owner.router = a.Router()
	if got := searchTestList[searchHistoryItem](t, owner, historyURL+"?limit=1"); len(got) != 1 || got[0] != repeated {
		t.Fatalf("most recent query: %+v", got)
	}
	other.check(t, "DELETE", historyURL+"/"+first.ID, "", 404, nil)
	owner.check(t, "DELETE", historyURL+"?id="+first.ID, "", 400, nil)
	owner.check(t, "DELETE", historyURL, `{"id":"oops"}`, 400, nil)
	if got := searchTestList[searchHistoryItem](t, owner, historyURL); len(got) != 2 || got[0] != repeated || got[1] != filtered {
		t.Fatal(got)
	}
	owner.check(t, "DELETE", historyURL+"/"+first.ID, "", 200, nil)
	owner.check(t, "DELETE", historyURL+"/"+first.ID, "", 404, nil)
	if got := searchTestList[searchHistoryItem](t, owner, historyURL); len(got) != 1 || got[0] != filtered {
		t.Fatal(got)
	}
	owner.check(t, "DELETE", historyURL, "", 200, nil)
	owner.check(t, "DELETE", historyURL, "", 200, nil)
	if got := searchTestList[searchHistoryItem](t, owner, historyURL); len(got) != 0 {
		t.Fatal(got)
	}
	if got := searchTestList[searchHistoryItem](t, other, historyURL); len(got) != 1 || got[0] != theirs {
		t.Fatal(got)
	}
	if got := searchTestList[savedSearch](t, owner, savedSearchURL); len(got) != 1 || got[0].Name != "work" {
		t.Fatalf("clearing history also removed saved searches: %+v", got)
	}
}

func TestSearchHistoryRetention(t *testing.T) {
	a := newTestApp(t)
	owner, _ := searchTestUsers(t, a)
	now := a.now()
	a.setNow(func() time.Time { return now })
	for i := range maxSearchHistory {
		owner.check(t, "POST", historyURL, fmt.Sprintf(`{"query":"query%d"}`, i), 201, nil)
	}
	owner.check(t, "POST", historyURL, `{"query":"query0"}`, 200, nil)
	owner.check(t, "POST", historyURL, `{"query":"newest"}`, 201, nil)
	for _, suffix := range []string{"", "?limit=0", "?limit=oops", "?limit=500"} {
		got := searchTestList[searchHistoryItem](t, owner, historyURL+suffix)
		if len(got) != maxSearchHistory || got[0].Query != "newest" || got[1].Query != "query0" || got[1].UseCount != 2 {
			t.Fatalf("wrong most recent searches: %+v", got)
		}
		for i, item := range got[2:] {
			if item.Query != fmt.Sprint("query", maxSearchHistory-1-i) {
				t.Fatalf("wrong order at %d: %+v", i+2, item)
			}
		}
	}
}

func TestSearchHistoryConcurrency(t *testing.T) {
	a := newTestApp(t)
	owner, _ := searchTestUsers(t, a)
	// Independent API instances each pin one SQLite connection to the
	// same file. A single pool alone would serialize even unlocked reads.
	clients := []searchClient{owner}
	for range 3 {
		peer := cloneTestApp(a)
		db, err := openDatabase(t.Context(), *a.config())
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { db.Close() })
		peer.db = db
		clients = append(clients, searchClient{peer.Router(), owner.cookie})
	}
	const n = 24
	responses := make(chan *httptest.ResponseRecorder, n)
	start := make(chan struct{})
	for i := range n {
		go func() {
			<-start
			responses <- clients[i%len(clients)].request("POST", historyURL, `{"query":"in:Inbox"}`)
		}()
	}
	close(start)
	created := 0
	for range n {
		w := <-responses
		switch w.Code {
		case 201:
			created++
		case 200:
		default:
			t.Errorf("record returned %d: %s", w.Code, w.Body)
		}
	}
	items := searchTestList[searchHistoryItem](t, owner, historyURL)
	if created != 1 || len(items) != 1 || items[0].UseCount != n {
		t.Fatalf("created=%d items=%+v", created, items)
	}
}

func TestSearchHistoryAccess(t *testing.T) {
	a := newTestApp(t)
	owner, other := searchTestUsers(t, a)
	anonymous := searchClient{router: owner.router}
	if _, err := a.db.Exec("UPDATE permission_groups SET permissions_json=? WHERE id=?", jsonEncode([]string{PermissionMailRead}), PermissionGroupRegular); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ method, suffix string }{
		{"GET", ""}, {"POST", ""}, {"DELETE", "/unknown"}, {"DELETE", ""},
	} {
		anonymous.check(t, tc.method, historyURL+tc.suffix, "", 401, nil)
		other.check(t, tc.method, historyURL+tc.suffix, "", 403, nil)
	}
	for _, body := range []string{`{"userId":"search_user","query":"x"}`, `{"query":""}`, `{"query":"q","filter":"bogus"}`, `{"query":"x\u0000y"}`, `{"query":"x","useCount":9}`} {
		owner.check(t, "POST", historyURL, body, 400, nil)
	}
	if got := searchTestList[searchHistoryItem](t, owner, historyURL); len(got) != 0 {
		t.Fatal(got)
	}
}
