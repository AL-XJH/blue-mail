package app

import (
	"net/url"
	"testing"
)

func TestDomainDNSDueBeforeFiltering(t *testing.T) {
	a, admin, mb := newAdminPaginationTest(t)
	api := &testClient{t: t, server: admin.server, bearer: createTestAPITokenWithScopes(t, admin, "DNS inventory", []string{"domains:read"})}
	for _, row := range []struct {
		id    string
		stamp any
	}{
		{"a", nil}, {"b", "2026-12-01T12:00:00Z"}, {"c", "2026-12-01T12:00:00.1Z"}, {"d", "2026-12-01T12:00:00.12Z"}, {"e", "2026-12-01T12:00:00.121Z"},
	} {
		if _, err := a.db.Exec("INSERT INTO domains(id,name,status,dkim_selector,dkim_public_key,dkim_private_key,dns_status,dns_checked_at,created_at,updated_at) SELECT ?,?,'active',dkim_selector,dkim_public_key,dkim_private_key,?,?,created_at,updated_at FROM domains WHERE id=?", row.id, row.id+".due.test", map[bool]string{true: "unchecked", false: "ok"}[row.stamp == nil], row.stamp, mb.DomainID); err != nil {
			t.Fatal(err)
		}
	}
	type page struct {
		Items      []Domain
		HasMore    bool
		NextCursor string
	}
	cutoff := "dnsDueBefore=" + url.QueryEscape("2026-12-01T20:00:00.120+08:00")
	for _, route := range []struct {
		client *testClient
		prefix string
	}{{admin, "/api/admin"}, {api, "/api/open/v1"}, {api, "/api/open"}} {
		get := func(query, want string, code int) page {
			t.Helper()
			var out page
			got := route.client.do("GET", route.prefix+"/domains?q=due.test&"+query, nil, &out)
			ids := ""
			for _, d := range out.Items {
				ids += d.ID
			}
			if got != code || ids != want {
				t.Fatalf("%s %s: got %d %q, want %d %q", route.prefix, query, got, ids, code, want)
			}
			return out
		}
		get(cutoff, "abc", 200)
		get(cutoff+"&dnsStatus=ok", "bc", 200)
		get("dnsDueBefore=2026-12-01T12:00:00Z", "a", 200)
		get("dnsDueBefore=2026-12-01T12:00:00.100Z", "ab", 200)
		for _, query := range []string{"dnsDueBefore=", cutoff + "&" + cutoff, "dnsDueBefore=2026-12-01", "dnsDueBefore=now"} {
			get(query, "", 400)
		}
		first := get(cutoff+"&limit=2", "ab", 200)
		if route.client == admin {
			if !first.HasMore || get(cutoff+"&limit=2&offset=2", "c", 200).HasMore {
				t.Fatal("admin pagination")
			}
		} else {
			if first.NextCursor == "" {
				t.Fatal("missing cursor")
			}
			cursor := "cursor=" + first.NextCursor
			get(cutoff+"&"+cursor, "c", 200)
			get(cursor, "", 400)
			get("dnsDueBefore=2026-12-01T12:00:00Z&"+cursor, "", 400)
			old := openAPIResourcePage{filterKey: hashToken(jsonEncode([]string{"domains", "%due.test%", "status", "", "dnsStatus", ""}))}
			get("cursor="+old.nextCursor("d.due.test", "d"), "e", 200)
		}
	}
}
