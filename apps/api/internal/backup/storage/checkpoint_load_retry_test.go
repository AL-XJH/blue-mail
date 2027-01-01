package storage

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"testing"
	"testing/synctest"
	"time"
)

type loadRetryCheckpointStore struct {
	retryCheckpointStore
	loads, saves int
	loadError    func(context.Context, int) error
}

func (s *loadRetryCheckpointStore) Load(ctx context.Context, id string) (*Checkpoint, error) {
	s.loads++
	if s.loadError != nil {
		if err := s.loadError(ctx, s.loads); err != nil {
			return nil, err
		}
	}
	return s.retryCheckpointStore.Load(ctx, id)
}

func (s *loadRetryCheckpointStore) Save(ctx context.Context, id string, state Checkpoint) error {
	s.saves++
	return s.retryCheckpointStore.Save(ctx, id, state)
}

func TestCheckpointLoadTemporaryFailureRecovery(t *testing.T) {
	for _, provider := range []string{"webdav", "drive"} {
		for _, phase := range []string{"before upload", "after upload"} {
			t.Run(provider+"/"+phase, func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					start := time.Now()
					failAt, wantAttempts := 1, 2
					if phase == "after upload" {
						failAt, wantAttempts = 2, 3
					}
					store := &loadRetryCheckpointStore{}
					previousName := ""
					store.loadError = func(_ context.Context, call int) error {
						if call != failAt {
							return nil
						}
						if phase == "after upload" {
							expectedPhase := "uploading"
							if provider == "drive" {
								expectedPhase = "completing"
							}
							if store.state == nil {
								t.Error("upload checkpoint was not persisted")
							} else {
								if store.state.Phase != expectedPhase {
									t.Errorf("checkpoint phase=%q want %q", store.state.Phase, expectedPhase)
								}
								previousName = store.state.Name
							}
						}
						return errors.New("temporary database read failure")
					}
					opts := DefaultOptions()
					opts.Checkpoints = store
					opts.AttemptTimeout = 5 * time.Second
					var report Report
					var err error
					if provider == "webdav" {
						objects := make(map[string][]byte)
						puts := 0
						report, err = retryWebDAVUpload(t, opts, t.Context(), func(req *http.Request, data []byte) (int, string, []byte) {
							if req.Method == http.MethodPut {
								puts++
								objects[req.URL.Path] = data
								if phase == "after upload" && puts == 1 {
									return http.StatusServiceUnavailable, "", nil
								}
								return http.StatusCreated, "", nil
							}
							if body, ok := objects[req.URL.Path]; ok {
								return http.StatusOK, "", body
							}
							return http.StatusNotFound, "", nil
						})
						if puts != 1 || len(objects) != 1 {
							t.Errorf("upload was lost or duplicated: puts=%d objects=%d", puts, len(objects))
						}
					} else {
						failed := false
						var stats *driveJSONRetryStats
						report, err, stats = retryDriveJSONUpload(t, t.Context(), opts, "completion", func(_ *http.Request, payload []byte) io.Reader {
							if phase != "after upload" || failed {
								return nil
							}
							failed = true
							return driveJSONReadError{Reader: bytes.NewReader(payload[:len(payload)/2]), fail: func() error { return io.ErrUnexpectedEOF }}
						})
						if stats.ids != 1 || stats.sessions != 1 || stats.puts != 1 || len(stats.objects) != 1 {
							t.Errorf("upload was lost or duplicated: %v", stats)
						}
					}
					if err != nil || len(report.Destinations) != 1 {
						t.Fatalf("upload did not recover: report=%+v err=%v loads=%d", report, err, store.loads)
					}
					result := report.Destinations[0]
					if result.State != "succeeded" || result.Attempts != wantAttempts || result.ErrorCode != "" || result.CompletedAt == nil || store.loads != wantAttempts {
						t.Fatalf("incorrect recovery: result=%+v loads=%d", result, store.loads)
					}
					if store.state == nil || store.state.Phase != "completed" || store.state.ObjectKey != result.ObjectKey || previousName != "" && store.state.Name != previousName {
						t.Fatalf("checkpoint not resumed: state=%+v previousName=%q", store.state, previousName)
					}
					minimumWait := time.Duration((1<<(wantAttempts-1))-1) * time.Second
					if elapsed := time.Since(start); elapsed < minimumWait || elapsed > minimumWait+time.Duration(wantAttempts-1)*255*time.Millisecond {
						t.Fatalf("unexpected backoff: elapsed=%v minimum=%v", elapsed, minimumWait)
					}
				})
			})
		}
	}
}

