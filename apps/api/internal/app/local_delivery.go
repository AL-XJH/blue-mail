package app

import (
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// localDeliveryPayload 是队列里的待投递副本。CatchAll 保存解析不到具体邮箱、
// 只能作为 catch-all 副本落库的收件人。
type localDeliveryPayload struct {
	Message     storedMessage
	Attachments []AttachmentInput
	CatchAll    []string
}

// localCatchAllJobTarget 是 catch-all 副本在 local_delivery_jobs 里的占位目标。
// 这类副本没有目标邮箱，但同样需要 worker 重试，不能只做一次内联插入。
const localCatchAllJobTarget = "catchall"

// localDeliveryTimestamp 使用固定宽度 UTC 时间：这些值存放在 VARCHAR 列里并按
// 字符串比较，RFC3339Nano 的可变小数字段会破坏时间顺序。
func localDeliveryTimestamp(t time.Time) string {
	return t.UTC().Format("2006-01-02T15:04:05.000000000Z")
}

// localDeliveryAttachmentSize 根据 base64 编码长度计算解码后大小，避免为了配额
// 检查同时保留全部附件的解码结果。
func localDeliveryAttachmentSize(encoded string) int64 {
	encoded = strings.TrimSpace(encoded)
	n := len(encoded) - strings.Count(encoded, "\r") - strings.Count(encoded, "\n")
	if strings.HasSuffix(encoded, "==") {
		return int64(n/4*3 - 2)
	}
	if strings.HasSuffix(encoded, "=") {
		return int64(n/4*3 - 1)
	}
	return int64(n / 4 * 3)
}

func baseRecipient(address string) string {
	address = normalizeEmail(address)
	at := strings.LastIndex(address, "@")
	if at < 0 {
		return address
	}
	if plus := strings.Index(address[:at], "+"); plus >= 0 {
		return address[:plus] + address[at:]
	}
	return address
}

func (a *App) collectionForRecipient(ctx context.Context, address string) (string, error) {
	at := strings.LastIndex(address, "@")
	if at < 0 {
		return "", nil
	}
	var id string
	err := a.db.QueryRowContext(ctx, "SELECT m.id FROM domain_collections c JOIN domains s ON s.id=c.domain_id JOIN mailboxes m ON m.id=c.target_mailbox_id JOIN domains d ON d.id=m.domain_id JOIN users u ON u.id=m.user_id WHERE s.name=? AND s.status='active' AND m.status='active' AND d.status='active' AND u.disabled=0", address[at+1:]).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return id, err
}

type localDeliveryPlan struct {
	Targets  map[string]bool
	Unknown  []string
	External []string
	Missing  []string
}

// resolveLocalDelivery 按原始收件人展开本地邮箱、别名、统一收件与 catch-all：
// 别名指向外域时记录到 External（由调用方入外发队列），指向不存在/停用地址
// 时记录到 Missing；不再把一个别名里未解析的目的地静默吞掉。
func (a *App) resolveLocalDelivery(ctx context.Context, recipients []string) (localDeliveryPlan, error) {
	plan := localDeliveryPlan{Targets: map[string]bool{}, Unknown: []string{}, External: []string{}, Missing: []string{}}
	seenUnknown := map[string]bool{}
	seenExternal := map[string]bool{}
	seenMissing := map[string]bool{}
	addExternal := func(addr string) {
		raw := strings.TrimSpace(addr)
		key := normalizeEmail(raw)
		if key != "" && !seenExternal[key] {
			seenExternal[key] = true
			plan.External = append(plan.External, raw)
		}
	}
	addMissing := func(addr string) {
		addr = normalizeEmail(addr)
		if addr != "" && !seenMissing[addr] {
			seenMissing[addr] = true
			plan.Missing = append(plan.Missing, addr)
		}
	}
	var resolve func(string, map[string]bool, int) (bool, error)
	resolve = func(address string, seen map[string]bool, depth int) (bool, error) {
		address = normalizeEmail(address)
		if depth > 20 || seen[address] {
			return false, nil
		}
		seen[address] = true
		base := baseRecipient(address)
		lookupMailbox := func(addr string) (string, error) {
			var id string
			err := a.db.QueryRowContext(ctx, "SELECT m.id FROM mailboxes m JOIN domains d ON d.id=m.domain_id JOIN users u ON u.id=m.user_id WHERE m.address=? AND m.status='active' AND d.status='active' AND u.disabled=0", addr).Scan(&id)
			return id, err
		}
		// 先按完整地址找：user+tag@domain 本身可以是合法邮箱，
		// 直接剥 +tag 会把信投到 user@domain 或 catch-all。
		id, err := lookupMailbox(address)
		if errors.Is(err, sql.ErrNoRows) && base != address {
			id, err = lookupMailbox(base)
		}
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return false, err
		}
		matched := err == nil
		if matched {
			plan.Targets[id] = true
		}
		var destination string
		err = a.db.QueryRowContext(ctx, "SELECT destination FROM aliases WHERE source=? AND enabled=1", address).Scan(&destination)
		if errors.Is(err, sql.ErrNoRows) && base != address {
			err = a.db.QueryRowContext(ctx, "SELECT destination FROM aliases WHERE source=? AND enabled=1", base).Scan(&destination)
		}
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return false, err
		}
		if err == nil {
			matched = true // An explicit alias is not an unknown-address catch-all.
			destinations := strings.Split(destination, ",")
			usable := false
			for _, raw := range destinations {
				dest := normalizeEmail(strings.TrimSpace(raw))
				if dest == "" {
					continue
				}
				local, err := a.localDomainIsActive(ctx, dest)
				if err != nil {
					return false, err
				}
				if !local {
					addExternal(dest)
					usable = true
					continue
				}
				childMatched, err := resolve(dest, seen, depth+1)
				if err != nil {
					return false, err
				}
				if childMatched {
					usable = true
				} else {
					addMissing(dest)
				}
			}
			if !usable && !strings.Contains(destination, ",") && strings.TrimSpace(destination) == "" {
				addMissing(address)
			}
		}
		if !matched {
			// Alias destinations can themselves be unknown local addresses. Resolve
			// their fallback, but never generate a domain BCC for an existing alias target.
			target, err := a.collectionForRecipient(ctx, address)
			if err != nil {
				return false, err
			}
			if target != "" {
				plan.Targets[target] = true
				matched = true
			} else if a.config().CatchAllEnabled && !seenUnknown[address] {
				local, err := a.localDomainIsActive(ctx, address)
				if err != nil {
					return false, err
				}
				if local {
					plan.Unknown = append(plan.Unknown, address)
					seenUnknown[address] = true
					matched = true
				}
			}
		}
		if !matched {
			local, err := a.localDomainIsActive(ctx, address)
			if err != nil {
				return false, err
			}
			if local {
				addMissing(address)
			}
		}
		return matched, nil
	}
	for _, raw := range recipients {
		address := normalizeEmail(raw)
		local, err := a.localDomainIsActive(ctx, address)
		if err != nil {
			return localDeliveryPlan{}, err
		}
		if !local {
			addExternal(raw)
			continue
		}
		matched, err := resolve(address, map[string]bool{}, 0)
		if err != nil {
			return localDeliveryPlan{}, err
		}
		_ = matched
		target, err := a.collectionForRecipient(ctx, address)
		if err != nil {
			return localDeliveryPlan{}, err
		}
		if target != "" {
			plan.Targets[target] = true
		}
	}
	return plan, nil
}

