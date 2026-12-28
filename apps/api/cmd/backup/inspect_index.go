package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"io"

	"blue-mail-api/internal/backup/storage"
)

// Re-open a saved discovery without resolving provider credentials or making
// network calls. Each receipt is signed individually, not the inventory itself.
func runInspectIndex(ctx context.Context, args []string, stdout io.Writer) error {
	flags := flag.NewFlagSet("inspect-index", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	config := flags.String("config", "", "destination JSON")
	id := flags.String("destination", "", "configured destination ID")
	keyEnv := flags.String("index-key-env", "", "environment reference for original index key")
	policyEnv := flags.String("network-policy-env", "", "deployment network policy environment reference")
	bundle := flags.String("recovery-index-file", "", "saved discovery bundle")
	if flags.Parse(args) != nil || flags.NArg() != 0 || *config == "" || *id == "" || *keyEnv == "" || *bundle == "" {
		return errors.New("inspect-index requires --config, --destination, --index-key-env and --recovery-index-file; optional --network-policy-env; no key values or positional arguments")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	key, err := backupIndexKeyFromEnv(*keyEnv)
	if err != nil {
		return err
	}
	defer clear(key)
	policy, err := backupNetworkPolicyFromEnv(*policyEnv)
	if err != nil {
		return err
	}
	d, err := discoveryDestination(*config, *id, policy)
	if err != nil {
		return err
	}
	entries, err := readDiscoveryInventory(*bundle, *d, key)
	if err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	var total int64
	for _, entry := range entries {
		total += entry.Bytes
	}
	report := struct {
		Items          []storage.RecoveryIndexEntry `json:"items"`
		Total          int                          `json:"total"`
		TotalBytes     int64                        `json:"totalBytes"`
		RemoteVerified bool                         `json:"remoteVerified"`
		Notice         string                       `json:"notice"`
	}{Items: entries, Total: len(entries), TotalBytes: total, Notice: "Offline inspection verifies only the listed receipts. It cannot prove completeness, freshness or remote availability. An empty list cannot verify the index key."}
	if err := json.NewEncoder(stdout).Encode(report); err != nil {
		return errors.New("cannot write recovery index inventory")
	}
	return nil
}
