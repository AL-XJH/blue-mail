package app

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestTelegramOutboxLeaseAllowsOnlyOneConcurrentClaim(t *testing.T) {
	a := newTelegramTestApp(t)
	user, mailbox := defaultAdminUserAndMailbox(t, a)
	now := a.now().UTC().Format(time.RFC3339Nano)
	if _, err := a.db.Exec(`INSERT INTO telegram_notification_outbox(id,event_key,user_id,mailbox_id,message_id,rule_id,payload_json,next_attempt_at,created_at,updated_at) VALUES(?,?,?,?,?,?,?,?,?,?)`,
		"tgn_lease", "lease:event", user.ID, mailbox.ID, "message", "rule", `{}`, now, now, now); err != nil {
		t.Fatal(err)
	}

	workers := []*App{{db: a.db, workerID: "worker-a"}, {db: a.db, workerID: "worker-b"}}
	for _, worker := range workers {
		worker.setNow(a.now)
	}
	start := make(chan struct{})
	results := make(chan error, len(workers))
	var wg sync.WaitGroup
	for _, worker := range workers {
		wg.Add(1)
		go func(worker *App) {
			defer wg.Done()
			<-start
			_, err := worker.claimTelegramNotification(context.Background(), "tgn_lease")
			results <- err
		}(worker)
	}
	close(start)
	wg.Wait()
	close(results)
	successes := 0
	for err := range results {
		if err == nil {
			successes++
			continue
		}
		if !errors.Is(err, sql.ErrNoRows) {
			t.Fatalf("claim failed unexpectedly: %v", err)
		}
	}
	if successes != 1 {
		t.Fatalf("concurrent claims succeeded %d times, want 1", successes)
	}
	var attempts int
	if err := a.db.QueryRow(`SELECT attempt_count FROM telegram_notification_outbox WHERE id='tgn_lease'`).Scan(&attempts); err != nil || attempts != 1 {
		t.Fatalf("attempt_count=%d err=%v, want 1", attempts, err)
	}
}

func TestOutboxExpiredLeaseCanBeReclaimedAndRejectsStaleUpdate(t *testing.T) {
	a := newTelegramTestApp(t)
	user, mailbox := defaultAdminUserAndMailbox(t, a)
	now := a.now().UTC()
	nowText := now.Format(time.RFC3339Nano)
	if _, err := a.db.Exec(`INSERT INTO telegram_notification_outbox(id,event_key,user_id,mailbox_id,message_id,rule_id,payload_json,next_attempt_at,created_at,updated_at) VALUES(?,?,?,?,?,?,?,?,?,?)`,
		"tgn_reclaim", "reclaim:event", user.ID, mailbox.ID, "message", "rule", `{}`, nowText, nowText, nowText); err != nil {
		t.Fatal(err)
	}
	first, err := a.claimTelegramNotification(context.Background(), "tgn_reclaim")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a.db.Exec(`UPDATE telegram_notification_outbox SET lease_until=? WHERE id=?`, now.Add(-time.Second).Format(time.RFC3339Nano), first.id); err != nil {
		t.Fatal(err)
	}
	secondWorker := &App{db: a.db, workerID: "worker-second"}
	secondWorker.setNow(a.now)
	second, err := secondWorker.claimTelegramNotification(context.Background(), first.id)
	if err != nil {
		t.Fatalf("reclaim expired lease: %v", err)
	}
	if first.leaseToken == second.leaseToken {
		t.Fatal("reclaimed lease reused its token")
	}
	a.failTelegramNotification(context.Background(), first.id, user.ID, first.attempt, first.leaseToken, errors.New("stale failure"))
	var token, lastError string
	var attempts int
	if err := a.db.QueryRow(`SELECT lease_token,last_error,attempt_count FROM telegram_notification_outbox WHERE id=?`, first.id).Scan(&token, &lastError, &attempts); err != nil {
		t.Fatal(err)
	}
	if token != second.leaseToken || lastError != "" || attempts != 2 {
		t.Fatalf("stale update changed current lease: token=%q error=%q attempts=%d", token, lastError, attempts)
	}
}

