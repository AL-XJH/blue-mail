package app

import (
	"bufio"
	"bytes"
	"context"
	"database/sql"
	"errors"
	"io"
	"net/textproto"
	"os"
	"path/filepath"
	"strings"
)

const replyToHeaderLimit = 64 << 10

var (
	errReplyToHeaderTooLarge    = errors.New("mail header exceeds reply-to backfill limit")
	errMaildirPathOutsideRoot   = errors.New("maildir path outside root")
	errMaildirMessageNotRegular = errors.New("maildir message is not a regular file")
)

const (
	replyToFailureMissing         = "missing"
	replyToFailurePermission      = "permission"
	replyToFailureOutsideRoot     = "outside_root"
	replyToFailureNotRegular      = "not_regular"
	replyToFailureUnreadable      = "unreadable"
	replyToFailureHeaderMalformed = "header_malformed"
	replyToFailureHeaderTooLarge  = "header_too_large"
)

var replyToBackfillFailureReasons = []string{
	replyToFailureMissing,
	replyToFailurePermission,
	replyToFailureOutsideRoot,
	replyToFailureNotRegular,
	replyToFailureUnreadable,
	replyToFailureHeaderMalformed,
	replyToFailureHeaderTooLarge,
}

// persistedMaildirRoot returns the maildir root saved in system_settings.
// Startup migrations run before loadPersistedSystemSettings, so a root changed
// from the admin UI must not lose to the stale env/default value: repairs
// would then treat every real message path as "outside the maildir" and skip
// the whole batch while still writing their once-only markers.
func (a *App) persistedMaildirRoot(ctx context.Context) string {
	configured := strings.TrimSpace(a.config().MaildirRoot)
	var value string
	err := a.db.QueryRowContext(ctx, `SELECT value FROM system_settings WHERE key='maildirRoot'`).Scan(&value)
	if err != nil {
		if !errors.Is(err, sql.ErrNoRows) && a.log != nil {
			a.log.Warn("read persisted maildir root", "error", err)
		}
		return configured
	}
	if value = strings.TrimSpace(value); value != "" {
		return value
	}
	return configured
}

// applyPersistedMaildirRoot makes maildir-dependent startup repairs use the
// same root the app will use once settings are loaded.
func (a *App) applyPersistedMaildirRoot(ctx context.Context) {
	root := a.persistedMaildirRoot(ctx)
	if root == "" || root == strings.TrimSpace(a.config().MaildirRoot) {
		return
	}
	a.updateConfig(func(cfg *Config) { cfg.MaildirRoot = root })
}

const pendingReplyTo = `reply_to='' AND raw_path<>'' AND reply_to_checked_path<>raw_path`
const pendingReplyToPage = `SELECT id,raw_path FROM messages WHERE ` + pendingReplyTo + ` AND id>? ORDER BY id LIMIT 100`

