package app

import (
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
)

// The final worker hands the message to SMTP, then exits before it can write
// a result marker. Lease recovery returns the row to failed with its MIME intact.
func TestLane9QueueMutationDuringFinalAttemptRecovery(t *testing.T) {
	for _, via := range []string{"open-retry", "open-cancel", "admin-retry"} {
		t.Run(via, func(t *testing.T) {
			smtp := startQueueFakeSMTP(t)
			a, id := queueFixture(t, smtp)
			ctx := t.Context()
			user, _ := defaultAdminUserAndMailbox(t, a)
			if _, err := a.db.ExecContext(ctx, "UPDATE send_queue SET max_attempts=2 WHERE id=?", id); err != nil {
				t.Fatal(err)
			}
			smtp.setFinal(451)
			a.processSendQueueItem(ctx, id)
			state, n, _, due := queueRow(t, a, id)
			if state != "failed" || n != 1 || due.IsZero() {
				t.Fatalf("initial state=%s attempts=%d due=%v", state, n, due)
			}
			smtp.setFinal(250)
			recoverLast := func() {
				t.Helper()
				start := due.Add(time.Second)
				a.setNow(func() time.Time { return start })
				last, err := a.claimSendQueueItem(ctx, id)
				if err != nil || last.AttemptCount != last.MaxAttempts {
					t.Fatalf("last claim: attempts=%d/%d err=%v", last.AttemptCount, last.MaxAttempts, err)
				}
				if _, err := a.sendSMTP(last.MailFrom, last.Recipients, last.MIMEBytes); err != nil {
					t.Fatal(err)
				}
				a.setNow(func() time.Time { return start.Add(sendQueueLeaseDuration + time.Second) })
				if err := a.recoverStaleSendQueueItems(ctx); err != nil {
					t.Fatal(err)
				}
				current, err := a.loadSendQueueEntryForUser(ctx, id, user.ID)
				if err != nil || current.Status != "failed" || current.AttemptCount != 2 || !current.PayloadAvailable || current.Retryable || !sendQueueFailureOutcomeUnknown(current.LastError) {
					t.Fatalf("recovery: state=%s attempts=%d payload=%t retryable=%t err=%v", current.Status, current.AttemptCount, current.PayloadAvailable, current.Retryable, err)
				}
			}
			router := chi.NewRouter()
			path := "/send/" + id + "/retry"
			if via == "admin-retry" {
				handler := interleaveBeforeTransaction(t, a, recoverLast)
				router.Post("/{queueType}/{id}/retry", handler.handleAdminDeliveryQueueRetry)
			} else {
				handler := cloneTestApp(a)
				handler.db = sql.OpenDB(lane9BeforeWrite{base: a.db.Driver(), dsn: sqliteDSN(a.config().DBPath), run: sync.OnceFunc(recoverLast)})
				defer handler.db.Close()
				router.Post("/send/{id}/retry", handler.handleOpenAPIRetrySend)
				router.Post("/send/{id}/cancel", handler.handleOpenAPICancelSend)
				if via == "open-cancel" {
					path = "/send/" + id + "/cancel"
				}
			}
			w := httptest.NewRecorder()
			router.ServeHTTP(w, adminMutationRequest(user, path, ""))
			// A fresh read from the user's queue must also see the recovery
			// outcome even though the message body is still available.
			fresh := httptest.NewRecorder()
			webPath := "/api/mail/send-queue/" + id + "/retry"
			a.handleRetrySendQueue(fresh, withChiParam(adminMutationRequest(user, webPath, ""), "id", id))
			if fresh.Code != http.StatusConflict {
				t.Fatalf("retry after recovery: %d", fresh.Code)
			}
			if err := a.processDueSendQueue(ctx); err != nil {
				t.Fatal(err)
			}
			attempts, accepted := smtp.snapshot()
			state, n, reason, _ := queueRow(t, a, id)
			if w.Code != http.StatusConflict || state != "failed" || n != 2 || !sendQueueFailureOutcomeUnknown(reason) || len(attempts) != 2 || accepted != 1 {
				t.Fatalf("HTTP %d state=%s attempts=%d SMTP attempts=%d accepted=%d", w.Code, state, n, len(attempts), accepted)
			}
			if via == "admin-retry" {
				var result struct{ Reason string }
				if err := json.Unmarshal(w.Body.Bytes(), &result); err != nil || result.Reason != "outcome_unknown" {
					t.Fatalf("admin reason=%q err=%v", result.Reason, err)
				}
			}
			var mutations int
			if err := a.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM send_audit_events WHERE queue_id=? AND (event=? OR (event=? AND status='queued'))", id, sendAuditCanceled, sendAuditRetry).Scan(&mutations); err != nil || mutations != 0 {
				t.Fatalf("successful manual actions=%d err=%v", mutations, err)
			}
		})
	}
}
