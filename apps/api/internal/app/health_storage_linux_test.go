package app

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"syscall"
	"testing"
)

func TestStorageProbeWriteFailure(t *testing.T) {
	const childEnv = "BLUE_MAIL_TEST_STORAGE_WRITE_FAILURE_CHILD"
	if os.Getenv(childEnv) != "1" {
		// Keep the process-wide file size limit out of the main test process.
		cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestStorageProbeWriteFailure$", "-test.v", "-test.timeout=60s")
		cmd.Env = append(os.Environ(), childEnv+"=1")
		if output, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("storage write failure subprocess: %v\n%s", err, output)
		}
		return
	}

	a, _, _ := newHealthCountingApp(t)
	cfg := *a.config()
	cfg.MaildirRoot = t.TempDir()
	a.setConfig(cfg)
	router := a.Router()
	probeDir := t.TempDir()
	assertReadiness := func(status int, storage string) {
		t.Helper()
		for _, path := range []string{"/readyz", "/healthz"} {
			res := httptest.NewRecorder()
			router.ServeHTTP(res, httptest.NewRequest(http.MethodGet, path, nil))
			var payload healthCheckResponse
			if err := json.Unmarshal(res.Body.Bytes(), &payload); err != nil {
				t.Fatal(err)
			}
			if res.Code != status || payload.OK != (status == http.StatusOK) || payload.Checks["storage"] != storage {
				t.Errorf("%s: HTTP %d, ok=%v, storage=%s; want HTTP %d, storage=%s", path, res.Code, payload.OK, payload.Checks["storage"], status, storage)
			}
			for _, check := range []string{"database", "schema", "workers"} {
				if payload.Checks[check] != "ready" {
					t.Errorf("%s: unrelated check %s=%s", path, check, payload.Checks[check])
				}
			}
		}
	}
	assertReadiness(http.StatusOK, "ready")

	var original syscall.Rlimit
	if err := syscall.Getrlimit(syscall.RLIMIT_FSIZE, &original); err != nil {
		t.Fatal(err)
	}
	limited := original
	limited.Cur = 0
	signal.Ignore(syscall.SIGXFSZ)
	defer signal.Reset(syscall.SIGXFSZ)
	if err := syscall.Setrlimit(syscall.RLIMIT_FSIZE, &limited); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := syscall.Setrlimit(syscall.RLIMIT_FSIZE, &original); err != nil {
			t.Error(err)
		}
	}()

	// The kernel still permits empty file creation and removal, but rejects
	// data writes. This reproduces the old metadata-only probe's blind spot.
	control, err := os.CreateTemp(probeDir, "control-*")
	if err != nil {
		t.Fatal(err)
	}
	_, writeErr := control.WriteString("x")
	closeErr := control.Close()
	removeErr := os.Remove(control.Name())
	if !errors.Is(writeErr, syscall.EFBIG) || closeErr != nil || removeErr != nil {
		t.Fatalf("file limit control: write=%v close=%v remove=%v", writeErr, closeErr, removeErr)
	}

	for _, dir := range []string{probeDir, cfg.MaildirRoot} {
		if err := checkDirectoryWritable(dir); !errors.Is(err, syscall.EFBIG) {
			t.Errorf("storage probe error = %v; want EFBIG", err)
		}
		assertHealthProbeFilesRemoved(t, dir)
	}
	assertReadiness(http.StatusServiceUnavailable, "unavailable")
	assertHealthProbeFilesRemoved(t, filepath.Join(cfg.DataDir, "attachments"))
	assertHealthProbeFilesRemoved(t, cfg.MaildirRoot)

	res := httptest.NewRecorder()
	router.ServeHTTP(res, httptest.NewRequest(http.MethodGet, "/livez", nil))
	if res.Code != http.StatusOK {
		t.Errorf("liveness with failed writes: HTTP %d", res.Code)
	}

	if err := syscall.Setrlimit(syscall.RLIMIT_FSIZE, &original); err != nil {
		t.Fatal(err)
	}
	assertReadiness(http.StatusOK, "ready")
	assertHealthProbeFilesRemoved(t, filepath.Join(cfg.DataDir, "attachments"))
	assertHealthProbeFilesRemoved(t, cfg.MaildirRoot)
}
