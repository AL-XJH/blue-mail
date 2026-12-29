package app

import (
	"context"
	"database/sql"
	"errors"
	"math"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/go-chi/chi/v5"
)

type AdminDeliveryQueueItem struct {
	ID            string `json:"id"`
	QueueType     string `json:"queueType"`
	Source        string `json:"source,omitempty"`
	WebhookEvent  string `json:"webhookEvent,omitempty"`
	Status        string `json:"status"`
	AttemptCount  int    `json:"attemptCount"`
	MaxAttempts   int    `json:"maxAttempts"`
	NextAttemptAt string `json:"nextAttemptAt,omitempty"`
	// ready/backoff 只包含还有自动投递排期的任务。等待恢复的 SMTP 任务不能直接重发。
	DeliveryState   string `json:"deliveryState,omitempty"`
	ReadyForSeconds int64  `json:"readyForSeconds,omitempty"`
	// 有收件人被永久拒收时，其他收件人仍可能已投递。管理端仅展示回执数。
	SMTPRejectionCount int `json:"smtpRejectionCount"`
	// InFlight 只反映当前有效租约，不暴露 worker 或租约凭据。
	InFlight              bool  `json:"inFlight"`
	LeaseRemainingSeconds int64 `json:"leaseRemainingSeconds,omitempty"`
	NextAttemptInSeconds  int64 `json:"nextAttemptInSeconds,omitempty"`
	// scheduled 表示已安排自动重试，terminal 表示已停止自动重试。
	RetryState string `json:"retryState,omitempty"`
	// PayloadAvailable 表示原始报文还在（send 队列被 7 天清理后为 false，
	// 此时「重试」必然 409）。
	PayloadAvailable bool `json:"payloadAvailable"`
	// Retryable 与重试接口的守卫一致：只有 failed、报文还在、且上次不是
	// 「结果未知」的发送行才能重试。管理端以前只看 status，结果未知的行
	// 会渲染出一个点了必然 409 的按钮。
	Retryable          bool   `json:"retryable"`
	RetryBlockedReason string `json:"retryBlockedReason,omitempty"`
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
	// RCPT 支持带撇号等符号的外域本地部分和单标签域。保留 SMTP 状态码，
	// 对含 @ 的地址整体脱敏，避免只遮住撇号后面的半个地址。
	adminQueueEmailPattern = regexp.MustCompile(`[^\s<>(),:;@]+@[^\s<>(),:;@]+`)
	adminQueueURLPattern   = regexp.MustCompile(`(?i)https?://\S+`)
	// Telegram API 路径会在数字前紧接 bot，令牌也可以以连字符结尾。
	adminQueueTokenPattern = regexp.MustCompile(`[0-9]{5,}:[A-Za-z0-9_-]{20,}`)
)

// 日期按 UTC 零点解释，带时区的时间先转为队列列使用的定宽 UTC 格式。
func deliveryQueueTimeBound(raw string) (string, error) {
	if strings.TrimSpace(raw) == "" {
		return "", nil
	}
	t, err := parseTimeQuery(raw)
	if err != nil || t.IsZero() || t.UTC().Year() < 1 || t.UTC().Year() > 9999 {
		return "", errors.New("invalid queue time")
	}
	return queueTimestamp(t), nil
}

// 创建和更新时间可独立限定。左闭右开便于按相邻窗口排查，重试只改变更新时间。
func deliveryTimeFilter(params url.Values) (string, []any, error) {
	var clause string
	var args []any
	for _, field := range []string{"updated", "created"} {
		from, err := deliveryQueueTimeBound(params.Get(field + "From"))
		if err != nil {
			return "", nil, errors.New("invalid " + field + "From")
		}
		before, err := deliveryQueueTimeBound(params.Get(field + "Before"))
		if err != nil || (before != "" && before <= from) {
			return "", nil, errors.New("invalid " + field + "Before")
		}
		if from != "" {
			clause += " AND " + field + "_at>=?"
			args = append(args, from)
		}
		if before != "" {
			clause += " AND " + field + "_at<?"
			args = append(args, before)
		}
	}
	return clause, args, nil
}

// 按已尝试次数筛选，包含两端。显式的 0 可以单独查出还没尝试过的任务。
// column 只由调用方传入固定列名，所有请求值均绑定为整数。
func deliveryAttemptFilter(params url.Values, column string) (string, []any, error) {
	var clause string
	var args []any
	var lower uint64
	if raw := strings.TrimSpace(params.Get("minAttempts")); raw != "" {
		n, err := strconv.ParseUint(raw, 10, 63)
		if err != nil {
			return "", nil, errors.New("invalid minAttempts")
		}
		lower = n
		clause += " AND " + column + ">=?"
		args = append(args, int64(n))
	}
	if raw := strings.TrimSpace(params.Get("maxAttempts")); raw != "" {
		n, err := strconv.ParseUint(raw, 10, 63)
		if err != nil || n < lower {
			return "", nil, errors.New("invalid maxAttempts")
		}
		clause += " AND " + column + "<=?"
		args = append(args, int64(n))
	}
	return clause, args, nil
}

