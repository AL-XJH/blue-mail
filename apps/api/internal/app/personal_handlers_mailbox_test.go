package app

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestApplyMailboxUsesTransactionalCredentialsAndLimits(t *testing.T) {
	for _, scenario := range []string{"password", "disabled", "logout", "permission", "limit", "bonus", "closed"} {
		t.Run(scenario, func(t *testing.T) {
			a, admin, client, owner, domain := setupQuotaTest(t)
			if scenario == "limit" || scenario == "bonus" {
				setRegularGroupMailboxLimit(t, admin, 1)
				if status := applyMailbox(t, client, domain.ID, "first"); status != http.StatusCreated {
					t.Fatal(status)
				}
				if scenario == "limit" {
					setRegularGroupMailboxLimit(t, admin, 2)
				}
			}
			req := httptest.NewRequest("POST", "/api/me/mailboxes/apply", strings.NewReader(jsonEncode(map[string]string{"localPart": "second", "domainId": domain.ID})))
			req.Header.Set("Content-Type", "application/json")
			req.AddCookie(client.cookie)
			var instance *App
			instance = interleaveBeforeTransaction(t, a, func() {
				var err error
				switch scenario {
				case "password":
					_, err = a.db.Exec("UPDATE users SET password_hash='changed' WHERE id=?", owner.ID)
				case "disabled":
					_, err = a.db.Exec("UPDATE users SET disabled=1 WHERE id=?", owner.ID)
				case "logout":
					_, err = a.db.Exec("DELETE FROM sessions WHERE user_id=?", owner.ID)
				case "permission":
					_, err = a.db.Exec("UPDATE permission_groups SET permissions_json='[]' WHERE id=?", PermissionGroupRegular)
				case "limit":
					setRegularGroupMailboxLimit(t, admin, 1)
				case "bonus":
					_, err = a.db.Exec("UPDATE users SET mailbox_quota_bonus=1 WHERE id=?", owner.ID)
				case "closed":
					instance.updateConfig(func(cfg *Config) { cfg.UserMailboxApplyEnabled = false })
				}
				if err != nil {
					t.Fatal(err)
				}
			})
			w := httptest.NewRecorder()
			instance.Router().ServeHTTP(w, req)
			want := map[string]int{"password": 201, "disabled": 401, "logout": 401, "permission": 403, "limit": 409, "bonus": 201, "closed": 403}[scenario]
			var total, matching int
			err := a.db.QueryRow("SELECT COUNT(*),COUNT(CASE WHEN m.password_hash=u.password_hash THEN 1 END) FROM mailboxes m JOIN users u ON u.id=m.user_id WHERE m.user_id=? AND m.local_part='second'", owner.ID).Scan(&total, &matching)
			if err != nil || w.Code != want || total != boolInt(want == http.StatusCreated) || matching != total {
				t.Fatalf("status=%d want=%d total=%d matching=%d err=%v", w.Code, want, total, matching, err)
			}
		})
	}
}

func TestApplyMailboxExpiryRollsBackQuotaAndFolders(t *testing.T) {
	a, counts := countedAdminApp(t)
	user, box := defaultAdminUserAndMailbox(t, a)
	a.updateConfig(func(cfg *Config) { cfg.UserMailboxApplyEnabled = true; cfg.UserMailboxDomainIDs = box.DomainID })
	call := sessionWriteRequests(t, a, counts, user.ID)
	read := func() [4]int {
		t.Helper()
		var s [4]int
		err := a.db.QueryRow(`SELECT mailboxes_created_total,(SELECT COUNT(*) FROM mailboxes),
  (SELECT COUNT(*) FROM folders),(SELECT COUNT(*) FROM mailbox_creation_events) FROM users WHERE id=?`, user.ID).Scan(&s[0], &s[1], &s[2], &s[3])
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	before := read()
	const path = "/api/me/mailboxes/apply"
	body := jsonEncode(map[string]string{"domainId": box.DomainID, "localPart": "deadline"})
	call("POST", path, body, true)
	if got := read(); got != before {
		t.Fatalf("expired request changed counts from %v to %v", before, got)
	}
	if w := call("POST", path, body, false); w.Code != 201 {
		t.Fatalf("retry status=%d", w.Code)
	}
}
