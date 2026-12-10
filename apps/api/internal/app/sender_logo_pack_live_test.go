package app

import (
	"context"
	"os"
	"testing"
)

func TestLiveLogoPackFromGitHub(t *testing.T) {
	if os.Getenv("BLUE_MAIL_LIVE_LOGO_TEST") == "" {
		t.Skip("set BLUE_MAIL_LIVE_LOGO_TEST=1 to download the live GitHub logo pack")
	}
	manifest, err := fetchLogoPackManifest(context.Background())
	if err != nil {
		t.Fatalf("fetch manifest: %v", err)
	}
	archive, err := downloadLogoPack(context.Background(), manifest)
	if err != nil {
		t.Fatalf("download: %v", err)
	}
	defer os.Remove(archive)
	dir := t.TempDir()
	files, err := applyLogoPack(dir, archive, manifest)
	if err != nil {
		t.Fatalf("apply: %v", err)
	}
	if files != manifest.Files {
		t.Fatalf("files = %d, want %d", files, manifest.Files)
	}
	t.Logf("applied %s: %d files, %d bytes", manifest.Version, files, manifest.Bytes)
}
