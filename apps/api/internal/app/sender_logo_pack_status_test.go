package app

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
)

func TestSenderLogoPackStatusReadFailures(t *testing.T) {
	for _, name := range []string{"directory is a file", "metadata is a directory", "invalid metadata", "empty version"} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			switch name {
			case "directory is a file":
				dir = filepath.Join(dir, "file")
				if err := os.WriteFile(dir, []byte("not a directory"), 0o600); err != nil {
					t.Fatal(err)
				}
			case "metadata is a directory":
				if err := os.Mkdir(filepath.Join(dir, logoPackMetaFile), 0o700); err != nil {
					t.Fatal(err)
				}
			default:
				data := []byte("{")
				if name == "empty version" {
					data, _ = json.Marshal(installedLogoPack{})
				}
				if err := os.WriteFile(filepath.Join(dir, logoPackMetaFile), data, 0o600); err != nil {
					t.Fatal(err)
				}
			}
			a := &App{}
			a.setConfig(Config{SenderLogoDir: dir})
			rec := httptest.NewRecorder()
			a.handleGetSenderLogoPack(rec, httptest.NewRequest(http.MethodGet, "/", nil))
			if rec.Code != http.StatusInternalServerError {
				t.Fatalf("status=%d body=%s, want read failure", rec.Code, rec.Body.String())
			}
			if !logoPackFilesMu.TryLock() {
				t.Fatal("status read kept the publication lock")
			}
			logoPackFilesMu.Unlock()
		})
	}
}

func TestSenderLogoPackStatusAbsentAndInstalled(t *testing.T) {
	for _, name := range []string{"unconfigured", "not installed", "manual files", "installed"} {
		t.Run(name, func(t *testing.T) {
			dir, wantFiles := "", 0
			if name != "unconfigured" {
				dir = filepath.Join(t.TempDir(), "logos")
			}
			if name == "manual files" || name == "installed" {
				if err := os.MkdirAll(dir, 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(dir, "example.svg"), []byte("<svg/>"), 0o600); err != nil {
					t.Fatal(err)
				}
				wantFiles = 1
			}
			if name == "installed" {
				data, _ := json.Marshal(installedLogoPack{Version: "test-1", Files: 1})
				if err := os.WriteFile(filepath.Join(dir, logoPackMetaFile), data, 0o600); err != nil {
					t.Fatal(err)
				}
			}
			a := &App{}
			a.setConfig(Config{SenderLogoDir: dir})
			rec := httptest.NewRecorder()
			a.handleGetSenderLogoPack(rec, httptest.NewRequest(http.MethodGet, "/", nil))
			var status logoPackStatus
			if err := json.Unmarshal(rec.Body.Bytes(), &status); err != nil || rec.Code != http.StatusOK {
				t.Fatalf("status=%d, err=%v", rec.Code, err)
			}
			if status.Files != wantFiles || (status.Installed != nil) != (name == "installed") {
				t.Fatalf("unexpected status %+v", status)
			}
			if status.Installed != nil && (status.Installed.Files != status.Files || status.Installed.Version != "test-1") {
				t.Fatalf("installed metadata differs: %+v", status)
			}
		})
	}
}
