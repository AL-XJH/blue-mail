package app

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"
)

func chunkedBodyTestServer(t *testing.T, a *App) *httptest.Server {
	t.Helper()
	router := a.Router()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.ContentLength != -1 || !slices.Equal(r.TransferEncoding, []string{"chunked"}) {
			t.Errorf("request length=%d, transfer encoding=%v, want an unknown-length chunked body", r.ContentLength, r.TransferEncoding)
		}
		router.ServeHTTP(w, r)
	}))
	t.Cleanup(server.Close)
	return server
}

func checkChunkedBodyRequest(t *testing.T, server *httptest.Server, cookie *http.Cookie, method, path, body string, status int, dst any) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, method, server.URL+path, io.NopCloser(strings.NewReader(body)))
	if err != nil {
		t.Fatal(err)
	}
	req.ContentLength = -1
	req.TransferEncoding = []string{"chunked"}
	req.Header.Set("Content-Type", "application/json")
	req.AddCookie(cookie)
	response, err := server.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	raw, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatal(err)
	}
	if response.StatusCode != status {
		t.Fatalf("%s %s: status=%d, want %d; response=%s", method, path, response.StatusCode, status, raw)
	}
	if dst != nil {
		if err := json.Unmarshal(raw, dst); err != nil {
			t.Fatal(err)
		}
	}
}

func TestUnsnoozeChunkedRequestBody(t *testing.T) {
	a, client, mailbox, inbox := snoozeHTTPFixture(t)
	server := chunkedBodyTestServer(t, a)
	id := insertPaginationTestMessage(t, a, mailbox, inbox, a.now(), false)
	path := "/api/mail/messages/" + id
	for _, tc := range []struct {
		name, body string
		status     int
	}{
		{"empty", "", http.StatusOK},
		{"empty object", `{}`, http.StatusOK},
		{"matching version", `{"ifVersion":"CURRENT_VERSION"}`, http.StatusOK},
		{"at body limit", `{}` + strings.Repeat(" ", 4094), http.StatusOK},
		{"whitespace", " ", http.StatusBadRequest},
		{"null", `null`, http.StatusBadRequest},
		{"unknown field", `{"extra":true}`, http.StatusBadRequest},
		{"invalid version type", `{"ifVersion":123}`, http.StatusBadRequest},
		{"duplicate version", `{"ifVersion":"CURRENT_VERSION","ifVersion":"CURRENT_VERSION"}`, http.StatusBadRequest},
		{"stale version", `{"ifVersion":"stale"}`, http.StatusConflict},
		{"trailing JSON", `{} {}`, http.StatusBadRequest},
		{"incomplete JSON", `{`, http.StatusBadRequest},
		{"over body limit", `{}` + strings.Repeat(" ", 4095), http.StatusBadRequest},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var saved snoozeInfo
			if code := client.do("POST", path+"/snooze", map[string]time.Time{"until": a.now().Add(time.Hour)}, &saved); code != http.StatusOK {
				t.Fatal(code)
			}
			var result struct{ OK, Restored bool }
			body := strings.ReplaceAll(tc.body, "CURRENT_VERSION", saved.Version)
			checkChunkedBodyRequest(t, server, client.cookie, "POST", path+"/unsnooze", body, tc.status, &result)
			if tc.status == http.StatusOK {
				if !result.OK || !result.Restored || messageFolderID(t, a, id) != inbox {
					t.Fatalf("unsnooze result=%+v, message was not restored to Inbox", result)
				}
				checkSnoozeCount(t, a, 0)
				if tc.body == "" {
					checkChunkedBodyRequest(t, server, client.cookie, "POST", path+"/unsnooze", "", http.StatusOK, &result)
					if !result.OK || result.Restored {
						t.Fatalf("repeated unsnooze result=%+v", result)
					}
				}
				return
			}
			var reminders struct{ Items []snoozeListItem }
			if code := client.do("GET", "/api/mail/snoozed", nil, &reminders); code != http.StatusOK || len(reminders.Items) != 1 || reminders.Items[0].snoozeInfo != saved || messageFolderID(t, a, id) != saved.FolderID {
				t.Fatalf("rejected request changed reminder: status=%d, reminders=%+v", code, reminders)
			}
		})
	}
}

func TestSearchHistoryClearChunkedRequestBody(t *testing.T) {
	a, client, _, _ := snoozeHTTPFixture(t)
	server := chunkedBodyTestServer(t, a)
	var saved savedSearch
	if code := client.do("POST", savedSearchURL, map[string]string{"name": "Keep search", "query": "keep saved search"}, &saved); code != http.StatusCreated {
		t.Fatal(code)
	}
	for _, tc := range []struct {
		name, suffix, body string
		status             int
	}{
		{"empty", "", "", http.StatusOK},
		{"whitespace", "", " ", http.StatusBadRequest},
		{"empty object", "", `{}`, http.StatusBadRequest},
		{"null", "", `null`, http.StatusBadRequest},
		{"item body", "", `{"id":"item"}`, http.StatusBadRequest},
		{"incomplete JSON", "", `{`, http.StatusBadRequest},
		{"item query", "?id=item", "", http.StatusBadRequest},
		{"filter query", "?filter=read", "", http.StatusBadRequest},
		{"query and body", "?id=item", `{}`, http.StatusBadRequest},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var recorded searchHistoryItem
			if code := client.do("POST", historyURL, map[string]string{"query": "chunked request"}, &recorded); code != http.StatusCreated && code != http.StatusOK {
				t.Fatal(code)
			}
			var result struct{ OK bool }
			checkChunkedBodyRequest(t, server, client.cookie, "DELETE", historyURL+tc.suffix, tc.body, tc.status, &result)
			var history struct{ Items []searchHistoryItem }
			if code := client.do("GET", historyURL, nil, &history); code != http.StatusOK {
				t.Fatal(code)
			}
			if tc.status == http.StatusOK {
				if !result.OK || history.Items == nil || len(history.Items) != 0 {
					t.Fatalf("history was not cleared: result=%+v, history=%+v", result, history)
				}
				checkChunkedBodyRequest(t, server, client.cookie, "DELETE", historyURL, "", http.StatusOK, &result)
				if !result.OK {
					t.Fatal("repeated clear did not succeed")
				}
			} else if !slices.Equal(history.Items, []searchHistoryItem{recorded}) {
				t.Fatalf("rejected request changed history: %+v", history)
			}
			var searches struct{ Items []savedSearch }
			if code := client.do("GET", savedSearchURL, nil, &searches); code != http.StatusOK || !slices.Equal(searches.Items, []savedSearch{saved}) {
				t.Fatalf("saved search changed: status=%d, searches=%+v", code, searches)
			}
		})
	}
}
