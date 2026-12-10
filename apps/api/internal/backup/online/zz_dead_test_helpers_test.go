package online

import (
	"context"
	"errors"
	"os"
)

// Test-only helpers kept out of the production binary.

func CollectDKIM(ctx context.Context, snapshot string, output *os.Root, maxKeys int) (int, error) {
	if maxKeys < 1 || maxKeys > 100000 {
		return 0, errors.New("invalid DKIM collection limits")
	}
	return CollectDKIMLimited(ctx, snapshot, output, maxKeys, int64(maxKeys)*32768)
}

func ResolveMaildirReference(relative string, inventory []MaildirEntry) (MaildirEntry, error) {
	index, err := NewMaildirIndex(inventory)
	if err != nil {
		return MaildirEntry{}, err
	}
	return index.ResolveReference(relative)
}
