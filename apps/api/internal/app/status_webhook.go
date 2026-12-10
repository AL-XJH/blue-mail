package app

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

const statusWebhookMaxAttempts = 10

type statusWebhookOutboxItem struct {
	id, payload, leaseToken string
	attempt                 int
}

type statusWebhookEnvelope struct {
	ID        string `json:"id"`
	Type      string `json:"type"`
	CreatedAt string `json:"createdAt"`
	Data      any    `json:"data"`
}

func (a *App) enqueueStatusWebhook(ctx context.Context, db dbExecutor, eventKey, eventType, mailboxID string, data any) error {
	// 这里仍只看 URL：只配 URL 缺 secret 时事件照常入队（不递增 attempt），
	// 等运维补齐 secret 重启后由 worker 继续投递，不会像以前那样被烧成 failed。
	if strings.TrimSpace(a.config().StatusWebhookURL) == "" {
		return nil
	}
	now := a.now().UTC()
	id := newID("whk")
	payload := jsonEncode(statusWebhookEnvelope{ID: id, Type: eventType, CreatedAt: now.Format(time.RFC3339Nano), Data: data})
	query := insertIgnoreSQL(databaseDriverSQLite, `INSERT INTO status_webhook_outbox(id,event_key,event_type,mailbox_id,payload_json,next_attempt_at,created_at,updated_at)
		VALUES(?,?,?,?,?,?,?,?)`, `(event_key)`)
	_, err := db.ExecContext(ctx, query, id, eventKey, eventType, mailboxID, payload, queueTimestamp(now), queueTimestamp(now), queueTimestamp(now))
	return err
}

// statusWebhookConfigured 判断 webhook 是否完整配置。URL 和 secret 必须同时存在：
// 只配 URL 时旧逻辑仍会启动 worker，每次投递都在发请求前因缺少 secret 失败，
// 事件按退避耗尽重试次数后被投影成 failed 终态，补齐 secret 也不会自动恢复。
func (a *App) statusWebhookConfigured() bool {
	cfg := a.config()
	return strings.TrimSpace(cfg.StatusWebhookURL) != "" && strings.TrimSpace(cfg.StatusWebhookSecret) != ""
}

func (a *App) statusWebhookWorker(ctx context.Context) {
	if !a.statusWebhookConfigured() {
		if strings.TrimSpace(a.config().StatusWebhookURL) != "" && a.log != nil {
			// 启动时就把「配了 URL 却没配 secret」显式暴露出来，避免运维以为
			// 投递已经生效，实际却在静默堆积或失败。
			a.log.Warn("status webhook worker not started: BLUE_MAIL_STATUS_WEBHOOK_SECRET is required")
		}
		return
	}
	a.log.Info("status webhook worker started")
	ticker := time.NewTicker(10 * time.Second)
	defer ticker.Stop()
	for {
		if err := a.processDueStatusWebhooks(ctx); err != nil && !errors.Is(err, context.Canceled) {
			a.log.Warn("status webhook worker failed", "error", err)
		}
		select {
		case <-ctx.Done():
			a.log.Info("status webhook worker stopped")
			return
		case <-ticker.C:
		}
	}
}

var errStatusWebhookPermanent = errors.New("permanent status webhook failure")

