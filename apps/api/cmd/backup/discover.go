package main

import (
	"context"
	"encoding/base64"
	"errors"
	"flag"
	"io"
	"os"
	"strings"

	"blue-mail-api/internal/backup/storage"
)

type backupIndexDiscoverer func(context.Context, storage.Destination, []byte, storage.Credentials) ([]storage.RecoveryIndexEntry, error)

func backupIndexKeyFromEnv(reference string) ([]byte, error) {
	invalid := errors.New("recovery index requires an explicit environment reference containing the original Base64-encoded 32-byte backup index key")
	if !nativeDSNEnvPattern.MatchString(reference) {
		return nil, invalid
	}
	value, ok := os.LookupEnv(reference)
	if !ok || len(value) > 256 {
		return nil, invalid
	}
	key, err := base64.StdEncoding.Strict().DecodeString(strings.TrimSpace(value))
	if err != nil || len(key) != 32 {
		clear(key)
		return nil, invalid
	}
	return key, nil
}

func runDiscover(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	return runDiscoverWithLister(ctx, args, stdout, storage.DiscoverRecoveryIndexes)
}

func runDiscoverWithLister(ctx context.Context, args []string, stdout io.Writer, discover backupIndexDiscoverer) error {
	flags := flag.NewFlagSet("discover", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	config := flags.String("config", "", "destination JSON with credential environment references")
	id := flags.String("destination", "", "one explicitly selected destination, including its original Drive folder")
	keyEnv := flags.String("index-key-env", "", "environment reference for independently retained original backup master/index key")
	policyEnv := flags.String("network-policy-env", "", "explicit deployment network policy environment reference")
	output := flags.String("out", "", "new private authenticated recovery index bundle")
	if flags.Parse(args) != nil || flags.NArg() != 0 || *config == "" || *id == "" || *keyEnv == "" || *output == "" {
		return errors.New("discover requires --config, --destination, --index-key-env and --out; no key values or positional arguments")
	}
	if ctx.Err() != nil {
		return ctx.Err()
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
	if _, err := os.Lstat(*output); !errors.Is(err, os.ErrNotExist) {
		return errors.New("discovery output must be absent")
	}
	selected, err := discoveryDestination(*config, *id, policy)
	if err != nil {
		return err
	}
	if discover == nil {
		return errors.New("recovery discovery destination unavailable")
	}
	credentials, err := fetchCredentials(*selected)
	if err != nil {
		return err
	}
	entries, err := discover(ctx, *selected, key, credentials)
	if err != nil {
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return err
		}
		return errors.New("cannot authenticate remote recovery indexes; no recovery inventory published")
	}
	if err := saveDiscoveryBundle(ctx, *output, *selected, entries, key); err != nil {
		return err
	}
	if err := writeReportJSON(stdout, struct {
		Items  []storage.RecoveryIndexEntry `json:"items"`
		Notice string                       `json:"notice"`
	}{entries, "Authenticated observed indexes only; remote omission or deletion cannot prove this inventory is complete or newest. Use fetch with this bundle, then restore with the independently held recovery key."}); err != nil {
		return errors.New("authenticated discovery bundle saved but cannot write its inventory")
	}
	return nil
}

// Only pass authenticated entries from discovery or a fully verified bundle.
func saveDiscoveryBundle(ctx context.Context, output string, d storage.Destination, entries []storage.RecoveryIndexEntry, key []byte) error {
	data, err := storage.MarshalRecoveryIndexBundle(d, entries, key)
	if err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := publish(output, func(file *os.File) error {
		if _, err := file.Write(append(data, '\n')); err != nil {
			return err
		}
		return ctx.Err()
	}); err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return errors.New("cannot save recovery index bundle; check that the output is new and its directory is writable")
	}
	return nil
}

func discoveryDestination(config, id string, policy *storage.NetworkPolicy) (*storage.Destination, error) {
	file, err := os.Open(config)
	if err != nil {
		return nil, errors.New("cannot open recovery destination config")
	}
	cfg, err := storage.DecodeConfigWithNetworkPolicy(file, policy)
	closeErr := file.Close()
	if err != nil {
		return nil, errors.New("invalid recovery destination config")
	}
	if closeErr != nil {
		return nil, errors.New("cannot close recovery destination config")
	}
	for i := range cfg.Destinations {
		if cfg.Destinations[i].ID == id {
			return &cfg.Destinations[i], nil
		}
	}
	return nil, errors.New("recovery discovery destination unavailable")
}

// Authenticate the entire inventory before exposing any entry for display or fetch.
func readDiscoveryInventory(path string, d storage.Destination, key []byte) ([]storage.RecoveryIndexEntry, error) {
	invalid := errors.New("recovery index bundle is invalid, ambiguous or does not bind the selected destination")
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || info.Size() < 1 || info.Size() > storage.MaxRecoveryBundleBytes {
		return nil, invalid
	}
	file, err := os.Open(path)
	if err != nil {
		return nil, invalid
	}
	defer file.Close()
	opened, err := file.Stat()
	if err != nil || !os.SameFile(info, opened) {
		return nil, invalid
	}
	data, err := io.ReadAll(io.LimitReader(file, storage.MaxRecoveryBundleBytes+1))
	if err != nil || int64(len(data)) != info.Size() {
		return nil, invalid
	}
	return storage.OpenRecoveryIndexBundle(d, data, key)
}
