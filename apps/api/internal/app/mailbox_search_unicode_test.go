package app

import (
	"fmt"
	"net/http"
	"net/url"
	"reflect"
	"testing"
)

func TestMailboxDisplayNameUnicodeSearchBeforePagination(t *testing.T) {
	a, client, mailbox := newAdminPaginationTest(t)
	for i, name := range []string{"Equipe", "Équipe North", "ÉQUIPE South", "équipe West", "ΑΘΉΝΑ", "РАБОТА", "État 20%!_", "État 2000!x"} {
		address := fmt.Sprintf("search-%d@blue-mail.local", i)
		if _, err := a.db.Exec(`INSERT INTO mailboxes(id,user_id,domain_id,local_part,address,display_name,password_hash,quota_mb,status,created_at,updated_at)
 SELECT ?,user_id,domain_id,?,?,?,password_hash,quota_mb,status,created_at,updated_at FROM mailboxes WHERE id=?`, fmt.Sprintf("search-mailbox-%d", i), fmt.Sprintf("search-%d", i), address, name, mailbox.ID); err != nil {
			t.Fatal(err)
		}
	}
	token := createTestAPIToken(t, client, "mailbox-unicode-search")
	open := &testClient{t: t, server: client.server, bearer: token}
	// The registered lower function must also exist on replacement connections.
	a.db.SetMaxIdleConns(0)
	for _, endpoint := range []struct {
		path   string
		client *testClient
	}{
		{"/api/admin/mailboxes", client},
		{"/api/open/mailboxes", open},
		{"/api/open/v1/mailboxes", open},
	} {
		t.Run(endpoint.path, func(t *testing.T) {
			for _, tc := range []struct {
				query string
				want  []string
			}{
				{"Équipe", []string{"search-1@blue-mail.local", "search-2@blue-mail.local", "search-3@blue-mail.local"}},
				{"éQUiPE", []string{"search-1@blue-mail.local", "search-2@blue-mail.local", "search-3@blue-mail.local"}},
				{"αθήνα", []string{"search-4@blue-mail.local"}},
				{"работа", []string{"search-5@blue-mail.local"}},
				{"état 20%!_", []string{"search-6@blue-mail.local"}},
			} {
				var out struct{ Items []Mailbox }
				if status := endpoint.client.do(http.MethodGet, endpoint.path+"?q="+url.QueryEscape(tc.query), nil, &out); status != http.StatusOK {
					t.Fatalf("query status=%d", status)
				}
				addresses := make([]string, len(out.Items))
				for i, mailbox := range out.Items {
					addresses[i] = mailbox.Address
				}
				if !reflect.DeepEqual(addresses, tc.want) {
					t.Errorf("q=%q addresses=%v, want %v", tc.query, addresses, tc.want)
				}
			}
			if endpoint.client == open {
				var addresses []string
				cursor := ""
				for page := 0; page < 4; page++ {
					var out struct {
						Items      []Mailbox
						NextCursor string
					}
					path := endpoint.path + "?q=" + url.QueryEscape("Équipe") + "&limit=1&cursor=" + url.QueryEscape(cursor)
					if status := open.do(http.MethodGet, path, nil, &out); status != http.StatusOK {
						t.Fatalf("page %d status=%d", page, status)
					}
					for _, mailbox := range out.Items {
						addresses = append(addresses, mailbox.Address)
					}
					cursor = out.NextCursor
					if cursor == "" {
						break
					}
				}
				want := []string{"search-1@blue-mail.local", "search-2@blue-mail.local", "search-3@blue-mail.local"}
				if !reflect.DeepEqual(addresses, want) || cursor != "" {
					t.Errorf("paginated addresses=%v cursor=%q", addresses, cursor)
				}
			}
		})
	}
}
