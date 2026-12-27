package app

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// 崩溃窗口：writeRawMessageToMaildirFolder 的顺序是
//   tmp 写盘 → rename 到 cur/new → UPDATE messages.raw_path
// 进程若死在 rename 之后、UPDATE 之前，磁盘上会多出一份「内容正确、文件名里带着我们
// 自己 message id」的副本，而库里仍指向旧文件。下一轮 sync 若把它当新邮件导入，
// 用户就会看到同一封邮件两遍。这组用例把这个窗口固定下来。

func maildirCrashFixture(t *testing.T) (a *App, mailboxID, folderID, base string, mb maildirMailbox) {
	t.Helper()
	a = newTestApp(t)
	root := t.TempDir()
	a.updateConfig(func(cfg *Config) { cfg.MaildirRoot = root })
	ctx := context.Background()
	mailboxID = adminMailboxIDForTest(t, a)
	folderID, err := a.ensureFolder(ctx, mailboxID, "Inbox")
	if err != nil {
		t.Fatalf("ensure inbox: %v", err)
	}
	mb, err = a.maildirMailboxByID(ctx, mailboxID)
	if err != nil {
		t.Fatalf("load maildir mailbox: %v", err)
	}
	base = filepath.Join(root, mb.Domain, mb.LocalPart, "Maildir")
	return a, mailboxID, folderID, base, mb
}

func insertCrashFixtureMessage(t *testing.T, a *App, mailboxID, folderID, messageID string) (string, storedMessage) {
	t.Helper()
	now := a.now().UTC()
	msg := storedMessage{
		MailboxID:  mailboxID,
		FolderID:   folderID,
		MessageUID: newID("uid"),
		MessageID:  messageID,
		Subject:    "crash window",
		From:       "sender@example.test",
		To:         []string{"admin@blue-mail.local"},
		SentAt:     now,
		ReceivedAt: now,
		BodyText:   "hello",
	}
	id, err := a.insertMessage(context.Background(), msg, nil)
	if err != nil {
		t.Fatalf("insert message: %v", err)
	}
	if err := a.writeStoredMessageToMaildir(context.Background(), id, msg, nil); err != nil {
		t.Fatalf("write maildir: %v", err)
	}
	return id, msg
}

func messageCountByID(t *testing.T, a *App, mailboxID, messageID string) int {
	t.Helper()
	var count int
	if err := a.db.QueryRow(`SELECT COUNT(*) FROM messages WHERE mailbox_id=? AND message_id=?`, mailboxID, messageID).Scan(&count); err != nil {
		t.Fatalf("count messages: %v", err)
	}
	return count
}

func trackedRawPath(t *testing.T, a *App, id string) string {
	t.Helper()
	var raw string
	if err := a.db.QueryRow(`SELECT COALESCE(raw_path,'') FROM messages WHERE id=?`, id).Scan(&raw); err != nil {
		t.Fatalf("load raw_path: %v", err)
	}
	return raw
}

// 同一封邮件在磁盘上留下两份（旧文件仍被库引用），不能导入成第二封。
func TestMaildirSyncDoesNotDuplicateOwnOrphanAfterCrash(t *testing.T) {
	a, mailboxID, folderID, base, _ := maildirCrashFixture(t)
	ctx := context.Background()
	id, _ := insertCrashFixtureMessage(t, a, mailboxID, folderID, "<crash-window@example.test>")

	tracked := trackedRawPath(t, a, id)
	if tracked == "" {
		t.Fatal("fixture wrote no maildir file")
	}
	raw, err := os.ReadFile(tracked)
	if err != nil {
		t.Fatalf("read tracked file: %v", err)
	}
	// 模拟 rename 之后、UPDATE 之前被杀：新文件名带我们自己的内部 id，
	// 内容与旧文件一致，但库里还指向旧文件。
	orphan := filepath.Join(filepath.Dir(tracked), fmt.Sprintf("%d.%s.msg_crash@example.test:2,", time.Now().UnixNano(), id))
	if err := os.WriteFile(orphan, raw, 0o600); err != nil {
		t.Fatalf("write orphan: %v", err)
	}

	if _, err := a.syncMaildirOnce(ctx); err != nil {
		t.Fatalf("sync: %v", err)
	}

	if got := messageCountByID(t, a, mailboxID, "<crash-window@example.test>"); got != 1 {
		t.Fatalf("导入成 %d 封，期望 1 封：崩溃窗口留下的同名副本被当成了新邮件", got)
	}
	if got := trackedRawPath(t, a, id); got != tracked {
		t.Fatalf("raw_path 被改成了 %q，期望仍指向 %q", got, tracked)
	}
	if _, err := os.Stat(orphan); !os.IsNotExist(err) {
		t.Fatalf("内容与已跟踪文件完全一致的副本应当被清掉，实际仍在（err=%v）", err)
	}
	_ = base
}

