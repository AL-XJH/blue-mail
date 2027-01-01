package storage

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"
	"testing"
)

type driveQuotaResponseBody struct {
	io.Reader
	read, closes int
	failure      error
}

func (r *driveQuotaResponseBody) Read(p []byte) (int, error) {
	n, err := r.Reader.Read(p)
	r.read += n
	if err == io.EOF && r.failure != nil {
		err = r.failure
	}
	return n, err
}

func (r *driveQuotaResponseBody) Close() error {
	r.closes++
	return nil
}

func TestDriveQuotaResponseBounds(t *testing.T) {
	const quota = `{"error":{"errors":[{"reason":"rateLimitExceeded"}]}}`
	const maxResponse = 64 << 10
	for _, tc := range []struct {
		name, body string
		failure    error
		retry      bool
		code       string
	}{
		{name: "exact response limit", body: quota + strings.Repeat(" ", maxResponse-len(quota)), retry: true},
		{name: "over response limit", body: quota + strings.Repeat(" ", maxResponse+1-len(quota))},
		{name: "large response", body: quota + strings.Repeat(" ", 2*maxResponse)},
		{name: "second reason", body: `{"error":{"errors":[{"reason":"other"},{"reason":"userRateLimitExceeded"}]}}`, retry: true},
		{name: "storage quota", body: `{"error":{"errors":[{"reason":"storageQuotaExceeded"}]}}`},
		{name: "daily quota", body: `{"error":{"errors":[{"reason":"dailyLimitExceeded"}]}}`},
		{name: "unknown reason", body: `{"error":{"errors":[{"reason":"other"}]}}`},
		{name: "message only", body: `{"error":{"message":"rateLimitExceeded"}}`},
		{name: "wrong envelope", body: `{"errors":[{"reason":"rateLimitExceeded"}]}`},
		{name: "wrong type", body: `{"error":{"errors":[{"reason":["rateLimitExceeded"]}]}}`},
		{name: "empty body"},
		{name: "empty object", body: `{}`},
		{name: "null", body: `null`},
		{name: "malformed", body: `{`},
		{name: "trailing JSON", body: quota + `{}`},
		{name: "trailing text", body: quota + `trailing`},
		{name: "partial response", body: quota[:len(quota)/2], failure: io.ErrUnexpectedEOF, retry: true, code: "network_error"},
		{name: "read failure after quota", body: quota, failure: io.ErrUnexpectedEOF, retry: true, code: "network_error"},
		{name: "attempt timeout", body: quota[:len(quota)/2], failure: context.DeadlineExceeded, retry: true, code: "timeout"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body := &driveQuotaResponseBody{Reader: strings.NewReader(tc.body), failure: tc.failure}
			err := driveResponseError(&http.Response{StatusCode: http.StatusForbidden, Body: body})
			var failure *uploadError
			wantCode := statusError(http.StatusForbidden).Error()
			if tc.retry {
				wantCode = "remote_temporary_error"
			}
			if tc.code != "" {
				wantCode = tc.code
			}
			if !errors.As(err, &failure) || failure.code != wantCode || failure.retry != tc.retry {
				t.Fatalf("unexpected response classification: %+v", err)
			}
			if body.closes != 1 || body.read != min(len(tc.body), maxResponse+1) {
				t.Errorf("response reads=%d closes=%d", body.read, body.closes)
			}
		})
	}
}

func TestDriveQuotaOtherStatuses(t *testing.T) {
	for _, status := range []int{400, 404, 408, 409, 412, 429, 500, 503} {
		t.Run(strconv.Itoa(status), func(t *testing.T) {
			body := &driveQuotaResponseBody{Reader: strings.NewReader(`{"error":{"errors":[{"reason":"rateLimitExceeded"}]}}`)}
			err := driveResponseError(&http.Response{StatusCode: status, Body: body})
			var failure, original *uploadError
			if !errors.As(err, &failure) || !errors.As(statusError(status), &original) || *failure != *original {
				t.Errorf("status classification changed: %+v", err)
			}
			if body.read != 0 || body.closes != 1 {
				t.Errorf("response reads=%d closes=%d", body.read, body.closes)
			}
		})
	}
}
