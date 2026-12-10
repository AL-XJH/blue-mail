package app

import (
	"bytes"
	"context"
	"database/sql"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// 停机时 worker ctx 会被取消：成功投递后的 delivered_at 不能因此写不进去，
// 否则下次启动会把同一事件重新 POST（最多 statusWebhookMaxAttempts 次）。
func TestStatusWebhookOutcomeSurvivesCanceledWorkerContext(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	now := a.now().UTC().Format(time.RFC3339Nano)
	if _, err := a.db.Exec(`INSERT INTO status_webhook_outbox(id,event_key,event_type,mailbox_id,payload_json,next_attempt_at,created_at,updated_at) VALUES(?,?,?,?,?,?,?,?)`,
		"whk_canceled", "evt-canceled", "send.failed", "", `{"synthetic":true}`, now, now, now); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	a.persistStatusWebhookOutbox(ctx, `UPDATE status_webhook_outbox SET delivered_at=?,updated_at=? WHERE id=?`, now, now, "whk_canceled")
	var delivered sql.NullString
	if err := a.db.QueryRow(`SELECT delivered_at FROM status_webhook_outbox WHERE id=?`, "whk_canceled").Scan(&delivered); err != nil {
		t.Fatal(err)
	}
	if !delivered.Valid {
		t.Fatalf("delivered_at was lost with a canceled worker context")
	}
}

// 终态/重试状态写库失败必须留下日志；旧实现用 `_, _ =` 静默丢弃，HTTP 已 2xx
// 但 outbox 仍是未投递状态，下一轮会重复 POST。
func TestStatusWebhookLogsOutboxStateWriteFailure(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	var logs bytes.Buffer
	a.log = slog.New(slog.NewTextHandler(&logs, nil))
	requests := 0
	receiver := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests++
		w.WriteHeader(http.StatusNoContent)
	}))
	defer receiver.Close()
	a.updateConfig(func(cfg *Config) { cfg.StatusWebhookURL = receiver.URL })
	a.updateConfig(func(cfg *Config) { cfg.StatusWebhookSecret = "outbox-state-test-secret" })
	a.updateConfig(func(cfg *Config) { cfg.StatusWebhookAllowPrivateHosts = true })
	now := a.now().UTC().Format(time.RFC3339Nano)
	if _, err := a.db.Exec(`INSERT INTO status_webhook_outbox(id,event_key,event_type,mailbox_id,payload_json,next_attempt_at,created_at,updated_at) VALUES(?,?,?,?,?,?,?,?)`,
		"whk_state", "evt-state", "send.failed", "", `{"synthetic":true}`, now, now, now); err != nil {
		t.Fatal(err)
	}
	// 只让「写 delivered_at」的 UPDATE 失败，claim 的租约 UPDATE 不受影响。
	if _, err := a.db.Exec(`CREATE TRIGGER test_block_webhook_delivered BEFORE UPDATE ON status_webhook_outbox
		WHEN NEW.delivered_at IS NOT NULL BEGIN SELECT RAISE(ABORT, 'injected webhook state failure'); END`); err != nil {
		t.Fatal(err)
	}
	if err := a.processDueStatusWebhooks(context.Background()); err != nil {
		t.Fatal(err)
	}
	if requests != 1 {
		t.Fatalf("webhook POSTs=%d, want 1", requests)
	}
	if !strings.Contains(logs.String(), "failed to persist status webhook outbox state") {
		t.Fatalf("terminal outbox write failure was silent, logs=%q", logs.String())
	}
}