// 反过来：库里指向的旧文件已经不存在了，磁盘上这份「自己的副本」必须被认领，
// 否则邮件会从 webmail 里消失（row 还在但文件没了 = missing_raw）。
func TestMaildirSyncAdoptsOwnOrphanWhenTrackedFileDisappeared(t *testing.T) {
	a, mailboxID, folderID, _, _ := maildirCrashFixture(t)
	ctx := context.Background()
	id, _ := insertCrashFixtureMessage(t, a, mailboxID, folderID, "<crash-adopt@example.test>")

	tracked := trackedRawPath(t, a, id)
	raw, err := os.ReadFile(tracked)
	if err != nil {
		t.Fatalf("read tracked file: %v", err)
	}
	orphan := filepath.Join(filepath.Dir(tracked), fmt.Sprintf("%d.%s.msg_crash@example.test:2,", time.Now().UnixNano(), id))
	if err := os.WriteFile(orphan, raw, 0o600); err != nil {
		t.Fatalf("write orphan: %v", err)
	}
	if err := os.Remove(tracked); err != nil {
		t.Fatalf("remove tracked file: %v", err)
	}

	if _, err := a.syncMaildirOnce(ctx); err != nil {
		t.Fatalf("sync: %v", err)
	}
	if got := messageCountByID(t, a, mailboxID, "<crash-adopt@example.test>"); got != 1 {
		t.Fatalf("losing one file must not create a second message row, got %d", got)
	}
	if got := trackedRawPath(t, a, id); got != orphan {
		t.Fatalf("raw_path=%q, want the surviving copy %q", got, orphan)
	}
}

// tmp/ 下没 rename 完的半成品不能被导入（它们没有 :2, 后缀，也不是最终文件）。
func TestMaildirSyncIgnoresHalfWrittenTmpFiles(t *testing.T) {
	a, mailboxID, folderID, base, _ := maildirCrashFixture(t)
	ctx := context.Background()
	id, _ := insertCrashFixtureMessage(t, a, mailboxID, folderID, "<crash-tmp@example.test>")
	tracked := trackedRawPath(t, a, id)
	if !strings.Contains(tracked, string(filepath.Separator)+"cur"+string(filepath.Separator)) &&
		!strings.Contains(tracked, string(filepath.Separator)+"new"+string(filepath.Separator)) {
		t.Fatalf("unexpected tracked path %q", tracked)
	}
	tmpDir := filepath.Join(base, "cur", "..", "tmp")
	if err := os.MkdirAll(tmpDir, 0o755); err != nil {
		t.Fatalf("mkdir tmp: %v", err)
	}
	half := filepath.Join(tmpDir, fmt.Sprintf("%d.%s.half", time.Now().UnixNano(), newID("mail")))
	body := "From: sender@example.test\r\nTo: admin@blue-mail.local\r\nSubject: half\r\n\r\nhalf written"
	if err := os.WriteFile(half, []byte(body), 0o600); err != nil {
		t.Fatalf("write tmp file: %v", err)
	}

	if _, err := a.syncMaildirOnce(ctx); err != nil {
		t.Fatalf("sync: %v", err)
	}
	var count int
	if err := a.db.QueryRow(`SELECT COUNT(*) FROM messages WHERE subject='half'`).Scan(&count); err != nil {
		t.Fatalf("count: %v", err)
	}
	if count != 0 {
		t.Fatalf("tmp/ 里的半成品被导入成 %d 封邮件", count)
	}
}