func TestStatusWebhookAndSendQueueLeaseOwnership(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	user, mailbox := defaultAdminUserAndMailbox(t, a)
	now := a.now().UTC()
	nowText := now.Format(time.RFC3339Nano)
	if _, err := a.db.Exec(`INSERT INTO status_webhook_outbox(id,event_key,event_type,mailbox_id,payload_json,next_attempt_at,created_at,updated_at) VALUES(?,?,?,?,?,?,?,?)`,
		"whk_lease", "lease:webhook", "send.failed", mailbox.ID, `{}`, nowText, nowText, nowText); err != nil {
		t.Fatal(err)
	}
	webhook, err := a.claimStatusWebhook(context.Background(), "whk_lease")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a.db.Exec(`UPDATE status_webhook_outbox SET lease_until=? WHERE id=?`, now.Add(-time.Second).Format(time.RFC3339Nano), webhook.id); err != nil {
		t.Fatal(err)
	}
	other := &App{db: a.db, workerID: "worker-other"}
	other.setNow(a.now)
	reclaimedWebhook, err := other.claimStatusWebhook(context.Background(), webhook.id)
	if err != nil {
		t.Fatalf("reclaim webhook: %v", err)
	}
	res, err := a.db.Exec(`UPDATE status_webhook_outbox SET delivered_at=? WHERE id=? AND lease_token=?`, nowText, webhook.id, webhook.leaseToken)
	if err != nil {
		t.Fatal(err)
	}
	if changed, _ := res.RowsAffected(); changed != 0 {
		t.Fatal("stale webhook lease updated delivery state")
	}

	if _, err := a.db.Exec(`INSERT INTO send_queue(id,user_id,mailbox_id,source,mail_from,header_from,recipients_json,mime_base64,status,next_attempt_at,created_at,updated_at) VALUES(?,?,?,?,?,?,?,?,?,?,?,?)`,
		"snd_lease", user.ID, mailbox.ID, sendSourceWebmail, mailbox.Address, mailbox.Address, `[]`, "cGF5bG9hZA==", sendQueueStatusQueued, nowText, nowText, nowText); err != nil {
		t.Fatal(err)
	}
	firstSend, err := a.claimSendQueueItem(context.Background(), "snd_lease")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a.db.Exec(`UPDATE send_queue SET status=?,lease_until=? WHERE id=?`, sendQueueStatusQueued, now.Add(-time.Second).Format(time.RFC3339Nano), firstSend.ID); err != nil {
		t.Fatal(err)
	}
	secondSend, err := other.claimSendQueueItem(context.Background(), firstSend.ID)
	if err != nil {
		t.Fatalf("reclaim send queue: %v", err)
	}
	a.markSendQueueFailed(context.Background(), firstSend, errors.New("stale failure"))
	var status, token string
	if err := a.db.QueryRow(`SELECT status,lease_token FROM send_queue WHERE id=?`, firstSend.ID).Scan(&status, &token); err != nil {
		t.Fatal(err)
	}
	if status != sendQueueStatusSending || token != secondSend.LeaseToken || token == reclaimedWebhook.leaseToken {
		t.Fatalf("stale send update changed current lease: status=%q token=%q", status, token)
	}
}

