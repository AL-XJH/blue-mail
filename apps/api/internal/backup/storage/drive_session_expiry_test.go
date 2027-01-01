package storage

import (
	"bytes"
	"context"
	"crypto/md5"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strconv"
	"testing"
	"testing/synctest"
	"time"
)

type driveExpiryStore struct {
	retryCheckpointStore
	resets    int
	failReset bool
}

func (s *driveExpiryStore) Save(ctx context.Context, id string, state Checkpoint) error {
	if s.state != nil && s.state.Session != "" && state.Session == "" && state.Phase == "creating" {
		if s.failReset {
			return errors.New("temporary checkpoint write failure")
		}
		s.resets++
	}
	return s.retryCheckpointStore.Save(ctx, id, state)
}

type driveExpiryFixture struct {
	t                       *testing.T
	a                       *artifact
	remote                  *os.File
	store                   *driveExpiryStore
	status, part, remaining int
	completeOnExpiry        bool
	ids, sessions, chunks   int
	failures, closes, reads int
	completions             int
	verifiedReset           bool
	offset                  int64
	expired, completed      bool
	metadata                struct {
		driveUploadMetadata
		ID string `json:"id"`
	}
}

func newDriveExpiryFixture(t *testing.T, status, part int) *driveExpiryFixture {
	t.Helper()
	input, err := os.CreateTemp(t.TempDir(), "source-*")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { input.Close() })
	size := transferPartBytes + 137
	if err := input.Truncate(size); err != nil {
		t.Fatal(err)
	}
	if _, err := input.WriteAt([]byte("synthetic Drive expiry fixture"), 0); err != nil {
		t.Fatal(err)
	}
	if _, err := input.WriteAt([]byte("tail"), size-4); err != nil {
		t.Fatal(err)
	}
	sha, md := sha256.New(), md5.New()
	if _, err := io.Copy(io.MultiWriter(sha, md), io.NewSectionReader(input, 0, size)); err != nil {
		t.Fatal(err)
	}
	remote, err := os.CreateTemp(t.TempDir(), "remote-*")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { remote.Close() })
	return &driveExpiryFixture{
		t: t, a: &artifact{file: input, size: size, sha256: hex.EncodeToString(sha.Sum(nil)), md5: base64.StdEncoding.EncodeToString(md.Sum(nil))},
		remote: remote, store: &driveExpiryStore{}, status: status, part: part, remaining: 1,
	}
}

func (f *driveExpiryFixture) run(ctx context.Context, opts Options) Result {
	d := driveDestination("expiry")
	opts.Checkpoints = f.store
	return uploadDestination(ctx, d, f.a, opts, func(Destination) (uploader, error) {
		return &driveUploader{client: &http.Client{Transport: roundTripFunc(f.respond)}, folder: d.Drive.FolderID,
			destination: d.ID, config: d, binding: "expiry-test", cleanup: func() {}}, nil
	})
}

func (f *driveExpiryFixture) result() io.ReadCloser {
	md, err := base64.StdEncoding.DecodeString(f.a.md5)
	if err != nil {
		f.t.Fatal(err)
	}
	result, err := json.Marshal(driveTransferResult{ID: f.metadata.ID, Size: strconv.FormatInt(f.a.size, 10),
		MD5: hex.EncodeToString(md), Parents: f.metadata.Parents, AppProperties: f.metadata.AppProperties})
	if err != nil {
		f.t.Fatal(err)
	}
	return io.NopCloser(bytes.NewReader(result))
}

