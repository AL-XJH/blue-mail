package app

import (
	"database/sql"
	"errors"
	"net/http"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/go-chi/chi/v5"
)

type AdminDeliveryQueueItem struct {
	ID            string `json:"id"`
	QueueType     string `json:"queueType"`
	Status        string `json:"status"`
	AttemptCount  int    `json:"attemptCount"`
	MaxAttempts   int    `json:"maxAttempts"`
	NextAttemptAt string `json:"nextAttemptAt,omitempty"`
	// RetryState 只对 send 队列的失败行有意义：scheduled = 还会自动退避重试，
	// terminal = 不会再自动尝试（次数耗尽 / 永久 5xx / 结果未知）。
	RetryState string `json:"retryState,omitempty"`
	// PayloadAvailable 表示原始报文还在（send 队列被 7 天清理后为 false，
	// 此时「重试」必然 409）。
	PayloadAvailable bool `json:"payloadAvailable"`
	// Retryable 与重试接口的守卫一致：只有 failed、报文还在、且上次不是
	// 「结果未知」的发送行才能重试。管理端以前只看 status，结果未知的行
	// 会渲染出一个点了必然 409 的按钮。
	Retryable bool `json:"retryable"`
	// Cancelable 与取消接口的 SQL 守卫一致（send 只允许 queued/failed，
	// webhook/telegram 只要未投递，两者都要求当前没有租约）。视图状态会把
	// status='sending' 归成 pending，UI 单看 status 会渲染出必然 409 的按钮。
	Cancelable  bool   `json:"cancelable"`
	LastError   string `json:"lastError,omitempty"`
	CreatedAt   string `json:"createdAt"`
	UpdatedAt   string `json:"updatedAt"`
	DeliveredAt string `json:"deliveredAt,omitempty"`
}

var (
	adminQueueEmailPattern = regexp.MustCompile(`(?i)\b[A-Z0-9._%+\-]+@[A-Z0-9.\-]+\.[A-Z]{2,}\b`)
	adminQueueURLPattern   = regexp.MustCompile(`(?i)https?://\S+`)
	adminQueueTokenPattern = regexp.MustCompile(`\b[0-9]{5,}:[A-Za-z0-9_-]{20,}\b`)
)

