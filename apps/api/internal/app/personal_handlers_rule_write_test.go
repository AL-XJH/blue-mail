package app

import (
	"net/http/httptest"
	"strings"
	"testing"
)

func TestCreateRuleCommitsBeforeApplyingToExisting(t *testing.T) {
	for _, tc := range []struct{ name, trigger string }{
		{"missing", "BEFORE INSERT ON mail_rules BEGIN SELECT RAISE(IGNORE); END"},
		{"changed", "AFTER INSERT ON mail_rules BEGIN UPDATE mail_rules SET actions_json='[]',action='trash' WHERE id=NEW.id; END"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a, client, box := newAdminPaginationTest(t)
			a.updateConfig(func(cfg *Config) { cfg.MaildirRoot = t.TempDir() })
			inbox, err := a.ensureFolder(t.Context(), box.ID, "Inbox")
			if err != nil {
				t.Fatal(err)
			}
			id := seedRuleMessage(t, a, box.ID, inbox, "sender@example.test", "Sender")
			if _, err := a.db.Exec("CREATE TRIGGER incomplete_rule " + tc.trigger); err != nil {
				t.Fatal(err)
			}
			payload := map[string]any{"mailboxId": box.ID, "subjectContains": "hello", "action": "star", "applyToExisting": true}
			if code := client.do("POST", "/api/me/rules", payload, nil); code != 500 {
				t.Errorf("incomplete rule status=%d", code)
			}
			check := func(want int) {
				t.Helper()
				var rules, starred int
				if err := a.db.QueryRow("SELECT (SELECT COUNT(*) FROM mail_rules WHERE user_id=?),is_starred FROM messages WHERE id=?", box.UserID, id).Scan(&rules, &starred); err != nil || rules != want || starred != want {
					t.Errorf("rules=%d starred=%d want=%d err=%v", rules, starred, want, err)
				}
			}
			check(0)
			if _, err := a.db.Exec("DROP TRIGGER incomplete_rule"); err != nil {
				t.Fatal(err)
			}
			var out MailRule
			if code := client.do("POST", "/api/me/rules", payload, &out); code != 201 || out.AppliedExistingCount != 1 || out.AppliedExistingFailed != 0 || out.Action != "star" {
				t.Fatalf("retry status=%d applied=%d failed=%d", code, out.AppliedExistingCount, out.AppliedExistingFailed)
			}
			check(1)
		})
	}
}

func TestRuleWriteRechecksTargetsAndGrants(t *testing.T) {
	for _, change := range []string{"disabled-mailbox", "removed-label", "removed-forward", "disabled-telegram", "revoked-permission", "revoked-delete-session"} {
		t.Run(change, func(t *testing.T) {
			a, client, box := newAdminPaginationTest(t)
			userID := box.UserID
			method, path, want := "POST", "/api/me/rules", 404
			payload := map[string]any{"mailboxId": box.ID, "subjectContains": "hello", "action": "star"}
			query, key := "UPDATE mailboxes SET status='disabled' WHERE id=?", box.ID
			wantRules := 0
			switch change {
			case "removed-label":
				label, err := a.ensureLabel(t.Context(), box.ID, "Receipts", "")
				if err != nil {
					t.Fatal(err)
				}
				payload["actions"] = []MailRuleAction{{Type: "label", LabelID: label.ID}}
				query, key, want = "DELETE FROM mail_labels WHERE id=?", label.ID, 400
			case "removed-forward":
				recipients := seedVerifiedForwardRecipients(t, a, userID)
				payload["actions"] = []MailRuleAction{{Type: "forward", Value: recipients[0]}, {Type: "forward", Value: recipients[1]}}
				query, key, want = "DELETE FROM system_settings WHERE "+keyColumnSQL(a.config().DBDriver)+"=?", forwardAddressSettingKey(userID, forwardAddressID(recipients[1])), 400
			case "disabled-telegram":
				a.updateConfig(func(c *Config) { c.NotificationSecretKey = randomToken() })
				if _, err := a.db.Exec("INSERT INTO telegram_notification_settings(user_id,bot_token_ciphertext,chat_id,enabled,created_at,updated_at) VALUES(?,'fixture','test',1,'','')", userID); err != nil {
					t.Fatal(err)
				}
				payload["action"] = "telegram"
				query, key, want = "UPDATE telegram_notification_settings SET enabled=0 WHERE user_id=?", userID, 400
			case "revoked-permission":
				group := createPermissionGroupAsAdmin(t, client, "Rules", []string{PermissionMailRules})
				userID = createUserWithGroups(t, client, "rules@example.test", []string{group})
				delete(payload, "mailboxId")
				query, key, want = "UPDATE permission_groups SET permissions_json='[]' WHERE id=?", group, 403
			case "revoked-delete-session":
				var saved MailRule
				if code := client.do("POST", path, payload, &saved); code != 201 {
					t.Fatal(code)
				}
				method, path, wantRules = "DELETE", path+"/"+saved.ID, 1
				query, key, want = "DELETE FROM sessions WHERE user_id=?", userID, 401
			}
			req := httptest.NewRequest(method, path, strings.NewReader(jsonEncode(payload)))
			req.Header.Set("Content-Type", "application/json")
			cookie, err := a.insertSession(req, a.db, userID)
			if err != nil {
				t.Fatal(err)
			}
			req.AddCookie(cookie)
			changed := false
			worker := interleaveBeforeTransaction(t, a, func() {
				if _, err := a.db.Exec(query, key); err != nil {
					t.Fatal(err)
				}
				changed = true
			})
			w := httptest.NewRecorder()
			worker.Router().ServeHTTP(w, req)
			var n int
			err = a.db.QueryRow("SELECT COUNT(*) FROM mail_rules WHERE user_id=?", userID).Scan(&n)
			if !changed || w.Code != want || err != nil || n != wantRules {
				t.Fatalf("changed=%v status=%d want=%d rules=%d err=%v", changed, w.Code, want, n, err)
			}
		})
	}
}
