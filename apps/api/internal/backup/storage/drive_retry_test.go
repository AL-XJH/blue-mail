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

type driveJSONReadError struct {
	io.Reader
	fail func() error
}

func (r driveJSONReadError) Read(p []byte) (int, error) {
	n, err := r.Reader.Read(p)
	if err == io.EOF {
		err = r.fail()
	}
	return n, err
}

type driveJSONRetryBody struct {
	io.Reader
	closes *int
}

func (r *driveJSONRetryBody) Close() error {
	*r.closes++
	return nil
}

type driveJSONRetryStats struct {
	ids, sessions, puts, failures, closes int
	objects                               map[string][]byte
}

func (s *driveJSONRetryStats) String() string {
	return fmt.Sprintf("ids=%d sessions=%d puts=%d failures=%d closes=%d objects=%d", s.ids, s.sessions, s.puts, s.failures, s.closes, len(s.objects))
}

// Exercise the real upload loop and both Drive adapters on synctest's clock.
func retryDriveJSONUpload(t *testing.T, ctx context.Context, opts Options, phase string, replace func(*http.Request, []byte) io.Reader) (Report, error, *driveJSONRetryStats) {
	t.Helper()
	file, receipt, data := fixture(t)
	d := driveDestination("retry")
	stats := &driveJSONRetryStats{objects: make(map[string][]byte)}
	var metadata struct {
		driveUploadMetadata
		ID string
	}
	client := &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
		header := make(http.Header)
		status, stage := http.StatusOK, ""
		var payload []byte
		result := func() []byte {
			digest := md5.Sum(data)
			encoded, _ := json.Marshal(driveTransferResult{
				ID: metadata.ID, Size: strconv.Itoa(len(data)), MD5: hex.EncodeToString(digest[:]),
				Parents: metadata.Parents, AppProperties: metadata.AppProperties,
			})
			return encoded
		}
		switch {
		case req.Method == http.MethodGet && req.URL.Path == "/drive/v3/files/generateIds":
			stats.ids++
			stage = "generate"
			payload, _ = json.Marshal(map[string]any{"ids": []string{"reserved-file-" + strconv.Itoa(stats.ids)}})
		case req.Method == http.MethodPost && req.URL.Path == "/upload/drive/v3/files":
			metadata.ID = ""
			err := json.NewDecoder(req.Body).Decode(&metadata)
			req.Body.Close()
			if err != nil {
				return nil, err
			}
			stats.sessions++
			if metadata.ID == "" {
				metadata.ID = "legacy-file-" + strconv.Itoa(stats.sessions)
			}
			header.Set("Location", driveUploadEndpoint+"?upload_id=session-"+strconv.Itoa(stats.sessions))
		case req.Method == http.MethodPut && req.ContentLength == 0:
			if _, ok := stats.objects[metadata.ID]; ok {
				payload, stage = result(), "completion"
			} else {
				status = 308
			}
		case req.Method == http.MethodPut:
			body, err := io.ReadAll(req.Body)
			req.Body.Close()
			if err != nil || !bytes.Equal(body, data) {
				t.Errorf("uploaded data differs: %v", err)
			}
			stats.puts++
			stats.objects[metadata.ID] = body
			payload, stage = result(), "completion"
		case req.Method == http.MethodGet && req.URL.Path == "/drive/v3/files/"+metadata.ID:
			if req.URL.Query().Get("alt") == "media" {
				payload = stats.objects[metadata.ID]
			} else {
				payload, stage = result(), "verification"
			}
		default:
			t.Errorf("unexpected request: %s %s", req.Method, req.URL.Path)
			status = http.StatusBadRequest
		}
		var body io.ReadCloser = io.NopCloser(bytes.NewReader(payload))
		if stage == phase || phase == "put" && stage == "completion" {
			if faultyBody := replace(req, payload); faultyBody != nil {
				stats.failures++
				body = &driveJSONRetryBody{Reader: faultyBody, closes: &stats.closes}
			}
		}
		return &http.Response{StatusCode: status, Header: header, Body: body, Request: req}, nil
	})}
	report, err := upload(ctx, file, receipt, Config{Version: 1, Destinations: []Destination{d}}, opts, func(Destination) (uploader, error) {
		return &driveUploader{client: client, folder: d.Drive.FolderID, destination: d.ID, config: d, binding: "read-retry-test", cleanup: func() {}}, nil
	})
	return report, err, stats
}

