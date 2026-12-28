package app

import (
	"slices"
	"testing"
)

func TestAdminAuditSettingChangesAndSecretClears(t *testing.T) {
	a, admin, _ := newAdminPaginationTest(t)
	const path = "/api/admin/settings"
	// The first save can also normalize defaults on a fresh installation.
	auditRequest(t, admin, "POST", path, map[string]string{"siteTitle": "initial"}, 200)
	auditRequest(t, admin, "POST", path, map[string]any{
		"siteTitle": "private branding", "smtpPassword": "private relay password", "summaryAiKey": "private AI credential",
		"untrusted-key-name": "ignored input", "sessionTtlHours": nil,
	}, 200)
	changes := readAuditPage(t, admin, "action=settings.update")
	if len(changes.Items) != 2 || !slices.Equal(changes.Items[0].Fields, []string{"siteTitle"}) {
		t.Fatalf("settings events: %+v", changes)
	}
	auditRequest(t, admin, "POST", path, map[string]string{"smtpPassword": "", "summaryAiKey": "private AI credential"}, 200)
	auditRequest(t, admin, "POST", path, map[string]any{"clearSecrets": []string{"smtpPassword", "unknown-secret"}}, 400)
	auditRequest(t, admin, "POST", path, map[string]any{"clearSecrets": []string{"smtpPassword", "smtpPassword"}}, 200)
	sets := auditActions(t, admin, "action=settings.secret.set", "settings.secret.set")
	clears := auditActions(t, admin, "action=settings.secret.clear", "settings.secret.clear")
	if !slices.Equal(sets[0].Fields, []string{"smtpPassword", "summaryAiKey"}) || !slices.Equal(clears[0].Fields, []string{"smtpPassword"}) {
		t.Fatalf("unexpected key metadata: %+v %+v", sets, clears)
	}
	if a.config().SMTPPassword != "" || a.config().SummaryAIKey != "private AI credential" {
		t.Fatal("wrong secret state")
	}
	assertAuditOmits(t, a, "private branding", "private relay password", "private AI credential", "untrusted-key-name", "ignored input", "unknown-secret", "enc:v1:")
}

func TestAdminAuditCertificateAndBackupKeys(t *testing.T) {
	a, admin, _ := newAdminPaginationTest(t)
	a.updateConfig(func(c *Config) { c.BackupSecretKey = backupTestKey; c.PublicBaseURL = "https://mail.example.test" })
	const pass = "synthetic backup password"
	payload := map[string]string{"revision": "0", "mode": "password", "password": pass, "confirmPassword": pass}
	auditRequest(t, admin, "POST", "/api/admin/backups/encryption", payload, 200)
	auditRequest(t, admin, "POST", "/api/admin/backups/drive/client", map[string]string{
		"revision": "0", "clientId": "synthetic-db-client", "clientSecret": "synthetic-db-secret",
	}, 200)
	cert := domainCertificateUpdate{Source: certSourceACMEDNS, Challenge: "dns-01", DNSProvider: "alidns", DNSAPIToken: "id:private-credential", Domain: "mail.example.test", ACMEEmail: "private@example.test"}
	auditRequest(t, admin, "POST", "/api/admin/domain-certificate", cert, 200)
	cert.DNSAPIToken = "enc:v1:invalid"
	auditRequest(t, admin, "POST", "/api/admin/domain-certificate", cert, 400)
	auditActions(t, admin, "source=session", "certificate.update", "backup.drive_client.update", "backup.encryption.update")
	assertAuditOmits(t, a, pass, "synthetic-db-secret", "synthetic-db-client", backupTestKey, "private-credential", cert.ACMEEmail, cert.Domain)
}