// backfillMessageReplyTo repairs historical rows without reading message bodies.
// Missing/unreadable files and paths outside the current root are retried on the
// next startup (a missing mount or a misconfigured root must not hide real mail
// behind a once-only marker). Successful reads without Reply-To and permanently
// malformed/oversized headers are remembered against their raw_path; filled rows
// are skipped. Every failure reason is logged so slow startups are diagnosable.
func (a *App) backfillMessageReplyTo(ctx context.Context) error {
	// 补列和搬迁旧标记只动数据库，与 maildir 是否启用无关：即使 root 为空也
	// 必须执行，否则旧版「一封邮件一行 system_settings」的标记永远清不掉，
	// 启动时 loadPersistedSystemSettings 仍会被这堆行拖慢。
	if err := a.ensureTableColumn(ctx, "messages", "reply_to_checked_path", `ALTER TABLE messages ADD COLUMN reply_to_checked_path TEXT NOT NULL DEFAULT ''`); err != nil {
		return err
	}
	if err := a.migrateReplyToHeaderMarkers(ctx); err != nil {
		return err
	}
	rootPath := strings.TrimSpace(a.config().MaildirRoot)
	if rootPath == "" {
		return nil
	}

	root, err := os.OpenRoot(rootPath)
	if err != nil {
		if a.log != nil {
			a.log.Warn("reply-to backfill deferred: maildir root unavailable", "error", err)
		}
		return nil
	}
	defer root.Close()
	rootAbs, err := filepath.Abs(rootPath)
	if err != nil {
		return err
	}

	// 已检查的邮件无需再回表比较路径。原件改名或迁移后，路径不一致的
	// 行会重新进入部分索引，仍能按 ID 分页重试。只在启用 Maildir 时建索引。
	if _, err := a.db.ExecContext(ctx, `CREATE INDEX IF NOT EXISTS idx_messages_pending_reply_to ON messages(id) WHERE `+pendingReplyTo); err != nil {
		return err
	}
	type candidate struct{ id, path string }
	lastID := ""
	var updated, skipped, markedFailed int64
	failures := map[string]int64{}
	logged := map[string]int{}
	// 只抽样打印单条失败，避免大表启动时刷爆日志；结尾再按原因输出计数。
	noteFailure := func(reason string, item candidate, err error) {
		failures[reason]++
		if a.log == nil || logged[reason] >= 3 {
			return
		}
		logged[reason]++
		a.log.Warn("reply-to backfill skipped message", "reason", reason, "id", item.id, "path", item.path, "error", err)
	}
	for {
		rows, err := a.db.QueryContext(ctx, pendingReplyToPage, lastID)
		if err != nil {
			return err
		}
		items := make([]candidate, 0, 100)
		for rows.Next() {
			var item candidate
			if err := rows.Scan(&item.id, &item.path); err != nil {
				rows.Close()
				return err
			}
			items = append(items, item)
		}
		err = rows.Err()
		closeErr := rows.Close()
		if err != nil {
			return err
		}
		if closeErr != nil {
			return closeErr
		}
		if len(items) == 0 {
			break
		}
		lastID = items[len(items)-1].id
		updates := make([]replyToBackfillUpdate, 0, len(items))
		for _, item := range items {
			if err := ctx.Err(); err != nil {
				return err
			}
			header, err := a.replyToRawHeader(root, rootAbs, item.path)
			if err != nil {
				reason, permanent := replyToBackfillFailure(err)
				noteFailure(reason, item, err)
				if !permanent {
					skipped++
					continue
				}
				// 头永久损坏或超限：写 checked 标记，避免每次启动重复读取同一封邮件。
				markedFailed++
				updates = append(updates, replyToBackfillUpdate{id: item.id, path: item.path})
				continue
			}
			replyTo := strings.TrimSpace(header.Get("Reply-To"))
			updates = append(updates, replyToBackfillUpdate{id: item.id, path: item.path, replyTo: validUTF8(replyTo)})
		}
		n, err := a.applyReplyToBackfillUpdates(ctx, updates)
		if err != nil {
			return err
		}
		updated += n
	}
	if a.log != nil && (updated > 0 || skipped > 0 || markedFailed > 0) {
		a.log.Info("reply-to backfill", "updated", updated, "deferred", skipped, "marked_failed", markedFailed)
	}
	if a.log != nil {
		for _, reason := range replyToBackfillFailureReasons {
			if n := failures[reason]; n > 0 {
				a.log.Warn("reply-to backfill failures", "reason", reason, "count", n)
			}
		}
	}
	return nil
}

// applyReplyToBackfillUpdates 把一个候选页的标记与回填写入合并进同一个事务。
// 逐条 autocommit 在 synchronous=FULL 下每条都要 fsync，大表首次升级会把启动拖到不可接受。
func (a *App) applyReplyToBackfillUpdates(ctx context.Context, updates []replyToBackfillUpdate) (int64, error) {
	if len(updates) == 0 {
		return 0, nil
	}
	tx, err := a.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	var updated int64
	for _, u := range updates {
		if u.replyTo == "" {
			// Only a successfully parsed header (or a permanently broken one) may be
			// marked checked. Tie the marker to raw_path so replacing/moving the file
			// permits a retry.
			if _, err := tx.ExecContext(ctx, `UPDATE messages SET reply_to_checked_path=? WHERE id=? AND raw_path=? AND reply_to=''`, u.path, u.id, u.path); err != nil {
				return 0, err
			}
			continue
		}
		res, err := tx.ExecContext(ctx, `UPDATE messages SET reply_to=? WHERE id=? AND raw_path=? AND reply_to=''`, u.replyTo, u.id, u.path)
		if err != nil {
			return 0, err
		}
		n, err := res.RowsAffected()
		if err != nil {
			return 0, err
		}
		updated += n
	}
	if err := tx.Commit(); err != nil {
		return 0, err
	}
	return updated, nil
}

type replyToBackfillUpdate struct {
	id, path, replyTo string
}