// 列表和索引按同一个来源分类，旧规则和带摘要的规则共用一段有序索引。
// 只折叠 rule_forward: 前缀，返回值和入队去重键仍保留原始 source。
const deliveryQueueSourceSQL = "CASE WHEN SUBSTR(source,1,LENGTH('" + sendSourceRuleForward + ":'))='" + sendSourceRuleForward + ":' THEN '" + sendSourceRuleForward + "' ELSE source END"

// 旧数据可能使用整秒或变宽的小数秒，比较 UTC 排期时移除 Z。
const deliveryQueueTerminalSend = "(attempt_count>=max_attempts OR next_attempt_at='" + sendQueueNoAutoRetryAt + "' OR REPLACE(next_attempt_at,'Z','')>? OR " + sendQueueUnknownSQL + ")"

// 与 worker 共用部分索引。先按下一秒缩小范围，再精确比较旧版 UTC 小数秒。
const deliveryQueueScheduledSend = sendQueueRetryWhere + " AND next_attempt_at<? AND REPLACE(next_attempt_at,'Z','')<=?"

// 只按队列 ID 关联，规则转发等任务可能没有 Sent 副本。与 worker 的拒收清理口径一致。
const smtpRejectionWhere = "provider='smtp' AND status='rejected'"
const queueSMTPRejections = "FROM delivery_events WHERE " + smtpRejectionWhere + " AND queue_id=send_queue.id"

// 显式的 0 只查已到期的任务。正数要求有可比较的排期，不能把没有
// 时间的历史记录当成已积压很久。租约、重试资格始终按当前时间判断。
func deliveryReadyAge(raw string) (time.Duration, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return -1, nil
	}
	seconds, err := strconv.ParseUint(raw, 10, 63)
	if err != nil || seconds > math.MaxInt64/uint64(time.Second) {
		return 0, errors.New("invalid minReadySeconds")
	}
	return time.Duration(seconds) * time.Second, nil
}

func deliveryQueueStateWhere(name, state string, now time.Time, minAge time.Duration) (string, []any) {
	if minAge >= 0 && state != "ready" {
		return "0=1", nil
	}
	stamp := queueTimestamp(now)
	switch state {
	case "in_flight":
		return deliveryQueueActiveLeaseWhere(name), []any{stamp}
	case "recovery_pending":
		if name != "send" {
			return "0=1", nil
		}
		return "status='sending' AND delivered_at IS NULL AND " + sendQueueRecoveryDue, []any{stamp, queueTimestamp(now.Add(-sendQueueStaleAfter))}
	case "ready", "backoff":
		eligible := "attempt_count<10"
		args := []any{stamp}
		if name == "send" {
			eligible = "status IN ('queued','failed') AND (status='queued' OR NOT " + deliveryQueueTerminalSend + ")"
			args = append(args, strings.TrimSuffix(queueTimestamp(now.Add(sendQueueTerminalAttemptHorizon)), "Z"))
		}
		if minAge > 0 {
			eligible += " AND next_attempt_at<>''"
			now = now.Add(-minAge)
		}
		// 先沿 worker 的排期索引做范围查找，再精确比较变宽的 UTC 时间。
		// 同秒的旧数据可能以 Z 提前结尾，ready 的粗筛上界需放宽到下一秒。
		cutoff := strings.TrimSuffix(queueTimestamp(now), "Z")
		window := "next_attempt_at<? AND REPLACE(next_attempt_at,'Z','')<=?"
		bound := queueTimestamp(now.Truncate(time.Second).Add(time.Second))
		if state == "backoff" {
			window = "next_attempt_at>? AND REPLACE(next_attempt_at,'Z','')>?"
			bound = cutoff
		}
		return "delivered_at IS NULL AND (lease_until IS NULL OR lease_until<=?) AND " + eligible + " AND " + window, append(args, bound, cutoff)
	default:
		return "1=1", nil
	}
}

// 仅展示公开契约中的事件名。历史数据中未知的 event_type 不向管理列表透传。
func validQueueWebhookEvent(event string) bool {
	kind, name, ok := strings.Cut(event, ".")
	return ok && ((kind == "send" && isSendAuditEvent(name)) || (kind == "delivery" && validDeliveryEventStatus(name)))
}

