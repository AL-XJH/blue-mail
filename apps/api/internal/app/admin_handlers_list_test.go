package app

import "testing"

func TestAdminAddressListsSearchAndPagination(t *testing.T) {
	a, admin, box := newAdminPaginationTest(t)
	domain := createTestDomain(t, admin, "zz.example.test")
	second := createTestMailbox(t, admin, domain.ID, "support", "Support_Desk", "", map[string]any{"userId": box.UserID})
	if _, err := a.db.Exec("UPDATE domains SET dns_status='unknown' WHERE id=?", domain.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := a.db.Exec("UPDATE mailboxes SET status='disabled' WHERE id=?", second.ID); err != nil {
		t.Fatal(err)
	}
	var aliases [2]Alias
	for i, name := range []string{"sales", "support-team"} {
		if code := admin.do("POST", "/api/admin/aliases", map[string]string{"source": name, "domainId": domain.ID, "destination": "ops@example.org,team@example.org"}, &aliases[i]); code != 201 {
			t.Fatal(code)
		}
	}
	if code := admin.do("POST", "/api/admin/aliases/"+aliases[0].ID, map[string]bool{"enabled": false}, nil); code != 200 {
		t.Fatal(code)
	}
	for _, tc := range []struct {
		url, id string
		more    bool
	}{
		{"domains?limit=1", box.DomainID, true},
		{"domains?limit=1&offset=1", domain.ID, false},
		{"domains?dnsStatus=unknown&status=active&q=ZZ", domain.ID, false},
		{"domains?dnsStatus=error", "", false},
		{"mailboxes?limit=1", box.ID, true},
		{"mailboxes?status=disabled&q=_DESK", second.ID, false},
		{"mailboxes?domainId=" + domain.ID + "&q=ADMIN&userId=" + box.UserID, second.ID, false},
		{"mailboxes?userId=missing", "", false},
		{"aliases?q=TEAM%40EXAMPLE&limit=1", aliases[0].ID, true},
		{"aliases?q=TEAM%40EXAMPLE&limit=1&offset=1", aliases[1].ID, false},
		{"aliases?enabled=false&domainId=" + domain.ID, aliases[0].ID, false},
		{"aliases?q=%25", "", false},
	} {
		var out struct {
			Items   []struct{ ID string }
			HasMore bool
		}
		if code := admin.do("GET", "/api/admin/"+tc.url, nil, &out); code != 200 || out.Items == nil || out.HasMore != tc.more || tc.id == "" && len(out.Items) != 0 || tc.id != "" && (len(out.Items) != 1 || out.Items[0].ID != tc.id) {
			t.Fatalf("%s status=%d result=%+v", tc.url, code, out)
		}
	}
	for _, url := range []string{"domains?dnsStatus=invalid", "aliases?enabled=notabool", "mailboxes?status=bad", "aliases?limit=0", "mailboxes?domainId=a&domainId=b", "mailboxes?userId=%00"} {
		if code := admin.do("GET", "/api/admin/"+url, nil, nil); code != 400 {
			t.Errorf("%s %d", url, code)
		}
	}
}
