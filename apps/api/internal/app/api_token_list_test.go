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

func TestAPITokenListActivityMetadata(t *testing.T) {
	a, client, _ := newAdminPaginationTest(t)
	owner := mustAdminUserID(t, a)
	const path = "/api/me/api-tokens?"
	base := a.now().UTC().Truncate(time.Second)
	stamp := func(d time.Duration) string { return base.Add(d).Format(time.RFC3339Nano) }
	for _, row := range []struct {
		id      string
		used    any
		updated string
	}{
		{"a", nil, stamp(-time.Hour)},
		{"b", stamp(-time.Minute), stamp(-2 * time.Hour)},
		{"c", "invalid", stamp(-2 * time.Hour)},
	} {
		if _, err := a.db.Exec("INSERT INTO api_tokens(id,user_id,name,token_hash,last_used_at,expires_at,disabled,scopes_json,created_at,updated_at) VALUES(?,?,?,?,?,?,0,?,?,?)", row.id, owner, row.id, hashToken(row.id), row.used, stamp(time.Hour), jsonEncode([]string{"messages:read"}), stamp(-3*time.Hour), row.updated); err != nil {
			t.Fatal(err)
		}
	}
	for _, tc := range []struct{ query, ids string }{
		{"", "cba"}, {"sortBy=lastActivityAt", "bac"}, {"sortBy=name&limit=1&offset=1", "b"}, {"usage=used", "b"}, {"usage=unused", "a"}, {"inactiveBefore=" + stamp(-time.Minute), "a"}, {"scope=messages:read&sortBy=name&sortOrder=asc", "abc"},
	} {
		var result struct {
			Items []struct {
				ID              string
				LastUsedUnknown bool
				LastActivityAt  *time.Time
			}
		}
		if code := client.do("GET", path+tc.query, nil, &result); code != 200 {
			t.Fatal(tc.query, code)
		}
		ids := ""
		for _, item := range result.Items {
			ids += item.ID
			if item.LastUsedUnknown != (item.ID == "c") {
				t.Fatalf("unknown=%+v", item)
			}
			if item.ID == "c" {
				if item.LastActivityAt != nil {
					t.Fatal("malformed usage must leave activity unknown")
				}
				continue
			}
			expected := base.Add(-time.Hour)
			if item.ID == "b" {
				expected = base.Add(-time.Minute)
			}
			if item.LastActivityAt == nil || !item.LastActivityAt.Equal(expected) {
				t.Fatalf("%q got %+v want %v", tc.query, item, expected)
			}
		}
		if ids != tc.ids {
			t.Fatalf("%q ids=%q want=%q", tc.query, ids, tc.ids)
		}
	}
}