func (a *App) handleAdminDeliveryQueue(w http.ResponseWriter, r *http.Request) {
	params := r.URL.Query()
	queueID := strings.TrimSpace(params.Get("queueId"))
	limit := 50
	if raw := strings.TrimSpace(params.Get("limit")); raw != "" {
		if n, err := strconv.Atoi(raw); err == nil && n > 0 && n <= 100 {
			limit = n
		} else {
			badRequest(w, errors.New("invalid limit"))
			return
		}
	}
	page := 1
	if raw := strings.TrimSpace(params.Get("page")); raw != "" {
		if n, err := strconv.Atoi(raw); err == nil && n > 0 {
			page = n
		} else {
			badRequest(w, errors.New("invalid page"))
			return
		}
	}
	typeFilter := strings.TrimSpace(params.Get("queueType"))
	if typeFilter == "" {
		typeFilter = "all"
	}
	statusFilter := strings.TrimSpace(params.Get("status"))
	if statusFilter == "" {
		statusFilter = "all"
	}
	sourceFilter := strings.TrimSpace(params.Get("source"))
	webhookEvent := strings.TrimSpace(params.Get("webhookEvent"))
	if webhookEvent != "" {
		if !validQueueWebhookEvent(webhookEvent) || (typeFilter != "all" && typeFilter != "webhook") || sourceFilter != "" {
			badRequest(w, errors.New("invalid webhookEvent filter"))
			return
		}
		typeFilter = "webhook"
	}
	retryFilter := strings.TrimSpace(params.Get("retryState"))
	switch retryFilter {
	case "", "all", "scheduled", "terminal":
	default:
		badRequest(w, errors.New("invalid retryState filter"))
		return
	}
	deliveryState := strings.TrimSpace(params.Get("deliveryState"))
	switch deliveryState {
	case "", "all", "ready", "backoff", "in_flight", "recovery_pending":
	default:
		badRequest(w, errors.New("invalid deliveryState filter"))
		return
	}
	minAge, err := deliveryReadyAge(params.Get("minReadySeconds"))
	if err != nil {
		badRequest(w, err)
		return
	}
	if minAge >= 0 && (deliveryState == "" || deliveryState == "all") {
		deliveryState = "ready"
	}
	rejectionFilter := strings.TrimSpace(params.Get("hasSmtpRejections"))
	if rejectionFilter != "" && rejectionFilter != "true" && rejectionFilter != "false" {
		badRequest(w, errors.New("invalid hasSmtpRejections filter"))
		return
	}
	inFlightFilter := strings.TrimSpace(params.Get("inFlight"))
	if inFlightFilter != "" && inFlightFilter != "true" && inFlightFilter != "false" {
		badRequest(w, errors.New("invalid inFlight filter"))
		return
	}
	timeClause, timeArgs, err := deliveryTimeFilter(params)
	if err != nil {
		badRequest(w, err)
		return
	}
	attemptClause, attemptArgs, err := deliveryAttemptFilter(params, "attempt_count")
	if err != nil {
		badRequest(w, err)
		return
	}
	validTypes := map[string]bool{"all": true, "send": true, "webhook": true, "telegram": true}
	validStatuses := map[string]bool{"all": true, "pending": true, "failed": true, "delivered": true, "canceled": true}
	validSources := map[string]bool{
		sendSourceWebmail: true, sendSourceSubmission: true, sendSourceOpenAPI: true,
		sendSourceRuleForward: true, sendSourceForwardVerification: true, sendSourceVacation: true,
	}
	if !validTypes[typeFilter] || !validStatuses[statusFilter] || (sourceFilter != "" && !validSources[sourceFilter]) || (sourceFilter != "" && typeFilter != "all" && typeFilter != "send") {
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
	if sourceFilter != "" {
		sources = sources[:1]
	}
	// 每个来源单独截断，混合列表的合法页数按来源数叠加。
	if page-1 > deliveryQueueMaxScan*len(sources)/limit {
		badRequest(w, errors.New("page out of range"))
		return
	}
	offset := (page - 1) * limit
	countParts := make([]string, 0, len(sources))
	need := min(page*limit, deliveryQueueMaxScan)
	branches := make([]string, 0, len(sources))
	counts := make([]int, len(sources))
	countArgs := make([]any, 0, 2*len(sources))
	listArgs := make([]any, 0, 3*len(sources)+2)
	// 混合列表翻页时只合并索引键，跳过的行无需读取错误、租约和报文大小。
	keysOnly := queueID == "" && len(sources) > 1 && offset > 0
	countDest := make([]any, len(sources))
	now := a.now().UTC()
	nowText := queueTimestamp(now)
	for i, source := range sources {
		// 领取时已递增尝试数，最后一次仍持有租约时不能提前报告失败。
		// 列表投影、状态过滤和操作资格共用同一个时间点。
		var whereArgs []any
		if source.name != "send" {
			if !keysOnly {
				listArgs = append(listArgs, nowText)
			}
			if statusFilter == "failed" || statusFilter == "pending" {
				whereArgs = append(whereArgs, nowText)
			}
		} else if sourceFilter != "" {
			source.where += " AND " + deliveryQueueSourceSQL + "=?"
			whereArgs = append(whereArgs, sourceFilter)
		}
		if webhookEvent != "" {
			source.where += " AND event_type=?"
			whereArgs = append(whereArgs, webhookEvent)
		}
		if rejectionFilter == "true" {
			if source.name != "send" {
				source.where += " AND 0=1"
			} else if queueID != "" {
				source.where += " AND EXISTS (SELECT 1 " + queueSMTPRejections + ")"
			} else {
				// 拒收稀少时从回执索引取候选键，避免对整个发送历史逐行查找。
				source.where += " AND id IN (SELECT queue_id FROM delivery_events WHERE " + smtpRejectionWhere + ")"
			}
		} else if rejectionFilter == "false" && source.name == "send" {
			source.where += " AND NOT EXISTS (SELECT 1 " + queueSMTPRejections + ")"
		}
		if deliveryState != "" && deliveryState != "all" {
			clause, args := deliveryQueueStateWhere(source.name, deliveryState, now, minAge)
			source.where += " AND " + a.sendQueueOutcomeSQL(clause)
			whereArgs = append(whereArgs, args...)
		}
		if inFlightFilter != "" {
			// 与返回的 InFlight 一致。显式排除 NULL，取反时才能保留无租约的行。
			active := deliveryQueueActiveLeaseWhere(source.name)
			if inFlightFilter == "false" {
				active = "NOT (" + active + ")"
			}
			source.where += " AND " + active
			whereArgs = append(whereArgs, nowText)
		}
		// 计数、取分页键和按 ID 查找共用过滤条件，不能在分页后才去掉不匹配的行。
		if retryFilter == "scheduled" || retryFilter == "terminal" {
			if source.name == "send" {
				// 与 sendQueueRetryState 同一截止点，等于上限时仍然属于 scheduled。
				// 比较前去掉 UTC 尾缀，兼容整秒写入的旧记录。
				horizon := now.Add(sendQueueTerminalAttemptHorizon)
				if retryFilter == "terminal" {
					source.where += " AND " + sendQueueStatusWhere("failed") + " AND " + a.sendQueueOutcomeSQL(deliveryQueueTerminalSend)
				} else {
					source.where += " AND " + a.sendQueueOutcomeSQL(deliveryQueueScheduledSend)
					whereArgs = append(whereArgs, queueTimestamp(horizon.Truncate(time.Second).Add(time.Second)))
				}
				whereArgs = append(whereArgs, strings.TrimSuffix(queueTimestamp(horizon), "Z"))
			} else {
				// 通知领取即计次。最后一次投递在租约释放或过期之前仍在进行中。
				if retryFilter == "terminal" {
					source.where += " AND " + outboxStatusWhere("failed")
				} else {
					source.where += " AND " + outboxScheduledWhere
				}
				whereArgs = append(whereArgs, nowText)
			}
		}
		source.where += timeClause
		whereArgs = append(whereArgs, timeArgs...)
		source.where += attemptClause
		whereArgs = append(whereArgs, attemptArgs...)
		listArgs = append(listArgs, whereArgs...)
		// ID 在每个来源内唯一。最多三行，一次读完再分页，计数和明细来自同一快照。
		if queueID != "" {
			branches = append(branches, a.deliveryQueueSelect(source.name)+" WHERE ("+source.where+") AND id=?")
			listArgs = append(listArgs, queueID)
			continue
		}
		// 多取一个计数即可区分恰好满页和被截断，避免对历史记录重复做全表计数。
		countParts = append(countParts, "(SELECT COUNT(*) FROM (SELECT 1 FROM "+deliveryQueueTable(source.name)+" WHERE "+source.where+" LIMIT ?) AS counted)")
		countArgs = append(countArgs, whereArgs...)
		countArgs = append(countArgs, deliveryQueueMaxScan+1)
		countDest[i] = &counts[i]
		selectSQL := a.deliveryQueueSelect(source.name)
		if keysOnly {
			selectSQL = "SELECT id,updated_at,'" + source.name + "' AS queue_type FROM " + deliveryQueueTable(source.name)
		}
		selectSQL += " WHERE " + source.where + " ORDER BY updated_at DESC,id DESC LIMIT ?"
		if len(sources) == 1 {
			// 单来源直接沿索引跳过前页。跨越扫描上限的最后一页只取剩余行。
			branches = append(branches, selectSQL+" OFFSET ?")
			listArgs = append(listArgs, need-offset, offset)
		} else {
			branches = append(branches, "SELECT * FROM ("+selectSQL+") AS page_rows")
			listArgs = append(listArgs, need)
		}
	}
	// 统计和分页之间 worker 可能投递、取消或领取任务。两次查询共享快照，
	// 避免 totalCount、hasMore 与本页互相矛盾。按 ID 查找仍只执行一条查询。
	var db dbRowsQueryer = a.db
	var tx *sql.Tx
	if queueID == "" {
		var opts *sql.TxOptions
		if a.config().DBDriver != databaseDriverSQLite {
			opts = &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true}
		}
		tx, err = a.db.BeginTx(r.Context(), opts)
		if err != nil {
			respondError(w, http.StatusInternalServerError, "failed to load delivery queue")
			return
		}
		defer tx.Rollback()
		db = tx
		countSQL := "SELECT " + strings.Join(countParts, ",")
		if err := tx.QueryRowContext(r.Context(), countSQL, countArgs...).Scan(countDest...); err != nil {
			respondError(w, http.StatusInternalServerError, "failed to count delivery queue")
			return
		}
	}
	total, truncated := 0, false
	for _, count := range counts {
		total += min(count, deliveryQueueMaxScan)
		truncated = truncated || count > deliveryQueueMaxScan
	}
	respondPage := func(items []AdminDeliveryQueueItem) {
		// 在写 HTTP 响应前归还 SQLite 连接。
		if tx != nil {
			if err := tx.Commit(); err != nil {
				respondError(w, http.StatusInternalServerError, "failed to load delivery queue")
				return
			}
		}
		respondJSON(w, http.StatusOK, map[string]any{"items": items, "page": page, "limit": limit, "totalCount": total, "hasMore": offset+len(items) < total, "truncated": truncated})
	}
	// 按 ID 查询跳过了计数，其他查询可直接从有界计数判定空页。
	if queueID == "" && offset >= total {
		respondPage([]AdminDeliveryQueueItem{})
		return
	}
	const order = " ORDER BY updated_at DESC,id DESC,queue_type"
	query := strings.Join(branches, " UNION ALL ")
	if len(sources) > 1 {
		query += order
		if queueID == "" {
			query += " LIMIT ? OFFSET ?"
			listArgs = append(listArgs, limit, offset)
		}
	}
	if keysOnly {
		details := make([]string, 0, len(sources))
		for _, source := range sources {
			// 不同来源可以有同名任务，回表必须同时匹配类型和 ID。
			details = append(details, a.deliveryQueueSelect(source.name)+" WHERE id IN (SELECT id FROM page_keys WHERE queue_type='"+source.name+"')")
			if source.name != "send" {
				listArgs = append(listArgs, nowText)
			}
		}
		query = "WITH page_keys AS (" + query + ") " + strings.Join(details, " UNION ALL ") + order
	}
	rows, err := db.QueryContext(r.Context(), query, listArgs...)
	if err != nil {
		respondError(w, http.StatusInternalServerError, "failed to list delivery queue")
		return
	}
	defer rows.Close()
	items := make([]AdminDeliveryQueueItem, 0, limit)
	for rows.Next() {
		var item AdminDeliveryQueueItem
		var payloadAvailable int
		var rawStatus string
		var leaseUntil sql.NullString
		if err := rows.Scan(&item.ID, &item.QueueType, &item.Source, &item.Status, &item.AttemptCount, &item.MaxAttempts, &item.NextAttemptAt, &item.LastError, &item.CreatedAt, &item.UpdatedAt, &item.DeliveredAt, &payloadAvailable, &rawStatus, &leaseUntil, &item.SMTPRejectionCount, &item.WebhookEvent); err != nil {
			respondError(w, http.StatusInternalServerError, "failed to scan delivery queue")
			return
		}
		if !validQueueWebhookEvent(item.WebhookEvent) {
			item.WebhookEvent = ""
		}
		item.PayloadAvailable = payloadAvailable != 0
		leaseFree := leaseUntil.String <= nowText
		undelivered := item.Status != "delivered"
		item.InFlight = undelivered && item.Status != "canceled" && !leaseFree
		var nextAttempt time.Time
		if item.QueueType == "send" {
			raw := strings.ToLower(strings.TrimSpace(rawStatus))
			item.Cancelable = undelivered && leaseFree && (raw == "queued" || raw == "failed")
			if item.Status == "failed" {
				nextAttempt = parseTime(item.NextAttemptAt)
				item.RetryState = sendQueueRetryState(sendQueueStatusFailed, item.AttemptCount, item.MaxAttempts, nextAttempt, now)
				if sendQueueFailureOutcomeUnknown(item.LastError) {
					item.RetryState = "terminal"
				}
				if item.RetryState == "terminal" {
					nextAttempt = time.Time{}
					if item.NextAttemptAt == sendQueueNoAutoRetryAt {
						item.NextAttemptAt = ""
					}
				}
				item.RetryBlockedReason = sendRetryBlockedReason(item.LastError, item.PayloadAvailable, item.InFlight)
				item.Retryable = item.RetryBlockedReason == ""
			} else if item.Status == "pending" && raw == sendQueueStatusQueued {
				nextAttempt = parseTime(item.NextAttemptAt)
			}
		} else {
			item.Cancelable = undelivered && leaseFree
			item.Retryable = item.Status == "failed" && leaseFree
			if item.Status == "failed" {
				item.RetryState = "terminal"
			} else if item.Status == "pending" && !item.InFlight {
				nextAttempt = parseTime(item.NextAttemptAt)
				if item.AttemptCount > 0 {
					item.RetryState = "scheduled"
				}
			}
		}
		if item.InFlight {
			item.DeliveryState = "in_flight"
			item.LeaseRemainingSeconds = queueWaitSeconds(parseTime(leaseUntil.String), now)
		} else if rawStatus == sendQueueStatusSending && undelivered {
			// 旧记录没有租约时间，worker 会等待完整的过期窗口再尝试恢复。
			if leaseUntil.Valid || item.UpdatedAt <= queueTimestamp(now.Add(-sendQueueStaleAfter)) {
				item.DeliveryState = "recovery_pending"
			}
		} else if item.RetryState == "scheduled" || (item.Status == "pending" && (item.QueueType != "send" || rawStatus == sendQueueStatusQueued)) {
			if strings.TrimSuffix(item.NextAttemptAt, "Z") > strings.TrimSuffix(nowText, "Z") {
				item.DeliveryState = "backoff"
				item.NextAttemptInSeconds = queueWaitSeconds(nextAttempt, now)
			} else {
				item.DeliveryState = "ready"
				if !nextAttempt.IsZero() {
					item.ReadyForSeconds = int64(now.Sub(nextAttempt) / time.Second)
				}
			}
		}
		// 重试守卫依赖原始错误，展示用的脱敏和截断可能丢掉末尾的结果未知标记。
		item.LastError = sanitizeAdminQueueError(item.LastError)
		items = append(items, item)
	}
	if err := rows.Err(); err != nil {
		respondError(w, http.StatusInternalServerError, "failed to list delivery queue")
		return
	}
	if queueID != "" {
		total = len(items)
		items = items[min(offset, total):min(offset+limit, total)]
	}
	respondPage(items)
}

