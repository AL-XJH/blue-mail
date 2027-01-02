package app

import (
	"net/http"
	"net/url"
	"slices"
	"testing"
)

func TestContactSearchUnicodeCaseBeforePagination(t *testing.T) {
	a, client, _ := newAdminPaginationTest(t)
	items := []map[string]string{
		{"email": "0@example.test", "name": "Decoy", "note": "Emile without accent"},
		{"email": "a@example.test", "name": "Émile", "note": "plain"},
		{"email": "b@example.test", "name": "Second", "note": "Message for ÉMILE"},
		{"email": "émile@example.test", "name": "Third", "note": "plain"},
		{"email": "greek@example.test", "name": "ΑΘΉΝΑ", "note": "plain"},
		{"email": "cyrillic@example.test", "name": "Other", "note": "РАБОТА"},
		{"email": "literal@example.test", "name": "Other", "note": "État 20%!_"},
		{"email": "wildcard-decoy@example.test", "name": "Other", "note": "État 2000!x"},
	}
	if status := client.do("POST", contactPath, map[string]any{"items": items}, nil); status != http.StatusOK {
		t.Fatalf("seed status=%d", status)
	}
	// Queries must also work after the pool opens a replacement connection.
	a.db.SetMaxIdleConns(0)
	for _, tc := range []struct {
		query string
		want  []string
	}{
		{"émile", []string{"a@example.test", "b@example.test", "émile@example.test"}},
		{"ÉMILE", []string{"a@example.test", "b@example.test", "émile@example.test"}},
		{"αθήνα", []string{"greek@example.test"}},
		{"работа", []string{"cyrillic@example.test"}},
		{"état 20%!_", []string{"literal@example.test"}},
	} {
		t.Run(tc.query, func(t *testing.T) {
			var out struct{ Items []Contact }
			path := contactPath + "?sortBy=email&q=" + url.QueryEscape(tc.query)
			if status := client.do("GET", path, nil, &out); status != http.StatusOK {
				t.Fatalf("status=%d", status)
			}
			got := make([]string, 0, len(out.Items))
			for _, item := range out.Items {
				got = append(got, item.Email)
			}
			if !slices.Equal(got, tc.want) {
				t.Errorf("emails=%v, want %v", got, tc.want)
			}
		})
	}
	for _, tc := range []struct {
		offset, email string
		more          bool
	}{
		{"0", "a@example.test", true},
		{"1", "b@example.test", true},
		{"2", "émile@example.test", false},
		{"3", "", false},
	} {
		var out struct {
			Items   []Contact
			HasMore *bool
		}
		path := contactPath + "?q=" + url.QueryEscape("émile") + "&sortBy=email&limit=1&offset=" + tc.offset
		if status := client.do("GET", path, nil, &out); status != http.StatusOK {
			t.Fatalf("page %s status=%d", tc.offset, status)
		}
		got := ""
		for _, item := range out.Items {
			got += item.Email
		}
		if got != tc.email || len(out.Items) > 1 || out.HasMore == nil || *out.HasMore != tc.more {
			t.Errorf("page %s email=%q more=%v, want %q/%t", tc.offset, got, out.HasMore, tc.email, tc.more)
		}
	}
}