func TestDriveJSONReadFailureRecovery(t *testing.T) {
	for _, phase := range []string{"put", "generate", "completion", "verification"} {
		for _, mode := range []string{"unexpected EOF", "attempt timeout"} {
			t.Run(phase+"/"+mode, func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					start := time.Now()
					opts := DefaultOptions()
					opts.AttemptTimeout = 5 * time.Second
					store := &retryCheckpointStore{}
					if phase != "put" {
						opts.Checkpoints = store
					}
					failed := false
					report, err, stats := retryDriveJSONUpload(t, t.Context(), opts, phase, func(req *http.Request, payload []byte) io.Reader {
						if failed {
							return nil
						}
						failed = true
						return driveJSONReadError{Reader: bytes.NewReader(payload[:len(payload)/2]), fail: func() error {
							if mode == "attempt timeout" {
								<-req.Context().Done()
								return req.Context().Err()
							}
							return io.ErrUnexpectedEOF
						}}
					})
					if err != nil || len(report.Destinations) != 1 {
						t.Fatalf("upload did not recover: report=%+v err=%v stats=%+v", report, err, stats)
					}
					result := report.Destinations[0]
					wantObjects, wantIDs := 1, 1
					if phase == "put" {
						wantObjects, wantIDs = 2, 0
					} else if phase == "generate" {
						wantIDs = 2
					}
					if result.State != "succeeded" || result.Attempts != 2 || result.CompletedAt == nil || result.ErrorCode != "" || stats.ids != wantIDs || stats.puts != wantObjects || stats.sessions != wantObjects || len(stats.objects) != wantObjects || stats.failures != 1 || stats.closes != 1 {
						t.Fatalf("incorrect recovery: result=%+v stats=%+v", result, stats)
					}
					if _, found := stats.objects[result.ObjectKey]; !found {
						t.Fatalf("completed object missing: %q", result.ObjectKey)
					}
					if phase != "put" && (store.state == nil || store.state.Phase != "completed" || store.state.FileID != result.ObjectKey || store.state.ObjectKey != result.ObjectKey) {
						t.Fatalf("checkpoint not completed: %+v", store.state)
					}
					wait := time.Second
					if mode == "attempt timeout" {
						wait += opts.AttemptTimeout
					}
					if elapsed := time.Since(start); elapsed < wait || elapsed > wait+255*time.Millisecond {
						t.Fatalf("retry elapsed=%v want between %v and %v", elapsed, wait, wait+255*time.Millisecond)
					}
				})
			})
		}
	}
}

func TestDriveJSONPermanentResponseFailure(t *testing.T) {
	for _, phase := range []string{"put", "generate", "completion", "verification"} {
		for _, response := range []string{"{", "{}", strings.Repeat(" ", (64<<10)+1)} {
			t.Run(phase+"/bytes="+strconv.Itoa(len(response)), func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					start := time.Now()
					opts := DefaultOptions()
					if phase != "put" {
						opts.Checkpoints = &retryCheckpointStore{}
					}
					report, err, stats := retryDriveJSONUpload(t, t.Context(), opts, phase, func(*http.Request, []byte) io.Reader {
						return strings.NewReader(response)
					})
					if !errors.Is(err, ErrPartialFailure) || len(report.Destinations) != 1 {
						t.Fatalf("invalid response result: %+v %v", report, err)
					}
					result := report.Destinations[0]
					if result.State != "failed" || result.Attempts != 1 || result.ObjectKey != "" || result.CompletedAt != nil || result.ErrorCode == "" || stats.failures != 1 || stats.closes != 1 || time.Since(start) != 0 {
						t.Fatalf("invalid response was retried or accepted: %+v stats=%+v", result, stats)
					}
				})
			})
		}
	}
}

func TestDriveJSONReadFailureAttemptsAndCancellation(t *testing.T) {
	for _, mode := range []string{"one attempt", "three attempts", "cancel", "deadline"} {
		t.Run(mode, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				opts := DefaultOptions()
				opts.Checkpoints = &retryCheckpointStore{}
				ctx := t.Context()
				wantAttempts, wantState, wantCode := 3, "failed", "network_error"
				switch mode {
				case "one attempt":
					opts.Attempts, wantAttempts = 1, 1
				case "cancel":
					var cancel context.CancelFunc
					ctx, cancel = context.WithCancel(ctx)
					defer cancel()
					timer := time.AfterFunc(time.Second, cancel)
					defer timer.Stop()
					wantAttempts, wantState, wantCode = 1, "cancelled", "cancelled"
				case "deadline":
					var cancel context.CancelFunc
					ctx, cancel = context.WithTimeout(ctx, time.Second)
					defer cancel()
					wantAttempts, wantState, wantCode = 1, "cancelled", "cancelled"
				}
				report, err, stats := retryDriveJSONUpload(t, ctx, opts, "generate", func(req *http.Request, payload []byte) io.Reader {
					return driveJSONReadError{Reader: bytes.NewReader(payload[:len(payload)/2]), fail: func() error {
						if mode == "cancel" || mode == "deadline" {
							<-req.Context().Done()
							return req.Context().Err()
						}
						return io.ErrUnexpectedEOF
					}}
				})
				if !errors.Is(err, ErrPartialFailure) || len(report.Destinations) != 1 {
					t.Fatalf("unexpected result: %+v %v", report, err)
				}
				result := report.Destinations[0]
				if result.State != wantState || result.ErrorCode != wantCode || result.Attempts != wantAttempts || result.ObjectKey != "" || result.CompletedAt != nil || stats.ids != wantAttempts || stats.failures != wantAttempts || stats.closes != wantAttempts || stats.sessions != 0 || stats.puts != 0 {
					t.Fatalf("incorrect retry limit or cancellation: %+v stats=%+v", result, stats)
				}
			})
		})
	}
}
