package app

import (
	"bytes"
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
// 只重读原文里真的含 data:image 的信，避免全库重新解析 MIME；解析失败或文件
// 已被清理的邮件跳过，不覆盖已经正确的正文。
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
		id, rawPath string
	}
	now := a.now().UTC().Format(time.RFC3339Nano)
	updated := 0
	lastID := ""
	for {
		rows, err := a.db.QueryContext(ctx, `SELECT id,raw_path FROM messages
			WHERE raw_path<>'' AND body_html<>'' AND id>? ORDER BY id LIMIT ?`, lastID, dataURIImageMigrationBatchSize)
		if err != nil {
			return err
		}
		batch := make([]pendingMessage, 0, dataURIImageMigrationBatchSize)
		for rows.Next() {
			var item pendingMessage
			if err := rows.Scan(&item.id, &item.rawPath); err != nil {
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
			raw, readErr := os.ReadFile(item.rawPath)
			if readErr != nil || !bytes.Contains(bytes.ToLower(raw), []byte("data:image/")) {
				continue
			}
			parsed, _, parseErr := a.parseMaildirMessage(raw, "")
			if parseErr != nil || strings.TrimSpace(parsed.BodyHTML) == "" {
				continue
			}
			if _, err := a.db.ExecContext(ctx, `UPDATE messages SET body_html=?,updated_at=? WHERE id=?`, parsed.BodyHTML, now, item.id); err != nil {
				return err
			}
			updated++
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

func (a *App) markDataURIImageBodiesRebuilt(ctx context.Context) error {
	now := a.now().UTC().Format(time.RFC3339Nano)
	_, err := a.db.ExecContext(ctx, `INSERT INTO system_settings(key,value,updated_at) VALUES(?,?,?) ON CONFLICT(key) DO UPDATE SET value=excluded.value,updated_at=excluded.updated_at`,
		dataURIImageBodiesRebuilt, "v1", now)
	return err
}
