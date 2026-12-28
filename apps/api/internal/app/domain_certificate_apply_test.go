package app

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"blue-mail-api/internal/acmedns"
)

func TestDomainCertificateApplyStatus(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	old := tlsApplyCommand
	t.Cleanup(func() { tlsApplyCommand = old })
	tlsApplyCommand = filepath.Join(t.TempDir(), "synthetic-helper")
	req := installTestDomainCertificate(t, a)
	update := func(input domainCertificateUpdate, want string) {
		t.Helper()
		w := updateTestCertificate(a, input)
		var view domainCertificateView
		if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &view) != nil || view.ApplyStatus != want || strings.Contains(w.Body.String(), "synthetic-private") {
			t.Fatal("unexpected helper status", w.Code, view.ApplyStatus)
		}
	}
	update(req, "unavailable")
	script := func(text string) {
		t.Helper()
		if err := os.WriteFile(tlsApplyCommand, []byte("#!/bin/sh\n"+text+"\n"), 0700); err != nil {
			t.Fatal(err)
		}
	}
	script("echo synthetic-private; exit 1")
	update(req, "failed")
	script("echo synthetic-private >&2; exit 0")
	update(req, "completed_with_warnings")
	update(domainCertificateUpdate{Source: certSourceACMEDNS, Challenge: acmedns.ChallengeHTTP01, Domain: a.config().PublicHostname, ACMEEmail: "admin@example.test"}, "")
	status, err := a.issueDomainCertificate(t.Context(), false, func(context.Context, acmedns.Options) (*acmedns.Result, error) {
		return &acmedns.Result{CertificatePEM: []byte(req.CertificatePEM), PrivateKeyPEM: []byte(req.PrivateKeyPEM), AccountKeyPEM: []byte("synthetic account")}, nil
	})
	if err != nil || status != "completed_with_warnings" {
		t.Fatal("ACME renewal lost helper status", status, err)
	}
	script("echo synthetic-private; exit 0")
	update(req, "completed")
	view, err := a.domainCertificateSnapshot(t.Context())
	if err != nil || view.ApplyStatus != "" {
		t.Fatal("stale helper outcome replayed")
	}
}
