package storage

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

const driveRetryQuotaBody = `{"error":{"errors":[{"reason":"rateLimitExceeded"}]}}`

func TestDriveRetryAfterRecovery(t *testing.T) {
	for _, resumable := range []bool{false, true} {
		phases := []string{"session", "chunk"}
		if resumable {
			phases = []string{"generate", "session", "status", "chunk", "finalize", "metadata", "media"}
		}
		for _, phase := range phases {
			for _, status := range []int{http.StatusForbidden, http.StatusTooManyRequests, http.StatusServiceUnavailable} {
				for _, date := range []bool{false, true} {
					t.Run(fmt.Sprintf("resumable=%v/%s/status=%d/date=%v", resumable, phase, status, date), func(t *testing.T) {
						synctest.Test(t, func(t *testing.T) {
							opts := DefaultOptions()
							// Provider waits must not consume the next attempt's timeout.
							opts.AttemptTimeout = 5 * time.Second
							store := &retryCheckpointStore{}
							if resumable {
								opts.Checkpoints = store
							}
							var recoverAt time.Time
							report, err, stats := retryDriveResponseUpload(t, t.Context(), opts, phase, func(*http.Request) (int, http.Header, io.Reader) {
								if recoverAt.IsZero() {
									recoverAt = time.Now().Add(time.Minute)
									if date {
										recoverAt = recoverAt.Truncate(time.Second)
									}
								}
								if !time.Now().Before(recoverAt) {
									return 0, nil, nil
								}
								after := "60"
								if date {
									after = recoverAt.Format(http.TimeFormat)
								}
								return status, http.Header{"Retry-After": []string{after}}, strings.NewReader(driveRetryQuotaBody)
							})
							if err != nil || len(report.Destinations) != 1 {
								t.Fatalf("upload did not recover: report=%+v err=%v stats=%s", report, err, stats)
							}
							result := report.Destinations[0]
							wantAttempts := 2
							if phase == "finalize" {
								wantAttempts = 3
							}
							if result.State != "succeeded" || result.Attempts != wantAttempts || result.CompletedAt == nil || result.ErrorCode != "" || !time.Now().Equal(recoverAt) || stats.failures != 1 || stats.closes != 1 || stats.uploads != 1 || len(stats.objects) != 1 {
								t.Fatalf("incorrect recovery: result=%+v stats=%s now=%v recoverAt=%v", result, stats, time.Now(), recoverAt)
							}
							if _, ok := stats.objects[result.ObjectKey]; !ok {
								t.Errorf("completed object missing: %q", result.ObjectKey)
							}
							if resumable && (store.state == nil || store.state.Phase != "completed" || store.state.FileID != result.ObjectKey || store.state.ObjectKey != result.ObjectKey) {
								t.Errorf("checkpoint not completed: %+v", store.state)
							}
						})
					})
				}
			}
		}
	}
}

