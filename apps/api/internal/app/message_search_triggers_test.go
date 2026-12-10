package app

import (
	"context"
	"testing"
)

// 搜索索引的三种触发器缺任意一种，索引就会和 messages 表脱节：
// 缺失期间发生的 UPDATE/DELETE 会永久留下已经不存在的旧词。启动修复
// 必须把「触发器不全」也当成需要 rebuild，而不是只看 insert 触发器是否存在。
func TestMessageSearchRebuildsWhenAnyTriggerIsMissing(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	ctx := context.Background()

	var ftsTables int
	if err := a.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name='messages_fts'`).Scan(&ftsTables); err != nil {
		t.Fatal(err)
	}
	if ftsTables == 0 {
		t.Skip("SQLite build has no FTS5")
	}

	mailboxID := adminMailboxIDForTest(t, a)
	messageID, _, _ := insertInboxMessage(t, a, ctx, mailboxID, "<fts-trigger@example.test>", true)

	if _, err := a.db.ExecContext(ctx, `DROP TRIGGER messages_fts_au`); err != nil {
		t.Fatalf("drop update trigger: %v", err)
	}
	if _, err := a.db.ExecContext(ctx, `UPDATE messages SET subject='ZebraQuokkaToken' WHERE id=?`, messageID); err != nil {
		t.Fatalf("update subject while trigger missing: %v", err)
	}

	var stale int
	if err := a.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM messages_fts WHERE messages_fts MATCH 'ZebraQuokkaToken'`).Scan(&stale); err != nil {
		t.Fatalf("match stale token: %v", err)
	}
	if stale != 0 {
		t.Fatalf("fixture was not stale: index already has %d rows", stale)
	}

	if err := a.ensureMessageSearchFTS(ctx); err != nil {
		t.Fatalf("ensureMessageSearchFTS: %v", err)
	}

	var hits int
	if err := a.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM messages_fts WHERE messages_fts MATCH 'ZebraQuokkaToken'`).Scan(&hits); err != nil {
		t.Fatalf("match rebuilt token: %v", err)
	}
	if hits != 1 {
		t.Fatalf("search index was not rebuilt: hits=%d, want 1", hits)
	}

	var triggers int
	if err := a.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM sqlite_master WHERE type='trigger' AND name IN ('messages_fts_ai','messages_fts_ad','messages_fts_au')`).Scan(&triggers); err != nil {
		t.Fatal(err)
	}
	if triggers != 3 {
		t.Fatalf("triggers=%d, want 3", triggers)
	}
}
