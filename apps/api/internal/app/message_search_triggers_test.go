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

func TestMessageSearchRepairsIndexWithBCCButMissingCC(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	_, mb := defaultAdminUserAndMailbox(t, a)
	id, _, _ := insertInboxMessage(t, a, t.Context(), mb.ID, "<partial-fts@example.test>", true)
	if _, err := a.db.Exec("UPDATE messages SET cc_addrs=? WHERE id=?", jsonEncode([]string{"copyonly@example.test"}), id); err != nil {
		t.Fatal(err)
	}
	for _, stmt := range []string{
		"DROP TABLE messages_fts",
		"CREATE VIRTUAL TABLE messages_fts USING fts5(subject,from_addr,from_name,to_addrs,bcc_addrs,recipient_addr,snippet,body_text,content='messages',content_rowid='rowid',tokenize='trigram')",
	} {
		if _, err := a.db.Exec(stmt); err != nil {
			t.Fatal(err)
		}
	}
	if err := a.ensureMessageSearchFTS(t.Context()); err != nil {
		t.Fatal(err)
	}
	assertFTSMessageMatch(t, a, id, "copyonly", true)
	if _, err := a.db.Exec("UPDATE messages SET cc_addrs='[]' WHERE id=?", id); err != nil {
		t.Fatal(err)
	}
	assertFTSMessageMatch(t, a, id, "copyonly", false)
}

func TestMessageSearchRebuildsAfterIncompleteUpdateTrigger(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	ctx := t.Context()
	_, mb := defaultAdminUserAndMailbox(t, a)
	inbox := reconcileTestFolder(t, a, mb.ID, "Inbox", "inbox")
	id := insertSearchProbeMessage(t, a, mb.ID, inbox, "<legacy-trigger@example.test>", "Legacy trigger", []string{"old-recipient@example.test"}, nil)
	// All three names and columns still exist, but an older UPDATE trigger
	// missed a change that only affected the recipient list.
	if _, err := a.db.Exec(`DROP TRIGGER messages_fts_au; CREATE TRIGGER messages_fts_au AFTER UPDATE OF subject ON messages BEGIN SELECT 1; END`); err != nil {
		t.Fatal(err)
	}
	if _, err := a.db.Exec("UPDATE messages SET cc_addrs=? WHERE id=?", jsonEncode([]string{"fresh-recipient@example.test"}), id); err != nil {
		t.Fatal(err)
	}
	if err := a.ensureMessageSearchFTS(ctx); err != nil {
		t.Fatal(err)
	}
	assertFTSMessageMatch(t, a, id, "fresh-recipient", true)
	assertFTSMessageMatch(t, a, id, "old-recipient", false)
	if _, err := a.db.Exec("UPDATE messages SET cc_addrs='[]' WHERE id=?", id); err != nil {
		t.Fatal(err)
	}
	assertFTSMessageMatch(t, a, id, "fresh-recipient", false)

	// A second startup should leave the repaired schema untouched.
	var before, after int
	if err := a.db.QueryRow("PRAGMA schema_version").Scan(&before); err != nil {
		t.Fatal(err)
	}
	if err := a.ensureMessageSearchFTS(ctx); err != nil {
		t.Fatal(err)
	}
	if err := a.db.QueryRow("PRAGMA schema_version").Scan(&after); err != nil || after != before {
		t.Fatalf("healthy search schema changed: %d -> %d, err=%v", before, after, err)
	}
}

func TestMessageSearchRepairsWrongTokenizerWithCurrentColumns(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	_, mb := defaultAdminUserAndMailbox(t, a)
	inbox := reconcileTestFolder(t, a, mb.ID, "Inbox", "inbox")
	id := insertSearchTestMessage(t, a, mb, inbox, "prefixNeedleSuffix")
	// 同样的列和触发器配上默认分词器时，整词仍能命中，词内搜索却会漏信。
	for _, stmt := range []string{
		"DROP TABLE messages_fts",
		"CREATE VIRTUAL TABLE messages_fts USING fts5(" + messageFTSTableColumns + ", content='messages', content_rowid='rowid')",
		"INSERT INTO messages_fts(messages_fts) VALUES('rebuild')",
	} {
		if _, err := a.db.Exec(stmt); err != nil {
			t.Fatal(err)
		}
	}
	assertFTSMessageMatch(t, a, id, "prefixNeedleSuffix", true)
	assertFTSMessageMatch(t, a, id, "needle", false)
	if err := a.ensureMessageSearchFTS(t.Context()); err != nil {
		t.Fatal(err)
	}
	assertFTSMessageMatch(t, a, id, "needle", true)
	if _, err := a.db.Exec("UPDATE messages SET body_text='updatedFragmentHere',snippet='' WHERE id=?", id); err != nil {
		t.Fatal(err)
	}
	assertFTSMessageMatch(t, a, id, "needle", false)
	assertFTSMessageMatch(t, a, id, "fragment", true)
}