// 倒计时与 Retry-After 共用向上取整规则，避免客户端提前重试。
func queueWaitSeconds(until, now time.Time) int64 {
	wait := until.Sub(now)
	if wait <= 0 {
		return 0
	}
	return int64((wait-1)/time.Second) + 1
}

func sanitizeAdminQueueError(value string) string {
	value = adminQueueURLPattern.ReplaceAllString(value, "[url redacted]")
	value = adminQueueTokenPattern.ReplaceAllString(value, "[token redacted]")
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

// 与 strings.TrimSpace 一样拒绝只含 Unicode 空白的报文。由数据库检查，
// 避免管理员重试时把整封 MIME 读入 Go 堆。
const queuePayloadSpace = "\t\n\v\f\r \u0085\u00a0\u1680\u2000\u2001\u2002\u2003\u2004\u2005\u2006\u2007\u2008\u2009\u200a\u2028\u2029\u202f\u205f\u3000"

func (a *App) sendRetryPayloadSQL() (string, string) {
	if a.config().DBDriver == databaseDriverMySQL {
		return "mime_base64 REGEXP ?", "[^" + queuePayloadSpace + "]"
	}
	return "LTRIM(mime_base64,?)<>''", queuePayloadSpace
}

func sendRetryBlockedReason(lastError string, available, inFlight bool) string {
	switch {
	case sendQueueFailureOutcomeUnknown(lastError):
		return "outcome_unknown"
	case !available:
		return "payload_missing"
	case inFlight:
		return "in_flight"
	default:
		return ""
	}
}

// 仅在条件写入未命中时读取当前状态。保留客户端翻译所用的 error 文本，
// reason 用于区分刷新、等待租约和不可重试的情况，不据此再次写入。
func (a *App) adminDeliveryQueueConflict(w http.ResponseWriter, r *http.Request, queueType, id string, retry bool, now time.Time) {
	fields := "CASE WHEN attempt_count>=10 THEN 'failed' ELSE 'pending' END, '', 1"
	var args []any
	if queueType == "send" {
		fields = "status, '', 1"
		if retry {
			payload, space := a.sendRetryPayloadSQL()
			fields = "status, COALESCE(last_error,''), CASE WHEN " + payload + " THEN 1 ELSE 0 END"
			args = append(args, space)
		}
	}
	var status, lastError, lease string
	var available int
	var delivered sql.NullString
	err := a.db.QueryRowContext(r.Context(), "SELECT "+fields+", delivered_at, COALESCE(lease_until,'') FROM "+deliveryQueueTable(queueType)+" WHERE id=?", append(args, id)...).Scan(&status, &lastError, &available, &delivered, &lease)
	reason := "state_changed"
	active := lease > queueTimestamp(now)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		reason = "not_found"
	case err != nil:
		respondError(w, http.StatusInternalServerError, "failed to load delivery queue item")
		return
	case delivered.Valid || status == sendQueueStatusDelivered:
		reason = "already_delivered"
	case status == sendQueueStatusCanceled:
		reason = "already_canceled"
	case queueType == "send" && retry && status == sendQueueStatusFailed:
		if blocked := sendRetryBlockedReason(lastError, available != 0, active); blocked != "" {
			reason = blocked
		}
	case active:
		reason = "in_flight"
	case retry && status != sendQueueStatusFailed:
		reason = "not_failed"
	}
	msg := "delivery queue item is no longer eligible"
	switch reason {
	case "outcome_unknown":
		msg = "delivery outcome unknown; refusing to resend"
	case "payload_missing":
		msg = "stored message payload is missing"
	case "in_flight":
		if wait := queueWaitSeconds(parseTime(lease), now); wait > 0 {
			w.Header().Set("Retry-After", strconv.FormatInt(wait, 10))
		}
	}
	respondJSON(w, http.StatusConflict, map[string]string{"error": msg, "reason": reason})
}

