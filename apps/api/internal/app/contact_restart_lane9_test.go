package app

import (
	"net/http"
	"net/url"
	"reflect"
	"strings"
	"testing"
)

func TestLane9ContactsSurviveRepeatedSQLiteStartup(t *testing.T) {
	// Keep the existing account, and recreate the pre-contacts schema boundary.
	legacy := newTestApp(t)
	stopTestWorkers(legacy)
	cfg := *legacy.config()
	if _, err := legacy.db.ExecContext(t.Context(), "DROP TABLE contacts"); err != nil {
		t.Fatal(err)
	}
	if err := legacy.Close(); err != nil {
		t.Fatal(err)
	}

	const path = "/api/me/contacts"
	const email = "dispatch@example.test"
	const name = "夜班调度📬"
	const note = "交接 20%!_\nEast; West"
	// Only the original fixture owns file cleanup. Close both the server and
	// the database before each subsequent run on the same SQLite file.
	run := func(check func(*testClient)) {
		t.Helper()
		app, err := New(cfg, legacy.log)
		if err != nil {
			t.Fatal(err)
		}
		defer func() {
			if err := app.Close(); err != nil {
				t.Error(err)
			}
		}()
		stopTestWorkers(app)
		server, client := testServerClient(t, app)
		defer server.Close()
		check(client)
	}
	list := func(client *testClient, query string) []Contact {
		t.Helper()
		var out struct{ Items []Contact }
		if code := client.do(http.MethodGet, path+query, nil, &out); code != http.StatusOK || out.Items == nil {
			t.Fatalf("list contacts %q: status=%d items=%v", query, code, out.Items)
		}
		return out.Items
	}
	save := func(client *testClient, address, display, memo string) Contact {
		t.Helper()
		var item Contact
		body := map[string]string{"email": address, "name": display, "note": memo}
		if code := client.do(http.MethodPost, path, body, &item); code != http.StatusCreated || item.ID == "" || item.CreatedAt.IsZero() {
			t.Fatalf("save contact: status=%d or missing identity", code)
		}
		return item
	}

	var original, fallback Contact
	run(func(client *testClient) {
		if items := list(client, ""); len(items) != 0 {
			t.Fatalf("fresh contacts table contains %d records", len(items))
		}
		original = save(client, strings.ToUpper(email), "  "+name+"  ", "  "+note+"\n")
		if original.Email != email || original.Name != name || original.Note != note {
			t.Fatalf("save did not preserve normalized contact fields: %+v", original)
		}
		fallback = save(client, "standby@example.test", "", "交接 200\nEast")
		if fallback.Name != fallback.Email {
			t.Fatalf("blank display name did not fall back to email: %+v", fallback)
		}
	})

	edited := original
	edited.Name = "白班调度"
	edited.Note = "已交接"
	run(func(client *testClient) {
		if got := list(client, ""); !reflect.DeepEqual(got, []Contact{fallback, original}) {
			t.Fatalf("contacts after first restart = %+v", got)
		}
		if got := list(client, "?q="+url.QueryEscape("20%!_")); !reflect.DeepEqual(got, []Contact{original}) {
			t.Fatalf("literal search after restart = %+v", got)
		}
		if got := save(client, email, edited.Name, edited.Note); got != edited {
			t.Fatalf("edit changed identity or lost fields: got %+v, want %+v", got, edited)
		}
		if code := client.do(http.MethodDelete, path+"/"+fallback.ID, nil, nil); code != http.StatusOK {
			t.Fatalf("delete contact: status=%d", code)
		}
	})
	run(func(client *testClient) {
		if got := list(client, ""); !reflect.DeepEqual(got, []Contact{edited}) {
			t.Fatalf("contacts after second restart = %+v", got)
		}
		if got := save(client, strings.ToUpper(email), edited.Name, edited.Note); got != edited {
			t.Fatalf("repeated save changed a contact: got %+v, want %+v", got, edited)
		}
		if got := list(client, ""); !reflect.DeepEqual(got, []Contact{edited}) {
			t.Fatalf("contacts after retry = %+v", got)
		}
	})
}