func (a *App) handleAdminDeliveryQueue(w http.ResponseWriter, r *http.Request) {
	limit := 50
	if raw := strings.TrimSpace(r.URL.Query().Get("limit")); raw != "" {
		if n, err := strconv.Atoi(raw); err == nil && n > 0 && n <= 100 {
			limit = n
		} else {
			badRequest(w, errors.New("invalid limit"))
			return
		}
	}
	page := 1
	if raw := strings.TrimSpace(r.URL.Query().Get("page")); raw != "" {
		if n, err := strconv.Atoi(raw); err == nil && n > 0 {
			page = n
		} else {
			badRequest(w, errors.New("invalid page"))
			return
		}
	}
	typeFilter := strings.TrimSpace(r.URL.Query().Get("queueType"))
	if typeFilter == "" {
		typeFilter = "all"
	}
	statusFilter := strings.TrimSpace(r.URL.Query().Get("status"))
	if statusFilter == "" {
		statusFilter = "all"
	}
	validTypes := map[string]bool{"all": true, "send": true, "webhook": true, "telegram": true}
	validStatuses := map[string]bool{"all": true, "pending": true, "failed": true, "delivered": true, "canceled": true}
	if !validTypes[typeFilter] || !validStatuses[statusFilter] {
		badRequest(w, errors.New("invalid queue filter"))
		return
	}

	// 每个来源表的 status 条件直接下推，别在 UNION 外面套 CASE 再过滤：
	// 那等于先把三张表全读出来再筛，翻页越深越慢。
	type queueSource struct {
		name  string
		where string
	}
	sources := []queueSource{
		{name: "send", where: sendQueueStatusWhere(statusFilter)},
		{name: "webhook", where: outboxStatusWhere(statusFilter)},
		{name: "telegram", where: outboxStatusWhere(statusFilter)},
	}
	if typeFilter != "all" {
		filtered := sources[:0]
		for _, source := range sources {
			if source.name == typeFilter {
				filtered = append(filtered, source)
			}
		}
		sources = filtered
	}
	selects := make([]string, 0, len(sources))
	total := 0
	for _, source := range sources {
		selects = append(selects, deliveryQueueSelect(source.name)+" WHERE "+source.where)
		var count int
		if err := a.db.QueryRowContext(r.Context(), "SELECT COUNT(*) FROM "+deliveryQueueTable(source.name)+" WHERE "+source.where).Scan(&count); err != nil {
			respondError(w, http.StatusInternalServerError, "failed to count delivery queue")
			return
		}
		// 每个来源最多只扫描 deliveryQueueMaxScan 行；totalCount 只统计
		// 实际能翻到的行，避免超出上限后显示还有数据却翻不出来。
		if count > deliveryQueueMaxScan {
			count = deliveryQueueMaxScan
		}
		total += count
	}
	items := []AdminDeliveryQueueItem{}
	if len(selects) == 0 {
		respondJSON(w, http.StatusOK, map[string]any{"items": items, "page": page, "limit": limit, "totalCount": 0})
		return
	}
	// page 由调用方任意给：page*limit 溢出成负数时 need 会绕过下面的钳制，
	// 变成 LIMIT -1（整表扫）和负数容量的 make。越界直接 400，非法页不进查询。
	if page-1 > deliveryQueueMaxScan/limit {
		badRequest(w, errors.New("page out of range"))
		return
	}

	// 分页不再用 OFFSET 扫全表：每个来源只取前 page*limit 条（有上限），
	// 在 Go 里按 (updated_at,id) 归并后切片。三张表都走 (updated_at,id) 索引。
	need := page * limit
	if need > deliveryQueueMaxScan {
		need = deliveryQueueMaxScan
	}
	merged := make([]AdminDeliveryQueueItem, 0, need*len(selects))
	for _, selectSQL := range selects {
		rows, err := a.db.QueryContext(r.Context(), selectSQL+" ORDER BY updated_at DESC,id DESC LIMIT ?", need)
		if err != nil {
			respondError(w, http.StatusInternalServerError, "failed to list delivery queue")
			return
		}
		now := a.now().UTC()
		for rows.Next() {
			var item AdminDeliveryQueueItem
			var payloadAvailable int
			var rawStatus, leaseUntil string
			if err := rows.Scan(&item.ID, &item.QueueType, &item.Status, &item.AttemptCount, &item.MaxAttempts, &item.NextAttemptAt, &item.LastError, &item.CreatedAt, &item.UpdatedAt, &item.DeliveredAt, &payloadAvailable, &rawStatus, &leaseUntil); err != nil {
				rows.Close()
				respondError(w, http.StatusInternalServerError, "failed to scan delivery queue")
				return
			}
			item.LastError = sanitizeAdminQueueError(item.LastError)
			item.PayloadAvailable = payloadAvailable != 0
			leaseFree := strings.TrimSpace(leaseUntil) == "" || !parseTime(leaseUntil).After(now)
			undelivered := strings.TrimSpace(item.DeliveredAt) == ""
			// 管理端以前直接展示 next_attempt_at：终态行被写成 365 天后的
			// 「下次重试：2027-…」，看起来还在计划中。
			if item.QueueType == "send" {
				raw := strings.ToLower(strings.TrimSpace(rawStatus))
				item.Cancelable = undelivered && leaseFree && (raw == "queued" || raw == "failed")
				if item.Status == "failed" {
					item.RetryState = sendQueueRetryState(sendQueueStatusFailed, item.AttemptCount, item.MaxAttempts, parseTime(item.NextAttemptAt), now)
					item.Retryable = item.PayloadAvailable && !sendQueueFailureOutcomeUnknown(item.LastError) && leaseFree
				}
			} else {
				// webhook/telegram 的取消就是删除未投递行；重试要求次数耗尽。
				item.Cancelable = undelivered && leaseFree
				item.Retryable = undelivered && leaseFree && item.AttemptCount >= item.MaxAttempts
			}
			merged = append(merged, item)
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			respondError(w, http.StatusInternalServerError, "failed to list delivery queue")
			return
		}
		rows.Close()
	}
	sort.SliceStable(merged, func(i, j int) bool {
		left, right := parseTime(merged[i].UpdatedAt), parseTime(merged[j].UpdatedAt)
		if !left.Equal(right) {
			return left.After(right)
		}
		return merged[i].ID > merged[j].ID
	})
	offset := (page - 1) * limit
	if offset < len(merged) {
		end := min(offset+limit, len(merged))
		items = append(items, merged[offset:end]...)
	}
	respondJSON(w, http.StatusOK, map[string]any{"items": items, "page": page, "limit": limit, "totalCount": total})
}