func (a *App) localRecipientTargets(ctx context.Context, recipients []string) (map[string]bool, []string, error) {
	plan, err := a.resolveLocalDelivery(ctx, recipients)
	if err != nil {
		return nil, nil, err
	}
	return plan.Targets, plan.Unknown, nil
}

// validateLocalRecipientsDeliverable 在真正保存 Sent/扣额度前确认本域收件人
// 有邮箱、别名去处、统一收件或 catch-all；否则配了中继也会静默丢信。
func (a *App) validateLocalRecipientsDeliverable(ctx context.Context, recipients []string) error {
	plan, err := a.resolveLocalDelivery(ctx, recipients)
	if err != nil {
		return err
	}
	if len(plan.Missing) > 0 {
		return fmt.Errorf("%w: 收件人无有效去处 (%s)", errInvalidRecipient, strings.Join(plan.Missing, ", "))
	}
	if strings.TrimSpace(a.config().SMTPHost) == "" && len(plan.External) > 0 {
		return fmt.Errorf("%w: 未配置中继，无法投递外域收件人 (%s)", errInvalidRecipient, strings.Join(plan.External, ", "))
	}
	return nil
}

func (a *App) deliverLocalRecipients(ctx context.Context, sourceID string, recipients []string, base storedMessage, attachments []AttachmentInput) error {
	plan, err := a.resolveLocalDelivery(ctx, recipients)
	if err != nil {
		return err
	}
	if len(plan.Missing) > 0 {
		return fmt.Errorf("%w: 本地收件人无有效去处 (%s)", errInvalidRecipient, strings.Join(plan.Missing, ", "))
	}
	targets, unknown := plan.Targets, plan.Unknown
	// Snapshot attachment bytes because the sender can delete the sent message.
	inputs := make([]AttachmentInput, len(attachments))
	for i, att := range attachments {
		data, err := att.contentBytes()
		if err != nil {
			return err
		}
		inputs[i] = AttachmentInput{Filename: att.Filename, ContentType: att.ContentType, ContentBase64: base64.StdEncoding.EncodeToString(data)}
	}
	base.BCC = nil // Bcc is envelope-only on recipient copies, including local delivery.
	base.IsRead = false
	base.IsStarred = false
	base.RawPath = ""
	base.ThreadID = ""
	payload, err := json.Marshal(localDeliveryPayload{Message: base, Attachments: inputs})
	if err != nil {
		return err
	}
	tx, err := a.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	now := localDeliveryTimestamp(a.now())
	jobs := []string{}
	// 同一个 (source, target) 之前失败过时，重投必须能复活这条 job：
	// 原样 upsert 只会更新 source_id（等于没改），队列里永远是一条 failed。
	enqueue := func(target string, body []byte) error {
		id := newID("ldj")
		query := `INSERT INTO local_delivery_jobs(id,source_id,target_mailbox_id,payload,status,next_attempt_at,created_at,updated_at)
			VALUES(?,?,?,?,'queued',?,?,?)
			ON CONFLICT(source_id,target_mailbox_id) DO UPDATE SET
				message_id=CASE WHEN local_delivery_jobs.status IN ('failed','canceled') AND local_delivery_jobs.payload<>excluded.payload THEN '' ELSE local_delivery_jobs.message_id END,
				status=CASE WHEN local_delivery_jobs.status IN ('failed','canceled') THEN 'queued' ELSE local_delivery_jobs.status END,
				payload=CASE WHEN local_delivery_jobs.status IN ('failed','canceled') THEN excluded.payload ELSE local_delivery_jobs.payload END,
				attempts=CASE WHEN local_delivery_jobs.status IN ('failed','canceled') THEN 0 ELSE local_delivery_jobs.attempts END,
				next_attempt_at=CASE WHEN local_delivery_jobs.status IN ('failed','canceled') THEN excluded.next_attempt_at ELSE local_delivery_jobs.next_attempt_at END,
				updated_at=excluded.updated_at`
		if _, err := tx.ExecContext(ctx, query, id, sourceID, target, string(body), now, now, now); err != nil {
			return err
		}
		if err := tx.QueryRowContext(ctx, "SELECT id FROM local_delivery_jobs WHERE source_id=? AND target_mailbox_id=?", sourceID, target).Scan(&id); err != nil {
			return err
		}
		jobs = append(jobs, id)
		return nil
	}
	for target := range targets {
		if err := enqueue(target, payload); err != nil {
			return err
		}
	}
	if len(unknown) > 0 {
		// catch-all 副本同样入队：内联 insertMessage 一旦失败（配额、DB、请求
		// ctx 取消），调用方只记一条 Warn，这个收件人的副本就永久丢失了。
		// base 是发件人 Sent 副本，必须先把归属清空，否则 catch-all 落库会被
		// 「不得指向邮箱」的校验挡掉，重试到失败也永远进不了列表。
		catchAllBase := base
		catchAllBase.MailboxID = ""
		catchAllBase.FolderID = ""
		catchAll, err := json.Marshal(localDeliveryPayload{Message: catchAllBase, Attachments: inputs, CatchAll: unknown})
		if err != nil {
			return err
		}
		if err := enqueue(localCatchAllJobTarget, catchAll); err != nil {
			return err
		}
	}
	if err = tx.Commit(); err != nil {
		return err
	}
	// The ordinary local development path remains immediately visible; any failed
	// recipient remains independently queued, even when another recipient succeeds.
	// 队列行已经提交，内联投递不能因为 HTTP 请求或 SMTP 会话断开而中断，
	// 否则任务会停在 sending 并占着租约直到过期。
	inlineCtx := context.WithoutCancel(ctx)
	for _, id := range jobs {
		a.processLocalDelivery(inlineCtx, id)
	}
	return nil
}

