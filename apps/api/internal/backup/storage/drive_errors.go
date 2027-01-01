package storage

import (
	"errors"
	"net/http"
	"time"
)

// Drive uses 403 for temporary request quotas as well. Read its bounded JSON
// envelope before falling back to the shared status classification.
func driveResponseError(response *http.Response) error {
	err := statusError(response.StatusCode)
	if response.StatusCode == http.StatusForbidden {
		var result struct {
			Error struct {
				Errors []struct {
					Reason string `json:"reason"`
				} `json:"errors"`
			} `json:"error"`
		}
		if readErr := driveJSON(response, &result); readErr != nil {
			// A transient body read must remain eligible for upload retries.
			var failure *uploadError
			if errors.As(readErr, &failure) && failure.retry {
				err = readErr
			}
		} else {
			for _, detail := range result.Error.Errors {
				if detail.Reason == "rateLimitExceeded" || detail.Reason == "userRateLimitExceeded" {
					err = &uploadError{code: "remote_temporary_error", retry: true}
					break
				}
			}
		}
	} else {
		response.Body.Close()
	}
	var failure *uploadError
	if errors.As(err, &failure) && failure.retry {
		failure.retryAfter = parseRetryAfter(response.Header.Get("Retry-After"), time.Now())
	}
	return err
}
