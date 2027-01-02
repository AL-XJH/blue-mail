package app

import (
	"container/list"
	"os"
	"sync"
)

const (
	maxSenderLogoCacheBytes   = 32 << 20
	maxSenderLogoCacheEntries = 4096
)

type senderLogoCachedEntry struct {
	senderLogoCacheEntry
	recent *list.Element
}

// Cached bytes stay immutable for readers even after eviction. Charge their
// backing capacity, and bound metadata as well for rejected or tiny images.
var senderLogoCache = struct {
	mu      sync.Mutex
	entries map[string]*senderLogoCachedEntry
	recent  list.List
	bytes   int
}{entries: make(map[string]*senderLogoCachedEntry)}

func loadSenderLogoCache(path string, info os.FileInfo) (senderLogoCacheEntry, bool) {
	senderLogoCache.mu.Lock()
	defer senderLogoCache.mu.Unlock()
	item, ok := senderLogoCache.entries[path]
	if !ok {
		return senderLogoCacheEntry{}, false
	}
	entry := item.senderLogoCacheEntry
	if !os.SameFile(entry.info, info) || entry.info.Size() != info.Size() || !entry.info.ModTime().Equal(info.ModTime()) {
		removeSenderLogoCacheLocked(path)
		return senderLogoCacheEntry{}, false
	}
	senderLogoCache.recent.MoveToFront(item.recent)
	return entry, true
}

func storeSenderLogoCache(path string, entry senderLogoCacheEntry) {
	senderLogoCache.mu.Lock()
	defer senderLogoCache.mu.Unlock()
	removeSenderLogoCacheLocked(path)
	size := cap(entry.data)
	if size > maxSenderLogoCacheBytes {
		return
	}
	for senderLogoCache.bytes+size > maxSenderLogoCacheBytes || len(senderLogoCache.entries) >= maxSenderLogoCacheEntries {
		oldest := senderLogoCache.recent.Back()
		removeSenderLogoCacheLocked(oldest.Value.(string))
	}
	senderLogoCache.entries[path] = &senderLogoCachedEntry{
		senderLogoCacheEntry: entry,
		recent:               senderLogoCache.recent.PushFront(path),
	}
	senderLogoCache.bytes += size
}

func removeSenderLogoCacheLocked(path string) {
	if item, ok := senderLogoCache.entries[path]; ok {
		senderLogoCache.bytes -= cap(item.data)
		senderLogoCache.recent.Remove(item.recent)
		delete(senderLogoCache.entries, path)
	}
}

func removeSenderLogoCache(path string) {
	senderLogoCache.mu.Lock()
	removeSenderLogoCacheLocked(path)
	senderLogoCache.mu.Unlock()
}

// A pack replacement can preserve timestamps, so it must drop cached files
// together with their recency and byte accounting.
func clearSenderLogoCache() {
	senderLogoCache.mu.Lock()
	senderLogoCache.entries = make(map[string]*senderLogoCachedEntry)
	senderLogoCache.recent.Init()
	senderLogoCache.bytes = 0
	senderLogoCache.mu.Unlock()
}
