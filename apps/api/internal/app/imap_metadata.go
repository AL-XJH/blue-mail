package app

import (
	"context"
	"database/sql"
	"fmt"
	"time"
)

type imapMetadata struct {
	UID    int64
	ModSeq int64
}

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
	if err := a.ensureTableColumn(ctx, "messages", "imap_uid", `ALTER TABLE messages ADD COLUMN imap_uid INTEGER NOT NULL DEFAULT 0`); err != nil {
		return err
	}
	if err := a.ensureTableColumn(ctx, "messages", "imap_modseq", `ALTER TABLE messages ADD COLUMN imap_modseq INTEGER NOT NULL DEFAULT 1`); err != nil {
		return err
	}
	uidValidity, err := a.newUIDValidity(ctx, a.db)
	if err != nil {
		return err
	}
	if _, err := a.db.ExecContext(ctx, `UPDATE folders SET uid_validity=? WHERE uid_validity=0`, uidValidity); err != nil {
		return err
	}
	if _, err := a.db.ExecContext(ctx, `UPDATE folders SET uid_next=1 WHERE uid_next<1`); err != nil {
		return err
	}
	if _, err := a.db.ExecContext(ctx, `UPDATE folders SET highest_modseq=1 WHERE highest_modseq<1`); err != nil {
		return err
	}
	if err := a.backfillIMAPUIDs(ctx); err != nil {
		return err
	}
	_, err = a.db.ExecContext(ctx, `CREATE UNIQUE INDEX IF NOT EXISTS idx_messages_folder_imap_uid ON messages(folder_id, imap_uid) WHERE folder_id IS NOT NULL AND imap_uid > 0`)
	return err
}

func (a *App) migrateFolderSortOrder(ctx context.Context) error {
	if err := a.ensureTableColumn(ctx, "folders", "sort_order", `ALTER TABLE folders ADD COLUMN sort_order INTEGER NOT NULL DEFAULT 0`); err != nil {
		return err
	}
	rows, err := a.db.QueryContext(ctx, `SELECT id FROM folders WHERE lower(name) NOT IN ('inbox','sent','drafts','archive','spam','trash') ORDER BY mailbox_id, created_at, name, id`)
	if err != nil {
		return err
	}
	var folderIDs []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return err
		}
		folderIDs = append(folderIDs, id)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return err
	}
	rows.Close()
	order := customFolderDefaultSortOrderBase + 1
	for _, id := range folderIDs {
		if _, err := a.db.ExecContext(ctx, `UPDATE folders SET sort_order=? WHERE id=? AND sort_order=0`, order, id); err != nil {
			return err
		}
		order++
	}
	return nil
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
	rows, err := a.db.QueryContext(ctx, `SELECT id FROM folders ORDER BY created_at,id`)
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
	rows, err := a.db.QueryContext(ctx, `SELECT id FROM messages WHERE folder_id=? AND imap_uid=0 ORDER BY created_at,id`, folderID)
	if err != nil {
		return err
	}
	var messageIDs []string
	for rows.Next() {
		var messageID string
		if err := rows.Scan(&messageID); err != nil {
			rows.Close()
			return err
		}
		messageIDs = append(messageIDs, messageID)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return err
	}
	if err := rows.Close(); err != nil {
		return err
	}
	if len(messageIDs) == 0 {
		return nil
	}
	// 整批回填补在一个事务里：以前每封邮件两条独立语句（各自一次 fsync），
	// 十万封能把启动期拖到几十分钟，中途失败还会留下「已发号、uid_next 已推进」
	// 的半成品，重跑继续跳号。
	tx, err := a.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, messageID := range messageIDs {
		meta, err := a.nextIMAPMetadata(ctx, tx, folderID)
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE messages SET imap_uid=?,imap_modseq=? WHERE id=?`, meta.UID, meta.ModSeq, messageID); err != nil {
			return err
		}
	}
	var maxUID, maxModSeq int64
	if err := tx.QueryRowContext(ctx, `SELECT COALESCE(MAX(imap_uid),0),COALESCE(MAX(imap_modseq),1) FROM messages WHERE folder_id=?`, folderID).Scan(&maxUID, &maxModSeq); err != nil {
		return err
	}
	query := `UPDATE folders SET uid_next=` + scalarMaxSQL(databaseDriverSQLite, "uid_next", "?") + `,highest_modseq=` + scalarMaxSQL(databaseDriverSQLite, "highest_modseq", "?") + ` WHERE id=?`
	if _, err := tx.ExecContext(ctx, query, maxUID+1, maxModSeq, folderID); err != nil {
		return err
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

// imapClampSQL 返回「不小于某值」的 SQLite 写法。两参数 MAX 是标量函数。
func imapClampSQL(_ string, column string, floor int) string {
	return fmt.Sprintf("MAX(%s,%d)", column, floor)
}

// nextIMAPMetadata 领取一个新的 IMAP UID 与 MODSEQ。
//
// 老实现是「读 uid_next → 写回 +1 → 把读到的值写进 messages」三步，外面套一把进程内
// 互斥锁。两个问题：
//  1. 并发路径上仍然可能重复发号（批量删除第一次必然报错）；
//  2. 锁会横在事务中间——事务占着唯一的 SQLite 连接等锁、持锁的协程等连接，互等之后
//     整个进程的数据库连接被永久占死（删文件夹 / 发信事务 + 任意标记已读即可触发）。
//
// 现在用单条 UPDATE ... RETURNING，既不发重号也没有锁。
func (a *App) nextIMAPMetadata(ctx context.Context, db dbExecutor, folderID string) (imapMetadata, error) {
	if folderID == "" {
		return imapMetadata{}, nil
	}
	rowDB, ok := db.(dbQueryer)
	if !ok {
		// 返回零值时调用方会插 imap_uid=0 的行并以为发号成功，之后一批邮件
		// 全都是 UID 0；显式报错。
		return imapMetadata{}, fmt.Errorf("imap metadata: unsupported database handle %T", db)
	}
	var meta imapMetadata
	query := `UPDATE folders SET uid_next=` + imapClampSQL(databaseDriverSQLite, "uid_next", 1) + `+1,` +
		` highest_modseq=` + imapClampSQL(databaseDriverSQLite, "highest_modseq", 0) + `+1` +
		` WHERE id=? RETURNING uid_next-1, highest_modseq`
	if err := rowDB.QueryRowContext(ctx, query, folderID).Scan(&meta.UID, &meta.ModSeq); err != nil {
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
	rowDB, ok := db.(dbQueryer)
	if !ok {
		return 0, fmt.Errorf("imap modseq: unsupported database handle %T", db)
	}
	var next int64
	query := `UPDATE folders SET highest_modseq=` + imapClampSQL(databaseDriverSQLite, "highest_modseq", 0) + `+1 WHERE id=? RETURNING highest_modseq`
	if err := rowDB.QueryRowContext(ctx, query, folderID).Scan(&next); err != nil {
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
