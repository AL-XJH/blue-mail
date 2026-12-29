package app

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
)

const deliveryWebhookMaxAge = 5 * time.Minute

type deliveryWebhookEvent struct {
	ID           string `json:"id"`
	Provider     string `json:"provider"`
	QueueID      string `json:"queueId"`
	MessageID    string `json:"messageId"`
	RFCMessageID string `json:"rfcMessageId"`
	Recipient    string `json:"recipient"`
	Status       string `json:"status"`
	Reason       string `json:"reason"`
	OccurredAt   string `json:"occurredAt"`
}

func (a *App) handleOpenAPIDeliveryWebhook(w http.ResponseWriter, r *http.Request) {
	secret := strings.TrimSpace(a.config().DeliveryWebhookSecret)
	if secret == "" {
		respondError(w, http.StatusServiceUnavailable, "delivery webhook is not configured")
		return
	}
	timestamp := strings.TrimSpace(r.Header.Get("X-BlueMail-Timestamp"))
	signature := strings.TrimPrefix(strings.TrimSpace(r.Header.Get("X-BlueMail-Signature")), "sha256=")
	unix, err := strconv.ParseInt(timestamp, 10, 64)
	if err != nil || signature == "" {
		respondError(w, http.StatusUnauthorized, "invalid webhook signature")
		return
	}
	signedAt := time.Unix(unix, 0)
	if delta := a.now().UTC().Sub(signedAt); delta < -deliveryWebhookMaxAge || delta > deliveryWebhookMaxAge {
		respondError(w, http.StatusUnauthorized, "webhook timestamp is outside the allowed window")
		return
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 1<<20))
	if err != nil {
		badRequest(w, errors.New("invalid webhook body"))
		return
	}
	mac := hmac.New(sha256.New, []byte(secret))
	_, _ = mac.Write([]byte(timestamp + "."))
	_, _ = mac.Write(body)
	expected, err := hex.DecodeString(signature)
	if err != nil || !hmac.Equal(mac.Sum(nil), expected) {
		respondError(w, http.StatusUnauthorized, "invalid webhook signature")
		return
	}
	var payload struct {
		Events []deliveryWebhookEvent `json:"events"`
	}
	// 第三方（邮局/中继）的回执里常带自家扩展字段，DisallowUnknownFields 会让
	// 整批 100 条有效回执因为一个陌生键一起 400。这里只求解析出认识的字段。
	if err := json.Unmarshal(body, &payload); err != nil || len(payload.Events) == 0 || len(payload.Events) > 100 {
		badRequest(w, errors.New("events must contain between 1 and 100 items"))
		return
	}
	accepted, skipped := 0, 0
	tx, err := a.db.BeginTx(r.Context(), nil)
	if err != nil {
		respondError(w, http.StatusInternalServerError, "failed to start delivery event transaction")
		return
	}
	defer tx.Rollback()
	queues, err := deliveryQueuesByID(r.Context(), tx, payload.Events)
	if err != nil {
		respondError(w, http.StatusInternalServerError, "failed to load delivery queues")
		return
	}
	for index, event := range payload.Events {
		inserted, err := a.storeDeliveryEvent(r, tx, event, queues)
		if err != nil {
			if errors.Is(err, errDeliveryEventInvalid) {
				// 格式错误是调用方 bug：回 400 让它改，别悄悄丢回执。
				badRequest(w, fmt.Errorf("event %d: %w", index+1, err))
				return
			}
			if errors.Is(err, errDeliveryEventSkipped) {
				a.log.Warn("skipped delivery event", "provider", event.Provider, "event", event.ID, "reason", err)
				skipped++
				continue
			}
			respondError(w, http.StatusInternalServerError, "failed to store delivery event")
			return
		}
		if inserted {
			accepted++
		}
	}
	if err := tx.Commit(); err != nil {
		respondError(w, http.StatusInternalServerError, "failed to store delivery events")
		return
	}
	respondJSON(w, http.StatusOK, map[string]any{"ok": true, "accepted": accepted, "skipped": skipped, "duplicates": len(payload.Events) - accepted - skipped})
}

// errDeliveryEventSkipped 表示这条回执「格式对，但对不上本机的发送记录」。
// 一批回执里有一条过期的（send_queue 已清理）不能把其余 99 条有效回执一起回滚。
var errDeliveryEventSkipped = errors.New("delivery event skipped")

// errDeliveryEventInvalid 表示这条回执本身格式不对（缺必填键、状态值不认识、
// 时间解析不了）。与 skipped 分开：调用方写错了要回 400，而不是 200 假装收下。
var errDeliveryEventInvalid = errors.New("invalid delivery event")

