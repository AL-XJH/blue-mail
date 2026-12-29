package app

import (
	"errors"
	"slices"
	"strings"
)

// Only IDs from this list cross the wire. CSS values live in the web client.
const ultramarineTheme = "ultramarine"

var builtInThemes = []string{ultramarineTheme, "jade", "iris", "amber"}

func canonicalThemeID(id string) string {
	if id == "blue" {
		return ultramarineTheme
	}
	return id
}

// Keep the original storage ID so older builds still read the same selection.
func persistedThemeIDs(value string) string {
	ids := strings.Split(value, ",")
	for i, id := range ids {
		if id == ultramarineTheme {
			ids[i] = "blue"
		}
	}
	return strings.Join(ids, ",")
}

func validThemes(themes []string) []string {
	var result []string
	for _, id := range themes {
		id = canonicalThemeID(id)
		if slices.Contains(builtInThemes, id) && !slices.Contains(result, id) {
			result = append(result, id)
		}
	}
	return result
}

// Older databases have neither key. Keep any recognized subset on downgrade.
func (cfg *Config) loadThemes(values map[string]string) {
	themes := validThemes(strings.Split(values["availableThemes"], ","))
	if len(themes) == 0 {
		themes = builtInThemes
	}
	cfg.AvailableThemes = strings.Join(themes, ",")
	cfg.DefaultTheme = canonicalThemeID(values["defaultTheme"])
	if !slices.Contains(themes, cfg.DefaultTheme) {
		cfg.DefaultTheme = themes[0]
	}
}

func (cfg *Config) updateThemes(req systemSettingsUpdate) error {
	themes := strings.Split(cfg.AvailableThemes, ",")
	if req.has("availableThemes") {
		themes = validThemes(req.AvailableThemes)
		if len(themes) == 0 || len(themes) != len(req.AvailableThemes) {
			return errors.New("请至少启用一种主题，且不能包含重复或未知的主题")
		}
	}
	if req.has("defaultTheme") {
		cfg.DefaultTheme = canonicalThemeID(req.DefaultTheme)
	}
	if !slices.Contains(themes, cfg.DefaultTheme) {
		return errors.New("默认主题必须在可用主题列表中")
	}
	cfg.AvailableThemes = strings.Join(themes, ",")
	return nil
}
