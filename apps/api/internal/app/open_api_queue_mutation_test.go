package app

import (
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
)

func TestOpenAPIQueueActionsCompareOriginalRow(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	user, _ := defaultAdminUserAndMailbox(t, a)
	stamp := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	for _, tc := range []struct {
		name, action, initial, change, wantStatus string
		wantCode                                  int
	}{
		{"pruned", "retry", "failed", "mime_base64=''", "failed", 409},
		{"unknown", "retry", "failed", "last_error='delivery outcome unknown'", "failed", 409},
		{"newfailure", "retry", "failed", "updated_at='2026-01-02T03:04:06.000000000Z'", "failed", 409},
		{"resubmitted", "cancel", "queued", "updated_at='2026-01-02T03:04:06.000000000Z',mime_base64='bmV3'", "queued", 409},
		{"transition", "cancel", "queued", "status='failed'", "failed", 409},
		{"retry", "retry", "failed", "", "queued", 200},
		{"cancel", "cancel", "queued", "", "canceled", 200},
	} {
		t.Run(tc.name, func(t *testing.T) {
			id := "queue-" + tc.name
			sent := "sent-" + tc.name
			insertQueueRowForTest(t, a, id, tc.initial, "bWFpbA==", "", stamp)
			if _, err := a.db.Exec("UPDATE send_queue SET sent_message_id=? WHERE id=?", sent, id); err != nil {
				t.Fatal(err)
			}
			// Lookup by Sent ID does not consult the clock. Interleave the write when
			// the handler obtains its update timestamp, after reading the queue row.
			instance := cloneTestApp(a)
			change := sync.OnceFunc(func() {
				if tc.change != "" {
					if _, err := a.db.Exec("UPDATE send_queue SET "+tc.change+" WHERE id=?", id); err != nil {
						t.Fatal(err)
					}
				}
			})
			instance.setNow(func() time.Time { change(); return stamp.Add(time.Minute) })
			router := chi.NewRouter()
			router.Post("/send/{id}/retry", instance.handleOpenAPIRetrySend)
			router.Post("/send/{id}/cancel", instance.handleOpenAPICancelSend)
			w := httptest.NewRecorder()
			router.ServeHTTP(w, adminMutationRequest(user, "/send/"+sent+"/"+tc.action, ""))
			var status, payload string
			var audits int
			if err := a.db.QueryRow("SELECT status,mime_base64,(SELECT COUNT(*) FROM send_audit_events WHERE queue_id=?) FROM send_queue WHERE id=?", id, id).Scan(&status, &payload, &audits); err != nil {
				t.Fatal(err)
			}
			if w.Code != tc.wantCode || status != tc.wantStatus || audits != boolInt(tc.wantCode == 200) {
				t.Errorf("code=%d state=%s audits=%d", w.Code, status, audits)
			}
			if tc.name == "resubmitted" && payload != "bmV3" || tc.name == "cancel" && payload != "" {
				t.Error("unexpected payload after cancel")
			}
		})
	}
}
