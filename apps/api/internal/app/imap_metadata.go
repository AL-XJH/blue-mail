package app

import (
	"context"
	"database/sql"
	"fmt"
	"math"
	"time"
)

type imapMetadata struct {
	UID    int64
	ModSeq int64
}

const folderUIDValidityIndex = "idx_folders_uid_validity ON folders(uid_validity)"

func (a *App) migrateIMAPMetadata(ctx context.Context) error {
	if err := a.ensureTableColumn(ctx, "folders", "uid_validity", `ALTER TABLE folders ADD COLUMN uid_validity INTEGER NOT NULL DEFAULT 0`); err != nil {
		return err
	}
	if err := a.ensureTableColumn(ctx, "folders", "uid_next", `ALTER TABLE folders ADD COLUMN uid_next INTEGER NOT NULL DEFAULT 1`); err != nil {
		return err
	}
	if err := a.ensureTableColumn(ctx, "folders", "highest_modseq", `ALTER TABLE folders ADD COLUMN highest_modseq INTEGER NOT NULL DEFAULT 1`); err != nil {
		return err
	}
	if _, err := a.db.ExecContext(ctx, "CREATE INDEX IF NOT EXISTS "+folderUIDValidityIndex); err != nil {
		return err
	}
	if err := a.ensureTableColumn(ctx, "messages", "imap_uid", `ALTER TABLE messages ADD COLUMN imap_uid INTEGER NOT NULL DEFAULT 0`); err != nil {
		return err
	}
	if err := a.ensureTableColumn(ctx, "messages", "imap_modseq", `ALTER TABLE messages ADD COLUMN imap_modseq INTEGER NOT NULL DEFAULT 1`); err != nil {
		return err
	}
	if err := a.backfillFolderUIDValidity(ctx); err != nil {
		return err
	}
	if _, err := a.db.ExecContext(ctx, `UPDATE folders SET uid_next=1 WHERE uid_next<1`); err != nil {
		return err
	}
	if _, err := a.db.ExecContext(ctx, `UPDATE folders SET highest_modseq=1 WHERE highest_modseq<1`); err != nil {
		return err
	}
	// 正常启动时索引为空，避免为寻找遗留 UID 逐文件夹扫描所有邮件。
	if _, err := a.db.ExecContext(ctx, `CREATE INDEX IF NOT EXISTS idx_messages_pending_imap_uid ON messages(folder_id,created_at,id) WHERE imap_uid=0 AND folder_id IS NOT NULL`); err != nil {
		return err
	}
	if err := a.migrateIMAPFolderCounters(ctx); err != nil {
		return err
	}
	if err := a.backfillIMAPUIDs(ctx); err != nil {
		return err
	}
	_, err := a.db.ExecContext(ctx, `CREATE UNIQUE INDEX IF NOT EXISTS idx_messages_folder_imap_uid ON messages(folder_id, imap_uid) WHERE folder_id IS NOT NULL AND imap_uid > 0`)
	return err
}