func (a *App) localDeliveryWorker(ctx context.Context) {
	ticker := time.NewTicker(5 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			now := localDeliveryTimestamp(a.now())
			rows, err := a.db.QueryContext(ctx, "SELECT id FROM local_delivery_jobs WHERE (status='queued' AND next_attempt_at<=?) OR (status='sending' AND lease_until<=?) ORDER BY created_at LIMIT 50", now, now)
			if err != nil {
				if ctx.Err() == nil {
					// 查询失败以前完全静默：本地投递卡住时看不出是队列坏了还是没任务。
					a.log.Warn("failed to load local delivery jobs", "error", err)
				}
				continue
			}
			ids := []string{}
			var scanErr error
			for rows.Next() {
				var id string
				if err := rows.Scan(&id); err != nil {
					if scanErr == nil {
						scanErr = err
					}
					continue
				}
				ids = append(ids, id)
			}
			if err := rows.Err(); err != nil && scanErr == nil {
				scanErr = err
			}
			rows.Close()
			if scanErr != nil {
				a.log.Warn("failed to scan local delivery jobs", "error", scanErr)
			}
			for _, id := range ids {
				if ctx.Err() != nil {
					return
				}
				a.processLocalDelivery(ctx, id)
			}
			// Terminal jobs keep metadata for diagnostics, never indefinite message bodies.
			cutoff := localDeliveryTimestamp(a.now().UTC().Add(-30 * 24 * time.Hour))
			_, _ = a.db.ExecContext(ctx, "DELETE FROM local_delivery_jobs WHERE status IN ('delivered','failed') AND updated_at<?", cutoff)
		}
	}
}

