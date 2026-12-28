package storage

import (
	"errors"
	"regexp"
	"time"
)

// time.Parse accepts single-digit hours, comma fractions and offsets such as
// +00:60. It also truncates subnanosecond precision, which can move a recovery
// boundary. Extra fractional digits are allowed only if they are all zero.
var recoveryIndexTimestamp = regexp.MustCompile(`^[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2}([.][0-9]{1,9}0*)?(Z|[+-]([01][0-9]|2[0-3]):[0-5][0-9])$`)

// ParseRecoveryIndexTime accepts an RFC3339 timestamp or a UTC calendar day.
// A day used as an upper bound includes its final nanosecond.
func ParseRecoveryIndexTime(value string, upper bool) (time.Time, bool) {
	switch {
	case len(value) == len(time.DateOnly):
		t, err := time.Parse(time.DateOnly, value)
		if upper {
			t = t.Add(24*time.Hour - time.Nanosecond)
		}
		return t, err == nil && !t.IsZero()
	case recoveryIndexTimestamp.MatchString(value):
		t, err := time.Parse(time.RFC3339Nano, value)
		return t, err == nil && !t.IsZero()
	default:
		return time.Time{}, false
	}
}

var ErrRecoveryIndexTimeTie = errors.New("multiple signed receipts share the latest completion time")

// LatestRecoveryIndexAt selects from a fully authenticated inventory for one
// original destination. A tie at the newest eligible instant is ambiguous.
func LatestRecoveryIndexAt(entries []RecoveryIndexEntry, source string, cutoff time.Time) (RecoveryIndexEntry, bool, error) {
	var latest RecoveryIndexEntry
	found, tied := false, false
	for _, entry := range entries {
		if entry.DestinationID != source || entry.CompletedAt.After(cutoff) {
			continue
		}
		if !found || entry.CompletedAt.After(latest.CompletedAt) {
			latest, found, tied = entry, true, false
		} else if entry.CompletedAt.Equal(latest.CompletedAt) {
			tied = true
		}
	}
	if tied {
		return RecoveryIndexEntry{}, false, ErrRecoveryIndexTimeTie
	}
	return latest, found, nil
}