type deliveryQueue struct {
	id, sentID, rfcID, recipientsJSON, mailboxID string
}

const deliveryQueueSelect = "SELECT id,sent_message_id,message_id,recipients_json,mailbox_id FROM send_queue WHERE "

// The signed request is limited to 100 events. An explicit queue ID must
// match exactly, even when another identifier is supplied, so missing IDs
// never need a second lookup by a potentially non-unique Message-ID.
func deliveryQueuesByID(ctx context.Context, tx *sql.Tx, events []deliveryWebhookEvent) (map[string]deliveryQueue, error) {
	var args []any
	for _, event := range events {
		if id := strings.TrimSpace(event.QueueID); id != "" {
			args = append(args, id)
		}
	}
	if len(args) == 0 {
		return nil, nil
	}
	rows, err := tx.QueryContext(ctx, deliveryQueueSelect+"id IN (?"+strings.Repeat(",?", len(args)-1)+")", args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	queues := make(map[string]deliveryQueue, len(args))
	for rows.Next() {
		var q deliveryQueue
		if err := rows.Scan(&q.id, &q.sentID, &q.rfcID, &q.recipientsJSON, &q.mailboxID); err != nil {
			return nil, err
		}
		queues[q.id] = q
	}
	return queues, rows.Err()
}

func (a *App) storeDeliveryEvent(r *http.Request, tx *sql.Tx, event deliveryWebhookEvent, queues map[string]deliveryQueue) (bool, error) {
	event.ID = strings.TrimSpace(event.ID)
	event.Provider = strings.ToLower(strings.TrimSpace(event.Provider))
	event.QueueID = strings.TrimSpace(event.QueueID)
	event.MessageID = strings.TrimSpace(event.MessageID)
	event.RFCMessageID = strings.TrimSpace(event.RFCMessageID)
	// Match the envelope's case-insensitive deduplication key. Local mailbox
	// normalization would collapse distinct addresses such as O'Brien and OBrien.
	recipientKey := strings.ToLower(strings.TrimSpace(event.Recipient))
	if strings.ContainsAny(event.Recipient, "\r\n") || !validRecipientAddress(recipientKey) {
		return false, fmt.Errorf("%w: invalid recipient", errDeliveryEventInvalid)
	}
	event.Status = strings.ToLower(strings.TrimSpace(event.Status))
	if event.ID == "" || len(event.ID) > 200 || event.Provider == "" || len(event.Provider) > 80 || len(event.Reason) > 2000 || !validDeliveryEventStatus(event.Status) {
		return false, fmt.Errorf("%w: missing or out-of-range required fields", errDeliveryEventInvalid)
	}
	if event.QueueID == "" && event.MessageID == "" && event.RFCMessageID == "" {
		return false, fmt.Errorf("%w: queueId, messageId, or rfcMessageId is required", errDeliveryEventInvalid)
	}
	occurredAt, err := time.Parse(time.RFC3339Nano, event.OccurredAt)
	// queueTimestamp stores UTC and reserves the zero instant for missing data.
	occurredAt = occurredAt.UTC()
	if err != nil || occurredAt.IsZero() || occurredAt.Year() < 0 || occurredAt.Year() > 9999 {
		return false, fmt.Errorf("%w: occurredAt must be an RFC3339 timestamp representable in UTC", errDeliveryEventInvalid)
	}
	q, found := queues[event.QueueID]
	if event.QueueID == "" {
		// Without a primary key, retain the indexed newest-row lookup and
		// verify all supplied identifiers against that same row below.
		field, value := "sent_message_id", event.MessageID
		if value == "" {
			field, value = "message_id", event.RFCMessageID
		}
		err := tx.QueryRowContext(r.Context(), deliveryQueueSelect+field+"=? ORDER BY created_at DESC,id DESC LIMIT 1", value).Scan(&q.id, &q.sentID, &q.rfcID, &q.recipientsJSON, &q.mailboxID)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return false, err
		}
		found = err == nil
	}
	if !found {
		return false, fmt.Errorf("%w: send item not found", errDeliveryEventSkipped)
	}
	if (event.MessageID != "" && event.MessageID != q.sentID) || (event.RFCMessageID != "" && event.RFCMessageID != q.rfcID) {
		return false, fmt.Errorf("%w: delivery event identifiers do not refer to the same send item", errDeliveryEventSkipped)
	}
	foundRecipient := false
	for _, recipient := range jsonDecodeSlice(q.recipientsJSON) {
		if strings.ToLower(recipient) == recipientKey {
			// Use the queued spelling for storage and outbound status notifications.
			event.Recipient = recipient
			foundRecipient = true
			break
		}
	}
	if !foundRecipient {
		return false, fmt.Errorf("%w: delivery event recipient does not belong to the send item", errDeliveryEventSkipped)
	}
	id := newID("dev")
	createdAt := a.now().UTC()
	reason := strings.TrimSpace(event.Reason)
	query := insertIgnoreSQL(a.config().DBDriver, `INSERT INTO delivery_events(id,external_id,provider,queue_id,sent_message_id,rfc_message_id,recipient,status,reason,occurred_at,created_at)
		VALUES(?,?,?,?,?,?,?,?,?,?,?)`, `(provider,external_id)`)
	res, err := tx.ExecContext(r.Context(), query, id, event.ID, event.Provider, q.id, q.sentID, q.rfcID, event.Recipient, event.Status, reason, queueTimestamp(occurredAt.UTC()), queueTimestamp(createdAt))
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, err
	}
	if n > 0 {
		item := DeliveryEvent{ID: id, ExternalID: event.ID, Provider: event.Provider, QueueID: q.id, MessageID: q.sentID, RFCMessageID: q.rfcID, Recipient: event.Recipient, Status: event.Status, Reason: reason, OccurredAt: occurredAt.UTC(), CreatedAt: createdAt}
		// Both fields can contain colons, and together can exceed the outbox's
		// 255-character key. Preserve the same tuple as the receipt constraint.
		eventKey := "delivery-pair:" + hashToken(jsonEncode([2]string{event.Provider, event.ID}))
		if err := a.enqueueStatusWebhook(r.Context(), tx, eventKey, "delivery."+event.Status, q.mailboxID, item); err != nil {
			// 状态 webhook 是旁路通知：它写不进去不能让整批投递回执回滚，
			// 否则 provider 重试同一批、同一条事件永远卡住所有回执。
			a.log.Warn("failed to enqueue status webhook for delivery event", "event", event.ID, "error", err)
		}
	}
	return n > 0, nil
}

