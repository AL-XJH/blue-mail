package app

import (
	"context"
	"database/sql"
	"strings"
	"time"
)

const (
	sendSourceVacation = "vacation"
	vacationInterval   = 24 * time.Hour
)

func canReplyVacation(user *User) bool {
	return !user.Disabled && userHasPermission(user, PermissionMailRules) && userHasPermission(user, PermissionMailSend) &&
		userHasPermission(user, PermissionMailAccess) && userHasPermission(user, PermissionMailRead)
}

// 中继可能在假期结束后才恢复，手动重试同样必须复核当前设置和收件规则权限。
func (a *App) vacationRelayActive(ctx context.Context, user *User, mb Mailbox, item sendQueueItem) (bool, error) {
	if !canReplyVacation(user) || mb.Address != item.MailFrom || item.HeaderFrom != mb.Address || len(item.Recipients) != 1 {
		return false, nil
	}
	s, err := a.vacationSettings(ctx, a.db, user.ID)
	return s.active(a.now()), err
}

// 投递已成功。自动回复失败只能影响这次回复，不能触发原信重投。
func (a *App) maybeReplyVacation(ctx context.Context, id string, msg storedMessage, address, owner string) {
	sender := vacationSender(msg, address)
	if sender == "" || a.ruleDeliveryTooOld(msg.ReceivedAt) || a.now().Sub(msg.ReceivedAt) >= vacationInterval {
		return
	}
	if err := a.enqueueVacationReply(ctx, id, msg, Mailbox{ID: msg.MailboxID, Address: address, UserID: owner}, sender); err != nil {
		a.log.Warn("vacation reply skipped", "message", id, "error", err)
	}
}

func (a *App) enqueueVacationReply(ctx context.Context, id string, msg storedMessage, mb Mailbox, sender string) error {
	if mb.UserID == "" {
		if err := a.db.QueryRowContext(ctx, "SELECT user_id FROM mailboxes WHERE id=?", mb.ID).Scan(&mb.UserID); err != nil {
			return err
		}
	}
	s, err := a.vacationSettings(ctx, a.db, mb.UserID)
	if err != nil || !s.active(a.now()) {
		return err
	}
	if a.messageAuthAllFailed(ctx, id) || strings.EqualFold(msg.Authentication.DMARC, "fail") {
		return nil
	}
	plan, err := a.resolveLocalDelivery(ctx, []string{sender})
	if err != nil {
		return err
	}
	// 不让自动回复经别名扩散到第三方或进入兜底邮箱。
	relay := len(plan.External) > 0
	if len(plan.Missing)+len(plan.Unknown) != 0 ||
		(relay && (len(plan.External) != 1 || plan.External[0] != sender || len(plan.Targets) != 0 || strings.TrimSpace(a.config().SMTPHost) == "")) ||
		(!relay && len(plan.Targets) == 0) {
		return nil
	}
	now := a.now().UTC()
	reply := s.replyTo(msg, mb.Address, sender, now)
	if reply.Subject == "" || strings.TrimSpace(reply.BodyText) == "" {
		return nil
	}
	raw, err := a.buildStoredMessageMIME(ctx, reply, nil)
	if err != nil {
		return err
	}
	if err := validateOutboundMessageSize(*a.config(), int64(len(raw))); err != nil {
		return err
	}
	jobs, err := prepareLocalJobs(newID("vac"), plan, reply, nil)
	if err != nil {
		return err
	}

	tx, err := a.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := a.lockUserQuotaRowTx(ctx, tx, mb.UserID); err != nil {
		return err
	}
	// 该用户的开关写入使用同一把锁。排队期间停用、过期、换模板均不发旧内容。
	current, err := a.vacationSettings(ctx, tx, mb.UserID)
	if err != nil || current != s || !current.active(a.now()) {
		return err
	}
	user, err := a.userByIDWith(ctx, tx, mb.UserID)
	if err != nil {
		return err
	}
	if !canReplyVacation(user) || strings.EqualFold(baseRecipient(sender), baseRecipient(user.Email)) {
		return nil
	}
	if ok, err := vacationDeliveryAllowed(ctx, tx, id, mb, sender); err != nil || !ok {
		return err
	}
	now = a.now().UTC()
	if ok, err := a.reserveVacationReply(ctx, tx, mb.UserID, sender, now); err != nil || !ok {
		return err
	}
	if _, err := chargeSMTPRateTx(ctx, tx, user, &mb, 1, now); err != nil {
		return err
	}
	audit := sendAuditInput{UserID: user.ID, MailboxID: mb.ID, Source: sendSourceVacation, MailFrom: mb.Address, HeaderFrom: mb.Address, Recipients: reply.To}
	if relay {
		in := sendQueueInput{
			UserID: user.ID, MailboxID: mb.ID, MessageID: reply.MessageID, Source: sendSourceVacation,
			MailFrom: mb.Address, HeaderFrom: mb.Address, Recipients: reply.To, Now: now,
		}
		audit.QueueID, _, err = a.enqueueSendTx(ctx, tx, in, encodeSendQueueMIME(raw))
		if err != nil {
			return err
		}
		if err := a.insertSendAuditTx(ctx, tx, sendAuditQueued, sendQueueStatusQueued, audit); err != nil {
			return err
		}
	} else if err := a.enqueueLocalJobs(ctx, tx, jobs); err != nil {
		return err
	}
	if err := a.insertSendAuditTx(ctx, tx, sendAuditAccepted, sendQueueStatusQueued, audit); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	a.processLocalJobs(ctx, jobs)
	return nil
}

