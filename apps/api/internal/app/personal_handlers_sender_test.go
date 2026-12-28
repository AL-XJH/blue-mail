package app

import (
	"net/http"
	"testing"
)

func TestSenderRuleSwitchRollsBackOnDeleteFailure(t *testing.T) {
	for _, old := range []string{"blocked", "allowed"} {
		t.Run(old, func(t *testing.T) {
			a, client, box := newAdminPaginationTest(t)
			next := "allowed"
			if old == "allowed" {
				next = "blocked"
			}
			const email = "sender@example.test"
			if code := client.do("POST", "/api/me/"+old+"-senders", map[string]string{"email": email}, nil); code != http.StatusCreated {
				t.Fatal(code)
			}
			if _, err := a.db.Exec("CREATE TRIGGER fail_rule_delete BEFORE DELETE ON " + old + "_senders BEGIN SELECT RAISE(ABORT,'delete failed'); END"); err != nil {
				t.Fatal(err)
			}
			path := "/api/me/" + next + "-senders"
			payload := map[string]string{"email": email, "mailboxId": box.ID, "reason": "switch"}
			if code := client.do("POST", path, payload, nil); code != http.StatusInternalServerError {
				t.Errorf("failed switch returned %d", code)
			}
			check := func(oldCount, newCount int) {
				t.Helper()
				var kept, added int
				if err := a.db.QueryRow("SELECT (SELECT COUNT(*) FROM "+old+"_senders WHERE email=? AND mailbox_id=''), (SELECT COUNT(*) FROM "+next+"_senders WHERE email=? AND mailbox_id=?)", email, email, box.ID).Scan(&kept, &added); err != nil || kept != oldCount || added != newCount {
					t.Fatalf("old=%d new=%d err=%v", kept, added, err)
				}
			}
			check(1, 0)
			if _, err := a.db.Exec("DROP TRIGGER fail_rule_delete"); err != nil {
				t.Fatal(err)
			}
			var out BlockedSender
			if code := client.do("POST", path, payload, &out); code != http.StatusCreated || !out.RemovedOpposite || out.Reason != "switch" || out.ID == "" {
				t.Fatalf("switch result %d %+v", code, out)
			}
			check(0, 1)
			payload["reason"] = "updated"
			var updated BlockedSender
			if code := client.do("POST", path, payload, &updated); code != http.StatusCreated || updated.RemovedOpposite || updated.ID != out.ID || updated.Reason != "updated" {
				t.Fatalf("upsert result %d %+v", code, updated)
			}
		})
	}
}

func TestSenderRuleAccountSwitchCoversAllMailboxes(t *testing.T) {
	a, client, first := newAdminPaginationTest(t)
	second := createTestMailbox(t, client, first.DomainID, "sender-second", "Second", "", map[string]any{"userId": first.UserID})
	const email = "sender@example.test"
	save := func(list, scope, address string, removed bool) {
		t.Helper()
		var out BlockedSender
		code := client.do("POST", "/api/me/"+list+"-senders", map[string]string{"email": address, "mailboxId": scope}, &out)
		if code != http.StatusCreated || out.RemovedOpposite != removed {
			t.Errorf("%s scope=%q status=%d removed=%v want=%v", list, scope, code, out.RemovedOpposite, removed)
		}
	}
	check := func(box, address string, allow bool) {
		t.Helper()
		user, allowed, blocked := a.inboundSenderPolicy(t.Context(), box, address)
		if user != first.UserID || allowed != allow || blocked == allow {
			t.Errorf("scope=%q allowed=%v blocked=%v want allowed=%v only", box, allowed, blocked, allow)
		}
	}
	save("allowed", first.ID, email, false)
	save("allowed", second.ID, email, false)
	save("allowed", second.ID, "other@example.test", false)
	save("blocked", first.ID, email, true)
	check(first.ID, email, false)
	check(second.ID, email, true)
	save("allowed", first.ID, email, true)
	save("blocked", "all", email, true)
	check(first.ID, email, false)
	check(second.ID, email, false)
	check(second.ID, "other@example.test", true)
	save("blocked", second.ID, email, false)
	save("allowed", "", email, true)
	check(first.ID, email, true)
	check(second.ID, email, true)
}

func TestSenderRuleSwitchRollsBackOnSkippedDelete(t *testing.T) {
	a, client, box := newAdminPaginationTest(t)
	const email = "sender@example.test"
	if code := client.do("POST", "/api/me/allowed-senders", map[string]string{"email": email}, nil); code != http.StatusCreated {
		t.Fatal(code)
	}
	if _, err := a.db.Exec("CREATE TRIGGER skip_delete BEFORE DELETE ON allowed_senders BEGIN SELECT RAISE(IGNORE); END"); err != nil {
		t.Fatal(err)
	}
	if code := client.do("POST", "/api/me/blocked-senders", map[string]string{"email": email, "mailboxId": box.ID}, nil); code != http.StatusInternalServerError {
		t.Errorf("status=%d", code)
	}
	if _, allowed, blocked := a.inboundSenderPolicy(t.Context(), box.ID, email); !allowed || blocked {
		t.Fatal("incomplete switch changed inbound policy")
	}
}