func TestAPITokenListTimeRanges(t *testing.T) {
	a, client, _ := newAdminPaginationTest(t)
	owner := mustAdminUserID(t, a)
	base := a.now().UTC().Truncate(time.Second)
	stamp := func(d time.Duration) string { return base.Add(d).Format(time.RFC3339Nano) }
	const path = "/api/me/api-tokens?"
	for _, row := range []struct {
		id, created, updated, expires string
		used                          any
		disabled                      int
	}{
		{"a", stamp(-3 * time.Hour), stamp(-time.Hour), stamp(time.Hour), nil, 0},
		{"b", stamp(-2 * time.Hour), stamp(-2 * time.Hour), stamp(2 * time.Hour), stamp(-time.Hour), 1},
		{"c", stamp(-time.Hour), stamp(-time.Hour), stamp(2*time.Hour - time.Nanosecond), stamp(-time.Minute), 0},
		{"d", "invalid", stamp(-time.Hour), "invalid", "invalid", 0},
	} {
		if _, err := a.db.Exec("INSERT INTO api_tokens(id,user_id,name,token_hash,last_used_at,expires_at,disabled,scopes_json,created_at,updated_at) VALUES(?,?,?,?,?,?,?,?,?,?)", row.id, owner, row.id, hashToken(row.id), row.used, row.expires, row.disabled, jsonEncode([]string{"messages:read"}), row.created, row.updated); err != nil {
			t.Fatal(err)
		}
	}
	east := strings.ReplaceAll(base.Add(-time.Hour).In(time.FixedZone("east", 8*3600)).Format(time.RFC3339Nano), "+", "%2B")
	check := func(q, ids string, total, active, disabled int, more bool) {
		t.Helper()
		var result struct {
			Items        []APIToken
			Total        int
			HasMore      bool
			StatusCounts map[string]int
		}
		code := client.do("GET", path+q, nil, &result)
		got := ""
		for _, item := range result.Items {
			got += item.ID
		}
		if code != 200 || result.Items == nil || ids != got || total != result.Total || result.HasMore != more || result.StatusCounts["active"] != active || result.StatusCounts["disabled"] != disabled {
			t.Fatalf("%q status=%d ids=%q total=%d counts=%v more=%v", q, code, got, result.Total, result.StatusCounts, result.HasMore)
		}
	}
	check("createdFrom="+stamp(-2*time.Hour)+"&createdBefore="+east, "b", 1, 0, 1, false)
	check("expiresFrom="+stamp(time.Hour)+"&expiresBefore="+stamp(2*time.Hour), "ca", 2, 2, 0, false)
	check("expiresFrom="+stamp(2*time.Hour)+"&expiresBefore=", "b", 1, 0, 1, false)
	check("lastUsedFrom="+east+"&lastUsedBefore="+stamp(-time.Minute), "b", 1, 0, 1, false)
	check("lastActivityFrom="+east+"&inactiveBefore="+stamp(-time.Minute)+"&status=active", "a", 1, 1, 1, false)
	check("lastActivityFrom="+east+"&sortBy=lastActivityAt&limit=1", "c", 3, 2, 1, true)
	check("createdFrom="+east+"&lastUsedFrom="+east+"&expiresFrom="+stamp(2*time.Hour), "", 0, 0, 0, false)
	for _, q := range []string{"createdFrom=", "expiresFrom=bad", "lastUsedFrom=" + east + "&lastUsedFrom=" + east, "createdFrom=" + east + "&createdBefore=" + east, "expiresFrom=" + stamp(0) + "&expiresBefore=" + east, "lastActivityFrom=" + east + "&inactiveBefore=" + east, "expiresBefore=&expiresBefore=" + east} {
		if status := client.do("GET", path+q, nil, nil); status != 400 {
			t.Fatalf("%q status=%d", q, status)
		}
	}
}

func TestAPITokenListExpiringSoon(t *testing.T) {
	a, client, _ := newAdminPaginationTest(t)
	owner := mustAdminUserID(t, a)
	base := a.now().UTC().Truncate(time.Second)
	now := base
	a.setNow(func() time.Time { return now })
	const week = 7 * 24 * time.Hour
	const path = "/api/me/api-tokens?sortBy=expiresAt&sortOrder=asc&"
	for _, row := range []struct {
		id       string
		delta    time.Duration
		disabled bool
	}{
		{"a", time.Hour, false}, {"b", week, false}, {"c", week + time.Nanosecond, false},
		{"d", time.Minute, true}, {"e", 0, false}, {"r", time.Second, true},
	} {
		hash := hashToken(row.id)
		if row.id == "r" {
			hash = "revoked:r"
		}
		stamp := base.Format(time.RFC3339Nano)
		expires := base.Add(row.delta).In(time.FixedZone("east", 8*3600)).Format(time.RFC3339Nano)
		if _, err := a.db.Exec("INSERT INTO api_tokens(id,user_id,name,token_hash,expires_at,disabled,scopes_json,created_at,updated_at) VALUES(?,?,?,?,?,?,?,?,?)", row.id, owner, row.id, hash, expires, boolInt(row.disabled), jsonEncode([]string{"messages:read"}), stamp, stamp); err != nil {
			t.Fatal(err)
		}
	}
	check := func(query, ids string, total, soon, active int, more bool, next time.Duration) {
		t.Helper()
		var result struct {
			Items []struct {
				ID, Status   string
				ExpiringSoon bool
			}
			Total, ExpiringSoonCount int
			StatusCounts             map[string]int
			HasMore                  bool
			NextChangeAt             *time.Time
		}
		status := client.do("GET", path+query, nil, &result)
		got := ""
		for _, item := range result.Items {
			got += item.ID
			if item.ExpiringSoon != (item.Status == "active" && (item.ID != "c" || now.After(base))) {
				t.Fatalf("bad warning on %+v", item)
			}
		}
		if status != 200 || got != ids || result.Total != total || result.ExpiringSoonCount != soon || result.HasMore != more || result.StatusCounts["active"] != active || len(result.StatusCounts) != 4 {
			t.Fatalf("query=%q status=%d got=%+v", query, status, result)
		}
		if next == 0 && result.NextChangeAt != nil || next != 0 && (result.NextChangeAt == nil || !result.NextChangeAt.Equal(base.Add(next))) {
			t.Fatalf("query=%q next=%v expected offset %v", query, result.NextChangeAt, next)
		}
	}
	check("status=soon&limit=1", "a", 2, 2, 3, true, time.Nanosecond)
	check("status=soon&offset=1&limit=1", "b", 2, 2, 3, false, time.Nanosecond)
	check("status=active", "abc", 3, 2, 3, false, time.Nanosecond)
	check("status=disabled", "d", 1, 2, 3, false, time.Nanosecond)
	check("status=soon&q=b", "b", 1, 1, 1, false, week)
	check("status=soon&q=r", "", 0, 0, 0, false, 0)
	check("status=soon&scope=aliases:read", "", 0, 0, 0, false, 0)
	now = base.Add(time.Nanosecond)
	check("status=soon", "abc", 3, 3, 3, false, time.Minute)
	now = base.Add(time.Hour)
	check("status=soon", "bc", 2, 2, 2, false, week)
}

