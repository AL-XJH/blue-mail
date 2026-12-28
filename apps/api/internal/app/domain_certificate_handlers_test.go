package app

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"math/big"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"blue-mail-api/internal/acmedns"
)

func updateTestCertificate(a *App, req domainCertificateUpdate) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	a.handleUpdateDomainCertificate(w, httptest.NewRequest(http.MethodPost, "/", strings.NewReader(jsonEncode(req))))
	return w
}

func TestDomainCertificateACMERequiresEncryptionKey(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	a.updateConfig(func(c *Config) { c.NotificationSecretKey = "" })
	for _, challenge := range []string{"dns-01", "http-01"} {
		req := domainCertificateUpdate{Source: certSourceACMEDNS, Challenge: challenge, DNSProvider: "cloudflare", DNSAPIToken: "test-credential", Domain: "mail.example.test", ACMEEmail: "admin@example.test"}
		if w := updateTestCertificate(a, req); w.Code != http.StatusBadRequest {
			t.Fatalf("%s: got %d", challenge, w.Code)
		}
	}
	stored, err := a.readCertificateSettings(t.Context())
	if err != nil || stored[certKeySource] != "" || stored[certKeyACMEToken] != "" {
		t.Fatal("unexpected settings persisted", err)
	}
	if err := a.saveDomainCertificateValues(t.Context(), map[string]string{certKeySource: certSourceACMEDNS}, a.now()); err != nil {
		t.Fatal(err)
	}
	if err := a.renewDomainCertificate(t.Context()); err == nil || !strings.Contains(err.Error(), "BLUE_MAIL_NOTIFICATION_SECRET_KEY") {
		t.Fatalf("renewal error: %v", err)
	}
}

func TestDomainCertificateDNSCredentialBinding(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	req := domainCertificateUpdate{Source: certSourceACMEDNS, Challenge: "dns-01", DNSProvider: "alidns", DNSAPIToken: "id:test-credential", Domain: "mail.example.test", ACMEEmail: "admin@example.test"}
	check := func(want int) {
		t.Helper()
		w := updateTestCertificate(a, req)
		if w.Code != want || strings.Contains(w.Body.String(), "test-credential") {
			t.Fatalf("%s %s: got %d, want %d or response exposed token", req.Challenge, req.DNSProvider, w.Code, want)
		}
	}
	check(http.StatusOK)
	stored, err := a.readCertificateSettings(t.Context())
	if err != nil || !strings.HasPrefix(stored[certKeyACMEToken], "enc:v1:") || a.openSettingSecret(stored[certKeyACMEToken]) != req.DNSAPIToken {
		t.Fatal("token not sealed", err)
	}
	req.DNSAPIToken = ""
	check(http.StatusOK)
	original := a.config().NotificationSecretKey
	a.updateConfig(func(c *Config) { c.NotificationSecretKey = "wrong-key" })
	check(http.StatusBadRequest)
	a.updateConfig(func(c *Config) { c.NotificationSecretKey = original })
	check(http.StatusOK)
	req.Challenge = "http-01"
	check(http.StatusOK)
	view, err := a.domainCertificateSnapshot(t.Context())
	if err != nil || view.ACME.APITokenConfigured || view.ACME.APITokenHint != "" {
		t.Fatal("HTTP challenge retained stale token", err)
	}
	// Older HTTP-01 settings could retain a token but lose its provider.
	if err := a.saveDomainCertificateValues(t.Context(), map[string]string{certKeyACMEToken: stored[certKeyACMEToken]}, a.now()); err != nil {
		t.Fatal(err)
	}
	req.Challenge = "dns-01"
	req.DNSProvider = "cloudflare"
	check(http.StatusBadRequest)
	req.DNSAPIToken = "enc:v1:invalid"
	check(http.StatusBadRequest)
	req.DNSAPIToken = "new-test-credential"
	check(http.StatusOK)
}