// 完整 UID 的旧文件夹也可能保留落后的计数器。只在版本变化时汇总邮件，
// 修复与标记一起提交；后续启动继续使用零 UID 索引检查待补邮件。
func (a *App) migrateIMAPFolderCounters(ctx context.Context) error {
	const markerKey, version = "imapFolderCounters", "v1"
	var marker string
	err := a.db.QueryRowContext(ctx, `SELECT value FROM system_settings WHERE key=?`, markerKey).Scan(&marker)
	if err == nil && marker == version {
		return nil
	}
	if err != nil && err != sql.ErrNoRows {
		return err
	}
	tx, err := a.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	rows, err := tx.QueryContext(ctx, `SELECT f.id,f.uid_next,f.highest_modseq,MAX(m.imap_uid),MAX(m.imap_modseq)
 FROM folders f JOIN messages m ON m.folder_id=f.id GROUP BY f.id
 HAVING f.uid_next<=MAX(m.imap_uid) OR f.highest_modseq<MAX(m.imap_modseq)`)
	if err != nil {
		return err
	}
	defer rows.Close()
	type repair struct {
		folderID   string
		next, high int64
	}
	var repairs []repair
	for rows.Next() {
		var r repair
		var uid, modseq int64
		if err := rows.Scan(&r.folderID, &r.next, &r.high, &uid, &modseq); err != nil {
			return err
		}
		if uid == math.MaxInt64 {
			return fmt.Errorf("imap metadata overflow in folder %s", r.folderID)
		}
		r.next = max(r.next, uid+1)
		r.high = max(r.high, modseq)
		repairs = append(repairs, r)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if err := rows.Close(); err != nil {
		return err
	}
	for _, r := range repairs {
		result, err := tx.ExecContext(ctx, `UPDATE folders SET uid_next=?,highest_modseq=? WHERE id=?`, r.next, r.high, r.folderID)
		if err != nil {
			return err
		}
		if n, err := result.RowsAffected(); err != nil {
			return err
		} else if n != 1 {
			return fmt.Errorf("imap counter migration: folder %s counters not updated", r.folderID)
		}
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO system_settings(key,value,updated_at) VALUES(?,?,?)
 ON CONFLICT(key) DO UPDATE SET value=excluded.value,updated_at=excluded.updated_at`, markerKey, version, a.now().UTC().Format(time.RFC3339Nano)); err != nil {
		return err
	}
	return tx.Commit()
}

// 正常启动不消耗 UIDVALIDITY。旧库即使没有待补文件夹，也要保存已有的
// 最大值，避免删除后重建同名文件夹时复用它。发号和补值必须同时提交。
func (a *App) backfillFolderUIDValidity(ctx context.Context) error {
	tx, err := a.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var pending, highest, saved int64
	err = tx.QueryRowContext(ctx, `SELECT COUNT(*) FILTER (WHERE uid_validity=0), COALESCE(MAX(uid_validity),0),
 COALESCE((SELECT CAST(value AS INTEGER) FROM system_settings WHERE key='imap.uid_validity'),0) FROM folders`).Scan(&pending, &highest, &saved)
	if err != nil {
		return err
	}
	if pending == 0 && saved >= highest {
		return nil
	}
	validity, err := a.newUIDValidity(ctx, tx)
	if err != nil {
		return err
	}
	if pending > 0 {
		res, err := tx.ExecContext(ctx, `UPDATE folders SET uid_validity=? WHERE uid_validity=0`, validity)
		if err != nil {
			return err
		}
		if n, err := res.RowsAffected(); err != nil {
			return err
		} else if n != pending {
			return fmt.Errorf("imap uid validity: updated %d of %d folders", n, pending)
		}
	}
	return tx.Commit()
}

func (a *App) migrateFolderSortOrder(ctx context.Context) error {
	if err := a.ensureTableColumn(ctx, "folders", "sort_order", `ALTER TABLE folders ADD COLUMN sort_order INTEGER NOT NULL DEFAULT 0`); err != nil {
		return err
	}
	// 正常启动没有待补行时跳过排序。老库按原有全局顺序编号，已有排序的
	// 文件夹也占用序号，但只覆写缺失的行，整批在同一条语句内提交。
	const custom = `lower(name) NOT IN ('inbox','sent','drafts','archive','spam','trash')`
	var pending int
	if err := a.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM folders WHERE sort_order=0 AND `+custom+`)`).Scan(&pending); err != nil {
		return err
	}
	if pending == 0 {
		return nil
	}
	_, err := a.db.ExecContext(ctx, `WITH ranked AS MATERIALIZED (
  SELECT id,ROW_NUMBER() OVER (ORDER BY mailbox_id,created_at,name,id) AS position FROM folders WHERE `+custom+`
 ) UPDATE folders SET sort_order=?+ranked.position FROM ranked
 WHERE folders.id=ranked.id AND folders.sort_order=0`, customFolderDefaultSortOrderBase)
	return err
}

func (a *App) ensureTableColumn(ctx context.Context, table, column, alterSQL string) error {
	columns, err := sqliteTableColumns(ctx, a.db, table)
	if err != nil {
		return err
	}
	if columns[column] {
		return nil
	}
	_, err = a.db.ExecContext(ctx, alterSQL)
	return err
}

func (a *App) backfillIMAPUIDs(ctx context.Context) error {
	rows, err := a.db.QueryContext(ctx, `SELECT id FROM folders WHERE id IN (
 SELECT folder_id FROM messages WHERE imap_uid=0 AND folder_id IS NOT NULL
 ) ORDER BY created_at,id`)
	if err != nil {
		return err
	}
	var folderIDs []string
	for rows.Next() {
		var folderID string
		if err := rows.Scan(&folderID); err != nil {
			rows.Close()
			return err
		}
		folderIDs = append(folderIDs, folderID)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return err
	}
	if err := rows.Close(); err != nil {
		return err
	}
	for _, folderID := range folderIDs {
		if err := a.backfillFolderIMAPUIDs(ctx, folderID); err != nil {
			return err
		}
	}
	return nil
}

func (a *App) backfillFolderIMAPUIDs(ctx context.Context, folderID string) error {
	// 每个文件夹一个事务。旧库的计数器可能落后于已有邮件，也可能因删除
	// 邮件而领先，必须从两者的高水位继续分配，不能重用 UID 或回退 MODSEQ。
	tx, err := a.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var firstUID, lastModSeq, pending int64
	err = tx.QueryRowContext(ctx, `SELECT MAX(f.uid_next,COALESCE(MAX(m.imap_uid),0)+1),
 MAX(f.highest_modseq,COALESCE(MAX(m.imap_modseq),1)), COUNT(*) FILTER (WHERE m.imap_uid=0)
 FROM folders f JOIN messages m ON m.folder_id=f.id WHERE f.id=? GROUP BY f.id`, folderID).Scan(&firstUID, &lastModSeq, &pending)
	if err == sql.ErrNoRows {
		return nil
	}
	if err != nil {
		return err
	}
	if pending == 0 {
		return nil
	}
	if firstUID > math.MaxInt64-pending || lastModSeq > math.MaxInt64-pending {
		return fmt.Errorf("imap metadata overflow in folder %s", folderID)
	}
	result, err := tx.ExecContext(ctx, `WITH pending AS (
 SELECT id,ROW_NUMBER() OVER (ORDER BY created_at,id) AS n FROM messages WHERE folder_id=? AND imap_uid=0
 ) UPDATE messages SET imap_uid=?+pending.n,imap_modseq=?+pending.n
 FROM pending WHERE messages.id=pending.id`, folderID, firstUID-1, lastModSeq)
	if err != nil {
		return err
	}
	if n, err := result.RowsAffected(); err != nil {
		return err
	} else if n != pending {
		return fmt.Errorf("imap backfill in folder %s updated %d of %d messages", folderID, n, pending)
	}
	// 计数器未落库时，下一次投递会重用刚分配的 UID。必须与邮件行一起回滚。
	result, err = tx.ExecContext(ctx, `UPDATE folders SET uid_next=?,highest_modseq=? WHERE id=?`, firstUID+pending, lastModSeq+pending, folderID)
	if err != nil {
		return err
	}
	if n, err := result.RowsAffected(); err != nil {
		return err
	} else if n != 1 {
		return fmt.Errorf("imap backfill: folder %s counters not updated", folderID)
	}
	return tx.Commit()
}

// newUIDValidity 领取一个持久化、严格递增的 UIDVALIDITY。
//
// 只用时间戳或进程内计数器，重启后都会回落到当前秒；同一秒内删除并重建同名
// 文件夹就可能复用旧值，客户端会把新邮件的 UID 当成旧邮件缓存。这里把高水位
// 写进 system_settings，并与 folders 现有最大值比较，重启后仍从库里的值继续
// 递增。db 必须是调用方当前使用的句柄：建邮箱事务里若改用连接池另开连接，
// SQLite 会在事务持锁时互等到超时。
func (a *App) newUIDValidity(ctx context.Context, db dbQueryer) (int64, error) {
	value := a.now().UTC().Unix()
	if value <= 0 {
		value = 1
	}
	query := `INSERT INTO system_settings(key,value,updated_at) VALUES('imap.uid_validity',CAST(MAX(?, (SELECT COALESCE(MAX(uid_validity),0)+1 FROM folders)) AS TEXT),?)
		ON CONFLICT(key) DO UPDATE SET value=CAST(MAX(CAST(value AS INTEGER)+1,CAST(excluded.value AS INTEGER)) AS TEXT),updated_at=excluded.updated_at
		RETURNING CAST(value AS INTEGER)`
	var next int64
	if err := db.QueryRowContext(ctx, query, value, a.now().UTC().Format(time.RFC3339Nano)).Scan(&next); err != nil {
		return 0, fmt.Errorf("imap uid validity: %w", err)
	}
	return next, nil
}

// MySQL lacks UPDATE RETURNING. Read the counters while the UPDATE still
// holds the folder row lock. Message mutations must use their caller's tx.
func updateIMAPCounters(ctx context.Context, db dbExecutor, driver, set, where, columns string, args, dest []any) error {
	update := "UPDATE folders SET " + set + " WHERE " + where
	if driver != databaseDriverMySQL {
		q, ok := db.(dbQueryer)
		if !ok {
			return fmt.Errorf("imap metadata: unsupported database handle %T", db)
		}
		return q.QueryRowContext(ctx, update+" RETURNING "+columns, args...).Scan(dest...)
	}
	tx, ok := db.(*sql.Tx)
	if !ok {
		pool, ok := db.(*sql.DB)
		if !ok {
			return fmt.Errorf("imap metadata: unsupported database handle %T", db)
		}
		var err error
		tx, err = pool.BeginTx(ctx, nil)
		if err != nil {
			return err
		}
		defer tx.Rollback()
	}
	result, err := tx.ExecContext(ctx, update, args...)
	if err != nil {
		return err
	}
	if n, err := result.RowsAffected(); err != nil {
		return err
	} else if n != 1 {
		return sql.ErrNoRows
	}
	if err := tx.QueryRowContext(ctx, "SELECT "+columns+" FROM folders WHERE "+where+" FOR UPDATE", args...).Scan(dest...); err != nil {
		return err
	}
	if _, own := db.(*sql.DB); own {
		return tx.Commit()
	}
	return nil
}

// nextIMAPMetadata 在同一行更新中领取 UID 与 MODSEQ。
func (a *App) nextIMAPMetadata(ctx context.Context, db dbExecutor, mailboxID, folderID string) (imapMetadata, error) {
	if folderID == "" {
		return imapMetadata{}, nil
	}
	driver := a.config().DBDriver
	var meta imapMetadata
	set := "uid_next=" + scalarMaxSQL(driver, "uid_next", "1") + "+1, highest_modseq=" + scalarMaxSQL(driver, "highest_modseq", "0") + "+1"
	if err := updateIMAPCounters(ctx, db, driver, set, "id=? AND mailbox_id=?", "uid_next-1, highest_modseq", []any{folderID, mailboxID}, []any{&meta.UID, &meta.ModSeq}); err != nil {
		return imapMetadata{}, err
	}
	return meta, nil
}

func (a *App) bumpFolderModSeq(ctx context.Context, folderID string) (int64, error) {
	return a.bumpFolderModSeqWithDB(ctx, a.db, folderID)
}

func (a *App) bumpFolderModSeqWithDB(ctx context.Context, db dbExecutor, folderID string) (int64, error) {
	if folderID == "" {
		return 0, nil
	}
	driver := a.config().DBDriver
	var next int64
	set := "highest_modseq=" + scalarMaxSQL(driver, "highest_modseq", "0") + "+1"
	if err := updateIMAPCounters(ctx, db, driver, set, "id=?", "highest_modseq", []any{folderID}, []any{&next}); err != nil {
		// 文件夹行不存在（并发删除）不能返回 0：那会让下一次写入从 0 重新
		// 起算，CONDSTORE 客户端看到的 MODSEQ 回退（RFC 7162 要求单调递增）。
		if err == sql.ErrNoRows {
			return 0, fmt.Errorf("imap modseq: folder %s no longer exists", folderID)
		}
		return 0, err
	}
	if next <= 0 {
		return 0, fmt.Errorf("imap modseq: folder %s returned invalid modseq", folderID)
	}
	return next, nil
}

func (a *App) updateMessageModSeq(ctx context.Context, messageID string, folderID string) (int64, error) {
	if folderID == "" {
		var dbFolderID sql.NullString
		if err := a.db.QueryRowContext(ctx, `SELECT folder_id FROM messages WHERE id=?`, messageID).Scan(&dbFolderID); err != nil {
			return 0, err
		}
		if !dbFolderID.Valid || dbFolderID.String == "" {
			return 0, nil
		}
		folderID = dbFolderID.String
	}
	tx, err := a.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	modSeq, err := a.bumpFolderModSeqWithDB(ctx, tx, folderID)
	if err != nil {
		return 0, err
	}
	res, err := tx.ExecContext(ctx, `UPDATE messages SET imap_modseq=? WHERE id=? AND folder_id=?`, modSeq, messageID, folderID)
	if err != nil {
		return 0, err
	}
	affected, err := res.RowsAffected()
	if err != nil {
		return 0, err
	}
	if affected == 0 {
		return 0, fmt.Errorf("imap modseq: message %s is no longer in folder %s", messageID, folderID)
	}
	if err := tx.Commit(); err != nil {
		return 0, err
	}
	return modSeq, nil
}