func sanitizeAdminQueueError(value string) string {
	value = adminQueueTokenPattern.ReplaceAllString(value, "[token redacted]")
	value = adminQueueURLPattern.ReplaceAllString(value, "[url redacted]")
	value = adminQueueEmailPattern.ReplaceAllString(value, "[email redacted]")
	value = strings.TrimSpace(value)
	if len(value) > 240 {
		// 回退到 UTF-8 字符边界，避免中文或 emoji 被切成半个字符。
		cut := 240
		for cut > 0 && !utf8.RuneStart(value[cut]) {
			cut--
		}
		value = value[:cut]
	}
	return value
}

func (a *App) handleAdminDeliveryQueueRetry(w http.ResponseWriter, r *http.Request) {
	a.adminDeliveryQueueMutation(w, r, true)
}

func (a *App) handleAdminDeliveryQueueCancel(w http.ResponseWriter, r *http.Request) {
	a.adminDeliveryQueueMutation(w, r, false)
}

func (a *App) adminDeliveryQueueMutation(w http.ResponseWriter, r *http.Request, retry bool) {
	queueType := strings.TrimSpace(chi.URLParam(r, "queueType"))
	id := strings.TrimSpace(chi.URLParam(r, "id"))
	if id == "" || (queueType != "send" && queueType != "webhook" && queueType != "telegram") {
		badRequest(w, errors.New("invalid delivery queue item"))
		return
	}
	now := queueTimestamp(a.now().UTC())
	lease := "(lease_until IS NULL OR lease_until<=?)"
	var (
		res sql.Result
		err error
	)
	switch queueType {
	case "send":
		if retry {
			// 与 webmail / OpenAPI 的「重试」入口共用同一套守卫：结果未知的
			// 投递再发一次就是重复邮件；报文已被清理的重试只会发空信。
			// 管理端以前直接 UPDATE，把这两条都绕过去了。
			var status, lastError, payload string
			if err := a.db.QueryRowContext(r.Context(), `SELECT status,COALESCE(last_error,''),COALESCE(mime_base64,'') FROM send_queue WHERE id=?`, id).Scan(&status, &lastError, &payload); err != nil {
				if errors.Is(err, sql.ErrNoRows) {
					respondError(w, http.StatusConflict, "delivery queue item is no longer eligible")
					return
				}
				respondError(w, http.StatusInternalServerError, "failed to load delivery queue item")
				return
			}
			if status != sendQueueStatusFailed {
				respondError(w, http.StatusConflict, "delivery queue item is no longer eligible")
				return
			}
			if sendQueueFailureOutcomeUnknown(lastError) {
				respondError(w, http.StatusConflict, "delivery outcome unknown; refusing to resend")
				return
			}
			if strings.TrimSpace(payload) == "" {
				respondError(w, http.StatusConflict, "stored message payload is missing")
				return
			}
			// 上面的 SELECT 只用于给出精确的错误文案；真正的守卫必须写进这条
			// UPDATE 里。SELECT 与 UPDATE 之间 worker 可能把该行 claim 走再失败
			// 回 failed（last_error 变成结果未知、mime_base64 被清空、lease 重置
			// 为 NULL），此时仅凭 status/lease 仍会命中，导致重复投递或发出空信。
			// 所以这里原子地复查结果未知标记与报文是否还在。
			res, err = a.db.ExecContext(r.Context(), `UPDATE send_queue SET status='queued',attempt_count=0,next_attempt_at=?,last_error='',updated_at=?,delivered_at=NULL,lease_owner='',lease_token='',lease_until=NULL WHERE id=? AND status='failed' AND delivered_at IS NULL AND (INSTR(COALESCE(last_error,''),'delivery outcome unknown')=0 AND INSTR(COALESCE(last_error,''),'send attempt interrupted after the last allowed attempt')=0) AND TRIM(COALESCE(mime_base64,''))<>'' AND `+lease, now, now, id, now)
		} else {
			res, err = a.db.ExecContext(r.Context(), `UPDATE send_queue SET status='canceled',mime_base64='',last_error='',updated_at=?,lease_owner='',lease_token='',lease_until=NULL WHERE id=? AND status IN ('queued','failed') AND delivered_at IS NULL AND `+lease, now, id, now)
		}
	case "webhook", "telegram":
		table := "status_webhook_outbox"
		if queueType == "telegram" {
			table = "telegram_notification_outbox"
		}
		if retry {
			res, err = a.db.ExecContext(r.Context(), `UPDATE `+table+` SET attempt_count=0,next_attempt_at=?,last_error='',updated_at=?,lease_owner='',lease_token='',lease_until=NULL WHERE id=? AND delivered_at IS NULL AND attempt_count>=10 AND `+lease, now, now, id, now)
		} else {
			res, err = a.db.ExecContext(r.Context(), `DELETE FROM `+table+` WHERE id=? AND delivered_at IS NULL AND `+lease, id, now)
		}
	}
	if err != nil {
		respondError(w, http.StatusInternalServerError, "failed to update delivery queue item")
		return
	}
	if n, _ := res.RowsAffected(); n == 0 {
		respondError(w, http.StatusConflict, "delivery queue item is no longer eligible")
		return
	}
	a.log.Info("admin delivery queue mutation", "actor", currentUser(r).ID, "queue_type", queueType, "item_id", id, "action", map[bool]string{true: "retry", false: "cancel"}[retry])
	respondJSON(w, http.StatusOK, map[string]any{"ok": true})
}

