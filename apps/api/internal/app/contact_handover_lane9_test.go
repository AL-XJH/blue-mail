package app

import (
	"net/url"
	"strings"
	"testing"
)

// 邮件跟着邮箱移交，同一发件人在两本通讯录里的姓名和备注仍跟着各自的账号。
func TestLane9ContactOwnershipAcrossMailboxHandover(t *testing.T) {
	a, admin, primary := newAdminPaginationTest(t)
	root := t.TempDir()
	a.updateConfig(func(c *Config) { c.MaildirRoot = root })
	account := func(local string) (Mailbox, *testClient) {
		t.Helper()
		password := "Fixture-7!" + newID("test")
		box := createTestMailbox(t, admin, primary.DomainID, local, local, password, nil)
		return box, loginAs(t, admin.server, box.Address, password)
	}
	box, former := account("dispatch")
	destination, next := account("reception")
	id, msg, _ := insertInboxMessage(t, a, t.Context(), box.ID, "<contact-handover@example.test>", true)
	detail := "/api/mail/messages/" + id + "?markRead=0"
	const contacts = "/api/me/contacts"
	save := func(client *testClient, name, note string) Contact {
		t.Helper()
		var item Contact
		code := client.do("POST", contacts, map[string]string{"email": strings.ToUpper(msg.From), "name": name, "note": note}, &item)
		if code != 201 || item.ID == "" || item.CreatedAt.IsZero() || item.Email != msg.From || item.Name != name || item.Note != note {
			t.Fatalf("unexpected saved contact for %q, status=%d", name, code)
		}
		return item
	}
	check := func(client *testClient, want Contact) {
		t.Helper()
		var result struct{ Items []Contact }
		code := client.do("GET", contacts+"?q="+url.QueryEscape(msg.From), nil, &result)
		if code != 200 || len(result.Items) != 1 || result.Items[0] != want {
			t.Fatalf("lookup for %q status=%d count=%d or unexpected contact", want.Name, code, len(result.Items))
		}
	}
	original := save(former, "Supplier", "Monday\nOrder 20%")
	updated := save(former, "Billing, \"East\"", "Updated pickup")
	incoming := save(next, "Support", "Escalations only")
	if original.ID != updated.ID || !original.CreatedAt.Equal(updated.CreatedAt) || incoming.ID == original.ID {
		t.Fatal("case-normalized upsert must retain identity within one directory only")
	}
	assign := func(groups []string) {
		t.Helper()
		if code := admin.do("POST", "/api/admin/users/"+destination.UserID, map[string]any{"displayName": "reception", "role": "user", "permissionGroupIds": groups}, nil); code != 200 {
			t.Fatalf("assign permission groups: %d", code)
		}
	}
	reader := createAssignableGroup(t, admin, "Reception readers", []string{PermissionMailAccess, PermissionMailRead})
	assign([]string{reader.ID})
	if code := admin.do("POST", "/api/admin/mailboxes/"+box.ID, map[string]string{"userId": destination.UserID}, nil); code != 200 {
		t.Fatalf("handover: %d", code)
	}
	if code := former.do("GET", detail, nil, nil); code != 404 {
		t.Fatalf("former owner message status=%d", code)
	}
	var received MailMessage
	if code := next.do("GET", detail, nil, &received); code != 200 || received.From != msg.From || received.ID != id {
		t.Fatalf("new owner message status=%d", code)
	}
	check(former, updated)
	// 同一会话可读移交的邮件，但不能用发件人地址查询或改写自己的通讯录。
	for _, op := range []struct {
		method, path string
		body         any
	}{
		{"GET", contacts + "?q=" + url.QueryEscape(received.From), nil},
		{"POST", contacts, map[string]string{"email": received.From, "name": "Replace"}},
		{"DELETE", contacts + "/" + incoming.ID, nil},
	} {
		if code := next.do(op.method, op.path, op.body, nil); code != 403 {
			t.Fatalf("restricted %s status=%d", op.method, code)
		}
	}
	assign([]string{})
	check(next, incoming)
	if code := next.do("DELETE", contacts+"/"+updated.ID, nil, nil); code != 404 {
		t.Fatalf("delete former owner's contact status=%d", code)
	}
	if code := next.do("DELETE", contacts+"/"+incoming.ID, nil, nil); code != 200 {
		t.Fatalf("delete own contact status=%d", code)
	}
	replacement := save(next, "New desk", "Front office")
	if replacement.ID == incoming.ID {
		t.Fatal("recreated contact reused a stale id")
	}
	if code := next.do("DELETE", contacts+"/"+incoming.ID, nil, nil); code != 404 {
		t.Fatalf("stale deletion status=%d", code)
	}
	check(next, replacement)
	check(former, updated)
}
