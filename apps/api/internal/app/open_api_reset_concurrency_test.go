package app

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
)

func TestOpenAPIResetChecksMailboxOwnerAtWrite(t *testing.T) {
	for _, scenario := range []string{"owner", "deleted", "revoked", "reduced", "unchanged"} {
		t.Run(scenario, func(t *testing.T) {
			a := newTestApp(t)
			admin, mailbox := defaultAdminUserAndMailbox(t, a)
			seedAdminTarget(t, a, 0)
			if _, err := a.db.Exec("UPDATE mailboxes SET user_id='target',password_hash='unused' WHERE id=?", mailbox.ID); err != nil {
				t.Fatal(err)
			}
			if _, err := a.db.Exec(`INSERT INTO api_tokens(id,user_id,name,token_hash,expires_at,scopes_json,created_at,updated_at) VALUES('operator',?,'operator',?,?,'["users:reset-password"]','','')`, admin.ID, hashToken("reset-token"), a.now().Add(time.Hour).Format(time.RFC3339Nano)); err != nil {
				t.Fatal(err)
			}
			instance := interleaveBeforeTransaction(t, a, func() {
				var err error
				switch scenario {
				case "owner":
					_, err = a.db.Exec("UPDATE mailboxes SET user_id=?,password_hash='new-owner' WHERE id=?", admin.ID, mailbox.ID)
				case "revoked":
					_, err = a.db.Exec("UPDATE api_tokens SET disabled=1 WHERE id='operator'")
				case "reduced":
					_, err = a.db.Exec(`UPDATE api_tokens SET scopes_json='["messages:read"]' WHERE id='operator'`)
				case "deleted":
					_, err = a.db.Exec("DELETE FROM mailboxes WHERE id=?", mailbox.ID)
				}
				if err != nil {
					t.Fatal(err)
				}
			})
			router := chi.NewRouter()
			router.With(instance.requireAPIToken, instance.requireAPITokenScope("users:reset-password")).Post("/mailboxes/{id}/password", instance.handleOpenAPIResetMailboxPassword)
			w := httptest.NewRecorder()
			r := adminMutationRequest(nil, "/mailboxes/"+mailbox.ID+"/password", `{"password":"Reset12345!"}`)
			r.Header.Set("Authorization", "Bearer reset-token")
			router.ServeHTTP(w, r)
			var hash string
			if err := a.db.QueryRow("SELECT password_hash FROM users WHERE id='target'").Scan(&hash); err != nil {
				t.Fatal(err)
			}
			want := map[string]int{"owner": 409, "deleted": 404, "revoked": 401, "reduced": 403, "unchanged": 200}[scenario]
			if w.Code != want || (hash != "unused") != (want == http.StatusOK) {
				t.Fatalf("status=%d hash changed=%v body=%s", w.Code, hash != "unused", w.Body.String())
			}
			if scenario != "deleted" {
				var mailboxHash string
				if err := a.db.QueryRow("SELECT password_hash FROM mailboxes WHERE id=?", mailbox.ID).Scan(&mailboxHash); err != nil {
					t.Fatal(err)
				}
				if scenario == "owner" && mailboxHash != "new-owner" || scenario == "unchanged" && mailboxHash != hash {
					t.Fatal("mailbox password does not match owner")
				}
			}
		})
	}
}

func TestOpenAPIDeleteMailboxRechecksTokenAtWrite(t *testing.T) {
	for _, scenario := range []string{"revoked", "reduced", "owner", "unchanged", "wildcard"} {
		t.Run(scenario, func(t *testing.T) {
			a, admin, _ := newAdminPaginationTest(t)
			actor, mb := defaultAdminUserAndMailbox(t, a)
			seedAdminTarget(t, a, 0)
			if _, err := a.db.Exec("UPDATE mailboxes SET user_id='target' WHERE id=?", mb.ID); err != nil {
				t.Fatal(err)
			}
			scope := "mailboxes:write"
			if scenario == "wildcard" {
				scope = "*"
			}
			token := createTestAPITokenWithScopes(t, admin, "delete", []string{scope})
			instance := interleaveBeforeTransaction(t, a, func() {
				var err error
				switch scenario {
				case "revoked":
					_, err = a.db.Exec("UPDATE api_tokens SET disabled=1 WHERE token_hash=?", hashToken(token))
				case "reduced":
					_, err = a.db.Exec("UPDATE api_tokens SET scopes_json=? WHERE token_hash=?", jsonEncode([]string{"mailboxes:read"}), hashToken(token))
				case "owner":
					_, err = a.db.Exec("UPDATE mailboxes SET user_id=? WHERE id=?", actor.ID, mb.ID)
				}
				if err != nil {
					t.Fatal(err)
				}
			})
			req := httptest.NewRequest("DELETE", "/api/open/mailboxes/"+mb.ID, nil)
			req.Header.Set("Authorization", "Bearer "+token)
			req.AddCookie(admin.cookie)
			w := httptest.NewRecorder()
			instance.Router().ServeHTTP(w, req)
			want := map[string]int{"revoked": 401, "reduced": 403, "owner": 409, "unchanged": 200, "wildcard": 200}[scenario]
			var n int
			if err := a.db.QueryRow("SELECT COUNT(*) FROM mailboxes WHERE id=?", mb.ID).Scan(&n); err != nil || n != boolInt(want != 200) || w.Code != want {
				t.Fatalf("status=%d want=%d count=%d err=%v", w.Code, want, n, err)
			}
		})
	}
}

