package app

import (
	"net/http"
	"slices"
	"strings"
	"testing"
)

// 同一份 SMTP 提交既能由用户在发件队列里处理，也能通过 Open API
// 用已发送副本的 ID 定位。两种入口的回执和最终 SMTP 信封必须一致。
func TestLane9SubmissionRecoveryAcrossQueueAPIs(t *testing.T) {
	for _, via := range []string{"webmail", "open"} {
		for _, outcome := range []string{"partial", "unknown"} {
			t.Run(via+"/"+outcome, func(t *testing.T) {
				smtp := startQueueFakeSMTP(t)
				a := newTestApp(t)
				stopTestWorkers(a)
				host, port := smtp.addr()
				a.updateConfig(func(c *Config) { c.SMTPHost, c.SMTPPort, c.SMTPRequireTLS = host, port, false })
				ts, web := testServerClient(t, a)
				integration := &testClient{t: t, server: ts, bearer: createTestAPITokenWithScopes(t, web, "queue-recovery", []string{"messages:read", "messages:manage"})}
				session := submissionEnvelopeSession(t, a)
				const mid = "<recovery@example.test>"
				recipients := []string{"first@example.test", "later@example.test"}
				if outcome == "partial" {
					smtp.setRcptCode(recipients[1], 451)
				} else {
					smtp.setFinal(0)
				}
				sender := session.mailbox.Address
				raw := submissionRaw(sender, strings.Join(recipients, ", "), mid)
				submit := func() {
					t.Helper()
					if err := a.submitSMTPMessage(t.Context(), session.user, session.mailbox, sender, recipients, strings.NewReader(raw)); err != nil {
						t.Fatal(err)
					}
				}
				drain := func() {
					t.Helper()
					if err := a.processDueSendQueue(t.Context()); err != nil {
						t.Fatal(err)
					}
				}
				submit()
				drain()
				var list struct{ Items []SendQueueEntry }
				if code := web.do("GET", "/api/mail/send-queue", nil, &list); code != http.StatusOK || len(list.Items) != 1 {
					t.Fatalf("list status=%d rows=%d", code, len(list.Items))
				}
				item := list.Items[0]
				if item.Status != "failed" || item.SentMessageID == "" || item.MessageID != mid || item.Retryable != (outcome == "partial") {
					t.Fatalf("status=%s retryable=%v message=%s", item.Status, item.Retryable, item.MessageID)
				}
				openPath := "/api/open/v1/send/" + item.SentMessageID
				webPath := "/api/mail/send-queue/" + item.ID
				// 审计的保留期与队列不同，不能依赖旧的失败事件防止重复投递。
				if _, err := a.db.Exec("DELETE FROM send_audit_events WHERE queue_id=? AND status='failed'", item.ID); err != nil {
					t.Fatal(err)
				}
				smtp.setFinal(250)
				smtp.setRcptCode(recipients[1], 250)
				var code int
				if via == "webmail" {
					code = web.do("POST", webPath+"/retry", nil, nil)
				} else {
					code = integration.do("POST", openPath+"/retry", nil, nil)
				}
				wantStatus, wantQueue := "relayed", "delivered"
				if outcome == "unknown" {
					if code != http.StatusConflict {
						t.Fatalf("retry after lost reply = %d", code)
					}
					if via == "webmail" {
						code = web.do("DELETE", webPath, nil, nil)
					} else {
						code = integration.do("POST", openPath+"/cancel", nil, nil)
					}
					if code != http.StatusOK {
						t.Fatalf("cancel = %d", code)
					}
					wantStatus, wantQueue = "canceled", "canceled"
				} else {
					if code != http.StatusOK {
						t.Fatalf("retry deferred = %d", code)
					}
					if got := submissionQueueRecipients(t, a, mid); !slices.Equal(got, recipients[1:]) {
						t.Fatalf("retry recipients=%v", got)
					}
				}
				// 原客户端重交完整信封。部分成功时只能投递余下的一人，结果未知时不能重投。
				submit()
				drain()
				attempts, accepted := smtp.snapshot()
				if outcome == "partial" {
					if len(attempts) != 2 || accepted != 2 || !slices.Equal(attempts[1].Rcpts, recipients[1:]) {
						t.Fatalf("partial attempts=%v accepted=%d", attempts, accepted)
					}
				} else if len(attempts) != 1 || !attempts[0].Closed {
					t.Fatalf("lost reply attempts=%v", attempts)
				}
				var result openAPISendStatus
				if code := integration.do("GET", openPath, nil, &result); code != http.StatusOK || result.QueueID != item.ID || result.Status != wantStatus || result.QueueStatus != wantQueue {
					t.Fatalf("lookup code=%d status=%s queueStatus=%s", code, result.Status, result.QueueStatus)
				}
			})
		}
	}
}
