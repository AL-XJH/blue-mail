package app

import (
	"net/http/httptest"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
)

func TestOpenAPISendMutationsCheckCurrentQueueRow(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	user, _ := defaultAdminUserAndMailbox(t, a)
	now := a.now().UTC()
	for _, tc := range []struct{ name, action, change string }{
		{"blank", "retry", "mime_base64='  '"},
		{"cleanup", "retry", "mime_base64=''"},
		{"outcome", "retry", "last_error='delivery outcome unknown'"},
		{"new-attempt", "retry", "attempt_count=attempt_count+1"},
		{"leased-retry", "retry", "lease_until='9999-01-01T00:00:00Z'"},
		{"leased-cancel", "cancel", "lease_until='9999-01-01T00:00:00Z'"},
		{"requeued", "cancel", "status='queued'"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			insertQueueRowForTest(t, a, tc.name, sendQueueStatusFailed, "cmF3", "temporarily unavailable", now)
			instance := cloneTestApp(a)
			changed := false
			// The handler reads the clock after scanning the queue row. Commit a
			// concurrent change before the conditional update starts.
			instance.setNow(func() time.Time {
				if !changed {
					changed = true
					if _, err := a.db.Exec("UPDATE send_queue SET "+tc.change+" WHERE id=?", tc.name); err != nil {
						t.Fatal(err)
					}
				}
				return now
			})
			router := chi.NewRouter()
			router.Post("/send/{id}/retry", instance.handleOpenAPIRetrySend)
			router.Post("/send/{id}/cancel", instance.handleOpenAPICancelSend)
			w := httptest.NewRecorder()
			router.ServeHTTP(w, adminMutationRequest(user, "/send/"+tc.name+"/"+tc.action, ""))
			var status string
			var audits int
			if err := a.db.QueryRow("SELECT status,(SELECT COUNT(*) FROM send_audit_events WHERE queue_id=send_queue.id) FROM send_queue WHERE id=?", tc.name).Scan(&status, &audits); err != nil {
				t.Fatal(err)
			}
			want := sendQueueStatusFailed
			if tc.name == "requeued" {
				want = sendQueueStatusQueued
			}
			if !changed || w.Code != 409 || status != want || audits != 0 {
				t.Fatalf("code=%d status=%s audits=%d changed=%t", w.Code, status, audits, changed)
			}
		})
	}
}

func TestOpenAPICancellationPreservesSubmissionOutcome(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	user, mb := defaultAdminUserAndMailbox(t, a)
	router := chi.NewRouter()
	router.Post("/send/{id}/cancel", a.handleOpenAPICancelSend)
	for _, tc := range []struct {
		id, reason string
		handled    bool
	}{
		{"unknown", "smtp: delivery outcome unknown", true},
		{"interrupted", "send attempt interrupted after the last allowed attempt", true},
		{"partial", "recipients deferred: example", true},
		{"ordinary", "relay rejected", false},
	} {
		insertQueueRowForTest(t, a, tc.id, sendQueueStatusFailed, "cmF3", tc.reason, a.now())
		messageID := "<" + tc.id + "@example.test>"
		if _, err := a.db.Exec("UPDATE send_queue SET source=?,message_id=? WHERE id=?", sendSourceSubmission, messageID, tc.id); err != nil {
			t.Fatal(err)
		}
		w := httptest.NewRecorder()
		router.ServeHTTP(w, adminMutationRequest(user, "/send/"+tc.id+"/cancel", ""))
		var status, payload string
		if err := a.db.QueryRow("SELECT status,mime_base64 FROM send_queue WHERE id=?", tc.id).Scan(&status, &payload); err != nil || status != "canceled" || w.Code != 200 || payload != "" {
			t.Fatalf("%s code=%d status=%s err=%v", tc.id, w.Code, status, err)
		}
		if _, handled, err := a.sendQueueStateForMessage(t.Context(), a.db, mb.ID, messageID); err != nil || handled != tc.handled {
			t.Errorf("%s handled=%v err=%v", tc.id, handled, err)
		}
	}
}

func TestOpenAPISendLookupRejectsEmptyIdentifiers(t *testing.T) {
	a, admin, _ := newAdminPaginationTest(t)
	api := &testClient{t: t, server: admin.server, bearer: createTestAPITokenWithScopes(t, admin, "send-lookup", []string{"messages:read", "messages:manage"})}
	insertQueueRowForTest(t, a, "no-sent-copy", sendQueueStatusFailed, "cmF3", "rejected", a.now())
	const path = "/api/open/v1/send/"
	for _, tc := range []struct{ method, suffix string }{{"GET", ""}, {"GET", "/events"}, {"POST", "/retry"}, {"POST", "/cancel"}} {
		if code := api.do(tc.method, path+"%20"+tc.suffix, nil, nil); code != 404 {
			t.Errorf("%s %s returned %d", tc.method, tc.suffix, code)
		}
	}
	var status string
	if err := a.db.QueryRow("SELECT status FROM send_queue WHERE id='no-sent-copy'").Scan(&status); err != nil || status != sendQueueStatusFailed {
		t.Fatalf("queue changed: %s %v", status, err)
	}
	if code := api.do("GET", path+"no-sent-copy", nil, nil); code != 200 {
		t.Fatal("queue ID lookup", code)
	}
	if code := api.do("GET", path+"missing", nil, nil); code != 404 {
		t.Fatal("missing item", code)
	}
	if _, err := a.db.Exec("ALTER TABLE send_queue RENAME TO unavailable_queue"); err != nil {
		t.Fatal(err)
	}
	if code := api.do("GET", path+"no-sent-copy", nil, nil); code != 500 {
		t.Fatal("lookup failure", code)
	}
}