func TestSendQueueTerminalWritesRejectExpiredLease(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	user, mailbox := defaultAdminUserAndMailbox(t, a)
	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	a.setNow(func() time.Time { return now })
	stamp := queueTimestamp(now)
	cases := []struct {
		name  string
		write func(sendQueueItem) error
	}{
		{"retry failure", func(item sendQueueItem) error {
			a.markSendQueueFailed(context.Background(), item, errors.New("temporary failure"))
			return nil
		}},
		{"permanent failure", func(item sendQueueItem) error {
			a.failSendQueueRow(context.Background(), item, "sender invalid")
			return nil
		}},
		{"deferred recipients", func(item sendQueueItem) error {
			return a.deferSendQueueRecipients(context.Background(), item, map[string]string{"one@example.test": "451 try later"})
		}},
		{"delivered", func(item sendQueueItem) error { return a.markSendQueueDelivered(context.Background(), item) }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			id := "snd_expired_" + strings.ReplaceAll(tc.name, " ", "_")
			if _, err := a.db.Exec(`INSERT INTO send_queue(id,user_id,mailbox_id,source,mail_from,header_from,recipients_json,mime_base64,status,next_attempt_at,created_at,updated_at,lease_owner,lease_token,lease_until) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`, id, user.ID, mailbox.ID, sendSourceSubmission, mailbox.Address, mailbox.Address, `["one@example.test"]`, "cGF5bG9hZA==", sendQueueStatusSending, stamp, stamp, stamp, "old-worker", "old-token", queueTimestamp(now.Add(-time.Second))); err != nil {
				t.Fatal(err)
			}
			item := sendQueueItem{ID: id, UserID: user.ID, MailboxID: mailbox.ID, Source: sendSourceSubmission, MailFrom: mailbox.Address, HeaderFrom: mailbox.Address, Recipients: []string{"one@example.test"}, MIMEBytes: []byte("payload"), AttemptCount: 1, MaxAttempts: 5, LeaseToken: "old-token"}
			if err := tc.write(item); err != nil && !errors.Is(err, sql.ErrNoRows) {
				t.Fatalf("write: %v", err)
			}
			var status, token, lastError string
			if err := a.db.QueryRow(`SELECT status,lease_token,last_error FROM send_queue WHERE id=?`, id).Scan(&status, &token, &lastError); err != nil {
				t.Fatal(err)
			}
			if status != sendQueueStatusSending || token != "old-token" || lastError != "" {
				t.Fatalf("expired lease write changed row: status=%q token=%q error=%q", status, token, lastError)
			}
		})
	}
}

func TestSendQueueLeaseRenewalRejectsExpiredLease(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	user, mailbox := defaultAdminUserAndMailbox(t, a)
	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	a.setNow(func() time.Time { return now })
	stamp := queueTimestamp(now)
	if _, err := a.db.Exec(`INSERT INTO send_queue(id,user_id,mailbox_id,source,mail_from,header_from,recipients_json,mime_base64,status,next_attempt_at,created_at,updated_at,lease_owner,lease_token,lease_until)
 VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`, "snd_renew_expired", user.ID, mailbox.ID, sendSourceSubmission, mailbox.Address, mailbox.Address, `[]`, "cGF5bG9hZA==", sendQueueStatusSending, stamp, stamp, stamp, "worker-old", "lease-old", queueTimestamp(now.Add(-time.Second))); err != nil {
		t.Fatal(err)
	}
	item := sendQueueItem{ID: "snd_renew_expired", LeaseToken: "lease-old"}
	renewed, err := a.renewSendQueueLease(item)
	if err != nil || renewed {
		t.Fatalf("expired lease renewal=%v err=%v, want no renewal", renewed, err)
	}
	var leaseUntil string
	if err := a.db.QueryRow(`SELECT lease_until FROM send_queue WHERE id=?`, item.ID).Scan(&leaseUntil); err != nil || leaseUntil != queueTimestamp(now.Add(-time.Second)) {
		t.Fatalf("expired lease_until=%q err=%v, want unchanged", leaseUntil, err)
	}
	if _, err := a.db.Exec(`UPDATE send_queue SET lease_until=? WHERE id=?`, queueTimestamp(now.Add(time.Second)), item.ID); err != nil {
		t.Fatal(err)
	}
	renewed, err = a.renewSendQueueLease(item)
	if err != nil || !renewed {
		t.Fatalf("active lease renewal=%v err=%v, want success", renewed, err)
	}
	if err := a.db.QueryRow(`SELECT lease_until FROM send_queue WHERE id=?`, item.ID).Scan(&leaseUntil); err != nil || leaseUntil != queueTimestamp(now.Add(sendQueueLeaseDuration)) {
		t.Fatalf("active lease_until=%q err=%v, want extended lease", leaseUntil, err)
	}
}