func validDeliveryEventStatus(status string) bool {
	switch status {
	case "delivered", "bounced", "complained", "rejected", "deferred":
		return true
	default:
		return false
	}
}

func (a *App) handleOpenAPIListSends(w http.ResponseWriter, r *http.Request) {
	user := currentUser(r)
	limit := parseOpenAPILimit(r, 30, 100)
	where := "mb.user_id=?"
	args := []any{user.ID}
	if mailboxID := strings.TrimSpace(r.URL.Query().Get("mailboxId")); mailboxID != "" {
		where += " AND sq.mailbox_id=?"
		args = append(args, mailboxID)
	}
	if status := strings.TrimSpace(r.URL.Query().Get("status")); status != "" {
		if !validSendQueueStatus(status) {
			badRequest(w, errors.New("invalid send queue status"))
			return
		}
		where += " AND sq.status=?"
		args = append(args, status)
	}
	// Match send_queue's fixed-width UTC timestamps even when the wire cursor
	// omits trailing zeros. Seek on both index columns for equal timestamps.
	cursorCreatedAt, cursorID, cursorOffset, err := parseSendCursorWithLayout(r.URL.Query().Get("cursor"), messageTimestampLayout)
	if err != nil {
		badRequest(w, err)
		return
	}
	if cursorCreatedAt != "" {
		where += " AND (sq.created_at,sq.id)<(?,?)"
		args = append(args, cursorCreatedAt, cursorID)
	}
	args = append(args, limit+1)
	limitClause := " LIMIT ?"
	if cursorOffset > 0 {
		// 旧客户端传数字 cursor 表示 offset；以前这个值被丢掉，永远返回第一页。
		limitClause += " OFFSET ?"
		args = append(args, cursorOffset)
	}
	rows, err := a.db.QueryContext(r.Context(), openAPIQueueSelect+`
		WHERE `+where+` ORDER BY sq.created_at DESC,sq.id DESC`+limitClause, args...)
	if err != nil {
		respondError(w, http.StatusInternalServerError, "failed to list sends")
		return
	}
	defer rows.Close()
	items := make([]openAPISendStatus, 0, limit)
	next := ""
	for rows.Next() {
		if len(items) == limit {
			last := items[limit-1]
			next = encodeSendQueueCursor(last.CreatedAt, last.QueueID)
			break
		}
		item, err := scanSendQueueEntry(rows)
		if err != nil {
			respondError(w, http.StatusInternalServerError, "failed to scan sends")
			return
		}
		status := openAPISendStatusFromQueue(item, sendQueueMailboxAddress(item))
		items = append(items, status)
	}
	if err := rows.Err(); err != nil {
		respondError(w, http.StatusInternalServerError, "failed to list sends")
		return
	}
	// Release the connection before fetching receipts for the visible page.
	if err := rows.Close(); err != nil {
		respondError(w, http.StatusInternalServerError, "failed to list sends")
		return
	}
	if err := a.applyDeliveryStatusBatch(r.Context(), items); err != nil {
		respondError(w, http.StatusInternalServerError, "failed to load delivery status")
		return
	}
	respondJSON(w, http.StatusOK, map[string]any{"items": items, "nextCursor": next})
}

