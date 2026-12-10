package app

import "strings"

// SQL 生成默认面向 SQLite；native 备份恢复等入口仍会传入 MySQL / PostgreSQL，
// 因此 INSERT IGNORE 与保留字列名需要按方言分别生成。

func insertIgnoreSQL(driver, insert, conflictTarget string) string {
	switch driver {
	case databaseDriverMySQL:
		return strings.Replace(insert, "INSERT INTO", "INSERT IGNORE INTO", 1)
	case databaseDriverPostgres:
		return insert + " ON CONFLICT " + conflictTarget + " DO NOTHING"
	default:
		return strings.Replace(insert, "INSERT INTO", "INSERT OR IGNORE INTO", 1)
	}
}

func upsertSQL(_, insert, conflictTarget, update, _ string) string {
	return insert + " ON CONFLICT " + conflictTarget + " DO UPDATE SET " + update
}

// scalarMaxSQL 在 SQLite 里是 MAX(a,b)，不再需要 GREATEST。
func scalarMaxSQL(_, left, right string) string {
	return "MAX(" + left + "," + right + ")"
}

func permissionGroupRenameSQL(_ string) string {
	return `UPDATE permission_groups SET name=name || ' (' || id || ')' WHERE name=? AND id<>?`
}

func permissionGroupSystemColumnSQL(driver string) string {
	switch driver {
	case databaseDriverMySQL:
		return "`system`"
	case databaseDriverPostgres:
		return `"system"`
	default:
		return "system"
	}
}

func keyColumnSQL(driver string) string {
	switch driver {
	case databaseDriverMySQL:
		return "`key`"
	case databaseDriverPostgres:
		return `"key"`
	default:
		return "key"
	}
}

func apiTokenLastUsedUpdateSQL(_ string) string {
	// SQLite 把时间存成文本，直接字符串比较对 RFC3339 不可靠，统一用 julianday。
	return `UPDATE api_tokens SET last_used_at=?
		WHERE id=? AND (last_used_at IS NULL OR julianday(last_used_at) < julianday(?))`
}

// lockUserQuotaRowSQL 用一个空写把事务提升为写事务，串行化「先计数再插入」。
// SQLite 没有行级锁和 FOR UPDATE，这是它唯一的做法。
func lockUserQuotaRowSQL(_ string) string {
	return `UPDATE users SET updated_at=updated_at WHERE id=?`
}
