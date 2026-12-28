package app

import (
	"maps"
	"net/http"
	"testing"
)

func TestLane9SignatureDefaultRollbackAndScopeMove(t *testing.T) {
	a, client, first := newAdminPaginationTest(t)
	second := createTestMailbox(t, client, first.DomainID, "second-signer", "Second", "", map[string]any{"userId": first.UserID})
	const path = "/api/me/signatures"
	create := func(scope, name string, preferred bool) MailSignature {
		t.Helper()
		var item MailSignature
		code := client.do("POST", path, map[string]any{
			"mailboxId": scope, "name": name, "content": name + "\nTeam", "isDefault": preferred,
		}, &item)
		if code != http.StatusCreated || item.ID == "" || item.IsDefault != preferred || item.MailboxID != scope {
			t.Fatalf("create %s: status=%d, unexpected signature", name, code)
		}
		return item
	}
	global := create("", "Global", true)
	local := create(first.ID, "Local", true)
	target := create(second.ID, "Target", true)
	spare := create(second.ID, "Spare", false)
	defaults := func(firstWant, secondWant MailSignature) {
		t.Helper()
		for scope, want := range map[string]MailSignature{"": global, first.ID: firstWant, second.ID: secondWant} {
			var result struct{ Signature *MailSignature }
			code := client.do("GET", path+"/default?mailboxId="+scope, nil, &result)
			got := result.Signature
			if code != http.StatusOK || got == nil || !got.IsDefault || got.ID != want.ID || got.MailboxID != want.MailboxID || got.Content != want.Content {
				t.Fatalf("compose lookup for %q: status=%d, want %s as default", scope, code, want.Name)
			}
		}
	}
	signatures := func() map[string]MailSignature {
		t.Helper()
		var result struct{ Items []MailSignature }
		if code := client.do("GET", path, nil, &result); code != http.StatusOK || len(result.Items) != 4 {
			t.Fatalf("profile list: status=%d count=%d", code, len(result.Items))
		}
		items := make(map[string]MailSignature)
		for _, item := range result.Items {
			items[item.ID] = item
		}
		return items
	}
	initial := signatures()
	defaults(local, target)
	// ABORT only reverses the failing statement. The handler must also roll
	// back its earlier UPDATE that cleared the destination's previous default.
	for _, op := range []string{"INSERT", "UPDATE"} {
		if _, err := a.db.Exec("CREATE TRIGGER lane9_fail_" + op + " AFTER " + op + " ON mail_signatures " +
			"WHEN NEW.is_default=1 BEGIN SELECT RAISE(ABORT, 'injected signature write failure'); END"); err != nil {
			t.Fatal(err)
		}
	}
	move := map[string]string{"mailboxId": second.ID, "content": "Transferred\nSupport"}
	for _, write := range []struct {
		action, suffix string
		payload        any
	}{
		{"replace on create", "", map[string]any{"mailboxId": second.ID, "name": "Replacement", "content": "New", "isDefault": true}},
		{"promote", "/" + spare.ID + "/default", nil},
		{"move across scopes", "/" + local.ID, move},
	} {
		if code := client.do("POST", path+write.suffix, write.payload, nil); code != http.StatusInternalServerError {
			t.Fatalf("%s: status=%d", write.action, code)
		}
		if !maps.Equal(initial, signatures()) {
			t.Fatalf("%s changed profile after failed write", write.action)
		}
		defaults(local, target)
	}
	for _, op := range []string{"INSERT", "UPDATE"} {
		if _, err := a.db.Exec("DROP TRIGGER lane9_fail_" + op); err != nil {
			t.Fatal(err)
		}
	}
	var moved MailSignature
	code := client.do("POST", path+"/"+local.ID, move, &moved)
	if code != http.StatusOK || moved.ID != local.ID || moved.MailboxID != second.ID || moved.Name != local.Name || !moved.IsDefault || moved.Content != move["content"] {
		t.Fatalf("retry status=%d, expected original signature as destination default", code)
	}
	after := signatures()
	if after[local.ID] != moved || after[target.ID].ID != target.ID || after[target.ID].IsDefault || after[global.ID] != global || after[spare.ID] != spare {
		t.Fatal("retry changed the wrong signatures")
	}
	defaults(global, moved)
}
