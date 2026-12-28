package app

import (
	"crypto/sha256"
	"crypto/x509"
	"encoding/hex"
	"errors"
	"os"

	"strings"
	"time"
)

// The worker and the settings page must agree even after a domain change
// leaves the previous certificate installed while a new order is pending.
func automaticCertificateRenewalDue(stored map[string]string, leaf *x509.Certificate, now time.Time) bool {
	if certificateSourceOf(stored) != certSourceACMEDNS || stored[certKeyAutoRenew] != "true" {
		return false
	}
	return leaf == nil || now.Before(leaf.NotBefore) || certificateNeedsRenewal(leaf.NotAfter, now) || leaf.VerifyHostname(stored[certKeyACMEDomain]) != nil
}

func describeDomainCertificate(leaf *x509.Certificate, hostname string, now time.Time) *domainCertificateInfo {
	digest := sha256.Sum256(leaf.Raw)
	info := &domainCertificateInfo{
		Subject:           leaf.Subject.CommonName,
		Issuer:            leaf.Issuer.CommonName,
		DNSNames:          leaf.DNSNames,
		FingerprintSHA256: hex.EncodeToString(digest[:]),
		NotBefore:         leaf.NotBefore.UTC(),
		NotAfter:          leaf.NotAfter.UTC(),
		TimeStatus:        "valid",
	}
	switch {
	case now.Before(leaf.NotBefore):
		info.TimeStatus = "not_yet_valid"
	case now.After(leaf.NotAfter):
		info.TimeStatus = "expired"
	case certificateNeedsRenewal(leaf.NotAfter, now):
		info.TimeStatus = "expiring"
	}
	if host := normalizeHostname(hostname); host != "" {
		matches := leaf.VerifyHostname(host) == nil
		info.MatchesPublicHostname = &matches
	}
	return info
}

// Report presence only. A settings read never opens a private key on disk
// and cannot establish which certificate a running service is presenting.
func managedTLSFileState(dataDir string) string {
	if strings.TrimSpace(dataDir) == "" {
		return "unavailable"
	}
	dir, err := openManagedTLSDir(dataDir, false)
	if errors.Is(err, os.ErrNotExist) {
		return "missing"
	}
	if err != nil {
		return "unavailable"
	}
	defer dir.Close()
	present := 0
	for _, name := range []string{"fullchain.pem", "privkey.pem"} {
		info, err := dir.Lstat(name)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil || !info.Mode().IsRegular() {
			return "unavailable"
		}
		present++
	}
	return [...]string{"missing", "partial", "present"}[present]
}
