package install

import (
	"context"
	"database/sql"
	"net/url"
	"os"
	"path/filepath"
	"strings"

	"lanqin-email-api/internal/backup"
)

// VerifySQLiteInstalled is an offline, read-only post-switch check. The caller
// must have stopped every deployment writer and retain the independently
// recorded plan digest; this function never starts App.New or migrates data.
func VerifySQLiteInstalled(ctx context.Context, journal string, targets Targets, planSHA256, sourceReportSHA256, databaseSHA256 string) error {
	if err := verifySQLiteCurrent(ctx, journal, targets, planSHA256, false); err != nil {
		return err
	}
	_, err := verifyInstalledPayload(ctx, journal, targets, "sqlite", sourceReportSHA256, planSHA256, databaseSHA256, backup.DefaultLimits())
	return err
}

// VerifySQLiteRuntime is for an already committed deployment that may have
// accepted new mail. It verifies current integrity and immutable transaction/
// plan identity, not equality with the old archive or replay of its rows.
func VerifySQLiteRuntime(ctx context.Context, journal string, targets Targets, planSHA256 string) error {
	return verifySQLiteCurrent(ctx, journal, targets, planSHA256, true)
}

func verifySQLiteCurrent(ctx context.Context, journal string, targets Targets, planSHA256 string, committed bool) error {
	if _, err := VerifyCommitted(ctx, journal, targets); err != nil {
		return err
	}
	if _, err := VerifyPlanTransaction(ctx, journal, targets, planSHA256); err != nil {
		return err
	}
	database := filepath.Join(targets.Data, "lanqin.db")
	before, err := pinnedInfo(database, false)
	if err != nil || !before.Mode().IsRegular() {
		return ErrSwitchUnsafe
	}
	for _, suffix := range []string{"-wal", "-shm", "-journal"} {
		if !committed && requireAbsent(database+suffix) != nil {
			return ErrSwitchUnsafe
		}
		if committed {
			if stat, err := os.Lstat(database + suffix); err == nil && !stat.Mode().IsRegular() || err != nil && !os.IsNotExist(err) {
				return ErrSwitchUnsafe
			}
		}
	}
	name := filepath.ToSlash(database)
	if !strings.HasPrefix(name, "/") {
		name = "/" + name
	}
	u := url.URL{Scheme: "file", Path: name, RawQuery: "mode=ro&_pragma=trusted_schema(OFF)&_pragma=busy_timeout(100)"}
	db, err := sql.Open("sqlite", u.String())
	if err != nil {
		return ErrSwitchUnsafe
	}
	db.SetMaxOpenConns(1)
	// integrity_check 是 quick_check 的严格超集，这里只需额外校验外键，避免重复全扫。
	checkErr := checkForeignKeys(ctx, db)
	var ftsTables []string
	if checkErr == nil {
		checkErr = checkIntegrity(ctx, db)
	}
	if checkErr == nil {
		ftsTables, checkErr = ftsIntegrityTables(ctx, db)
	}
	if checkErr == nil {
		checkErr = checkTriggers(ctx, db)
	}
	closeErr := db.Close()
	if checkErr == nil && closeErr == nil {
		checkErr = checkFTSIndexes(ctx, database, ftsTables)
	}
	if checkErr != nil || closeErr != nil {
		return ErrSwitchUnsafe
	}
	after, err := pinnedInfo(database, false)
	if err != nil || !os.SameFile(before, after) || before.Size() != after.Size() || !before.ModTime().Equal(after.ModTime()) {
		return ErrSwitchUnsafe
	}
	for _, suffix := range []string{"-wal", "-shm", "-journal"} {
		if !committed && requireAbsent(database+suffix) != nil {
			return ErrSwitchUnsafe
		}
	}
	if _, err := VerifyCommitted(ctx, journal, targets); err != nil {
		return err
	}
	_, err = VerifyPlanTransaction(ctx, journal, targets, planSHA256)
	return err
}

// checkIntegrity 是安装后的最后一关。quick_check 只检查 b-tree 结构，不校验
// UNIQUE 约束，也不比对索引项与表内容；必须再由 integrity_check 覆盖这两类
// 损坏，否则唯一索引或普通索引坏了仍会被报成安装完好。
func checkIntegrity(ctx context.Context, db *sql.DB) error {
	var result string
	if err := db.QueryRowContext(ctx, "PRAGMA integrity_check").Scan(&result); err != nil || result != "ok" {
		return errInvalid
	}
	return nil
}

// ftsIntegrityTables 只返回可以在安装文件上安全执行 integrity-check 的 FTS5
// 表。WAL 模式的库即使当前没有侧车，可写连接执行该命令也会新建 -wal/-shm，
// 与“校验不得改动安装文件”的要求冲突；只有 delete 回滚日志模式的离线快照
// 才能保证命令不落盘。
func ftsIntegrityTables(ctx context.Context, db *sql.DB) ([]string, error) {
	var journal string
	if err := db.QueryRowContext(ctx, "PRAGMA journal_mode").Scan(&journal); err != nil {
		return nil, errInvalid
	}
	if !strings.EqualFold(journal, "delete") {
		return nil, nil
	}
	rows, err := db.QueryContext(ctx, `SELECT name FROM sqlite_schema WHERE type='table' AND sql LIKE '%USING fts5%'`)
	if err != nil {
		return nil, errInvalid
	}
	defer rows.Close()
	var names []string
	for rows.Next() {
		var name string
		if rows.Scan(&name) != nil {
			return nil, errInvalid
		}
		names = append(names, name)
	}
	if rows.Err() != nil {
		return nil, errInvalid
	}
	return names, nil
}

// checkFTSIndexes 让 FTS5 模块自己验证虚拟表。FTS5 的索引存在不透明的 shadow
// 表 blob 里，quick_check/integrity_check 都看不到内容，只有模块的
// integrity-check 命令能发现索引损坏。该命令只能由可写连接执行（命令本身
// 不落盘），因此在没有 WAL/回滚日志侧车、短开连接不会触发 checkpoint 时才跑；
// 有活跃侧车时宁可跳过，也不改写正在使用的数据库。
func checkFTSIndexes(ctx context.Context, database string, tables []string) (result error) {
	if len(tables) == 0 {
		return nil
	}
	for _, suffix := range []string{"-wal", "-shm", "-journal"} {
		if _, err := os.Lstat(database + suffix); err == nil || !os.IsNotExist(err) {
			return nil
		}
	}
	name := filepath.ToSlash(database)
	if !strings.HasPrefix(name, "/") {
		name = "/" + name
	}
	u := url.URL{Scheme: "file", Path: name, RawQuery: "mode=rw&_pragma=trusted_schema(OFF)&_pragma=busy_timeout(100)"}
	db, err := sql.Open("sqlite", u.String())
	if err != nil {
		return errInvalid
	}
	db.SetMaxOpenConns(1)
	defer func() {
		if err := db.Close(); err != nil && result == nil {
			result = errInvalid
		}
	}()
	for _, table := range tables {
		quoted := `"` + strings.ReplaceAll(table, `"`, `""`) + `"`
		if _, err := db.ExecContext(ctx, "INSERT INTO "+quoted+"("+quoted+") VALUES('integrity-check')"); err != nil {
			return errInvalid
		}
	}
	// 命令本不该落盘；一旦出现侧车，说明发生了预期外的写入，不能放行。
	for _, suffix := range []string{"-wal", "-shm", "-journal"} {
		if _, err := os.Lstat(database + suffix); err == nil || !os.IsNotExist(err) {
			return errInvalid
		}
	}
	return nil
}
