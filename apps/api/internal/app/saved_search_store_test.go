package app

import (
	"net/http"
	"strings"
	"testing"
	"time"
)

func TestSavedSearchExpiredRetry(t *testing.T) {
	a := newTestApp(t)
	owner, _ := searchTestUsers(t, a)
	const body = `{"name":"private","query":"subject:personal"}`
	var item savedSearch
	owner.check(t, "POST", savedSearchURL, body, 201, &item)
	start := a.now()
	for _, path := range []string{savedSearchURL, savedSearchURL + "/" + item.ID} {
		a.setNow(func() time.Time { return start })
		worker := interleaveBeforeTransaction(t, a, func() {
			// The session is valid when locked, but expires before the
			// requested search has been checked against the stored list.
			atLock := true
			a.setNow(func() time.Time {
				if atLock {
					atLock = false
					return start
				}
				return owner.cookie.Expires
			})
		})
		tab := searchClient{worker.Router(), owner.cookie}
		w := tab.request("POST", path, body)
		if w.Code != 401 || w.Header().Get("X-BlueMail-Session") != "expired" || strings.Contains(w.Body.String(), item.Query) {
			t.Errorf("expired retry returned %d: %s", w.Code, w.Body)
		}
	}
}

func TestSavedSearchRevokedDuringRequest(t *testing.T) {
	a := newTestApp(t)
	owner, other := searchTestUsers(t, a)
	const body = `{"query":"invoice"}`
	other.check(t, "POST", historyURL, body, 201, nil)
	worker := interleaveBeforeTransaction(t, a, func() {
		if _, err := a.db.Exec("UPDATE permission_groups SET permissions_json='[]' WHERE id=?", PermissionGroupRegular); err != nil {
			t.Fatal(err)
		}
	})
	tab := searchClient{worker.Router(), other.cookie}
	tab.check(t, "DELETE", historyURL, "", 403, nil)
	if _, err := a.db.Exec("UPDATE permission_groups SET permissions_json=? WHERE id=?", jsonEncode([]string{PermissionMailAccess, PermissionMailRead}), PermissionGroupRegular); err != nil {
		t.Fatal(err)
	}
	if got := searchTestList[searchHistoryItem](t, other, historyURL); len(got) != 1 || got[0].Query != "invoice" {
		t.Fatalf("unauthorized clear removed items: %+v", got)
	}
	worker = interleaveBeforeTransaction(t, a, func() {
		if _, err := a.db.Exec("DELETE FROM sessions WHERE token_hash=?", hashToken(owner.cookie.Value)); err != nil {
			t.Fatal(err)
		}
	})
	tab = searchClient{worker.Router(), owner.cookie}
	tab.check(t, "POST", savedSearchURL, `{"name":"x","query":"x"}`, 401, nil)
	var count int
	if err := a.db.QueryRow("SELECT COUNT(*) FROM saved_searches").Scan(&count); err != nil || count != 0 {
		t.Fatalf("revoked session stored a search: count=%d err=%v", count, err)
	}
}

func TestSavedSearchSchemaRecovery(t *testing.T) {
	a := newTestApp(t)
	owner, _ := searchTestUsers(t, a)
	// Simulate first access to a read-only SQLite database. Once writable,
	// the same router should recover without a process restart.
	if _, err := a.db.Exec("PRAGMA query_only=ON"); err != nil {
		t.Fatal(err)
	}
	owner.check(t, "GET", savedSearchURL, "", 500, nil)
	if _, err := a.db.Exec("PRAGMA query_only=OFF"); err != nil {
		t.Fatal(err)
	}
	var saved savedSearch
	var recent searchHistoryItem
	owner.check(t, "POST", savedSearchURL, `{"name":"Invoices","query":"invoice"}`, 201, &saved)
	owner.check(t, "POST", historyURL, `{"query":"invoice"}`, 201, &recent)
	// Open the populated file through the full startup migration path.
	reopened, err := New(*a.config(), a.log)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	stopTestWorkers(reopened)
	tab := searchClient{reopened.Router(), owner.cookie}
	if items := searchTestList[savedSearch](t, tab, savedSearchURL); len(items) != 1 || items[0] != saved {
		t.Fatalf("saved searches after reopening: %+v", items)
	}
	if items := searchTestList[searchHistoryItem](t, tab, historyURL); len(items) != 1 || items[0] != recent {
		t.Fatalf("search history after reopening: %+v", items)
	}
}

