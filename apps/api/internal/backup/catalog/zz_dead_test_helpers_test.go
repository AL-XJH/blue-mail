package catalog

import (
	"context"
)

// Test-only helpers kept out of the production binary.

func Prune(ctx context.Context, directory string, keep int, key []byte, maxBytes int64) (int, error) {
	return PruneExcept(ctx, directory, keep, nil, key, maxBytes)
}

func List(ctx context.Context, directory string, key []byte, maxBytes int64) ([]Entry, error) {
	entries, _, err := ListWithSkipped(ctx, directory, key, maxBytes)
	return entries, err
}