// 库里的 raw_path 被写脏到 Maildir 根外时，内容比对不能直接 os.ReadFile 那个路径。
// 旧行为会把根外的文件读进来；若内容恰好相同还会删掉真正的副本，库里继续指向根外。
// 新行为把根外路径当成「已不存在」，改为认领扫描到的这份副本。
func TestMaildirSyncAdoptsOrphanWhenTrackedPathOutsideRoot(t *testing.T) {
	a, mailboxID, folderID, _, _ := maildirCrashFixture(t)
	ctx := context.Background()
	id, _ := insertCrashFixtureMessage(t, a, mailboxID, folderID, "<crash-outside@example.test>")

	tracked := trackedRawPath(t, a, id)
	raw, err := os.ReadFile(tracked)
	if err != nil {
		t.Fatalf("read tracked file: %v", err)
	}
	orphan := filepath.Join(filepath.Dir(tracked), fmt.Sprintf("%d.%s.msg_crash@example.test:2,", time.Now().UnixNano(), id))
	if err := os.WriteFile(orphan, raw, 0o600); err != nil {
		t.Fatalf("write orphan: %v", err)
	}
	// 用目录当「根外路径」：os.Stat 能成功、os.ReadFile 必然报错。旧代码会去读它，
	// 整个文件处理以错误结束、行永远修不好；新代码把它当成「文件已不存在」，
	// 认领扫描到的副本把 raw_path 修回 Maildir 根内。
	outside := t.TempDir()
	if _, err := a.db.Exec(`UPDATE messages SET raw_path=? WHERE id=?`, outside, id); err != nil {
		t.Fatalf("dirty raw_path: %v", err)
	}

	if _, err := a.syncMaildirOnce(ctx); err != nil {
		t.Fatalf("sync: %v", err)
	}
	repaired := trackedRawPath(t, a, id)
	if ok, err := a.pathIsUnderMaildirRoot(repaired); err != nil || !ok {
		t.Fatalf("raw_path=%q was not repaired into the maildir root (ok=%v err=%v)", repaired, ok, err)
	}
	if _, err := os.Stat(repaired); err != nil {
		t.Fatalf("repaired raw_path %q does not exist: %v", repaired, err)
	}
	if _, err := os.Stat(orphan); err != nil && !os.IsNotExist(err) {
		t.Fatalf("orphan state unexpected: %v", err)
	}
	if got := messageCountByID(t, a, mailboxID, "<crash-outside@example.test>"); got != 1 {
		t.Fatalf("messages=%d want1 (dirty path must not create a duplicate row)", got)
	}
}

func TestMaildirRewriteCleansUpAfterMetadataFailure(t *testing.T) {
	a, mailboxID, folderID, _, _ := maildirCrashFixture(t)
	id, _ := insertCrashFixtureMessage(t, a, mailboxID, folderID, "<metadata-failure@example.test>")
	original := trackedRawPath(t, a, id)
	before, err := os.ReadFile(original)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a.db.Exec(`CREATE TRIGGER fail_metadata BEFORE UPDATE OF highest_modseq ON folders BEGIN SELECT RAISE(ABORT, 'metadata failure'); END`); err != nil {
		t.Fatal(err)
	}
	if err := a.writeRawMessageToMaildir(t.Context(), id, []byte("new body"), true); err == nil {
		t.Fatal("expected metadata error")
	}
	if got := trackedRawPath(t, a, id); got != original {
		t.Fatalf("raw_path changed to %q", got)
	}
	if got, err := os.ReadFile(original); err != nil || string(got) != string(before) {
		t.Fatalf("original changed: %v", err)
	}
	entries, err := os.ReadDir(filepath.Dir(original))
	if err != nil || len(entries) != 1 {
		t.Fatalf("unexpected Maildir entries %v: %v", entries, err)
	}
}

