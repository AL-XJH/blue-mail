package app

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func installTestDomainCertificate(t *testing.T, a *App) domainCertificateUpdate {
	t.Helper()
	chainPath, keyPath := writeTestCertificateFiles(t, a.config().PublicHostname)
	read := func(path string) string {
		t.Helper()
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		return string(data)
	}
	req := domainCertificateUpdate{Source: certSourceManual, CertificatePEM: read(chainPath), PrivateKeyPEM: read(keyPath)}
	if w := updateTestCertificate(a, req); w.Code != http.StatusOK {
		t.Fatal(w.Code)
	}
	return req
}

func TestDomainCertificateStatusAfterRecovery(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	view := func(state string) domainCertificateView {
		t.Helper()
		w := httptest.NewRecorder()
		a.handleGetDomainCertificate(w, httptest.NewRequest(http.MethodGet, "/", nil))
		var v domainCertificateView
		if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &v) != nil || v.ManagedFileState != state {
			t.Fatal("unexpected file state", w.Code, v.ManagedFileState)
		}
		for _, s := range []string{"PRIVATE KEY", "BEGIN CERTIFICATE", "enc:v1:", a.config().DataDir} {
			if strings.Contains(w.Body.String(), s) {
				t.Fatal("private material in status")
			}
		}
		return v
	}
	if v := view("missing"); v.Certificate != nil || v.ACME.RenewalDue {
		t.Fatal("fresh install shows certificate")
	}
	req := installTestDomainCertificate(t, a)
	leaf, err := parseLeafCertificate(req.CertificatePEM)
	if err != nil {
		t.Fatal(err)
	}
	digest := sha256.Sum256(leaf.Raw)
	v := view("present")
	cert := v.Certificate
	if cert == nil || cert.FingerprintSHA256 != hex.EncodeToString(digest[:]) || !cert.NotBefore.Equal(leaf.NotBefore) || cert.Issuer != leaf.Issuer.CommonName || cert.MatchesPublicHostname == nil || !*cert.MatchesPublicHostname || cert.TimeStatus != "expiring" || v.ACME.RenewalDue {
		t.Fatal("incorrect saved certificate diagnostics")
	}
	dir := filepath.Join(a.config().DataDir, certFilesDirName)
	key := filepath.Join(dir, "privkey.pem")
	if err := os.Remove(key); err != nil {
		t.Fatal(err)
	}
	a.updateConfig(func(c *Config) { c.PublicHostname = "other.example.test" })
	v = view("partial")
	if v.Certificate.MatchesPublicHostname == nil || *v.Certificate.MatchesPublicHostname {
		t.Fatal("changed hostname treated as covered")
	}
	if err := os.Symlink("missing", key); err != nil {
		t.Fatal(err)
	}
	view("unavailable")
	if err := removeTLSFiles(a.config().DataDir); err != nil {
		t.Fatal(err)
	}
	if err := a.saveDomainCertificateValues(t.Context(), testCertificateSettings(), a.now()); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		now    time.Time
		status string
	}{
		{leaf.NotBefore.Add(-time.Second), "not_yet_valid"}, {leaf.NotAfter, "expiring"}, {leaf.NotAfter.Add(time.Second), "expired"},
	} {
		a.setNow(func() time.Time { return tc.now })
		v = view("missing")
		if v.Certificate.TimeStatus != tc.status || !v.ACME.RenewalDue {
			t.Fatal("incorrect renewal or time status", tc.status)
		}
	}
}
