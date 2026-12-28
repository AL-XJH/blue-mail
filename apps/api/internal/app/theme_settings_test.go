package app

import (
	"net/http"
	"slices"
	"testing"
)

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
	check("blue", "blue", "jade", "iris", "amber")
	post := func(body map[string]any, want int) {
		t.Helper()
		if code := admin.do("POST", "/api/admin/settings", body, nil); code != want {
			t.Fatalf("%v: got %d, want %d", body, code, want)
		}
	}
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
