package app

import (
	"context"
	"testing"
	"time"
)

// scheduled_sends 的取消状态历史上有 canceled 与 cancelled 两种写法。原生备份
// 准备把「未识别的状态」当作不可继续的错误，所以只要用户删过一次带定时发送的
// 草稿（写 canceled），之后所有原生备份/恢复准备都会失败。这里锁住两条：
// 1) 终态列表必须同时接受两种拼写；
// 2) 准备完成后 checkNativePreparedWork 也不能再把 canceled 当活跃任务。
func TestNativePreparationAcceptsBothCanceledSpellings(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	ctx := context.Background()
	mailboxID := adminMailboxIDForTest(t, a)
	var userID string
	if err := a.db.QueryRowContext(ctx, `SELECT user_id FROM mailboxes WHERE id=?`, mailboxID).Scan(&userID); err != nil {
		t.Fatal(err)
	}
	now := a.now().UTC().Format(time.RFC3339Nano)
	insert := func(id, status string) {
		t.Helper()
		if _, err := a.db.ExecContext(ctx, `INSERT INTO scheduled_sends(id,user_id,mailbox_id,draft_id,payload_json,send_at,status,created_at,updated_at) VALUES(?,?,?,NULL,'{}',?,?,?,?)`, id, userID, mailboxID, now, status, now, now); err != nil {
			t.Fatalf("insert %s: %v", id, err)
		}
	}
	insert("sched-canceled", "canceled")
	insert("sched-cancelled", "cancelled")

	// 先证明「数据库里已有 canceled 行」不会被误判成活跃任务。
	if err := checkNativePreparedWork(ctx, a.db); err != nil {
		t.Fatalf("canceled schedule counted as active work: %v", err)
	}
	insert("sched-pending", "pending")

	tx, err := a.db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	// 终态行按保留策略继续留在库里，不能占用本次重写条数上限。
	counts, err := pauseNativeWork(ctx, tx, "scheduled_sends", []string{"pending", "sending"}, []string{"sent", "failed", "canceled", "cancelled"}, "cancelled", 1)
	if err != nil {
		t.Fatalf("pauseNativeWork rejected a canceled row: %v", err)
	}
	if counts["pending"] != 1 {
		t.Fatalf("paused pending rows=%d, want 1", counts["pending"])
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	var active int
	if err := a.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM scheduled_sends WHERE status NOT IN ('sent','failed','canceled','cancelled')`).Scan(&active); err != nil {
		t.Fatal(err)
	}
	if active != 0 {
		t.Fatalf("%d scheduled rows still active after preparation", active)
	}
}

// 取消行必须在 30 天后被清理，两种拼写都要覆盖；否则 canceled 行永远留在库里。
func TestScheduledSendRetentionDeletesBothCanceledSpellings(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	ctx := context.Background()
	mailboxID := adminMailboxIDForTest(t, a)
	var userID string
	if err := a.db.QueryRowContext(ctx, `SELECT user_id FROM mailboxes WHERE id=?`, mailboxID).Scan(&userID); err != nil {
		t.Fatal(err)
	}
	old := a.now().UTC().Add(-31 * 24 * time.Hour).Format(time.RFC3339Nano)
	now := a.now().UTC().Format(time.RFC3339Nano)
	for _, row := range []struct{ id, status, updated string }{
		{"sched-old-canceled", "canceled", old},
		{"sched-old-cancelled", "cancelled", old},
		{"sched-new-canceled", "canceled", now},
	} {
		if _, err := a.db.ExecContext(ctx, `INSERT INTO scheduled_sends(id,user_id,mailbox_id,draft_id,payload_json,send_at,status,created_at,updated_at) VALUES(?,?,?,NULL,'{}',?,?,?,?)`, row.id, userID, mailboxID, now, row.status, now, row.updated); err != nil {
			t.Fatal(err)
		}
	}
	a.cleanupStaleEvents(ctx)
	var remaining int
	if err := a.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM scheduled_sends`).Scan(&remaining); err != nil {
		t.Fatal(err)
	}
	if remaining != 1 {
		t.Fatalf("remaining scheduled rows=%d, want only the fresh canceled row", remaining)
	}
	var id string
	if err := a.db.QueryRowContext(ctx, `SELECT id FROM scheduled_sends`).Scan(&id); err != nil {
		t.Fatal(err)
	}
	if id != "sched-new-canceled" {
		t.Fatalf("kept row=%q, want sched-new-canceled", id)
	}
}
