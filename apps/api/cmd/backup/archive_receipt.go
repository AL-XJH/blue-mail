package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"flag"
	"strconv"
	"strings"
	"time"

	"blue-mail-api/internal/backup/storage"
)

func registerExpectedBytes(flags *flag.FlagSet, size *int64) {
	flags.Func("expected-bytes", "exact ciphertext size from the trusted SHA-256 receipt", func(value string) error {
		n, err := strconv.ParseInt(value, 10, 64)
		if err != nil || n < 1 || *size != 0 {
			return errors.New("invalid expected ciphertext size")
		}
		*size = n
		return nil
	})
}

// Verify and restore accept a standalone trusted receipt or one unique entry
// in an authenticated bundle. Neither operation needs provider credentials.
type archiveReceiptFlags struct {
	indexLookup
	config, destination, policyEnv string
	expectedBytes                  int64
	matchInput                     bool
}

func (f *archiveReceiptFlags) register(flags *flag.FlagSet) {
	f.indexLookup.register(flags)
	flags.BoolFunc("match-input", "select one signed receipt by the size and SHA-256 of --in", func(value string) error {
		if f.matchInput || value != "true" {
			return errors.New("supply --match-input once without a value")
		}
		f.matchInput = true
		return nil
	})
	flags.StringVar(&f.config, "config", "", "destination JSON for offline receipt validation")
	flags.StringVar(&f.destination, "destination", "", "configured destination ID for the saved bundle")
	flags.StringVar(&f.policyEnv, "network-policy-env", "", "deployment network policy environment reference")
	registerExpectedBytes(flags, &f.expectedBytes)
}

type archiveReceipt struct {
	storage.DownloadReceipt
	// Only time-based selections need to report which signed upload won.
	uploadCompletedAt string
}

func (f archiveReceiptFlags) resolve(ctx context.Context, input, expected string) (archiveReceipt, error) {
	var empty archiveReceipt
	if expected != "" {
		if f.matchInput || f.indexLookup != (indexLookup{}) || f.config != "" || f.destination != "" || f.policyEnv != "" {
			return empty, errors.New("cannot combine --expected-sha256 with recovery index options")
		}
		digest, err := hex.DecodeString(expected)
		if err != nil || len(digest) != sha256.Size {
			return empty, errors.New("invalid expected SHA-256")
		}
		return archiveReceipt{DownloadReceipt: storage.DownloadReceipt{SHA256: strings.ToLower(expected), Bytes: f.expectedBytes}}, nil
	}
	if f.matchInput {
		f.matchFile = input
	}
	if !f.validAsOf() {
		return empty, errors.New("use --as-of with --original-destination only, without other selectors")
	}
	if !f.valid() || f.config == "" || f.destination == "" || f.expectedBytes != 0 {
		return empty, errors.New("supply --expected-sha256 [--expected-bytes] or --config, --destination, --recovery-index-file, --index-key-env and --match-input, --object-key, --sha256 or --as-of with --original-destination")
	}
	policy, err := backupNetworkPolicyFromEnv(f.policyEnv)
	if err != nil {
		return empty, err
	}
	d, err := discoveryDestination(f.config, f.destination, policy)
	if err != nil {
		return empty, err
	}
	entry, err := f.lookup(ctx, *d)
	if err != nil {
		return empty, err
	}
	receipt := archiveReceipt{DownloadReceipt: storage.DownloadReceipt{SHA256: entry.SHA256, Bytes: entry.Bytes}}
	if !f.asOf.IsZero() {
		receipt.uploadCompletedAt = entry.CompletedAt.UTC().Format(time.RFC3339Nano)
	}
	return receipt, nil
}
