package app

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// 附件写入失败时，回滚路径不能再查数据库：SQLite 只有一条连接，
// 事务正握着它，再发查询会一直等到 ctx 超时，期间全站数据库操作全部停摆。
func TestInsertMessageAttachmentFailureRollbackDoesNotDeadlock(t *testing.T) {
	a := newTestApp(t)
	dataFile := filepath.Join(t.TempDir(), "not-a-dir")
	if err := os.WriteFile(dataFile, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	a.updateConfig(func(cfg *Config) { cfg.DataDir = dataFile })
	ctx := context.Background()
	mailboxID := adminMailboxIDForTest(t, a)
	folderID, err := a.ensureFolder(ctx, mailboxID, "Inbox")
	if err != nil {
		t.Fatal(err)
	}
	now := a.now().UTC()
	msg := storedMessage{
		MailboxID:  mailboxID,
		FolderID:   folderID,
		MessageUID: newID("uid"),
		MessageID:  "<attach-rollback@example.test>",
		Subject:    "with attachment",
		From:       "a@example.test",
		To:         []string{"admin@blue-mail.local"},
		SentAt:     now,
		ReceivedAt: now,
		BodyText:   "body",
	}
	attachments := []AttachmentInput{{Filename: "a.bin", ContentType: "application/octet-stream", ContentBase64: "AAAA"}}

	tx, err := a.db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		_, err := a.insertMessageWithDB(ctx, tx, msg, attachments)
		done <- err
	}()
	select {
	case err := <-done:
		if err == nil {
			_ = tx.Rollback()
			t.Fatal("expected attachment failure")
		}
		_ = tx.Rollback()
	case <-time.After(3 * time.Second):
		t.Fatal("insertMessageWithDB blocked: rollback path queried the database while the transaction held the only connection")
	}
	// 事务回滚后数据库仍然可用。
	var count int
	if err := a.db.QueryRow(`SELECT COUNT(*) FROM messages`).Scan(&count); err != nil {
		t.Fatalf("database unusable after rollback: %v", err)
	}
}

// 同一文件夹里两个不同文件共用 Message-ID（MDA 重复投递、两个别名投给同一个人、
// 用户手工复制）是两封邮件，不能把第二个文件从磁盘删掉。
func TestMaildirSyncKeepsDuplicateMessageIDFiles(t *testing.T) {
	a := newTestApp(t)
	root := t.TempDir()
	a.updateConfig(func(cfg *Config) { cfg.MaildirRoot = root })
	mb, err := a.mailboxByAddress(context.Background(), "admin@blue-mail.local")
	if err != nil {
		t.Fatal(err)
	}
	parts := strings.SplitN(mb.Address, "@", 2)
	if len(parts) != 2 {
		t.Fatalf("unexpected mailbox address %q", mb.Address)
	}
	base := filepath.Join(root, parts[1], parts[0], "Maildir")
	dir := filepath.Join(base, "new")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	first := filepath.Join(dir, "1000000001.first")
	second := filepath.Join(dir, "1000000002.second")
	body := func(text string) string {
		return "From: sender@example.test\r\nTo: " + mb.Address + "\r\nSubject: dup\r\nMessage-ID: <dup@example.test>\r\n\r\n" + text
	}
	if err := os.WriteFile(first, []byte(body("FIRST body")), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(second, []byte(body("SECOND body")), 0o600); err != nil {
		t.Fatal(err)
	}

	if _, err := a.syncMaildirOnce(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(first); err != nil {
		t.Fatalf("first file disappeared: %v", err)
	}
	if _, err := os.Stat(second); err != nil {
		t.Fatalf("second file was deleted by maildir sync: %v", err)
	}
	var count int
	if err := a.db.QueryRow(`SELECT COUNT(*) FROM messages WHERE mailbox_id=? AND message_id=?`, mb.ID, "<dup@example.test>").Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 2 {
		t.Fatalf("imported %d messages, want 2 (both files must be indexed)", count)
	}
}

func relativeMaildirPath(t *testing.T, path string) string {
	t.Helper()
	cwd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	rel, err := filepath.Rel(cwd, path)
	if err != nil {
		t.Fatal(err)
	}
	return rel
}

// 根目录仅切换相对和绝对写法时，应用写出的原文不能当成崩溃副本删除，
// 普通来信也不能重复导入。两份同 Message-ID 的独立来信须分别保留。
func TestMaildirRootPathSpelling(t *testing.T) {
	a, box, _, base, _ := maildirCrashFixture(t)
	stopTestWorkers(a)
	clearMailboxMessagesForTest(t, a, box)
	ctx := t.Context()
	abs := a.config().MaildirRoot
	rel := relativeMaildirPath(t, abs)
	a.updateConfig(func(cfg *Config) { cfg.MaildirRoot = rel })
	sent, err := a.ensureFolder(ctx, box, "Sent")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(base, "new"), 0700); err != nil {
		t.Fatal(err)
	}
	const shared = "<shared-path@example.test>"
	outgoing, _ := insertCrashFixtureMessage(t, a, box, sent, "<sent-path@example.test>")
	for _, name := range []string{"first", "second"} {
		writeIncrementalMaildirMessage(t, filepath.Join(base, "new"), name, shared)
	}
	if counts, err := a.syncMaildirOnceDetailed(ctx); err != nil || counts.Imported != 2 || counts.FileErrors != 0 {
		t.Fatalf("initial scan: %+v err=%v", counts, err)
	}
	ids := []string{outgoing}
	for _, subject := range []string{"first", "second"} {
		var id string
		if err := a.db.QueryRow("SELECT id FROM messages WHERE mailbox_id=? AND subject=?", box, subject).Scan(&id); err != nil {
			t.Fatal(err)
		}
		ids = append(ids, id)
	}
	states := make(map[string]maildirMessageState)
	files := make(map[string]os.FileInfo)
	for _, id := range ids {
		state, err := a.maildirMessageState(ctx, id)
		if err != nil || filepath.IsAbs(state.RawPath) {
			t.Fatalf("expected relative path, got %q err=%v", state.RawPath, err)
		}
		states[id] = state
		files[id], err = os.Stat(state.RawPath)
		if err != nil {
			t.Fatal(err)
		}
	}
	for _, root := range []string{abs, rel, abs, abs} {
		if root == a.config().MaildirRoot {
			a.maildirRuns = maildirFullScanEvery - 1
		}
		a.updateConfig(func(cfg *Config) { cfg.MaildirRoot = root })
		counts, err := a.syncMaildirOnceDetailed(ctx)
		if err != nil || counts.FileErrors != 0 || counts.Imported != 0 || counts.Updated != 0 {
			t.Errorf("rescan: %+v err=%v", counts, err)
		}
		if n := messageCountByID(t, a, box, shared); n != 2 {
			t.Errorf("got %d incoming messages, want 2", n)
		}
		for id, want := range states {
			if root == abs {
				want.RawPath, err = filepath.Abs(want.RawPath)
				if err != nil {
					t.Fatal(err)
				}
			}
			got, err := a.maildirMessageState(ctx, id)
			if err != nil || got != want {
				t.Errorf("state=%+v want %+v err=%v", got, want, err)
			}
			if info, err := os.Stat(want.RawPath); err != nil || !os.SameFile(files[id], info) {
				t.Errorf("original file lost: %v", err)
			}
		}
		if t.Failed() {
			return
		}
	}
}

func TestMaildirRootPathSpellingRetriesSkippedUpdate(t *testing.T) {
	a, box, inbox, _, _ := maildirCrashFixture(t)
	stopTestWorkers(a)
	clearMailboxMessagesForTest(t, a, box)
	id, _ := insertCrashFixtureMessage(t, a, box, inbox, "<retry-path@example.test>")
	path := trackedRawPath(t, a, id)
	rel := relativeMaildirPath(t, a.config().MaildirRoot)
	a.updateConfig(func(cfg *Config) { cfg.MaildirRoot = rel })
	if _, err := a.db.Exec("CREATE TRIGGER skip_path BEFORE UPDATE OF raw_path ON messages BEGIN SELECT RAISE(IGNORE); END"); err != nil {
		t.Fatal(err)
	}
	if c, err := a.syncMaildirOnceDetailed(t.Context()); err != nil || c.FileErrors != 1 || c.Imported != 0 || trackedRawPath(t, a, id) != path {
		t.Fatalf("skipped update: %+v err=%v", c, err)
	}
	if _, err := a.db.Exec("DROP TRIGGER skip_path"); err != nil {
		t.Fatal(err)
	}
	if c, err := a.syncMaildirOnceDetailed(t.Context()); err != nil || c.FileErrors != 0 || c.FilesScanned != 1 || c.Imported != 0 || trackedRawPath(t, a, id) != relativeMaildirPath(t, path) {
		t.Fatalf("incremental retry: %+v err=%v", c, err)
	}
}

func TestMaildirRootPathSpellingKeepsSeparateLinks(t *testing.T) {
	a, mb, dir := prepareIncrementalMaildirTest(t)
	stopTestWorkers(a)
	root := a.config().MaildirRoot
	rel := relativeMaildirPath(t, root)
	a.updateConfig(func(cfg *Config) { cfg.MaildirRoot = rel })
	const header = "<linked-path@example.test>"
	first := writeIncrementalMaildirMessage(t, dir, "first", header)
	if c, err := a.syncMaildirOnceDetailed(t.Context()); err != nil || c.Imported != 1 || c.FileErrors != 0 {
		t.Fatalf("first scan: %+v err=%v", c, err)
	}
	// 两个不同目录项可以共享同一 inode，且内容和 Message-ID 完全相同。
	second := filepath.Join(dir, "second.eml")
	if err := os.Link(first, second); err != nil {
		t.Fatal(err)
	}
	a.updateConfig(func(cfg *Config) { cfg.MaildirRoot = root })
	if c, err := a.syncMaildirOnceDetailed(t.Context()); err != nil || c.FileErrors != 0 || c.Imported != 1 || c.Updated != 0 {
		t.Fatalf("rescan: %+v err=%v", c, err)
	}
	if n := messageCountByID(t, a, mb.ID, header); n != 2 {
		t.Fatalf("got %d rows for separate deliveries, want 2", n)
	}
}

func TestMaildirRootPathSpellingCatchAll(t *testing.T) {
	a, box, _, _, mb := maildirCrashFixture(t)
	stopTestWorkers(a)
	clearMailboxMessagesForTest(t, a, box)
	root := a.config().MaildirRoot
	rel := relativeMaildirPath(t, root)
	dir := filepath.Join(root, mb.Domain, "__unregistered__", "Maildir", "new")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	const header = "<catch-path@example.test>"
	path := writeIncrementalMaildirMessage(t, dir, "catch", header)
	a.updateConfig(func(cfg *Config) { cfg.CatchAllEnabled, cfg.MaildirRoot = true, rel })
	if c, err := a.syncMaildirOnceDetailed(t.Context()); err != nil || c.FileErrors != 0 || c.Imported != 1 {
		t.Fatalf("first scan: %+v err=%v", c, err)
	}
	if _, err := a.db.Exec("CREATE TRIGGER skip_path BEFORE UPDATE OF raw_path ON messages BEGIN SELECT RAISE(IGNORE); END"); err != nil {
		t.Fatal(err)
	}
	a.updateConfig(func(cfg *Config) { cfg.MaildirRoot = root })
	if c, err := a.syncMaildirOnceDetailed(t.Context()); err != nil || c.FileErrors != 1 || c.Imported != 0 {
		t.Fatalf("skipped update: %+v err=%v", c, err)
	}
	if _, err := a.db.Exec("DROP TRIGGER skip_path"); err != nil {
		t.Fatal(err)
	}
	if c, err := a.syncMaildirOnceDetailed(t.Context()); err != nil || c.FileErrors != 0 || c.FilesScanned != 1 || c.Imported != 0 {
		t.Fatalf("incremental retry: %+v err=%v", c, err)
	}
	var got string
	if err := a.db.QueryRow("SELECT raw_path FROM messages WHERE mailbox_id IS NULL AND message_id=?", header).Scan(&got); err != nil || got != path {
		t.Fatalf("catch-all path=%q err=%v", got, err)
	}
}

// 客户端可以改写整个文件名，也可以先删除旧邮件再投递另一封同 Message-ID 的邮件。
// 后者即使只替换了等长附件，也不能继承旧邮件的正文、附件和 UID。
func TestMaildirSyncReusedMessageIDAfterRemoval(t *testing.T) {
	for _, tc := range []struct {
		name, sender, body, attachment string
		rename                         bool
	}{
		{"sender", "two", "first", "AAA", false},
		{"body", "one", "other", "AAA", false},
		{"attachment", "one", "first", "BBB", false},
		{"rename", "one", "first", "AAA", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a, mb, dir := prepareIncrementalMaildirTest(t)
			stopTestWorkers(a)
			ctx := t.Context()
			const headerID = "<reused@example.test>"
			write := func(path, sender, body, attachment string) {
				t.Helper()
				raw := "From: " + sender + "@example.test\r\nTo: " + mb.Address + "\r\nMessage-ID: " + headerID + "\r\n" +
					"Content-Type: multipart/mixed; boundary=parts\r\n\r\n" +
					"--parts\r\nContent-Type: text/plain\r\n\r\n" + body + "\r\n" +
					"--parts\r\nContent-Type: application/octet-stream\r\nContent-Disposition: attachment; filename=file.bin\r\n\r\n" + attachment + "\r\n--parts--\r\n"
				if err := os.WriteFile(path, []byte(raw), 0600); err != nil {
					t.Fatal(err)
				}
			}
			old, next := filepath.Join(dir, "old"), filepath.Join(dir, "next")
			write(old, "one", "first", "AAA")
			if counts, err := a.syncMaildirOnceDetailed(ctx); err != nil || counts.Imported != 1 {
				t.Fatalf("initial import %+v, %v", counts, err)
			}
			var oldID string
			var oldUID int64
			if err := a.db.QueryRow("SELECT id,imap_uid FROM messages WHERE raw_path=?", old).Scan(&oldID, &oldUID); err != nil {
				t.Fatal(err)
			}
			if _, err := a.db.Exec("UPDATE messages SET updated_at='2000-01-01' WHERE id=?", oldID); err != nil {
				t.Fatal(err)
			}
			if tc.rename {
				if err := os.Rename(old, next); err != nil {
					t.Fatal(err)
				}
			} else {
				if err := os.Remove(old); err != nil {
					t.Fatal(err)
				}
				write(next, tc.sender, tc.body, tc.attachment)
			}
			forceDirectoryChange(t, dir)
			counts, err := a.syncMaildirOnceDetailed(ctx)
			if err != nil || counts.FileErrors != 0 || counts.Imported != boolInt(!tc.rename) || counts.Cleaned != counts.Imported || counts.Updated != boolInt(tc.rename) {
				t.Errorf("replacement scan %+v, %v", counts, err)
			}
			a.maildirRuns = maildirFullScanEvery - 1
			if full, err := a.syncMaildirOnceDetailed(ctx); err != nil || full.FileErrors != 0 || full.Imported != 0 || full.Updated != 0 || full.Cleaned != 0 {
				t.Fatalf("full scan %+v, %v", full, err)
			}
			if n := messageCountByID(t, a, mb.ID, headerID); n != 1 {
				t.Fatalf("got %d messages, want 1", n)
			}
			var id, sender, body string
			var uid int64
			if err := a.db.QueryRow("SELECT id,imap_uid,from_addr,body_text FROM messages WHERE raw_path=?", next).Scan(&id, &uid, &sender, &body); err != nil {
				t.Fatal(err)
			}
			if (id == oldID) != tc.rename || (uid == oldUID) != tc.rename || sender != tc.sender+"@example.test" || body != tc.body {
				t.Errorf("same id=%v same UID=%v sender=%q body=%q", id == oldID, uid == oldUID, sender, body)
			}
			parts, err := a.attachmentInputsForMessageRaw(ctx, id)
			if err != nil || len(parts) != 1 || string(parts[0].decodedContent) != tc.attachment {
				t.Errorf("unexpected attachment after full scan, count=%d err=%v", len(parts), err)
			}
		})
	}
}

