package storage

import (
	"bytes"
	"context"
	"crypto/md5"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

type driveQuotaStats struct {
	calls                     map[string]int
	failures, closes, uploads int
	objects                   map[string][]byte
}

func (s *driveQuotaStats) String() string {
	return fmt.Sprintf("calls=%v failures=%d closes=%d uploads=%d objects=%d", s.calls, s.failures, s.closes, s.uploads, len(s.objects))
}

// Run the real upload loop against a provider that rejects a selected stage
// before applying it. The finalize case also exercises a fully received upload
// whose completion metadata is not yet available.
func quotaDriveUpload(t *testing.T, ctx context.Context, opts Options, phase string, reject func(*http.Request) io.Reader) (Report, error, *driveQuotaStats) {
	t.Helper()
	return retryDriveResponseUpload(t, ctx, opts, phase, func(req *http.Request) (int, http.Header, io.Reader) {
		return http.StatusForbidden, nil, reject(req)
	})
}

func retryDriveResponseUpload(t *testing.T, ctx context.Context, opts Options, phase string, reject func(*http.Request) (int, http.Header, io.Reader)) (Report, error, *driveQuotaStats) {
	t.Helper()
	file, receipt, data := fixture(t)
	d := driveDestination("quota")
	stats := &driveQuotaStats{calls: make(map[string]int), objects: make(map[string][]byte)}
	var metadata struct {
		driveUploadMetadata
		ID string
	}
	var pending []byte
	var fullRangeReported bool
	result := func() []byte {
		digest := md5.Sum(data)
		encoded, err := json.Marshal(driveTransferResult{
			ID: metadata.ID, Size: strconv.Itoa(len(data)), MD5: hex.EncodeToString(digest[:]),
			Parents: metadata.Parents, AppProperties: metadata.AppProperties,
		})
		if err != nil {
			t.Fatal(err)
		}
		return encoded
	}
	client := &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
		var requestBody []byte
		if req.Body != nil {
			var err error
			requestBody, err = io.ReadAll(req.Body)
			req.Body.Close()
			if err != nil {
				return nil, err
			}
		}
		var stage string
		switch {
		case req.Method == http.MethodGet && req.URL.Path == "/drive/v3/files/generateIds":
			stage = "generate"
		case req.Method == http.MethodPost && req.URL.Path == "/upload/drive/v3/files":
			stage = "session"
		case req.Method == http.MethodPut && req.ContentLength == 0:
			stage = "status"
			if phase == "finalize" && fullRangeReported {
				stage = "finalize"
			}
		case req.Method == http.MethodPut:
			stage = "chunk"
		case req.Method == http.MethodGet && strings.HasPrefix(req.URL.Path, "/drive/v3/files/"):
			stage = "metadata"
			if req.URL.Query().Get("alt") == "media" {
				stage = "media"
			}
		default:
			t.Errorf("unexpected request: %s %s", req.Method, req.URL.Path)
		}
		stats.calls[stage]++
		if stage == phase {
			if status, header, body := reject(req); body != nil {
				stats.failures++
				return &http.Response{StatusCode: status, Header: header, Request: req,
					Body: &driveJSONRetryBody{Reader: body, closes: &stats.closes}}, nil
			}
		}
		status := http.StatusOK
		header := make(http.Header)
		var payload []byte
		switch stage {
		case "generate":
			payload, _ = json.Marshal(map[string]any{"ids": []string{"quota-file-" + strconv.Itoa(stats.calls[stage])}})
		case "session":
			metadata.ID = ""
			if err := json.Unmarshal(requestBody, &metadata); err != nil {
				return nil, err
			}
			if metadata.ID == "" {
				metadata.ID = "legacy-file-" + strconv.Itoa(stats.calls[stage])
			}
			header.Set("Location", driveUploadEndpoint+"?upload_id=quota-session-"+strconv.Itoa(stats.calls[stage]))
		case "status":
			status = 308
			if pending != nil {
				header.Set("Range", fmt.Sprintf("bytes=0-%d", len(pending)-1))
				fullRangeReported = true
			}
		case "finalize":
			stats.objects[metadata.ID] = pending
			payload = result()
		case "chunk":
			if !bytes.Equal(requestBody, data) {
				t.Error("uploaded bytes differ from source")
			}
			stats.uploads++
			pending = requestBody
			if phase == "finalize" {
				status = 308
				header.Set("Range", fmt.Sprintf("bytes=0-%d", len(data)-1))
			} else {
				stats.objects[metadata.ID] = pending
				payload = result()
			}
		case "metadata", "media":
			if _, ok := stats.objects[metadata.ID]; !ok {
				status = http.StatusNotFound
			} else if stage == "media" {
				payload = stats.objects[metadata.ID]
			} else {
				payload = result()
			}
		}
		return &http.Response{StatusCode: status, Header: header, Body: io.NopCloser(bytes.NewReader(payload)), Request: req}, nil
	})}
	report, err := upload(ctx, file, receipt, Config{Version: 1, Destinations: []Destination{d}}, opts, func(Destination) (uploader, error) {
		return &driveUploader{client: client, folder: d.Drive.FolderID, destination: d.ID, config: d, binding: "quota-test", cleanup: func() {}}, nil
	})
	return report, err, stats
}