func TestSavedSearchStorageRollback(t *testing.T) {
	a, counts := countedAdminApp(t)
	owner, _ := searchTestUsers(t, a)
	var recent searchHistoryItem
	owner.check(t, "POST", historyURL, `{"query":"personal"}`, 201, &recent)
	start := a.now()
	// The writer reservation runs first. Expire the session only after
	// the DELETE has run but before commit.
	writesAfterDelete := counts.writes + 2
	a.setNow(func() time.Time {
		if counts.writes >= writesAfterDelete {
			return owner.cookie.Expires
		}
		return start
	})
	owner.check(t, "DELETE", historyURL, "", 401, nil)
	a.setNow(time.Now)
	if counts.writes != writesAfterDelete {
		t.Fatal("clear did not reach the database")
	}
	if items := searchTestList[searchHistoryItem](t, owner, historyURL); len(items) != 1 || items[0] != recent {
		t.Fatalf("expired clear was committed: %+v", items)
	}
	// A failed upsert cannot acknowledge success or lose the previous list.
	if _, err := a.db.Exec(`CREATE TRIGGER reject_history BEFORE UPDATE ON search_history
		BEGIN SELECT RAISE(ABORT, 'synthetic'); END`); err != nil {
		t.Fatal(err)
	}
	owner.check(t, "POST", historyURL, `{"query":"new"}`, 500, nil)
	if items := searchTestList[searchHistoryItem](t, owner, historyURL); len(items) != 1 || items[0] != recent {
		t.Fatalf("failed write changed history: %+v", items)
	}
}

func TestSavedSearchListRechecksAccess(t *testing.T) {
	for _, tc := range []struct {
		path string
		list func(*App, http.ResponseWriter, *http.Request)
	}{
		{savedSearchURL, (*App).handleListSavedSearches},
		{historyURL, (*App).handleListSearchHistory},
	} {
		t.Run(tc.path, func(t *testing.T) {
			a := newTestApp(t)
			owner, other := searchTestUsers(t, a)
			for _, client := range []searchClient{owner, other} {
				client.check(t, "POST", savedSearchURL, `{"name":"private","query":"personal"}`, 201, nil)
				client.check(t, "POST", historyURL, `{"query":"personal"}`, 201, nil)
			}
			// Change access after the route's initial checks, as can happen
			// while waiting for schema initialization or a free connection.
			check := func(client searchClient, change func(), want int) {
				t.Helper()
				list := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					change()
					tc.list(a, w, r)
				})
				client.router = a.requireAuth(a.requireAllPermissions(PermissionMailAccess, PermissionMailRead)(list))
				w := client.request("GET", tc.path, "")
				if w.Code != want || strings.Contains(w.Body.String(), "personal") || want == 401 && w.Header().Get("X-BlueMail-Session") != "expired" {
					t.Errorf("got status %d, want %d with no private data", w.Code, want)
				}
			}
			check(other, func() {
				if _, err := a.db.Exec("UPDATE permission_groups SET permissions_json='[]' WHERE id=?", PermissionGroupRegular); err != nil {
					t.Fatal(err)
				}
			}, 403)
			check(owner, func() {
				a.setNow(func() time.Time { return owner.cookie.Expires })
			}, 401)
			a.setNow(time.Now)
			check(owner, func() {
				if _, err := a.db.Exec("DELETE FROM sessions WHERE token_hash=?", hashToken(owner.cookie.Value)); err != nil {
					t.Fatal(err)
				}
			}, 401)
		})
	}
}