func TestMaildirRenameAfterDeletingEarlierDuplicate(t *testing.T) {
	a, mb, dir := prepareIncrementalMaildirTest(t)
	stopTestWorkers(a)
	ctx := t.Context()
	const header = "<rename-duplicate@example.test>"
	first := writeIncrementalMaildirMessage(t, dir, "first", header)
	second := writeIncrementalMaildirMessage(t, dir, "second", header)
	if counts, err := a.syncMaildirOnceDetailed(ctx); err != nil || counts.Imported != 2 {
		t.Fatalf("initial import %+v, %v", counts, err)
	}
	var id string
	var uid int64
	if err := a.db.QueryRow("SELECT id,imap_uid FROM messages WHERE raw_path=?", second).Scan(&id, &uid); err != nil {
		t.Fatal(err)
	}
	label, err := a.ensureLabel(ctx, mb.ID, "keep", "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a.db.Exec("INSERT INTO message_labels(message_id,label_id,created_at) VALUES(?,?,'')", id, label.ID); err != nil {
		t.Fatal(err)
	}
	// 固定候选顺序，并让两条旧记录都超过缺失清理的宽限期。
	if _, err := a.db.Exec(`UPDATE messages SET created_at=CASE WHEN raw_path=? THEN '2000-01-01' ELSE '2000-01-02' END,
 updated_at='2000-01-02' WHERE mailbox_id=? AND message_id=?`, first, mb.ID, header); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(first); err != nil {
		t.Fatal(err)
	}
	next := filepath.Join(dir, "client-renamed")
	if err := os.Rename(second, next); err != nil {
		t.Fatal(err)
	}
	forceDirectoryChange(t, dir)
	if counts, err := a.syncMaildirOnceDetailed(ctx); err != nil || counts.FileErrors != 0 || counts.Imported != 0 || counts.Updated != 1 || counts.Cleaned != 1 {
		t.Errorf("rename scan %+v, %v", counts, err)
	}
	a.maildirRuns = maildirFullScanEvery - 1
	if counts, err := a.syncMaildirOnceDetailed(ctx); err != nil || counts.FileErrors != 0 || counts.Imported != 0 || counts.Updated != 0 || counts.Cleaned != 0 {
		t.Errorf("full scan %+v, %v", counts, err)
	}
	if n := messageCountByID(t, a, mb.ID, header); n != 1 {
		t.Errorf("got %d messages, want only the renamed one", n)
	}
	var gotID string
	var gotUID int64
	var labeled bool
	if err := a.db.QueryRow(`SELECT id,imap_uid,EXISTS(SELECT 1 FROM message_labels WHERE message_id=m.id AND label_id=?)
 FROM messages m WHERE mailbox_id=? AND raw_path=?`, label.ID, mb.ID, next).Scan(&gotID, &gotUID, &labeled); err != nil {
		t.Fatal(err)
	}
	if gotID != id || gotUID != uid || !labeled {
		t.Errorf("renamed message kept ID=%v, UID=%v, label=%v", gotID == id, gotUID == uid, labeled)
	}
}

