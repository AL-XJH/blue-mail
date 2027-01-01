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
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	statusWebhookMaxAttempts  = 10
	statusWebhookScanInterval = 10 * time.Second
	statusWebhookBatchSize    = 20
)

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
	return a.insertStatusWebhookBatch(ctx, db, a.appendStatusWebhook(nil, eventKey, eventType, mailboxID, data))
}

const statusWebhookColumns = 8

func (a *App) appendStatusWebhook(args []any, eventKey, eventType, mailboxID string, data any) []any {
	now := a.now().UTC()
	id := newID("whk")
	payload := jsonEncode(statusWebhookEnvelope{ID: id, Type: eventType, CreatedAt: now.Format(time.RFC3339Nano), Data: data})
	stamp := queueTimestamp(now)
	return append(args, id, eventKey, eventType, mailboxID, payload, stamp, stamp, stamp)
}

// 每个回执批次至多 80 行。单条通知和批量通知使用相同的幂等键和载荷。
func (a *App) insertStatusWebhookBatch(ctx context.Context, db dbExecutor, args []any) error {
	if len(args) == 0 {
		return nil
	}
	values := strings.TrimSuffix(strings.Repeat("(?,?,?,?,?,?,?,?),", len(args)/statusWebhookColumns), ",")
	query := insertIgnoreSQL(a.config().DBDriver, `INSERT INTO status_webhook_outbox(id,event_key,event_type,mailbox_id,payload_json,next_attempt_at,created_at,updated_at)
 VALUES `+values, `(event_key)`)
	_, err := db.ExecContext(ctx, query, args...)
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
	ticker := time.NewTicker(statusWebhookScanInterval)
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
var errStatusWebhookNotSent = errors.New("status webhook not sent")

// 仅保留解析后的时间，避免把接收方可控的响应头写入日志和管理接口。
type statusWebhookRetryError struct {
	code    int
	retryAt time.Time
}

func (e *statusWebhookRetryError) Error() string {
	return fmt.Sprintf("status webhook returned %d", e.code)
}

func httpRetryAt(raw string, now time.Time) time.Time {
	const maxDelay = 24 * time.Hour
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return time.Time{}
	}
	if seconds, err := strconv.ParseUint(raw, 10, 64); err == nil {
		// 先截断再转换，避免极大的秒数溢出成负数。
		return now.Add(time.Duration(min(seconds, uint64(maxDelay/time.Second))) * time.Second)
	}
	date, err := http.ParseTime(raw)
	if err != nil || !date.After(now) {
		return time.Time{}
	}
	return now.Add(min(date.Sub(now), maxDelay))
}

var webhookPollSQL = fmt.Sprintf(`SELECT id FROM status_webhook_outbox
		WHERE `+webhookReadyWhere+` AND next_attempt_at<=? AND (lease_until IS NULL OR lease_until<=?) ORDER BY next_attempt_at,created_at LIMIT %d`, statusWebhookBatchSize)

func (a *App) processDueStatusWebhooks(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if !a.statusWebhookConfigured() {
		return nil
	}
	started := time.Now()
	// 目标配置必须在 claim 之前校验：claim 会递增 attempt_count，非法 URL
	// 或私网地址属于不会自行恢复的配置问题，不能按投递失败耗尽事件预算。
	if _, err := a.validatedStatusWebhookURL(ctx); err != nil {
		return fmt.Errorf("status webhook target is invalid: %w", err)
	}
	for {
		more, err := a.processDueStatusWebhookBatch(ctx)
		if err != nil {
			return err
		}
		// Finish the batch before yielding; an unchanged batch waits for the next poll.
		if !more || time.Since(started) >= statusWebhookScanInterval {
			return ctx.Err()
		}
	}
}

