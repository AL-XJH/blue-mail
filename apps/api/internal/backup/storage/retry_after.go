package storage

import (
	"net/http"
	"strconv"
	"strings"
	"time"
)

const maxUploadRetryAfter = 5 * time.Minute

func parseRetryAfter(value string, now time.Time) time.Duration {
	value = strings.TrimSpace(value)
	if value == "" {
		return 0
	}
	numeric := true
	for i := range len(value) {
		if value[i] < '0' || value[i] > '9' {
			numeric = false
			break
		}
	}
	if numeric {
		seconds, err := strconv.ParseUint(value, 10, 64)
		// Clamp before conversion, including values too large for uint64.
		if err != nil || seconds > uint64(maxUploadRetryAfter/time.Second) {
			return maxUploadRetryAfter
		}
		return time.Duration(seconds) * time.Second
	}
	if when, err := http.ParseTime(value); err == nil {
		return min(maxUploadRetryAfter, max(0, when.Sub(now)))
	}
	return 0
}
