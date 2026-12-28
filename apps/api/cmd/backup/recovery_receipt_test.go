package main

import (
	"strings"
	"testing"

	"blue-mail-api/internal/backup/storage"
)

func TestFetchReceiptLayout(t *testing.T) {
	digest := strings.Repeat("ab", 32)
	stamp := "2026-12-28T00:00:00.123Z"
	receipt := storage.DownloadReceipt{Bytes: 123, SHA256: strings.ToUpper(digest)}
	compact := "Encrypted file verified: bytes=123 sha256=" + digest + "\nUse restore with an independently held recovery key to a NEW staging directory; this is NOT a production overwrite.\n"
	cases := []struct {
		name     string
		stamp    string
		terminal bool
		want     string
	}{
		{name: "redirected", want: compact},
		{name: "redirected with upload time", stamp: stamp, want: "Selected signed upload completed at " + stamp + "\n" + compact},
		{name: "terminal", terminal: true, want: "Encrypted file verified\n  Ciphertext bytes          123\n\nVerified ciphertext digest\nsha256=" + digest + "\n\nNext step\n  Use backup restore with a separately held key or password file.\n  Choose a new staging directory to leave production unchanged.\n"},
		{name: "terminal with upload time", terminal: true, stamp: stamp, want: "Encrypted file verified\n  Ciphertext bytes          123\n  Signed upload completed   " + stamp + "\n\nVerified ciphertext digest\nsha256=" + digest + "\n\nNext step\n  Use backup restore with a separately held key or password file.\n  Choose a new staging directory to leave production unchanged.\n"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := fetchReceipt(receipt, tc.stamp, tc.terminal); got != tc.want {
				t.Fatalf("receipt = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestStagedRestoreReceiptLayout(t *testing.T) {
	digest := strings.Repeat("cd", 32)
	stamp := "2026-12-28T00:00:00.123Z"
	compact := "Verified data staged under out/snapshot; READY is present. No live services or ownership were changed.\n"
	terminal := "Verified data staged\n  Snapshot                  out/snapshot\n  READY marker              Present\n"
	unchanged := "\nNo live services or ownership were changed.\n"
	cases := []struct {
		name          string
		digest, stamp string
		terminal      bool
		want          string
	}{
		{name: "redirected", want: compact},
		{name: "redirected with receipt and upload time", digest: digest, stamp: stamp, want: "Selected signed upload completed at " + stamp + "\n" + compact + "Keep this installation report receipt separately trusted: report-sha256=" + digest + "\n"},
		{name: "terminal", terminal: true, want: terminal + unchanged},
		{name: "terminal with receipt and upload time", terminal: true, digest: digest, stamp: stamp, want: terminal + "  Signed upload completed   " + stamp + "\n" + unchanged + "\nInstallation report receipt\n  Store this digest in a separate trusted location.\nreport-sha256=" + digest + "\n"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var stdout strings.Builder
			if err := writeStagedRestoreReceipt(&stdout, tc.digest, tc.stamp, tc.terminal); err != nil {
				t.Fatal(err)
			}
			if got := stdout.String(); got != tc.want {
				t.Fatalf("receipt = %q, want %q", got, tc.want)
			}
		})
	}
}