func (a *App) processDueStatusWebhookBatch(ctx context.Context) (bool, error) {
	if err := ctx.Err(); err != nil {
		return false, err
	}
	nowText := queueTimestamp(a.now().UTC())
	rows, err := a.db.QueryContext(ctx, webhookPollSQL, nowText, nowText)
	if err != nil {
		return false, err
	}
	ids := []string{}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return false, err
		}
		ids = append(ids, id)
	}
	// Next 的迭代错误只能由 Err 报告，Close 不返回它；漏检查会把中途读失败
	// 当成正常结束，未取到的 id 被静默跳过本轮。
	if err := rows.Err(); err != nil {
		rows.Close()
		return false, err
	}
	if err := rows.Close(); err != nil {
		return false, err
	}
	claimed := false
	for _, id := range ids {
		if err := ctx.Err(); err != nil {
			return false, err
		}
		value, err := a.claimStatusWebhook(ctx, id)
		if errors.Is(err, sql.ErrNoRows) {
			continue
		}
		if err != nil {
			if ctx.Err() != nil {
				return false, ctx.Err()
			}
			// 单条 claim 失败不应阻断同一批其他已到期事件，下一轮仍可重试。
			if a.log != nil {
				a.log.Warn("failed to claim status webhook", "id", id, "error", err)
			}
			continue
		}
		claimed = true
		if err := a.deliverStatusWebhook(ctx, value); err != nil {
			now := a.now().UTC()
			// 请求前中断或 worker 停机时按原 token 退还尝试。已被接管的任务
			// 不受影响。独立的 HTTP 超时仍按正常失败处理。
			parentErr := ctx.Err()
			if errors.Is(err, errStatusWebhookNotSent) || (parentErr != nil && errors.Is(err, parentErr)) {
				a.persistStatusWebhookOutbox(ctx, `UPDATE status_webhook_outbox SET attempt_count=attempt_count-1,
   next_attempt_at=?,updated_at=?,lease_owner='',lease_token='',lease_until=NULL
   WHERE id=? AND delivered_at IS NULL AND lease_token=? AND attempt_count>0`,
					queueTimestamp(now.Add(sendRetryDelay(1))), queueTimestamp(now), value.id, value.leaseToken)
				if parentErr != nil {
					return false, parentErr
				}
				if !errors.Is(err, sql.ErrNoRows) && a.log != nil {
					a.log.Warn("failed to prepare status webhook", "id", id, "error", err)
				}
				continue
			}
			if errors.Is(err, errStatusWebhookPermanent) {
				// 永久 4xx 是终态失败，不是「已投递」：写 delivered_at 会让管理端
				// 显示成功、并失去显式重试入口。把 attempt 顶到上限即结束自动重试，
				// 队列据此投影成 failed，管理员可在修好端点后手动重试。
				a.persistStatusWebhookOutbox(ctx, `UPDATE status_webhook_outbox SET last_error=?,attempt_count=?,updated_at=?,lease_owner='',lease_token='',lease_until=NULL WHERE id=? AND delivered_at IS NULL AND lease_token=?`, truncateWebhookError(err.Error()), statusWebhookMaxAttempts, queueTimestamp(now), value.id, value.leaseToken)
				continue
			}
			next := now.Add(sendRetryDelay(value.attempt))
			// 对端可以要求更长的恢复时间，不能缩短本地退避造成频繁重试。
			var retry *statusWebhookRetryError
			if errors.As(err, &retry) && retry.retryAt.After(next) {
				next = retry.retryAt
			}
			a.persistStatusWebhookOutbox(ctx, `UPDATE status_webhook_outbox SET next_attempt_at=?,last_error=?,updated_at=?,lease_owner='',lease_token='',lease_until=NULL WHERE id=? AND delivered_at IS NULL AND lease_token=?`, queueTimestamp(next), truncateWebhookError(err.Error()), queueTimestamp(now), value.id, value.leaseToken)
			continue
		}
		now := queueTimestamp(a.now().UTC())
		if !a.persistStatusWebhookOutbox(ctx, `UPDATE status_webhook_outbox SET last_error='',updated_at=?,delivered_at=?,lease_owner='',lease_token='',lease_until=NULL WHERE id=? AND delivered_at IS NULL AND lease_token=?`, now, now, value.id, value.leaseToken) {
			// 对端已返回 2xx，无法保存回执时停止自动重发，留给管理员核对。
			a.persistStatusWebhookOutbox(ctx, `UPDATE status_webhook_outbox SET last_error=?,attempt_count=?,updated_at=?,lease_owner='',lease_token='',lease_until=NULL
                WHERE id=? AND delivered_at IS NULL AND lease_token=?`,
				"webhook accepted but receipt could not be saved; check the receiver before retrying", statusWebhookMaxAttempts, now, value.id, value.leaseToken)
		}
	}
	return len(ids) == statusWebhookBatchSize && claimed, nil
}

// 停机时也要完成写回。所有结果更新都按原租约清空 token，因此即使前一次
// 实际提交后才报错，重试也不会重复退还次数或覆盖新租约。零行表示无需再写。
func (a *App) persistStatusWebhookOutbox(parent context.Context, query string, args ...any) bool {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(parent), 5*time.Second)
	defer cancel()
	var err error
	for attempt := 0; attempt < 3; attempt++ {
		if _, err = a.db.ExecContext(ctx, query, args...); err == nil {
			return true
		}
		if attempt == 2 || ctx.Err() != nil {
			break
		}
		select {
		case <-time.After(time.Duration(attempt+1) * 50 * time.Millisecond):
		case <-ctx.Done():
		}
	}
	if a.log != nil {
		a.log.Warn("failed to persist status webhook outbox state", "error", err)
	}
	return false
}

