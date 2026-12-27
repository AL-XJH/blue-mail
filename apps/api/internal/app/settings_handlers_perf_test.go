package app

import (
	"strings"
	"testing"
)

func BenchmarkSystemSettingsPersistence(b *testing.B) {
	a, counts := countedAdminApp(b)
	ctx := b.Context()
	cfg := *a.config()
	cfg.SiteTitle = "bench"
	if err := a.saveSystemSettings(ctx, cfg); err != nil {
		b.Fatal(err)
	}
	// Simulate opaque 4 KiB envelopes sharing the settings table.
	if _, err := a.db.Exec(`WITH RECURSIVE jobs(n) AS (VALUES(1) UNION ALL SELECT n+1 FROM jobs WHERE n<2000)
        INSERT INTO system_settings(key,value,updated_at) SELECT ?||printf('bkj_%032x',n),?,'' FROM jobs`, backupJobPrefix, strings.Repeat("x", 4096)); err != nil {
		b.Fatal(err)
	}
	b.Run("startup", func(b *testing.B) {
		*counts = adminSQLCounts{}
		for b.Loop() {
			if err := a.loadPersistedSystemSettings(ctx); err != nil {
				b.Fatal(err)
			}
			if err := a.sealPersistedSettingSecrets(ctx); err != nil {
				b.Fatal(err)
			}
		}
		b.ReportMetric(float64(counts.reads)/float64(b.N), "reads/op")
	})
	b.Run("save", func(b *testing.B) {
		*counts = adminSQLCounts{}
		for b.Loop() {
			if err := a.saveSystemSettings(ctx, cfg); err != nil {
				b.Fatal(err)
			}
		}
		b.ReportMetric(float64(counts.writes)/float64(b.N), "writes/op")
	})
}

func TestSystemSettingsBoundedPersistence(t *testing.T) {
	a, counts := countedAdminApp(t)
	a.updateConfig(func(cfg *Config) { cfg.NotificationSecretKey = "bench-notification-key" })
	ctx := t.Context()
	cfg := *a.config()
	cfg.SiteTitle = "original"
	cfg.SMTPPassword = "synthetic-smtp-password"
	cfg.OpenRegistration = true
	cfg.ExternalIMAPSyncSeconds = 251
	if _, err := a.db.Exec("INSERT INTO system_settings(key,value,updated_at) VALUES(?, 'opaque', '')", backupJobPrefix+"opaque"); err != nil {
		t.Fatal(err)
	}
	*counts = adminSQLCounts{}
	if err := a.saveSystemSettings(ctx, cfg); err != nil || counts.writes != 1 {
		t.Fatalf("save %v %+v", err, *counts)
	}
	if err := a.loadPersistedSystemSettings(ctx); err != nil {
		t.Fatal(err)
	}
	if err := a.sealPersistedSettingSecrets(ctx); err != nil {
		t.Fatal(err)
	}
	if counts.reads != 2 || counts.writes != 1 {
		t.Fatalf("unexpected startup SQL %+v", *counts)
	}
	if got := a.config(); got.SiteTitle != cfg.SiteTitle || got.SMTPPassword != cfg.SMTPPassword || !got.OpenRegistration || got.ExternalIMAPSyncSeconds != 251 {
		t.Fatal("settings changed on reload")
	}
	values, err := a.readSettingValues(ctx, persistedSystemSettingKeys)
	if err != nil || len(values) != len(persistedSystemSettingKeys) || values[backupJobPrefix+"opaque"] != "" || !strings.HasPrefix(values["smtpPassword"], "enc:v1:") {
		t.Fatal("unexpected persisted keys or unsealed secret", err)
	}
	// SQLite FAIL can leave prior rows of a multi-row statement changed unless
	// its enclosing transaction rolls back.
	if _, err := a.db.Exec("CREATE TRIGGER reject_turnstile BEFORE UPDATE ON system_settings WHEN NEW.key='turnstileSiteKey' BEGIN SELECT RAISE(FAIL,'synthetic'); END"); err != nil {
		t.Fatal(err)
	}
	cfg.SiteTitle = "changed"
	cfg.SMTPPassword = "replacement"
	if err := a.saveSystemSettings(ctx, cfg); err == nil {
		t.Fatal("expected save error")
	}
	after, err := a.readSettingValues(ctx, []string{"siteTitle", "smtpPassword", backupJobPrefix + "opaque"})
	if err != nil || after["siteTitle"] != "original" || after["smtpPassword"] != values["smtpPassword"] || after[backupJobPrefix+"opaque"] != "opaque" {
		t.Fatal("failed save changed stored values", err)
	}
}
