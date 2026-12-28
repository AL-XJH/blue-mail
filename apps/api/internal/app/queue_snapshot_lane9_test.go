package app

import (
	"database/sql"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
)

// 第一次 DATA 被临时拒绝。Open API 按 Sent ID 读完后、写入前，后台
// 已向第一人交付，只有第二人还需重试。两次队列状态都是 failed。
func TestLane9OpenMutationAfterPartialSMTPRetry(t *testing.T) {
	for _, action := range []string{"retry", "cancel"} {
		t.Run(action, func(t *testing.T) {
			smtp := startQueueFakeSMTP(t)
			a := newTestApp(t)
			stopTestWorkers(a)
			host, port := smtp.addr()
			a.updateConfig(func(c *Config) { c.SMTPHost, c.SMTPPort, c.SMTPRequireTLS = host, port, false })
			server, web := testServerClient(t, a)
			api := &testClient{t: t, server: server, bearer: createTestAPITokenWithScopes(t, web, "queue-snapshot", []string{"messages:read", "messages:manage"})}
			session := submissionEnvelopeSession(t, a)
			const mid = "<mixed-retry@example.test>"
			recipients := []string{"first@example.test", "later@example.test"}
			from := session.mailbox.Address
			raw := submissionRaw(from, strings.Join(recipients, ", "), mid)
			submit := func() {
				t.Helper()
				if err := a.submitSMTPMessage(t.Context(), session.user, session.mailbox, from, recipients, strings.NewReader(raw)); err != nil {
					t.Fatal(err)
				}
			}
			submit()
			var id, sent string
			if err := a.db.QueryRow("SELECT id,sent_message_id FROM send_queue WHERE message_id=?", mid).Scan(&id, &sent); err != nil || sent == "" {
				t.Fatalf("missing queue or Sent copy: %v", err)
			}
			smtp.setFinal(451)
			a.processSendQueueItem(t.Context(), id)
			if status, n, _, _ := queueRow(t, a, id); status != "failed" || n != 1 {
				t.Fatalf("initial status=%s attempts=%d", status, n)
			}
			if _, err := a.db.Exec("UPDATE send_queue SET next_attempt_at='' WHERE id=?", id); err != nil {
				t.Fatal(err)
			}
			smtp.setFinal(250)
			smtp.setRcptCode(recipients[1], 451)
			handler := cloneTestApp(a)
			handler.db = sql.OpenDB(lane9BeforeWrite{base: a.db.Driver(), dsn: sqliteDSN(a.config().DBPath), run: sync.OnceFunc(func() { a.processSendQueueItem(t.Context(), id) })})
			t.Cleanup(func() { handler.db.Close() })
			mutate := handler.handleOpenAPIRetrySend
			if action == "cancel" {
				mutate = handler.handleOpenAPICancelSend
			}
			path := "/api/open/v1/send/" + sent
			rec := httptest.NewRecorder()
			mutate(rec, withChiParam(adminMutationRequest(session.user, path+"/"+action, ""), "id", sent))
			row, err := a.loadSendQueueEntryForUser(t.Context(), id, session.user.ID)
			if err != nil || rec.Code != http.StatusConflict || row.Status != "failed" || row.AttemptCount != 2 || !row.Retryable || !slices.Equal(row.Recipients, recipients[1:]) {
				t.Fatalf("stale %s code=%d status=%s attempts=%d retryable=%t recipients=%v err=%v", action, rec.Code, row.Status, row.AttemptCount, row.Retryable, row.Recipients, err)
			}
			// 过期请求不能留下成功审计。重新读取后经另一个入口操作，审计须使用收窄的信封。
			checkHistory := func(want int) {
				t.Helper()
				var history struct{ AuditEvents []SendAuditEvent }
				if code := api.do("GET", path+"/events", nil, &history); code != http.StatusOK {
					t.Fatal(code)
				}
				count := 0
				for _, e := range history.AuditEvents {
					if e.Event == sendAuditCanceled || (e.Event == sendAuditRetry && e.Status == "queued") {
						if e.QueueID != id || e.SentMessageID != sent || !slices.Equal(e.Recipients, recipients[1:]) || (action == "cancel") != (e.Event == sendAuditCanceled) {
							t.Fatalf("wrong mutation event=%s recipients=%v", e.Event, e.Recipients)
						}
						count++
					}
				}
				if count != want {
					t.Fatalf("manual actions=%d want=%d", count, want)
				}
			}
			checkHistory(0)
			smtp.setRcptCode(recipients[1], 250)
			wantStatus, wantAttempts := "canceled", 2
			if action == "retry" {
				if code := web.do("POST", "/api/admin/delivery-queue/send/"+id+"/retry", nil, nil); code != http.StatusOK {
					t.Fatal(code)
				}
				wantStatus, wantAttempts = "delivered", 3
			} else if code := api.do("POST", path+"/cancel", nil, nil); code != http.StatusOK {
				t.Fatal(code)
			}
			submit()
			if err := a.processDueSendQueue(t.Context()); err != nil {
				t.Fatal(err)
			}
			attempts, accepted := smtp.snapshot()
			if len(attempts) != wantAttempts || accepted != wantAttempts-1 || attempts[0].Final != 451 || attempts[1].Final != 250 || !slices.Equal(attempts[1].Rcpts, recipients) || (action == "retry" && !slices.Equal(attempts[2].Rcpts, recipients[1:])) {
				t.Fatalf("attempts=%v accepted=%d", attempts, accepted)
			}
			row, err = a.loadSendQueueEntryForUser(t.Context(), id, session.user.ID)
			if err != nil || row.Status != wantStatus || row.PayloadAvailable || row.Retryable {
				t.Fatalf("final status=%s payload=%t retryable=%t err=%v", row.Status, row.PayloadAvailable, row.Retryable, err)
			}
			checkHistory(1)
		})
	}
}
