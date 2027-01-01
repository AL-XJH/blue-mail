package app

import (
	"errors"
	"fmt"
	"math"
)

const mailboxQuotaBytesPerMB int64 = 1024 * 1024
const maxMailboxStorageQuotaMB = math.MaxInt64 / mailboxQuotaBytesPerMB

func validateMailboxStorageQuotaMB(quotaMB int) error {
	if quotaMB < 0 {
		return errors.New("quotaMb must not be negative")
	}
	if int64(quotaMB) > maxMailboxStorageQuotaMB {
		return fmt.Errorf("quotaMb must not exceed %d", maxMailboxStorageQuotaMB)
	}
	return nil
}

func mailboxStorageQuotaBytes(quotaMB int64) int64 {
	if quotaMB <= 0 {
		return 0
	}
	// Older records can exceed the input limit. Preserve their large positive
	// quota using the largest byte count, without rewriting the stored value.
	if quotaMB > maxMailboxStorageQuotaMB {
		return math.MaxInt64
	}
	return quotaMB * mailboxQuotaBytesPerMB
}
