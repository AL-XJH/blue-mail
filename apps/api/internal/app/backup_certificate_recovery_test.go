package app

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"

	"blue-mail-api/internal/backup"
)

func TestBackupCertificateRecoveryFromEncryptedOnlineSnapshot(t *testing.T) {
	source := newTestApp(t)
	stopTestWorkers(source)
	originalHelper := tlsApplyCommand
	t.Cleanup(func() { tlsApplyCommand = originalHelper })
	tlsApplyCommand = filepath.Join(t.TempDir(), "absent")
	pair := installTestDomainCertificate(t, source)
	original, err := parseLeafCertificate(pair.CertificatePEM)
	if err != nil {
		t.Fatal(err)
	}
	cfg := *source.config()
	_, req, ciphertext := restoreJobFixture(t, source)
	stage := filepath.Join(privateBackupTestDir(t), "recovered")
	if _, err := backup.Restore(t.Context(), bytes.NewReader(ciphertext), stage, req.Identity, req.ExpectedSHA256, backup.DefaultLimits()); err != nil {
		t.Fatal(err)
	}
	snapshot := filepath.Join(stage, "snapshot", "data")
	if _, err := os.Lstat(filepath.Join(snapshot, certFilesDirName)); !os.IsNotExist(err) {
		t.Fatal("online snapshot included live TLS files")
	}
	database, err := os.ReadFile(filepath.Join(snapshot, "blue-mail.db"))
	if err != nil || bytes.Contains(database, []byte("BEGIN RSA PRIVATE KEY")) {
		t.Fatal("missing snapshot database or unsealed key")
	}
	// Start another instance from a copy. Neither the source nor the verified
	// snapshot is writable by the recovery operation under test.
	cfg.DataDir = privateBackupTestDir(t)
	cfg.DBPath = filepath.Join(cfg.DataDir, "blue-mail.db")
	cfg.MaildirRoot = t.TempDir()
	cfg.TLSCertFile = filepath.Join(cfg.DataDir, certFilesDirName, "fullchain.pem")
	cfg.TLSKeyFile = filepath.Join(cfg.DataDir, certFilesDirName, "privkey.pem")
	if err := os.WriteFile(cfg.DBPath, database, 0600); err != nil {
		t.Fatal(err)
	}
	recovered := newTestAppWithConfig(t, cfg)
	stopTestWorkers(recovered)
	admin := backupLoggedInAdmin(t, recovered)
	var view domainCertificateView
	if code := admin.do("GET", "/api/admin/domain-certificate", nil, &view); code != 200 || view.ManagedFileState != "missing" || view.Certificate == nil {
		t.Fatal("recovered database lost certificate settings", code)
	}
	body := map[string]any{"expectedFingerprintSHA256": view.Certificate.FingerprintSHA256, "confirm": true}
	var result map[string]any
	if code := admin.do("POST", restoreCertificateRoute, body, &result); code != 200 || result["filesRestored"] != float64(2) {
		t.Fatal("could not publish recovered pair", code)
	}
	serverCfg, err := LoadServerTLSConfig(cfg)
	if err != nil {
		t.Fatal(err)
	}
	pool := x509.NewCertPool()
	pool.AddCert(original)
	left, right := net.Pipe()
	defer left.Close()
	defer right.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- tls.Server(left, serverCfg).HandshakeContext(ctx) }()
	client := tls.Client(right, &tls.Config{RootCAs: pool, ServerName: cfg.PublicHostname, MinVersion: tls.VersionTLS12})
	if err := client.HandshakeContext(ctx); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	peers := client.ConnectionState().PeerCertificates
	if len(peers) == 0 || !peers[0].Equal(original) {
		t.Fatal("TLS handshake presented another certificate")
	}
}