func (f *driveExpiryFixture) respond(req *http.Request) (*http.Response, error) {
	r := &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: http.NoBody, Request: req}
	if req.Body != nil {
		defer req.Body.Close()
	}
	expired := func() (*http.Response, error) {
		f.failures++
		r.StatusCode = f.status
		r.Body = &driveJSONRetryBody{Reader: http.NoBody, closes: &f.closes}
		return r, nil
	}
	switch {
	case req.Method == http.MethodGet && req.URL.Path == "/drive/v3/files/generateIds":
		f.ids++
		r.Body = io.NopCloser(bytes.NewReader([]byte(`{"ids":["expiry-file"]}`)))
	case req.Method == http.MethodPost:
		if f.completed {
			f.t.Error("recreated a session after the original file completed")
		}
		if f.failures > 0 && (f.store.state.Phase != "creating" || f.store.state.Session != "" || f.store.state.Offset != 0) {
			f.t.Error("new session started before persisting the reset checkpoint")
		}
		if f.failures > 0 && !f.verifiedReset {
			f.t.Error("new session started before checking the existing file")
		}
		f.verifiedReset = false
		previous := f.metadata.driveUploadMetadata
		if err := json.NewDecoder(req.Body).Decode(&f.metadata); err != nil {
			return nil, err
		}
		if f.metadata.ID != "expiry-file" || f.sessions > 0 && f.metadata.Name != previous.Name {
			f.t.Error("session recreation changed the file identity")
		}
		f.sessions++
		f.offset, f.expired = 0, false
		if err := f.remote.Truncate(0); err != nil {
			return nil, err
		}
		r.Header.Set("Location", driveUploadEndpoint+"?upload_id=expiry-"+strconv.Itoa(f.sessions))
	case req.Method == http.MethodPut:
		if f.expired {
			return expired()
		}
		if req.ContentLength == 0 {
			r.StatusCode = 308
			if f.offset > 0 {
				r.Header.Set("Range", fmt.Sprintf("bytes=0-%d", f.offset-1))
			}
			return r, nil
		}
		f.chunks++
		part := int(f.offset/transferPartBytes) + 1
		size := min(transferPartBytes, f.a.size-f.offset)
		wantRange := fmt.Sprintf("bytes %d-%d/%d", f.offset, f.offset+size-1, f.a.size)
		if req.Header.Get("Content-Range") != wantRange || req.ContentLength != size {
			f.t.Error("chunk did not follow the server's acknowledged offset")
		}
		f.expired = part == f.part && f.remaining > 0
		if f.expired {
			f.remaining--
		}
		if !f.expired || f.completeOnExpiry {
			if _, err := f.remote.Seek(f.offset, io.SeekStart); err != nil {
				return nil, err
			}
			n, err := io.Copy(f.remote, req.Body)
			if err != nil || n != size {
				f.t.Fatalf("received chunk: bytes=%d want=%d err=%v", n, size, err)
			}
			f.offset += n
			if f.offset == f.a.size {
				f.completed = true
				f.completions++
			}
		}
		if f.expired {
			return expired()
		}
		if f.completed {
			r.Body = f.result()
		} else {
			r.StatusCode = 308
			r.Header.Set("Range", fmt.Sprintf("bytes=0-%d", f.offset-1))
		}
	case req.Method == http.MethodGet && req.URL.Path == "/drive/v3/files/expiry-file":
		if req.URL.Query().Get("alt") != "media" && f.store.state.Phase == "creating" && f.store.state.Session == "" {
			f.verifiedReset = true
		}
		if !f.completed {
			r.StatusCode = http.StatusNotFound
		} else if req.URL.Query().Get("alt") == "media" {
			f.reads++
			r.Body = io.NopCloser(io.NewSectionReader(f.remote, 0, f.offset))
		} else {
			r.Body = f.result()
		}
	default:
		f.t.Errorf("unexpected Drive request: %s %s", req.Method, req.URL.Path)
		r.StatusCode = http.StatusBadRequest
	}
	return r, nil
}

func TestDriveChunkSessionExpiryRecovery(t *testing.T) {
	for _, status := range []int{http.StatusNotFound, http.StatusGone} {
		for _, tc := range []struct {
			name      string
			part      int
			completed bool
		}{
			{"first chunk", 1, false},
			{"final chunk", 2, false},
			{"already completed", 2, true},
		} {
			t.Run(fmt.Sprintf("%d/%s", status, tc.name), func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					f := newDriveExpiryFixture(t, status, tc.part)
					f.completeOnExpiry = tc.completed
					start := time.Now()
					result := f.run(t.Context(), DefaultOptions())
					wantSessions, wantChunks := 2, tc.part+2
					if tc.completed {
						wantSessions, wantChunks = 1, 2
					}
					if result.State != "succeeded" || result.Attempts != 2 || result.ObjectKey != "expiry-file" || result.CompletedAt == nil || result.ErrorCode != "" || f.ids != 1 || f.sessions != wantSessions || f.chunks != wantChunks || f.failures != 1 || f.closes != 1 || f.completions != 1 || f.reads != 1 || f.store.resets != 1 {
						t.Fatalf("result=%+v ids=%d sessions=%d chunks=%d failures=%d closes=%d completions=%d reads=%d resets=%d", result, f.ids, f.sessions, f.chunks, f.failures, f.closes, f.completions, f.reads, f.store.resets)
					}
					state := f.store.state
					if state.FileID != "expiry-file" || state.Phase != "completed" || state.ObjectKey != result.ObjectKey {
						t.Error("completed checkpoint did not retain the original file")
					}
					if elapsed := time.Since(start); elapsed < time.Second || elapsed > time.Second+255*time.Millisecond {
						t.Errorf("retry did not use the existing backoff: %v", elapsed)
					}
				})
			})
		}
	}
}

