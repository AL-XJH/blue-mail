package app

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"maps"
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
	if _, err := a.renewDomainCertificate(t.Context()); err == nil || !strings.Contains(err.Error(), "BLUE_MAIL_NOTIFICATION_SECRET_KEY") {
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
			if _, err := a.issueDomainCertificate(t.Context(), true, issue); err != nil || called {
				t.Fatal("auto-renew disabled", err)
			}
			if _, err := a.issueDomainCertificate(t.Context(), false, issue); err == nil || !called {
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
	if _, err := os.Lstat(dir); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("failed settings write should precede TLS directory creation", err)
	}
	managed, err := openManagedTLSDir(root, true)
	if err != nil {
		t.Fatal(err)
	}
	defer managed.Close()
	if err := writeManagedTLSPair(managed, "previous chain", "previous key"); err != nil {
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
	err = a.commitDomainCertificate(t.Context(), nil, nil, a.now(), func(managed *os.Root) error {
		if err := writeFileReplace(managed, "fullchain.pem", []byte("partial"), 0644); err != nil {
			return err
		}
		return failure
	})
	if !errors.Is(err, failure) {
		t.Fatal(err)
	}
	check()
	if err := a.saveDomainCertificateValues(t.Context(), map[string]string{certKeySource: certSourceACMEDNS, certKeyACMEChallenge: "http-01", certKeyACMEDomain: a.config().PublicHostname}, a.now()); err != nil {
		t.Fatal(err)
	}
	issue := func(context.Context, acmedns.Options) (*acmedns.Result, error) {
		return &acmedns.Result{CertificatePEM: []byte(manual.CertificatePEM), PrivateKeyPEM: []byte(manual.PrivateKeyPEM), AccountKeyPEM: []byte("account")}, nil
	}
	if _, err := a.issueDomainCertificate(t.Context(), false, issue); err == nil {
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
		_, err := a.issueDomainCertificate(t.Context(), true, func(_ context.Context, opts acmedns.Options) (*acmedns.Result, error) {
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

func testCertificateSettings() map[string]string {
	return map[string]string{certKeySource: certSourceACMEDNS, certKeyACMEChallenge: "http-01", certKeyACMEDomain: "mail.example.test", certKeyACMEEmail: "admin@example.test", certKeyACMEProvider: "", certKeyAutoRenew: "true", certKeyLastError: ""}
}

func BenchmarkDomainCertificateSettings(b *testing.B) {
	a, counts := countedAdminApp(b)
	values := testCertificateSettings()
	*counts = adminSQLCounts{}
	for b.Loop() {
		if err := a.saveDomainCertificateValues(b.Context(), values, a.now()); err != nil {
			b.Fatal(err)
		}
	}
	b.ReportMetric(float64(counts.writes)/float64(b.N), "writes/op")
}

func TestDomainCertificateSettingsSingleWrite(t *testing.T) {
	a, counts := countedAdminApp(t)
	values := testCertificateSettings()
	stamp := a.now().UTC()
	for _, domain := range []string{"mail.example.test", "other.example.test"} {
		values[certKeyACMEDomain] = domain
		*counts = adminSQLCounts{}
		if err := a.saveDomainCertificateValues(t.Context(), values, stamp); err != nil || counts.writes != 1 || counts.reads != 0 {
			t.Fatal(err, counts)
		}
		stored, err := a.readCertificateSettings(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		for key, want := range values {
			if got, ok := stored[key]; !ok || got != want {
				t.Fatal("incorrect setting", key)
			}
		}
	}
	if _, err := a.db.Exec("CREATE TRIGGER reject_source BEFORE UPDATE ON system_settings WHEN NEW.key='tlsCertificateSource' BEGIN SELECT RAISE(FAIL,'synthetic'); END"); err != nil {
		t.Fatal(err)
	}
	values[certKeyACMEDomain] = "rejected.example.test"
	if err := a.saveDomainCertificateValues(t.Context(), values, stamp); err == nil {
		t.Fatal("expected failure")
	}
	if stored, err := a.readCertificateSettings(t.Context()); err != nil || stored[certKeyACMEDomain] != "other.example.test" {
		t.Fatal("partial update", err)
	}
}

func TestDomainCertificateInstallationValidatesPairAndStoresOnlyCertificates(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	ctx := t.Context()
	now := a.now().UTC().Truncate(time.Second)
	host := a.config().PublicHostname
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	keyDER, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	keyPEM := string(pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER}))
	issueChain := func(start time.Time) string {
		tmpl := &x509.Certificate{SerialNumber: big.NewInt(1), DNSNames: []string{host}, NotBefore: start, NotAfter: start.Add(24 * time.Hour)}
		der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
		if err != nil {
			t.Fatal(err)
		}
		return string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}))
	}
	valid, future := issueChain(now), issueChain(now.Add(time.Hour))
	req := domainCertificateUpdate{Source: certSourceManual, CertificatePEM: valid + keyPEM, PrivateKeyPEM: keyPEM}
	if w := updateTestCertificate(a, req); w.Code != http.StatusOK {
		t.Fatal(w.Code)
	}
	checkOriginal := func() {
		t.Helper()
		stored, err := a.readCertificateSettings(ctx)
		if err != nil || stored[certKeyChainPEM] != strings.TrimSpace(valid) || a.openSettingSecret(stored[certKeyPrivateKey]) != strings.TrimSpace(keyPEM) {
			t.Error("stored certificate pair changed or contains extra PEM data")
		}
		data, err := os.ReadFile(filepath.Join(a.config().DataDir, certFilesDirName, "fullchain.pem"))
		if err != nil || string(data) != valid {
			t.Error("installed certificate chain changed or contains extra PEM data")
		}
	}
	checkOriginal()
	req.CertificatePEM = future
	if w := updateTestCertificate(a, req); w.Code != http.StatusBadRequest {
		t.Errorf("future manual certificate returned %d", w.Code)
	}
	checkOriginal()
	if err := a.saveDomainCertificateValues(ctx, map[string]string{certKeySource: certSourceACMEDNS, certKeyACMEChallenge: "http-01", certKeyACMEDomain: host}, now); err != nil {
		t.Fatal(err)
	}
	for _, pair := range [][2]string{{future, keyPEM}, {valid, "invalid"}} {
		_, err := a.issueDomainCertificate(ctx, false, func(context.Context, acmedns.Options) (*acmedns.Result, error) {
			return &acmedns.Result{CertificatePEM: []byte(pair[0]), PrivateKeyPEM: []byte(pair[1])}, nil
		})
		if err == nil {
			t.Error("unusable ACME pair installed")
		}
		checkOriginal()
	}
}

func TestDomainCertificateUpdatesRequireManagedDirectory(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	manual := installTestDomainCertificate(t, a)
	root := a.config().DataDir
	dir := filepath.Join(root, certFilesDirName)
	original := filepath.Join(root, "previous")
	if err := os.Rename(dir, original); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(original, dir); err != nil {
		t.Fatal(err)
	}
	check := func() {
		t.Helper()
		before, err := a.readCertificateSettings(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		key, err := os.Stat(filepath.Join(original, "privkey.pem"))
		if err != nil {
			t.Fatal(err)
		}
		for _, req := range []domainCertificateUpdate{manual, {Source: certSourceNone}} {
			if w := updateTestCertificate(a, req); w.Code != http.StatusInternalServerError {
				t.Errorf("accepted %s update in unmanaged directory, status %d", req.Source, w.Code)
			}
			if after, err := os.Stat(filepath.Join(original, "privkey.pem")); err != nil || !os.SameFile(key, after) {
				t.Fatal("changed original key")
			}
			if after, err := a.readCertificateSettings(t.Context()); err != nil || !maps.Equal(before, after) {
				t.Fatal("changed saved settings")
			}
		}
		if managedTLSFileState(root) != "unavailable" {
			t.Fatal("unmanaged directory shown as usable")
		}
	}
	check()
	if err := os.Remove(dir); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(original, dir); err != nil {
		t.Fatal(err)
	}
	original = dir
	if err := os.Chmod(dir, 0770); err != nil {
		t.Fatal(err)
	}
	check()
}

func TestDomainCertificateRechecksSettingsAtCommit(t *testing.T) {
	for _, scenario := range []string{"first-save", "renew", "record-error", "restore"} {
		t.Run(scenario, func(t *testing.T) {
			a := newTestApp(t)
			stopTestWorkers(a)
			ctx := t.Context()
			var prior domainCertificateUpdate
			var fingerprint string
			if scenario != "first-save" {
				prior = installTestDomainCertificate(t, a)
				if scenario == "restore" {
					snapshot, err := a.domainCertificateSnapshot(ctx)
					if err != nil || snapshot.Certificate == nil {
						t.Fatal("snapshot", err)
					}
					fingerprint = snapshot.Certificate.FingerprintSHA256
					if err := removeTLSFiles(a.config().DataDir); err != nil {
						t.Fatal(err)
					}
				} else {
					req := domainCertificateUpdate{Source: certSourceACMEDNS, Challenge: "http-01", Domain: a.config().PublicHostname, ACMEEmail: "admin@example.test"}
					if w := updateTestCertificate(a, req); w.Code != http.StatusOK {
						t.Fatal(w.Code)
					}
				}
			}
			var winner map[string]string
			var installed domainCertificateUpdate
			stale := interleaveBeforeTransaction(t, a, func() {
				if scenario == "restore" {
					if w := updateTestCertificate(a, domainCertificateUpdate{Source: certSourceNone}); w.Code != http.StatusOK {
						t.Fatal(w.Code)
					}
				} else {
					installed = installTestDomainCertificate(t, a)
				}
				var err error
				winner, err = a.readCertificateSettings(ctx)
				if err != nil {
					t.Fatal(err)
				}
			})
			switch scenario {
			case "first-save":
				w := updateTestCertificate(stale, domainCertificateUpdate{Source: certSourceNone})
				if w.Code != http.StatusConflict {
					t.Errorf("stale first save returned %d", w.Code)
				}
			case "restore":
				body := jsonEncode(map[string]any{"expectedFingerprintSHA256": fingerprint, "confirm": true})
				w := httptest.NewRecorder()
				stale.handleRestoreDomainCertificateFiles(w, httptest.NewRequest(http.MethodPost, restoreCertificateRoute, strings.NewReader(body)))
				if w.Code != http.StatusConflict {
					t.Errorf("stale restore returned %d", w.Code)
				}
			default:
				_, err := stale.issueDomainCertificate(ctx, false, func(context.Context, acmedns.Options) (*acmedns.Result, error) {
					if scenario == "record-error" {
						return nil, errors.New("obsolete issuance failure")
					}
					return &acmedns.Result{CertificatePEM: []byte(prior.CertificatePEM), PrivateKeyPEM: []byte(prior.PrivateKeyPEM), AccountKeyPEM: []byte("synthetic")}, nil
				})
				if err == nil {
					t.Error("stale renewal succeeded")
				}
			}
			current, err := a.readCertificateSettings(ctx)
			if err != nil || winner == nil || !maps.Equal(current, winner) {
				t.Fatal("concurrent certificate settings were lost", err)
			}
			if scenario == "restore" {
				if managedTLSFileState(a.config().DataDir) != "missing" {
					t.Fatal("removed certificate resurrected")
				}
				return
			}
			for name, want := range map[string]string{"fullchain.pem": installed.CertificatePEM, "privkey.pem": installed.PrivateKeyPEM} {
				data, err := os.ReadFile(filepath.Join(a.config().DataDir, certFilesDirName, name))
				if err != nil || string(data) != want {
					t.Fatal("concurrent TLS publication was replaced", name, err)
				}
			}
		})
	}
}

func TestDomainCertificateWildcardRequiresDNSChallenge(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	req := domainCertificateUpdate{Source: certSourceACMEDNS, Domain: "*.Example.Test.", ACMEEmail: "admin@example.test", Challenge: acmedns.ChallengeDNS01, DNSProvider: "cloudflare", DNSAPIToken: "test-credential"}
	if w := updateTestCertificate(a, req); w.Code != http.StatusOK {
		t.Fatalf("DNS wildcard returned %d", w.Code)
	}
	req.Challenge = acmedns.ChallengeHTTP01
	req.Domain = "" // Reused settings must be checked when changing challenge.
	if w := updateTestCertificate(a, req); w.Code != http.StatusBadRequest {
		t.Fatalf("HTTP wildcard returned %d", w.Code)
	}
	req.Challenge = acmedns.ChallengeDNS01
	for _, invalid := range []string{"test.*.example.test", "*.*.example.test", "*.127.0.0.1", "*.example..test"} {
		req.Domain = invalid
		if w := updateTestCertificate(a, req); w.Code != http.StatusBadRequest {
			t.Errorf("malformed name %q returned %d", invalid, w.Code)
		}
	}
	stored, err := a.readCertificateSettings(t.Context())
	if err != nil || stored[certKeyACMEDomain] != "*.example.test" || stored[certKeyACMEChallenge] != acmedns.ChallengeDNS01 {
		t.Fatal("invalid update changed stored challenge", err)
	}
}

func TestDomainCertificateConflictsWithConcurrentTransportChange(t *testing.T) {
	for _, scenario := range []string{"hostname-before-restore", "hostname-during-restore", "access-during-edit", "unrelated"} {
		t.Run(scenario, func(t *testing.T) {
			a := newTestApp(t)
			stopTestWorkers(a)
			ctx := t.Context()
			installTestDomainCertificate(t, a)
			view, err := a.domainCertificateSnapshot(ctx)
			if err != nil || view.Certificate == nil {
				t.Fatal("missing saved certificate", err)
			}
			if err := removeTLSFiles(a.config().DataDir); err != nil {
				t.Fatal(err)
			}
			// Another instance writes the general settings without editing
			// the certificate rows that are already guarded at publication.
			winner := *a.config()
			switch scenario {
			case "unrelated":
				winner.SiteTitle = "updated title"
			case "access-during-edit":
				winner.PublicBaseURL = "https://winner.example.test"
				winner.AllowInsecureHTTP = false
			default:
				winner.PublicHostname = "winner.example.test"
			}
			save := func() {
				if err := a.saveSystemSettings(ctx, winner); err != nil {
					t.Fatal(err)
				}
			}
			var stale *App
			if scenario == "hostname-before-restore" {
				stale = cloneTestApp(a)
				save()
			} else {
				stale = interleaveBeforeTransaction(t, a, save)
			}
			w := httptest.NewRecorder()
			if scenario == "access-during-edit" {
				r := adminMutationRequest(&User{Role: "admin"}, "/", jsonEncode(domainCertificateUpdate{Source: certSourceNone, PublicHostname: "edited.example.test"}))
				stale.handleUpdateDomainCertificate(w, r)
			} else {
				body := jsonEncode(map[string]any{"expectedFingerprintSHA256": view.Certificate.FingerprintSHA256, "confirm": true})
				stale.handleRestoreDomainCertificateFiles(w, httptest.NewRequest(http.MethodPost, restoreCertificateRoute, strings.NewReader(body)))
			}
			if scenario == "unrelated" {
				if w.Code != http.StatusOK || managedTLSFileState(a.config().DataDir) != "present" {
					t.Fatal("unrelated settings blocked restoration", w.Code)
				}
				return
			}
			if w.Code != http.StatusConflict || managedTLSFileState(a.config().DataDir) != "missing" {
				t.Errorf("stale publication returned %d", w.Code)
			}
			if err := a.loadPersistedSystemSettings(ctx); err != nil {
				t.Fatal(err)
			}
			cfg := a.config()
			if cfg.PublicHostname != winner.PublicHostname || cfg.PublicBaseURL != winner.PublicBaseURL || cfg.AllowInsecureHTTP != winner.AllowInsecureHTTP {
				t.Fatal("concurrent transport change was lost")
			}
			stored, err := a.readCertificateSettings(ctx)
			if err != nil || stored[certKeySource] != certSourceManual {
				t.Fatal("saved certificate was removed", err)
			}
		})
	}
}
