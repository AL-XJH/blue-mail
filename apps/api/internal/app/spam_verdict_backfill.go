package app

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"net/mail"
	"os"
	"strings"
	"time"
)

// spamVerdictBackfillMarker 记录历史邮件回填版本。已删除的原文文件会跳过，
// 其他读取故障会保留旧版本标记并在下次启动重试。
const spamVerdictBackfillMarker = "spamVerdictBackfill"
const spamVerdictBackfillVersion = "v2"
const spamVerdictBackfillBatchSize = 500
const spamVerdictBackfillHeaderLimit = 1 << 20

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
// 只扫 role='spam' 的文件夹：范围小，而且不会把用户手工归档的信误算进来；
// 判定仍以原文 X-Spam-Status 为准，手动拖进垃圾箱的邮件不会被计入。
// 分页并只解析邮件头，避免启动时一次性加载全部邮件和正文。
func (a *App) backfillSpamVerdicts(ctx context.Context) error {
	var marker string
	err := a.db.QueryRowContext(ctx, `SELECT value FROM system_settings WHERE key=?`, spamVerdictBackfillMarker).Scan(&marker)
	if err == nil && marker == spamVerdictBackfillVersion {
		return nil
	}
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	var recorded int64
	var recordErr error
	recordFailure := func(err error) {
		if recordErr == nil {
			recordErr = err
		}
	}
	lastID := ""
	for {
		rows, err := a.db.QueryContext(ctx, `SELECT m.id,m.raw_path FROM messages m JOIN folders f ON f.id=m.folder_id
			WHERE f.role='spam' AND m.mailbox_id IS NOT NULL AND m.raw_path<>'' AND m.id>?
			AND NOT EXISTS (SELECT 1 FROM spam_interceptions s WHERE s.message_id=m.id AND s.reason=?)
   ORDER BY m.id LIMIT ?`, lastID, spamReasonRspamd, spamVerdictBackfillBatchSize)
		if err != nil {
			return err
		}
		pending := make([]spamBackfillRow, 0, spamVerdictBackfillBatchSize)
		for rows.Next() {
			var item spamBackfillRow
			if err := rows.Scan(&item.id, &item.rawPath); err != nil {
				rows.Close()
				return err
			}
			pending = append(pending, item)
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return err
		}
		if err := rows.Close(); err != nil {
			return err
		}
		if len(pending) == 0 {
			break
		}
		lastID = pending[len(pending)-1].id
		matches := pending[:0]
		for _, item := range pending {
			if err := ctx.Err(); err != nil {
				return err
			}
			file, err := os.Open(item.rawPath)
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			if err != nil {
				recordFailure(fmt.Errorf("open spam message %s: %w", item.id, err))
				continue
			}
			msg, parseErr := mail.ReadMessage(io.LimitReader(file, spamVerdictBackfillHeaderLimit))
			closeErr := file.Close()
			if parseErr != nil {
				var pathErr *os.PathError
				if errors.As(parseErr, &pathErr) {
					recordFailure(fmt.Errorf("read spam message %s: %w", item.id, parseErr))
				}
				if closeErr != nil {
					recordFailure(fmt.Errorf("close spam message %s: %w", item.id, closeErr))
				}
				continue
			}
			if closeErr != nil {
				recordFailure(fmt.Errorf("close spam message %s: %w", item.id, closeErr))
			}
			if !messageJudgedSpamHeader(msg.Header.Get("X-Spam-Status")) {
				continue
			}
			matches = append(matches, item)
		}
		// 读文件期间不持有写锁。每行绑定三个参数，给旧版 SQLite 的变量上限留余量。
		for len(matches) > 0 {
			size := min(len(matches), 300)
			n, err := a.insertSpamBackfillBatch(ctx, matches[:size])
			if err != nil {
				recordFailure(err)
			}
			recorded += n
			matches = matches[size:]
		}
		if len(pending) < spamVerdictBackfillBatchSize {
			break
		}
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
		spamVerdictBackfillMarker, spamVerdictBackfillVersion, now)
	return err
}

type spamBackfillRow struct{ id, rawPath string }

// 写入时复核邮件仍在垃圾箱且原文路径未变，并从当前邮箱取归属。
func (a *App) insertSpamBackfillBatch(ctx context.Context, batch []spamBackfillRow) (int64, error) {
	args := make([]any, 0, 3*len(batch)+2)
	for _, item := range batch {
		args = append(args, item.id, item.rawPath, newID("spam"))
	}
	args = append(args, spamReasonRspamd, a.now().UTC().Format(time.RFC3339Nano))
	values := strings.TrimSuffix(strings.Repeat("(?,?,?),", len(batch)), ",")
	result, err := a.db.ExecContext(ctx, `WITH hits(message_id,raw_path,id) AS (VALUES `+values+`)
 INSERT INTO spam_interceptions(id,user_id,mailbox_id,message_id,from_addr,reason,created_at)
 SELECT h.id,mb.user_id,m.mailbox_id,m.id,COALESCE(m.from_addr,''),?,?
 FROM hits h JOIN messages m ON m.id=h.message_id AND m.raw_path=h.raw_path
 JOIN mailboxes mb ON mb.id=m.mailbox_id JOIN folders f ON f.id=m.folder_id
 WHERE f.role='spam' ON CONFLICT(message_id,reason) DO NOTHING`, args...)
	if err != nil {
		return 0, err
	}
	return result.RowsAffected()
}
