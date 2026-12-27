package app

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"strings"
	"time"
)

// dataURIImageBodiesRebuilt 标记：存量邮件重新过一遍清洗规则只需要做一次。
// 新邮件在入库时就走新策略，不依赖这张表。
const dataURIImageBodiesRebuilt = "dataURIImageBodiesRebuilt"

const dataURIImageMigrationBatchSize = 100

// rebuildDataURIImageBodies 修复「旧清洗规则把 data: 内联图当外链删掉」的存量邮件。
// 传输编码可能隐藏 data:image。只在清洗后的 HTML 确实包含图片时更新。
func (a *App) rebuildDataURIImageBodies(ctx context.Context) error {
	var marker string
	err := a.db.QueryRowContext(ctx, `SELECT value FROM system_settings WHERE key=?`, dataURIImageBodiesRebuilt).Scan(&marker)
	if err == nil && marker == "v1" {
		return nil
	}
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	type pendingMessage struct {
		id, rawPath, updatedAt string
	}
	now := a.now().UTC().Format(time.RFC3339Nano)
	updated := 0
	lastID := ""
	for {
		rows, err := a.db.QueryContext(ctx, `SELECT id,raw_path,updated_at FROM messages
			WHERE raw_path<>'' AND id>? ORDER BY id LIMIT ?`, lastID, dataURIImageMigrationBatchSize)
		if err != nil {
			return err
		}
		batch := make([]pendingMessage, 0, dataURIImageMigrationBatchSize)
		for rows.Next() {
			var item pendingMessage
			if err := rows.Scan(&item.id, &item.rawPath, &item.updatedAt); err != nil {
				rows.Close()
				return err
			}
			batch = append(batch, item)
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return err
		}
		rows.Close()
		if len(batch) == 0 {
			break
		}
		for _, item := range batch {
			lastID = item.id
			raw, readErr := a.readDataURIMigrationRaw(item.rawPath)
			if readErr != nil {
				// 单封原件缺失可跳过。挂载未就绪时留待下一次启动，不能写完成标记。
				if info, err := os.Stat(a.config().MaildirRoot); err != nil || !info.IsDir() {
					return nil
				}
				continue
			}
			if !containsFoldBytes(raw, []byte("text/html")) {
				continue
			}
			parsed, _, parseErr := a.parseMaildirMessage(raw, "")
			if parseErr != nil || !containsFoldBytes([]byte(parsed.BodyHTML), []byte(`src="data:image/`)) {
				continue
			}
			// 按 UTF-8 字节差更新配额及大小检索，保留纯文本和附件的计费。
			// 读取原文期间若有新版本，不能用旧文件覆盖它。
			result, err := a.db.ExecContext(ctx, `UPDATE messages SET body_html=?,updated_at=?,
 size_bytes=MAX(0,size_bytes-length(CAST(body_html AS BLOB)))+?
 WHERE id=? AND raw_path=? AND updated_at=? AND body_html<>?`, parsed.BodyHTML, now, len(parsed.BodyHTML), item.id, item.rawPath, item.updatedAt, parsed.BodyHTML)
			if err != nil {
				return err
			}
			n, err := result.RowsAffected()
			if err != nil {
				return err
			}
			updated += int(n)
		}
		if len(batch) < dataURIImageMigrationBatchSize {
			break
		}
	}
	if updated > 0 && a.log != nil {
		a.log.Info("rebuilt message bodies with inline data URI images", "messages", updated)
	}
	return a.markDataURIImageBodiesRebuilt(ctx)
}

// Migration input comes from persisted database paths. Keep it under the
// configured Maildir root and use os.Root so a symlink cannot escape the root.
func (a *App) readDataURIMigrationRaw(rawPath string) ([]byte, error) {
	rootPath := strings.TrimSpace(a.config().MaildirRoot)
	rel, ok, err := pathRelUnderRoot(rootPath, rawPath)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, errMaildirPathOutsideRoot
	}
	root, err := os.OpenRoot(rootPath)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	return readMaildirRawMessage(root, rel, maxMaildirRawMessageBytes)
}

func (a *App) markDataURIImageBodiesRebuilt(ctx context.Context) error {
	now := a.now().UTC().Format(time.RFC3339Nano)
	_, err := a.db.ExecContext(ctx, `INSERT INTO system_settings(key,value,updated_at) VALUES(?,?,?) ON CONFLICT(key) DO UPDATE SET value=excluded.value,updated_at=excluded.updated_at`,
		dataURIImageBodiesRebuilt, "v1", now)
	return err
}
