package catalog

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func seedPruneCatalog(tb testing.TB, n int) (string, []byte, []Entry) {
	tb.Helper()
	dir := tb.TempDir()
	key := bytes.Repeat([]byte{0x34}, 32)
	data := []byte("age-encryption.org/v1\nsynthetic prune fixture")
	path := filepath.Join(tb.TempDir(), "input.age")
	if err := os.WriteFile(path, data, 0o600); err != nil {
		tb.Fatal(err)
	}
	hash := sha256.Sum256(data)
	entries := make([]Entry, n)
	for i := range entries {
		entry, err := Publish(tb.Context(), dir, path, hex.EncodeToString(hash[:]), key, 1<<20)
		if err != nil {
			tb.Fatal(err)
		}
		entries[i] = entry
	}
	return dir, key, entries
}

func BenchmarkCatalogPruneAtLimit(b *testing.B) {
	dir, key, _ := seedPruneCatalog(b, 20)
	for b.Loop() {
		if n, err := PruneExcept(b.Context(), dir, 20, nil, key, 1<<20); err != nil || n != 0 {
			b.Fatal(n, err)
		}
	}
}

func TestPruneAtLimitOrphanSafety(t *testing.T) {
	dir, key, entries := seedPruneCatalog(t, 2)
	orphan := "bac_" + strings.Repeat("a", 32)
	pending := "bac_" + strings.Repeat("b", 32)
	protected := "bac_" + strings.Repeat("c", 32)
	for _, name := range []string{orphan + ".age", pending + ".age", protected + ".age"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("fixture"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Link(filepath.Join(dir, pending+".age"), filepath.Join(dir, ".partial-"+pending)); err != nil {
		t.Fatal(err)
	}
	if n, err := PruneExcept(t.Context(), dir, 2, map[string]struct{}{protected: {}}, key, 1<<20); err != nil || n != 1 {
		t.Fatal(n, err)
	}
	if _, err := os.Stat(filepath.Join(dir, orphan+".age")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("orphan survived", err)
	}
	for _, id := range []string{pending, protected, entries[0].ID, entries[1].ID} {
		if _, err := os.Stat(filepath.Join(dir, id+".age")); err != nil {
			t.Fatal(err)
		}
	}
}

func TestPruneLoadsProtectionOnlyBeforeDeletion(t *testing.T) {
	dir, key, entries := seedPruneCatalog(t, 3)
	unavailable := errors.New("queue unavailable")
	reads := 0
	load := func() (map[string]struct{}, error) { reads++; return nil, unavailable }
	if n, err := PruneWithProtection(t.Context(), dir, 3, key, 1<<20, load); n != 0 || err != nil || reads != 0 {
		t.Fatal(n, err, reads)
	}
	if n, err := PruneWithProtection(t.Context(), dir, 2, key, 1<<20, load); n != 0 || !errors.Is(err, unavailable) || reads != 1 {
		t.Fatal(n, err, reads)
	}
	for _, entry := range entries {
		f, _, err := Open(dir, entry.ID, key, 1<<20)
		if err != nil {
			t.Fatal("queue read failure lost artifact", err)
		}
		f.Close()
	}
	// A new descriptor may appear for a suspected orphan during the lookup.
	id := "bac_" + strings.Repeat("d", 32)
	if err := os.WriteFile(filepath.Join(dir, id+".age"), []byte("fixture"), 0o600); err != nil {
		t.Fatal(err)
	}
	n, err := PruneWithProtection(t.Context(), dir, 3, key, 1<<20, func() (map[string]struct{}, error) {
		reads++
		return nil, os.WriteFile(filepath.Join(dir, id+".json"), []byte("late descriptor"), 0o600)
	})
	if n != 0 || err != nil || reads != 2 {
		t.Fatal(n, err, reads)
	}
	if _, err := os.Stat(filepath.Join(dir, id+".age")); err != nil {
		t.Fatal("published ciphertext lost", err)
	}
}

func TestPublishCleanupPreservesPendingAndPublishedCiphertext(t *testing.T) {
	dir, key, entries := seedPruneCatalog(t, 1)
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	pending := "bac_" + strings.Repeat("e", 32)
	orphan := "bac_" + strings.Repeat("f", 32)
	for _, id := range []string{pending, orphan} {
		if err := root.Link(entries[0].ID+".age", id+".age"); err != nil {
			t.Fatal(err)
		}
	}
	if err := root.Link(pending+".age", ".partial-"+pending); err != nil {
		t.Fatal(err)
	}
	removeStalePartials(root)
	if _, err := root.Lstat(orphan + ".age"); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("orphan survived", err)
	}
	if _, err := root.Lstat(pending + ".age"); err != nil {
		t.Fatal("pending artifact lost", err)
	}
	f, _, err := Open(dir, entries[0].ID, key, 1<<20)
	if err != nil {
		t.Fatal("published artifact lost", err)
	}
	f.Close()
}

func TestAdmissionBlocksPruningUntilLastRelease(t *testing.T) {
	dir, key, _ := seedPruneCatalog(t, 2)
	first, err := BeginAdmission(dir)
	if err != nil {
		t.Fatal(err)
	}
	second, err := BeginAdmission(dir)
	first()
	if err != nil {
		t.Fatal(err)
	}
	reads := 0
	prune := func() (int, error) {
		return PruneWithProtection(t.Context(), dir, 1, key, 1<<20, func() (map[string]struct{}, error) { reads++; return nil, nil })
	}
	n, err := prune()
	second()
	if n != 0 || !errors.Is(err, ErrBusy) || reads != 0 {
		t.Fatalf("pruned=%d reads=%d err=%v", n, reads, err)
	}
	if n, err := prune(); n != 1 || err != nil || reads != 1 {
		t.Fatalf("pruned=%d reads=%d err=%v", n, reads, err)
	}
}

func BenchmarkCatalogScan(b *testing.B) {
	dir, key, entries := seedPruneCatalog(b, 100)
	protected := make(map[string]struct{}, len(entries))
	for _, e := range entries {
		protected[e.ID] = struct{}{}
	}
	b.Run("list", func(b *testing.B) {
		for b.Loop() {
			listed, skipped, err := ListWithSkipped(b.Context(), dir, key, 1<<20)
			if err != nil || len(listed) != len(entries) || skipped != 0 {
				b.Fatal(err, len(listed), skipped)
			}
		}
	})
	b.Run("prune", func(b *testing.B) {
		for b.Loop() {
			n, err := PruneExcept(b.Context(), dir, 20, protected, key, 1<<20)
			if err != nil || n != 0 {
				b.Fatal(err, n)
			}
		}
	})
}