func TestAPITokenListActivityAndUnknownUsage(t *testing.T) {
	a, client, box := newAdminPaginationTest(t)
	const created = "2025-01-01T00:00:00Z"
	const cutoff = "2025-03-01T00:00:00Z"
	const latest = "2025-04-01T00:00:00Z"
	for _, row := range []struct {
		id, updated string
		used        any
	}{
		{"a", created, nil}, {"b", latest, nil}, {"c", created, "2025-03-01T08:00:00+08:00"}, {"d", created, "broken"}, {"e", "broken", latest},
	} {
		if _, err := a.db.Exec("INSERT INTO api_tokens(id,user_id,name,token_hash,created_at,updated_at,last_used_at,expires_at,disabled,scopes_json) VALUES(?,?,?,?,?,?,?,?,0,'[]')", row.id, box.UserID, row.id, hashToken(row.id), created, row.updated, row.used, "2099-01-01T00:00:00Z"); err != nil {
			t.Fatal(err)
		}
	}
	for _, tc := range []struct{ query, want string }{
		{"", "edcba"}, {"usage=unused", "ba"}, {"usage=used", "ec"}, {"usage=invalid", "d"}, {"inactiveBefore=" + cutoff, "a"},
		{"sortBy=lastActivityAt&sortOrder=asc", "acbde"}, {"sortBy=lastActivityAt", "bcaed"},
	} {
		var out struct {
			Items []struct {
				ID, Usage      string
				LastActivityAt *time.Time
			}
			Total        int
			StatusCounts map[string]int
		}
		if status := client.do("GET", "/api/me/api-tokens?"+tc.query, nil, &out); status != 200 {
			t.Fatal(tc, status)
		}
		ids := ""
		for _, item := range out.Items {
			ids += item.ID
			usage := map[string]string{"a": "unused", "b": "unused", "c": "used", "d": "invalid", "e": "used"}[item.ID]
			activity := map[string]string{"a": created, "b": latest, "c": cutoff}[item.ID]
			if item.Usage != usage || (item.LastActivityAt == nil) != (activity == "") || item.LastActivityAt != nil && !item.LastActivityAt.Equal(parseTime(activity)) {
				t.Fatalf("unexpected activity %+v", item)
			}
		}
		if ids != tc.want || out.Total != len(ids) || out.StatusCounts["active"] != len(ids) {
			t.Fatalf("%s ids=%q out=%+v", tc.query, ids, out)
		}
	}
}
