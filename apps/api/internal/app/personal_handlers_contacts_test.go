package app

import (
	"net/url"
	"strings"
	"testing"
)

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