func (a *App) processLocalDelivery(ctx context.Context, id string) {
	token := newID("lease")
	now := a.now().UTC()
	stamp := localDeliveryTimestamp(now)
	res, err := a.db.ExecContext(ctx, "UPDATE local_delivery_jobs SET status='sending',lease_token=?,lease_until=?,attempts=attempts+1,updated_at=? WHERE id=? AND ((status='queued' AND next_attempt_at<=?) OR (status='sending' AND lease_until<=?))", token, localDeliveryTimestamp(now.Add(5*time.Minute)), stamp, id, stamp, stamp)
	if err != nil {
		return
	}
	if n, _ := res.RowsAffected(); n != 1 {
		return
	}
	err = a.completeLocalDelivery(ctx, id, token)
	if err == nil {
		a.recordLocalDeliveryEvent(ctx, id, "delivered", "")
		return
	}
	// Never persist raw errors containing addresses, message bodies, or file paths.
	code := "local_delivery_failed"
	if errors.Is(err, errMailboxQuotaExceeded) {
		code = "mailbox_quota_exceeded"
	}
	var attempts int
	if e := a.db.QueryRowContext(ctx, "SELECT attempts FROM local_delivery_jobs WHERE id=? AND lease_token=?", id, token).Scan(&attempts); e != nil {
		// #37：不能静默返回让作业卡在 sending 直到租约过期；记日志并尽力释放租约。
		a.log.Warn("failed to read local delivery attempts", "job_id", id, "error", e)
		retryAt := a.now().UTC().Add(30 * time.Second)
		if _, ue := a.db.ExecContext(ctx, "UPDATE local_delivery_jobs SET status='queued',next_attempt_at=?,last_error=?,lease_token='',lease_until='',updated_at=? WHERE id=? AND lease_token=?", localDeliveryTimestamp(retryAt), code, localDeliveryTimestamp(a.now().UTC()), id, token); ue != nil {
			a.log.Warn("failed to release local delivery lease", "job_id", id, "error", ue)
		}
		return
	}
	status := "queued"
	if attempts >= 8 {
		status = "failed"
	}
	delay := time.Duration(30*(1<<min(attempts, 7))) * time.Second
	// 建 MIME、写 Maildir、落附件可能耗时很久，退避时间必须从失败回写这一刻
	// 起算：沿用开始投递时的 now/stamp 会让 next_attempt_at 已经过期，退避被
	// 跳过、worker 5 秒后又跑一遍；终态行的 updated_at 也会早于实际操作时间。
	finished := a.now().UTC()
	// 保留 payload：这是收件人最后一份副本，清掉就真的没了。清理任务会按保留期删掉终态行。
	res, err = a.db.ExecContext(ctx, "UPDATE local_delivery_jobs SET status=?,next_attempt_at=?,last_error=?,lease_token='',lease_until='',updated_at=? WHERE id=? AND lease_token=?", status, localDeliveryTimestamp(finished.Add(delay)), code, localDeliveryTimestamp(finished), id, token)
	if err != nil {
		a.log.Warn("failed to update local delivery job", "job_id", id, "error", err)
		return
	}
	if n, _ := res.RowsAffected(); n != 1 {
		a.log.Warn("failed to update local delivery job", "job_id", id, "reason", "lease_mismatch")
		return
	}
	if status == "failed" {
		a.recordLocalDeliveryEvent(ctx, id, "failed", code)
	}
	a.log.Warn("local delivery deferred", "job_id", id, "status", status, "reason", code)
}

