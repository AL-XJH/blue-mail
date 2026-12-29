package app

import (
	"net/http"
	"slices"
	"testing"
)

func TestLegacyDefaultSiteTitleUsesProductName(t *testing.T) {
	a := newTestApp(t)
	ts, _ := testServerClient(t, a)
	visitor := &testClient{t: t, server: ts}
	for title, want := range map[string]string{"BlueMail Email": "LapisMail", "": "LapisMail", "BlueMail Email Team": "BlueMail Email Team"} {
		t.Setenv("BLUE_MAIL_SITE_TITLE", title)
		if got := LoadConfig().SiteTitle; got != want {
			t.Fatalf("configured title %q, want %q", got, want)
		}
		if _, err := a.db.Exec("INSERT OR REPLACE INTO system_settings(key,value,updated_at) VALUES('siteTitle',?,CURRENT_TIMESTAMP)", title); err != nil {
			t.Fatal(err)
		}
		if err := a.loadPersistedSystemSettings(t.Context()); err != nil {
			t.Fatal(err)
		}
		var settings PublicSettings
		if code := visitor.do("GET", "/api/public/settings", nil, &settings); code != http.StatusOK || settings.SiteTitle != want {
			t.Fatalf("public settings status %d, title %q, want %q", code, settings.SiteTitle, want)
		}
	}
}

func TestThemeSettingsPersistence(t *testing.T) {
	a := newTestApp(t)
	ts, admin := testServerClient(t, a)
	visitor := &testClient{t: t, server: ts}
	check := func(want string, themes ...string) {
		t.Helper()
		var public PublicSettings
		var private SystemSettings
		if code := visitor.do("GET", "/api/public/settings", nil, &public); code != http.StatusOK || public.DefaultTheme != want || !slices.Equal(public.AvailableThemes, themes) {
			t.Fatalf("public %d: %q %v", code, public.DefaultTheme, public.AvailableThemes)
		}
		if code := admin.do("GET", "/api/admin/settings", nil, &private); code != http.StatusOK || private.DefaultTheme != want || !slices.Equal(private.AvailableThemes, themes) {
			t.Fatalf("admin %d: %q %v", code, private.DefaultTheme, private.AvailableThemes)
		}
	}
	check("blue", "blue", "ultramarine", "jade", "iris", "amber")
	post := func(body map[string]any, want int) {
		t.Helper()
		if code := admin.do("POST", "/api/admin/settings", body, nil); code != want {
			t.Fatalf("%v: got %d, want %d", body, code, want)
		}
	}
	for key, value := range map[string]string{"defaultTheme": "blue", "availableThemes": "jade,blue"} {
		if _, err := a.db.Exec("INSERT OR REPLACE INTO system_settings(key,value,updated_at) VALUES(?,?,CURRENT_TIMESTAMP)", key, value); err != nil {
			t.Fatal(err)
		}
	}
	if err := a.loadPersistedSystemSettings(t.Context()); err != nil {
		t.Fatal(err)
	}
	check("blue", "jade", "blue")
	post(map[string]any{"defaultTheme": "ultramarine", "availableThemes": []string{"blue", "ultramarine", "jade"}}, http.StatusOK)
	for key, want := range map[string]string{"defaultTheme": "ultramarine", "availableThemes": "blue,ultramarine,jade"} {
		var got string
		if err := a.db.QueryRow("SELECT value FROM system_settings WHERE key=?", key).Scan(&got); err != nil || got != want {
			t.Fatalf("stored %s = %q, want %q (error %v)", key, got, want, err)
		}
	}
	a.updateConfig(func(cfg *Config) { cfg.DefaultTheme = ""; cfg.AvailableThemes = "" })
	if err := a.loadPersistedSystemSettings(t.Context()); err != nil {
		t.Fatal(err)
	}
	check("ultramarine", "blue", "ultramarine", "jade")
	post(map[string]any{"defaultTheme": "jade", "availableThemes": []string{"iris", "jade"}}, http.StatusOK)
	check("jade", "iris", "jade")
	for _, invalid := range []map[string]any{
		{"defaultTheme": "blue"}, {"defaultTheme": ""}, {"availableThemes": []string{}}, {"availableThemes": []string{"iris"}},
		{"availableThemes": []string{"jade", "jade"}}, {"availableThemes": []string{"jade", "jade,blue"}},
		{"defaultTheme": "other", "availableThemes": []string{"other"}},
	} {
		post(invalid, http.StatusBadRequest)
	}
	check("jade", "iris", "jade")
	post(map[string]any{"defaultTheme": "iris"}, http.StatusOK)
	post(map[string]any{"siteTitle": "Mail", "defaultTheme": nil, "availableThemes": nil}, http.StatusOK)
	a.updateConfig(func(cfg *Config) { cfg.DefaultTheme = ""; cfg.AvailableThemes = "" })
	for range 2 {
		if err := a.loadPersistedSystemSettings(t.Context()); err != nil {
			t.Fatal(err)
		}
		check("iris", "iris", "jade")
	}
	if _, err := a.db.Exec("UPDATE system_settings SET value='retired,jade,jade' WHERE key='availableThemes'"); err != nil {
		t.Fatal(err)
	}
	if err := a.loadPersistedSystemSettings(t.Context()); err != nil {
		t.Fatal(err)
	}
	check("jade", "jade")
}

func TestThemeSettingsDefaultWhenStoredSelectionIsMissing(t *testing.T) {
	for _, tc := range []struct {
		available, want string
	}{
		{"jade,blue,ultramarine", "blue"},
		{"jade,ultramarine", "jade"},
		{"retired", "blue"},
	} {
		var cfg Config
		cfg.loadThemes(map[string]string{"availableThemes": tc.available, "defaultTheme": "retired"})
		if cfg.DefaultTheme != tc.want {
			t.Errorf("available %q: default %q, want %q", tc.available, cfg.DefaultTheme, tc.want)
		}
	}
}