func TestDriveRetryAfterFallbackAndLimit(t *testing.T) {
	for _, tc := range []struct {
		name, header, body string
		status             int
		wait               time.Duration
	}{
		{name: "missing", status: 429},
		{name: "zero", header: "0", status: 429},
		{name: "invalid", header: "later", status: 503},
		{name: "past date", header: "Sat, 01 Jan 2000 00:00:00 GMT", status: 503},
		{name: "shorter than backoff", header: "1", status: 429},
		{name: "whitespace", header: " 60 ", status: 429, wait: time.Minute},
		{name: "seconds cap", header: "3600", status: 503, wait: 5 * time.Minute},
		{name: "overflow seconds", header: strings.Repeat("9", 40), status: 429, wait: 5 * time.Minute},
		{name: "date cap", header: "Fri, 31 Dec 9999 23:59:59 GMT", status: 503, wait: 5 * time.Minute},
		{name: "other temporary status", header: "60", status: 500, wait: time.Minute},
		{name: "second quota reason", header: "60", body: `{"error":{"errors":[{"reason":"userRateLimitExceeded"}]}}`, status: 403, wait: time.Minute},
		{name: "terminal status", header: "60", status: 404, wait: -1},
		{name: "nonquota forbidden", header: "60", body: `{}`, status: 403, wait: -1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				start := time.Now()
				calls := 0
				report, err, stats := retryDriveResponseUpload(t, t.Context(), DefaultOptions(), "session", func(*http.Request) (int, http.Header, io.Reader) {
					calls++
					if calls > 1 {
						return 0, nil, nil
					}
					body := tc.body
					if body == "" {
						body = driveRetryQuotaBody
					}
					return tc.status, http.Header{"Retry-After": []string{tc.header}}, strings.NewReader(body)
				})
				if tc.wait < 0 {
					if !errors.Is(err, ErrPartialFailure) || calls != 1 || stats.uploads != 0 || len(stats.objects) != 0 || time.Since(start) != 0 || report.Destinations[0].Attempts != 1 {
						t.Fatalf("terminal response retried: report=%+v err=%v stats=%s elapsed=%v", report, err, stats, time.Since(start))
					}
				} else {
					if err != nil || calls != 2 || report.Destinations[0].State != "succeeded" || stats.uploads != 1 || len(stats.objects) != 1 {
						t.Fatalf("retry failed: report=%+v err=%v stats=%s", report, err, stats)
					}
					if elapsed := time.Since(start); tc.wait > 0 && elapsed != tc.wait || tc.wait == 0 && (elapsed < time.Second || elapsed > time.Second+255*time.Millisecond) {
						t.Errorf("wait=%v want=%v (zero means original backoff)", elapsed, tc.wait)
					}
				}
				if stats.failures != 1 || stats.closes != 1 {
					t.Errorf("response close count differs: %s", stats)
				}
			})
		})
	}
}

func TestDriveRetryAfterCancellationAndAttempts(t *testing.T) {
	for _, resumable := range []bool{false, true} {
		for _, mode := range []string{"cancel", "deadline", "one attempt", "three attempts"} {
			t.Run(fmt.Sprintf("resumable=%v/%s", resumable, mode), func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					start := time.Now()
					ctx := t.Context()
					opts := DefaultOptions()
					phase := "session"
					if resumable {
						opts.Checkpoints = &retryCheckpointStore{}
						phase = "generate"
					}
					wantCalls, wantWait, wantState := 3, 2*time.Minute, "failed"
					switch mode {
					case "cancel":
						var cancel context.CancelFunc
						ctx, cancel = context.WithCancel(ctx)
						defer cancel()
						timer := time.AfterFunc(10*time.Second, cancel)
						defer timer.Stop()
						wantCalls, wantWait, wantState = 1, 10*time.Second, "cancelled"
					case "deadline":
						var cancel context.CancelFunc
						ctx, cancel = context.WithTimeout(ctx, 30*time.Second)
						defer cancel()
						wantCalls, wantWait, wantState = 1, 30*time.Second, "cancelled"
					case "one attempt":
						opts.Attempts = 1
						wantCalls, wantWait = 1, 0
					}
					report, err, stats := retryDriveResponseUpload(t, ctx, opts, phase, func(*http.Request) (int, http.Header, io.Reader) {
						return http.StatusServiceUnavailable, http.Header{"Retry-After": []string{"60"}}, strings.NewReader("")
					})
					if !errors.Is(err, ErrPartialFailure) || len(report.Destinations) != 1 {
						t.Fatalf("unexpected report: %+v %v", report, err)
					}
					result := report.Destinations[0]
					if result.Attempts != wantCalls || result.State != wantState || result.CompletedAt != nil || result.ObjectKey != "" || stats.failures != wantCalls || stats.closes != wantCalls || stats.uploads != 0 || len(stats.objects) != 0 || time.Since(start) != wantWait {
						t.Fatalf("result=%+v stats=%s elapsed=%v want calls=%d state=%s elapsed=%v", result, stats, time.Since(start), wantCalls, wantState, wantWait)
					}
					wantCode := "remote_temporary_error"
					if wantState == "cancelled" {
						wantCode = "cancelled"
					}
					if result.ErrorCode != wantCode {
						t.Errorf("error code=%q want=%q", result.ErrorCode, wantCode)
					}
				})
			})
		}
	}
}