func (a *App) completeLocalDelivery(ctx context.Context, id, token string) error {
	var raw, target, messageID string
	if err := a.db.QueryRowContext(ctx, "SELECT payload,target_mailbox_id,message_id FROM local_delivery_jobs WHERE id=? AND lease_token=?", id, token).Scan(&raw, &target, &messageID); err != nil {
		return err
	}
	var payload localDeliveryPayload
	if err := json.Unmarshal([]byte(raw), &payload); err != nil {
		return err
	}
	if len(payload.CatchAll) > 0 {
		return a.completeCatchAllDelivery(ctx, id, token, payload)
	}
	var address string
	if err := a.db.QueryRowContext(ctx, "SELECT m.address FROM mailboxes m JOIN domains d ON d.id=m.domain_id JOIN users u ON u.id=m.user_id WHERE m.id=? AND m.status='active' AND d.status='active' AND u.disabled=0", target).Scan(&address); err != nil {
		return err
	}
	folder, err := a.ensureFolder(ctx, target, "Inbox")
	if err != nil {
		return err
	}
	msg := payload.Message
	msg.MailboxID = target
	msg.FolderID = folder
	msg.RecipientAddr = address
	msg.MessageUID = newID("uid")
	msg.ThreadID, err = a.resolveThreadID(ctx, target, msg.MessageID, msg.InReplyTo, msg.References)
	if err != nil {
		return err
	}
	tx, err := a.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	createdMessageID := ""
	committed := false
	defer func() {
		if !committed && createdMessageID != "" {
			_ = tx.Rollback()
			// Only this transaction's newly generated attachment directory.
			_ = os.RemoveAll(filepath.Join(a.config().DataDir, "attachments", createdMessageID))
		}
	}()
	// Row lock protects insertion and its durable id from concurrent lease recovery.
	res, err := tx.ExecContext(ctx, "UPDATE local_delivery_jobs SET lease_until=? WHERE id=? AND lease_token=?", localDeliveryTimestamp(a.now().UTC().Add(5*time.Minute)), id, token)
	if err != nil {
		return err
	}
	// Serialize quota consumption for distinct jobs targeting the same mailbox.
	// Acquire this lock before any transactional reads establish a MySQL snapshot.
	if _, err = tx.ExecContext(ctx, "UPDATE mailboxes SET quota_mb=quota_mb WHERE id=?", target); err != nil {
		return err
	}
	if err = tx.QueryRowContext(ctx, "SELECT message_id FROM local_delivery_jobs WHERE id=? AND lease_token=?", id, token).Scan(&messageID); err != nil {
		return err
	}
	// #14：先前插入的行若已被删除，沿用旧 id 会让 Maildir 与库分叉、后续引用反复失败。
	if messageID != "" {
		var exists int
		qerr := tx.QueryRowContext(ctx, "SELECT 1 FROM messages WHERE id=?", messageID).Scan(&exists)
		if errors.Is(qerr, sql.ErrNoRows) {
			messageID = ""
		} else if qerr != nil {
			return qerr
		}
	}
	if messageID == "" {
		messageID, err = a.insertMessageWithDB(ctx, tx, msg, nil)
		if err != nil {
			return err
		}
		createdMessageID = messageID
		var added int64
		for i := range payload.Attachments {
			added += localDeliveryAttachmentSize(payload.Attachments[i].ContentBase64)
		}
		if err = a.ensureMailboxQuotaAvailable(ctx, tx, target, added); err != nil {
			return err
		}
		for i := range payload.Attachments {
			data, e := base64.StdEncoding.DecodeString(strings.TrimSpace(payload.Attachments[i].ContentBase64))
			if e != nil {
				return e
			}
			if _, err = a.storeAttachmentBytesWithDB(ctx, tx, messageID, payload.Attachments[i], data); err != nil {
				return err
			}
		}
		if _, err = tx.ExecContext(ctx, "UPDATE messages SET size_bytes=size_bytes+?,has_attachments=? WHERE id=?", added, boolInt(len(payload.Attachments) > 0), messageID); err != nil {
			return err
		}
		if _, err = tx.ExecContext(ctx, "UPDATE local_delivery_jobs SET message_id=? WHERE id=? AND lease_token=?", messageID, id, token); err != nil {
			return err
		}
	}
	// A failed COMMIT acknowledgement can still mean the database committed.
	// Do not remove attachment files in that uncertain state.
	committed = true
	if err = tx.Commit(); err != nil {
		return err
	}
	// The inserted message ID survives a crash or Maildir write failure: retry only
	// finishes filesystem delivery instead of inserting another database message.
	if err = a.writeStoredMessageToMaildir(ctx, messageID, msg, payload.Attachments, "local-"+messageID); err != nil {
		return err
	}
	res, err = a.db.ExecContext(ctx, "UPDATE local_delivery_jobs SET status='delivered',payload='',last_error='',lease_token='',lease_until='',updated_at=? WHERE id=? AND lease_token=?", localDeliveryTimestamp(a.now()), id, token)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 1 {
		a.applyInboundControls(ctx, messageID, target, msg.From, msg.Subject)
	}
	return nil
}

