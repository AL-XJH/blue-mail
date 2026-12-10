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