// 在释放写锁之前取得本次操作的信封并写入审计。worker 可以立即领取重试，
// 事务外再读会拿到下一次投递收窄后的收件人，甚至已被替换的任务。
func (a *App) mutateAdminSendQueue(ctx context.Context, id string, retry bool, query string, args ...any) error {
	tx, err := a.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	const columns = "user_id,mailbox_id,sent_message_id,source,mail_from,header_from,recipients_json"
	var row *sql.Row
	if a.config().DBDriver == databaseDriverMySQL {
		res, err := tx.ExecContext(ctx, query, args...)
		if err != nil {
			return err
		}
		if n, err := res.RowsAffected(); err != nil {
			return err
		} else if n == 0 {
			return sql.ErrNoRows
		}
		row = tx.QueryRowContext(ctx, "SELECT "+columns+" FROM send_queue WHERE id=?", id)
	} else {
		row = tx.QueryRowContext(ctx, query+" RETURNING "+columns, args...)
	}
	in := sendAuditInput{QueueID: id}
	var recipients string
	if err := row.Scan(&in.UserID, &in.MailboxID, &in.SentMessageID, &in.Source, &in.MailFrom, &in.HeaderFrom, &recipients); err != nil {
		return err
	}
	in.Recipients = jsonDecodeSlice(recipients)
	event, status := sendAuditCanceled, sendQueueStatusCanceled
	if retry {
		event, status = sendAuditRetry, sendQueueStatusQueued
	}
	if err := a.insertSendAuditTx(ctx, tx, event, status, in); err != nil {
		return err
	}
	return tx.Commit()
}

