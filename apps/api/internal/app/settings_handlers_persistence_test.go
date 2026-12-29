package app

import (
	"math"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestSettingsIncompleteSnapshotRollsBack(t *testing.T) {
	a, admin, _ := newAdminPaginationTest(t)
	const endpoint = "/api/admin/settings"
	save := func(title string, seconds int) int {
		return admin.do("POST", endpoint, map[string]any{"siteTitle": title, "mailRefreshSeconds": seconds}, nil)
	}
	if code := save("Before", 60); code != 200 {
		t.Fatal(code)
	}
	// A skipped row does not make SQLite return an execution error. Every
	// earlier change in this statement must still be rolled back.
	if _, err := a.db.Exec(`CREATE TRIGGER skip_title BEFORE UPDATE ON system_settings WHEN NEW.key='siteTitle' BEGIN SELECT RAISE(IGNORE); END`); err != nil {
		t.Fatal(err)
	}
	if code := save("After", 120); code != 500 {
		t.Errorf("incomplete save returned %d", code)
	}
	if got := a.config(); got.SiteTitle != "Before" || got.MailRefreshSeconds != 60 {
		t.Error("published incomplete settings")
	}
	values, err := a.readSettingValues(t.Context(), []string{"siteTitle", "mailRefreshSeconds"})
	if err != nil || values["siteTitle"] != "Before" || values["mailRefreshSeconds"] != "60" {
		t.Fatalf("incomplete settings persisted: %v %v", values, err)
	}
	if _, err := a.db.Exec("DROP TRIGGER skip_title"); err != nil {
		t.Fatal(err)
	}
	if code := save("After", 120); code != 200 {
		t.Fatal(code)
	}
	if err := a.loadPersistedSystemSettings(t.Context()); err != nil {
		t.Fatal(err)
	}
	if got := a.config(); got.SiteTitle != "After" || got.MailRefreshSeconds != 120 {
		t.Error("retry did not persist both fields")
	}
}

func TestSettingsSaveRollsBackWhenSessionExpiresDuringWrite(t *testing.T) {
	a, counts := countedAdminApp(t)
	const endpoint = "/api/admin/settings"
	actor, _ := defaultAdminUserAndMailbox(t, a)
	cookie, err := a.insertSession(httptest.NewRequest(http.MethodGet, "/", nil), a.db, actor.ID)
	if err != nil {
		t.Fatal(err)
	}
	save := func(body string) *httptest.ResponseRecorder {
		t.Helper()
		r := httptest.NewRequest(http.MethodPost, endpoint, strings.NewReader(body))
		r.Header.Set("Content-Type", "application/json")
		r.AddCookie(cookie)
		w := httptest.NewRecorder()
		a.Router().ServeHTTP(w, r)
		return w
	}
	if w := save(`{"siteTitle":"Before","mailRefreshSeconds":60}`); w.Code != http.StatusOK {
		t.Fatalf("initial save status=%d", w.Code)
	}
	now := a.now()
	deadline := counts.writes + 1
	// The session remains valid through authorization. The configuration
	// upsert then crosses its deadline before the transaction can commit.
	a.setNow(func() time.Time {
		if counts.writes >= deadline {
			return cookie.Expires
		}
		return now
	})
	w := save(`{"siteTitle":"After","mailRefreshSeconds":120}`)
	if counts.writes < deadline || w.Code != http.StatusUnauthorized || w.Header().Get("X-BlueMail-Session") != "expired" {
		t.Errorf("status=%d expiry header=%q writes=%d, want at least %d", w.Code, w.Header().Get("X-BlueMail-Session"), counts.writes, deadline)
	}
	values, err := a.readSettingValues(t.Context(), []string{"siteTitle", "mailRefreshSeconds"})
	if err != nil || values["siteTitle"] != "Before" || values["mailRefreshSeconds"] != "60" {
		t.Errorf("expired save changed persisted settings: %v err=%v", values, err)
	}
	if cfg := a.config(); cfg.SiteTitle != "Before" || cfg.MailRefreshSeconds != 60 {
		t.Error("expired save changed running configuration")
	}
}

func TestSettingsSaveRechecksAuthorization(t *testing.T) {
	const endpoint = "/api/admin/settings"
	for _, test := range []struct {
		name   string
		change string
		want   int
	}{
		{"logout", "DELETE FROM sessions WHERE user_id=?", http.StatusUnauthorized},
		{"demotion", "UPDATE users SET role='user' WHERE id=?", http.StatusForbidden},
		{"permission removed", "DELETE FROM user_permission_groups WHERE user_id=?", http.StatusForbidden},
	} {
		t.Run(test.name, func(t *testing.T) {
			a, admin, _ := newAdminPaginationTest(t)
			if got := admin.do(http.MethodPost, endpoint, map[string]string{"siteTitle": "Before"}, nil); got != http.StatusOK {
				t.Fatalf("initial save status=%d", got)
			}
			actor, _ := defaultAdminUserAndMailbox(t, a)
			actorID, cookie := actor.ID, admin.cookie
			if test.name == "permission removed" {
				group := createAssignableGroup(t, admin, "settings operator", []string{PermissionSettingsUpdate})
				var operator AdminUser
				const email = "settings-operator@example.test"
				const password = "SettingsTest123!"
				if got := admin.do(http.MethodPost, "/api/admin/users", map[string]any{"email": email, "displayName": "Operator", "password": password, "role": "user", "permissionGroupIds": []string{group.ID}}, &operator); got != http.StatusCreated {
					t.Fatalf("create settings operator status=%d", got)
				}
				client := &testClient{t: t, server: admin.server}
				if got := client.do(http.MethodPost, "/api/auth/login", map[string]string{"email": email, "password": password}, nil); got != http.StatusOK {
					t.Fatalf("operator login status=%d", got)
				}
				actorID, cookie = operator.ID, client.cookie
			}
			instance := interleaveBeforeTransaction(t, a, func() {
				if _, err := a.db.Exec(test.change, actorID); err != nil {
					t.Fatal(err)
				}
			})
			body := `{"siteTitle":"After"}`
			if test.name == "demotion" {
				body = `{"siteTitle":"After","openRegistration":true}`
			}
			r := httptest.NewRequest(http.MethodPost, endpoint, strings.NewReader(body))
			r.Header.Set("Content-Type", "application/json")
			r.AddCookie(cookie)
			w := httptest.NewRecorder()
			instance.Router().ServeHTTP(w, r)
			if w.Code != test.want {
				t.Fatalf("save after authorization change status=%d, want %d", w.Code, test.want)
			}
			values, err := a.readSettingValues(t.Context(), []string{"siteTitle"})
			if err != nil || values["siteTitle"] != "Before" || instance.config().SiteTitle != "Before" {
				t.Fatalf("rejected save changed the database or running configuration, err=%v", err)
			}
		})
	}
}

func TestSettingsRejectOverflowingIntervals(t *testing.T) {
	a, admin, _ := newAdminPaginationTest(t)
	const path = "/api/admin/settings"
	good := map[string]int{"maildirScanSeconds": 12, "externalImapSyncSeconds": 64, "mailRefreshSeconds": 15}
	if code := admin.do("POST", path, good, nil); code != 200 {
		t.Fatal(code)
	}
	for key := range good {
		if strconv.IntSize == 32 && key != "mailRefreshSeconds" {
			continue // all int32 seconds fit in time.Duration
		}
		if code := admin.do("POST", path, map[string]int{key: math.MaxInt}, nil); code != 400 {
			t.Errorf("%s returned %d", key, code)
		}
	}
	if err := a.loadPersistedSystemSettings(t.Context()); err != nil {
		t.Fatal(err)
	}
	var public PublicSettings
	if code := admin.do("GET", "/api/public/settings", nil, &public); code != 200 || public.MailRefreshMs != 15000 ||
		a.maildirScanInterval() != 12*time.Second || a.externalIMAPSyncInterval() != 64*time.Second {
		t.Fatalf("status=%d refresh=%d scan=%v sync=%v", code, public.MailRefreshMs, a.maildirScanInterval(), a.externalIMAPSyncInterval())
	}
	// Old installations can already have overflowing values on disk.
	if _, err := a.db.Exec("UPDATE system_settings SET value=? WHERE key IN ('mailRefreshSeconds','maildirScanSeconds','externalImapSyncSeconds')", strconv.Itoa(math.MaxInt)); err != nil {
		t.Fatal(err)
	}
	if err := a.loadPersistedSystemSettings(t.Context()); err != nil {
		t.Fatal(err)
	}
	cfg := a.config()
	if cfg.MailRefreshSeconds != 30 || strconv.IntSize == 64 && (cfg.MaildirScanSeconds != defaultMaildirScanSeconds || cfg.ExternalIMAPSyncSeconds != 300) {
		t.Error("overflowing persisted intervals were not reset to defaults")
	}
}