func TestOpenAPIUpdateMailboxRechecksStateAtWrite(t *testing.T) {
	for _, scenario := range []string{"metadata", "owner", "revoked", "reduced", "target-disabled", "transfer"} {
		t.Run(scenario, func(t *testing.T) {
			a := newTestApp(t)
			admin, mb := defaultAdminUserAndMailbox(t, a)
			seedAdminTarget(t, a, 0)
			if _, err := a.db.Exec("INSERT INTO api_tokens(id,user_id,name,token_hash,expires_at,scopes_json,created_at,updated_at) VALUES('operator',?,'operator',?,?,?,'','')", admin.ID, hashToken("operator-token"), a.now().Add(time.Hour).Format(time.RFC3339Nano), jsonEncode([]string{"mailboxes:write"})); err != nil {
				t.Fatal(err)
			}
			body := map[string]string{"displayName": "Renamed", "userId": " ", "status": ""}
			if scenario == "target-disabled" || scenario == "transfer" {
				body["userId"] = "target"
			}
			r := adminMutationRequest(nil, "/api/open/v1/mailboxes/"+mb.ID, jsonEncode(body))
			r.Header.Set("Authorization", "Bearer operator-token")
			r.Header.Set("Content-Type", "application/json")
			cookie, err := a.insertSession(r, a.db, admin.ID)
			if err != nil {
				t.Fatal(err)
			}
			r.AddCookie(cookie)
			instance := interleaveBeforeTransaction(t, a, func() {
				var err error
				switch scenario {
				case "metadata":
					_, err = a.db.Exec("UPDATE mailboxes SET quota_mb=517,status='disabled',updated_at='later' WHERE id=?", mb.ID)
				case "owner":
					_, err = a.db.Exec("UPDATE mailboxes SET user_id='target',password_hash='unused',updated_at='later' WHERE id=?", mb.ID)
				case "revoked":
					_, err = a.db.Exec("UPDATE api_tokens SET disabled=1 WHERE id='operator'")
				case "reduced":
					_, err = a.db.Exec("UPDATE api_tokens SET scopes_json='[]' WHERE id='operator'")
				case "target-disabled":
					_, err = a.db.Exec("UPDATE users SET disabled=1 WHERE id='target'")
				case "transfer":
					_, err = a.db.Exec("UPDATE users SET password_hash='fresh' WHERE id='target'")
				}
				if err != nil {
					t.Fatal(err)
				}
			})
			w := httptest.NewRecorder()
			instance.Router().ServeHTTP(w, r)
			want := map[string]int{"metadata": 200, "owner": 409, "revoked": 401, "reduced": 403, "target-disabled": 400, "transfer": 200}[scenario]
			after, err := a.mailboxByID(t.Context(), mb.ID)
			if err != nil || w.Code != want || (after.DisplayName == "Renamed") != (want == 200) {
				t.Fatalf("status %d want %d mailbox %+v err %v", w.Code, want, after, err)
			}
			if scenario == "metadata" && (after.Status != "disabled" || after.QuotaMB != 517) {
				t.Fatal("lost metadata", after)
			}
			if scenario == "owner" || scenario == "transfer" {
				var matches int
				if err := a.db.QueryRow("SELECT COUNT(*) FROM mailboxes m JOIN users u ON m.user_id=u.id WHERE m.id=? AND m.user_id='target' AND m.password_hash=u.password_hash", mb.ID).Scan(&matches); err != nil || matches != 1 {
					t.Fatal("wrong mailbox credentials", err)
				}
			} else if after.UserID != admin.ID {
				t.Fatal("unexpected transfer")
			}
		})
	}
}