// 旧库没有 lease 列时，如果时间归一化先跑，SELECT lease_until 会直接报
// no such column 并中止 migrate，补列的 ALTER 永远轮不到。这里按真实启动顺序
// 跑一遍 migrate，断言三张表的 lease 列都能补上。
func TestQueueLeaseMigrationRunsBeforeTimestampNormalization(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	ctx := context.Background()
	indexes := []string{
		"idx_send_queue_lease_expiry", "idx_send_queue_lease_missing",
		"idx_webhook_event_updated", "idx_webhook_exhausted", "idx_telegram_exhausted",
		"idx_webhook_pending", "idx_telegram_pending",
		"idx_webhook_scheduled", "idx_telegram_scheduled",
		"idx_webhook_retention", "idx_telegram_retention",
		"idx_telegram_miniapp_chat",
		"idx_delivery_events_smtp_rejected",
	}
	for _, index := range indexes {
		if _, err := a.db.ExecContext(ctx, "DROP INDEX "+index); err != nil {
			t.Fatal(err)
		}
	}
	tables := []string{"send_queue", "status_webhook_outbox", "telegram_notification_outbox"}
	columns := []string{"lease_owner", "lease_token", "lease_until"}
	for _, table := range tables {
		// 旧表也没有依赖 lease_until 的活动租约索引。
		if _, err := a.db.ExecContext(ctx, "DROP INDEX idx_"+table+"_leased"); err != nil {
			t.Fatalf("drop %s lease index: %v", table, err)
		}
		for _, column := range columns {
			if _, err := a.db.ExecContext(ctx, fmt.Sprintf("ALTER TABLE %s DROP COLUMN %s", table, column)); err != nil {
				t.Fatalf("drop %s.%s: %v", table, column, err)
			}
		}
	}
	// 留着标记会让时间归一化提前返回，复现不出缺列的顺序问题。
	if _, err := a.db.ExecContext(ctx, `DELETE FROM system_settings WHERE key=?`, queueTimestampFixedWidthMarker); err != nil {
		t.Fatal(err)
	}
	for pass := range 2 {
		if err := a.migrate(ctx); err != nil {
			t.Fatalf("migrate legacy database pass %d: %v", pass+1, err)
		}
		for _, index := range indexes {
			var present bool
			if err := a.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM sqlite_master WHERE type='index' AND name=?)`, index).Scan(&present); err != nil || !present {
				t.Fatalf("pass %d: index %s present=%v err=%v", pass+1, index, present, err)
			}
		}
	}
	for _, table := range tables {
		var present bool
		if err := a.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM sqlite_master WHERE type='index' AND tbl_name=? AND name=?)`,
			table, "idx_"+table+"_leased").Scan(&present); err != nil || !present {
			t.Fatalf("%s lease index after migration: present=%v err=%v", table, present, err)
		}
		for _, column := range columns {
			var found int
			query := fmt.Sprintf(`SELECT COUNT(*) FROM pragma_table_info('%s') WHERE name=?`, table)
			if err := a.db.QueryRowContext(ctx, query, column).Scan(&found); err != nil {
				t.Fatalf("inspect %s.%s: %v", table, column, err)
			}
			if found != 1 {
				t.Fatalf("%s.%s missing after migrate", table, column)
			}
		}
	}
}

func TestSendQueueStaleRecoveryUsesLeaseIndexes(t *testing.T) {
	a := newTestApp(t)
	rows, err := a.db.Query(`EXPLAIN QUERY PLAN
		SELECT id FROM send_queue WHERE status=? AND lease_until<=?
		UNION ALL SELECT id FROM send_queue WHERE status=? AND lease_until IS NULL AND updated_at<=? LIMIT 20`,
		sendQueueStatusSending, queueTimestamp(a.now()), sendQueueStatusSending, queueTimestamp(a.now().Add(-sendQueueStaleAfter)))
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var details []string
	for rows.Next() {
		var id, parent, unused int
		var detail string
		if err := rows.Scan(&id, &parent, &unused, &detail); err != nil {
			t.Fatal(err)
		}
		details = append(details, detail)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	plan := strings.Join(details, " | ")
	if !strings.Contains(plan, "idx_send_queue_lease_expiry") || !strings.Contains(plan, "idx_send_queue_lease_missing") {
		t.Fatalf("stale recovery plan does not seek both lease cases: %s", plan)
	}
}