func TestMaildirRenameRetriesUnresolvedDuplicates(t *testing.T) {
	a, mb, dir := prepareIncrementalMaildirTest(t)
	stopTestWorkers(a)
	ctx := t.Context()
	const header = "<identical@example.test>"
	first := writeIncrementalMaildirMessage(t, dir, "first", header)
	raw, err := os.ReadFile(first)
	if err != nil {
		t.Fatal(err)
	}
	second := filepath.Join(dir, "second")
	if err := os.WriteFile(second, raw, 0600); err != nil {
		t.Fatal(err)
	}
	if counts, err := a.syncMaildirOnceDetailed(ctx); err != nil || counts.Imported != 2 {
		t.Fatalf("initial import %+v, %v", counts, err)
	}
	// 让内容比对的读取失败。身份未确定前两行都不能被缺失清理删除。
	if _, err := a.db.Exec("UPDATE messages SET updated_at='2000-01-01',has_attachments='invalid' WHERE mailbox_id=? AND message_id=?", mb.ID, header); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(first); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(second, filepath.Join(dir, "renamed")); err != nil {
		t.Fatal(err)
	}
	forceDirectoryChange(t, dir)
	if counts, err := a.syncMaildirOnceDetailed(ctx); err != nil || counts.FileErrors != 1 || counts.Imported != 0 || counts.Updated != 0 || counts.Cleaned != 0 {
		t.Fatalf("failed comparison %+v, %v", counts, err)
	}
	if _, err := a.db.Exec("UPDATE messages SET has_attachments=0 WHERE mailbox_id=? AND message_id=?", mb.ID, header); err != nil {
		t.Fatal(err)
	}
	// 无需再次改动目录。两封内容完全相同且都缺少稳定文件名，不猜测原 ID。
	if counts, err := a.syncMaildirOnceDetailed(ctx); err != nil || counts.FileErrors != 0 || counts.Imported != 1 || counts.Updated != 0 || counts.Cleaned != 2 {
		t.Fatalf("retry scan %+v, %v", counts, err)
	}
	if n := messageCountByID(t, a, mb.ID, header); n != 1 {
		t.Errorf("got %d messages, want 1", n)
	}
}

func TestMaildirClientRenameLocalPlainText(t *testing.T) {
	a, box, folder, base, mb := maildirCrashFixture(t)
	stopTestWorkers(a)
	id, _ := insertCrashFixtureMessage(t, a, box, folder, "<local-rename@example.test>")
	path := filepath.Join(base, "cur", "client"+maildirFlagSeparator()+"S")
	if err := os.Rename(trackedRawPath(t, a, id), path); err != nil {
		t.Fatal(err)
	}
	added, changed, err := a.syncMaildirFile(t.Context(), mb, maildirFolder{ID: folder, Name: "Inbox"}, path)
	if err != nil || added || !changed || trackedRawPath(t, a, id) != path {
		t.Fatalf("renamed local message added=%v changed=%v err=%v", added, changed, err)
	}
}

func TestMaildirRenameMatchesSameNameAttachmentsOnce(t *testing.T) {
	a, box, folder, _, _ := maildirCrashFixture(t)
	stopTestWorkers(a)
	ctx := t.Context()
	part := func(text string) AttachmentInput {
		return AttachmentInput{Filename: "same.bin", ContentType: "application/octet-stream", contentDecoded: true, decodedContent: []byte(text)}
	}
	x, y := part("AAA"), part("BBB")
	msg := storedMessage{MailboxID: box, FolderID: folder, MessageUID: newID("uid"), MessageID: "<same-name@example.test>", SentAt: a.now(), ReceivedAt: a.now()}
	id, err := a.insertMessage(ctx, msg, []AttachmentInput{x, y})
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		parts []AttachmentInput
		want  bool
	}{
		{[]AttachmentInput{y, x}, true},
		{[]AttachmentInput{x, x}, false},
		{[]AttachmentInput{x}, false},
	} {
		if same, err := a.maildirAttachmentsMatch(ctx, id, tc.parts); err != nil || same != tc.want {
			t.Errorf("attachment match=%v want=%v err=%v", same, tc.want, err)
		}
	}
}