func TestMaildirSyncOwnOrphanPrefersInternalIDOverSharedHeader(t *testing.T) {
	a, mailboxID, folderID, base, mb := maildirCrashFixture(t)
	stopTestWorkers(a)
	const header = "<shared@example.test>"
	first, _ := insertCrashFixtureMessage(t, a, mailboxID, folderID, header)
	second, _ := insertCrashFixtureMessage(t, a, mailboxID, folderID, header)
	if _, err := a.db.Exec(`UPDATE messages SET created_at='2001-01-01T00:00:00Z' WHERE id=?`, first); err != nil {
		t.Fatal(err)
	}
	firstPath := trackedRawPath(t, a, first)
	if err := os.Remove(firstPath); err != nil {
		t.Fatal(err)
	}
	orphan := filepath.Join(base, "cur", fmt.Sprintf("123.%s.copy:2,FS", second))
	if err := os.Rename(trackedRawPath(t, a, second), orphan); err != nil {
		t.Fatal(err)
	}
	imported, changed, err := a.syncMaildirFile(t.Context(), mb, maildirFolder{ID: folderID, Name: "Inbox"}, orphan)
	if err != nil || imported || !changed {
		t.Fatalf("imported=%v changed=%v err=%v", imported, changed, err)
	}
	for id, path := range map[string]string{first: firstPath, second: orphan} {
		state, err := a.maildirMessageState(t.Context(), id)
		if err != nil || state.RawPath != path || state.IsRead != (id == second) || state.IsStarred != (id == second) {
			t.Errorf("%s path=%q read=%v starred=%v err=%v", id, state.RawPath, state.IsRead, state.IsStarred, err)
		}
	}
}

func TestMaildirSyncOwnOrphanKeepsReplacedCopy(t *testing.T) {
	a, mailboxID, folderID, _, mb := maildirCrashFixture(t)
	stopTestWorkers(a)
	id, msg := insertCrashFixtureMessage(t, a, mailboxID, folderID, "<replace@example.test>")
	tracked := trackedRawPath(t, a, id)
	raw, err := os.ReadFile(tracked)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(filepath.Dir(tracked), fmt.Sprintf("123.%s.copy:2,", id))
	// 扫描时读到的副本与原文相同，但清理前同一路径已换成另一份内容。
	if err := os.WriteFile(path, []byte("replacement"), 0600); err != nil {
		t.Fatal(err)
	}
	_, changed, _ := a.handleOwnOrphanedMaildirFile(t.Context(), mb, folderID, path, msg.MessageID, false, false, raw)
	if got, err := os.ReadFile(path); err != nil || string(got) != "replacement" || changed {
		t.Fatalf("replacement=%q err=%v changed=%v", got, err, changed)
	}
}

