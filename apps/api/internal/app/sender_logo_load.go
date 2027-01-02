package app

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"sync"
)

type senderLogoLoadLock struct {
	mu    sync.Mutex
	users int
}

// Only active cache misses retain a lock. Reads of other paths can proceed
// while a cold file is being read and decoded.
var senderLogoLoads = struct {
	mu     sync.Mutex
	active map[string]*senderLogoLoadLock
}{active: make(map[string]*senderLogoLoadLock)}

func lockSenderLogoLoad(path string) func() {
	senderLogoLoads.mu.Lock()
	load := senderLogoLoads.active[path]
	if load == nil {
		load = &senderLogoLoadLock{}
		senderLogoLoads.active[path] = load
	}
	load.users++
	senderLogoLoads.mu.Unlock()
	load.mu.Lock()
	return func() {
		load.mu.Unlock()
		senderLogoLoads.mu.Lock()
		load.users--
		if load.users == 0 {
			delete(senderLogoLoads.active, path)
		}
		senderLogoLoads.mu.Unlock()
	}
}

func loadSenderLogoFile(path string, info os.FileInfo, ext string) (senderLogoCacheEntry, error) {
	unlock := lockSenderLogoLoad(path)
	defer unlock()
	// The first loader may have filled the cache while this request waited.
	// Recheck file identity as well, so a replaced file is loaded again.
	if entry, ok := loadSenderLogoCache(path, info); ok {
		return entry, nil
	}
	body, err := readImageFile(path, info, maxAvatarBytes)
	if err != nil {
		return senderLogoCacheEntry{}, err
	}
	body, kind := senderLogoImage(ext, body)
	entry := senderLogoCacheEntry{info: info, data: body, contentType: kind, rejected: body == nil}
	if body != nil {
		sum := sha256.Sum256(body)
		entry.etag = `"` + hex.EncodeToString(sum[:]) + `"`
	}
	storeSenderLogoCache(path, entry)
	return entry, nil
}