// 在 Sent 文件夹里把邮件标为未读，不能被下一轮同步翻回已读。
func TestMarkUnreadInSentSurvivesMaildirSync(t *testing.T) {
	a := newTestApp(t)
	a.updateConfig(func(cfg *Config) { cfg.MaildirRoot = t.TempDir() })
	ctx := context.Background()
	mailboxID := adminMailboxIDForTest(t, a)
	mb, err := a.mailboxByID(ctx, mailboxID)
	if err != nil {
		t.Fatal(err)
	}
	sentID, err := a.ensureFolder(ctx, mailboxID, "Sent")
	if err != nil {
		t.Fatal(err)
	}
	now := a.now().UTC()
	msg := storedMessage{
		MailboxID:  mailboxID,
		FolderID:   sentID,
		MessageUID: newID("uid"),
		MessageID:  "<sent-unread@example.test>",
		Subject:    "sent",
		From:       mb.Address,
		To:         []string{"person@example.test"},
		SentAt:     now,
		ReceivedAt: now,
		BodyText:   "body",
		IsRead:     true,
	}
	id, err := a.insertMessage(ctx, msg, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := a.writeStoredMessageToMaildir(ctx, id, msg, nil); err != nil {
		t.Fatal(err)
	}
	read := false
	if err := a.updateMessageMaildirFlags(ctx, id, &read, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := a.syncMaildirOnce(ctx); err != nil {
		t.Fatal(err)
	}
	var isRead int
	var rawPath string
	if err := a.db.QueryRow(`SELECT is_read,COALESCE(raw_path,'') FROM messages WHERE id=?`, id).Scan(&isRead, &rawPath); err != nil {
		t.Fatal(err)
	}
	if isRead != 0 {
		t.Fatalf("message flipped back to read after sync, path=%s", rawPath)
	}
}

// 没有 Message-ID 的邮件，在 new/ → cur/ 改名后必须还是同一行；随机合成
// id 会让它被当成新邮件重复导入，原行随后被 cleanup 删掉。
func TestMaildirRenameKeepsSyntheticMessageID(t *testing.T) {
	a := newTestApp(t)
	root := t.TempDir()
	a.updateConfig(func(cfg *Config) { cfg.MaildirRoot = root })
	ctx := context.Background()
	mb, err := a.mailboxByAddress(ctx, "admin@blue-mail.local")
	if err != nil {
		t.Fatal(err)
	}
	parts := strings.SplitN(mb.Address, "@", 2)
	base := filepath.Join(root, parts[1], parts[0], "Maildir")
	newDir := filepath.Join(base, "new")
	curDir := filepath.Join(base, "cur")
	if err := os.MkdirAll(newDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(curDir, 0o755); err != nil {
		t.Fatal(err)
	}
	oldPath := filepath.Join(newDir, "1000000001.nomsgid")
	body := "From: sender@example.test\r\nTo: " + mb.Address + "\r\nSubject: no message id\r\n\r\nbody"
	if err := os.WriteFile(oldPath, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := a.syncMaildirOnce(ctx); err != nil {
		t.Fatal(err)
	}
	var firstID, firstMessageID string
	if err := a.db.QueryRow(`SELECT id,message_id FROM messages WHERE raw_path=?`, oldPath).Scan(&firstID, &firstMessageID); err != nil {
		t.Fatalf("first import missing: %v", err)
	}
	newPath := filepath.Join(curDir, "1000000001.nomsgid:2,S")
	if err := os.Rename(oldPath, newPath); err != nil {
		t.Fatal(err)
	}
	if _, err := a.syncMaildirOnce(ctx); err != nil {
		t.Fatal(err)
	}
	var count int
	if err := a.db.QueryRow(`SELECT COUNT(*) FROM messages WHERE mailbox_id=? AND message_id=?`, mb.ID, firstMessageID).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 1 {
		t.Fatalf("synthetic message duplicated after rename: count=%d", count)
	}
	var id, rawPath string
	var read int
	if err := a.db.QueryRow(`SELECT id,raw_path,is_read FROM messages WHERE mailbox_id=? AND message_id=?`, mb.ID, firstMessageID).Scan(&id, &rawPath, &read); err != nil {
		t.Fatal(err)
	}
	if id != firstID || rawPath != newPath || intBool(read) != true {
		t.Fatalf("rename not applied to original row: id=%s path=%s read=%d", id, rawPath, read)
	}
}

// catch-all 邮件从 new/x 改名到 cur/x:2,S 后，旧行必须被认领，而不是插入第二行。
// 这里同时覆盖 SQLite 单连接：认领时不能一边遍历 rows 一边 UPDATE。
func TestUnregisteredCatchAllAdoptsRenamedFile(t *testing.T) {
	a := newTestApp(t)
	ctx := context.Background()
	// 必须在 MaildirRoot 之下：认领前的越界路径检查会跳过库里的外部路径。
	// 测试默认配置里 MaildirRoot 为空，这里显式给一个临时目录。
	maildirRoot := t.TempDir()
	a.updateConfig(func(cfg *Config) { cfg.MaildirRoot = maildirRoot })
	maildirBase := filepath.Join(maildirRoot, "example.test", "catch", "catch")
	if err := os.MkdirAll(filepath.Join(maildirBase, "new"), 0o755); err != nil {
		t.Fatal(err)
	}
	oldPath := filepath.Join(maildirBase, "new", "old-missing")
	newPath := filepath.Join(maildirBase, "cur", "renamed-file")
	now := a.now().UTC().Format(time.RFC3339Nano)
	if _, err := a.db.ExecContext(ctx, `INSERT INTO messages(id,mailbox_id,recipient_addr,message_uid,message_id,subject,from_addr,to_addrs,sent_at,received_at,snippet,body_text,body_html,raw_path,created_at,updated_at)
		VALUES(?,NULL,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`, newID("msg"), "catch@example.test", newID("uid"), "<catchall@example.test>", "catch-all", "sender@example.test", "[]", now, now, "", "body", "", oldPath, now, now); err != nil {
		t.Fatal(err)
	}
	msg := storedMessage{RawPath: newPath, MessageID: "<catchall@example.test>", RecipientAddr: "catch@example.test", From: "sender@example.test"}
	ok, err := a.unregisteredMaildirMessageExists(ctx, &msg)
	if err != nil {
		t.Fatalf("adopt renamed catch-all: %v", err)
	}
	if !ok {
		t.Fatal("renamed catch-all file was not adopted")
	}
	var stored string
	if err := a.db.QueryRow(`SELECT raw_path FROM messages WHERE message_id=?`, "<catchall@example.test>").Scan(&stored); err != nil {
		t.Fatal(err)
	}
	if stored != newPath {
		t.Fatalf("raw_path=%q, want %q", stored, newPath)
	}
}

// 外部 MUA / Dovecot 把 cur/…:2,S 改名成 cur/…:2,（去掉 \\Seen）后，同步必须既改库、
// 又把这次变化算成「客户端可见」——否则 publishSyncEventForCounts 不会推事件，
// 开着网页的用户要等整页刷新才看到未读状态。
func TestExternalSeenFlagChangeIsClientVisible(t *testing.T) {
	a := newTestApp(t)
	a.updateConfig(func(cfg *Config) { cfg.MaildirRoot = t.TempDir() })
	ctx := context.Background()
	mailboxID := adminMailboxIDForTest(t, a)
	mb, err := a.mailboxByID(ctx, mailboxID)
	if err != nil {
		t.Fatal(err)
	}
	inboxID, err := a.ensureFolder(ctx, mailboxID, "Inbox")
	if err != nil {
		t.Fatal(err)
	}
	now := a.now().UTC()
	msg := storedMessage{
		MailboxID:  mailboxID,
		FolderID:   inboxID,
		MessageUID: newID("uid"),
		MessageID:  "<ext-seen@example.test>",
		Subject:    "ext",
		From:       mb.Address,
		To:         []string{"person@example.test"},
		SentAt:     now,
		ReceivedAt: now,
		BodyText:   "body",
		IsRead:     true,
	}
	id, err := a.insertMessage(ctx, msg, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := a.writeStoredMessageToMaildir(ctx, id, msg, nil); err != nil {
		t.Fatal(err)
	}
	var rawPath string
	if err := a.db.QueryRow(`SELECT COALESCE(raw_path,'') FROM messages WHERE id=?`, id).Scan(&rawPath); err != nil {
		t.Fatal(err)
	}
	if rawPath == "" {
		t.Fatal("no raw_path")
	}
	// 第一轮：让同步把这条文件登记为 known。
	if _, err := a.syncMaildirOnceDetailed(ctx); err != nil {
		t.Fatal(err)
	}
	if !strings.HasSuffix(rawPath, ":2,S") && !strings.HasSuffix(rawPath, ":2,FS") {
		t.Fatalf("expected Seen flag in name, got %s", rawPath)
	}
	var uidBefore int64
	if err := a.db.QueryRow(`SELECT COALESCE(imap_uid,0) FROM messages WHERE id=?`, id).Scan(&uidBefore); err != nil {
		t.Fatal(err)
	}
	// Dovecot 把 S 去掉。
	renamed := strings.Replace(rawPath, ":2,S", ":2,", 1)
	if err := os.Rename(rawPath, renamed); err != nil {
		t.Fatal(err)
	}
	counts, err := a.syncMaildirOnceDetailed(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var isRead int
	var dbPath string
	var uidAfter int64
	if err := a.db.QueryRow(`SELECT is_read,COALESCE(raw_path,''),COALESCE(imap_uid,0) FROM messages WHERE id=?`, id).Scan(&isRead, &dbPath, &uidAfter); err != nil {
		t.Fatal(err)
	}
	if isRead != 0 {
		t.Fatalf("db still says read after external flag change")
	}
	if dbPath != renamed {
		t.Fatalf("raw_path not updated to renamed file: %q != %q", dbPath, renamed)
	}
	if uidBefore != 0 && uidAfter != uidBefore {
		t.Fatalf("flag change rotated IMAP uid: %d -> %d (clients would refetch the message)", uidBefore, uidAfter)
	}
	if counts.clientVisibleChanges() == 0 {
		t.Fatalf("external flag change not client-visible, no sync event would be published: %+v", counts)
	}
}

func TestMaildirFlagsRollbackOnDatabaseFailure(t *testing.T) {
	a, mailboxID, folderID, _, _ := maildirCrashFixture(t)
	clearMailboxMessagesForTest(t, a, mailboxID)
	id, _ := insertCrashFixtureMessage(t, a, mailboxID, folderID, "<flags-rollback@example.test>")
	ctx := t.Context()
	msg := &MailMessage{ID: id, MailboxID: mailboxID, FolderID: folderID}
	original := trackedRawPath(t, a, id)
	if _, err := a.db.Exec(`CREATE TRIGGER fail_flags BEFORE UPDATE OF is_read,is_starred ON messages BEGIN SELECT RAISE(ABORT, 'flags failed'); END`); err != nil {
		t.Fatal(err)
	}
	for _, op := range []func() error{
		func() error { return a.applyMessageRead(ctx, msg, true) },
		func() error { return a.applyMessageStar(ctx, msg, true) },
		func() error {
			n, err := a.markFolderRead(ctx, mailboxID, folderID)
			if n != 0 {
				t.Fatalf("read-all updated %d", n)
			}
			return err
		},
	} {
		if err := op(); err == nil {
			t.Fatal("expected database error")
		}
		state, err := a.maildirMessageState(ctx, id)
		if err != nil || state.RawPath != original || state.IsRead || state.IsStarred {
			t.Fatalf("inconsistent state %+v err=%v", state, err)
		}
		if _, err := os.Stat(original); err != nil {
			t.Fatal(err)
		}
	}
}

func TestReadAllSkipsMessageMovedAfterSelection(t *testing.T) {
	a, mailboxID, folderID, _, _ := maildirCrashFixture(t)
	ctx := t.Context()
	id, _ := insertCrashFixtureMessage(t, a, mailboxID, folderID, "<moved-before-read@example.test>")
	archive, err := a.ensureFolder(ctx, mailboxID, "Archive")
	if err != nil {
		t.Fatal(err)
	}
	if err := a.moveMessageMaildir(ctx, id, archive); err != nil {
		t.Fatal(err)
	}
	if updated, err := a.markFolderMessagesRead(ctx, unreadFolderScope(mailboxID, folderID), []string{id}); err != nil || len(updated) != 0 {
		t.Fatalf("updated=%v err=%v", updated, err)
	}
	state, err := a.maildirMessageState(ctx, id)
	if err != nil || state.IsRead || state.FolderID != archive {
		t.Fatalf("state=%+v err=%v", state, err)
	}
}

func TestMaildirMoveRollbackWhenRowUpdateSkipped(t *testing.T) {
	for _, mode := range []string{"rename", "database", "rebuild"} {
		t.Run(mode, func(t *testing.T) {
			a, mb, inbox, _, _ := maildirCrashFixture(t)
			stopTestWorkers(a)
			id, _ := insertCrashFixtureMessage(t, a, mb, inbox, "<move-skip@example.test>")
			old := trackedRawPath(t, a, id)
			if mode == "database" {
				a.updateConfig(func(c *Config) { c.MaildirRoot = "" })
			}
			if mode == "rebuild" {
				if err := os.Remove(old); err != nil {
					t.Fatal(err)
				}
			}
			dest, err := a.ensureFolder(t.Context(), mb, "Archive")
			if err != nil {
				t.Fatal(err)
			}
			metadata := func() (v [3]int64) {
				t.Helper()
				if err := a.db.QueryRow("SELECT s.highest_modseq,d.highest_modseq,d.uid_next FROM folders s,folders d WHERE s.id=? AND d.id=?", inbox, dest).Scan(&v[0], &v[1], &v[2]); err != nil {
					t.Fatal(err)
				}
				return
			}
			before := metadata()
			if _, err := a.db.Exec("CREATE TRIGGER skip_move BEFORE UPDATE OF folder_id ON messages BEGIN SELECT RAISE(IGNORE); END"); err != nil {
				t.Fatal(err)
			}
			if err := a.moveMessageMaildir(t.Context(), id, dest); err == nil {
				t.Error("reported success when no message moved")
			}
			if after := metadata(); after != before {
				t.Errorf("folder metadata advanced from %v to %v", before, after)
			}
			if got := trackedRawPath(t, a, id); got != old || folderIDOfMessage(t, a, id) != inbox {
				t.Fatalf("unexpected message path %q", got)
			}
			if mode != "rebuild" {
				if _, err := os.Stat(old); err != nil {
					t.Fatal(err)
				}
			}
		})
	}
}

func TestMaildirSyncRollsBackSkippedStateUpdate(t *testing.T) {
	for _, move := range []bool{false, true} {
		name := "flags"
		if move {
			name = "move"
		}
		t.Run(name, func(t *testing.T) {
			ctx := t.Context()
			a, mb, inbox, base, _ := maildirCrashFixture(t)
			stopTestWorkers(a)
			id, msg := insertCrashFixtureMessage(t, a, mb, inbox, "<sync-skip@example.test>")
			original, err := a.maildirMessageState(ctx, id)
			if err != nil {
				t.Fatal(err)
			}
			archive, err := a.ensureFolder(ctx, mb, "Archive")
			if err != nil {
				t.Fatal(err)
			}
			path, folder := original.RawPath, inbox
			if move {
				folder = archive
				path = filepath.Join(maildirFolderPath(base, "Archive"), "cur", filepath.Base(path))
				if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
					t.Fatal(err)
				}
				if err := os.Rename(original.RawPath, path); err != nil {
					t.Fatal(err)
				}
			}
			metadata := func() (v [3]int64) {
				t.Helper()
				if err := a.db.QueryRow("SELECT s.highest_modseq,d.highest_modseq,d.uid_next FROM folders s,folders d WHERE s.id=? AND d.id=?", inbox, archive).Scan(&v[0], &v[1], &v[2]); err != nil {
					t.Fatal(err)
				}
				return
			}
			before := metadata()
			if _, err := a.db.Exec("CREATE TRIGGER skip_sync BEFORE UPDATE OF raw_path ON messages BEGIN SELECT RAISE(IGNORE); END"); err != nil {
				t.Fatal(err)
			}
			raw, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			msg.FolderID, msg.RawPath, msg.IsRead = folder, path, true
			sync := func() (bool, error) {
				return a.syncExistingMaildirMessageState(ctx, maildirMailbox{ID: mb}, &msg, nil, raw)
			}
			if changed, err := sync(); changed || err == nil {
				t.Errorf("skipped update changed=%v err=%v", changed, err)
			}
			if got := metadata(); got != before {
				t.Errorf("skipped update advanced metadata %v -> %v", before, got)
			}
			if state, err := a.maildirMessageState(ctx, id); err != nil || state != original {
				t.Fatalf("message changed: %+v err=%v", state, err)
			}
			if _, err := a.db.Exec("DROP TRIGGER skip_sync"); err != nil {
				t.Fatal(err)
			}
			if changed, err := sync(); !changed || err != nil {
				t.Fatalf("retry changed=%v err=%v", changed, err)
			}
			want := before
			want[0]++
			uid, seq := original.IMAPUID, want[0]
			if move {
				want[1]++
				want[2]++
				uid, seq = before[2], want[1]
			}
			if got := metadata(); got != want {
				t.Errorf("retry metadata=%v want %v", got, want)
			}
			if state, err := a.maildirMessageState(ctx, id); err != nil || state.FolderID != folder || state.RawPath != path || !state.IsRead || state.IMAPUID != uid || state.IMAPModSeq != seq {
				t.Fatalf("retry state %+v err=%v", state, err)
			}
		})
	}
}

func TestMaildirSyncRetriesFailedMoveWithoutDeletingOriginal(t *testing.T) {
	a, mb, inbox, base, _ := maildirCrashFixture(t)
	stopTestWorkers(a)
	clearMailboxMessagesForTest(t, a, mb)
	ctx := t.Context()
	id, msg := insertCrashFixtureMessage(t, a, mb, inbox, "<retry-move@example.test>")
	gone, _ := insertCrashFixtureMessage(t, a, mb, inbox, "<gone@example.test>")
	if err := os.Remove(trackedRawPath(t, a, gone)); err != nil {
		t.Fatal(err)
	}
	archive, err := a.ensureFolder(ctx, mb, "Archive")
	if err != nil {
		t.Fatal(err)
	}
	old := trackedRawPath(t, a, id)
	moved := filepath.Join(maildirFolderPath(base, "Archive"), "cur", filepath.Base(old))
	if err := os.MkdirAll(filepath.Dir(moved), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(old, moved); err != nil {
		t.Fatal(err)
	}
	if _, err := a.db.Exec("UPDATE messages SET updated_at=? WHERE id IN (?,?)", a.now().UTC().Add(-10*time.Minute).Format(time.RFC3339Nano), id, gone); err != nil {
		t.Fatal(err)
	}
	if _, err := a.db.Exec("CREATE TRIGGER fail_move BEFORE UPDATE OF raw_path ON messages BEGIN SELECT RAISE(ABORT, 'move failed'); END"); err != nil {
		t.Fatal(err)
	}
	counts, err := a.syncMaildirOnceDetailed(ctx)
	if err != nil || counts.FileErrors != 1 || counts.Cleaned != 1 || counts.Updated != 0 {
		t.Errorf("failed scan %+v err=%v", counts, err)
	}
	if got := messageCountByID(t, a, mb, msg.MessageID); got != 1 {
		t.Fatalf("failed move left %d message rows", got)
	}
	if _, err := a.db.Exec("DROP TRIGGER fail_move"); err != nil {
		t.Fatal(err)
	}
	counts, err = a.syncMaildirOnceDetailed(ctx)
	if err != nil || counts.FileErrors != 0 || counts.Updated != 1 || counts.Cleaned != 0 || counts.Imported != 0 {
		t.Fatalf("retry scan %+v err=%v", counts, err)
	}
	if got := trackedRawPath(t, a, id); got != moved || folderIDOfMessage(t, a, id) != archive {
		t.Fatalf("retry failed to adopt %q, got %q", moved, got)
	}
}

func TestMaildirRenamePreservesOccupiedDestination(t *testing.T) {
	a, mb, inbox, base, _ := maildirCrashFixture(t)
	stopTestWorkers(a)
	ctx := t.Context()
	archive, err := a.ensureFolder(ctx, mb, "Archive")
	if err != nil {
		t.Fatal(err)
	}
	for _, operation := range []string{"move", "read"} {
		t.Run(operation, func(t *testing.T) {
			id, _ := insertCrashFixtureMessage(t, a, mb, inbox, "<"+operation+"@example.test>")
			original := trackedRawPath(t, a, id)
			raw, err := os.ReadFile(original)
			if err != nil {
				t.Fatal(err)
			}
			dest := maildirPathWithFlags(original, true, false)
			if operation == "move" {
				dest = maildirPathWithFlags(filepath.Join(maildirFolderPath(base, "Archive"), "cur", filepath.Base(original)), false, false)
			}
			if err := os.MkdirAll(filepath.Dir(dest), 0755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(dest, []byte("other message"), 0600); err != nil {
				t.Fatal(err)
			}
			if operation == "move" {
				err = a.moveMessageMaildir(ctx, id, archive)
			} else {
				err = a.applyMessageRead(ctx, &MailMessage{ID: id}, true)
			}
			if err == nil {
				t.Error("rename to occupied path succeeded")
			}
			for path, want := range map[string]string{original: string(raw), dest: "other message"} {
				if got, err := os.ReadFile(path); err != nil || string(got) != want {
					t.Errorf("changed file %q: %v", path, err)
				}
			}
			if state, err := a.maildirMessageState(ctx, id); err != nil || state.RawPath != original || state.FolderID != inbox || state.IsRead {
				t.Errorf("state=%+v err=%v", state, err)
			}
		})
	}
}

func TestUnregisteredCatchAllSeparatesSenders(t *testing.T) {
	a, box, _, _, mb := maildirCrashFixture(t)
	stopTestWorkers(a)
	clearMailboxMessagesForTest(t, a, box)
	a.updateConfig(func(c *Config) { c.CatchAllEnabled = true })
	ctx := t.Context()
	const header = "<shared@example.test>"
	const remote = "remote@example.test"
	recipient := "unknown@" + mb.Domain
	now := a.now().UTC()
	local := storedMessage{MessageID: header, From: mb.Address, To: []string{recipient}, BodyText: "local", SentAt: now, ReceivedAt: now}
	if err := a.deliverLocalRecipients(ctx, "local-source", local.To, local, nil); err != nil {
		t.Fatal(err)
	}
	check := func(sender, body, path string) {
		t.Helper()
		var n int
		err := a.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM messages WHERE mailbox_id IS NULL
 AND recipient_addr=? AND message_id=? AND from_addr=? AND body_text=? AND raw_path=?`, recipient, header, sender, body, path).Scan(&n)
		if err != nil || n != 1 {
			t.Errorf("%s copies with expected body and path = %d, err=%v", body, n, err)
		}
	}
	check(local.From, local.BodyText, "")
	base := filepath.Join(a.config().MaildirRoot, mb.Domain, internalCatchAllLocalPart, "Maildir")
	write := func(dir, sender, body string) string {
		t.Helper()
		path := filepath.Join(base, dir, body)
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		raw := "From: Sender <" + sender + ">\r\nTo: " + recipient + "\r\nMessage-ID: " + header + "\r\n\r\n" + body
		if err := os.WriteFile(path, []byte(raw), 0600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	scan := func(want int) {
		t.Helper()
		if got, err := a.syncMaildirOnceDetailed(ctx); err != nil || got.FileErrors != 0 || got.Imported != want {
			t.Errorf("scan imported %d, want %d, file errors=%d err=%v", got.Imported, want, got.FileErrors, err)
		}
	}
	remotePath := write("new", remote, "remote")
	scan(1)
	check(local.From, local.BodyText, "")
	check(remote, "remote", remotePath)

	// The local copy can still claim its own file after the other sender arrived.
	localPath := write("cur", local.From, local.BodyText)
	scan(0)
	scan(0)
	check(local.From, local.BodyText, localPath)
	check(remote, "remote", remotePath)
}

func TestUnregisteredCatchAllClaimsOnePlaceholderPerFile(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	root := t.TempDir()
	a.updateConfig(func(c *Config) { c.MaildirRoot = root })
	ctx := t.Context()
	const recipient = "catch@example.test"
	const header = "<shared@example.test>"
	mb := maildirMailbox{Address: recipient, RecipientDomain: "example.test", Unregistered: true}
	raw := []byte("From: sender@example.test\r\nTo: " + recipient + "\r\nMessage-ID: " + header + "\r\n\r\nbody")
	for range 2 {
		_, err := a.insertMessage(ctx, storedMessage{RecipientAddr: recipient, MessageID: header, MessageUID: newID("uid"), From: "sender@example.test", To: []string{recipient}, SentAt: a.now(), ReceivedAt: a.now(), BodyText: "body"}, nil)
		if err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range []string{"first", "first", "second"} {
		path := filepath.Join(root, name)
		if err := os.WriteFile(path, raw, 0600); err != nil {
			t.Fatal(err)
		}
		if added, err := a.syncUnregisteredMaildirFile(ctx, mb, path); err != nil || added {
			t.Fatalf("%s added=%t err=%v", name, added, err)
		}
		var n int
		if err := a.db.QueryRow("SELECT COUNT(*) FROM messages WHERE raw_path=?", path).Scan(&n); err != nil || n != 1 {
			t.Errorf("%s bound to %d messages, err=%v", name, n, err)
		}
	}
}

func TestUnregisteredCatchAllRejectsSkippedClaim(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	ctx := t.Context()
	const recipient = "catch@example.test"
	const header = "<claim@example.test>"
	msg := storedMessage{RecipientAddr: recipient, MessageID: header, MessageUID: newID("uid"), ReceivedAt: a.now()}
	if _, err := a.insertMessage(ctx, msg, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := a.db.Exec("CREATE TRIGGER skip_claim BEFORE UPDATE OF raw_path ON messages BEGIN SELECT RAISE(IGNORE); END"); err != nil {
		t.Fatal(err)
	}
	msg.RawPath = "new-path"
	if ok, err := a.unregisteredMaildirMessageExists(ctx, &msg); err == nil || ok {
		t.Fatalf("skipped update reported as claimed=%v err=%v", ok, err)
	}
}

func TestMaildirFlagsPreserveOtherClientState(t *testing.T) {
	for _, sep := range []string{":2,", "!2,"} {
		file := filepath.Join("Maildir", "cur", "unique"+sep+"DFRSta,extra=FS")
		path := maildirPathWithFlags(file, false, false)
		if got, want := filepath.Base(path), "unique"+sep+"DRat,extra=FS"; got != want {
			t.Errorf("cleared flags %q want %q", got, want)
		}
		if read, starred := maildirFlagsFromPath(path, "Inbox"); read || starred {
			t.Errorf("flags after clearing: read=%v starred=%v", read, starred)
		}
		restored := maildirPathWithFlags(path, true, true)
		if got, want := filepath.Base(restored), "unique"+sep+"DFRSat,extra=FS"; got != want {
			t.Errorf("restored flags %q want %q", got, want)
		}
		if again := maildirPathWithFlags(restored, true, true); again != restored {
			t.Errorf("unstable filename %q", again)
		}
	}
}

func TestMaildirSyncMatchesRenamedDuplicatesByFilename(t *testing.T) {
	a, _, folder, base, mb := maildirCrashFixture(t)
	stopTestWorkers(a)
	ctx := t.Context()
	for _, sub := range []string{"new", "cur"} {
		if err := os.MkdirAll(filepath.Join(base, sub), 0700); err != nil {
			t.Fatal(err)
		}
	}
	for _, catchAll := range []bool{false, true} {
		recipient := "catch@example.test"
		header := "<duplicate@example.test>"
		syncFile := func(path string) bool {
			t.Helper()
			if catchAll {
				added, err := a.syncUnregisteredMaildirFile(ctx, maildirMailbox{Address: recipient, RecipientDomain: "example.test", Unregistered: true}, path)
				if err != nil {
					t.Fatal(err)
				}
				return added
			}
			added, _, err := a.syncMaildirFile(ctx, mb, maildirFolder{ID: folder, Name: "Inbox"}, path)
			if err != nil {
				t.Fatal(err)
			}
			return added
		}
		names := []string{"first", "second"}
		if catchAll {
			names = []string{"catch-first", "catch-second"}
		}
		ids := make(map[string]string)
		for _, name := range names {
			old := filepath.Join(base, "new", name)
			if err := os.WriteFile(old, []byte("From: sender@example.test\r\nTo: "+recipient+"\r\nMessage-ID: "+header+"\r\n\r\n"+name), 0600); err != nil {
				t.Fatal(err)
			}
			if !syncFile(old) {
				t.Fatal("initial import skipped")
			}
			var id string
			if err := a.db.QueryRow("SELECT id FROM messages WHERE raw_path=?", old).Scan(&id); err != nil {
				t.Fatal(err)
			}
			ids[name] = id
		}
		// 两封邮件同时改名，后写入的邮件先被扫描。
		if _, err := a.db.Exec("UPDATE messages SET created_at='2001-01-01T00:00:00Z' WHERE id=?", ids[names[0]]); err != nil {
			t.Fatal(err)
		}
		for _, name := range names {
			if err := os.Rename(filepath.Join(base, "new", name), filepath.Join(base, "cur", name+maildirFlagSeparator()+"S")); err != nil {
				t.Fatal(err)
			}
		}
		for _, name := range []string{names[1], names[0]} {
			path := filepath.Join(base, "cur", name+maildirFlagSeparator()+"S")
			if syncFile(path) {
				t.Fatal("duplicate import")
			}
			if got := trackedRawPath(t, a, ids[name]); got != path {
				t.Errorf("%s now tracks %q", name, got)
			}
		}
	}
}

func TestMaildirImportEnforcesRawSizeLimit(t *testing.T) {
	a, _, folderID, base, mb := maildirCrashFixture(t)
	stopTestWorkers(a)
	dir := filepath.Join(base, "new")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "large")
	if err := os.WriteFile(path, []byte("From: sender@example.test\r\nSubject: test\r\n\r\nbody"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Truncate(path, maxMaildirRawMessageBytes+1); err != nil {
		t.Fatal(err)
	}
	folder := maildirFolder{ID: folderID, Name: "Inbox"}
	if added, changed, err := a.syncMaildirFile(t.Context(), mb, folder, path); added || changed || !errors.Is(err, errMaildirRawMessageTooLarge) {
		t.Fatalf("mailbox import added=%t changed=%t err=%v", added, changed, err)
	}
	if added, err := a.syncUnregisteredMaildirFile(t.Context(), mb, path); added || !errors.Is(err, errMaildirRawMessageTooLarge) {
		t.Fatalf("catch-all import added=%t err=%v", added, err)
	}
	if info, err := os.Stat(path); err != nil || info.Size() != maxMaildirRawMessageBytes+1 {
		t.Fatalf("raw message changed: info=%v err=%v", info, err)
	}
}

func TestMaildirImportRawReadBoundaries(t *testing.T) {
	base := t.TempDir()
	if err := os.WriteFile(filepath.Join(base, "message"), []byte("mail"), 0600); err != nil {
		t.Fatal(err)
	}
	root, err := os.OpenRoot(base)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	if raw, err := readMaildirRawMessage(root, "message", 4); err != nil || string(raw) != "mail" {
		t.Fatalf("read at boundary=%q err=%v", raw, err)
	}
	if _, err := readMaildirRawMessage(root, "message", 3); !errors.Is(err, errMaildirRawMessageTooLarge) {
		t.Fatalf("over limit: %v", err)
	}
	if err := os.Mkdir(filepath.Join(base, "cur"), 0700); err != nil {
		t.Fatal(err)
	}
	if _, err := readMaildirRawMessage(root, "cur", 10); !errors.Is(err, errMaildirMessageNotRegular) {
		t.Fatalf("directory: %v", err)
	}
}

func TestMaildirImportRejectsSymlinkOutsideRoot(t *testing.T) {
	a, _, _, base, mb := maildirCrashFixture(t)
	stopTestWorkers(a)
	outsideDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(outsideDir, "message"), []byte("outside"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(base, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outsideDir, filepath.Join(base, "linked")); err != nil {
		t.Fatal(err)
	}
	if raw, err := a.readMaildirImportFile(mb, filepath.Join(base, "linked", "message")); err == nil {
		t.Fatalf("followed link outside mailbox: %q", raw)
	}
	if err := os.Rename(base, base+"-original"); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outsideDir, base); err != nil {
		t.Fatal(err)
	}
	if raw, err := a.readMaildirImportFile(mb, filepath.Join(base, "message")); err == nil {
		t.Fatalf("followed mailbox directory outside configured root: %q", raw)
	}
}

func TestMaildirSameFolderRebuildPreservesUID(t *testing.T) {
	a, box, inbox, _, _ := maildirCrashFixture(t)
	stopTestWorkers(a)
	ctx := t.Context()
	id := insertSearchProbeMessage(t, a, box, inbox, "<same-folder@example.test>", "rebuild", nil, nil)
	state := func() (maildirMessageState, int64) {
		t.Helper()
		s, err := a.maildirMessageState(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		var next int64
		if err := a.db.QueryRow("SELECT uid_next FROM folders WHERE id=?", inbox).Scan(&next); err != nil {
			t.Fatal(err)
		}
		return s, next
	}
	before, next := state()
	if before.RawPath != "" || before.IMAPUID <= 0 {
		t.Fatalf("unexpected fixture %+v", before)
	}
	if err := a.moveMessageMaildir(ctx, id, inbox); err != nil {
		t.Fatal(err)
	}
	after, nextAfter := state()
	if after.IMAPUID != before.IMAPUID || nextAfter != next || after.IMAPModSeq <= before.IMAPModSeq {
		t.Errorf("same-folder rebuild UID/MODSEQ/UIDNEXT %d/%d/%d -> %d/%d/%d", before.IMAPUID, before.IMAPModSeq, next, after.IMAPUID, after.IMAPModSeq, nextAfter)
	}
	if _, err := os.Stat(after.RawPath); err != nil {
		t.Fatal(err)
	}
	if err := a.moveMessageMaildir(ctx, id, inbox); err != nil {
		t.Fatal(err)
	}
	if again, nextAgain := state(); again != after || nextAgain != nextAfter {
		t.Fatal("repeat move changed metadata")
	}
}

// A fileless message may change after the filename is computed, without a
// raw_path change. Neither a backfill nor a move may publish the stale flags.
func TestMaildirPathCommitRejectsStaleFlags(t *testing.T) {
	a, box, inbox, base, _ := maildirCrashFixture(t)
	stopTestWorkers(a)
	ctx := t.Context()
	archive, err := a.ensureFolder(ctx, box, "Archive")
	if err != nil {
		t.Fatal(err)
	}
	counters := func() (v [3]int64) {
		t.Helper()
		if err := a.db.QueryRow("SELECT s.highest_modseq,d.highest_modseq,d.uid_next FROM folders s, folders d WHERE s.id=? AND d.id=?", inbox, archive).Scan(&v[0], &v[1], &v[2]); err != nil {
			t.Fatal(err)
		}
		return
	}
	for _, dest := range []string{inbox, archive} {
		id := insertSearchProbeMessage(t, a, box, inbox, "<"+dest+"@example.test>", "pending", nil, nil)
		old, err := a.maildirMessageState(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		read := true
		if err := a.updateMessageMaildirFlags(ctx, id, &read, nil); err != nil {
			t.Fatal(err)
		}
		current, err := a.maildirMessageState(ctx, id)
		if err != nil || !current.IsRead || current.RawPath != "" || current.IMAPModSeq == old.IMAPModSeq {
			t.Fatalf("current=%+v err=%v", current, err)
		}
		before := counters()
		path := filepath.Join(base, "cur", id+":2,")
		if err := a.commitMaildirPath(ctx, id, old, dest, path, dest != inbox); err == nil {
			t.Errorf("move=%t accepted stale path", dest != inbox)
		}
		after, err := a.maildirMessageState(ctx, id)
		if err != nil || after != current || counters() != before {
			t.Errorf("move=%t changed state or folder counters: %+v err=%v", dest != inbox, after, err)
		}
	}
}

func BenchmarkMaildirRawRead(b *testing.B) {
	dir := b.TempDir()
	const size = 8 << 20
	if err := os.WriteFile(filepath.Join(dir, "message"), []byte(strings.Repeat("x", size)), 0600); err != nil {
		b.Fatal(err)
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		b.Fatal(err)
	}
	defer root.Close()
	b.SetBytes(size)
	for b.Loop() {
		raw, err := readMaildirRawMessage(root, "message", maxMaildirRawMessageBytes)
		if err != nil || len(raw) != size || raw[size-1] != 'x' {
			b.Fatalf("read %d: %v", len(raw), err)
		}
	}
}

func TestMaildirRawReadSizeChangesAfterStat(t *testing.T) {
	const limit = 2048
	for _, tc := range []struct{ stat, actual int }{{limit, 0}, {limit, 511}, {0, limit}, {1, limit + 1024}} {
		value := strings.Repeat("m", tc.actual)
		r := strings.NewReader(value)
		raw, err := readMaildirRawBytes(r, int64(tc.stat), limit)
		if tc.actual > limit {
			if !errors.Is(err, errMaildirRawMessageTooLarge) || raw != nil || r.Len() != tc.actual-limit-1 {
				t.Fatalf("growth: len=%d remaining=%d err=%v", len(raw), r.Len(), err)
			}
		} else if err != nil || string(raw) != value {
			t.Fatalf("stat=%d actual=%d got=%d err=%v", tc.stat, tc.actual, len(raw), err)
		}
	}
}

func TestMaildirPlaceholderRequiresUniqueContentMatch(t *testing.T) {
	for _, scenario := range []string{"second placeholder", "renamed file", "ambiguous"} {
		t.Run(scenario, func(t *testing.T) {
			a, box, inbox, base, mb := maildirCrashFixture(t)
			stopTestWorkers(a)
			ctx := t.Context()
			dir := filepath.Join(base, "new")
			if err := os.MkdirAll(dir, 0700); err != nil {
				t.Fatal(err)
			}
			path := writeIncrementalMaildirMessage(t, dir, "incoming", "<duplicate@example.test>")
			raw, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			msg, _, err := a.parseMaildirMessage(raw, mb.Address)
			if err != nil {
				t.Fatal(err)
			}
			msg.MailboxID, msg.FolderID = box, inbox
			first := msg
			ambiguous := scenario == "ambiguous"
			if !ambiguous {
				first.BodyText = "another message"
			}
			firstID, err := a.insertMessage(ctx, first, nil)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := a.db.Exec("UPDATE messages SET created_at='2000-01-01' WHERE id=?", firstID); err != nil {
				t.Fatal(err)
			}
			msg.MessageUID = newID("uid")
			if scenario == "renamed file" {
				msg.RawPath = filepath.Join(dir, "old")
			}
			secondID, err := a.insertMessage(ctx, msg, nil)
			if err != nil {
				t.Fatal(err)
			}
			added, changed, err := a.syncMaildirFile(ctx, mb, maildirFolder{ID: inbox, Name: "Inbox"}, path)
			if err != nil || added != ambiguous || changed == ambiguous {
				t.Fatalf("added=%t changed=%t err=%v", added, changed, err)
			}
			wantPath := path
			if ambiguous {
				wantPath = ""
			}
			if trackedRawPath(t, a, firstID) != "" || trackedRawPath(t, a, secondID) != wantPath {
				t.Error("wrong candidate claimed the incoming file")
			}
		})
	}
}

func TestMaildirImportDoesNotClaimUnrelatedFilelessMessages(t *testing.T) {
	a, box, inbox, base, mb := maildirCrashFixture(t)
	stopTestWorkers(a)
	user := benchUser(t, a)
	drafts := reconcileTestFolder(t, a, box, "Drafts", "drafts")
	insertExternalIMAPPendingTestAccount(t, a, "mirror", user.ID, box)
	if err := os.MkdirAll(filepath.Join(base, "new"), 0700); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"draft", "remote"} {
		t.Run(name, func(t *testing.T) {
			folder := drafts
			if name == "remote" {
				folder = inbox
			}
			token := name + "@example.test"
			reconcileTestMessage(t, a, box, folder, token)
			id := "mail_" + token
			if name == "remote" {
				reconcileTestMapping(t, a, "mirror", "INBOX", 1, 1, token)
			} else if _, err := a.db.Exec(`INSERT INTO scheduled_sends(id,user_id,mailbox_id,draft_id,payload_json,send_at,status,created_at,updated_at) VALUES('pending',?,?,?,'{}','','pending','','')`, user.ID, box, id); err != nil {
				t.Fatal(err)
			}
			before, err := a.maildirMessageState(t.Context(), id)
			if err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(base, "new", "incoming-"+name)
			raw := "From: sender@example.test\r\nMessage-ID: <" + token + ">\r\nSubject: separate copy\r\n\r\nnew text"
			if err := os.WriteFile(path, []byte(raw), 0600); err != nil {
				t.Fatal(err)
			}
			added, changed, err := a.syncMaildirFile(t.Context(), mb, maildirFolder{ID: inbox, Name: "Inbox"}, path)
			if err != nil || !added || changed {
				t.Errorf("added=%v changed=%v err=%v", added, changed, err)
			}
			if after, err := a.maildirMessageState(t.Context(), id); err != nil || after != before {
				t.Errorf("original changed: %+v -> %+v err=%v", before, after, err)
			}
			var body string
			if err := a.db.QueryRow("SELECT body_text FROM messages WHERE mailbox_id=? AND folder_id=? AND raw_path=?", box, inbox, path).Scan(&body); err != nil || body != "new text" {
				t.Errorf("imported body=%q err=%v", body, err)
			}
		})
	}
	var status string
	if err := a.db.QueryRow("SELECT status FROM scheduled_sends WHERE id='pending'").Scan(&status); err != nil || status != "pending" {
		t.Errorf("draft status=%q err=%v", status, err)
	}
}

func TestMaildirCleanupPreservesInactiveMailboxMoves(t *testing.T) {
	for _, duringScan := range []bool{false, true} {
		name := "before scan"
		if duringScan {
			name = "during cleanup"
		}
		t.Run(name, func(t *testing.T) {
			a, box, inbox, base, _ := maildirCrashFixture(t)
			stopTestWorkers(a)
			clearMailboxMessagesForTest(t, a, box)
			id, _ := insertCrashFixtureMessage(t, a, box, inbox, "<keep-move@example.test>")
			old := trackedRawPath(t, a, id)
			if _, err := a.db.Exec("UPDATE messages SET updated_at='2000-01-01' WHERE id=?", id); err != nil {
				t.Fatal(err)
			}
			moved := filepath.Join(base, "cur", maildirUniqueName(old)+maildirFlagSeparator()+"S")
			if !duringScan {
				if err := os.Rename(old, moved); err != nil {
					t.Fatal(err)
				}
				if _, err := a.db.Exec("UPDATE mailboxes SET status='disabled' WHERE id=?", box); err != nil {
					t.Fatal(err)
				}
			} else if err := os.Remove(old); err != nil {
				t.Fatal(err)
			}
			unlock := sync.OnceFunc(a.lockMaildirMessage(id))
			defer unlock()
			done := make(chan error, 1)
			var counts maildirSyncCounts
			go func() { var err error; counts, err = a.syncMaildirOnceDetailed(t.Context()); done <- err }()
			if duringScan {
				waitForMaildirLockWaiters(t, a, id, 1)
				if _, err := a.db.Exec("UPDATE domains SET status='disabled' WHERE id=(SELECT domain_id FROM mailboxes WHERE id=?)", box); err != nil {
					t.Fatal(err)
				}
			}
			unlock()
			if err := <-done; err != nil || counts.Cleaned != 0 {
				t.Errorf("scan=%+v err=%v", counts, err)
			}
			if got := trackedRawPath(t, a, id); got != old {
				t.Fatalf("original path=%q want %q", got, old)
			}
			if !duringScan {
				if _, err := a.db.Exec("UPDATE mailboxes SET status='active' WHERE id=?", box); err != nil {
					t.Fatal(err)
				}
				counts, err := a.syncMaildirOnceDetailed(t.Context())
				if err != nil || counts.Updated != 1 || counts.Imported != 0 || trackedRawPath(t, a, id) != moved {
					t.Errorf("resumed scan=%+v err=%v", counts, err)
				}
			}
		})
	}
}

func TestMaildirMoveRechecksBothFilesAfterLockWait(t *testing.T) {
	for _, restore := range []bool{true, false} {
		name := "replace destination"
		if restore {
			name = "restore source"
		}
		t.Run(name, func(t *testing.T) {
			a, box, inbox, base, mb := maildirCrashFixture(t)
			stopTestWorkers(a)
			id, msg := insertCrashFixtureMessage(t, a, box, inbox, "<waiting@example.test>")
			before, err := a.maildirMessageState(t.Context(), id)
			if err != nil {
				t.Fatal(err)
			}
			raw, err := os.ReadFile(before.RawPath)
			if err != nil {
				t.Fatal(err)
			}
			// 客户端生成的新文件名不含内部 ID，扫描器需要按 Message-ID 匹配。
			path := filepath.Join(base, "cur", "client"+maildirFlagSeparator()+"S")
			if err := os.Rename(before.RawPath, path); err != nil {
				t.Fatal(err)
			}
			unlock := sync.OnceFunc(a.lockMaildirMessage(id))
			defer unlock()
			done := make(chan struct{})
			var added, changed bool
			go func() {
				defer close(done)
				added, changed, err = a.syncMaildirFile(t.Context(), mb, maildirFolder{ID: inbox, Name: "Inbox"}, path)
			}()
			waitForMaildirLockWaiters(t, a, id, 1)
			if restore {
				if err := os.WriteFile(before.RawPath, raw, 0600); err != nil {
					t.Fatal(err)
				}
			} else {
				if err := os.Remove(path); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, []byte(strings.Replace(string(raw), "waiting@example.test", "changed@example.test", 1)), 0600); err != nil {
					t.Fatal(err)
				}
			}
			unlock()
			<-done
			var moveErr *maildirMoveSyncError
			if added || changed || !errors.As(err, &moveErr) || moveErr.previousPath != before.RawPath {
				t.Fatalf("added=%v changed=%v err=%v", added, changed, err)
			}
			if after, err := a.maildirMessageState(t.Context(), id); err != nil || after != before {
				t.Fatalf("before=%+v after=%+v err=%v", before, after, err)
			}
			added, changed, err = a.syncMaildirFile(t.Context(), mb, maildirFolder{ID: inbox, Name: "Inbox"}, path)
			if !added || changed || err != nil || trackedRawPath(t, a, id) != before.RawPath {
				t.Errorf("retry added=%v changed=%v err=%v", added, changed, err)
			}
			want := 1
			if restore {
				want++
			}
			if n := messageCountByID(t, a, box, msg.MessageID); n != want {
				t.Errorf("copies=%d want %d", n, want)
			}
		})
	}
}

func TestMaildirMoveAndTargetRenameKeepOneFile(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	_, client := testServerClient(t, a)
	_, mb := defaultAdminUserAndMailbox(t, a)
	a.updateConfig(func(c *Config) { c.MaildirRoot = t.TempDir() })
	ctx := t.Context()
	id, _, _ := insertInboxMessage(t, a, ctx, mb.ID, "<move-rename@example.test>", true)
	target, err := a.ensureFolder(ctx, mb.ID, "Work")
	if err != nil {
		t.Fatal(err)
	}
	// Pause at the timestamp write between creating .Work/cur and moving
	// the original. Requests from the other goroutine can still use the clock.
	ready, release := make(chan struct{}), make(chan struct{})
	resume := sync.OnceFunc(func() { close(release) })
	defer resume()
	first := make(chan struct{}, 1)
	first <- struct{}{}
	a.setNow(func() time.Time {
		select {
		case <-first:
			close(ready)
			<-release
		default:
		}
		return time.Now()
	})
	moved := make(chan error, 1)
	go func() { moved <- a.moveMessageMaildir(ctx, id, target) }()
	select {
	case <-ready:
	case err := <-moved:
		t.Fatalf("move finished before timestamp write: %v", err)
	case <-time.After(5 * time.Second):
		t.Fatal("move did not reach timestamp write")
	}
	renamed := make(chan int, 1)
	go func() {
		renamed <- client.do("POST", "/api/mail/folders/"+target, map[string]string{"name": "Projects"}, nil)
	}()
	select {
	case code := <-renamed:
		resume()
		t.Fatalf("rename completed during file move: status=%d move=%v", code, <-moved)
	case <-time.After(100 * time.Millisecond):
		resume()
	}
	if err := <-moved; err != nil {
		t.Fatal(err)
	}
	if code := <-renamed; code != 200 {
		t.Fatalf("rename status=%d", code)
	}
	state, err := a.maildirMessageState(ctx, id)
	if err != nil || state.FolderID != target || filepath.Base(filepath.Dir(filepath.Dir(state.RawPath))) != ".Projects" {
		t.Fatalf("wrong folder or path after rename: %+v err=%v", state, err)
	}
	if _, err := os.Stat(state.RawPath); err != nil {
		t.Fatal(err)
	}
	if _, err := a.syncMaildirOnce(ctx); err != nil {
		t.Fatal(err)
	}
	var count int
	if err := a.db.QueryRow("SELECT COUNT(*) FROM messages WHERE mailbox_id=? AND message_id=?", mb.ID, "<move-rename@example.test>").Scan(&count); err != nil || count != 1 {
		t.Fatalf("messages after sync=%d err=%v", count, err)
	}
}