func TestMaildirBackfillRechecksRawPathAfterWaitingForWriter(t *testing.T) {
	a, box, folder, _, _ := maildirCrashFixture(t)
	stopTestWorkers(a)
	ctx := t.Context()
	if _, failures, err := a.backfillSQLiteMessagesToMaildir(ctx); err != nil || len(failures) > 0 {
		t.Fatalf("initial backfill: %v %v", failures, err)
	}
	id, err := a.insertMessage(ctx, storedMessage{MailboxID: box, FolderID: folder, MessageID: "<race@example.test>", MessageUID: newID("uid"), ReceivedAt: a.now(), BodyText: "body"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	unlock := a.lockMaildirMessage(id)
	defer func() {
		if unlock != nil {
			unlock()
		}
	}()
	type result struct {
		count    int
		failures []string
		err      error
	}
	done := make(chan result, 1)
	go func() { n, failures, err := a.backfillSQLiteMessagesToMaildir(ctx); done <- result{n, failures, err} }()
	deadline := time.Now().Add(5 * time.Second)
	for {
		a.maildirMessageLocksMu.Lock()
		waiting := a.maildirMessageLocks[id].refs > 1
		a.maildirMessageLocksMu.Unlock()
		if waiting {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("backfill did not wait for message lock")
		}
		time.Sleep(time.Millisecond)
	}
	const original = "Message-ID: <race@example.test>\r\nX-Original: keep\r\n\r\nbody"
	if err := a.writeRawMessageToMaildirFolderLocked(ctx, id, "", []byte(original), false, false); err != nil {
		t.Fatal(err)
	}
	before, err := a.maildirMessageState(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	unlock()
	unlock = nil
	got := <-done
	after, err := a.maildirMessageState(ctx, id)
	if err != nil || before != after || got.count != 0 || len(got.failures) != 0 || got.err != nil {
		t.Errorf("backfill=%+v state changed=%t err=%v", got, before != after, err)
	}
	if raw, err := os.ReadFile(before.RawPath); err != nil || string(raw) != original {
		t.Errorf("original lost: %v", err)
	}
}

func TestMaildirSyncLocalDeliveryUsesStableID(t *testing.T) {
	a, box, folder, base, mb := maildirCrashFixture(t)
	stopTestWorkers(a)
	const header = "<local-shared@example.test>"
	first, _ := insertCrashFixtureMessage(t, a, box, folder, header)
	second, _ := insertCrashFixtureMessage(t, a, box, folder, header)
	firstPath := trackedRawPath(t, a, first)
	if err := os.Remove(firstPath); err != nil {
		t.Fatal(err)
	}
	if _, err := a.db.Exec("UPDATE messages SET created_at='2001-01-01T00:00:00Z' WHERE id=?", first); err != nil {
		t.Fatal(err)
	}
	// 本地投递在发布原文后、提交 raw_path 前中断。客户端又把投递件标为已读。
	path := filepath.Join(base, "cur", "local-"+second+maildirFlagSeparator()+"S")
	if err := os.Rename(trackedRawPath(t, a, second), path); err != nil {
		t.Fatal(err)
	}
	if _, err := a.db.Exec("UPDATE messages SET raw_path='' WHERE id=?", second); err != nil {
		t.Fatal(err)
	}
	added, changed, err := a.syncMaildirFile(t.Context(), mb, maildirFolder{ID: folder, Name: "Inbox"}, path)
	if err != nil || added || !changed {
		t.Fatalf("added=%v changed=%v err=%v", added, changed, err)
	}
	if trackedRawPath(t, a, first) != firstPath || trackedRawPath(t, a, second) != path {
		t.Fatal("local delivery file claimed by another message with the same header")
	}
}

func TestMaildirRetryPreservesPublishedOriginal(t *testing.T) {
	a, box, folder, base, _ := maildirCrashFixture(t)
	stopTestWorkers(a)
	ctx := t.Context()
	id, msg := insertCrashFixtureMessage(t, a, box, folder, "<retry@example.test>")
	name := "local-" + id
	path := filepath.Join(base, "new", name)
	if err := os.Rename(trackedRawPath(t, a, id), path); err != nil {
		t.Fatal(err)
	}
	if _, err := a.db.Exec("UPDATE messages SET raw_path='' WHERE id=?", id); err != nil {
		t.Fatal(err)
	}
	original, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	// 第一次投递已发布原文。重试会重新生成随机 MIME 边界，提交失败不能删除已发布的文件。
	if _, err := a.db.Exec("CREATE TRIGGER fail_retry BEFORE UPDATE OF raw_path ON messages BEGIN SELECT RAISE(ABORT,'retry failed'); END"); err != nil {
		t.Fatal(err)
	}
	if err := a.writeStoredMessageToMaildir(ctx, id, msg, nil, name); err == nil {
		t.Fatal("expected commit failure")
	}
	if got, err := os.ReadFile(path); err != nil || string(got) != string(original) {
		t.Fatalf("original lost after failure: %v", err)
	}
	if _, err := a.db.Exec("DROP TRIGGER fail_retry"); err != nil {
		t.Fatal(err)
	}
	if err := a.writeStoredMessageToMaildir(ctx, id, msg, nil, name); err != nil {
		t.Fatal(err)
	}
	if got, err := os.ReadFile(path); err != nil || string(got) != string(original) || trackedRawPath(t, a, id) != path {
		t.Fatalf("retry did not adopt original: %v", err)
	}
}

func TestMaildirRetryRejectsUnrelatedFile(t *testing.T) {
	a, box, folder, base, _ := maildirCrashFixture(t)
	stopTestWorkers(a)
	id, msg := insertCrashFixtureMessage(t, a, box, folder, "<retry@example.test>")
	if err := os.Remove(trackedRawPath(t, a, id)); err != nil {
		t.Fatal(err)
	}
	name := "local-" + id
	for _, sub := range []string{"tmp", "new"} {
		if err := os.WriteFile(filepath.Join(base, sub, name), []byte("other"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err := a.writeStoredMessageToMaildir(t.Context(), id, msg, nil, name); err == nil {
		t.Error("accepted other file")
	}
	for _, sub := range []string{"tmp", "new"} {
		if got, err := os.ReadFile(filepath.Join(base, sub, name)); err != nil || string(got) != "other" {
			t.Errorf("overwrote %s: %v", sub, err)
		}
	}
}

func TestMaildirOrphanRechecksBeforeAdoption(t *testing.T) {
	a, box, folder, _, mb := maildirCrashFixture(t)
	stopTestWorkers(a)
	id, msg := insertCrashFixtureMessage(t, a, box, folder, "<changed@example.test>")
	tracked := trackedRawPath(t, a, id)
	raw, err := os.ReadFile(tracked)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(filepath.Dir(tracked), "123."+id+".copy:2,S")
	if err := os.Rename(tracked, path); err != nil {
		t.Fatal(err)
	}
	// A different delivery replaced the candidate while the scanner waited for the lock.
	if err := os.WriteFile(path, []byte("Message-ID: <other@example.test>\r\n\r\nother"), 0600); err != nil {
		t.Fatal(err)
	}
	handled, changed, err := a.handleOwnOrphanedMaildirFile(t.Context(), mb, folder, path, msg.MessageID, true, false, raw)
	var moveErr *maildirMoveSyncError
	if !handled || changed || !errors.As(err, &moveErr) || moveErr.previousPath != tracked || trackedRawPath(t, a, id) != tracked {
		t.Fatalf("handled=%t changed=%t err=%v path=%q", handled, changed, err, trackedRawPath(t, a, id))
	}
}

func TestMaildirOrphanKeepsCopyWhenTrackedPathBelongsToOtherMailbox(t *testing.T) {
	a, box, folder, _, mb := maildirCrashFixture(t)
	stopTestWorkers(a)
	id, _ := insertCrashFixtureMessage(t, a, box, folder, "<copy@example.test>")
	path := trackedRawPath(t, a, id)
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	other := filepath.Join(a.config().MaildirRoot, mb.Domain, "other", "Maildir", "new", "copy")
	if err := os.MkdirAll(filepath.Dir(other), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(other, raw, 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := a.db.Exec("UPDATE messages SET raw_path=? WHERE id=?", other, id); err != nil {
		t.Fatal(err)
	}
	imported, changed, err := a.syncMaildirFile(t.Context(), mb, maildirFolder{ID: folder, Name: "Inbox"}, path)
	if imported || !changed || err != nil || trackedRawPath(t, a, id) != path {
		t.Errorf("imported=%t changed=%t err=%v tracked=%q", imported, changed, err, trackedRawPath(t, a, id))
	}
	for _, file := range []string{path, other} {
		if _, err := os.Stat(file); err != nil {
			t.Errorf("lost %q: %v", file, err)
		}
	}
}

func TestMaildirSyncPreservesClientCopiesWithEmbeddedInternalID(t *testing.T) {
	a, box, inbox, base, mb := maildirCrashFixture(t)
	stopTestWorkers(a)
	id, msg := insertCrashFixtureMessage(t, a, box, inbox, "<client-copy@example.test>")
	original := trackedRawPath(t, a, id)
	raw, err := os.ReadFile(original)
	if err != nil {
		t.Fatal(err)
	}
	// A client may prefix a copy with its own delivery ID and retain the
	// original name as a suffix. It is a separate message with its own flags.
	copyPath := filepath.Join(base, "cur", "123.M456P789."+filepath.Base(original)+maildirFlagSeparator()+"S")
	if err := os.WriteFile(copyPath, raw, 0600); err != nil {
		t.Fatal(err)
	}
	added, changed, err := a.syncMaildirFile(t.Context(), mb, maildirFolder{ID: inbox, Name: "Inbox"}, copyPath)
	if err != nil || !added || changed {
		t.Errorf("added=%t changed=%t err=%v", added, changed, err)
	}
	if got := messageCountByID(t, a, box, msg.MessageID); got != 2 {
		t.Errorf("messages=%d", got)
	}
	for _, path := range []string{original, copyPath} {
		if _, err := os.Stat(path); err != nil {
			t.Error(err)
		}
	}
}
