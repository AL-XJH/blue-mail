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

func upsertSQL(driver, insert, conflictTarget, update, mysqlUpdate string) string {
	if driver == databaseDriverMySQL {
		return insert + " ON DUPLICATE KEY UPDATE " + mysqlUpdate
	}
	return insert + " ON CONFLICT " + conflictTarget + " DO UPDATE SET " + update
}

func scalarMaxSQL(driver, left, right string) string {
	if driver == databaseDriverMySQL || driver == databaseDriverPostgres {
		return "GREATEST(" + left + "," + right + ")"
	}
	return "MAX(" + left + "," + right + ")"
}

func permissionGroupRenameSQL(driver string) string {
	if driver == databaseDriverMySQL {
		return `UPDATE permission_groups SET name=CONCAT(name, ' (', id, ')') WHERE name=? AND id<>?`
	}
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

// lockUserQuotaRowSQL 用一个空写把事务提升为写事务，串行化「先计数再插入」。
// SQLite 没有行级锁和 FOR UPDATE，这是它唯一的做法。
func lockUserQuotaRowSQL(_ string) string {
	return `UPDATE users SET updated_at=updated_at WHERE id=?`
}
