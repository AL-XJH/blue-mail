package app

import (
	"slices"
	"testing"
	"time"
)

func TestSignatureListOrdersSameSecondUpdates(t *testing.T) {
	a, client, _ := newAdminPaginationTest(t)
	const path = "/api/me/signatures"
	base := a.now().UTC().Truncate(time.Second).Add(time.Second)
	setTime := func(at time.Time) { a.setNow(func() time.Time { return at }) }
	setTime(base)
	var first, second MailSignature
	if code := client.do("POST", path, map[string]string{"name": "First", "content": "original"}, &first); code != 201 {
		t.Fatalf("create first signature: status=%d", code)
	}
	if code := client.do("POST", path, map[string]string{"name": "Second", "content": "original"}, &second); code != 201 {
		t.Fatalf("create second signature: status=%d", code)
	}
	setTime(base.Add(100 * time.Millisecond))
	if code := client.do("POST", path+"/"+first.ID, map[string]string{"content": "first update"}, &first); code != 200 {
		t.Fatalf("update first signature: status=%d", code)
	}
	setTime(base.Add(120 * time.Millisecond))
	if code := client.do("POST", path+"/"+second.ID, map[string]string{"content": "second update"}, &second); code != 200 {
		t.Fatalf("update second signature: status=%d", code)
	}
	if !second.UpdatedAt.After(first.UpdatedAt) {
		t.Fatal("fixture updates must have distinct timestamps in the same second")
	}
	var got struct{ Items []MailSignature }
	if code := client.do("GET", path, nil, &got); code != 200 || !slices.Equal(got.Items, []MailSignature{second, first}) {
		t.Fatalf("signature list status=%d items=%+v, want most recent update first", code, got.Items)
	}
}

func TestSignatureListOrdersStoredTimestamps(t *testing.T) {
	const earlier = "2026-12-30T00:00:00Z"
	const updated = "2026-12-31T00:00:01Z"
	for _, tc := range []struct {
		name                        string
		firstCreated, secondCreated string
		firstUpdated, secondUpdated string
		firstDefault, secondDefault bool
		want                        []string
	}{
		{
			name:         "fractional update precision",
			firstCreated: earlier, secondCreated: earlier,
			firstUpdated: "2026-12-31T00:00:00.1Z", secondUpdated: "2026-12-31T00:00:00.12Z",
			want: []string{"second", "first"},
		},
		{
			name:         "whole and fractional second",
			firstCreated: earlier, secondCreated: earlier,
			firstUpdated: "2026-12-31T00:00:00Z", secondUpdated: "2026-12-31T00:00:00.000000001Z",
			want: []string{"second", "first"},
		},
		{
			name:         "creation timestamp breaks update tie",
			firstCreated: "2026-12-31T00:00:00.1Z", secondCreated: "2026-12-31T00:00:00.12Z",
			firstUpdated: updated, secondUpdated: updated,
			want: []string{"second", "first"},
		},
		{
			name:         "default precedes more recent update",
			firstCreated: earlier, secondCreated: earlier,
			firstUpdated: earlier, secondUpdated: updated, firstDefault: true,
			want: []string{"first", "second"},
		},
		{
			name:         "defaults in separate scopes",
			firstCreated: earlier, secondCreated: earlier,
			firstUpdated: "2026-12-31T00:00:00.1Z", secondUpdated: "2026-12-31T00:00:00.12Z",
			firstDefault: true, secondDefault: true,
			want: []string{"second", "first"},
		},
		{
			name:         "update timestamps with different offsets",
			firstCreated: earlier, secondCreated: earlier,
			firstUpdated: "2026-12-31T02:00:00+02:00", secondUpdated: "2026-12-31T01:30:00Z",
			want: []string{"second", "first"},
		},
		{
			name:         "equal instants with different encodings",
			firstCreated: "2026-12-31T00:00:00.1Z", secondCreated: "2026-12-31T00:00:00.12Z",
			firstUpdated: "2026-12-31T01:00:01+01:00", secondUpdated: "2026-12-31T00:00:01.000000000Z",
			want: []string{"second", "first"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a, client, _ := newAdminPaginationTest(t)
			user, mailbox := defaultAdminUserAndMailbox(t, a)
			const path = "/api/me/signatures"
			var got struct{ Items []MailSignature }
			if code := client.do("GET", path, nil, &got); code != 200 || got.Items == nil || len(got.Items) != 0 {
				t.Fatalf("empty signature list status=%d items=%+v", code, got.Items)
			}
			for _, item := range []struct {
				id, scope, created, updated string
				isDefault                   bool
			}{
				{"first", "", tc.firstCreated, tc.firstUpdated, tc.firstDefault},
				{"second", mailbox.ID, tc.secondCreated, tc.secondUpdated, tc.secondDefault},
			} {
				if _, err := a.db.Exec(`INSERT INTO mail_signatures(id,user_id,mailbox_id,name,content,is_default,created_at,updated_at) VALUES(?,?,?,?,?,?,?,?)`,
					item.id, user.ID, item.scope, item.id, "content", boolInt(item.isDefault), item.created, item.updated); err != nil {
					t.Fatal(err)
				}
			}
			if code := client.do("GET", path, nil, &got); code != 200 {
				t.Fatalf("list signatures: status=%d", code)
			}
			ids := make([]string, len(got.Items))
			for i, item := range got.Items {
				ids[i] = item.ID
			}
			if !slices.Equal(ids, tc.want) {
				t.Fatalf("signature IDs = %v, want %v", ids, tc.want)
			}
		})
	}
}
