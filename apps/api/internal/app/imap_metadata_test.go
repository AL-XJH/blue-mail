package app

import (
	"context"
	"sync"
	"testing"
)

// 批量删除时前端会并发发 4 个 DELETE，每个都要从 folders 里领一个新 UID。
// UID 分配是「读 uid_next → 写回 +1 → 把读到的值写进 messages」三步，
// 并发时两个请求会读到同一个值，第二封邮件写 messages 时撞唯一索引，
// 于是整批报「批量操作失败」。这个测试锁住「并发领取的 UID 两两不同」。
func TestNextIMAPMetadataConcurrentAllocationsAreUnique(t *testing.T) {
	a, _, mailbox := newAdminPaginationTest(t)
	ctx := context.Background()
	folderID, err := a.ensureFolder(ctx, mailbox.ID, "Trash")
	if err != nil {
		t.Fatalf("建 Trash 失败: %v", err)
	}

	const n = 32
	uids := make([]int64, n)
	errs := make([]error, n)
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			meta, err := a.nextIMAPMetadata(ctx, a.db, mailbox.ID, folderID)
			uids[i], errs[i] = meta.UID, err
		}(i)
	}
	wg.Wait()

	seen := make(map[int64]bool, n)
	for i, err := range errs {
		if err != nil {
			t.Fatalf("第 %d 个领取失败: %v", i, err)
		}
	}
	for i, uid := range uids {
		if uid < 1 {
			t.Fatalf("第 %d 个拿到了非法 UID %d", i, uid)
		}
		if seen[uid] {
			t.Fatalf("UID %d 被分配了两次（并发读改写）", uid)
		}
		seen[uid] = true
	}
}

func BenchmarkBackfillIMAPUIDs(b *testing.B) {
	a, ctx, mb := benchSeed(b, 1000)
	stopTestWorkers(a)
	if _, err := a.db.Exec(`WITH RECURSIVE n(i) AS (VALUES(1) UNION ALL SELECT i+1 FROM n WHERE i<100)
 INSERT INTO folders(id,mailbox_id,name,role,created_at) SELECT 'empty-'||i,?, 'empty-'||i,'custom','' FROM n`, mb); err != nil {
		b.Fatal(err)
	}
	queries := countMailQueries(b, a)
	if err := a.backfillIMAPUIDs(ctx); err != nil {
		b.Fatal(err)
	}
	for _, name := range []string{"current", "missing"} {
		b.Run(name, func(b *testing.B) {
			queries.Store(0)
			for b.Loop() {
				if name == "missing" {
					b.StopTimer()
					if _, err := a.db.Exec("UPDATE messages SET imap_uid=0 WHERE id LIKE 'bench-msg-%'"); err != nil {
						b.Fatal(err)
					}
					b.StartTimer()
				}
				if err := a.backfillIMAPUIDs(ctx); err != nil {
					b.Fatal(err)
				}
			}
			b.ReportMetric(float64(queries.Load())/float64(b.N), "queries/op")
		})
	}
}

func TestBackfillIMAPUIDsPreservesHighWaterMarks(t *testing.T) {
	a, ctx, mb := benchSeed(t, 3)
	stopTestWorkers(a)
	folder, err := a.ensureFolder(ctx, mb, "Legacy")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a.db.Exec(`UPDATE messages SET folder_id=?,created_at='same',imap_uid=CASE WHEN id='bench-msg-2' THEN 40 ELSE 0 END,imap_modseq=9 WHERE id LIKE 'bench-msg-%'`, folder); err != nil {
		t.Fatal(err)
	}
	if _, err := a.db.Exec("UPDATE folders SET uid_next=40,highest_modseq=50 WHERE id=?", folder); err != nil {
		t.Fatal(err)
	}
	queries := countMailQueries(t, a)
	if err := a.backfillIMAPUIDs(ctx); err != nil {
		t.Fatal(err)
	}
	if n := queries.Swap(0); n != 2 {
		t.Fatalf("backfill queries=%d", n)
	}
	if err := a.backfillIMAPUIDs(ctx); err != nil {
		t.Fatal(err)
	}
	if n := queries.Load(); n != 1 {
		t.Fatalf("repeat queries=%d", n)
	}
	for id, want := range map[string]imapMetadata{"bench-msg-0": {41, 51}, "bench-msg-1": {42, 52}, "bench-msg-2": {40, 9}} {
		m, err := a.maildirMessageState(ctx, id)
		if err != nil || m.IMAPUID != want.UID || m.IMAPModSeq != want.ModSeq {
			t.Fatalf("%s state=%+v want=%+v err=%v", id, m, want, err)
		}
	}
	if next, err := a.nextIMAPMetadata(ctx, a.db, mb, folder); err != nil || next != (imapMetadata{43, 53}) {
		t.Fatalf("next=%+v err=%v", next, err)
	}
}

