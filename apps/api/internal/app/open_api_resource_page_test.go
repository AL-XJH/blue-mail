package app

import "testing"

func TestOpenAPIResourceFiltersAndCursor(t *testing.T) {
	a, admin, box := newAdminPaginationTest(t)
	token := createTestAPITokenWithScopes(t, admin, "inventory", []string{"domains:read", "mailboxes:read", "aliases:read"})
	client := &testClient{t: t, server: admin.server, bearer: token}
	d1 := createTestDomain(t, admin, "a.inventory.test")
	d2 := createTestDomain(t, admin, "b.inventory.test")
	if _, err := a.db.Exec("UPDATE domains SET dns_status='unknown' WHERE id IN (?,?)", d1.ID, d2.ID); err != nil {
		t.Fatal(err)
	}
	m1 := createTestMailbox(t, admin, d1.ID, "one", "Help_Desk", "", map[string]any{"userId": box.UserID})
	m2 := createTestMailbox(t, admin, d1.ID, "two", "Help_Desk", "", map[string]any{"userId": box.UserID})
	createTestMailbox(t, admin, d1.ID, "other", "HelpXDesk", "", map[string]any{"userId": box.UserID})
	createTestMailbox(t, admin, d2.ID, "else", "Help_Desk", "", map[string]any{"userId": box.UserID})
	var aliases [3]Alias
	for i, name := range []string{"alpha", "beta", "gamma"} {
		if code := admin.do("POST", "/api/admin/aliases", map[string]string{"domainId": d1.ID, "source": name, "destination": "support@example.org"}, &aliases[i]); code != 201 {
			t.Fatal(code)
		}
	}
	if code := admin.do("POST", "/api/admin/aliases/"+aliases[2].ID, map[string]bool{"enabled": false}, nil); code != 200 {
		t.Fatal(code)
	}
	type page struct {
		Items      []struct{ ID string }
		NextCursor string
	}
	for _, tc := range []struct{ resource, filters, first, second string }{
		{"domains", "dnsStatus=unknown&status=active&q=INVENTORY", d1.ID, d2.ID},
		{"mailboxes", "domainId=" + d1.ID + "&userId=" + box.UserID + "&status=active&q=_DESK", m1.ID, m2.ID},
		{"aliases", "enabled=true&domainId=" + d1.ID + "&q=SUPPORT", aliases[0].ID, aliases[1].ID},
	} {
		t.Run(tc.resource, func(t *testing.T) {
			path := "/api/open/v1/" + tc.resource + "?"
			var first, second page
			if code := client.do("GET", path+tc.filters+"&limit=1", nil, &first); code != 200 || len(first.Items) != 1 || first.Items[0].ID != tc.first || first.NextCursor == "" {
				t.Fatal(code, first)
			}
			cursor := "cursor=" + first.NextCursor
			if code := client.do("GET", path+tc.filters+"&"+cursor, nil, &second); code != 200 || len(second.Items) != 1 || second.Items[0].ID != tc.second || second.NextCursor != "" {
				t.Fatal(code, second)
			}
			for _, q := range []string{cursor, "q=another&" + cursor, tc.filters + "&cursor=" + encodeOpenAPIListCursor("a", "b"), "q=a&q=b", "cursor=bad", "cursor=&cursor="} {
				if code := client.do("GET", path+q, nil, nil); code != 400 {
					t.Errorf("%s status=%d", q, code)
				}
			}
		})
	}
	for _, path := range []string{"mailboxes?domainId=x&domainId=y", "mailboxes?userId=%00", "domains?dnsStatus=bad", "aliases?enabled=yes", "mailboxes?status=bad"} {
		if code := client.do("GET", "/api/open/v1/"+path, nil, nil); code != 400 {
			t.Errorf("%s status=%d", path, code)
		}
	}
	var legacy page
	if code := client.do("GET", "/api/open/v1/domains?cursor="+encodeOpenAPIListCursor(d1.Name, d1.ID), nil, &legacy); code != 200 || len(legacy.Items) == 0 || legacy.Items[0].ID != d2.ID {
		t.Fatal(code, legacy)
	}
}
