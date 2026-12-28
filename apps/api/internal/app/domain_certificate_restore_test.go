package app

import (
	"crypto/tls"
	"errors"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const restoreCertificateRoute = "/api/admin/domain-certificate/restore-files"

func TestDomainCertificateRestoreFiles(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	originalHelper := tlsApplyCommand
	t.Cleanup(func() { tlsApplyCommand = originalHelper })
	tlsApplyCommand = filepath.Join(t.TempDir(), "absent")
	admin := backupLoggedInAdmin(t, a)
	req := installTestDomainCertificate(t, a)
	dir := filepath.Join(a.config().DataDir, certFilesDirName)
	if err := os.RemoveAll(dir); err != nil {
		t.Fatal(err)
	}
	var view domainCertificateView
	if code := admin.do(http.MethodGet, "/api/admin/domain-certificate", nil, &view); code != 200 || view.Certificate == nil || view.ManagedFileState != "missing" {
		t.Fatal("missing files not reported", code)
	}
	before, err := a.readCertificateSettings(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	fp := view.Certificate.FingerprintSHA256
	params := map[string]any{"expectedFingerprintSHA256": strings.ToUpper(fp), "confirm": true}
	check := func(n int, status string) {
		t.Helper()
		var result map[string]any
		if code := admin.do("POST", restoreCertificateRoute, params, &result); code != 200 || len(result) != 4 || result["filesRestored"] != float64(n) || result["applyStatus"] != status || result["servicesVerified"] != false || result["fingerprintSHA256"] != fp {
			t.Fatal("unexpected recovery result", code, result["applyStatus"], result["filesRestored"])
		}
		entries, err := os.ReadDir(dir)
		if err != nil || len(entries) != 2 {
			t.Fatal("incomplete pair or leftover staging files", err)
		}
		for name, want := range map[string]string{"fullchain.pem": req.CertificatePEM, "privkey.pem": req.PrivateKeyPEM} {
			data, err := os.ReadFile(filepath.Join(dir, name))
			if err != nil || string(data) != want {
				t.Fatal("restored content mismatch", name)
			}
		}
		if _, err := tls.LoadX509KeyPair(filepath.Join(dir, "fullchain.pem"), filepath.Join(dir, "privkey.pem")); err != nil {
			t.Fatal("TLS pair unusable")
		}
		if info, err := os.Stat(filepath.Join(dir, "privkey.pem")); err != nil || info.Mode().Perm() != 0600 {
			t.Fatal("incorrect key permissions")
		}
		if current, err := a.readCertificateSettings(t.Context()); err != nil || !maps.Equal(before, current) {
			t.Fatal("recovery modified stored settings")
		}
	}
	check(2, "unavailable")
	helper := func(command string) string {
		t.Helper()
		path, err := exec.LookPath(command)
		if err != nil {
			t.Skip("requires POSIX helper commands")
		}
		return path
	}
	chainPath, keyPath := filepath.Join(dir, "fullchain.pem"), filepath.Join(dir, "privkey.pem")
	chain, err := os.Stat(chainPath)
	if err != nil {
		t.Fatal(err)
	}
	tlsApplyCommand = helper("false")
	check(0, "failed")
	if err := os.Remove(keyPath); err != nil {
		t.Fatal(err)
	}
	tlsApplyCommand = helper("true")
	check(1, "completed")
	if after, err := os.Stat(chainPath); err != nil || !os.SameFile(chain, after) {
		t.Fatal("existing chain replaced")
	}
	if err := os.Remove(chainPath); err != nil {
		t.Fatal(err)
	}
	check(1, "completed")
	if err := a.saveDomainCertificateValues(t.Context(), testCertificateSettings(), a.now()); err != nil {
		t.Fatal(err)
	}
	before, err = a.readCertificateSettings(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if err := removeTLSFiles(a.config().DataDir); err != nil {
		t.Fatal(err)
	}
	check(2, "completed")
}

func TestDomainCertificateRestoreFilesGuards(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	admin := backupLoggedInAdmin(t, a)
	req := installTestDomainCertificate(t, a)
	cfg := *a.config()
	dir := filepath.Join(cfg.DataDir, certFilesDirName)
	if err := removeTLSFiles(cfg.DataDir); err != nil {
		t.Fatal(err)
	}
	view, err := a.domainCertificateSnapshot(t.Context())
	if err != nil || view.Certificate == nil {
		t.Fatal("missing saved certificate")
	}
	params := map[string]any{"confirm": true, "expectedFingerprintSHA256": view.Certificate.FingerprintSHA256}
	reject := func(client *testClient, body map[string]any, want int) {
		t.Helper()
		var result map[string]any
		got := client.do("POST", restoreCertificateRoute, body, &result)
		if got != want {
			t.Fatalf("got %d, want %d", got, want)
		}
		for _, value := range []string{cfg.DataDir, "BEGIN ", "enc:v1:", cfg.NotificationSecretKey} {
			if strings.Contains(jsonEncode(result), value) {
				t.Fatal("private recovery detail returned")
			}
		}
		if _, err := os.Lstat(filepath.Join(dir, "fullchain.pem")); !os.IsNotExist(err) {
			t.Fatal("rejected recovery published a certificate")
		}
	}
	reject(&testClient{t: t, server: admin.server}, params, 401)
	reject(&testClient{t: t, server: admin.server, bearer: createTestAPIToken(t, admin, "certificate recovery test")}, params, 401)
	group := createAssignableGroup(t, admin, "certificate operator", []string{PermissionSettingsView, PermissionSettingsUpdate})
	var operator AdminUser
	password := "SyntheticOperator123!"
	if code := admin.do("POST", "/api/admin/users", map[string]any{"email": "cert-operator@example.test", "displayName": "Synthetic operator", "role": "user", "password": password, "permissionGroupIds": []string{group.ID}}, &operator); code != 201 {
		t.Fatal(code)
	}
	ops := &testClient{t: t, server: admin.server}
	if code := ops.do("POST", "/api/auth/login", map[string]string{"email": operator.Email, "password": password}, nil); code != 200 {
		t.Fatal(code)
	}
	reject(ops, params, 403)
	for field, value := range map[string]any{"confirm": false, "path": "ignored", "expectedFingerprintSHA256": "bad"} {
		body := maps.Clone(params)
		body[field] = value
		reject(admin, body, 400)
	}
	reject(admin, map[string]any{"confirm": true, "expectedFingerprintSHA256": strings.Repeat("0", 64)}, 409)
	a.updateConfig(func(c *Config) { c.NotificationSecretKey = "wrong-fixture" })
	reject(admin, params, 503)
	a.updateConfig(func(c *Config) {
		c.NotificationSecretKey = cfg.NotificationSecretKey
		c.PublicHostname = "other.example.test"
	})
	reject(admin, params, 409)
	a.updateConfig(func(c *Config) { c.PublicHostname = cfg.PublicHostname })
	// Advance the certificate clock without invalidating the login session.
	a.setNow(func() time.Time { return view.Certificate.NotAfter.Add(time.Second) })
	w := httptest.NewRecorder()
	a.handleRestoreDomainCertificateFiles(w, httptest.NewRequest("POST", restoreCertificateRoute, strings.NewReader(jsonEncode(params))))
	if w.Code != 409 {
		t.Fatal("expired certificate accepted", w.Code)
	}
	a.setNow(time.Now)
	keyPath := filepath.Join(dir, "privkey.pem")
	for _, tc := range []struct {
		data string
		mode os.FileMode
	}{{strings.Repeat("x", len(req.PrivateKeyPEM)), 0600}, {req.PrivateKeyPEM, 0644}} {
		if err := os.WriteFile(keyPath, []byte(tc.data), 0600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(keyPath, tc.mode); err != nil {
			t.Fatal(err)
		}
		reject(admin, params, 409)
		if got, err := os.ReadFile(keyPath); err != nil || string(got) != tc.data {
			t.Fatal("conflicting key replaced")
		}
		if err := os.Remove(keyPath); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink("missing", keyPath); err != nil {
		t.Fatal(err)
	}
	reject(admin, params, 409)
	if err := os.Remove(keyPath); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(dir); err != nil {
		t.Fatal("staging files left behind", err)
	}
	outside := t.TempDir()
	if err := os.Symlink(outside, dir); err != nil {
		t.Fatal(err)
	}
	reject(admin, params, 409)
	if items, err := os.ReadDir(outside); err != nil || len(items) != 0 {
		t.Fatal("followed directory symlink")
	}
}

func TestDomainCertificateRestoreRollbackSecondLinkConflict(t *testing.T) {
	dir, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer dir.Close()
	files := []managedTLSFile{
		{name: "fullchain.pem", staged: ".new-chain", contents: []byte("new public chain"), mode: 0644},
		{name: "privkey.pem", staged: ".new-key", contents: []byte("synthetic key"), mode: 0600},
	}
	for _, f := range files {
		if err := dir.WriteFile(f.staged, f.contents, f.mode); err != nil {
			t.Fatal(err)
		}
	}
	// An independent writer created the key after preparation.
	if err := dir.WriteFile("privkey.pem", []byte("independent content"), 0600); err != nil {
		t.Fatal(err)
	}
	if n, err := publishManagedTLSFiles(dir, files); n != 0 || !errors.Is(err, os.ErrExist) {
		t.Fatal("second publication did not conflict", n, err)
	}
	if _, err := dir.Lstat("fullchain.pem"); !os.IsNotExist(err) {
		t.Fatal("partial chain remained")
	}
	if data, err := dir.ReadFile("privkey.pem"); err != nil || string(data) != "independent content" {
		t.Fatal("concurrent file changed")
	}
	if err := dir.Remove("privkey.pem"); err != nil {
		t.Fatal(err)
	}
	if n, err := publishManagedTLSFiles(dir, files); n != 2 || err != nil {
		t.Fatal("retry failed", n, err)
	}
}

func removeTLSFiles(dataDir string) error {
	dir, err := openManagedTLSDir(dataDir, false)
	if err != nil {
		return err
	}
	defer dir.Close()
	return removeManagedTLSPair(dir)
}
