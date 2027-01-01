package storage

import "net/http"

// Drive uses 403 for temporary request quotas as well. Read its bounded JSON
// envelope before falling back to the shared status classification.
func driveResponseError(response *http.Response) error {
	if response.StatusCode == http.StatusForbidden {
		var result struct {
			Error struct {
				Errors []struct {
					Reason string `json:"reason"`
				} `json:"errors"`
			} `json:"error"`
		}
		if err := driveJSON(response, &result); err == nil {
			for _, detail := range result.Error.Errors {
				if detail.Reason == "rateLimitExceeded" || detail.Reason == "userRateLimitExceeded" {
					return &uploadError{code: "remote_temporary_error", retry: true}
				}
			}
		}
	} else {
		response.Body.Close()
	}
	return statusError(response.StatusCode)
}