func driveQuotaFailureBody(req *http.Request, mode string) io.Reader {
	if mode == "unexpected EOF" || mode == "attempt timeout" {
		return driveJSONReadError{Reader: strings.NewReader(`{"error":{"errors":[`), fail: func() error {
			if mode == "attempt timeout" {
				<-req.Context().Done()
				return req.Context().Err()
			}
			return io.ErrUnexpectedEOF
		}}
	}
	return strings.NewReader(fmt.Sprintf(`{"error":{"errors":[{"reason":%q}]}}`, mode))
}

func TestDriveQuotaRetryRecovery(t *testing.T) {
	for _, resumable := range []bool{false, true} {
		phases := []string{"session", "chunk"}
		if resumable {
			phases = []string{"generate", "session", "status", "chunk", "finalize", "metadata", "media"}
		}
		for _, phase := range phases {
			for _, reason := range []string{"rateLimitExceeded", "userRateLimitExceeded", "unexpected EOF", "attempt timeout"} {
				t.Run(fmt.Sprintf("resumable=%v/%s/%s", resumable, phase, reason), func(t *testing.T) {
					synctest.Test(t, func(t *testing.T) {
						start := time.Now()
						opts := DefaultOptions()
						opts.AttemptTimeout = 5 * time.Second
						store := &retryCheckpointStore{}
						if resumable {
							opts.Checkpoints = store
						}
						failed := false
						report, err, stats := quotaDriveUpload(t, t.Context(), opts, phase, func(req *http.Request) io.Reader {
							if failed {
								return nil
							}
							failed = true
							return driveQuotaFailureBody(req, reason)
						})
						if err != nil || len(report.Destinations) != 1 {
							t.Fatalf("upload did not recover: report=%+v err=%v stats=%s", report, err, stats)
						}
						wantAttempts := 2
						wait := time.Second
						if phase == "finalize" {
							wantAttempts, wait = 3, 3*time.Second
						}
						if reason == "attempt timeout" {
							wait += opts.AttemptTimeout
						}
						result := report.Destinations[0]
						if result.State != "succeeded" || result.Attempts != wantAttempts || result.ErrorCode != "" || result.CompletedAt == nil || stats.failures != 1 || stats.closes != 1 || stats.uploads != 1 || len(stats.objects) != 1 {
							t.Fatalf("incorrect recovery: result=%+v stats=%s", result, stats)
						}
						if _, ok := stats.objects[result.ObjectKey]; !ok {
							t.Errorf("completed object missing: %q", result.ObjectKey)
						}
						wantIDs, wantSessions := 0, 2
						if resumable {
							wantIDs, wantSessions = 1, 1
							if phase == "generate" {
								wantIDs = 2
							}
							if phase == "session" {
								wantSessions = 2
							}
						}
						if stats.calls["generate"] != wantIDs || stats.calls["session"] != wantSessions {
							t.Errorf("unexpected ID or session recreation: %s", stats)
						}
						if resumable && (store.state == nil || store.state.Phase != "completed" || store.state.FileID != result.ObjectKey || store.state.ObjectKey != result.ObjectKey) {
							t.Errorf("checkpoint not completed: %+v", store.state)
						}
						if elapsed := time.Since(start); elapsed < wait || elapsed > wait+time.Duration(wantAttempts-1)*255*time.Millisecond {
							t.Errorf("retry elapsed=%v want between %v and %v", elapsed, wait, wait+time.Duration(wantAttempts-1)*255*time.Millisecond)
						}
					})
				})
			}
		}
	}
}

