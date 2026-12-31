package app

import (
	"context"
	"testing"
	"time"
)

// 老库里用 time.RFC3339Nano 写下的队列/事件时间列是变宽的，同一秒内字典序与
// 时间顺序相反：到期谓词会漏掉刚排上的行，列表也会同秒反序。这个用例断言迁移
// 把历史行重写成定宽，且不可解析的行保留原值、不阻塞迁移标记。
func TestQueueTimestampMigrationNormalizesLegacyRows(t *testing.T) {
	a := newTestApp(t)
	// 生产迁移先于队列消费者启动，避免后台轮询抢先领取模拟的过期记录。
	stopTestWorkers(a)
	ctx := context.Background()
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := a.db.ExecContext(ctx, query, args...); err != nil {
			t.Fatalf("exec %q: %v", query, err)
		}
	}
	// 模拟老库：启动时的迁移已经跑过，标记要先清掉。
	exec(`DELETE FROM system_settings WHERE key=?`, queueTimestampFixedWidthMarker)

	const nowFixed = "2026-12-05T12:00:00.000000000Z"
	exec(`INSERT INTO domains(id,name,status,dkim_selector,dkim_public_key,dkim_private_key,dns_status,created_at,updated_at)
		VALUES('dom_mig','mig.example.test','active','sel','pub','priv','unchecked',?,?)`, nowFixed, nowFixed)
	exec(`INSERT INTO users(id,email,display_name,role,password_hash,disabled,created_at,updated_at)
		VALUES('usr_mig','mig@mig.example.test','Mig','user','x',0,?,?)`, nowFixed, nowFixed)
	exec(`INSERT INTO mailboxes(id,user_id,domain_id,local_part,address,display_name,password_hash,quota_mb,status,created_at,updated_at)
		VALUES('mb_mig','usr_mig','dom_mig','mig','mig@mig.example.test','Mig','x',1024,'active',?,?)`, nowFixed, nowFixed)

	// 一条变宽排期行：next_attempt_at 归一化后正好等于当前时刻，改造前 due 谓词会漏掉它。
	exec(`INSERT INTO send_queue(id,user_id,mailbox_id,sent_message_id,message_id,source,mail_from,header_from,recipients_json,mime_base64,status,next_attempt_at,created_at,updated_at,delivered_at,lease_until)
		VALUES('sq_mig','usr_mig','mb_mig','','','webmail','mig@mig.example.test','mig@mig.example.test','[]','',
		       'queued','2026-12-05T12:00:00Z','2026-12-05T12:00:01Z','2026-12-05T12:00:00Z',NULL,'2026-12-05T12:00:05Z')`)
	exec(`INSERT INTO delivery_events(id,external_id,provider,queue_id,sent_message_id,rfc_message_id,recipient,status,reason,occurred_at,created_at)
		VALUES('ev_mig','ext_mig','smtp','sq_mig','','','mig@example.test','delivered','','2026-12-05T12:00:02Z',?)`, nowFixed)
	exec(`INSERT INTO status_webhook_outbox(id,event_key,event_type,mailbox_id,payload_json,attempt_count,next_attempt_at,last_error,created_at,updated_at,delivered_at,lease_owner,lease_token,lease_until)
		VALUES('wh_mig','key_mig','message.delivered','mb_mig','{}',0,'2026-12-05T12:00:03.25Z','',?,?,NULL,'','',NULL)`, nowFixed, nowFixed)
	// 不可解析的行：迁移保留原值，但本轮尝试结束后仍写标记。
	exec(`INSERT INTO delivery_events(id,external_id,provider,queue_id,sent_message_id,rfc_message_id,recipient,status,reason,occurred_at,created_at)
		VALUES('ev_bad','ext_bad','smtp','','','','mig@example.test','delivered','','not-a-timestamp',?)`, nowFixed)
	// 合法的零值也必须按定宽保留，不能因为 parsed.IsZero() 被当成失败或清空。
	exec(`INSERT INTO delivery_events(id,external_id,provider,queue_id,sent_message_id,rfc_message_id,recipient,status,reason,occurred_at,created_at)
		VALUES('ev_zero','ext_zero','smtp','','','','mig@example.test','delivered','','0001-01-01T00:00:00Z',?)`, nowFixed)

	countDue := func() int {
		t.Helper()
		var n int
		if err := a.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM send_queue WHERE next_attempt_at<=?`, nowFixed).Scan(&n); err != nil {
			t.Fatalf("count due: %v", err)
		}
		return n
	}
	if n := countDue(); n != 0 {
		t.Fatalf("legacy variable-width row unexpectedly matched due predicate: %d", n)
	}

	if err := a.migrateQueueTimestampFixedWidth(ctx); err != nil {
		t.Fatalf("first migration: %v", err)
	}
	if n := countDue(); n != 1 {
		t.Fatalf("due rows after normalization = %d, want 1", n)
	}
	assertColumn := func(query string, want string) {
		t.Helper()
		var got string
		if err := a.db.QueryRowContext(ctx, query).Scan(&got); err != nil {
			t.Fatalf("%s: %v", query, err)
		}
		if got != want {
			t.Fatalf("%s = %q, want %q", query, got, want)
		}
	}
	assertColumn(`SELECT next_attempt_at FROM send_queue WHERE id='sq_mig'`, nowFixed)
	assertColumn(`SELECT created_at FROM send_queue WHERE id='sq_mig'`, "2026-12-05T12:00:01.000000000Z")
	assertColumn(`SELECT lease_until FROM send_queue WHERE id='sq_mig'`, "2026-12-05T12:00:05.000000000Z")
	assertColumn(`SELECT occurred_at FROM delivery_events WHERE id='ev_mig'`, "2026-12-05T12:00:02.000000000Z")
	assertColumn(`SELECT next_attempt_at FROM status_webhook_outbox WHERE id='wh_mig'`, "2026-12-05T12:00:03.250000000Z")
	assertColumn(`SELECT occurred_at FROM delivery_events WHERE id='ev_bad'`, "not-a-timestamp")
	assertColumn(`SELECT occurred_at FROM delivery_events WHERE id='ev_zero'`, "0001-01-01T00:00:00.000000000Z")

	var marker string
	if err := a.db.QueryRowContext(ctx, `SELECT value FROM system_settings WHERE key=?`, queueTimestampFixedWidthMarker).Scan(&marker); err != nil {
		t.Fatalf("marker not written after normalization attempt: %v", err)
	}
	if marker != queueTimestampMigrationVersion {
		t.Fatalf("marker = %q, want %q", marker, queueTimestampMigrationVersion)
	}
	// 标记写入后不再全表扫描：之后误写的变宽行留到下一次重建标记时才处理。
	exec(`UPDATE delivery_events SET occurred_at='2026-12-05T12:00:04.5Z' WHERE id='ev_bad'`)
	if err := a.migrateQueueTimestampFixedWidth(ctx); err != nil {
		t.Fatalf("second migration: %v", err)
	}
	assertColumn(`SELECT occurred_at FROM delivery_events WHERE id='ev_bad'`, "2026-12-05T12:00:04.5Z")
}

func TestQueueTimestampMigrationLeavesFixedWidthRowsAlone(t *testing.T) {
	a := newTestApp(t)
	ctx := context.Background()
	if _, err := a.db.ExecContext(ctx, `DELETE FROM system_settings WHERE key=?`, queueTimestampFixedWidthMarker); err != nil {
		t.Fatal(err)
	}
	fixed := messageTimestamp(time.Date(2026, 12, 5, 12, 0, 0, 0, time.UTC))
	if fixed != "2026-12-05T12:00:00.000000000Z" {
		t.Fatalf("unexpected layout: %q", fixed)
	}
	if _, err := a.db.ExecContext(ctx, `INSERT INTO delivery_events(id,external_id,provider,queue_id,sent_message_id,rfc_message_id,recipient,status,reason,occurred_at,created_at)
		VALUES('ev_fixed','ext_fixed','smtp','','','','mig@example.test','delivered','',?,?)`, fixed, fixed); err != nil {
		t.Fatal(err)
	}
	if err := a.migrateQueueTimestampFixedWidth(ctx); err != nil {
		t.Fatal(err)
	}
	var got, marker string
	if err := a.db.QueryRowContext(ctx, `SELECT occurred_at FROM delivery_events WHERE id='ev_fixed'`).Scan(&got); err != nil {
		t.Fatal(err)
	}
	if got != fixed {
		t.Fatalf("fixed-width row rewritten: %q", got)
	}
	if err := a.db.QueryRowContext(ctx, `SELECT value FROM system_settings WHERE key=?`, queueTimestampFixedWidthMarker).Scan(&marker); err != nil {
		t.Fatal(err)
	}
	if marker != queueTimestampMigrationVersion {
		t.Fatalf("marker = %q, want %q", marker, queueTimestampMigrationVersion)
	}
}

func TestQueueTimestampMigrationOffsetAndLocalJobs(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	ctx := t.Context()
	const offset = "2026-12-05T20:00:00.1250+08:00"
	const fixed = "2026-12-05T12:00:00.125000000Z"
	if _, err := a.db.Exec("UPDATE system_settings SET value='v4' WHERE key=?", queueTimestampFixedWidthMarker); err != nil {
		t.Fatal(err)
	}
	if _, err := a.db.Exec(`INSERT INTO local_delivery_jobs(id,source_id,target_mailbox_id,payload,status,next_attempt_at,created_at,updated_at,lease_until) VALUES ('local-offset','sent','target','{}','sending',?,?,?,?)`, offset, offset, offset, offset); err != nil {
		t.Fatal(err)
	}
	if _, err := a.db.Exec(`INSERT INTO send_audit_events(id,source,event,status,created_at) VALUES ('audit-offset','submission','accepted','queued',?)`, offset); err != nil {
		t.Fatal(err)
	}
	if err := a.migrateQueueTimestampFixedWidth(ctx); err != nil {
		t.Fatal(err)
	}
	var job, stamp string
	if err := a.db.QueryRow(localDeliveryPollSQL, fixed, fixed).Scan(&job); err != nil || job != "local-offset" {
		t.Errorf("due job=%q err=%v", job, err)
	}
	if err := a.db.QueryRow("SELECT created_at FROM send_audit_events WHERE id='audit-offset'").Scan(&stamp); err != nil || stamp != fixed {
		t.Errorf("audit time=%q err=%v", stamp, err)
	}
}

func TestSendQueueAuditOrdersSameSecondEnvelopes(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	mb := seedSubmissionAuditHistory(t, a, 1)
	now := time.Date(2026, 12, 5, 12, 0, 0, 0, time.UTC)
	a.setNow(func() time.Time { return now })
	for _, rcpt := range []string{"first@example.test", "last@example.test"} {
		a.recordSendAudit(t.Context(), sendAuditAccepted, sendQueueStatusQueued, sendAuditInput{QueueID: "due-000001", MailboxID: mb, SentMessageID: "original", Source: sendSourceSubmission, Recipients: []string{rcpt}})
		now = now.Add(100 * time.Millisecond)
	}
	set, found, err := a.priorSubmissionRecipients(t.Context(), mb, "<prior@example.test>")
	if err != nil || !found || len(set) != 1 || !set["last@example.test"] {
		t.Fatalf("latest accepted envelope=%v found=%t err=%v", set, found, err)
	}
}

func BenchmarkQueueTimestampMigration(b *testing.B) {
	a := benchNewApp(b)
	stopTestWorkers(a)
	a.db.SetMaxOpenConns(1)
	seedDueSendQueue(b, a, 1000)
	changes := func() int64 {
		var n int64
		if err := a.db.QueryRow("SELECT total_changes()").Scan(&n); err != nil {
			b.Fatal(err)
		}
		return n
	}
	var writes int64
	for b.Loop() {
		b.StopTimer()
		if _, err := a.db.Exec(`UPDATE send_queue SET next_attempt_at='2026-12-05T12:00:00Z',created_at='2026-12-05T12:00:01.1Z',updated_at='2026-12-05T12:00:02Z',lease_until='2026-12-05T12:00:03Z'`); err != nil {
			b.Fatal(err)
		}
		if _, err := a.db.Exec("DELETE FROM system_settings WHERE key=?", queueTimestampFixedWidthMarker); err != nil {
			b.Fatal(err)
		}
		before := changes()
		b.StartTimer()
		if err := a.migrateQueueTimestampFixedWidth(b.Context()); err != nil {
			b.Fatal(err)
		}
		b.StopTimer()
		writes += changes() - before
		b.StartTimer()
	}
	b.ReportMetric(float64(writes)/float64(b.N), "writes/op")
}

func TestQueueTimestampMigrationCombinesUpdatesAcrossPages(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	a.db.SetMaxOpenConns(1)
	seedDueSendQueue(t, a, queueTimestampMigrationBatchSize+2)
	const fixed = "2026-12-05T12:00:00.000000000Z"
	for _, stmt := range []string{
		"DELETE FROM system_settings WHERE key='queueTimestampFixedWidth'",
		`UPDATE send_queue SET updated_at='bad',lease_until='',delivered_at=NULL`,
		`UPDATE send_queue SET updated_at='2026-12-05T20:00:00+08:00',next_attempt_at='2026-12-05T12:00:00Z' WHERE id='due-000501'`,
		`UPDATE send_queue SET lease_until='2026-12-05T12:00:00Z' WHERE id='due-000502'`,
		`CREATE TEMP TABLE changes_seen(id TEXT PRIMARY KEY)`,
		`CREATE TEMP TRIGGER once_per_job AFTER UPDATE ON send_queue BEGIN INSERT INTO changes_seen VALUES(NEW.id); END`,
		`CREATE TEMP TRIGGER keep_fixed BEFORE UPDATE OF created_at,delivered_at ON send_queue BEGIN SELECT RAISE(ABORT,'unchanged column rewritten'); END`,
	} {
		if _, err := a.db.Exec(stmt); err != nil {
			t.Fatal(err)
		}
	}
	if err := a.migrateQueueTimestampFixedWidth(t.Context()); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := a.db.QueryRow(`SELECT COUNT(*) FROM changes_seen JOIN send_queue USING(id) WHERE delivered_at IS NULL AND
 ((id='due-000501' AND next_attempt_at=? AND updated_at=? AND lease_until='') OR (id='due-000502' AND updated_at='bad' AND lease_until=?))`, fixed, fixed, fixed).Scan(&n); err != nil || n != 2 {
		t.Fatalf("changes=%d err=%v", n, err)
	}
}
