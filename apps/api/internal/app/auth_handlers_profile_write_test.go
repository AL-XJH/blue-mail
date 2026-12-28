package app

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestProfileWriteRechecksAccountAndSession(t *testing.T) {
	for _, tc := range []struct{ path, body string }{
		{"/api/me/profile", `{"displayName":"Changed"}`},
		{"/api/me/preferences", `{"showRemoteImages":true}`},
	} {
		for _, change := range []string{"logout", "disable"} {
			t.Run(tc.path+"/"+change, func(t *testing.T) {
				a := newTestApp(t)
				stopTestWorkers(a)
				user, _ := defaultAdminUserAndMailbox(t, a)
				req := httptest.NewRequest(http.MethodPost, tc.path, strings.NewReader(tc.body))
				req.Header.Set("Content-Type", "application/json")
				cookie, err := a.insertSession(req, a.db, user.ID)
				if err != nil {
					t.Fatal(err)
				}
				req.AddCookie(cookie)
				// The router has authenticated the request by the time decoding starts.
				req.Body = &permissionGroupEditBody{req.Body, func() {
					stmt := "DELETE FROM sessions WHERE user_id=?"
					if change == "disable" {
						stmt = "UPDATE users SET disabled=1 WHERE id=?"
					}
					if _, err := a.db.Exec(stmt, user.ID); err != nil {
						t.Fatal(err)
					}
				}}
				w := httptest.NewRecorder()
				a.Router().ServeHTTP(w, req)
				if w.Code != http.StatusUnauthorized || w.Header().Get("X-BlueMail-Session") != "expired" {
					t.Errorf("status=%d session=%s", w.Code, w.Header().Get("X-BlueMail-Session"))
				}
				var name string
				if err := a.db.QueryRow("SELECT display_name FROM users WHERE id=?", user.ID).Scan(&name); err != nil || name != user.DisplayName {
					t.Error("profile changed", err)
				}
				if prefs, err := a.userPreferences(t.Context(), user.ID); err != nil || prefs.ShowRemoteImages {
					t.Error("preferences changed", err)
				}
			})
		}
	}
}

func TestProfileWriteRollsBackOnReadbackFailure(t *testing.T) {
	a, admin, _ := newAdminPaginationTest(t)
	user, _ := defaultAdminUserAndMailbox(t, a)
	if _, err := a.db.Exec("DROP TABLE system_settings"); err != nil {
		t.Fatal(err)
	}
	if code := admin.do("POST", "/api/me/profile", map[string]string{"displayName": "Changed"}, nil); code != 500 {
		t.Fatal(code)
	}
	var name string
	if err := a.db.QueryRow("SELECT display_name FROM users WHERE id=?", user.ID).Scan(&name); err != nil || name != user.DisplayName {
		t.Fatal("failed response committed profile update", err)
	}
}
