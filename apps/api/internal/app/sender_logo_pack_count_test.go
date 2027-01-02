package app

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeLogoStatusDirectory(tb testing.TB, count int) string {
	tb.Helper()
	dir := tb.TempDir()
	for i := count - 1; i >= 0; i-- {
		if err := os.WriteFile(filepath.Join(dir, fmt.Sprintf("logo-%06d.svg", i)), []byte("<svg/>"), 0o600); err != nil {
			tb.Fatal(err)
		}
	}
	for _, name := range []string{"subdirectory", ".hidden-directory"} {
		if err := os.Mkdir(filepath.Join(dir, name), 0o700); err != nil {
			tb.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(dir, ".temporary"), []byte("skip"), 0o600); err != nil {
		tb.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, logoPackMetaFile), []byte(jsonEncode(installedLogoPack{Version: "count-test", Files: count})), 0o600); err != nil {
		tb.Fatal(err)
	}
	return dir
}

func TestSenderLogoPackStatusCountsAcrossDirectoryBatches(t *testing.T) {
	for _, count := range []int{0, 252, 253, 255, 256, 257, 1050} {
		t.Run(fmt.Sprint(count), func(t *testing.T) {
			dir := writeLogoStatusDirectory(t, count)
			a := &App{}
			a.setConfig(Config{SenderLogoDir: dir})
			read := func(want int) {
				t.Helper()
				rec := httptest.NewRecorder()
				a.handleGetSenderLogoPack(rec, httptest.NewRequest(http.MethodGet, "/", nil))
				var status logoPackStatus
				if err := json.Unmarshal(rec.Body.Bytes(), &status); err != nil || rec.Code != http.StatusOK {
					t.Fatalf("HTTP=%d err=%v", rec.Code, err)
				}
				if status.Files != want || status.Installed == nil || status.Installed.Version != "count-test" || status.Installed.Files != count {
					t.Fatalf("files=%d installed=%+v, want %d files and original manifest", status.Files, status.Installed, want)
				}
			}
			read(count)
			manual := filepath.Join(dir, "manually-added.txt")
			if err := os.WriteFile(manual, []byte("manual file"), 0o600); err != nil {
				t.Fatal(err)
			}
			read(count + 1)
			if err := os.Remove(manual); err != nil {
				t.Fatal(err)
			}
			read(count)
		})
	}
}

// Retain the former status read only to compare allocations in one binary.
func previousReadLogoPackStatus(status *logoPackStatus) error {
	logoPackFilesMu.RLock()
	defer logoPackFilesMu.RUnlock()
	entries, err := os.ReadDir(status.Dir)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		if !entry.IsDir() && !strings.HasPrefix(entry.Name(), ".") {
			status.Files++
		}
	}
	data, err := os.ReadFile(filepath.Join(status.Dir, logoPackMetaFile))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	var meta installedLogoPack
	if err := json.Unmarshal(data, &meta); err != nil {
		return err
	}
	if strings.TrimSpace(meta.Version) == "" {
		return errors.New("logo pack metadata has no version")
	}
	status.Installed = &meta
	return nil
}

func BenchmarkSenderLogoPackStatusCount(b *testing.B) {
	for _, count := range []int{100, 10000} {
		b.Run(fmt.Sprint(count), func(b *testing.B) {
			dir := writeLogoStatusDirectory(b, count)
			for _, impl := range []struct {
				name string
				read func(*logoPackStatus) error
			}{{"previous", previousReadLogoPackStatus}, {"current", readLogoPackStatus}} {
				b.Run(impl.name, func(b *testing.B) {
					b.ReportAllocs()
					for b.Loop() {
						status := logoPackStatus{Dir: dir}
						if err := impl.read(&status); err != nil || status.Files != count || status.Installed == nil {
							b.Fatalf("files=%d err=%v", status.Files, err)
						}
					}
				})
			}
		})
	}
}
