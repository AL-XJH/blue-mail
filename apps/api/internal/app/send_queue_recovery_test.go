package app

import (
	"context"
	"database/sql"
	"encoding/base64"
	"errors"
	"net/textproto"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func insertStuckSendQueueRow(t *testing.T, a *App, id string, attempts, maxAttempts int, payload string) {
	t.Helper()
	ctx := context.Background()
	var mailboxID, userID string
	if err := a.db.QueryRowContext(ctx, `SELECT id FROM mailboxes LIMIT 1`).Scan(&mailboxID); err != nil {
		t.Fatalf("load mailbox: %v", err)
	}
	if err := a.db.QueryRowContext(ctx, `SELECT id FROM users LIMIT 1`).Scan(&userID); err != nil {
		t.Fatalf("load user: %v", err)
	}
	now := a.now().UTC()
	old := now.Add(-2 * sendQueueStaleAfter).Format(time.RFC3339Nano)
	_, err := a.db.ExecContext(ctx, `INSERT INTO send_queue(id,user_id,mailbox_id,sent_message_id,message_id,source,mail_from,header_from,recipients_json,mime_base64,status,attempt_count,max_attempts,next_attempt_at,last_error,lease_owner,lease_token,lease_until,created_at,updated_at)
		VALUES(?,?,?,'','','webmail','admin@blue-mail.local','admin@blue-mail.local','["person@example.com"]',?,?,?,?,?,?,?,?,?,?,?)`,
		id, userID, mailboxID, payload, sendQueueStatusSending, attempts, maxAttempts, old, "", "test-worker", "lease-"+id, old, old, old)
	if err != nil {
		t.Fatalf("insert send queue row: %v", err)
	}
}

// 最后一次尝试时进程崩溃的行以前会永远停在 sending：恢复查询里带着
// attempt_count<max_attempts 过滤，谁也看不到它。现在必须收尾成 failed。
func TestRecoverStaleSendQueueFailsExhaustedRows(t *testing.T) {
	a := newTestApp(t)
	insertStuckSendQueueRow(t, a, "snd_stuck_exhausted", 3, 3, base64.StdEncoding.EncodeToString([]byte("Subject: x\r\n\r\nbody")))

	if err := a.recoverStaleSendQueueItems(context.Background()); err != nil {
		t.Fatalf("recover: %v", err)
	}
	var status string
	var lastError string
	if err := a.db.QueryRow(`SELECT status,last_error FROM send_queue WHERE id=?`, "snd_stuck_exhausted").Scan(&status, &lastError); err != nil {
		t.Fatalf("load row: %v", err)
	}
	if status != sendQueueStatusFailed {
		t.Fatalf("status=%q, want %q (last_error=%q)", status, sendQueueStatusFailed, lastError)
	}
	if !sendQueueFailureOutcomeUnknown(lastError) {
		t.Fatalf("last attempt interrupted must be treated as unknown outcome, last_error=%q", lastError)
	}
	var userID string
	if err := a.db.QueryRow(`SELECT user_id FROM send_queue WHERE id=?`, "snd_stuck_exhausted").Scan(&userID); err != nil {
		t.Fatalf("load owner: %v", err)
	}
	entry, err := a.loadSendQueueEntryForUser(context.Background(), "snd_stuck_exhausted", userID)
	if err != nil {
		t.Fatalf("load entry: %v", err)
	}
	// 结果未知的行不能给「重试」按钮：服务器很可能已经收下这封信。
	if entry.Retryable {
		t.Fatalf("recovered last attempt is marked retryable (state=%q error=%q)", entry.RetryState, entry.LastError)
	}
}

// 恢复只处理租约，不读正文；坏载荷在 claim 那一步收尾成失败，
// 而且不能因为一行坏数据让整轮恢复失败。
func TestRecoverStaleSendQueueSkipsCorruptPayload(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	insertStuckSendQueueRow(t, a, "snd_corrupt", 1, 5, "!!!not-base64!!!")
	insertStuckSendQueueRow(t, a, "snd_healthy", 1, 5, base64.StdEncoding.EncodeToString([]byte("Subject: ok\r\n\r\nbody")))

	if err := a.recoverStaleSendQueueItems(context.Background()); err != nil {
		t.Fatalf("recover should not fail on a corrupt row: %v", err)
	}
	var corruptStatus, healthyStatus string
	if err := a.db.QueryRow(`SELECT status FROM send_queue WHERE id=?`, "snd_corrupt").Scan(&corruptStatus); err != nil {
		t.Fatalf("load corrupt row: %v", err)
	}
	if err := a.db.QueryRow(`SELECT status FROM send_queue WHERE id=?`, "snd_healthy").Scan(&healthyStatus); err != nil {
		t.Fatalf("load healthy row: %v", err)
	}
	// 恢复阶段不看载荷，两行都回到队列。
	if corruptStatus != sendQueueStatusQueued {
		t.Fatalf("corrupt row status=%q, want queued", corruptStatus)
	}
	if healthyStatus != sendQueueStatusQueued {
		t.Fatalf("healthy row status=%q, want queued", healthyStatus)
	}

	// claim 时才发现载荷坏了 —— 就地收尾成失败，不再无限重试。
	a.processSendQueueItem(context.Background(), "snd_corrupt")
	var status, lastError string
	if err := a.db.QueryRow(`SELECT status,last_error FROM send_queue WHERE id=?`, "snd_corrupt").Scan(&status, &lastError); err != nil {
		t.Fatalf("load corrupt row: %v", err)
	}
	if status != sendQueueStatusFailed {
		t.Fatalf("corrupt row status=%q, want failed (last_error=%q)", status, lastError)
	}
	if !strings.Contains(lastError, "corrupt") {
		t.Fatalf("last_error=%q, want corrupt payload reason", lastError)
	}
}

func TestPermanentSMTPFailureClassification(t *testing.T) {
	cases := []struct {
		code      int
		permanent bool
	}{
		{550, true},
		{553, true},
		{554, true},
		{450, false},
		{451, false},
		{452, false},
		{421, false},
	}
	for _, tc := range cases {
		err := &textproto.Error{Code: tc.code, Msg: "smtp failure"}
		if got := permanentSMTPFailure(err); got != tc.permanent {
			t.Fatalf("code %d: permanent=%v, want %v", tc.code, got, tc.permanent)
		}
	}
	if permanentSMTPFailure(context.DeadlineExceeded) {
		t.Fatal("non-SMTP errors must stay retryable")
	}
}

func insertQueuedSendQueueRow(t *testing.T, a *App, id string) {
	t.Helper()
	ctx := context.Background()
	var mailboxID, userID string
	if err := a.db.QueryRowContext(ctx, `SELECT id FROM mailboxes LIMIT 1`).Scan(&mailboxID); err != nil {
		t.Fatalf("load mailbox: %v", err)
	}
	if err := a.db.QueryRowContext(ctx, `SELECT id FROM users LIMIT 1`).Scan(&userID); err != nil {
		t.Fatalf("load user: %v", err)
	}
	now := a.now().UTC().Format(time.RFC3339Nano)
	_, err := a.db.ExecContext(ctx, `INSERT INTO send_queue(id,user_id,mailbox_id,sent_message_id,message_id,source,mail_from,header_from,recipients_json,mime_base64,status,attempt_count,max_attempts,next_attempt_at,last_error,created_at,updated_at)
		VALUES(?,?,?,'','','webmail','admin@blue-mail.local','admin@blue-mail.local','["person@example.com"]',?,?,0,5,?,'',?,?)`,
		id, userID, mailboxID, base64.StdEncoding.EncodeToString([]byte("Subject: x\r\n\r\nbody")), sendQueueStatusQueued, now, now, now)
	if err != nil {
		t.Fatalf("insert queued row: %v", err)
	}
}

// 5xx 重试也没用，标记失败时不应该再安排 6 小时后的重试。
func TestMarkSendQueueFailedStopsRetryingPermanentErrors(t *testing.T) {
	a := newTestApp(t)
	insertQueuedSendQueueRow(t, a, "snd_perm")
	item, err := a.claimSendQueueItem(context.Background(), "snd_perm")
	if err != nil {
		t.Fatalf("claim: %v", err)
	}
	a.markSendQueueFailed(context.Background(), item, &textproto.Error{Code: 550, Msg: "no such user"})

	var status, nextAttempt string
	if err := a.db.QueryRow(`SELECT status,next_attempt_at FROM send_queue WHERE id=?`, "snd_perm").Scan(&status, &nextAttempt); err != nil {
		t.Fatalf("load row: %v", err)
	}
	if status != sendQueueStatusFailed {
		t.Fatalf("status=%q, want failed", status)
	}
	parsed, err := time.Parse(time.RFC3339Nano, nextAttempt)
	if err != nil {
		t.Fatalf("parse next_attempt_at %q: %v", nextAttempt, err)
	}
	if parsed.Sub(a.now().UTC()) < 24*time.Hour {
		t.Fatalf("next_attempt_at=%s, want a far-future parking time", nextAttempt)
	}
}

func TestRecordRejectedSendRecipientsPersistsDeliveryEvent(t *testing.T) {
	a := newTestApp(t)
	item := sendQueueItem{ID: "snd_reject", SentMessageID: "msg_reject", MessageID: "<reject@example.test>"}
	a.recordRejectedSendRecipients(context.Background(), item, map[string]string{"bad@example.test": "550 5.1.1 no such user"})
	var status, reason string
	if err := a.db.QueryRow(`SELECT status,reason FROM delivery_events WHERE sent_message_id=? AND recipient=?`, item.SentMessageID, "bad@example.test").Scan(&status, &reason); err != nil {
		t.Fatalf("rejected recipient event missing: %v", err)
	}
	if status != "rejected" || !strings.Contains(reason, "550") {
		t.Fatalf("delivery event status=%q reason=%q", status, reason)
	}
}

func TestSendQueueMarkerFailurePreservesPayload(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	for _, id := range []string{"unreadable", "truncated", "empty", "invalid_time"} {
		insertQueuedSendQueueRow(t, a, id)
		path := a.sendQueueDeliveredMarkerPath(id)
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		if id == "unreadable" {
			if err := os.Mkdir(path, 0700); err != nil {
				t.Fatal(err)
			}
		} else if err := os.WriteFile(path, []byte(map[string]string{"truncated": "{", "invalid_time": "garbage"}[id]), 0600); err != nil {
			t.Fatal(err)
		}
		if item, err := a.claimSendQueueItem(t.Context(), id); err == nil || item.ID != "" {
			t.Errorf("%s: permitted delivery with unreadable marker", id)
		}
		var status, payload string
		if err := a.db.QueryRow("SELECT status,mime_base64 FROM send_queue WHERE id=?", id).Scan(&status, &payload); err != nil || status == "delivered" || payload == "" {
			t.Errorf("%s: status=%q payload length=%d err=%v", id, status, len(payload), err)
		}
	}
}

// The owner can renew the same token after recovery has read its candidates.
func TestRecoverStaleSendQueueRespectsConcurrentRenewal(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	ids := []string{"exhausted", "accepted", "partial", "retry"}
	for _, id := range ids {
		insertStuckSendQueueRow(t, a, id, 1, 2, "cGF5bG9hZA==")
	}
	if _, err := a.db.Exec("UPDATE send_queue SET max_attempts=1 WHERE id='exhausted'"); err != nil {
		t.Fatal(err)
	}
	if err := a.writeSendQueueDeliveredMarker("accepted"); err != nil {
		t.Fatal(err)
	}
	if err := a.writeSendQueueDeferredMarker("partial", map[string]string{"person@example.com": "451 temporary"}); err != nil {
		t.Fatal(err)
	}
	now := a.now().UTC()
	// 续租在过期前取时，但写锁直到恢复扫描结束后才可用。原租约恰好在扫描时到期。
	if _, err := a.db.Exec("UPDATE send_queue SET lease_until=?", queueTimestamp(now)); err != nil {
		t.Fatal(err)
	}
	owner := &App{db: a.db}
	owner.setNow(func() time.Time { return now.Add(-time.Second) })
	ticks := 0
	a.setNow(func() time.Time {
		ticks++
		// Recovery reads the cutoff and expiry before SELECT, then timestamps its writes.
		if ticks == 3 {
			for _, id := range ids {
				ok, err := owner.renewSendQueueLease(sendQueueItem{ID: id, LeaseToken: "lease-" + id})
				if err != nil || !ok {
					t.Fatalf("renew %s: ok=%v err=%v", id, ok, err)
				}
			}
		}
		return now
	})
	if err := a.recoverStaleSendQueueItems(t.Context()); err != nil {
		t.Fatal(err)
	}
	if ticks < 3 {
		t.Fatal("renewal did not run")
	}
	for _, id := range ids {
		var status, token, payload string
		if err := a.db.QueryRow("SELECT status,lease_token,mime_base64 FROM send_queue WHERE id=?", id).Scan(&status, &token, &payload); err != nil {
			t.Fatal(err)
		}
		if status != "sending" || token != "lease-"+id || payload == "" {
			t.Errorf("%s: status=%s token=%q payload=%d", id, status, token, len(payload))
		}
		has, err := a.hasSendQueueDeliveredMarker(id)
		if err != nil || has != (id == "accepted" || id == "partial") {
			t.Errorf("%s: marker=%v err=%v", id, has, err)
		}
	}
	var n int
	if err := a.db.QueryRow("SELECT COUNT(*) FROM send_audit_events").Scan(&n); err != nil || n != 0 {
		t.Fatalf("spurious audit events=%d err=%v", n, err)
	}
}

func TestRecoverStaleSendQueueSkipsFullBatchOfBrokenMarkers(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	for range 20 {
		id := newID("broken")
		insertStuckSendQueueRow(t, a, id, 1, 5, "cGF5bG9hZA==")
		if err := a.writeSendQueueDeliveredMarker(id); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(a.sendQueueDeliveredMarkerPath(id), []byte("{"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	insertStuckSendQueueRow(t, a, "legacy", 1, 5, "cGF5bG9hZA==")
	if _, err := a.db.Exec("UPDATE send_queue SET lease_until=NULL WHERE id='legacy'"); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := a.recoverStaleSendQueueItems(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	if status, _, _, _ := queueRow(t, a, "legacy"); status != "queued" {
		t.Fatalf("legacy job starved: %s", status)
	}
	var preserved int
	if err := a.db.QueryRow("SELECT COUNT(*) FROM send_queue WHERE status='sending' AND mime_base64<>'' AND attempt_count=1").Scan(&preserved); err != nil || preserved != 20 {
		t.Fatalf("preserved=%d err=%v", preserved, err)
	}
}

func TestSendQueueDeliveryTimestampPreventsReplay(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	ctx := t.Context()
	for _, status := range []string{"queued", "failed", "sending", "canceled"} {
		id := "snd_stamped_" + status
		insertStuckSendQueueRow(t, a, id, 1, 5, "eA==")
		if _, err := a.db.Exec("UPDATE send_queue SET status=?,delivered_at=updated_at,sent_message_id=? WHERE id=?", status, id, id); err != nil {
			t.Fatal(err)
		}
		if retry, err := a.smtpResubmitNeedsRequeue(ctx, id); err != nil || retry {
			t.Errorf("%s: requeue=%t err=%v", status, retry, err)
		}
	}
	if err := a.recoverStaleSendQueueItems(ctx); err != nil {
		t.Fatal(err)
	}
	if ids, err := a.dueSendQueueIDs(ctx); err != nil || len(ids) != 0 {
		t.Errorf("due=%v err=%v", ids, err)
	}
	for _, status := range []string{"queued", "failed", "sending"} {
		id := "snd_stamped_" + status
		if _, err := a.claimSendQueueItem(ctx, id); !errors.Is(err, sql.ErrNoRows) {
			t.Errorf("%s: claim err=%v", status, err)
		}
		var state string
		if err := a.db.QueryRow("SELECT status FROM send_queue WHERE id=?", id).Scan(&state); err != nil || state != status {
			t.Errorf("%s: new state=%q err=%v", status, state, err)
		}
	}
}

func TestSendQueueRejectsIncompleteEnvelope(t *testing.T) {
	smtp := startQueueFakeSMTP(t)
	a, id := queueFixture(t, smtp)
	user, mb := defaultAdminUserAndMailbox(t, a)
	for _, addresses := range [][]string{nil, {"ok@example.test", "bad"}, {"ok@example.test", "other\r\n@example.test"}} {
		in := sendQueueInput{UserID: user.ID, MailboxID: mb.ID, MailFrom: mb.Address, HeaderFrom: mb.Address, Source: sendSourceWebmail, Recipients: addresses, MIMEBytes: []byte("Subject: example\r\n\r\nbody")}
		if q, err := a.enqueueDelivery(t.Context(), &in, []localDeliveryJob{{sourceID: "source", target: mb.ID, payload: "{}"}}); !errors.Is(err, errInvalidRecipient) || q != "" {
			t.Errorf("incomplete envelope accepted id=%q err=%v", q, err)
		}
	}
	var local int
	if err := a.db.QueryRow("SELECT COUNT(*) FROM local_delivery_jobs").Scan(&local); err != nil || local != 0 {
		t.Errorf("partial local handoff jobs=%d err=%v", local, err)
	}
	for _, raw := range []string{"[]", "broken", jsonEncode([]string{"ok@example.test", "bad"})} {
		if _, err := a.db.Exec("UPDATE send_queue SET status='queued',next_attempt_at='',recipients_json=? WHERE id=?", raw, id); err != nil {
			t.Fatal(err)
		}
		a.processSendQueueItem(t.Context(), id)
		status, _, reason, next := queueRow(t, a, id)
		if status != "failed" || !strings.Contains(reason, "recipient") || next.Before(a.now().Add(sendQueueTerminalAttemptHorizon)) {
			t.Errorf("envelope=%q status=%s reason=%q next=%v", raw, status, reason, next)
		}
	}
	if attempts, _ := smtp.snapshot(); len(attempts) != 0 {
		t.Fatalf("unexpected SMTP attempts: %v", attempts)
	}
}

func TestSendQueueRecoversResultsWhileRelayDisabled(t *testing.T) {
	smtp := startQueueFakeSMTP(t)
	a, queued := queueFixture(t, smtp)
	host, _ := smtp.addr()
	a.updateConfig(func(c *Config) { c.SMTPHost = "" })
	for id, marker := range map[string]sendQueueMarkerPayload{
		"accepted": {},
		"partial":  {Deferred: map[string]string{"person@example.com": "451 temporary"}},
		"unknown":  {Unknown: true},
	} {
		insertStuckSendQueueRow(t, a, id, 1, 5, "YWJj")
		marker.LeaseToken = "lease-" + id
		if err := a.writeSendQueueMarker(id, marker); err != nil {
			t.Fatal(err)
		}
	}
	for range 2 {
		if err := a.processDueSendQueue(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	if status, n, _, _ := queueRow(t, a, queued); status != "queued" || n != 0 {
		t.Fatalf("queued=%s attempts=%d", status, n)
	}
	if status, n, _, _ := queueRow(t, a, "accepted"); status != "delivered" || n != 1 {
		t.Fatalf("accepted=%s attempts=%d", status, n)
	}
	if status, n, reason, next := queueRow(t, a, "partial"); status != "failed" || n != 1 || !next.After(a.now()) || !strings.Contains(reason, "451") {
		t.Fatalf("partial=%s attempts=%d error=%q next=%v", status, n, reason, next)
	}
	if status, n, reason, _ := queueRow(t, a, "unknown"); status != "failed" || n != 1 || !sendQueueFailureOutcomeUnknown(reason) {
		t.Fatalf("unknown=%s attempts=%d error=%q", status, n, reason)
	}
	if calls, _ := smtp.snapshot(); len(calls) != 0 {
		t.Fatal("SMTP used while disabled")
	}
	a.updateConfig(func(c *Config) { c.SMTPHost = host })
	if err := a.processDueSendQueue(t.Context()); err != nil {
		t.Fatal(err)
	}
	if status, n, _, _ := queueRow(t, a, queued); status != "delivered" || n != 1 {
		t.Fatalf("resumed=%s attempts=%d", status, n)
	}
	if calls, accepted := smtp.snapshot(); len(calls) != 1 || accepted != 1 {
		t.Fatalf("SMTP=%v accepted=%d", calls, accepted)
	}
}

func TestSendQueueDisablingRelayDuringClaimRefundsAttempt(t *testing.T) {
	smtp := startQueueFakeSMTP(t)
	a, id := queueFixture(t, smtp)
	if _, err := a.db.Exec("UPDATE send_queue SET max_attempts=1 WHERE id=?", id); err != nil {
		t.Fatal(err)
	}
	now := a.now().UTC()
	ticks := 0
	a.setNow(func() time.Time {
		ticks++
		if ticks == 2 {
			a.updateConfig(func(c *Config) { c.SMTPHost = " " })
		}
		return now
	})
	a.processSendQueueItem(t.Context(), id)
	status, n, reason, _ := queueRow(t, a, id)
	if calls, _ := smtp.snapshot(); ticks < 2 || len(calls) != 0 || status != "queued" || n != 0 || reason != "" {
		t.Fatalf("SMTP=%v status=%s attempts=%d error=%q", calls, status, n, reason)
	}
	host, _ := smtp.addr()
	a.updateConfig(func(c *Config) { c.SMTPHost = host })
	a.processSendQueueItem(t.Context(), id)
	if status, n, _, _ := queueRow(t, a, id); status != "delivered" || n != 1 {
		t.Fatalf("resumed=%s attempts=%d", status, n)
	}
}

func TestSendQueueDueUnknownOutcomeCannotBeReplayed(t *testing.T) {
	smtp := startQueueFakeSMTP(t)
	a, id := queueFixture(t, smtp)
	ts, admin := loginTelegramTestAdmin(t, a)
	defer ts.Close()
	// Legacy rows can retain MIME even after a lost final response. An old
	// next_attempt_at sentinel must never eventually authorize a resend.
	for _, reason := range []string{"smtp: delivery outcome unknown: EOF", "send attempt interrupted after the last allowed attempt"} {
		if _, err := a.db.Exec("UPDATE send_queue SET status='failed',attempt_count=1,last_error=?,next_attempt_at='' WHERE id=?", reason, id); err != nil {
			t.Fatal(err)
		}
		if ids, err := a.dueSendQueueIDs(t.Context()); err != nil || len(ids) != 0 {
			t.Errorf("unknown task selected: %v err=%v", ids, err)
		}
		var page struct {
			Items      []AdminDeliveryQueueItem
			TotalCount int
		}
		path := "/api/admin/delivery-queue?queueId=" + id
		if code := admin.do("GET", path+"&retryState=terminal", nil, &page); code != 200 || page.TotalCount != 1 || len(page.Items) != 1 || page.Items[0].RetryState != "terminal" || page.Items[0].DeliveryState != "" || page.Items[0].RetryBlockedReason != "outcome_unknown" {
			t.Errorf("terminal response: %d %+v", code, page)
		}
		if code := admin.do("GET", path+"&deliveryState=ready", nil, &page); code != 200 || page.TotalCount != 0 {
			t.Errorf("ready response: %d %+v", code, page)
		}
		a.processSendQueueItem(t.Context(), id)
		if status, n, last, _ := queueRow(t, a, id); status != "failed" || n != 1 || last != reason {
			t.Fatalf("status=%s attempts=%d last=%q", status, n, last)
		}
	}
	if sessions, _ := smtp.snapshot(); len(sessions) != 0 {
		t.Fatalf("sent unknown message: %+v", sessions)
	}
	if _, err := a.db.Exec("UPDATE send_queue SET last_error='451 temporary' WHERE id=?", id); err != nil {
		t.Fatal(err)
	}
	if err := a.processDueSendQueue(t.Context()); err != nil {
		t.Fatal(err)
	}
	if _, accepted := smtp.snapshot(); accepted != 1 {
		t.Fatalf("ordinary retry accepted=%d", accepted)
	}
}

func TestSendQueueRecoveryRequiresConsistentRecipientResults(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	const rcpt = "person@example.com"
	for name, marker := range map[string]sendQueueMarkerPayload{
		"wrong-recipient":      {Deferred: map[string]string{"other@example.test": "451 temporary"}},
		"partial-match":        {Deferred: map[string]string{rcpt: "451 temporary", "other@example.test": "451 temporary"}},
		"wrong-rejection":      {Rejected: map[string]string{"other@example.test": "550 rejected"}},
		"overlap":              {Rejected: map[string]string{rcpt: "550 rejected"}, Deferred: map[string]string{rcpt: "451 temporary"}},
		"conflicting-outcomes": {Unknown: true, Failure: &sendQueueFailure{Reason: "451 temporary"}},
	} {
		t.Run(name, func(t *testing.T) {
			insertStuckSendQueueRow(t, a, name, 1, 5, "YWJj")
			marker.LeaseToken = "lease-" + name
			if err := a.writeSendQueueMarker(name, marker); err != nil {
				t.Fatal(err)
			}
			if err := a.recoverStaleSendQueueItems(t.Context()); err != nil {
				t.Fatal(err)
			}
			var status, envelope, payload string
			var receipts int
			if err := a.db.QueryRow("SELECT status,recipients_json,mime_base64,(SELECT COUNT(*) FROM delivery_events WHERE queue_id=?) FROM send_queue WHERE id=?", name, name).Scan(&status, &envelope, &payload, &receipts); err != nil {
				t.Fatal(err)
			}
			if status != "sending" || envelope != jsonEncode([]string{rcpt}) || payload != "YWJj" || receipts != 0 {
				t.Errorf("status=%s recipients=%s payload bytes=%d receipts=%d", status, envelope, len(payload), receipts)
			}
			if _, err := os.Stat(a.sendQueueAttemptMarkerPath(name, marker.LeaseToken)); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestSendQueueRelayDisabledAtHandoff(t *testing.T) {
	for _, source := range []string{sendSourceWebmail, sendSourceOpenAPI} {
		t.Run(source, func(t *testing.T) {
			a := newTestApp(t)
			stopTestWorkers(a)
			user, mb := defaultAdminUserAndMailbox(t, a)
			user.Role = "user"
			user.Limits.SMTPDailyLimit = 1
			// 在 Sent 已提交、即将扣额度时停用中继。独立连接只观察已提交的副本。
			observer := sql.OpenDB(&deliverySQLCounter{driver: a.db.Driver(), dsn: sqliteDSN(a.config().DBPath)})
			defer observer.Close()
			now := a.now()
			disabled := false
			a.setNow(func() time.Time {
				if !disabled {
					var stored bool
					if err := observer.QueryRow("SELECT EXISTS(SELECT 1 FROM messages WHERE mailbox_id=? AND subject='relay handoff')", mb.ID).Scan(&stored); err != nil {
						t.Fatal(err)
					}
					if stored {
						disabled = true
						a.updateConfig(func(c *Config) { c.SMTPHost = " " })
					}
				}
				return now
			})
			send := func() (*MailMessage, error) {
				return a.sendMailWithSource(t.Context(), user, mb, mailComposeInput{To: []string{"recipient@example.test"}, Subject: "relay handoff", Text: "test"}, source)
			}
			msg, err := send()
			var copies, charges, queued, accepted int
			check := func(want int) {
				t.Helper()
				if err := a.db.QueryRow(`SELECT
 (SELECT count(*) FROM messages WHERE mailbox_id=? AND subject='relay handoff'),
 (SELECT count(*) FROM smtp_send_events WHERE mailbox_id=?),
 (SELECT count(*) FROM send_queue WHERE mailbox_id=?),
 (SELECT count(*) FROM send_audit_events WHERE mailbox_id=? AND event='accepted')`, mb.ID, mb.ID, mb.ID, mb.ID).Scan(&copies, &charges, &queued, &accepted); err != nil {
					t.Fatal(err)
				}
				if copies != want || charges != want || queued != want || accepted != want {
					t.Errorf("copies=%d charges=%d queued=%d accepted=%d want=%d", copies, charges, queued, accepted, want)
				}
			}
			check(0)
			if !disabled || msg != nil || !errors.Is(err, errSendRelayUnavailable) {
				t.Fatalf("disabled=%t accepted=%t err=%v", disabled, msg != nil, err)
			}
			a.updateConfig(func(c *Config) { c.SMTPHost = "relay.example.test" })
			if msg, err := send(); err != nil || msg == nil {
				t.Fatalf("retry err=%v", err)
			}
			check(1)
		})
	}
}
