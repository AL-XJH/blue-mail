package app

import (
	"context"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// 客户端没收到 250 会用同一 Message-ID 重投。以前「是否已发出」只看本邮箱
// Sent 目录：用户把 Sent 副本移动/删除后，重投会新插一份 Sent 并重新入队，
// 收件人收到两封。队列行（delivered/queued/sending）才是权威记录。
func TestResubmissionAfterSentCopyMovedDoesNotResend(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	a.updateConfig(func(cfg *Config) { cfg.SMTPHost = "smtp.example.test" })
	ctx := context.Background()
	user, mb, err := a.authenticateSubmission(ctx, "admin@blue-mail.local", "ChangeMe123!")
	if err != nil {
		t.Fatal(err)
	}
	const messageID = "<moved-sent-copy@example.test>"
	raw := submissionRaw(mb.Address, "person@example.test", messageID)
	if err := a.submitSMTPMessage(ctx, user, mb, mb.Address, []string{"person@example.test"}, strings.NewReader(raw)); err != nil {
		t.Fatalf("first submit: %v", err)
	}
	// 模拟首次投递成功（worker 不跑，直接落最终状态）并清掉报文。
	stamp := a.now().UTC().Format(time.RFC3339Nano)
	if _, err := a.db.ExecContext(ctx, `UPDATE send_queue SET status='delivered',delivered_at=?,mime_base64='',updated_at=? WHERE mailbox_id=? AND message_id=?`, stamp, stamp, mb.ID, messageID); err != nil {
		t.Fatal(err)
	}
	// 用户把已发送副本移到存档；Sent 去重键不会跟着移动。
	archiveID, err := a.ensureFolder(ctx, mb.ID, "Archive")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a.db.ExecContext(ctx, `UPDATE messages SET folder_id=? WHERE mailbox_id=? AND message_id=?`, archiveID, mb.ID, messageID); err != nil {
		t.Fatal(err)
	}

	if err := a.submitSMTPMessage(ctx, user, mb, mb.Address, []string{"person@example.test"}, strings.NewReader(raw)); err != nil {
		t.Fatalf("resubmit after moving Sent: %v", err)
	}
	var copies int
	if err := a.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM messages WHERE mailbox_id=? AND message_id=?`, mb.ID, messageID).Scan(&copies); err != nil {
		t.Fatal(err)
	}
	if copies != 1 {
		t.Fatalf("resubmit created %d copies of the message, want 1", copies)
	}
	var status string
	if err := a.db.QueryRowContext(ctx, `SELECT status FROM send_queue WHERE mailbox_id=? AND message_id=?`, mb.ID, messageID).Scan(&status); err != nil {
		t.Fatal(err)
	}
	if status != sendQueueStatusDelivered {
		t.Fatalf("queue status=%q after resubmit, want delivered (old code requeued it)", status)
	}
}

func TestSubmissionRetryKeepsOnlyDeferredRecipients(t *testing.T) {
	smtp := startQueueFakeSMTP(t)
	smtp.setRcptCode("later@example.test", 451)
	a := newTestApp(t)
	stopTestWorkers(a)
	host, port := smtp.addr()
	a.updateConfig(func(c *Config) { c.SMTPHost = host; c.SMTPPort = port })
	s := submissionEnvelopeSession(t, a)
	rcpts := []string{"ok@example.test", "later@example.test"}
	const mid = "<partial-smtp@example.test>"
	raw := submissionRaw(s.mailbox.Address, strings.Join(rcpts, ", "), mid)
	submit := func() {
		t.Helper()
		if err := a.submitSMTPMessage(t.Context(), s.user, s.mailbox, s.mailbox.Address, rcpts, strings.NewReader(raw)); err != nil {
			t.Fatal(err)
		}
	}
	submit()
	if err := a.processDueSendQueue(t.Context()); err != nil {
		t.Fatal(err)
	}
	submit()
	if got := submissionQueueRecipients(t, a, mid); strings.Join(got, ",") != rcpts[1] {
		t.Fatalf("retry expanded envelope: %v", got)
	}
	if _, err := a.db.Exec("UPDATE send_queue SET next_attempt_at='' WHERE message_id=?", mid); err != nil {
		t.Fatal(err)
	}
	if err := a.processDueSendQueue(t.Context()); err != nil {
		t.Fatal(err)
	}
	// A later 451 for the only remaining address must not erase partial acceptance.
	submit()
	if got := submissionQueueRecipients(t, a, mid); strings.Join(got, ",") != rcpts[1] {
		t.Fatalf("second retry expanded envelope: %v", got)
	}
	smtp.setRcptCode(rcpts[1], 250)
	if _, err := a.db.Exec("UPDATE send_queue SET next_attempt_at='' WHERE message_id=?", mid); err != nil {
		t.Fatal(err)
	}
	if err := a.processDueSendQueue(t.Context()); err != nil {
		t.Fatal(err)
	}
	attempts, accepted := smtp.snapshot()
	if accepted != 2 || len(attempts) != 3 || strings.Join(attempts[2].Rcpts, ",") != rcpts[1] {
		t.Fatalf("attempts=%+v accepted=%d", attempts, accepted)
	}
}

func TestSubmissionLocalOnlyDuplicateWithRelay(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	a.updateConfig(func(c *Config) { c.SMTPHost = "smtp.example.test" })
	s := submissionEnvelopeSession(t, a)
	s.user.Role = "user"
	s.user.Limits.SMTPDailyLimit = 1
	const mid = "<local-only-retry@example.test>"
	mb := s.mailbox
	raw := submissionRaw(mb.Address, mb.Address, mid)
	submit := func() error {
		return a.submitSMTPMessage(t.Context(), s.user, mb, mb.Address, []string{mb.Address}, strings.NewReader(raw))
	}
	if err := submit(); err != nil {
		t.Fatal(err)
	}
	if err := submit(); err != nil {
		t.Errorf("retry with Sent copy: %v", err)
	}
	sentID, _, _, _, _ := sentCopyForTest(t, a, mb.ID, mid)
	archive, err := a.ensureFolder(t.Context(), mb.ID, "Archive")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a.db.Exec("UPDATE messages SET folder_id=? WHERE id=?", archive, sentID); err != nil {
		t.Fatal(err)
	}
	if err := submit(); err != nil {
		t.Errorf("retry after moving Sent copy: %v", err)
	}
	s.user.Limits.SMTPDailyLimit = 10
	if err := submit(); err != nil {
		t.Fatal(err)
	}
	var charges, jobs, copies, queued int
	if err := a.db.QueryRow("SELECT (SELECT COUNT(*) FROM smtp_send_events WHERE mailbox_id=?),(SELECT COUNT(*) FROM local_delivery_jobs WHERE target_mailbox_id=?),(SELECT COUNT(*) FROM messages WHERE mailbox_id=? AND message_id=?),(SELECT COUNT(*) FROM send_queue WHERE message_id=?)", mb.ID, mb.ID, mb.ID, mid, mid).Scan(&charges, &jobs, &copies, &queued); err != nil {
		t.Fatal(err)
	}
	if charges != 1 || jobs != 1 || copies != 2 || queued != 0 {
		t.Fatalf("local retry charges=%d jobs=%d copies=%d smtp rows=%d", charges, jobs, copies, queued)
	}
}

func TestSubmissionConcurrentRetransmitChargesOnce(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	s := submissionEnvelopeSession(t, a)
	s.user.Role = "user"
	s.user.Limits.SMTPDailyLimit = 50
	const mid = "<parallel-retry@example.test>"
	const rcpt = "recipient@example.test"
	raw := submissionRaw(s.mailbox.Address, rcpt, mid)
	start := make(chan struct{})
	const count = 8
	done := make(chan error, count)
	for range count {
		go func() {
			<-start
			done <- a.submitSMTPMessage(t.Context(), s.user, s.mailbox, s.mailbox.Address, []string{rcpt}, strings.NewReader(raw))
		}()
	}
	close(start)
	for range count {
		if err := <-done; err != nil {
			t.Errorf("concurrent submit: %v", err)
		}
	}
	var charges, accepted, copies, jobs int
	if err := a.db.QueryRow("SELECT (SELECT COUNT(*) FROM smtp_send_events WHERE mailbox_id=?),(SELECT COUNT(*) FROM send_audit_events WHERE mailbox_id=? AND event=?),(SELECT COUNT(*) FROM messages WHERE mailbox_id=? AND message_id=?),(SELECT COUNT(*) FROM send_queue WHERE message_id=?)", s.mailbox.ID, s.mailbox.ID, sendAuditAccepted, s.mailbox.ID, mid, mid).Scan(&charges, &accepted, &copies, &jobs); err != nil {
		t.Fatal(err)
	}
	if charges != 1 || accepted != 1 || copies != 1 || jobs != 1 {
		t.Fatalf("retransmit charges=%d accepted=%d copies=%d jobs=%d", charges, accepted, copies, jobs)
	}
}

func TestSubmissionCanceledUnknownOutcomeDoesNotResend(t *testing.T) {
	for _, stage := range []string{"lost-reply", "interrupted"} {
		t.Run(stage, func(t *testing.T) {
			smtp := startQueueFakeSMTP(t)
			smtp.setFinal(0)
			a := newTestApp(t)
			stopTestWorkers(a)
			host, port := smtp.addr()
			a.updateConfig(func(c *Config) { c.SMTPHost = host; c.SMTPPort = port })
			s := submissionEnvelopeSession(t, a)
			s.user.Role = "user"
			s.user.Limits.SMTPDailyLimit = 10
			const mid = "<canceled-unknown@example.test>"
			const rcpt = "ok@example.test"
			submit := func() {
				t.Helper()
				if err := a.submitSMTPMessage(t.Context(), s.user, s.mailbox, s.mailbox.Address, []string{rcpt}, strings.NewReader(submissionRaw(s.mailbox.Address, rcpt, mid))); err != nil {
					t.Fatal(err)
				}
			}
			submit()
			var id, sent string
			if err := a.db.QueryRow("SELECT id,sent_message_id FROM send_queue WHERE message_id=?", mid).Scan(&id, &sent); err != nil {
				t.Fatal(err)
			}
			wantAttempts := 1
			if stage == "interrupted" {
				wantAttempts = 0
				if _, err := a.db.Exec("UPDATE send_queue SET status='sending',attempt_count=max_attempts,lease_until='' WHERE id=?", id); err != nil {
					t.Fatal(err)
				}
				if err := a.recoverStaleSendQueueItems(t.Context()); err != nil {
					t.Fatal(err)
				}
				if err := a.deleteMessage(t.Context(), sent); err != nil {
					t.Fatal(err)
				}
			} else {
				a.processSendQueueItem(t.Context(), id)
			}
			if status, _, reason, _ := queueRow(t, a, id); status != "failed" || !sendQueueFailureOutcomeUnknown(reason) {
				t.Fatalf("status=%s reason=%s", status, reason)
			}
			// 审计可能先于队列记录被清理。
			if _, err := a.db.Exec("DELETE FROM send_audit_events WHERE queue_id=? AND status='failed'", id); err != nil {
				t.Fatal(err)
			}
			req := adminSendRetryRequest(id)
			req.Method = "DELETE"
			req.URL.Path = "/api/admin/delivery-queue/send/" + id
			rec := httptest.NewRecorder()
			a.handleAdminDeliveryQueueCancel(rec, req)
			if rec.Code != 200 {
				t.Fatalf("cancel %d %s", rec.Code, rec.Body.String())
			}
			if _, _, reason, _ := queueRow(t, a, id); !sendQueueFailureOutcomeUnknown(reason) {
				t.Fatalf("admin cancel dropped outcome: %q", reason)
			}
			// 用户取消等其他入口也会清空 last_error。
			if _, err := a.db.Exec("UPDATE send_queue SET last_error='' WHERE id=?", id); err != nil {
				t.Fatal(err)
			}
			smtp.setFinal(250)
			submit()
			if err := a.processDueSendQueue(t.Context()); err != nil {
				t.Fatal(err)
			}
			attempts, accepted := smtp.snapshot()
			status, _, _, _ := queueRow(t, a, id)
			var charges int
			if err := a.db.QueryRow("SELECT COUNT(*) FROM smtp_send_events WHERE mailbox_id=?", s.mailbox.ID).Scan(&charges); err != nil || charges != 1 || len(attempts) != wantAttempts || accepted != 0 || status != "canceled" {
				t.Fatalf("status=%s attempts=%+v accepted=%d charges=%d err=%v", status, attempts, accepted, charges, err)
			}
		})
	}
}

// 第一次 DATA 已投递给 ok，第二次只剩 later 且再次临时失败。即便第一次
// 失败审计未写入，第二次失败也不能让同一 Message-ID 恢复完整信封。
func TestSubmissionPartialReplayWithoutAudit(t *testing.T) {
	smtp := startQueueFakeSMTP(t)
	a := newTestApp(t)
	stopTestWorkers(a)
	host, port := smtp.addr()
	a.updateConfig(func(cfg *Config) { cfg.SMTPHost = host; cfg.SMTPPort = port; cfg.SMTPRequireTLS = false })
	s := submissionEnvelopeSession(t, a)
	const mid = "<partial-no-audit@example.test>"
	recipients := []string{"ok@example.test", "later@example.test"}
	smtp.setRcptCode(recipients[1], 451)
	raw := submissionRaw(s.mailbox.Address, strings.Join(recipients, ", "), mid)
	submit := func() {
		t.Helper()
		if err := a.submitSMTPMessage(t.Context(), s.user, s.mailbox, s.mailbox.Address, recipients, strings.NewReader(raw)); err != nil {
			t.Fatal(err)
		}
	}
	submit()
	if _, err := a.db.Exec(`CREATE TRIGGER fail_retry_audit BEFORE INSERT ON send_audit_events WHEN NEW.status='failed' BEGIN SELECT RAISE(ABORT,'audit unavailable'); END`); err != nil {
		t.Fatal(err)
	}
	runDue := func() {
		t.Helper()
		if _, err := a.db.Exec(`UPDATE send_queue SET next_attempt_at='' WHERE message_id=?`, mid); err != nil {
			t.Fatal(err)
		}
		if err := a.processDueSendQueue(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	runDue()
	runDue()
	if got := submissionQueueRecipients(t, a, mid); len(got) != 1 || got[0] != recipients[1] {
		t.Fatalf("before replay: %v", got)
	}
	submit()
	smtp.setRcptCode(recipients[1], 250)
	runDue()
	attempts, accepted := smtp.snapshot()
	if len(attempts) != 3 || accepted != 2 || strings.Join(attempts[2].Rcpts, ",") != recipients[1] {
		t.Fatalf("attempts=%+v accepted=%d", attempts, accepted)
	}
}

func TestSubmissionReplayGuardMigration(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	ctx := t.Context()
	exec := func(query string) {
		t.Helper()
		if _, err := a.db.ExecContext(ctx, query); err != nil {
			t.Fatal(err)
		}
	}
	exec(`ALTER TABLE send_queue DROP COLUMN submission_replay_blocked`)
	for _, id := range []string{"partial", "unknown", "ordinary"} {
		insertStuckSendQueueRow(t, a, id, 1, 5, "YQ==")
	}
	exec(`UPDATE send_queue SET source='submission',status='failed',sent_message_id=id,last_error='451 temporary failure'`)
	exec(`UPDATE send_queue SET last_error='delivery outcome unknown' WHERE id='unknown'`)
	// 同一行若已换过已发副本，旧副本的失败审计不能阻止普通失败重发。
	exec(`INSERT INTO send_audit_events(id,queue_id,sent_message_id,source,event,status,error,created_at) VALUES
        ('a','partial','partial','submission','retry','failed','recipients deferred: later',''),
        ('b','ordinary','previous','submission','retry','failed','recipients deferred: later','')`)
	if err := a.migrateQueueLeases(ctx); err != nil {
		t.Fatal(err)
	}
	exec(`DELETE FROM send_audit_events`)
	exec(`UPDATE send_queue SET last_error=''`)
	if err := a.migrateQueueLeases(ctx); err != nil {
		t.Fatal(err)
	}
	for id, want := range map[string]bool{"partial": false, "unknown": false, "ordinary": true} {
		if retry, err := a.smtpResubmitNeedsRequeue(ctx, id); err != nil || retry != want {
			t.Errorf("%s: retry=%v want=%v err=%v", id, retry, want, err)
		}
	}
}

func TestSubmissionLocalReceiptSurvivesJobCleanup(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	a.updateConfig(func(c *Config) { c.SMTPHost = "smtp.example.test" })
	s := submissionEnvelopeSession(t, a)
	s.user.Role = "user"
	s.user.Limits.SMTPDailyLimit = 10
	mb := s.mailbox
	ctx := t.Context()
	const mid = "<local-receipt@example.test>"
	raw := []byte(submissionRaw(mb.Address, mb.Address, mid))
	submit := func(rcpt string) error { return a.submitSMTPBytes(ctx, s.user, mb, mb.Address, []string{rcpt}, raw) }
	if err := submit(mb.Address); err != nil {
		t.Fatal(err)
	}
	sentID, _, _, _, _ := sentCopyForTest(t, a, mb.ID, mid)
	res, err := a.db.Exec(localDeliveryCleanupSQL, localDeliveryTimestamp(a.now().Add(time.Minute)))
	if err != nil {
		t.Fatal(err)
	}
	if n, err := res.RowsAffected(); err != nil || n != 1 {
		t.Fatalf("cleaned=%d err=%v", n, err)
	}
	for _, moved := range []bool{false, true} {
		if moved {
			archive, err := a.ensureFolder(ctx, mb.ID, "Archive")
			if err != nil {
				t.Fatal(err)
			}
			if _, err := a.db.Exec("UPDATE messages SET folder_id=? WHERE id=?", archive, sentID); err != nil {
				t.Fatal(err)
			}
		}
		if err := submit(mb.Address); err != nil {
			t.Fatal(err)
		}
		var jobs, charges, copies int
		if err := a.db.QueryRow(`SELECT (SELECT COUNT(*) FROM local_delivery_jobs),(SELECT COUNT(*) FROM smtp_send_events WHERE mailbox_id=?),(SELECT COUNT(*) FROM messages WHERE message_id=?)`, mb.ID, mid).Scan(&jobs, &charges, &copies); err != nil || jobs != 0 || charges != 1 || copies != 2 {
			t.Fatalf("moved=%v jobs=%d charges=%d copies=%d err=%v", moved, jobs, charges, copies, err)
		}
		if err := submit("other@example.test"); err == nil {
			t.Fatal("accepted changed RCPT after local delivery")
		}
	}
}

func TestSubmissionReplayAfterClearingRelayHistory(t *testing.T) {
	for _, tc := range []struct {
		name        string
		reply, want int
	}{{"delivered", 250, 1}, {"unknown", 0, 1}, {"refused", 550, 2}} {
		t.Run(tc.name, func(t *testing.T) {
			smtp := startQueueFakeSMTP(t)
			smtp.setFinal(tc.reply)
			a := newTestApp(t)
			stopTestWorkers(a)
			host, port := smtp.addr()
			a.updateConfig(func(c *Config) { c.SMTPHost = host; c.SMTPPort = port; c.SMTPRequireTLS = false; c.SMTPUsername = "" })
			s := submissionEnvelopeSession(t, a)
			mb := s.mailbox
			ctx := t.Context()
			const mid = "<cleared-relay@example.test>"
			const rcpt = "recipient@example.test"
			const visible = "header-only@example.test"
			raw := []byte(submissionRaw(mb.Address, visible, mid))
			submit := func(rcpt string) error { return a.submitSMTPBytes(ctx, s.user, mb, mb.Address, []string{rcpt}, raw) }
			if err := submit(rcpt); err != nil {
				t.Fatal(err)
			}
			if err := a.processDueSendQueue(ctx); err != nil {
				t.Fatal(err)
			}
			req := httptest.NewRequest("POST", "/api/mail/send-queue/clear?mailboxId="+mb.ID, nil)
			req = req.WithContext(context.WithValue(req.Context(), userContextKey, s.user))
			rec := httptest.NewRecorder()
			a.handleClearSendQueue(rec, req)
			if rec.Code != 200 {
				t.Fatalf("clear: %d %s", rec.Code, rec.Body.String())
			}
			var left int
			if err := a.db.QueryRow("SELECT COUNT(*) FROM send_queue WHERE message_id=?", mid).Scan(&left); err != nil || left != 0 {
				t.Fatalf("remaining rows=%d err=%v", left, err)
			}
			if tc.reply == 0 {
				archive, err := a.ensureFolder(ctx, mb.ID, "Archive")
				if err != nil {
					t.Fatal(err)
				}
				if _, err := a.db.Exec("UPDATE messages SET folder_id=? WHERE message_id=?", archive, mid); err != nil {
					t.Fatal(err)
				}
			}
			smtp.setFinal(250)
			if err := submit(rcpt); err != nil {
				t.Fatal(err)
			}
			if err := a.processDueSendQueue(ctx); err != nil {
				t.Fatal(err)
			}
			if attempts, _ := smtp.snapshot(); len(attempts) != tc.want {
				t.Fatalf("relay attempts=%v, want %d", attempts, tc.want)
			}
			if err := submit(visible); err == nil {
				t.Fatal("accepted an address outside the original envelope")
			}
		})
	}
}
