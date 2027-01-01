package storage

import (
	"net/http"
	"time"
)

func webdavResponseError(response *http.Response) error {
	err := statusError(response.StatusCode)
	if failure, ok := err.(*uploadError); ok && (response.StatusCode == http.StatusTooManyRequests || response.StatusCode == http.StatusServiceUnavailable) {
		failure.retryAfter = parseRetryAfter(response.Header.Get("Retry-After"), time.Now())
	}
	return err
}
