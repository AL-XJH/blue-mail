package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"flag"
	"fmt"
	"slices"
	"strings"
	"time"

	"blue-mail-api/internal/backup/storage"
)

type indexSelection struct {
	source, digest, object, matchFile string
	asOf                              time.Time
}

// An explicitly empty or repeated selector must never broaden a query.
func indexSelector(flags *flag.FlagSet, name, usage string, parse func(string) bool) {
	seen := false
	flags.Func(name, usage, func(value string) error {
		if seen || value == "" || !parse(value) {
			return errors.New("invalid or duplicate index selector")
		}
		seen = true
		return nil
	})
}

// A second value must never silently replace an independently supplied
// receipt or switch to a different source of trust.
func registerExpectedSHA256(flags *flag.FlagSet) *string {
	var digest string
	indexSelector(flags, "expected-sha256", "ciphertext SHA-256 from a separately trusted receipt", func(value string) bool {
		digest = value
		return true
	})
	return &digest
}

func registerIndexSource(flags *flag.FlagSet, bundle, keyEnv *string) {
	indexSelector(flags, "recovery-index-file", "authenticated bundle from discover", func(value string) bool {
		*bundle = value
		return true
	})
	indexSelector(flags, "index-key-env", "environment reference for original recovery index authentication key", func(value string) bool {
		*keyEnv = value
		return true
	})
}

func (f *indexSelection) register(flags *flag.FlagSet) {
	indexSelector(flags, "original-destination", "original destination ID on the signed receipt", func(value string) bool {
		f.source = value
		return storage.ValidDestinationID(value)
	})
	indexSelector(flags, "sha256", "full ciphertext SHA-256", func(value string) bool {
		digest, err := hex.DecodeString(value)
		f.digest = strings.ToLower(value)
		return err == nil && len(digest) == sha256.Size
	})
	indexSelector(flags, "object-key", "object key or Drive file ID from the receipt", func(value string) bool {
		f.object = value
		return true
	})
}

// Require a single source history. A folder can contain signed receipts
// uploaded under several destination IDs, including on a different instance.
func (f *indexSelection) registerAsOf(flags *flag.FlagSet) {
	indexSelector(flags, "as-of", "latest observed completion by RFC3339 time or end of UTC day", func(value string) bool {
		var ok bool
		f.asOf, ok = storage.ParseRecoveryIndexTime(value, true)
		return ok
	})
}

func (f indexSelection) validAsOf() bool {
	return f.asOf.IsZero() || (f.source != "" && f.digest == "" && f.object == "" && f.matchFile == "")
}

// Called after authenticating the entire inventory. Restore still verifies
// the ciphertext stream against the selected signed receipt.
func (f indexSelection) selectEntries(ctx context.Context, entries []storage.RecoveryIndexEntry) ([]storage.RecoveryIndexEntry, error) {
	if !f.asOf.IsZero() {
		latest, found, err := storage.LatestRecoveryIndexAt(entries, f.source, f.asOf)
		if err != nil {
			return nil, fmt.Errorf("%w. Use inspect-index --to and select by --object-key", err)
		}
		if !found {
			return entries[:0], nil
		}
		return []storage.RecoveryIndexEntry{latest}, nil
	}
	entries = slices.DeleteFunc(entries, func(e storage.RecoveryIndexEntry) bool {
		return (f.source != "" && f.source != e.DestinationID) ||
			(f.digest != "" && f.digest != e.SHA256) ||
			(f.object != "" && f.object != e.ObjectKey)
	})
	if f.matchFile != "" {
		return matchLocalReceipts(ctx, f.matchFile, entries)
	}
	return entries, nil
}

func newestReceiptFirst(a, b storage.RecoveryIndexEntry) int {
	return b.CompletedAt.Compare(a.CompletedAt)
}

func matchLocalReceipts(ctx context.Context, path string, entries []storage.RecoveryIndexEntry) ([]storage.RecoveryIndexEntry, error) {
	digest, size, err := localFileSHA256(ctx, path, storage.MaxUploadBytes)
	if err != nil {
		return nil, err
	}
	return slices.DeleteFunc(entries, func(e storage.RecoveryIndexEntry) bool {
		return e.Bytes != size || e.SHA256 != digest
	}), nil
}

type indexLookup struct {
	indexSelection
	bundle, keyEnv string
}

func (l *indexLookup) register(flags *flag.FlagSet) {
	l.indexSelection.register(flags)
	l.registerAsOf(flags)
	registerIndexSource(flags, &l.bundle, &l.keyEnv)
}

func (l indexLookup) valid() bool {
	return l.bundle != "" && l.keyEnv != "" && l.validAsOf() && (!l.asOf.IsZero() || l.object != "" || l.digest != "" || l.matchFile != "")
}

func (l indexLookup) lookup(ctx context.Context, d storage.Destination) (storage.RecoveryIndexEntry, error) {
	if !l.valid() {
		return storage.RecoveryIndexEntry{}, errors.New("select a signed receipt by --object-key or --sha256")
	}
	key, err := backupIndexKeyFromEnv(l.keyEnv)
	if err != nil {
		return storage.RecoveryIndexEntry{}, err
	}
	defer clear(key)
	return readDiscoverySelection(ctx, l.bundle, d, l.indexSelection, key)
}

// A repeated upload can have the same digest under multiple object keys.
// Never let the order of a saved bundle decide which copy is downloaded.
func readDiscoverySelection(ctx context.Context, path string, d storage.Destination, selection indexSelection, key []byte) (storage.RecoveryIndexEntry, error) {
	entries, err := readDiscoveryInventory(path, d, key)
	if err != nil {
		return storage.RecoveryIndexEntry{}, err
	}
	entries, err = selection.selectEntries(ctx, entries)
	if err != nil {
		return storage.RecoveryIndexEntry{}, err
	}
	switch len(entries) {
	case 0:
		return storage.RecoveryIndexEntry{}, errors.New("no signed recovery receipt matches the selection")
	case 1:
		return entries[0], nil
	default:
		return storage.RecoveryIndexEntry{}, errors.New("multiple signed receipts match; use inspect-index and specify --original-destination or --object-key")
	}
}
