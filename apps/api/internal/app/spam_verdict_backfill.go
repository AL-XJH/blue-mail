package app

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/mail"
	"os"
	"strings"
	"time"
)

// spamVerdictBackfillMarker 只写一次：回填是「历史邮件一次性补账」，
// 每轮启动重读全部垃圾邮件原文没有意义。读不出来的文件不计入失败，
// 它们可能已经被清理掉——按现存邮件补账即可。
const spamVerdictBackfillMarker = "spamVerdictBackfill"

// messageJudgedSpamHeader 判断 X-Spam-Status 是否表示「已判定为垃圾」。
// Rspamd 写的是 "Yes, score=... required=..."，大小写和前缀空格都要容忍。
func messageJudgedSpamHeader(value string) bool {
	value = strings.ToLower(strings.TrimSpace(value))
	return strings.HasPrefix(value, "yes")
}

// backfillSpamVerdicts 把历史上落在垃圾文件夹里的邮件补记成一次 Rspamd 判定。
// 统计页的「垃圾判定」按 spam_interceptions 明细算，而这张表以前只记本站黑名单
// 命中，导致 Rspamd 明明拦了几十封、指标却一直是 0。
//
// 只扫 role='spam' 的文件夹：范围小、有索引，而且不会把用户手工归档的信误算进来；
// 判定仍以原文 X-Spam-Status 为准，手动拖进垃圾箱的邮件不会被计入。
func (a *App) backfillSpamVerdicts(ctx context.Context) error {
	var marker string
	err := a.db.QueryRowContext(ctx, `SELECT value FROM system_settings WHERE key=?`, spamVerdictBackfillMarker).Scan(&marker)
	if err == nil && marker == "v1" {
		return nil
	}
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	rows, err := a.db.QueryContext(ctx, `SELECT m.id,m.mailbox_id,m.raw_path FROM messages m JOIN folders f ON f.id=m.folder_id
		WHERE f.role='spam' AND m.mailbox_id IS NOT NULL AND m.raw_path<>''`)
	if err != nil {
		return err
	}
	type spamRow struct {
		id, mailboxID, rawPath string
	}
	var pending []spamRow
	for rows.Next() {
		var item spamRow
		if err := rows.Scan(&item.id, &item.mailboxID, &item.rawPath); err != nil {
			rows.Close()
			return err
		}
		pending = append(pending, item)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return err
	}
	rows.Close()
	recorded := 0
	var recordErr error
	for _, item := range pending {
		raw, readErr := os.ReadFile(item.rawPath)
		if readErr != nil {
			continue
		}
		msg, parseErr := mail.ReadMessage(bytes.NewReader(raw))
		if parseErr != nil {
			continue
		}
		if !messageJudgedSpamHeader(msg.Header.Get("X-Spam-Status")) {
			continue
		}
		if err := a.recordSpamInterception(ctx, item.id, item.mailboxID, spamReasonRspamd); err != nil {
			recordErr = err
			continue
		}
		recorded++
	}
	if a.log != nil && recorded > 0 {
		a.log.Info("recorded historical spam verdicts", "messages", recorded)
	}
	if recordErr != nil {
		// 不写标记：下次启动会重试失败的行，已成功的行由唯一索引去重。
		return fmt.Errorf("record historical spam verdicts: %w", recordErr)
	}
	now := a.now().UTC().Format(time.RFC3339Nano)
	_, err = a.db.ExecContext(ctx, `INSERT INTO system_settings(key,value,updated_at) VALUES(?,?,?) ON CONFLICT(key) DO UPDATE SET value=excluded.value,updated_at=excluded.updated_at`,
		spamVerdictBackfillMarker, "v1", now)
	return err
}