// replyToBackfillFailure 区分可重试的读取失败与永久损坏的头。
// 只有永久失败才允许写 checked 标记：一次挂载缺失或 root 配错不能把整批真实邮件永久跳过。
func replyToBackfillFailure(err error) (string, bool) {
	switch {
	case errors.Is(err, errReplyToHeaderTooLarge):
		return replyToFailureHeaderTooLarge, true
	case errors.Is(err, io.ErrUnexpectedEOF):
		// Maildir 以 tmp→rename 原子落盘，没有结尾空行的头（含空文件）是损坏
		// 文件而不是暂时读不到；按永久失败打标记，避免每次启动重读。
		return replyToFailureHeaderMalformed, true
	case errors.Is(err, os.ErrNotExist):
		return replyToFailureMissing, false
	case errors.Is(err, os.ErrPermission):
		return replyToFailurePermission, false
	case errors.Is(err, errMaildirPathOutsideRoot):
		return replyToFailureOutsideRoot, false
	case errors.Is(err, errMaildirMessageNotRegular):
		return replyToFailureNotRegular, false
	}
	var protocolErr textproto.ProtocolError
	if errors.As(err, &protocolErr) {
		return replyToFailureHeaderMalformed, true
	}
	return replyToFailureUnreadable, false
}

// maildirRootEscape 识别 os.Root 因路径（通常是符号链接）逃逸根目录而返回的错误。
// os.Root 没有导出对应的哨兵值，只能匹配其稳定的错误文本；映射成
// errMaildirPathOutsideRoot 才能和前面的词法包含检查归入同一个失败原因。
func maildirRootEscape(err error) bool {
	var pathErr *os.PathError
	if !errors.As(err, &pathErr) || pathErr.Err == nil {
		return false
	}
	return strings.Contains(pathErr.Err.Error(), "path escapes from parent")
}

func (a *App) replyToRawHeader(root *os.Root, rootAbs, path string) (textproto.MIMEHeader, error) {
	rel, ok, err := pathRelUnderRoot(rootAbs, path)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, errMaildirPathOutsideRoot
	}
	// Root also prevents a symlink inside Maildir from escaping the allowed root.
	// Open first and verify the opened handle: stat-then-open leaves a window in
	// which the path can be swapped for a FIFO, and a blocking open in the startup
	// migration would hang the process. openMaildirMessage adds O_NONBLOCK on unix.
	file, err := openMaildirMessage(root, rel)
	if err != nil {
		if maildirRootEscape(err) {
			return nil, errMaildirPathOutsideRoot
		}
		return nil, err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, errMaildirMessageNotRegular
	}
	return readReplyToHeader(file)
}

func readReplyToHeader(source io.Reader) (textproto.MIMEHeader, error) {
	reader := bufio.NewReader(io.LimitReader(source, replyToHeaderLimit+1))
	var header bytes.Buffer
	for {
		line, err := reader.ReadString('\n')
		if header.Len()+len(line) > replyToHeaderLimit {
			return nil, errReplyToHeaderTooLarge
		}
		header.WriteString(line)
		if err != nil {
			if errors.Is(err, io.EOF) {
				return nil, io.ErrUnexpectedEOF
			}
			return nil, err
		}
		if line == "\r\n" || line == "\n" {
			return textproto.NewReader(bufio.NewReader(bytes.NewReader(header.Bytes()))).ReadMIMEHeader()
		}
	}
}

// migrateReplyToHeaderMarkers 把旧版「一封邮件一行 system_settings」的 Reply-To
// 检查标记搬到 messages.reply_to_checked_path，然后删掉这些行，避免设置表
// 随邮件数无限增长（旧库升级只跑一次，计数为 0 时直接返回）。
func (a *App) migrateReplyToHeaderMarkers(ctx context.Context) error {
	var pending int
	if err := a.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM system_settings WHERE key LIKE 'replyToHeaderChecked:%'`).Scan(&pending); err != nil {
		return err
	}
	if pending == 0 {
		return nil
	}
	if _, err := a.db.ExecContext(ctx, `UPDATE messages SET reply_to_checked_path=(SELECT s.value FROM system_settings s WHERE s.key='replyToHeaderChecked:'||messages.id) WHERE reply_to_checked_path='' AND EXISTS (SELECT 1 FROM system_settings s WHERE s.key='replyToHeaderChecked:'||messages.id AND s.value=messages.raw_path)`); err != nil {
		return err
	}
	if _, err := a.db.ExecContext(ctx, `DELETE FROM system_settings WHERE key LIKE 'replyToHeaderChecked:%'`); err != nil {
		return err
	}
	return nil
}