// 复核入站规则处理后的实际文件夹、归属和黑名单。当前用户的其他邮箱、
// 代发地址及本地域别名都不能通过给自己发信触发回复。
func vacationDeliveryAllowed(ctx context.Context, tx *sql.Tx, id string, mb Mailbox, sender string) (bool, error) {
	sender = strings.ToLower(sender)
	base := baseRecipient(sender)
	var allowed bool
	err := tx.QueryRowContext(ctx, `SELECT EXISTS(
		SELECT 1 FROM messages m JOIN folders f ON f.id=m.folder_id
		JOIN mailboxes mb ON mb.id=m.mailbox_id JOIN domains d ON d.id=mb.domain_id
		WHERE m.id=? AND mb.id=? AND mb.user_id=? AND mb.address=? AND mb.status='active' AND d.status='active'
		AND lower(f.name)='inbox' AND f.mailbox_id=mb.id
		AND NOT EXISTS (SELECT 1 FROM blocked_senders b WHERE b.user_id=mb.user_id AND b.mailbox_id IN ('',mb.id) AND b.email=?)
		AND NOT EXISTS (SELECT 1 FROM mailboxes own WHERE own.user_id=mb.user_id AND own.address IN (?,?))
		AND NOT EXISTS (SELECT 1 FROM send_as_grants g JOIN mailboxes own ON own.id=g.mailbox_id
			WHERE own.user_id=mb.user_id AND g.enabled=1 AND g.address IN (?,?))
		AND NOT EXISTS (SELECT 1 FROM aliases WHERE enabled=1 AND source IN (?,?))
	)`, id, mb.ID, mb.UserID, mb.Address, sender, sender, base, sender, base, sender, base).Scan(&allowed)
	return allowed, err
}

// 额度行锁跨进程串行化同用户的操作。重复来信不刷新冷却时间，
// 同账号多个邮箱共用限频，退信或入队失败不会留下独立的预占。
func (a *App) reserveVacationReply(ctx context.Context, tx *sql.Tx, userID, sender string, now time.Time) (bool, error) {
	hash := hashToken(userID + "\x00" + baseRecipient(strings.ToLower(sender)))
	cutoff, stamp := localDeliveryTimestamp(now.Add(-vacationInterval)), localDeliveryTimestamp(now)
	driver := a.config().DBDriver
	var res sql.Result
	var err error
	if driver == databaseDriverSQLite {
		if _, err := tx.ExecContext(ctx, "DELETE FROM vacation_replies WHERE user_id=? AND replied_at<=?", userID, cutoff); err != nil {
			return false, err
		}
		res, err = tx.ExecContext(ctx, `INSERT INTO vacation_replies(user_id,sender_hash,replied_at) VALUES(?,?,?) ON CONFLICT(user_id,sender_hash) DO NOTHING`, userID, hash, stamp)
	} else {
		key := keyColumnSQL(driver)
		prefix := "vacationReply:" + userID + ":"
		if _, err := tx.ExecContext(ctx, "DELETE FROM system_settings WHERE "+key+">=? AND "+key+"<? AND updated_at<=?", prefix, prefix+"g", cutoff); err != nil {
			return false, err
		}
		query := insertIgnoreSQL(driver, "INSERT INTO system_settings("+key+",value,updated_at) VALUES(?,?,?)", "("+key+")")
		res, err = tx.ExecContext(ctx, query, prefix+hash, "1", stamp)
	}
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n == 1, err
}