// completeCatchAllDelivery 保存 catch-all 副本。这些地址没有目标邮箱，无法像
// 普通收件人那样按 job.message_id 断点续投，所以在事务里先按
// (message_id, recipient_addr) 查重再插入：崩溃或租约过期后的重试不会重复入库。
func (a *App) completeCatchAllDelivery(ctx context.Context, id, token string, payload localDeliveryPayload) error {
	base := payload.Message
	if strings.TrimSpace(base.MailboxID) != "" || strings.TrimSpace(base.FolderID) != "" {
		return errors.New("catch-all delivery must not target a mailbox")
	}
	tx, err := a.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	created := []string{}
	committed := false
	defer func() {
		if !committed {
			_ = tx.Rollback()
			for _, messageID := range created {
				// 只清理本事务这次新建的附件目录，别的副本不受影响。
				_ = os.RemoveAll(filepath.Join(a.config().DataDir, "attachments", messageID))
			}
		}
	}()
	// 与普通投递一样先按租约加锁：同一 job 被并发领取时第二个会在这里等待，
	// 之后看到的查重结果已包含第一个插入的副本。
	if _, err = tx.ExecContext(ctx, "UPDATE local_delivery_jobs SET lease_until=? WHERE id=? AND lease_token=?", localDeliveryTimestamp(a.now().UTC().Add(5*time.Minute)), id, token); err != nil {
		return err
	}
	for _, address := range payload.CatchAll {
		address = normalizeEmail(address)
		if address == "" {
			continue
		}
		var existing string
		err = tx.QueryRowContext(ctx, "SELECT id FROM messages WHERE message_id=? AND recipient_addr=? AND mailbox_id IS NULL LIMIT 1", base.MessageID, address).Scan(&existing)
		if err == nil {
			continue
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		msg := base
		msg.MailboxID = ""
		msg.FolderID = ""
		msg.RecipientAddr = address
		msg.MessageUID = newID("uid")
		insertedID, insertErr := a.insertMessageWithDB(ctx, tx, msg, payload.Attachments)
		if insertErr != nil {
			return insertErr
		}
		created = append(created, insertedID)
	}
	// 和普通投递一样：COMMIT 应答失败也可能已经提交，此时不能删附件文件。
	committed = true
	if err = tx.Commit(); err != nil {
		return err
	}
	_, err = a.db.ExecContext(ctx, "UPDATE local_delivery_jobs SET status='delivered',payload='',last_error='',lease_token='',lease_until='',updated_at=? WHERE id=? AND lease_token=?", localDeliveryTimestamp(a.now()), id, token)
	return err
}

func (a *App) handleLocalDeliveryJobs(w http.ResponseWriter, r *http.Request) {
	rows, err := a.db.QueryContext(r.Context(), "SELECT id,target_mailbox_id,status,attempts,last_error,created_at,updated_at FROM local_delivery_jobs ORDER BY created_at DESC LIMIT 100")
	if err != nil {
		respondError(w, 500, "failed to load local deliveries")
		return
	}
	defer rows.Close()
	items := []map[string]any{}
	for rows.Next() {
		var id, target, status, last, created, updated string
		var attempts int
		if err := rows.Scan(&id, &target, &status, &attempts, &last, &created, &updated); err != nil {
			respondError(w, 500, "failed to load local deliveries")
			return
		}
		items = append(items, map[string]any{"id": id, "targetMailboxId": target, "status": status, "attempts": attempts, "lastError": last, "createdAt": created, "updatedAt": updated})
	}
	if rows.Err() != nil {
		respondError(w, 500, "failed to load local deliveries")
		return
	}
	respondJSON(w, 200, map[string]any{"items": items})
}
