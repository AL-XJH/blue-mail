package app

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

type scheduledCancelState struct {
	status, payload, sendAt, updatedAt, reason string
	retries                                    int
}

func scheduledCancelStateForTest(t *testing.T, a *App, id string) scheduledCancelState {
	t.Helper()
	var state scheduledCancelState
	if err := a.db.QueryRow(`SELECT status,payload_json,send_at,updated_at,error,mailbox_retries
 FROM scheduled_sends WHERE id=?`, id).Scan(&state.status, &state.payload, &state.sendAt, &state.updatedAt, &state.reason, &state.retries); err != nil {
		t.Fatal(err)
	}
	return state
}

func insertScheduledCancelForTest(t *testing.T, a *App, user *User, mailbox *Mailbox, id, status string) {
	t.Helper()
	now := a.now().UTC()
	if _, err := a.db.Exec(`INSERT INTO scheduled_sends(
 id,user_id,mailbox_id,payload_json,send_at,status,error,mailbox_retries,created_at,updated_at)
 VALUES(?,?,?,?,?,?,?,?,?,?)`, id, user.ID, mailbox.ID,
		`{"subject":"cancel me","to":["recipient@example.test"],"text":"body","attachments":[{"filename":"keep.txt","contentBase64":"YWJj"}]}`,
		queueTimestamp(now.Add(time.Hour)), status, "previous retry", 2,
		queueTimestamp(now.Add(-time.Minute)), queueTimestamp(now.Add(-time.Minute))); err != nil {
		t.Fatal(err)
	}
}

func cancelScheduledForTest(t *testing.T, a *App, user *User, id string) *httptest.ResponseRecorder {
	t.Helper()
	req := withChiParam(benchHandlerReq(t, user, "/api/mail/schedule-send/"+id), "id", id)
	req.Method = http.MethodDelete
	rec := httptest.NewRecorder()
	a.handleCancelScheduledSend(rec, req)
	return rec
}

func TestCancelScheduledSendReadFailureKeepsStateAndAllowsRetry(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	user, mailbox := defaultAdminUserAndMailbox(t, a)
	for _, tc := range []struct {
		name string
		err  error
	}{
		{"temporary read failure", errors.New("temporary scheduled state read failure")},
		{"read deadline", context.DeadlineExceeded},
		{"read canceled", context.Canceled},
	} {
		t.Run(tc.name, func(t *testing.T) {
			id := "cancel-" + strings.ReplaceAll(tc.name, " ", "-")
			insertScheduledCancelForTest(t, a, user, mailbox, id, "pending")
			original := scheduledCancelStateForTest(t, a, id)
			failRead, readCount := true, 0
			handlerApp := scheduledPreSendWorker(t, a, func(query string) error {
				if strings.HasPrefix(query, "SELECT status FROM scheduled_sends") {
					readCount++
					if failRead {
						return tc.err
					}
				}
				return nil
			})
			rec := cancelScheduledForTest(t, handlerApp, user, id)
			if rec.Code != http.StatusInternalServerError {
				t.Errorf("cancel status=%d, want 500", rec.Code)
			}
			if readCount != 1 {
				t.Fatalf("status reads=%d, want 1", readCount)
			}
			if got := scheduledCancelStateForTest(t, a, id); got != original {
				t.Fatal("failed cancellation changed the stored schedule")
			}
			failRead = false
			rec = cancelScheduledForTest(t, handlerApp, user, id)
			if rec.Code != http.StatusOK {
				t.Fatalf("retry cancel status=%d, want 200", rec.Code)
			}
			got := scheduledCancelStateForTest(t, a, id)
			if got.status != "canceled" || got.payload != "{}" || got.updatedAt == original.updatedAt {
				t.Fatal("retry did not complete cancellation and clear the payload")
			}
			if got.sendAt != original.sendAt || got.reason != original.reason || got.retries != original.retries {
				t.Fatal("retry changed schedule time, prior error or retry count")
			}
		})
	}
}

func TestCancelScheduledSendStatusOutcomes(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	user, mailbox := defaultAdminUserAndMailbox(t, a)
	for _, tc := range []struct {
		status string
		want   int
	}{
		{"pending", http.StatusOK},
		{"failed", http.StatusOK},
		{"sending", http.StatusBadRequest},
		{"sent", http.StatusBadRequest},
		{"canceled", http.StatusBadRequest},
	} {
		t.Run(tc.status, func(t *testing.T) {
			id := "cancel-status-" + tc.status
			insertScheduledCancelForTest(t, a, user, mailbox, id, tc.status)
			original := scheduledCancelStateForTest(t, a, id)
			rec := cancelScheduledForTest(t, a, user, id)
			if rec.Code != tc.want {
				t.Fatalf("cancel status=%d, want %d", rec.Code, tc.want)
			}
			got := scheduledCancelStateForTest(t, a, id)
			if tc.want == http.StatusOK {
				if got.status != "canceled" || got.payload != "{}" {
					t.Fatal("successful cancellation did not clear the payload")
				}
			} else if got != original {
				t.Fatal("rejected cancellation changed the stored schedule")
			}
		})
	}
	if rec := cancelScheduledForTest(t, a, user, "cancel-missing"); rec.Code != http.StatusNotFound {
		t.Fatalf("missing schedule status=%d, want 404", rec.Code)
	}
}