const deliveryQueueMaxScan = 5000

func deliveryQueueTable(name string) string {
	switch name {
	case "webhook":
		return "status_webhook_outbox"
	case "telegram":
		return "telegram_notification_outbox"
	default:
		return "send_queue"
	}
}

func deliveryQueueSelect(name string) string {
	switch name {
	case "webhook", "telegram":
		// 末尾两列给「取消/重试按钮该不该出现」用：视图状态把
		// attempt_count>=10 归成 failed，但删除（取消）只要求未投递且没有租约，
		// 重试则要求 attempt_count>=10。原始列一起带出来，避免 UI 猜。
		return `SELECT id,'` + name + `' AS queue_type,
			CASE WHEN delivered_at IS NOT NULL THEN 'delivered' WHEN attempt_count>=10 THEN 'failed' ELSE 'pending' END AS queue_status,
			attempt_count,10 AS max_attempts,next_attempt_at,last_error,created_at,updated_at,COALESCE(delivered_at,'') AS delivered_at,
			0 AS payload_available,
			'' AS raw_status,COALESCE(lease_until,'') AS lease_until
			FROM ` + deliveryQueueTable(name)
	default:
		// send 的视图状态会把 status='sending' 归成 pending；取消只允许
		// queued/failed，所以必须把原始 status 和 lease 一起带出来，
		// 否则正在投递的行会渲染一个点了必然 409 的「取消」。
		return `SELECT id,'send' AS queue_type,
			CASE WHEN delivered_at IS NOT NULL OR status='delivered' THEN 'delivered' WHEN status='canceled' THEN 'canceled' WHEN status='failed' THEN 'failed' ELSE 'pending' END AS queue_status,
			attempt_count,max_attempts,next_attempt_at,last_error,created_at,updated_at,COALESCE(delivered_at,'') AS delivered_at,
			CASE WHEN LENGTH(COALESCE(mime_base64,''))>0 THEN 1 ELSE 0 END AS payload_available,
			COALESCE(status,'') AS raw_status,COALESCE(lease_until,'') AS lease_until
			FROM send_queue`
	}
}

func sendQueueStatusWhere(status string) string {
	switch status {
	case "delivered":
		return `(delivered_at IS NOT NULL OR status='delivered')`
	case "canceled":
		return `(delivered_at IS NULL AND status<>'delivered' AND status='canceled')`
	case "failed":
		return `(delivered_at IS NULL AND status<>'delivered' AND status<>'canceled' AND status='failed')`
	case "pending":
		return `(delivered_at IS NULL AND status<>'delivered' AND status<>'canceled' AND status<>'failed')`
	default:
		return "1=1"
	}
}

func outboxStatusWhere(status string) string {
	switch status {
	case "delivered":
		return `delivered_at IS NOT NULL`
	case "failed":
		return `delivered_at IS NULL AND attempt_count>=10`
	case "pending":
		return `delivered_at IS NULL AND attempt_count<10`
	case "canceled":
		return "0=1"
	default:
		return "1=1"
	}
}