func TestDriveQuotaPermanentFailure(t *testing.T) {
	for _, resumable := range []bool{false, true} {
		for _, response := range []string{
			`{"error":{"errors":[{"reason":"storageQuotaExceeded"}]}}`,
			`{"error":{"errors":[{"reason":"dailyLimitExceeded"}]}}`,
			`{"error":{"errors":[{"reason":"other"}]}}`,
			`{"error":{"message":"rateLimitExceeded"}}`,
			`{`, `{}`,
		} {
			t.Run(fmt.Sprintf("resumable=%v/%s", resumable, response), func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					start := time.Now()
					opts := DefaultOptions()
					phase := "session"
					if resumable {
						opts.Checkpoints = &retryCheckpointStore{}
						phase = "generate"
					}
					report, err, stats := quotaDriveUpload(t, t.Context(), opts, phase, func(*http.Request) io.Reader { return strings.NewReader(response) })
					if !errors.Is(err, ErrPartialFailure) || len(report.Destinations) != 1 {
						t.Fatalf("unexpected result: %+v %v", report, err)
					}
					result := report.Destinations[0]
					if result.State != "failed" || result.ErrorCode != statusError(http.StatusForbidden).Error() || result.Attempts != 1 || result.ObjectKey != "" || result.CompletedAt != nil || stats.failures != 1 || stats.closes != 1 || stats.uploads != 0 || len(stats.objects) != 0 || time.Since(start) != 0 {
						t.Fatalf("permanent failure was retried or accepted: result=%+v stats=%s", result, stats)
					}
				})
			})
		}
	}
}

func TestDriveQuotaRetryAttemptsAndCancellation(t *testing.T) {
	for _, resumable := range []bool{false, true} {
		for _, failureMode := range []string{"rateLimitExceeded", "unexpected EOF", "attempt timeout"} {
			for _, mode := range []string{"one attempt", "three attempts", "cancel", "deadline"} {
				t.Run(fmt.Sprintf("resumable=%v/%s/%s", resumable, failureMode, mode), func(t *testing.T) {
					synctest.Test(t, func(t *testing.T) {
						opts := DefaultOptions()
						opts.AttemptTimeout = 5 * time.Second
						phase := "session"
						if resumable {
							opts.Checkpoints = &retryCheckpointStore{}
							phase = "generate"
						}
						ctx := t.Context()
						wantAttempts, wantState, wantCode := 3, "failed", "remote_temporary_error"
						switch failureMode {
						case "unexpected EOF":
							wantCode = "network_error"
						case "attempt timeout":
							wantCode = "timeout"
						}
						switch mode {
						case "one attempt":
							opts.Attempts, wantAttempts = 1, 1
						case "cancel":
							var cancel context.CancelFunc
							ctx, cancel = context.WithCancel(ctx)
							defer cancel()
							timer := time.AfterFunc(500*time.Millisecond, cancel)
							defer timer.Stop()
							wantAttempts, wantState, wantCode = 1, "cancelled", "cancelled"
						case "deadline":
							var cancel context.CancelFunc
							ctx, cancel = context.WithTimeout(ctx, 500*time.Millisecond)
							defer cancel()
							wantAttempts, wantState, wantCode = 1, "cancelled", "cancelled"
						}
						report, err, stats := quotaDriveUpload(t, ctx, opts, phase, func(req *http.Request) io.Reader {
							return driveQuotaFailureBody(req, failureMode)
						})
						if !errors.Is(err, ErrPartialFailure) || len(report.Destinations) != 1 {
							t.Fatalf("unexpected result: %+v %v", report, err)
						}
						result := report.Destinations[0]
						if result.State != wantState || result.ErrorCode != wantCode || result.Attempts != wantAttempts || result.ObjectKey != "" || result.CompletedAt != nil || stats.failures != wantAttempts || stats.closes != wantAttempts || stats.uploads != 0 || len(stats.objects) != 0 {
							t.Fatalf("incorrect retry limit or cancellation: result=%+v stats=%s", result, stats)
						}
					})
				})
			}
		}
	}
}
