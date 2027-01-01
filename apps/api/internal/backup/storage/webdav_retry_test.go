package storage

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

type retryCheckpointStore struct {
	state *Checkpoint
}

func (s *retryCheckpointStore) Load(context.Context, string) (*Checkpoint, error) {
	if s.state == nil {
		return nil, nil
	}
	copy := *s.state
	return &copy, nil
}

func (s *retryCheckpointStore) Save(_ context.Context, _ string, state Checkpoint) error {
	s.state = &state
	return nil
}

// Use the real upload loop and WebDAV adapter with an in-process HTTP transport.
// All retries run on synctest's clock, including minute-long recovery windows.
func retryWebDAVUpload(t *testing.T, opts Options, ctx context.Context, respond func(*http.Request, []byte) (int, string, []byte)) (Report, error) {
	t.Helper()
	file, receipt, data := fixture(t)
	d := davDestination("retry")
	base, err := url.Parse(d.WebDAV.URL)
	if err != nil {
		t.Fatal(err)
	}
	client := &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
		if req.Body != nil {
			body, err := io.ReadAll(req.Body)
			req.Body.Close()
			if err != nil || !bytes.Equal(body, data) {
				t.Errorf("uploaded body differs: %v", err)
			}
		}
		status, after, body := respond(req, data)
		header := make(http.Header)
		header.Set("Retry-After", after)
		return &http.Response{StatusCode: status, Header: header, Body: io.NopCloser(bytes.NewReader(body)), Request: req}, nil
	})}
	return upload(ctx, file, receipt, Config{Version: 1, Destinations: []Destination{d}}, opts, func(Destination) (uploader, error) {
		return &webdavUploader{client: client, base: base, cleanup: func() {}, destination: d, binding: "retry-test"}, nil
	})
}

func TestWebDAVRetryAfterRecovery(t *testing.T) {
	for _, phase := range []string{"put", "resume-put", "resume-verify"} {
		for _, status := range []int{http.StatusTooManyRequests, http.StatusServiceUnavailable} {
			for _, date := range []bool{false, true} {
				t.Run(phase+"/"+http.StatusText(status)+"/date="+map[bool]string{false: "false", true: "true"}[date], func(t *testing.T) {
					synctest.Test(t, func(t *testing.T) {
						start := time.Now()
						recoverAt := start.Add(time.Minute)
						opts := DefaultOptions()
						// Waiting must not consume the next upload attempt's budget.
						opts.AttemptTimeout = 5 * time.Second
						store := &retryCheckpointStore{}
						if phase != "put" {
							opts.Checkpoints = store
						}
						objects := make(map[string][]byte)
						failures, puts := 0, 0
						report, err := retryWebDAVUpload(t, opts, t.Context(), func(req *http.Request, data []byte) (int, string, []byte) {
							failMethod := http.MethodPut
							if phase == "resume-verify" {
								failMethod = http.MethodGet
							}
							if req.Method == failMethod && time.Now().Before(recoverAt) {
								failures++
								after := "60"
								if date {
									after = recoverAt.Format(http.TimeFormat)
								}
								return status, after, nil
							}
							if req.Method == http.MethodPut {
								puts++
								objects[req.URL.Path] = data
								return http.StatusCreated, "", nil
							}
							if body, ok := objects[req.URL.Path]; ok {
								return http.StatusOK, "", body
							}
							return http.StatusNotFound, "", nil
						})
						if err != nil || len(report.Destinations) != 1 {
							t.Fatalf("upload before recovery: report=%+v err=%v elapsed=%v failures=%d", report, err, time.Since(start), failures)
						}
						result := report.Destinations[0]
						if result.State != "succeeded" || result.Attempts != 2 || result.ErrorCode != "" || result.CompletedAt == nil || time.Since(start) != time.Minute || failures != 1 || puts != 1 || len(objects) != 1 {
							t.Fatalf("incorrect recovery: result=%+v elapsed=%v failures=%d puts=%d objects=%d", result, time.Since(start), failures, puts, len(objects))
						}
						if phase != "put" && (store.state == nil || store.state.Phase != "completed" || store.state.ObjectKey != result.ObjectKey) {
							t.Fatalf("checkpoint not completed: %+v", store.state)
						}
					})
				})
			}
		}
	}
}

func TestWebDAVRetryAfterFallbackAndLimit(t *testing.T) {
	for _, tc := range []struct {
		name, header string
		status       int
		wait         time.Duration
	}{
		{"missing", "", 429, 0},
		{"zero", "0", 429, 0},
		{"negative", "-60", 429, 0},
		{"fraction", "1.5", 429, 0},
		{"invalid", "later", 503, 0},
		{"past date", "Sat, 01 Jan 2000 00:00:00 GMT", 503, 0},
		{"shorter than backoff", "1", 429, 0},
		{"whitespace", " 60 ", 429, time.Minute},
		{"seconds cap", "3600", 503, 5 * time.Minute},
		{"large seconds", "18446744073709551615", 429, 5 * time.Minute},
		{"overflow seconds", strings.Repeat("9", 40), 429, 5 * time.Minute},
		{"date cap", "Fri, 31 Dec 9999 23:59:59 GMT", 503, 5 * time.Minute},
		{"other retry status", "60", 500, 0},
		{"terminal status", "60", 404, -1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				start := time.Now()
				calls := 0
				report, err := retryWebDAVUpload(t, DefaultOptions(), t.Context(), func(*http.Request, []byte) (int, string, []byte) {
					calls++
					if calls == 1 {
						return tc.status, tc.header, nil
					}
					return http.StatusCreated, "", nil
				})
				if tc.wait < 0 {
					if !errors.Is(err, ErrPartialFailure) || calls != 1 || time.Since(start) != 0 {
						t.Fatalf("terminal response retried: %+v %v calls=%d elapsed=%v", report, err, calls, time.Since(start))
					}
					return
				}
				if err != nil || calls != 2 || report.Destinations[0].State != "succeeded" {
					t.Fatalf("retry failed: %+v %v calls=%d", report, err, calls)
				}
				if elapsed := time.Since(start); tc.wait > 0 && elapsed != tc.wait || tc.wait == 0 && (elapsed < time.Second || elapsed > time.Second+255*time.Millisecond) {
					t.Fatalf("wait=%v want=%v (zero means original backoff)", elapsed, tc.wait)
				}
			})
		})
	}
}

func TestWebDAVRetryAfterCancellationAndAttempts(t *testing.T) {
	for _, mode := range []string{"cancel", "deadline", "one attempt", "three attempts"} {
		t.Run(mode, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				start := time.Now()
				ctx := t.Context()
				opts := DefaultOptions()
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
				calls := 0
				report, err := retryWebDAVUpload(t, opts, ctx, func(*http.Request, []byte) (int, string, []byte) {
					calls++
					return http.StatusServiceUnavailable, "60", nil
				})
				if !errors.Is(err, ErrPartialFailure) || len(report.Destinations) != 1 {
					t.Fatalf("unexpected report: %+v %v", report, err)
				}
				result := report.Destinations[0]
				if calls != wantCalls || result.Attempts != wantCalls || result.State != wantState || result.CompletedAt != nil || result.ObjectKey != "" || time.Since(start) != wantWait {
					t.Fatalf("result=%+v calls=%d elapsed=%v want calls=%d state=%s elapsed=%v", result, calls, time.Since(start), wantCalls, wantState, wantWait)
				}
				if wantState == "cancelled" && result.ErrorCode != "cancelled" || wantState == "failed" && result.ErrorCode != "remote_temporary_error" {
					t.Fatalf("incorrect error code: %+v", result)
				}
			})
		})
	}
}