// applyDeliveryStatusBatch 批量填充一页发送记录的收件人回执状态，避免逐行查询
// delivery_events。空 sent_message_id 是转发/验证类队列行的默认值，这类行
// 改按 queue_id 查询；两个标识都为空时才跳过，避免混入其它账号的回执。
func (a *App) applyDeliveryStatusBatch(ctx context.Context, statuses []openAPISendStatus) error {
	if len(statuses) == 0 {
		return nil
	}
	messageIDs := make([]string, 0, len(statuses))
	queueIDs := make([]string, 0, len(statuses))
	seenMessages := make(map[string]bool, len(statuses))
	seenQueues := make(map[string]bool, len(statuses))
	for i := range statuses {
		messageID := strings.TrimSpace(statuses[i].MessageID)
		if messageID != "" {
			if !seenMessages[messageID] {
				seenMessages[messageID] = true
				messageIDs = append(messageIDs, messageID)
			}
			continue
		}
		queueID := strings.TrimSpace(statuses[i].QueueID)
		if queueID != "" && !seenQueues[queueID] {
			seenQueues[queueID] = true
			queueIDs = append(queueIDs, queueID)
		}
	}
	if len(messageIDs) == 0 && len(queueIDs) == 0 {
		return nil
	}
	rows, err := a.latestSendReceiptRows(ctx, messageIDs, queueIDs)
	if err != nil {
		return err
	}
	defer rows.Close()
	type lookup struct{ messageID, queueID string }
	events := make(map[lookup][]openAPIRecipientStatus, len(messageIDs)+len(queueIDs))
	for rows.Next() {
		var lookupID, occurredAt string
		var byQueue int
		var item openAPIRecipientStatus
		if err := rows.Scan(&byQueue, &lookupID, &item.Recipient, &item.Status, &item.Reason, &item.Provider, &occurredAt, &item.queueID); err != nil {
			return err
		}
		key := lookup{messageID: lookupID}
		if byQueue == 1 {
			if !seenQueues[lookupID] {
				continue
			}
			key = lookup{queueID: lookupID}
		} else if !seenMessages[lookupID] {
			continue
		}
		item.OccurredAt = parseTime(occurredAt)
		events[key] = append(events[key], item)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	for i := range statuses {
		key := lookup{messageID: strings.TrimSpace(statuses[i].MessageID)}
		if key.messageID == "" {
			key.queueID = strings.TrimSpace(statuses[i].QueueID)
		}
		if items := events[key]; len(items) > 0 {
			applyDeliveryStatusEvents(&statuses[i], items)
		}
	}
	return nil
}

// latestSendReceiptRows only reads lookups for the visible page. Rank narrow
// rows first so older receipts do not carry reasons and provider data through
// the sort or across the DB connection. A receipt can win in both lookup types.
func (a *App) latestSendReceiptRows(ctx context.Context, messageIDs, queueIDs []string) (*sql.Rows, error) {
	branches := make([]string, 0, 2)
	args := make([]any, 0, len(messageIDs)+len(queueIDs))
	add := func(column string, ids []string, byQueue string) {
		if len(ids) == 0 {
			return
		}
		params := strings.TrimSuffix(strings.Repeat("?,", len(ids)), ",")
		branches = append(branches, `SELECT id,occurred_at,recipient,`+column+` AS lookup_id,`+byQueue+` AS by_queue
			FROM delivery_events WHERE `+column+` IN (`+params+`)`)
		for _, id := range ids {
			args = append(args, id)
		}
	}
	add("sent_message_id", messageIDs, "0")
	add("queue_id", queueIDs, "1")
	partition := "lookup_id,recipient"
	if a.config().DBDriver == databaseDriverMySQL {
		// Preserve Go's case-sensitive grouping under a case-insensitive collation.
		partition = "CAST(lookup_id AS BINARY),CAST(recipient AS BINARY)"
	}
	return a.db.QueryContext(ctx, `WITH candidates AS (`+strings.Join(branches, " UNION ALL ")+`),
		ranked AS (SELECT id,occurred_at,lookup_id,by_queue,
			ROW_NUMBER() OVER (PARTITION BY by_queue,`+partition+` ORDER BY occurred_at DESC,id DESC) AS rn
			FROM candidates)
		SELECT r.by_queue,r.lookup_id,d.recipient,d.status,d.reason,d.provider,r.occurred_at,d.queue_id
		FROM ranked r JOIN delivery_events d ON d.id=r.id WHERE r.rn=1
		ORDER BY r.occurred_at DESC,r.id DESC`, args...)
}

func applyDeliveryStatusEvents(status *openAPISendStatus, events []openAPIRecipientStatus) {
	status.RecipientStatuses = events
	// The queue lists only external recipients. Local successes cannot count
	// toward SMTP completion, but a terminal failure on either side wins.
	if status.Status == sendQueueStatusFailed && status.MaxAttempts > 0 && status.AttemptCount >= status.MaxAttempts {
		return
	}
	counts := map[string]int{}
	external := 0
	localDelivered := false
	for _, item := range events {
		if item.Status == "failed" {
			status.Status = sendQueueStatusFailed
			return
		}
		// Internal local deliveries have no SMTP queue. Webhook providers
		// choose their own name and can also be called "local".
		if item.Provider == "local" && item.queueID == "" {
			localDelivered = localDelivered || item.Status == "delivered"
			continue
		}
		counts[item.Status]++
		external++
	}
	if external == 0 {
		if status.QueueID == "" && localDelivered {
			status.Status = "delivered"
		}
		return
	}
	if external < len(status.Recipients) || len(counts) > 1 {
		status.Status = "partial"
		return
	}
	for _, value := range []string{"complained", "bounced", "rejected", "deferred", "delivered"} {
		if counts[value] > 0 {
			status.Status = value
			return
		}
	}
}

func (a *App) handleOpenAPISendEvents(w http.ResponseWriter, r *http.Request) {
	item, err := a.readOpenAPISendQueue(r, chi.URLParam(r, "id"))
	if err != nil {
		respondOpenAPISendQueueLookupError(w, err)
		return
	}
	audit, err := a.sendAuditEvents(r, item.ID)
	if err != nil {
		respondError(w, http.StatusInternalServerError, "failed to load send events")
		return
	}
	delivery, err := a.deliveryEvents(r, item.SentMessageID, item.ID)
	if err != nil {
		respondError(w, http.StatusInternalServerError, "failed to load delivery events")
		return
	}
	respondJSON(w, http.StatusOK, map[string]any{"auditEvents": audit, "deliveryEvents": delivery})
}

// A failed send may fail again, or be replaced in-place with a new payload.
// Compare the snapshot at the write, including the outcome checked for retry.
// Older databases may have variable-width UTC timestamps.
const openAPIQueueSnapshot = `id=? AND mailbox_id=? AND sent_message_id=? AND status=?
 AND updated_at IN (?,?) AND attempt_count=? AND last_error=?`

func openAPIQueueSnapshotArgs(item SendQueueEntry, userID string) []any {
	return []any{item.ID, item.MailboxID, item.SentMessageID, item.Status,
		queueTimestamp(item.UpdatedAt), item.UpdatedAt.UTC().Format(time.RFC3339Nano), item.AttemptCount, item.LastError, userID}
}

func (a *App) handleOpenAPIRetrySend(w http.ResponseWriter, r *http.Request) {
	item, err := a.resolveOpenAPISendQueue(r, chi.URLParam(r, "id"))
	if err != nil {
		respondOpenAPISendQueueLookupError(w, err)
		return
	}
	if item.Status != sendQueueStatusFailed {
		badRequest(w, errors.New("send item is not failed"))
		return
	}
	// 结果未知（正文已发完但没读到最终 250）时重试等于重复投递。
	if sendQueueFailureOutcomeUnknown(item.LastError) {
		respondError(w, http.StatusConflict, "delivery outcome unknown (server may have accepted); retrying could send a duplicate")
		return
	}
	if !item.PayloadAvailable {
		respondError(w, http.StatusConflict, "stored message payload was pruned; resend the message instead of retrying")
		return
	}
	now := queueTimestamp(a.now().UTC())
	args := append([]any{sendQueueStatusQueued, now, now}, openAPIQueueSnapshotArgs(item, currentUser(r).ID)...)
	res, err := a.db.ExecContext(r.Context(), `UPDATE send_queue SET status=?,attempt_count=0,next_attempt_at=?,last_error='',updated_at=?,delivered_at=NULL
 WHERE `+openAPIQueueSnapshot+` AND OCTET_LENGTH(mime_base64)>0
 AND EXISTS (SELECT 1 FROM mailboxes mb WHERE mb.id=send_queue.mailbox_id AND mb.user_id=? AND mb.status='active'
 AND EXISTS (SELECT 1 FROM domains d WHERE d.id=mb.domain_id AND d.status='active'))`, args...)
	if err != nil {
		respondError(w, http.StatusInternalServerError, "failed to retry send item")
		return
	}
	if affected, err := res.RowsAffected(); err != nil {
		respondError(w, http.StatusInternalServerError, "failed to confirm send item change")
		return
	} else if affected != 1 {
		respondError(w, http.StatusConflict, "send item status changed")
		return
	}
	a.recordSendAudit(r.Context(), sendAuditRetry, sendQueueStatusQueued, sendAuditInputFromEntry(item, currentUser(r).ID, ""))
	updated, ok := a.reloadSendQueueEntry(w, r, item.ID)
	if !ok {
		return
	}
	respondJSON(w, http.StatusOK, openAPISendStatusFromQueue(updated, sendQueueMailboxAddress(updated)))
}

func (a *App) handleOpenAPICancelSend(w http.ResponseWriter, r *http.Request) {
	item, err := a.resolveOpenAPISendQueue(r, chi.URLParam(r, "id"))
	if err != nil {
		respondOpenAPISendQueueLookupError(w, err)
		return
	}
	if item.Status != sendQueueStatusQueued && item.Status != sendQueueStatusFailed {
		badRequest(w, errors.New("send item cannot be canceled"))
		return
	}
	now := queueTimestamp(a.now().UTC())
	args := append([]any{sendQueueStatusCanceled, now}, openAPIQueueSnapshotArgs(item, currentUser(r).ID)...)
	res, err := a.db.ExecContext(r.Context(), `UPDATE send_queue SET status=?,mime_base64='',last_error='',updated_at=?,lease_owner='',lease_token='',lease_until=NULL
 WHERE `+openAPIQueueSnapshot+` AND EXISTS (SELECT 1 FROM mailboxes mb WHERE mb.id=send_queue.mailbox_id AND mb.user_id=?)`, args...)
	if err != nil {
		respondError(w, http.StatusInternalServerError, "failed to cancel send item")
		return
	}
	if affected, err := res.RowsAffected(); err != nil {
		respondError(w, http.StatusInternalServerError, "failed to confirm send item change")
		return
	} else if affected != 1 {
		respondError(w, http.StatusConflict, "send item status changed")
		return
	}
	a.recordSendAudit(r.Context(), sendAuditCanceled, sendQueueStatusCanceled, sendAuditInputFromEntry(item, currentUser(r).ID, ""))
	updated, ok := a.reloadSendQueueEntry(w, r, item.ID)
	if !ok {
		return
	}
	respondJSON(w, http.StatusOK, openAPISendStatusFromQueue(updated, sendQueueMailboxAddress(updated)))
}

// A worker can finish another attempt between lookup and mutation, even
// returning to failed with an uncertain outcome. Match the observed attempt
// and error, and check lease and payload in the write itself.
func (a *App) updateOpenAPISend(w http.ResponseWriter, r *http.Request, item SendQueueEntry, retry bool) bool {
	now := queueTimestamp(a.now())
	set := "status='canceled',mime_base64=''"
	// A canceled submission still needs its replay guard when the failure
	// audit is absent. The UPDATE matches last_error against this exact row.
	if !sendQueueFailureOutcomeUnknown(item.LastError) && !strings.HasPrefix(item.LastError, "recipients deferred: ") {
		set += ",last_error=''"
	}
	var args []any
	if retry {
		set = "status='queued',attempt_count=0,next_attempt_at=?,last_error='',delivered_at=NULL"
		args = append(args, now)
	}
	query := "UPDATE send_queue SET " + set + ",updated_at=?,lease_owner='',lease_token='',lease_until=NULL" +
		" WHERE id=? AND mailbox_id=? AND status=? AND attempt_count=? AND last_error=? AND (lease_until IS NULL OR lease_until<=?)"
	args = append(args, now, item.ID, item.MailboxID, item.Status, item.AttemptCount, item.LastError, now)
	if item.DeliveredAt == nil {
		query += " AND delivered_at IS NULL"
	} else {
		// Older rows can retain a timestamp even after a failure. Match the
		// original delivery instant in both stored UTC formats.
		query += " AND delivered_at IN (?,?)"
		args = append(args, queueTimestamp(*item.DeliveredAt), item.DeliveredAt.Format(time.RFC3339Nano))
	}
	if retry {
		payload, space := a.sendRetryPayloadSQL()
		query += " AND " + payload
		args = append(args, space)
	}
	query += " AND EXISTS (SELECT 1 FROM mailboxes mb WHERE mb.id=send_queue.mailbox_id AND mb.user_id=?"
	if retry {
		query += " AND mb.status='active' AND EXISTS (SELECT 1 FROM domains d WHERE d.id=mb.domain_id AND d.status='active')"
	}
	res, err := a.db.ExecContext(r.Context(), query+")", append(args, currentUser(r).ID)...)
	var affected int64
	if err == nil {
		affected, err = res.RowsAffected()
	}
	if err != nil {
		respondError(w, http.StatusInternalServerError, "failed to update send item")
		return false
	}
	if affected != 1 {
		respondError(w, http.StatusConflict, "send item status changed")
		return false
	}
	return true
}

// reloadSendQueueEntry 读回刚改过状态的队列行。读不出来时不能回 200 带一条
// 零值记录：调用方会以为信已被取消/重排，实际是不知道。
func (a *App) reloadSendQueueEntry(w http.ResponseWriter, r *http.Request, id string) (SendQueueEntry, bool) {
	updated, err := a.loadSendQueueEntryForUser(r.Context(), id, currentUser(r).ID)
	if err != nil {
		a.log.Warn("failed to reload send queue entry after status change", "id", id, "error", err)
		respondError(w, http.StatusInternalServerError, "send item state changed but could not be reloaded")
		return SendQueueEntry{}, false
	}
	return updated, true
}

func sendAuditInputFromEntry(item SendQueueEntry, userID, errorText string) sendAuditInput {
	return sendAuditInput{QueueID: item.ID, UserID: userID, MailboxID: item.MailboxID, SentMessageID: item.SentMessageID, Source: item.Source, MailFrom: item.MailFrom, HeaderFrom: item.HeaderFrom, Recipients: item.Recipients, Error: errorText}
}

func (a *App) resolveOpenAPISendQueue(r *http.Request, id string) (SendQueueEntry, error) {
	user := currentUser(r)
	id = strings.TrimSpace(id)
	// Forwarding and verification jobs have no Sent copy. An empty key
	// must never select the most recent one as a message-ID fallback.
	if id == "" {
		return SendQueueEntry{}, sql.ErrNoRows
	}
	item, err := a.loadSendQueueEntryForUser(r.Context(), id, user.ID)
	if err == nil {
		return item, nil
	}
	// 只有首查确实没命中时才按 sent_message_id 回退；数据库、请求取消或
	// 拒收回执查询失败必须原样上报，否则会被调用方当成 404 掩盖服务端错误。
	if !errors.Is(err, sql.ErrNoRows) {
		return SendQueueEntry{}, err
	}
	return a.loadLatestSendQueueForMessage(r.Context(), id, user.ID)
}

func respondOpenAPISendQueueLookupError(w http.ResponseWriter, err error) {
	respondOpenAPILookupError(w, err, "send item")
}

func respondOpenAPILookupError(w http.ResponseWriter, err error, resource string) {
	if errors.Is(err, sql.ErrNoRows) {
		respondError(w, http.StatusNotFound, resource+" not found")
		return
	}
	respondError(w, http.StatusInternalServerError, "failed to load "+resource)
}

func (a *App) handleOpenAPIMessage(w http.ResponseWriter, r *http.Request) {
	msg, err := a.loadMessageForRequest(r, chi.URLParam(r, "id"), true)
	if err != nil {
		respondOpenAPILookupError(w, err, "message")
		return
	}
	respondJSON(w, http.StatusOK, msg)
}

const openAPIAliasesSelect = `SELECT id,domain_id,source,destination,enabled,created_at FROM aliases`

func (a *App) handleOpenAPIListAliases(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	page, err := parseOpenAPIResourcePage(r, "aliases", "enabled", "domainId")
	if err != nil {
		badRequest(w, err)
		return
	}
	query, args, err := aliasesListQuery(page.filters)
	if err != nil {
		badRequest(w, err)
		return
	}
	query, args = page.sql(query, args, "source", "id")
	rows, err := a.db.QueryContext(r.Context(), query, args...)
	if err != nil {
		respondError(w, http.StatusInternalServerError, "failed to list aliases")
		return
	}
	defer rows.Close()
	items := []Alias{}
	for rows.Next() {
		item, err := scanOpenAPIAlias(rows)
		if err != nil {
			respondError(w, http.StatusInternalServerError, "failed to scan aliases")
			return
		}
		items = append(items, item)
	}
	if err := rows.Err(); err != nil {
		respondError(w, http.StatusInternalServerError, "failed to list aliases")
		return
	}
	next := ""
	if len(items) > page.limit {
		items = items[:page.limit]
		last := items[len(items)-1]
		next = page.nextCursor(last.Source, last.ID)
	}
	respondJSON(w, http.StatusOK, map[string]any{"items": items, "nextCursor": next})
}

func (a *App) handleOpenAPIGetAlias(w http.ResponseWriter, r *http.Request) {
	item, err := scanOpenAPIAlias(a.db.QueryRowContext(r.Context(), `SELECT id,domain_id,source,destination,enabled,created_at FROM aliases WHERE id=?`, chi.URLParam(r, "id")))
	if err != nil {
		respondOpenAPILookupError(w, err, "alias")
		return
	}
	respondJSON(w, http.StatusOK, item)
}

type aliasScanner interface{ Scan(...any) error }

func scanOpenAPIAlias(row aliasScanner) (Alias, error) {
	var item Alias
	var enabled int
	var created string
	err := row.Scan(&item.ID, &item.DomainID, &item.Source, &item.Destination, &enabled, &created)
	item.Enabled = intBool(enabled)
	item.CreatedAt = parseTime(created)
	return item, err
}

func (a *App) sendAuditEvents(r *http.Request, queueID string) ([]SendAuditEvent, error) {
	rows, err := a.db.QueryContext(r.Context(), `SELECT id,queue_id,mailbox_id,sent_message_id,source,event,status,mail_from,header_from,recipients_json,error,created_at FROM send_audit_events WHERE queue_id=? ORDER BY created_at,id`, queueID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := []SendAuditEvent{}
	for rows.Next() {
		var item SendAuditEvent
		var recipientsJSON, createdAt string
		if err := rows.Scan(&item.ID, &item.QueueID, &item.MailboxID, &item.SentMessageID, &item.Source, &item.Event, &item.Status, &item.MailFrom, &item.HeaderFrom, &recipientsJSON, &item.Error, &createdAt); err != nil {
			return nil, err
		}
		item.Recipients = jsonDecodeSlice(recipientsJSON)
		item.CreatedAt = parseTime(createdAt)
		items = append(items, item)
	}
	return items, rows.Err()
}

func (a *App) deliveryEvents(r *http.Request, sentMessageID, queueID string) ([]DeliveryEvent, error) {
	sentMessageID = strings.TrimSpace(sentMessageID)
	queueID = strings.TrimSpace(queueID)
	if sentMessageID == "" && queueID == "" {
		// 空 sent_message_id 是转发/验证类队列行的默认值，两个标识都为空时
		// 无法定位回执，按空串查询会返回所有人的拒收回执。
		return []DeliveryEvent{}, nil
	}
	query := `SELECT id,external_id,provider,queue_id,sent_message_id,rfc_message_id,recipient,status,reason,occurred_at,created_at FROM delivery_events WHERE sent_message_id=? ORDER BY occurred_at,id`
	arg := sentMessageID
	if sentMessageID == "" {
		query = `SELECT id,external_id,provider,queue_id,sent_message_id,rfc_message_id,recipient,status,reason,occurred_at,created_at FROM delivery_events WHERE queue_id=? ORDER BY occurred_at,id`
		arg = queueID
	}
	rows, err := a.db.QueryContext(r.Context(), query, arg)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := []DeliveryEvent{}
	for rows.Next() {
		var item DeliveryEvent
		var occurredAt, createdAt string
		if err := rows.Scan(&item.ID, &item.ExternalID, &item.Provider, &item.QueueID, &item.MessageID, &item.RFCMessageID, &item.Recipient, &item.Status, &item.Reason, &occurredAt, &createdAt); err != nil {
			return nil, err
		}
		item.OccurredAt = parseTime(occurredAt)
		item.CreatedAt = parseTime(createdAt)
		items = append(items, item)
	}
	return items, rows.Err()
}
