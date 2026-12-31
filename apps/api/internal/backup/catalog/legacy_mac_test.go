package catalog

import (
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestOpenArtifactAcceptsLegacyLanqinMAC(t *testing.T) {
	dir := t.TempDir()
	key := []byte("01234567890123456789012345678901")
	id := "bac_" + hex.EncodeToString(make([]byte, 16))
	ageData := []byte("fake ciphertext content")
	if err := os.WriteFile(filepath.Join(dir, id+".age"), ageData, 0o600); err != nil {
		t.Fatal(err)
	}
	sum := make([]byte, 32)
	for i := range sum {
		sum[i] = byte(i)
	}
	entry := Entry{
		Version:     1,
		ID:          id,
		SHA256:      hex.EncodeToString(sum),
		Bytes:       int64(len(ageData)),
		PublishedAt: time.Now().UTC(),
	}
	macBytes, err := tagWithInfo(entry, key, "lanqin/backup/artifact-catalog/v1")
	if err != nil {
		t.Fatal(err)
	}
	signed := signedEntry{Entry: entry, MAC: hex.EncodeToString(macBytes)}
	raw, _ := json.Marshal(signed)
	if err := os.WriteFile(filepath.Join(dir, id+".json"), raw, 0o600); err != nil {
		t.Fatal(err)
	}

	f, got, err := Open(dir, id, key, 1<<20)
	if err != nil {
		t.Fatalf("legacy MAC rejected: %v", err)
	}
	f.Close()
	if got != entry {
		t.Fatalf("entry mismatch: got %+v want %+v", got, entry)
	}

	// 改动后必须仍然拒绝
	signed.Entry.Bytes++
	raw, _ = json.Marshal(signed)
	_ = os.WriteFile(filepath.Join(dir, id+".json"), raw, 0o600)
	if _, _, err := Open(dir, id, key, 1<<20); err == nil {
		t.Fatal("tampered legacy MAC accepted")
	}
}

func TestMixedCatalogScanAuthenticatesEachDescriptor(t *testing.T) {
	dir, key, entries := seedPruneCatalog(t, 6)
	for i, e := range entries {
		info := "blue-mail/backup/artifact-catalog/v1"
		if i%2 == 1 {
			info = "lanqin/backup/artifact-catalog/v1"
		}
		mac, err := tagWithInfo(e, key, info)
		if err != nil {
			t.Fatal(err)
		}
		if i >= 4 {
			mac[0] ^= 1
		}
		data, err := json.Marshal(signedEntry{Entry: e, MAC: hex.EncodeToString(mac)})
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, e.ID+".json"), data, 0600); err != nil {
			t.Fatal(err)
		}
	}
	for _, k := range [][]byte{key, make([]byte, 32), key} {
		listed, skipped, err := ListWithSkipped(t.Context(), dir, k, 1<<20)
		want := 4
		if k[0] == 0 {
			want = 0
		}
		if err != nil || len(listed) != want || skipped != 6-want {
			t.Fatalf("listed=%d skipped=%d err=%v", len(listed), skipped, err)
		}
		for _, e := range listed {
			if e.ID == entries[4].ID || e.ID == entries[5].ID {
				t.Fatal("accepted altered tag")
			}
		}
	}
}