func TestCheckpointLoadFailureLimits(t *testing.T) {
	for _, mode := range []string{"persistent", "one attempt", "permanent", "mismatch", "attempt timeout", "cancel", "deadline"} {
		t.Run(mode, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				start := time.Now()
				ctx := t.Context()
				opts := DefaultOptions()
				opts.AttemptTimeout = 5 * time.Second
				store := &loadRetryCheckpointStore{loadError: func(context.Context, int) error {
					return errors.New("temporary database read failure")
				}}
				wantLoads, wantState, wantCode := 3, "failed", "checkpoint_unavailable"
				wantMinimum, wantMaximum := 3*time.Second, 3*time.Second+510*time.Millisecond
				switch mode {
				case "one attempt":
					opts.Attempts, wantLoads, wantMinimum, wantMaximum = 1, 1, 0, 0
				case "permanent":
					store.loadError = func(context.Context, int) error {
						return fmt.Errorf("load failed: %w", errCheckpointFile)
					}
					wantLoads, wantMinimum, wantMaximum = 1, 0, 0
				case "mismatch":
					store.loadError = nil
					store.state = &Checkpoint{}
					wantLoads, wantCode, wantMinimum, wantMaximum = 1, "checkpoint_mismatch", 0, 0
				case "attempt timeout":
					store.loadError = func(ctx context.Context, _ int) error {
						<-ctx.Done()
						return errors.New("database read interrupted")
					}
					wantCode = "timeout"
					wantMinimum += 3 * opts.AttemptTimeout
					wantMaximum += 3 * opts.AttemptTimeout
				case "cancel", "deadline":
					var cancel context.CancelFunc
					if mode == "cancel" {
						ctx, cancel = context.WithCancel(ctx)
						timer := time.AfterFunc(500*time.Millisecond, cancel)
						defer timer.Stop()
					} else {
						ctx, cancel = context.WithTimeout(ctx, 500*time.Millisecond)
					}
					defer cancel()
					wantLoads, wantState, wantCode = 1, "cancelled", "cancelled"
					wantMinimum, wantMaximum = 500*time.Millisecond, 500*time.Millisecond
				}
				opts.Checkpoints = store
				requests := 0
				report, err := retryWebDAVUpload(t, opts, ctx, func(*http.Request, []byte) (int, string, []byte) {
					requests++
					return http.StatusCreated, "", nil
				})
				if !errors.Is(err, ErrPartialFailure) || len(report.Destinations) != 1 {
					t.Fatalf("unexpected report: %+v err=%v", report, err)
				}
				result := report.Destinations[0]
				if result.State != wantState || result.ErrorCode != wantCode || result.Attempts != wantLoads || store.loads != wantLoads || store.saves != 0 || requests != 0 || result.ObjectKey != "" || result.CompletedAt != nil {
					t.Fatalf("incorrect failure: result=%+v loads=%d saves=%d requests=%d", result, store.loads, store.saves, requests)
				}
				if elapsed := time.Since(start); elapsed < wantMinimum || elapsed > wantMaximum {
					t.Fatalf("unexpected wait: %v want %v..%v", elapsed, wantMinimum, wantMaximum)
				}
			})
		})
	}
}