func TestBackfillIMAPUIDsRollsBackOnCounterFailure(t *testing.T) {
	a, ctx, _ := benchSeed(t, 1)
	stopTestWorkers(a)
	if _, err := a.db.Exec(`CREATE TRIGGER fail_uid BEFORE UPDATE OF uid_next ON folders BEGIN SELECT RAISE(ABORT,'counter failed'); END`); err != nil {
		t.Fatal(err)
	}
	if err := a.backfillIMAPUIDs(ctx); err == nil {
		t.Fatal("counter failure ignored")
	}
	m, err := a.maildirMessageState(ctx, "bench-msg-0")
	if err != nil || m.IMAPUID != 0 || m.IMAPModSeq != 1 {
		t.Fatalf("state=%+v err=%v", m, err)
	}
}

func BenchmarkFolderSortMigration(b *testing.B) {
	a, ctx, mb := benchSeed(b, 0)
	stopTestWorkers(a)
	if _, err := a.db.Exec(`WITH RECURSIVE n(i) AS (VALUES(1) UNION ALL SELECT i+1 FROM n WHERE i<200)
 INSERT INTO folders(id,mailbox_id,name,role,created_at) SELECT 'sort-'||i,?, 'sort-'||i,'custom','' FROM n`, mb); err != nil {
		b.Fatal(err)
	}
	if err := a.migrateFolderSortOrder(ctx); err != nil {
		b.Fatal(err)
	}
	for _, name := range []string{"current", "missing"} {
		b.Run(name, func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				if name == "missing" {
					b.StopTimer()
					if _, err := a.db.Exec("UPDATE folders SET sort_order=0 WHERE id LIKE 'sort-%'"); err != nil {
						b.Fatal(err)
					}
					b.StartTimer()
				}
				if err := a.migrateFolderSortOrder(ctx); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

func TestFolderSortMigrationPreservesPositionsAndRollsBack(t *testing.T) {
	a, ctx, mb := benchSeed(t, 0)
	stopTestWorkers(a)
	if _, err := a.db.Exec(`INSERT INTO folders(id,mailbox_id,name,role,created_at,sort_order) VALUES
 ('sort-b',?,'B','custom','0001',12),('sort-a',?,'C','custom','0001',0),('sort-c',?,'A','custom','0001',0)`, mb, mb, mb); err != nil {
		t.Fatal(err)
	}
	if _, err := a.db.Exec(`CREATE TRIGGER reject_folder_order BEFORE UPDATE OF sort_order ON folders WHEN OLD.name='C' BEGIN SELECT RAISE(ABORT,'stop'); END`); err != nil {
		t.Fatal(err)
	}
	if err := a.migrateFolderSortOrder(ctx); err == nil {
		t.Fatal("expected failed migration")
	}
	var n int
	if err := a.db.QueryRow("SELECT COUNT(*) FROM folders WHERE id IN ('sort-a','sort-c') AND sort_order=0").Scan(&n); err != nil || n != 2 {
		t.Fatalf("still pending=%d err=%v", n, err)
	}
	if _, err := a.db.Exec("DROP TRIGGER reject_folder_order"); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := a.migrateFolderSortOrder(ctx); err != nil {
			t.Fatal(err)
		}
		for name, want := range map[string]int{"A": customFolderDefaultSortOrderBase + 1, "B": 12, "C": customFolderDefaultSortOrderBase + 3, "Inbox": 0} {
			if err := a.db.QueryRow("SELECT sort_order FROM folders WHERE mailbox_id=? AND name=?", mb, name).Scan(&n); err != nil || n != want {
				t.Fatalf("%s order=%d want=%d err=%v", name, n, want, err)
			}
		}
	}
}

func TestBackfillIMAPUIDsRetriesSkippedCounters(t *testing.T) {
	a, ctx, _ := benchSeed(t, 1)
	stopTestWorkers(a)
	if _, err := a.db.Exec("CREATE TRIGGER skip_counter BEFORE UPDATE OF uid_next ON folders BEGIN SELECT RAISE(IGNORE); END"); err != nil {
		t.Fatal(err)
	}
	if err := a.backfillIMAPUIDs(ctx); err == nil {
		t.Fatal("backfill reported success with stale counters")
	}
	before, err := a.maildirMessageState(ctx, "bench-msg-0")
	if err != nil || before.IMAPUID != 0 || before.IMAPModSeq != 1 {
		t.Fatalf("after rollback %+v err=%v", before, err)
	}
	if _, err := a.db.Exec("DROP TRIGGER skip_counter"); err != nil {
		t.Fatal(err)
	}
	if err := a.backfillIMAPUIDs(ctx); err != nil {
		t.Fatal(err)
	}
	after, err := a.maildirMessageState(ctx, "bench-msg-0")
	if err != nil || after.IMAPUID == 0 {
		t.Fatalf("after retry %+v err=%v", after, err)
	}
	next, err := a.nextIMAPMetadata(ctx, a.db, after.MailboxID, after.FolderID)
	if err != nil || next.UID <= after.IMAPUID || next.ModSeq <= after.IMAPModSeq {
		t.Fatalf("next=%+v after=%+v err=%v", next, after, err)
	}
}

func TestMigrateIMAPValidityIsAtomicAndIdempotent(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	_, mb := defaultAdminUserAndMailbox(t, a)
	id, err := a.ensureFolder(t.Context(), mb.ID, "Legacy")
	if err != nil {
		t.Fatal(err)
	}
	snapshot := func() (int64, int64) {
		t.Helper()
		var high, folder int64
		if err := a.db.QueryRow("SELECT CAST(value AS INTEGER),(SELECT uid_validity FROM folders WHERE id=?) FROM system_settings WHERE key='imap.uid_validity'", id).Scan(&high, &folder); err != nil {
			t.Fatal(err)
		}
		return high, folder
	}
	before, _ := snapshot()
	if _, err := a.db.Exec("UPDATE folders SET uid_validity=0 WHERE id=?", id); err != nil {
		t.Fatal(err)
	}
	if _, err := a.db.Exec("CREATE TRIGGER skip_validity BEFORE UPDATE OF uid_validity ON folders BEGIN SELECT RAISE(IGNORE); END"); err != nil {
		t.Fatal(err)
	}
	if err := a.migrateIMAPMetadata(t.Context()); err == nil {
		t.Error("skipped folder reported success")
	}
	if high, folder := snapshot(); high != before || folder != 0 {
		t.Errorf("failed migration advanced validity %d -> %d, folder=%d", before, high, folder)
	}
	if _, err := a.db.Exec("DROP TRIGGER skip_validity"); err != nil {
		t.Fatal(err)
	}
	if err := a.migrateIMAPMetadata(t.Context()); err != nil {
		t.Fatal(err)
	}
	high, folder := snapshot()
	if high <= before || folder != high {
		t.Fatalf("retry high=%d folder=%d before=%d", high, folder, before)
	}
	for range 2 {
		if err := a.migrateIMAPMetadata(t.Context()); err != nil {
			t.Fatal(err)
		}
		if got, current := snapshot(); got != high || current != folder {
			t.Errorf("repeat high=%d folder=%d want %d", got, current, high)
		}
	}
	// 已有文件夹但旧库尚未持久化高水位。删除最大值所在文件夹后也不能复用它。
	if _, err := a.db.Exec("DELETE FROM system_settings WHERE key='imap.uid_validity'"); err != nil {
		t.Fatal(err)
	}
	if err := a.migrateIMAPMetadata(t.Context()); err != nil {
		t.Fatal(err)
	}
	if got, current := snapshot(); got < high || current != folder {
		t.Errorf("repaired high=%d folder=%d", got, current)
	}
}