func (a *App) processDueStatusWebhooks(ctx context.Context) error {
	if !a.statusWebhookConfigured() {
		return nil
	}
	// 目标配置必须在 claim 之前校验：claim 会递增 attempt_count，非法 URL
	// 或私网地址属于不会自行恢复的配置问题，不能按投递失败耗尽事件预算。
	if _, err := a.validatedStatusWebhookURL(ctx); err != nil {
		return fmt.Errorf("status webhook target is invalid: %w", err)
	}
	if _, err := a.db.ExecContext(ctx, `DELETE FROM status_webhook_outbox
		WHERE updated_at<? AND (delivered_at IS NOT NULL OR attempt_count>=?)`, queueTimestamp(a.now().UTC().Add(-30*24*time.Hour)), statusWebhookMaxAttempts); err != nil {
		// 清理失败不影响投递，但必须可见，否则 outbox 无声膨胀（r10 BUG-006）。
		a.log.Warn("status webhook outbox cleanup failed", "error", err)
	}
	nowText := queueTimestamp(a.now().UTC())
	rows, err := a.db.QueryContext(ctx, `SELECT id FROM status_webhook_outbox
		WHERE delivered_at IS NULL AND attempt_count<? AND next_attempt_at<=? AND (lease_until IS NULL OR lease_until<=?) ORDER BY next_attempt_at,created_at LIMIT 20`, statusWebhookMaxAttempts, nowText, nowText)
	if err != nil {
		return err
	}
	ids := []string{}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return err
		}
		ids = append(ids, id)
	}
	// Next 的迭代错误只能由 Err 报告，Close 不返回它；漏检查会把中途读失败
	// 当成正常结束，未取到的 id 被静默跳过本轮。
	if err := rows.Err(); err != nil {
		rows.Close()
		return err
	}
	if err := rows.Close(); err != nil {
		return err
	}
	for _, id := range ids {
		value, err := a.claimStatusWebhook(ctx, id)
		if errors.Is(err, sql.ErrNoRows) {
			continue
		}
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			// 单条 claim 失败不应阻断同一批其他已到期事件，下一轮仍可重试。
			if a.log != nil {
				a.log.Warn("failed to claim status webhook", "id", id, "error", err)
			}
			continue
		}
		if err := a.deliverStatusWebhook(ctx, value.id, []byte(value.payload)); err != nil {
			now := a.now().UTC()
			if errors.Is(err, errStatusWebhookPermanent) {
				// 永久 4xx 是终态失败，不是「已投递」：写 delivered_at 会让管理端
				// 显示成功、并失去显式重试入口。把 attempt 顶到上限即结束自动重试，
				// 队列据此投影成 failed，管理员可在修好端点后手动重试。
				a.persistStatusWebhookOutbox(ctx, `UPDATE status_webhook_outbox SET last_error=?,attempt_count=?,updated_at=?,lease_owner='',lease_token='',lease_until=NULL WHERE id=? AND delivered_at IS NULL AND lease_token=?`, truncateWebhookError(err.Error()), statusWebhookMaxAttempts, queueTimestamp(now), value.id, value.leaseToken)
				continue
			}
			next := now.Add(sendRetryDelay(value.attempt))
			a.persistStatusWebhookOutbox(ctx, `UPDATE status_webhook_outbox SET next_attempt_at=?,last_error=?,updated_at=?,lease_owner='',lease_token='',lease_until=NULL WHERE id=? AND delivered_at IS NULL AND lease_token=?`, queueTimestamp(next), truncateWebhookError(err.Error()), queueTimestamp(now), value.id, value.leaseToken)
			continue
		}
		now := queueTimestamp(a.now().UTC())
		a.persistStatusWebhookOutbox(ctx, `UPDATE status_webhook_outbox SET last_error='',updated_at=?,delivered_at=?,lease_owner='',lease_token='',lease_until=NULL WHERE id=? AND delivered_at IS NULL AND lease_token=?`, now, now, value.id, value.leaseToken)
	}
	return nil
}

// persistStatusWebhookOutbox records the outcome of one delivery attempt. It
// detaches from the worker context on purpose: the context is canceled when the
// worker shuts down, and losing the UPDATE that marks a delivered event makes
// the next start POST the same webhook again (up to statusWebhookMaxAttempts
// times). Failures are logged instead of silently dropped.
func (a *App) persistStatusWebhookOutbox(parent context.Context, query string, args ...any) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(parent), 5*time.Second)
	defer cancel()
	if _, err := a.db.ExecContext(ctx, query, args...); err != nil {
		if a.log != nil {
			a.log.Warn("failed to persist status webhook outbox state", "error", err)
		}
	}
}

func (a *App) claimStatusWebhook(ctx context.Context, id string) (statusWebhookOutboxItem, error) {
	now := a.now().UTC()
	nowText := queueTimestamp(now)
	token := newID("lease")
	var item statusWebhookOutboxItem
	err := a.db.QueryRowContext(ctx, `UPDATE status_webhook_outbox SET attempt_count=attempt_count+1,updated_at=?,lease_owner=?,lease_token=?,lease_until=? WHERE id=? AND delivered_at IS NULL AND attempt_count<? AND next_attempt_at<=? AND (lease_until IS NULL OR lease_until<=?) RETURNING id,payload_json,attempt_count,lease_token`, nowText, a.workerID, token, queueTimestamp(now.Add(outboxLeaseDuration)), id, statusWebhookMaxAttempts, nowText, nowText).Scan(&item.id, &item.payload, &item.attempt, &item.leaseToken)
	return item, err
}