func TestDomainCertificateMigrateLegacySecrets(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	secrets := map[string]string{certKeyACMEAccount: "legacy account", certKeyPrivateKey: "legacy private key", certKeyACMEToken: "legacy token"}
	if err := a.saveDomainCertificateValues(t.Context(), secrets, a.now()); err != nil {
		t.Fatal(err)
	}
	if err := a.sealPersistedSettingSecrets(t.Context()); err != nil {
		t.Fatal(err)
	}
	values, err := a.readCertificateSettings(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	for key, plain := range secrets {
		if !strings.HasPrefix(values[key], "enc:v1:") || a.openSettingSecret(values[key]) != plain {
			t.Fatalf("legacy %s was not migrated", key)
		}
	}
}

func TestDomainCertificateRenewalSupersededDuringIssuance(t *testing.T) {
	for _, outcome := range []string{"success", "failure"} {
		t.Run(outcome, func(t *testing.T) {
			a := newTestApp(t)
			stopTestWorkers(a)
			req := domainCertificateUpdate{Source: certSourceACMEDNS, Challenge: "http-01", Domain: "old.example.test", ACMEEmail: "admin@example.test"}
			if w := updateTestCertificate(a, req); w.Code != http.StatusOK {
				t.Fatal(w.Code)
			}
			called := false
			issue := func(ctx context.Context, opts acmedns.Options) (*acmedns.Result, error) {
				called = true
				if opts.Domain != req.Domain {
					t.Fatal(opts.Domain)
				}
				req.Domain = "new.example.test"
				if w := updateTestCertificate(a, req); w.Code != http.StatusOK {
					t.Fatal(w.Code)
				}
				if outcome == "failure" {
					return nil, errors.New("stale error")
				}
				return &acmedns.Result{CertificatePEM: []byte("old chain"), PrivateKeyPEM: []byte("old key"), AccountKeyPEM: []byte("old account")}, nil
			}
			if err := a.issueDomainCertificate(t.Context(), true, issue); err != nil || called {
				t.Fatal("auto-renew disabled", err)
			}
			if err := a.issueDomainCertificate(t.Context(), false, issue); err == nil || !called {
				t.Fatal("stale order accepted", err)
			}
			current, err := a.readCertificateSettings(t.Context())
			if err != nil || current[certKeyACMEDomain] != "new.example.test" || current[certKeyLastError] != "" || current[certKeyChainPEM] != "" || current[certKeyACMEAccount] != "" {
				t.Fatal("stale order changed settings", err)
			}
			for _, name := range []string{"fullchain.pem", "privkey.pem"} {
				if _, err := os.Stat(filepath.Join(a.config().DataDir, certFilesDirName, name)); !errors.Is(err, os.ErrNotExist) {
					t.Fatal("unexpected TLS file", name, err)
				}
			}
		})
	}
}

func TestDomainCertificateFileRollback(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	root := a.config().DataDir
	dir := filepath.Join(root, certFilesDirName)
	certPath, keyPath := writeTestCertificateFiles(t, a.config().PublicHostname)
	read := func(path string) string {
		t.Helper()
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		return string(data)
	}
	manual := domainCertificateUpdate{Source: certSourceManual, CertificatePEM: read(certPath), PrivateKeyPEM: read(keyPath)}
	if _, err := a.db.Exec("CREATE TRIGGER reject_tls BEFORE INSERT ON system_settings WHEN NEW.key='tlsCertificatePem' BEGIN SELECT RAISE(ABORT,'synthetic'); END"); err != nil {
		t.Fatal(err)
	}
	reject := func(req domainCertificateUpdate) {
		t.Helper()
		if w := updateTestCertificate(a, req); w.Code != http.StatusInternalServerError {
			t.Fatalf("expected failed persistence, got %d", w.Code)
		}
	}
	reject(manual)
	if entries, err := os.ReadDir(dir); err != nil || len(entries) != 0 {
		t.Fatal("first failed installation left files", entries, err)
	}
	if err := writeTLSFiles(root, "previous chain", "previous key"); err != nil {
		t.Fatal(err)
	}
	check := func() {
		t.Helper()
		if read(filepath.Join(dir, "fullchain.pem")) != "previous chain\n" || read(filepath.Join(dir, "privkey.pem")) != "previous key\n" {
			t.Fatal("previous pair was changed")
		}
		if entries, err := os.ReadDir(dir); err != nil || len(entries) != 2 {
			t.Fatal("unexpected staging files", entries, err)
		}
	}
	reject(manual)
	check()
	reject(domainCertificateUpdate{Source: certSourceNone})
	check()
	failure := errors.New("second file write failed")
	err := a.commitDomainCertificate(t.Context(), nil, a.now(), func() error {
		if err := writeFileReplace(filepath.Join(dir, "fullchain.pem"), []byte("partial"), 0644); err != nil {
			return err
		}
		return failure
	})
	if !errors.Is(err, failure) {
		t.Fatal(err)
	}
	check()
	if err := a.saveDomainCertificateValues(t.Context(), map[string]string{certKeySource: certSourceACMEDNS, certKeyACMEChallenge: "http-01"}, a.now()); err != nil {
		t.Fatal(err)
	}
	issue := func(context.Context, acmedns.Options) (*acmedns.Result, error) {
		return &acmedns.Result{CertificatePEM: []byte(manual.CertificatePEM), PrivateKeyPEM: []byte(manual.PrivateKeyPEM), AccountKeyPEM: []byte("account")}, nil
	}
	if err := a.issueDomainCertificate(t.Context(), false, issue); err == nil {
		t.Fatal("renewal unexpectedly persisted")
	}
	check()
	if _, err := a.db.Exec("DROP TRIGGER reject_tls"); err != nil {
		t.Fatal(err)
	}
	if w := updateTestCertificate(a, manual); w.Code != http.StatusOK {
		t.Fatal(w.Code)
	}
	if read(filepath.Join(dir, "fullchain.pem")) != manual.CertificatePEM || read(filepath.Join(dir, "privkey.pem")) != manual.PrivateKeyPEM {
		t.Fatal("retry did not install certificate")
	}
	if info, err := os.Stat(filepath.Join(dir, "privkey.pem")); err != nil || info.Mode().Perm() != 0600 {
		t.Fatal("wrong private key mode", err)
	}
}

func TestDomainCertificateAutomaticRenewalChecksConfiguredDomain(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	now := a.now().UTC()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	const original = "old.example.test"
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(1), DNSNames: []string{original}, NotBefore: now.Add(-time.Hour), NotAfter: now.Add(90 * 24 * time.Hour)}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	chain := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	if err := a.saveDomainCertificateValues(t.Context(), map[string]string{certKeyChainPEM: string(chain)}, now); err != nil {
		t.Fatal(err)
	}
	enabled := true
	req := domainCertificateUpdate{Source: certSourceACMEDNS, Domain: original, ACMEEmail: "admin@example.test", Challenge: "http-01", AutoRenew: &enabled}
	for _, domain := range []string{original, "new.example.test"} {
		req.Domain = domain
		if w := updateTestCertificate(a, req); w.Code != 200 {
			t.Fatal(w.Code)
		}
		called := ""
		err := a.issueDomainCertificate(t.Context(), true, func(_ context.Context, opts acmedns.Options) (*acmedns.Result, error) {
			called = opts.Domain
			return nil, errors.New("test issuer stopped")
		})
		if domain == original && (called != "" || err != nil) {
			t.Fatalf("valid certificate unexpectedly renewed: %v", err)
		}
		if domain != original && (called != domain || err == nil) {
			t.Fatalf("old certificate suppressed order for %s: called=%q err=%v", domain, called, err)
		}
	}
}
