package storage

import (
	"net/http"
	"strconv"
	"strings"
	"time"
)

const maxWebDAVRetryAfter = 5 * time.Minute

func webdavResponseError(response *http.Response) error {
	err := statusError(response.StatusCode)
	if failure, ok := err.(*uploadError); ok && (response.StatusCode == http.StatusTooManyRequests || response.StatusCode == http.StatusServiceUnavailable) {
		failure.retryAfter = webdavRetryAfter(response.Header.Get("Retry-After"), time.Now())
	}
	return err
}

func webdavRetryAfter(value string, now time.Time) time.Duration {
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
		if err != nil || seconds > uint64(maxWebDAVRetryAfter/time.Second) {
			return maxWebDAVRetryAfter
		}
		return time.Duration(seconds) * time.Second
	}
	if when, err := http.ParseTime(value); err == nil {
		return min(maxWebDAVRetryAfter, max(0, when.Sub(now)))
	}
	return 0
}
