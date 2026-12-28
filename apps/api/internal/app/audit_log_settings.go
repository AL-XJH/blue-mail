package app

import "net/http"

// Compare the final snapshots, including normalized defaults and clearSecrets.
// Iterate only the persistence allowlist: even unknown JSON keys may contain
// private data. No setting value (including a masked credential) is recorded.
func (a *App) auditSettingsUpdate(r *http.Request, before, after Config) {
	identity := func(s string) string { return s }
	old := systemSettingValues(before, identity)
	next := systemSettingValues(after, identity)
	var changed, saved, cleared []string
	for _, key := range persistedSystemSettingKeys {
		if old[key] == next[key] {
			continue
		}
		switch {
		case settingSecretClearers[key] == nil:
			changed = append(changed, key)
		case next[key] == "":
			cleared = append(cleared, key)
		default:
			saved = append(saved, key)
		}
	}
	var events []adminAuditEvent
	if len(changed) > 0 {
		events = append(events, adminAuditEvent{action: "settings.update", fields: changed})
	}
	if len(saved) > 0 {
		events = append(events, adminAuditEvent{action: "settings.secret.set", fields: saved})
	}
	if len(cleared) > 0 {
		events = append(events, adminAuditEvent{action: "settings.secret.clear", fields: cleared})
	}
	a.auditAdminBatch(r, events...)
}