func (a *App) claimStatusWebhook(ctx context.Context, id string) (statusWebhookOutboxItem, error) {
	now := a.now().UTC()
	nowText := queueTimestamp(now)
	token := newID("lease")
	var item statusWebhookOutboxItem
	err := a.db.QueryRowContext(ctx, `UPDATE status_webhook_outbox SET attempt_count=attempt_count+1,updated_at=?,lease_owner=?,lease_token=?,lease_until=? WHERE id=? AND delivered_at IS NULL AND attempt_count<? AND next_attempt_at<=? AND (lease_until IS NULL OR lease_until<=?) RETURNING id,payload_json,attempt_count,lease_token`, nowText, a.workerID, token, queueTimestamp(now.Add(outboxLeaseDuration)), id, statusWebhookMaxAttempts, nowText, nowText).Scan(&item.id, &item.payload, &item.attempt, &item.leaseToken)
	return item, err
}

func (a *App) deliverStatusWebhook(ctx context.Context, item statusWebhookOutboxItem) error {
	cfg := a.config()
	target, err := validateStatusWebhookURL(ctx, cfg)
	if err != nil {
		return fmt.Errorf("%w: %w", errStatusWebhookNotSent, err)
	}
	payload := []byte(item.payload)
	timestamp := strconv.FormatInt(a.now().UTC().Unix(), 10)
	mac := hmac.New(sha256.New, []byte(cfg.StatusWebhookSecret))
	_, _ = mac.Write([]byte(timestamp + "."))
	_, _ = mac.Write(payload)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, target.String(), bytes.NewReader(payload))
	if err != nil {
		return fmt.Errorf("%w: failed to create status webhook request", errStatusWebhookNotSent)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", ProductName+"-Webhook/1.0")
	req.Header.Set("X-BlueMail-Webhook-Id", item.id)
	req.Header.Set("X-BlueMail-Timestamp", timestamp)
	req.Header.Set("X-BlueMail-Signature", "sha256="+hex.EncodeToString(mac.Sum(nil)))
	// DNS 校验期间租约可能到期，任务也可能已被接管或删除。只允许当前
	// 持有者在租约有效期内续租，为接下来的 HTTP 请求留出完整超时时间。
	now := a.now().UTC()
	var claimed string
	if err := a.db.QueryRowContext(ctx, `UPDATE status_webhook_outbox SET lease_until=?
        WHERE id=? AND delivered_at IS NULL AND lease_token=? AND lease_until>? RETURNING id`,
		queueTimestamp(now.Add(outboxLeaseDuration)), item.id, item.leaseToken, queueTimestamp(now)).Scan(&claimed); err != nil {
		return fmt.Errorf("%w: %w", errStatusWebhookNotSent, err)
	}
	resp, err := a.statusWebhookHTTPClient().Do(req)
	if err != nil {
		// url.Error 的文本包含完整路径和查询参数，不能把接收端凭据写入 outbox。
		if parentErr := ctx.Err(); parentErr != nil && errors.Is(err, parentErr) {
			return parentErr
		}
		var transport net.Error
		if errors.As(err, &transport) && transport.Timeout() {
			return errors.New("status webhook request timed out")
		}
		return errors.New("status webhook request failed")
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
		switch resp.StatusCode {
		case http.StatusRequestEntityTooLarge:
			if retryAt := httpRetryAt(resp.Header.Get("Retry-After"), a.now().UTC()); !retryAt.IsZero() {
				return &statusWebhookRetryError{code: resp.StatusCode, retryAt: retryAt}
			}
			return fmt.Errorf("%w: HTTP %d", errStatusWebhookPermanent, resp.StatusCode)
		case http.StatusTooManyRequests, http.StatusServiceUnavailable:
			return &statusWebhookRetryError{code: resp.StatusCode, retryAt: httpRetryAt(resp.Header.Get("Retry-After"), a.now().UTC())}
		case http.StatusUnauthorized, http.StatusForbidden, http.StatusRequestTimeout, http.StatusTooEarly:
			// A receiver returning 425 declined processing and can accept a later POST.
		default:
			if resp.StatusCode >= 400 && resp.StatusCode < 500 {
				return fmt.Errorf("%w: HTTP %d", errStatusWebhookPermanent, resp.StatusCode)
			}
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
	return validateStatusWebhookURL(ctx, a.config())
}

func validateStatusWebhookURL(ctx context.Context, cfg *Config) (*url.URL, error) {
	if strings.TrimSpace(cfg.StatusWebhookSecret) == "" {
		return nil, errors.New("BLUE_MAIL_STATUS_WEBHOOK_SECRET is required")
	}
	target, err := url.Parse(strings.TrimSpace(cfg.StatusWebhookURL))
	if err != nil || target.Hostname() == "" || target.User != nil || target.Fragment != "" {
		return nil, errors.New("invalid status webhook URL")
	}
	if target.Scheme != "https" && !(cfg.StatusWebhookAllowPrivateHosts && target.Scheme == "http") {
		return nil, errors.New("status webhook URL must use HTTPS")
	}
	if !cfg.StatusWebhookAllowPrivateHosts {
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
	const maxBytes = 1000
	// PostgreSQL text rejects NUL even in a valid UTF-8 string. Keep the
	// byte limit on the sanitized text and cut only at a rune boundary.
	value = strings.ReplaceAll(validUTF8(strings.TrimSpace(value)), "\x00", "\uFFFD")
	if len(value) > maxBytes {
		end := maxBytes
		for !utf8.RuneStart(value[end]) {
			end--
		}
		return value[:end]
	}
	return value
}

// 以发送者邮箱关联通知，删除邮箱时与审计推送一起清理。本地重试时
// Sent 可能已删除，只按原副本 ID 回查交接记录，不按收件人或单独的 RFC Message-ID 猜测。
func (a *App) enqueueReceiptWebhooks(ctx context.Context, db deliveryEventDB, ids []any) error {
	marks := strings.Repeat("?,", len(ids)-1) + "?"
	sender := "COALESCE(q.mailbox_id,m.mailbox_id)"
	if a.config().DBDriver == databaseDriverSQLite {
		sender = `COALESCE(q.mailbox_id,m.mailbox_id,CASE WHEN e.provider='local' AND e.sent_message_id<>'' THEN
   COALESCE((SELECT l.mailbox_id FROM local_submission_envelopes l
       WHERE l.source_id=e.sent_message_id AND l.message_id=e.rfc_message_id),
     (SELECT sq.mailbox_id FROM send_queue sq WHERE sq.sent_message_id=e.sent_message_id
       AND sq.message_id=e.rfc_message_id ORDER BY sq.created_at DESC,sq.id DESC LIMIT 1)) END)`
	}
	rows, err := db.QueryContext(ctx, `SELECT e.id,e.external_id,e.provider,e.queue_id,e.sent_message_id,e.rfc_message_id,
 e.recipient,e.status,e.reason,e.occurred_at,e.created_at,`+sender+`
 FROM delivery_events e
 LEFT JOIN send_queue q ON e.provider='smtp' AND q.id=e.queue_id
 LEFT JOIN messages m ON e.provider='local' AND m.id=e.sent_message_id
 WHERE e.id IN (`+marks+`) AND e.status IN ('delivered','rejected')`, ids...)
	if err != nil {
		return err
	}
	defer rows.Close()
	args := make([]any, 0, len(ids)*statusWebhookColumns)
	for rows.Next() {
		var mailboxID sql.NullString
		var occurred, created string
		var e DeliveryEvent
		if err := rows.Scan(&e.ID, &e.ExternalID, &e.Provider, &e.QueueID, &e.MessageID, &e.RFCMessageID, &e.Recipient, &e.Status, &e.Reason, &occurred, &created, &mailboxID); err != nil {
			return err
		}
		if mailboxID.String == "" {
			continue
		}
		e.OccurredAt, e.CreatedAt = parseTime(occurred), parseTime(created)
		// 同一任务在人工重试时可以再次被同一地址拒收，使用新回执 ID 区分两次结果。
		args = a.appendStatusWebhook(args, "receipt:"+e.ID, "delivery."+e.Status, mailboxID.String, e)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if err := a.insertStatusWebhookBatch(ctx, db, args); err == nil || len(args) <= statusWebhookColumns || ctx.Err() != nil {
		return err
	}
	// 单条通知出错时其余地址仍需入队。复用相同的 ID 和事件键，避免重复通知。
	var firstErr error
	for row := range slices.Chunk(args, statusWebhookColumns) {
		if err := a.insertStatusWebhookBatch(ctx, db, row); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	return firstErr
}