func (a *App) deliverStatusWebhook(ctx context.Context, eventID string, payload []byte) error {
	target, err := a.validatedStatusWebhookURL(ctx)
	if err != nil {
		return err
	}
	timestamp := strconv.FormatInt(a.now().UTC().Unix(), 10)
	mac := hmac.New(sha256.New, []byte(a.config().StatusWebhookSecret))
	_, _ = mac.Write([]byte(timestamp + "."))
	_, _ = mac.Write(payload)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, target.String(), bytes.NewReader(payload))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "BlueMail-Webhook/1.0")
	req.Header.Set("X-BlueMail-Webhook-Id", eventID)
	req.Header.Set("X-BlueMail-Timestamp", timestamp)
	req.Header.Set("X-BlueMail-Signature", "sha256="+hex.EncodeToString(mac.Sum(nil)))
	resp, err := a.statusWebhookHTTPClient().Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		// CheckRedirect 使用 ErrUseLastResponse，3xx 会以正常响应返回。重定向可能
		// 只是对端迁移端点或升级到 HTTPS，按可重试处理，对端修复后自动恢复。
		if resp.StatusCode >= 300 && resp.StatusCode < 400 {
			return fmt.Errorf("status webhook returned redirect HTTP %d", resp.StatusCode)
		}
		// 401/403 按可重试处理：对端轮换密钥或临时鉴权故障期间，事件应保留在
		// 队列里继续退避重试，鉴权恢复后自动投递，而不是直接报废只能改库重排。
		if resp.StatusCode >= 400 && resp.StatusCode < 500 && resp.StatusCode != 401 && resp.StatusCode != 403 && resp.StatusCode != 408 && resp.StatusCode != 429 {
			return fmt.Errorf("%w: HTTP %d", errStatusWebhookPermanent, resp.StatusCode)
		}
		return fmt.Errorf("status webhook returned %d", resp.StatusCode)
	}
	return nil
}

// statusWebhookHTTPClient 复用同一个 client/Transport：每次投递都新建 client
// 并禁用 keep-alive 会让每条事件重做一次 TCP+TLS 握手，批量事件时明显放大
// 延迟和对端连接压力。Transport 的 DialContext 在每次拨号时读取当前配置，
// 运行期改目标地址或 allow-private-hosts 仍然生效。
func (a *App) statusWebhookHTTPClient() *http.Client {
	a.statusWebhookClientMu.Lock()
	defer a.statusWebhookClientMu.Unlock()
	if a.statusWebhookClient == nil {
		a.statusWebhookClient = &http.Client{
			Timeout:       10 * time.Second,
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
			Transport:     &http.Transport{DialContext: a.statusWebhookDialContext, TLSHandshakeTimeout: 5 * time.Second, ResponseHeaderTimeout: 5 * time.Second},
		}
	}
	return a.statusWebhookClient
}

func (a *App) validatedStatusWebhookURL(ctx context.Context) (*url.URL, error) {
	if strings.TrimSpace(a.config().StatusWebhookSecret) == "" {
		return nil, errors.New("BLUE_MAIL_STATUS_WEBHOOK_SECRET is required")
	}
	target, err := url.Parse(strings.TrimSpace(a.config().StatusWebhookURL))
	if err != nil || target.Hostname() == "" || target.User != nil || target.Fragment != "" {
		return nil, errors.New("invalid status webhook URL")
	}
	if target.Scheme != "https" && !(a.config().StatusWebhookAllowPrivateHosts && target.Scheme == "http") {
		return nil, errors.New("status webhook URL must use HTTPS")
	}
	if !a.config().StatusWebhookAllowPrivateHosts {
		if err := validatePublicWebhookHost(ctx, target.Hostname()); err != nil {
			return nil, err
		}
	}
	return target, nil
}

func (a *App) statusWebhookDialContext(ctx context.Context, network, address string) (net.Conn, error) {
	host, port, err := net.SplitHostPort(address)
	if err != nil {
		return nil, err
	}
	if a.config().StatusWebhookAllowPrivateHosts {
		return (&net.Dialer{Timeout: 5 * time.Second}).DialContext(ctx, network, address)
	}
	ips, err := net.DefaultResolver.LookupIP(ctx, "ip", host)
	if err != nil {
		return nil, err
	}
	for _, ip := range ips {
		if !isPublicUnicastIP(ip) {
			return nil, errors.New("private or local status webhook hosts are not allowed")
		}
	}
	dialer := &net.Dialer{Timeout: 5 * time.Second}
	var lastErr error
	for _, ip := range ips {
		conn, err := dialer.DialContext(ctx, network, net.JoinHostPort(ip.String(), port))
		if err == nil {
			return conn, nil
		}
		lastErr = err
	}
	if lastErr == nil {
		lastErr = errors.New("status webhook host resolved without usable addresses")
	}
	return nil, lastErr
}

func validatePublicWebhookHost(ctx context.Context, host string) error {
	if strings.EqualFold(host, "localhost") {
		return errors.New("localhost status webhook hosts are not allowed")
	}
	ips, err := net.DefaultResolver.LookupIP(ctx, "ip", host)
	if err != nil {
		return fmt.Errorf("failed to resolve status webhook host: %w", err)
	}
	for _, ip := range ips {
		if !isPublicUnicastIP(ip) {
			return errors.New("private or local status webhook hosts are not allowed")
		}
	}
	return nil
}

func truncateWebhookError(value string) string {
	value = strings.TrimSpace(value)
	if len(value) > 1000 {
		return value[:1000]
	}
	return value
}
