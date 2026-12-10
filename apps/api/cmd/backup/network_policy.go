package main

import (
	"errors"
	"fmt"
	"os"
	"strings"

	"lanqin-email-api/internal/backup/storage"
)

// Only an explicit operator flag selects an environment variable. Destination
// JSON and browser/API requests cannot supply or enlarge this deployment policy.
func backupNetworkPolicyFromEnv(reference string) (*storage.NetworkPolicy, error) {
	if reference == "" {
		return nil, nil
	}
	if !nativeDSNEnvPattern.MatchString(reference) {
		return nil, errors.New("backup network policy environment reference is invalid; use a variable name matching [A-Za-z_][A-Za-z0-9_]{0,127}")
	}
	value, ok := os.LookupEnv(reference)
	if !ok {
		return nil, fmt.Errorf("backup network policy environment variable %q is not set", reference)
	}
	if len(value) == 0 {
		return nil, fmt.Errorf("backup network policy environment variable %q is empty", reference)
	}
	if len(value) > 64<<10 {
		return nil, fmt.Errorf("backup network policy environment variable %q is %d bytes; limit is %d", reference, len(value), 64<<10)
	}
	policy, err := storage.DecodeNetworkPolicy(strings.NewReader(value))
	if err != nil {
		return nil, fmt.Errorf("backup network policy environment variable %q contains an invalid policy: %w", reference, err)
	}
	return policy, nil
}