func TestDriveChunkSessionExpiryLimitsAndResume(t *testing.T) {
	for _, status := range []int{http.StatusNotFound, http.StatusGone} {
		for _, mode := range []string{"one attempt", "exhausted", "cancel", "deadline"} {
			t.Run(fmt.Sprintf("%d/%s", status, mode), func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					f := newDriveExpiryFixture(t, status, 1)
					f.remaining = 3
					opts := DefaultOptions()
					ctx := t.Context()
					wantAttempts, wantState, wantCode := 1, "failed", "upload_session_expired"
					var minWait, maxWait time.Duration
					switch mode {
					case "one attempt":
						opts.Attempts = 1
					case "exhausted":
						wantAttempts, minWait, maxWait = 3, 3*time.Second, 3*time.Second+510*time.Millisecond
					case "cancel":
						var cancel context.CancelFunc
						ctx, cancel = context.WithCancel(ctx)
						defer cancel()
						timer := time.AfterFunc(500*time.Millisecond, cancel)
						defer timer.Stop()
						wantState, wantCode, minWait, maxWait = "cancelled", "cancelled", 500*time.Millisecond, 500*time.Millisecond
					case "deadline":
						var cancel context.CancelFunc
						ctx, cancel = context.WithTimeout(ctx, 500*time.Millisecond)
						defer cancel()
						wantState, wantCode, minWait, maxWait = "cancelled", "cancelled", 500*time.Millisecond, 500*time.Millisecond
					}
					start := time.Now()
					result := f.run(ctx, opts)
					if result.State != wantState || result.ErrorCode != wantCode || result.Attempts != wantAttempts || result.CompletedAt != nil || result.ObjectKey != "" || f.ids != 1 || f.sessions != wantAttempts || f.chunks != wantAttempts || f.failures != wantAttempts || f.closes != wantAttempts || f.store.resets != wantAttempts || f.completions != 0 {
						t.Fatalf("result=%+v ids=%d sessions=%d chunks=%d failures=%d closes=%d resets=%d completions=%d", result, f.ids, f.sessions, f.chunks, f.failures, f.closes, f.store.resets, f.completions)
					}
					if elapsed := time.Since(start); elapsed < minWait || elapsed > maxWait {
						t.Fatalf("elapsed=%v want between %v and %v", elapsed, minWait, maxWait)
					}
					state := f.store.state
					if state.FileID != "expiry-file" || state.Phase != "creating" || state.Session != "" || state.Offset != 0 {
						t.Fatal("stopped upload did not retain a resumable reset checkpoint")
					}
					// A later invocation uses the persisted reset and the same file ID.
					f.remaining = 0
					result = f.run(t.Context(), opts)
					if result.State != "succeeded" || result.Attempts != 1 || result.ObjectKey != "expiry-file" || f.ids != 1 || f.sessions != wantAttempts+1 || f.completions != 1 || f.reads != 1 || f.store.state.Phase != "completed" {
						t.Fatalf("later invocation failed to resume: result=%+v ids=%d sessions=%d completions=%d reads=%d", result, f.ids, f.sessions, f.completions, f.reads)
					}
				})
			})
		}
	}
}

func TestDriveChunkSessionExpiryCheckpointFailure(t *testing.T) {
	for _, part := range []int{1, 2} {
		t.Run(strconv.Itoa(part), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				f := newDriveExpiryFixture(t, http.StatusGone, part)
				f.store.failReset = true
				opts := DefaultOptions()
				opts.Attempts = 1
				result := f.run(t.Context(), opts)
				if result.State != "failed" || result.ErrorCode != "checkpoint_unavailable" || result.Attempts != 1 || f.ids != 1 || f.sessions != 1 || f.failures != 1 || f.closes != 1 || f.store.resets != 0 {
					t.Fatalf("checkpoint error was lost: result=%+v ids=%d sessions=%d failures=%d closes=%d resets=%d", result, f.ids, f.sessions, f.failures, f.closes, f.store.resets)
				}
				state := f.store.state
				if state.FileID != "expiry-file" || state.Session == "" || state.Offset != int64(part-1)*transferPartBytes {
					t.Fatal("failed reset changed the persisted checkpoint")
				}
				f.store.failReset = false
				result = f.run(t.Context(), DefaultOptions())
				if result.State != "succeeded" || result.Attempts != 2 || result.ObjectKey != "expiry-file" || f.ids != 1 || f.sessions != 2 || f.store.resets != 1 || f.failures != 2 || f.closes != 2 || f.completions != 1 {
					t.Fatalf("failed reset could not recover: result=%+v ids=%d sessions=%d resets=%d failures=%d closes=%d completions=%d", result, f.ids, f.sessions, f.store.resets, f.failures, f.closes, f.completions)
				}
			})
		})
	}
}
