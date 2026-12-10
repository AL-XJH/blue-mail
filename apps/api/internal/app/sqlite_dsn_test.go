package app

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"
)

// PRAGMA foreign_keys 是连接级设置，configureSQLite 只覆盖启动时那一条连接。
// database/sql 在驱动报错后会丢弃连接并重开一条新的：新连接如果没带
// foreign_keys=ON，ON DELETE CASCADE / RESTRICT 全部失效，删用户/删邮箱
// 会静默留下孤儿行（全量测试里出现过一次「删除没有被外键挡住」）。
// 把 PRAGMA 写进 DSN，保证池里每一条新连接都带上。
func TestSQLiteDSNAppliesPragmasToEveryConnection(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "pragma.db")
	db, err := sql.Open("sqlite", sqliteDSN(path))
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	defer db.Close()
	db.SetMaxOpenConns(2)
	ctx := context.Background()

	if _, err := db.ExecContext(ctx, `CREATE TABLE parent(id TEXT PRIMARY KEY)`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, `CREATE TABLE child(id TEXT PRIMARY KEY, parent_id TEXT NOT NULL REFERENCES parent(id) ON DELETE RESTRICT)`); err != nil {
		t.Fatal(err)
	}

	// 同时占住两条连接，模拟池里已经换过一次连接。
	first, err := db.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer first.Close()
	second, err := db.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer second.Close()

	for i, conn := range []*sql.Conn{first, second} {
		var fk int
		if err := conn.QueryRowContext(ctx, `SELECT foreign_keys FROM pragma_foreign_keys`).Scan(&fk); err != nil {
			t.Fatalf("connection %d: read pragma: %v", i, err)
		}
		if fk != 1 {
			t.Fatalf("connection %d opened with foreign_keys=%d, want 1", i, fk)
		}
	}

	if _, err := second.ExecContext(ctx, `INSERT INTO parent(id) VALUES('p')`); err != nil {
		t.Fatal(err)
	}
	if _, err := second.ExecContext(ctx, `INSERT INTO child(id,parent_id) VALUES('c','p')`); err != nil {
		t.Fatal(err)
	}
	if _, err := second.ExecContext(ctx, `DELETE FROM parent WHERE id='p'`); err == nil {
		t.Fatal("foreign key RESTRICT did not block the delete on a fresh connection")
	}
}
