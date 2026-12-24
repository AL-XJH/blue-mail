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
	macBytes, err := tagLegacy(entry, key)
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

	// 篡改后必须仍然拒绝
	signed.Entry.Bytes++
	raw, _ = json.Marshal(signed)
	_ = os.WriteFile(filepath.Join(dir, id+".json"), raw, 0o600)
	if _, _, err := Open(dir, id, key, 1<<20); err == nil {
		t.Fatal("tampered legacy MAC accepted")
	}
}
