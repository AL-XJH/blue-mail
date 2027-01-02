package app

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

func senderLogoCacheRetainedForTest(t *testing.T) (int, int) {
	t.Helper()
	senderLogoCache.mu.Lock()
	defer senderLogoCache.mu.Unlock()
	bytes := 0
	for _, entry := range senderLogoCache.entries {
		bytes += cap(entry.data)
	}
	if bytes != senderLogoCache.bytes || len(senderLogoCache.entries) != senderLogoCache.recent.Len() {
		t.Fatal("cached data or recency entries diverged from budget accounting")
	}
	return bytes, len(senderLogoCache.entries)
}

func TestSenderLogoCacheEvictsLeastRecentBytes(t *testing.T) {
	clearSenderLogoCache()
	t.Cleanup(clearSenderLogoCache)
	path := filepath.Join(t.TempDir(), "fixture")
	if err := os.WriteFile(path, []byte("fixture"), 0600); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	const block = 1 << 20
	for i := range 32 {
		storeSenderLogoCache(fmt.Sprint(i), senderLogoCacheEntry{info: info, data: make([]byte, block)})
	}
	if _, ok := loadSenderLogoCache("0", info); !ok {
		t.Fatal("entry disappeared before reaching the byte budget")
	}
	storeSenderLogoCache("32", senderLogoCacheEntry{info: info, data: make([]byte, block)})
	if _, ok := loadSenderLogoCache("1", info); ok {
		t.Error("least recent image remains cached above 32 MiB")
	}
	if _, ok := loadSenderLogoCache("0", info); !ok {
		t.Error("recently read image was evicted")
	}
	if retained, entries := senderLogoCacheRetainedForTest(t); retained != 32*block || entries != 32 {
		t.Errorf("after 33 images: retained=%d entries=%d, want 32 MiB / 32", retained, entries)
	}
	// Replacing, removing, invalidating and clearing must release their budget.
	storeSenderLogoCache("2", senderLogoCacheEntry{info: info, data: []byte{2}})
	removeSenderLogoCache("3")
	if err := os.WriteFile(path, []byte("changed fixture length"), 0600); err != nil {
		t.Fatal(err)
	}
	changed, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := loadSenderLogoCache("4", changed); ok {
		t.Fatal("file change did not invalidate its cached bytes")
	}
	for i := 33; i <= 34; i++ {
		storeSenderLogoCache(fmt.Sprint(i), senderLogoCacheEntry{info: info, data: make([]byte, block)})
	}
	if _, ok := loadSenderLogoCache("5", info); !ok {
		t.Error("freed bytes were still charged to the cache")
	}
	if retained, _ := senderLogoCacheRetainedForTest(t); retained != 31*block+1 {
		t.Errorf("replacement/removal/invalidation retained=%d, want %d", retained, 31*block+1)
	}
	clearSenderLogoCache()
	if retained, entries := senderLogoCacheRetainedForTest(t); retained != 0 || entries != 0 {
		t.Errorf("pack clear retained=%d entries=%d", retained, entries)
	}
}

func TestSenderLogoCacheCountsBackingCapacity(t *testing.T) {
	clearSenderLogoCache()
	t.Cleanup(clearSenderLogoCache)
	path := filepath.Join(t.TempDir(), "fixture")
	if err := os.WriteFile(path, []byte("fixture"), 0600); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	for i := range 33 {
		storeSenderLogoCache(fmt.Sprint(i), senderLogoCacheEntry{info: info, data: make([]byte, 1, 1<<20)})
	}
	if _, ok := loadSenderLogoCache("0", info); ok {
		t.Error("retained buffer capacity was omitted from the byte budget")
	}
	for i := range 4100 {
		storeSenderLogoCache(fmt.Sprint(i), senderLogoCacheEntry{info: info, rejected: true})
	}
	if _, ok := loadSenderLogoCache("0", info); ok {
		t.Error("rejected image metadata grows without an entry limit")
	}
	if retained, entries := senderLogoCacheRetainedForTest(t); retained != 0 || entries != 4096 {
		t.Errorf("rejected image metadata retained=%d entries=%d, want 0/4096", retained, entries)
	}
}

func TestSenderLogoReloadsEvictedImage(t *testing.T) {
	clearSenderLogoCache()
	t.Cleanup(clearSenderLogoCache)
	dir := t.TempDir()
	want := writeConcurrentLogoPNG(t, dir, "report", 17)
	a := &App{}
	first, err := a.readSenderLogo(dir, "report")
	if err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(filepath.Join(dir, "report.png"))
	if err != nil {
		t.Fatal(err)
	}
	for i := range 33 {
		storeSenderLogoCache(fmt.Sprint(i), senderLogoCacheEntry{info: info, data: make([]byte, 1<<20)})
	}
	if _, ok := loadSenderLogoCache(filepath.Join(dir, "report.png"), info); ok {
		t.Error("old image was retained after newer entries exceeded the byte budget")
	}
	second, err := a.readSenderLogo(dir, "report")
	if err != nil || !bytes.Equal(second.data, want) || second.etag != first.etag || second.contentType != first.contentType {
		t.Errorf("reloaded image changed: err=%v etag=%s", err, second.etag)
	}
	if !bytes.Equal(first.data, want) {
		t.Error("eviction changed bytes held by an active reader")
	}
}