func (a *App) adminDeliveryQueueMutation(w http.ResponseWriter, r *http.Request, retry bool) {
	queueType := strings.TrimSpace(chi.URLParam(r, "queueType"))
	id := strings.TrimSpace(chi.URLParam(r, "id"))
	if id == "" || (queueType != "send" && queueType != "webhook" && queueType != "telegram") {
		badRequest(w, errors.New("invalid delivery queue item"))
		return
	}
	at := a.now().UTC()
	now := queueTimestamp(at)
	lease := "(lease_until IS NULL OR lease_until<=?)"
	var (
		res sql.Result
		err error
	)
	switch queueType {
	case "send":
		if retry {
			// 资格检查与重新入队必须原子执行，避免并发覆盖结果未知、已清理或正在投递的任务。
			payload, space := a.sendRetryPayloadSQL()
			err = a.mutateAdminSendQueue(r.Context(), id, retry, `UPDATE send_queue SET status='queued',attempt_count=0,next_attempt_at=?,last_error='',updated_at=?,delivered_at=NULL,lease_owner='',lease_token='',lease_until=NULL
 WHERE id=? AND status='failed' AND delivered_at IS NULL AND `+lease+`
 AND NOT `+a.sendQueueOutcomeSQL(sendQueueUnknownSQL)+`
 AND `+payload, now, now, id, now, space)
		} else {
			// 即使审计记录暂不可用，取消也不能清掉 SMTP 重放所依赖的结果未知或部分成功标记。
			err = a.mutateAdminSendQueue(r.Context(), id, retry, `UPDATE send_queue SET status='canceled',mime_base64='',
 last_error=CASE WHEN last_error LIKE '%delivery outcome unknown%' OR last_error LIKE '%send attempt interrupted after the last allowed attempt%'
 OR last_error LIKE 'recipients deferred: %' THEN last_error ELSE '' END,updated_at=?,lease_owner='',lease_token='',lease_until=NULL WHERE id=? AND status IN ('queued','failed') AND delivered_at IS NULL AND `+lease, now, id, now)
		}
	case "webhook", "telegram":
		table := deliveryQueueTable(queueType)
		if retry {
			res, err = a.db.ExecContext(r.Context(), `UPDATE `+table+` SET attempt_count=0,next_attempt_at=?,last_error='',updated_at=?,lease_owner='',lease_token='',lease_until=NULL WHERE id=? AND delivered_at IS NULL AND attempt_count>=10 AND `+lease, now, now, id, now)
		} else {
			res, err = a.db.ExecContext(r.Context(), `DELETE FROM `+table+` WHERE id=? AND delivered_at IS NULL AND `+lease, id, now)
		}
		if err == nil {
			var n int64
			n, err = res.RowsAffected()
			if err == nil && n == 0 {
				err = sql.ErrNoRows
			}
		}
	}
	if errors.Is(err, sql.ErrNoRows) {
		a.adminDeliveryQueueConflict(w, r, queueType, id, retry, at)
		return
	}
	if err != nil {
		respondError(w, http.StatusInternalServerError, "failed to update delivery queue item")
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

// 已尝试但未耗尽预算的通知才可能在等待重试。租约到期时间在请求时判断。
const outboxScheduledCandidates = "delivered_at IS NULL AND attempt_count>0 AND attempt_count<10"
const outboxScheduledWhere = outboxScheduledCandidates + " AND (lease_until IS NULL OR lease_until<=?)"
const outboxAttemptsExhaustedSQL = "attempt_count>=10"

// 最后一次尝试在租约过期前仍属待处理。部分索引只保留可能匹配的行，
// 查询时再以请求时间排除过期租约。
const outboxPendingCandidates = "delivered_at IS NULL AND (attempt_count<10 OR lease_until IS NOT NULL)"
const outboxTerminalSQL = "(" + outboxAttemptsExhaustedSQL + " AND (lease_until IS NULL OR lease_until<=?))"

func (a *App) deliveryQueueSelect(name string) string {
	switch name {
	case "webhook", "telegram":
		event := "''"
		if name == "webhook" {
			event = "event_type"
		}
		return `SELECT id,'` + name + `' AS queue_type, '' AS source,
			CASE WHEN delivered_at IS NOT NULL THEN 'delivered' WHEN ` + outboxTerminalSQL + ` THEN 'failed' ELSE 'pending' END AS queue_status,
			attempt_count,10 AS max_attempts,next_attempt_at,last_error,created_at,updated_at,COALESCE(delivered_at,'') AS delivered_at,
			0 AS payload_available,
			'' AS raw_status,COALESCE(lease_until,'') AS lease_until,0 AS smtp_rejections,` + event + ` AS webhook_event
			FROM ` + deliveryQueueTable(name)
	default:
		// send 的视图状态会把 status='sending' 归成 pending；取消只允许
		// queued/failed，所以必须把原始 status 和 lease 一起带出来，
		// 否则正在投递的行会渲染一个点了必然 409 的「取消」。
		// 内置 SQLite 可从记录头取得字节数，按字符计数则要读取所有附件页。
		length := "LENGTH"
		if a.config().DBDriver == databaseDriverSQLite {
			length = "OCTET_LENGTH"
		}
		return `SELECT id,'send' AS queue_type,source,
			CASE WHEN delivered_at IS NOT NULL OR status='delivered' THEN 'delivered' WHEN status='canceled' THEN 'canceled' WHEN status='failed' THEN 'failed' ELSE 'pending' END AS queue_status,
			attempt_count,max_attempts,next_attempt_at,last_error,created_at,updated_at,COALESCE(delivered_at,'') AS delivered_at,
			CASE WHEN ` + length + `(mime_base64)>0 THEN 1 ELSE 0 END AS payload_available,
			COALESCE(status,'') AS raw_status,lease_until,
			(SELECT COUNT(*) ` + queueSMTPRejections + `) AS smtp_rejections,'' AS webhook_event
			FROM send_queue`
	}
}

func deliveryQueueActiveLeaseWhere(name string) string {
	active := "delivered_at IS NULL AND lease_until IS NOT NULL AND lease_until>?"
	if name == "send" {
		active += " AND COALESCE(status,'') NOT IN ('delivered','canceled')"
	}
	return active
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
		return "delivered_at IS NULL AND " + outboxTerminalSQL
	case "pending":
		return outboxPendingCandidates + " AND NOT " + outboxTerminalSQL
	case "canceled":
		return "0=1"
	default:
		return "1=1"
	}
}
