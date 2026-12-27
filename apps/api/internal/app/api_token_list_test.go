package app

import (
	"strings"
	"testing"
	"time"
)

func TestAPITokenListInventory(t *testing.T) {
	a, client, _ := newAdminPaginationTest(t)
	user, _ := defaultAdminUserAndMailbox(t, a)
	now := a.now().UTC().Truncate(time.Second)
	a.setNow(func() time.Time { return now })
	stamp := now.Format(time.RFC3339Nano)
	future := now.Add(time.Hour).Format(time.RFC3339Nano)
	later := now.Add(time.Nanosecond).Format(time.RFC3339Nano)
	for _, row := range []struct {
		id, name, scope, created, expires string
		disabled                          bool
		used                              any
	}{
		{"a", "CI_100%", "messages:read", stamp, future, false, nil},
		{"b", "CI_1000", "*", later, later, false, stamp},
		{"c", "paused", "messages:send", stamp, stamp, true, nil},
		{"d", "expired", "messages:read", stamp, now.In(time.FixedZone("east", 8*3600)).Format(time.RFC3339Nano), false, nil},
		{"e", "legacy", "messages:send", stamp, "invalid", false, nil},
		{"f", "revoked", "messages:send", stamp, stamp, true, stamp},
	} {
		hash := hashToken(row.id)
		if row.id == "f" {
			hash = "revoked:f"
		}
		_, err := a.db.Exec(`INSERT INTO api_tokens(id,user_id,name,token_hash,last_used_at,expires_at,disabled,scopes_json,created_at,updated_at) VALUES(?,?,?,?,?,?,?,?,?,?)`, row.id, user.ID, row.name, hash, row.used, row.expires, boolInt(row.disabled), jsonEncode([]string{row.scope}), row.created, stamp)
		if err != nil {
			t.Fatal(err)
		}
	}
	const path = "/api/me/api-tokens"
	statuses := map[string]string{"a": "active", "b": "active", "c": "disabled", "d": "expired", "e": "expired", "f": "revoked"}
	for _, tc := range []struct {
		query, ids string
		total      int
		more       bool
	}{
		{"", "bfedca", 6, false}, {"?limit=2", "bf", 6, true}, {"?offset=2&limit=2", "ed", 6, true}, {"?offset=4&limit=2", "ca", 6, false}, {"?offset=9999", "", 6, false},
		{"?status=active&scope=messages:read&usage=unused", "a", 1, false},
		{"?status=active&expiresBefore=" + future, "b", 1, false},
		{"?status=expired", "ed", 2, false}, {"?status=disabled", "c", 1, false}, {"?status=revoked", "f", 1, false},
		{"?scope=*", "b", 1, false}, {"?scope=messages:send&usage=used", "bf", 2, false},
		{"?q=ci_100%25", "a", 1, false}, {"?q=missing", "", 0, false},
	} {
		var out struct {
			Items   []struct{ ID, Status string }
			Total   int
			HasMore bool
		}
		if status := client.do("GET", path+tc.query, nil, &out); status != 200 {
			t.Fatal(tc.query, status)
		}
		var ids strings.Builder
		for _, item := range out.Items {
			if item.Status != statuses[item.ID] {
				t.Fatal(item)
			}
			ids.WriteString(item.ID)
		}
		if out.Items == nil || ids.String() != tc.ids || out.Total != tc.total || out.HasMore != tc.more {
			t.Fatalf("%s got %+v", tc.query, out)
		}
	}
	for _, query := range []string{"status=all", "usage=unknown", "expiresBefore=no", "scope=mail", "offset=-1", "limit=0", "limit=501", "q=" + strings.Repeat("a", 81)} {
		if status := client.do("GET", path+"?"+query, nil, nil); status != 400 {
			t.Fatal(query, status)
		}
	}
}
