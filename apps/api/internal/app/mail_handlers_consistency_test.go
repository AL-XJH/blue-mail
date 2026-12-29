package app

import (
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func draftConsistencyFixture(t *testing.T) (*App, *testClient, MailMessage) {
	t.Helper()
	a := newTestApp(t)
	stopTestWorkers(a)
	root := t.TempDir()
	a.updateConfig(func(c *Config) { c.MaildirRoot = root; c.SMTPHost = "127.0.0.1"; c.SMTPPort = "1" })
	ts := httptest.NewServer(a.Router())
	t.Cleanup(ts.Close)
	client := &testClient{t: t, server: ts}
	if code := client.do("POST", "/api/auth/login", map[string]string{"email": "admin@blue-mail.local", "password": "ChangeMe123!"}, nil); code != http.StatusOK {
		t.Fatal(code)
	}
	return a, client, createBatchDraft(t, a, client, adminMailboxIDForTest(t, a))
}

func TestDraftDeleteFailureKeepsBatchPending(t *testing.T) {
	checkDraftDeleteRollback(t, "BEFORE DELETE ON messages BEGIN SELECT RAISE(ABORT,'busy'); END")
}

func TestDraftDeleteRollsBackSkippedScheduleCancellation(t *testing.T) {
	checkDraftDeleteRollback(t, `BEFORE UPDATE OF status ON scheduled_sends
		WHEN NEW.status='canceled' AND OLD.draft_id IS NULL BEGIN SELECT RAISE(IGNORE); END`)
}

func checkDraftDeleteRollback(t *testing.T, trigger string) {
	t.Helper()
	a, client, draft := draftConsistencyFixture(t)
	items := createScheduledBatch(t, a, client, draft.MailboxID, draft.ID, []string{"one@example.test", "two@example.test"}, "rollback-batch")
	path := trackedRawPath(t, a, draft.ID)
	if _, err := a.db.Exec("CREATE TRIGGER reject_delete " + trigger); err != nil {
		t.Fatal(err)
	}
	if code := client.do("DELETE", "/api/mail/drafts/"+draft.ID, nil, nil); code != http.StatusInternalServerError {
		t.Fatal(code)
	}
	if got := trackedRawPath(t, a, draft.ID); got != path {
		t.Fatalf("draft path changed to %q", got)
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatal(err)
	}
	checkBatch := func(wantStatus string) {
		t.Helper()
		for i, item := range items {
			var status, payload, draftID string
			if err := a.db.QueryRow("SELECT status,payload_json,COALESCE(draft_id,'') FROM scheduled_sends WHERE id=?", item.ID).Scan(&status, &payload, &draftID); err != nil {
				t.Fatal(err)
			}
			wantDraft := ""
			if i == 0 && wantStatus == "pending" {
				wantDraft = draft.ID
			}
			if status != wantStatus || (payload == "") != (wantStatus == "canceled") || draftID != wantDraft {
				t.Fatalf("schedule %s status=%s payload bytes=%d draft=%q", item.ID, status, len(payload), draftID)
			}
		}
	}
	checkBatch("pending")
	if _, err := a.db.Exec("DROP TRIGGER reject_delete"); err != nil {
		t.Fatal(err)
	}
	if code := client.do("DELETE", "/api/mail/drafts/"+draft.ID, nil, nil); code != http.StatusOK {
		t.Fatalf("retry delete returned %d", code)
	}
	checkBatch("canceled")
}

func TestDraftReplaceAttachmentFailureRollsBackEdit(t *testing.T) {
	a, client, draft := draftConsistencyFixture(t)
	save := func(name string) int {
		return client.do("POST", "/api/mail/drafts/"+draft.ID, map[string]any{"mailboxId": draft.MailboxID, "subject": name, "text": "body", "attachments": []map[string]string{{"filename": name, "contentBase64": "YWJj"}}}, nil)
	}
	if code := save("old.txt"); code != http.StatusOK {
		t.Fatal(code)
	}
	var path string
	if err := a.db.QueryRow("SELECT storage_path FROM attachments WHERE message_id=?", draft.ID).Scan(&path); err != nil {
		t.Fatal(err)
	}
	raw := trackedRawPath(t, a, draft.ID)
	for _, action := range []string{
		"DELETE ON attachments BEGIN SELECT RAISE(ABORT,'busy')",
		"DELETE ON attachments BEGIN SELECT RAISE(IGNORE)",
		"INSERT ON attachments BEGIN SELECT RAISE(IGNORE)",
	} {
		if _, err := a.db.Exec("CREATE TRIGGER keep_old BEFORE " + action + "; END"); err != nil {
			t.Fatal(err)
		}
		if code := save("new.txt"); code != http.StatusInternalServerError {
			t.Fatalf("failed replacement %q returned %d", action, code)
		}
		if _, err := a.db.Exec("DROP TRIGGER keep_old"); err != nil {
			t.Fatal(err)
		}
	}
	got, err := a.messageByID(t.Context(), draft.ID, true)
	if err != nil {
		t.Fatal(err)
	}
	if got.Subject != "old.txt" || len(got.Attachments) != 1 || got.Attachments[0].Filename != "old.txt" || trackedRawPath(t, a, draft.ID) != raw {
		t.Fatalf("draft changed: subject=%q attachments=%v", got.Subject, got.Attachments)
	}
	files, err := os.ReadDir(filepath.Dir(path))
	if err != nil || len(files) != 1 || files[0].Name() != filepath.Base(path) {
		t.Fatalf("files=%v err=%v", files, err)
	}
}

func TestDraftScheduleRefreshRollsBackEntireBatch(t *testing.T) {
	a, client, draft := draftConsistencyFixture(t)
	batch := createScheduledBatch(t, a, client, draft.MailboxID, draft.ID, []string{"first@example.test", "second@example.test"}, "refresh-rollback")
	original := trackedRawPath(t, a, draft.ID)
	// 第二次更新时拒绝写入，确保整批以及草稿都回滚。
	if _, err := a.db.Exec("CREATE TRIGGER reject_refresh BEFORE UPDATE OF payload_json ON scheduled_sends WHEN EXISTS(SELECT 1 FROM scheduled_sends WHERE payload_json LIKE '%new version%') BEGIN SELECT RAISE(ABORT,'busy'); END"); err != nil {
		t.Fatal(err)
	}
	if code := client.do("POST", "/api/mail/drafts/"+draft.ID, map[string]any{"mailboxId": draft.MailboxID, "subject": "new version", "text": "changed", "attachments": []map[string]string{{"filename": "new.txt", "contentBase64": "YWJj"}}}, nil); code != http.StatusInternalServerError {
		t.Fatal(code)
	}
	got, err := a.messageByID(t.Context(), draft.ID, true)
	if err != nil {
		t.Fatal(err)
	}
	if got.Subject != draft.Subject || got.IMAPModSeq != draft.IMAPModSeq || len(got.Attachments) != 0 || trackedRawPath(t, a, draft.ID) != original {
		t.Errorf("draft changed: %q, modseq %d", got.Subject, got.IMAPModSeq)
	}
	for _, item := range batch {
		var raw string
		if err := a.db.QueryRow("SELECT payload_json FROM scheduled_sends WHERE id=? AND status='pending'", item.ID).Scan(&raw); err != nil {
			t.Fatal(err)
		}
		var preview ScheduledSend
		applyScheduledSendPreview(&preview, raw)
		if preview.Subject != item.Subject {
			t.Errorf("schedule %s changed to %q", item.ID, preview.Subject)
		}
	}
}

func TestScheduledSendUsesRecipientsAtClaim(t *testing.T) {
	a, client, draft := draftConsistencyFixture(t)
	schedule, id, oldPayload := createDraftAndSchedule(t, a, client, draft.MailboxID)
	// 模拟扫描后、领取前提交的自动保存。
	if code := client.do("POST", "/api/mail/drafts/"+id, map[string]any{"mailboxId": draft.MailboxID, "to": []string{"new@example.test"}, "subject": "updated", "text": "edited"}, nil); code != http.StatusOK {
		t.Fatal(code)
	}
	a.processScheduledSend(t.Context(), schedule.ID, draft.MailboxID, id, oldPayload)
	var recipients, subject string
	if err := a.db.QueryRow(`SELECT q.recipients_json,m.subject FROM send_queue q JOIN messages m ON m.id=q.sent_message_id`).Scan(&recipients, &subject); err != nil {
		t.Fatal(err)
	}
	var remaining int
	if err := a.db.QueryRow(`SELECT COUNT(*) FROM messages WHERE id=?`, id).Scan(&remaining); err != nil || remaining != 0 {
		t.Fatalf("unchanged draft count=%d err=%v", remaining, err)
	}
	if recipients != `["new@example.test"]` || subject != "updated" {
		t.Fatalf("queued recipients=%s subject=%q", recipients, subject)
	}
}

func TestScheduledSendRejectsChangedOwner(t *testing.T) {
	a, client, draft := draftConsistencyFixture(t)
	schedule, id, raw := createDraftAndSchedule(t, a, client, draft.MailboxID)
	if _, err := a.db.Exec(`INSERT INTO users(id,email,display_name,role,password_hash,created_at,updated_at) VALUES('previous','previous@example.test','Previous','user','','','')`); err != nil {
		t.Fatal(err)
	}
	if _, err := a.db.Exec(`UPDATE scheduled_sends SET user_id='previous' WHERE id=?`, schedule.ID); err != nil {
		t.Fatal(err)
	}
	a.processScheduledSend(t.Context(), schedule.ID, draft.MailboxID, id, raw)
	var status string
	var queued int
	if err := a.db.QueryRow(`SELECT status,(SELECT COUNT(*) FROM send_queue) FROM scheduled_sends WHERE id=?`, schedule.ID).Scan(&status, &queued); err != nil {
		t.Fatal(err)
	}
	if status != "failed" || queued != 0 {
		t.Fatalf("status=%s queued=%d", status, queued)
	}
}

// 兼容按旧签名直接模拟到点的用例。仅用数据库里的计划时间推进本次扫描，
// 不把扫描时的邮箱、草稿或正文传入领取逻辑。
func (a *App) processScheduledSend(ctx context.Context, id, _, _, _ string) {
	var cutoff string
	if err := a.db.QueryRowContext(ctx, `SELECT send_at FROM scheduled_sends WHERE id=?`, id).Scan(&cutoff); err != nil {
		panic(err)
	}
	a.processScheduledSendByID(ctx, id, cutoff)
}

func TestScheduledSendSkipsPostponedClaim(t *testing.T) {
	a, client, draft := draftConsistencyFixture(t)
	schedule, _, _ := createDraftAndSchedule(t, a, client, draft.MailboxID)
	var cutoff string
	if err := a.db.QueryRow(`SELECT send_at FROM scheduled_sends WHERE id=?`, schedule.ID).Scan(&cutoff); err != nil {
		t.Fatal(err)
	}
	if _, err := a.db.Exec(`UPDATE scheduled_sends SET send_at='2099-01-01T00:00:00.000000000Z' WHERE id=?`, schedule.ID); err != nil {
		t.Fatal(err)
	}
	if claim, err := a.claimScheduledSend(t.Context(), schedule.ID, cutoff); err != nil || claim != nil {
		t.Fatalf("postponed claim=%v err=%v", claim != nil, err)
	}
}

func TestScheduledSendKeepsDraftEditedDuringDelivery(t *testing.T) {
	a, client, draft := draftConsistencyFixture(t)
	schedule, id, raw := createDraftAndSchedule(t, a, client, draft.MailboxID)
	path := trackedRawPath(t, a, id)
	// 在发件入队和清理草稿之间推进草稿版本，固定并发保存的提交顺序。
	if _, err := a.db.Exec(`CREATE TRIGGER edit_on_enqueue AFTER INSERT ON send_queue BEGIN
 UPDATE messages SET subject='newer edit',imap_modseq=imap_modseq+1 WHERE id=(SELECT draft_id FROM scheduled_sends WHERE status='sending'); END`); err != nil {
		t.Fatal(err)
	}
	a.processScheduledSend(t.Context(), schedule.ID, draft.MailboxID, id, raw)
	var status, subject string
	if err := a.db.QueryRow(`SELECT status,COALESCE((SELECT subject FROM messages WHERE id=?),'') FROM scheduled_sends WHERE id=?`, id, schedule.ID).Scan(&status, &subject); err != nil {
		t.Fatal(err)
	}
	if status != "sent" || subject != "newer edit" {
		t.Fatalf("status=%s remaining draft=%q", status, subject)
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatal(err)
	}
}

// 单独模拟批次第一封发出后的清理，与 worker 一样传入完整的草稿版本。
func (a *App) deleteMessageAfterScheduledSend(ctx context.Context, id string) error {
	draft, err := a.messageByID(ctx, id, false)
	if err != nil {
		return err
	}
	var claim scheduledSendClaim
	if err := a.db.QueryRowContext(ctx, "SELECT user_id,batch_id FROM scheduled_sends WHERE draft_id=? AND status='sent' LIMIT 1", id).Scan(&claim.userID, &claim.batchID); err != nil {
		return err
	}
	return a.deleteMessageVersion(ctx, draft, &claim, nil)
}

func TestInsertMessageAttachmentFailureRollsBackMetadata(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	mb := adminMailboxIDForTest(t, a)
	folder, err := a.ensureFolder(t.Context(), mb, "Inbox")
	if err != nil {
		t.Fatal(err)
	}
	counters := func() imapMetadata {
		var m imapMetadata
		if err := a.db.QueryRow("SELECT uid_next,highest_modseq FROM folders WHERE id=?", folder).Scan(&m.UID, &m.ModSeq); err != nil {
			t.Fatal(err)
		}
		return m
	}
	before := counters()
	msg := storedMessage{MailboxID: mb, FolderID: folder, MessageUID: newID("uid"), MessageID: "<partial@example.test>", Subject: "partial", From: "sender@example.test", SentAt: a.now(), ReceivedAt: a.now()}
	if _, err := a.db.Exec("CREATE TRIGGER skip_message BEFORE INSERT ON messages BEGIN SELECT RAISE(IGNORE); END"); err != nil {
		t.Fatal(err)
	}
	if id, err := a.insertMessage(t.Context(), msg, nil); err == nil || id != "" || counters() != before {
		t.Fatalf("skipped message insert: id=%q counters=%+v err=%v", id, counters(), err)
	}
	if _, err := a.db.Exec("DROP TRIGGER skip_message"); err != nil {
		t.Fatal(err)
	}

	// Even a failed compensating DELETE must not expose a partially imported message.
	for _, statement := range []string{
		"CREATE TRIGGER reject_second BEFORE INSERT ON attachments WHEN NEW.filename='second.txt' BEGIN SELECT RAISE(ABORT,'attachment failed'); END",
		"CREATE TRIGGER reject_cleanup BEFORE DELETE ON messages BEGIN SELECT RAISE(ABORT,'cleanup failed'); END",
	} {
		if _, err := a.db.Exec(statement); err != nil {
			t.Fatal(err)
		}
	}
	dir := t.TempDir()
	a.updateConfig(func(c *Config) { c.DataDir = dir })
	_, err = a.insertMessageWithDB(t.Context(), a.db, msg, []AttachmentInput{{Filename: "first.txt", ContentBase64: "YQ=="}, {Filename: "second.txt", ContentBase64: "Yg=="}})
	if err == nil {
		t.Fatal("expected attachment failure")
	}
	var count int
	if err := a.db.QueryRow("SELECT COUNT(*) FROM messages WHERE message_uid=?", msg.MessageUID).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 0 || counters() != before {
		t.Fatalf("partial rows=%d, counters=%+v, want zero and %+v", count, counters(), before)
	}
	if entries, err := os.ReadDir(filepath.Join(dir, "attachments")); err != nil || len(entries) != 0 {
		t.Fatalf("attachment residue=%v err=%v", entries, err)
	}
}

func TestDeleteMessageCleanupRollsBackSchedulesAndMappings(t *testing.T) {
	a, client, draft := draftConsistencyFixture(t)
	items := createScheduledBatch(t, a, client, draft.MailboxID, draft.ID, []string{"one@example.test", "two@example.test"}, "cleanup-batch")
	_, mb := defaultAdminUserAndMailbox(t, a)
	const account = "cleanup_account"
	insertExternalIMAPPendingTestAccount(t, a, account, mb.UserID, draft.MailboxID)
	if _, err := a.db.Exec("INSERT INTO external_imap_messages(account_id,remote_folder,uid_validity,uid,message_id,local_message_id,is_read,created_at,updated_at) VALUES(?,'Drafts',1,7,?,?,1,'','')", account, draft.MessageID, draft.ID); err != nil {
		t.Fatal(err)
	}
	path := trackedRawPath(t, a, draft.ID)
	// Failing the last DB write must roll back even the DELETE and its cascading changes.
	if _, err := a.db.Exec("CREATE TRIGGER reject_modseq BEFORE UPDATE OF highest_modseq ON folders BEGIN SELECT RAISE(ABORT,'busy'); END"); err != nil {
		t.Fatal(err)
	}
	if err := a.deleteMessage(t.Context(), draft.ID); err == nil {
		t.Fatal("expected folder metadata failure")
	}
	if got := trackedRawPath(t, a, draft.ID); got != path {
		t.Fatalf("path changed to %q", got)
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatal(err)
	}
	var mappings, tombstones int
	if err := a.db.QueryRow("SELECT (SELECT COUNT(*) FROM external_imap_messages WHERE local_message_id=?),(SELECT COUNT(*) FROM external_imap_deleted_messages WHERE account_id=?)", draft.ID, account).Scan(&mappings, &tombstones); err != nil || mappings != 1 || tombstones != 0 {
		t.Fatalf("mappings=%d tombstones=%d err=%v", mappings, tombstones, err)
	}
	for _, item := range items {
		var status, payload string
		if err := a.db.QueryRow("SELECT status,payload_json FROM scheduled_sends WHERE id=?", item.ID).Scan(&status, &payload); err != nil || status != "pending" || payload == "" {
			t.Fatalf("status=%s bytes=%d err=%v", status, len(payload), err)
		}
	}
	if _, err := a.db.Exec("DROP TRIGGER reject_modseq"); err != nil {
		t.Fatal(err)
	}
	if _, err := a.db.Exec("CREATE TRIGGER skip_delete BEFORE DELETE ON messages BEGIN SELECT RAISE(IGNORE); END"); err != nil {
		t.Fatal(err)
	}
	if err := a.deleteMessage(t.Context(), draft.ID); err == nil {
		t.Fatal("skipped delete reported success")
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatal(err)
	}
	if _, err := a.db.Exec("DROP TRIGGER skip_delete"); err != nil {
		t.Fatal(err)
	}
	for _, action := range []string{"INSERT ON external_imap_deleted_messages", "DELETE ON external_imap_messages"} {
		if _, err := a.db.Exec("CREATE TRIGGER skip_mapping BEFORE " + action + " BEGIN SELECT RAISE(IGNORE); END"); err != nil {
			t.Fatal(err)
		}
		if err := a.deleteMessage(t.Context(), draft.ID); err == nil {
			t.Fatalf("skipped %s reported success", action)
		}
		if _, err := a.db.Exec("DROP TRIGGER skip_mapping"); err != nil {
			t.Fatal(err)
		}
		if got := trackedRawPath(t, a, draft.ID); got != path {
			t.Fatalf("path changed to %q", got)
		}
		if _, err := os.Stat(path); err != nil {
			t.Fatal(err)
		}
		if err := a.db.QueryRow("SELECT (SELECT COUNT(*) FROM external_imap_messages WHERE local_message_id=?),(SELECT COUNT(*) FROM external_imap_deleted_messages WHERE account_id=?)", draft.ID, account).Scan(&mappings, &tombstones); err != nil || mappings != 1 || tombstones != 0 {
			t.Fatalf("%s mappings=%d tombstones=%d err=%v", action, mappings, tombstones, err)
		}
	}
	// 已有墓碑不应阻断重试。
	if _, err := a.db.Exec("INSERT INTO external_imap_deleted_messages(account_id,remote_folder,uid_validity,uid,created_at) VALUES(?,'Drafts',1,7,'')", account); err != nil {
		t.Fatal(err)
	}
	if err := a.deleteMessage(t.Context(), draft.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("file survived cleanup: %v", err)
	}
	if err := a.db.QueryRow("SELECT COUNT(*) FROM external_imap_deleted_messages WHERE account_id=?", account).Scan(&tombstones); err != nil || tombstones != 1 {
		t.Fatalf("tombstones=%d err=%v", tombstones, err)
	}
}

func TestDeleteMailFolderSkipsMessagesMovedDuringBatch(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	_, client := testServerClient(t, a)
	_, mb := defaultAdminUserAndMailbox(t, a)
	a.updateConfig(func(cfg *Config) { cfg.MaildirRoot = "" })
	folder, err := a.ensureFolder(t.Context(), mb.ID, "TempWork")
	if err != nil {
		t.Fatal(err)
	}
	archive, err := a.ensureFolder(t.Context(), mb.ID, "Archive")
	if err != nil {
		t.Fatal(err)
	}
	insertBulkTestMessage(t, a, mb.ID, folder, "first", 100, false, false)
	insertBulkTestMessage(t, a, mb.ID, folder, "second", 101, false, false)
	// The second message moves after enumeration but before its turn.
	if _, err := a.db.Exec(`CREATE TRIGGER move_second AFTER UPDATE OF folder_id ON messages WHEN NEW.id='first'
 BEGIN UPDATE messages SET folder_id=(SELECT id FROM folders WHERE name='Archive' AND mailbox_id=NEW.mailbox_id) WHERE id='second'; END`); err != nil {
		t.Fatal(err)
	}
	var result struct{ Moved int }
	if code := client.do("DELETE", "/api/mail/folders/"+folder, nil, &result); code != 200 || result.Moved != 1 {
		t.Fatalf("delete returned %d, moved %d", code, result.Moved)
	}
	if state, err := a.maildirMessageState(t.Context(), "second"); err != nil || state.FolderID != archive {
		t.Fatalf("second message: %+v, err=%v", state, err)
	}
}

func TestDraftUpdateCountsValidatedAttachmentBytes(t *testing.T) {
	a, client, draft := draftConsistencyFixture(t)
	save := func(data string) int {
		return client.do("POST", "/api/mail/drafts/"+draft.ID, map[string]any{"mailboxId": draft.MailboxID, "subject": "edit", "text": "body", "attachments": []map[string]string{{"filename": "data.bin", "contentBase64": data}}}, nil)
	}
	if code := save("  YWJj  "); code != http.StatusOK {
		t.Fatal(code)
	}
	var body, size, attachment int64
	if err := a.db.QueryRow(`SELECT length(body_text)+length(body_html),m.size_bytes,a.size_bytes FROM messages m JOIN attachments a ON a.message_id=m.id WHERE m.id=?`, draft.ID).Scan(&body, &size, &attachment); err != nil {
		t.Fatal(err)
	}
	if attachment != 3 || size != body+attachment {
		t.Errorf("body=%d attachment=%d size=%d", body, attachment, size)
	}
	// Leave exactly three bytes above the body, then attempt to replace the file with four bytes.
	folder, err := a.ensureFolder(t.Context(), draft.MailboxID, "Inbox")
	if err != nil {
		t.Fatal(err)
	}
	insertBulkTestMessage(t, a, draft.MailboxID, folder, "quota-fill", 9001, false, true)
	if _, err := a.db.Exec(`UPDATE mailboxes SET quota_mb=1 WHERE id=?`, draft.MailboxID); err != nil {
		t.Fatal(err)
	}
	if _, err := a.db.Exec(`UPDATE messages SET size_bytes=1048576-?-3-(SELECT COALESCE(SUM(size_bytes),0) FROM messages WHERE mailbox_id=? AND id NOT IN (?,'quota-fill')) WHERE id='quota-fill'`, body, draft.MailboxID, draft.ID); err != nil {
		t.Fatal(err)
	}
	if code := save(" YWJjZA== "); code != http.StatusInsufficientStorage {
		t.Fatalf("over quota status=%d", code)
	}
	if err := a.db.QueryRow(`SELECT size_bytes FROM attachments WHERE message_id=?`, draft.ID).Scan(&attachment); err != nil || attachment != 3 {
		t.Fatalf("stored bytes=%d err=%v", attachment, err)
	}
}

func TestScheduledBatchIsolatedAcrossOwnedMailboxes(t *testing.T) {
	a, client, draft := draftConsistencyFixture(t)
	if _, err := a.db.Exec(`INSERT INTO mailboxes(id,user_id,domain_id,local_part,address,display_name,password_hash,created_at,updated_at)
 SELECT 'second',user_id,domain_id,'second','second@blue-mail.local',display_name,password_hash,created_at,updated_at FROM mailboxes WHERE id=?`, draft.MailboxID); err != nil {
		t.Fatal(err)
	}
	const batch = "reused-window-token"
	first := createScheduledBatch(t, a, client, draft.MailboxID, draft.ID, []string{"one@example.test", "two@example.test"}, batch)
	second := createScheduledBatch(t, a, client, "second", "", []string{"other@example.test", "last@example.test"}, batch)
	check := func(id, status, subject string) {
		t.Helper()
		var got, raw string
		if err := a.db.QueryRow("SELECT status,payload_json FROM scheduled_sends WHERE id=?", id).Scan(&got, &raw); err != nil {
			t.Fatal(err)
		}
		var preview ScheduledSend
		if raw != "" {
			applyScheduledSendPreview(&preview, raw)
		}
		if got != status || preview.Subject != subject {
			t.Errorf("%s got %s %q, want %s %q", id, got, preview.Subject, status, subject)
		}
	}
	if code := client.do("POST", "/api/mail/drafts/"+draft.ID, map[string]any{"mailboxId": draft.MailboxID, "subject": "private edit", "text": "new body"}, nil); code != http.StatusOK {
		t.Fatal(code)
	}
	for _, row := range first {
		check(row.ID, "pending", "private edit")
	}
	for _, row := range second {
		check(row.ID, "pending", row.Subject)
	}
	if code := client.do("POST", "/api/mail/messages/"+draft.ID+"/move", map[string]any{"folder": "Trash"}, nil); code != http.StatusOK {
		t.Fatal(code)
	}
	a.processScheduledSend(t.Context(), second[0].ID, "second", "", "")
	check(second[0].ID, "sent", "")
	msg, err := a.messageByID(t.Context(), draft.ID, false)
	if err != nil {
		t.Fatal(err)
	}
	if err := a.permanentlyDeleteMessage(t.Context(), msg); err != nil {
		t.Fatal(err)
	}
	for _, row := range first {
		check(row.ID, "canceled", "")
	}
	check(second[1].ID, "pending", second[1].Subject)
}

func TestStaleScheduledRecoveryPreservesConcurrentRetry(t *testing.T) {
	for _, status := range []string{"pending", "sending"} {
		t.Run(status, func(t *testing.T) {
			a := newTestApp(t)
			stopTestWorkers(a)
			user, mb := defaultAdminUserAndMailbox(t, a)
			const stale = "2001-01-01T00:00:00.000000000Z"
			fresh := queueTimestamp(a.now())
			raw := jsonEncode(scheduledSendPayload{MailboxID: mb.ID, Subject: "retry", Attachments: []AttachmentInput{{Filename: "keep.txt", ContentBase64: "YWJj"}}})
			for _, id := range []string{"first", "second"} {
				if _, err := a.db.Exec(`INSERT INTO scheduled_sends(id,user_id,mailbox_id,payload_json,send_at,status,created_at,updated_at) VALUES(?,?,?,?,?,'sending',?,?)`, id, user.ID, mb.ID, raw, stale, stale, stale); err != nil {
					t.Fatal(err)
				}
			}
			// Both IDs are already in the recovery scan. Completing either one lets a
			// rate-limited delivery reschedule the other, possibly followed by a new claim.
			if _, err := a.db.Exec(`CREATE TRIGGER retry_during_recovery AFTER UPDATE OF status ON scheduled_sends WHEN NEW.status='failed' BEGIN
 UPDATE scheduled_sends SET status='` + status + `',updated_at='` + fresh + `',error='retry in progress' WHERE id<>NEW.id AND status='sending'; END`); err != nil {
				t.Fatal(err)
			}
			a.recoverStaleScheduledSends(t.Context())
			var recovered, retried int
			if err := a.db.QueryRow(`SELECT COUNT(CASE WHEN status='failed' THEN 1 END),COUNT(CASE WHEN status=? AND updated_at=? AND error='retry in progress' AND payload_json=? THEN 1 END) FROM scheduled_sends WHERE id IN ('first','second')`, status, fresh, raw).Scan(&recovered, &retried); err != nil {
				t.Fatal(err)
			}
			if recovered != 1 || retried != 1 {
				t.Fatalf("recovered=%d intact retries=%d", recovered, retried)
			}
		})
	}
}

func TestDraftCreateCountsValidatedAttachmentBytes(t *testing.T) {
	a, client, existing := draftConsistencyFixture(t)
	a.updateConfig(func(c *Config) { c.SubmissionMaxMessageMB = 1 })
	// The decoded file fits in a 1 MiB MIME message, including wrapping and headers.
	// Interspersed transport line breaks are removed by the base64 decoder.
	const blocks = 13200
	data := strings.Repeat(base64.StdEncoding.EncodeToString(make([]byte, 57))+"\r\n", blocks)
	input := map[string]any{"mailboxId": existing.MailboxID, "subject": "wrapped file", "text": "hello", "attachments": []map[string]string{{"filename": "file.bin", "contentBase64": data}}}
	var created MailMessage
	if code := client.do("POST", "/api/mail/drafts", input, &created); code != http.StatusCreated {
		t.Fatalf("wrapped draft status=%d", code)
	}
	if got := created.SizeBytes; got != int64(len(created.BodyText)+len(created.BodyHTML)+blocks*57) {
		t.Fatalf("draft size=%d", got)
	}
	if info, err := os.Stat(trackedRawPath(t, a, created.ID)); err != nil || info.Size() > 1<<20 {
		t.Fatalf("unexpected MIME size: info=%v err=%v", info, err)
	}
}

func TestValidateAttachmentLimitCountsWrappedBytes(t *testing.T) {
	for _, size := range []int{1 << 20, 1<<20 + 1} {
		raw := base64.StdEncoding.EncodeToString(make([]byte, size))
		input := []AttachmentInput{{ContentBase64: strings.Repeat(" ", 20) + raw[:76] + "\r\n" + raw[76:]}}
		err := validateAttachmentLimit(input, PermissionLimits{MaxAttachmentMB: 1})
		if (err == nil) != (size == 1<<20) {
			t.Errorf("size=%d err=%v", size, err)
		}
	}
}

func TestDraftCreateReportsQuotaExhaustion(t *testing.T) {
	a, client, existing := draftConsistencyFixture(t)
	if _, err := a.db.Exec("UPDATE mailboxes SET quota_mb=1 WHERE id=?", existing.MailboxID); err != nil {
		t.Fatal(err)
	}
	if _, err := a.db.Exec("UPDATE messages SET size_bytes=1048576 WHERE id=?", existing.ID); err != nil {
		t.Fatal(err)
	}
	if code := client.do("POST", "/api/mail/drafts", map[string]any{"mailboxId": existing.MailboxID, "text": "over quota"}, nil); code != http.StatusInsufficientStorage {
		t.Fatalf("over quota status=%d", code)
	}
}

func TestDeleteFolderProtectsSystemRoleAndRechecksIdentity(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	a.updateConfig(func(c *Config) { c.MaildirRoot = "" })
	_, client := testServerClient(t, a)
	_, mb := defaultAdminUserAndMailbox(t, a)
	folder := reconcileTestFolder(t, a, mb.ID, "LocalizedDrafts", "")
	if _, err := a.db.Exec("UPDATE folders SET role='drafts' WHERE id=?", folder); err != nil {
		t.Fatal(err)
	}
	insertBulkTestMessage(t, a, mb.ID, folder, "protected", 100, false, false)
	if code := client.do("DELETE", "/api/mail/folders/"+folder, nil, nil); code != http.StatusBadRequest {
		t.Fatalf("system folder status=%d", code)
	}
	if got := messageFolderID(t, a, "protected"); got != folder {
		t.Fatalf("system message moved to %s", got)
	}
	if _, err := a.db.Exec("UPDATE folders SET role='custom' WHERE id=?", folder); err != nil {
		t.Fatal(err)
	}
	// 在最后一封邮件离开与删除目录之间出现改名。
	if _, err := a.db.Exec("CREATE TRIGGER change_folder AFTER UPDATE OF folder_id ON messages WHEN NEW.id='protected' BEGIN UPDATE folders SET name='Renamed' WHERE id=OLD.folder_id; END"); err != nil {
		t.Fatal(err)
	}
	if code := client.do("DELETE", "/api/mail/folders/"+folder, nil, nil); code != http.StatusConflict {
		t.Fatalf("stale delete status=%d", code)
	}
	got, err := a.folderByID(t.Context(), folder, mb.ID)
	if err != nil || got.Name != "Renamed" || got.TotalCount != 0 {
		t.Fatalf("folder=%+v err=%v", got, err)
	}
	if code := client.do("DELETE", "/api/mail/folders/"+folder, nil, nil); code != http.StatusOK {
		t.Fatalf("retry status=%d", code)
	}
}

func TestDraftDeleteRejectsEditWhileWaitingForLock(t *testing.T) {
	for _, action := range []string{"draft", "message", "bulk-delete", "bulk-move"} {
		t.Run(action, func(t *testing.T) { checkStaleDraftDelete(t, action) })
	}
}

func checkStaleDraftDelete(t *testing.T, action string) {
	t.Helper()
	a, client, draft := draftConsistencyFixture(t)
	schedules := createScheduledBatch(t, a, client, draft.MailboxID, draft.ID, []string{"first@example.test", "other@example.test"}, "waiting-delete")
	ctx := t.Context()
	user := benchUser(t, a)
	handler := a.handleDeleteDraft
	req := withChiParam(benchHandlerReq(t, user, "/api/mail/drafts/"+draft.ID), "id", draft.ID)
	req.Method = http.MethodDelete
	bulk := strings.HasPrefix(action, "bulk-")
	if bulk {
		handler = a.handleBulkMessageAction
		data := jsonEncode(map[string]any{"action": strings.TrimPrefix(action, "bulk-"), "folder": "Inbox", "ids": []string{draft.ID}})
		req = httptest.NewRequest(http.MethodPost, "/api/mail/messages/bulk", strings.NewReader(data)).WithContext(context.WithValue(ctx, userContextKey, user))
	} else if action == "message" {
		handler = a.handleDeleteMessage
		req = withChiParam(benchHandlerReq(t, user, "/api/mail/messages/"+draft.ID), "id", draft.ID)
		req.Method = http.MethodDelete
	}
	unlock := sync.OnceFunc(a.lockMaildirMessage(draft.ID))
	defer unlock()
	done := make(chan struct{})
	rec := httptest.NewRecorder()
	go func() { defer close(done); handler(rec, req) }()
	waitForMaildirLockWaiters(t, a, draft.ID, 1)
	// 保存先占有锁，删除请求已经从库里读到了旧版本。
	if _, err := a.db.Exec("UPDATE messages SET subject='newer saved draft',imap_modseq=imap_modseq+1 WHERE id=?", draft.ID); err != nil {
		t.Fatal(err)
	}
	if err := a.rewriteMessageMaildirLocked(ctx, draft.ID); err != nil {
		t.Fatal(err)
	}
	path := trackedRawPath(t, a, draft.ID)
	unlock()
	<-done
	if bulk {
		var result struct {
			Updated int
			Failed  []string
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &result); err != nil || rec.Code != http.StatusOK || result.Updated != 0 || len(result.Failed) != 1 || result.Failed[0] != draft.ID {
			t.Errorf("bulk returned %d: %s", rec.Code, rec.Body)
		}
	} else if rec.Code != http.StatusConflict {
		t.Errorf("delete returned %d, want 409", rec.Code)
	}
	msg, err := a.messageByID(ctx, draft.ID, true)
	if err != nil || msg.Subject != "newer saved draft" || msg.FolderID != draft.FolderID {
		t.Fatalf("saved draft missing, moved or changed: %v", err)
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatal(err)
	}
	for _, s := range schedules {
		var status string
		if err := a.db.QueryRow("SELECT status FROM scheduled_sends WHERE id=?", s.ID).Scan(&status); err != nil || status != "pending" {
			t.Fatalf("status=%q err=%v", status, err)
		}
	}
	if code := client.do("DELETE", "/api/mail/drafts/"+draft.ID, nil, nil); code != http.StatusOK {
		t.Fatalf("fresh delete returned %d", code)
	}
}

func TestScheduledSendKeepsDraftForAnotherSchedule(t *testing.T) {
	for _, status := range []string{"pending", "canceled", "sent"} {
		t.Run(status, func(t *testing.T) { checkOtherScheduledBatch(t, status) })
	}
}

func checkOtherScheduledBatch(t *testing.T, headStatus string) {
	t.Helper()
	a, client, draft := draftConsistencyFixture(t)
	first := createScheduledBatch(t, a, client, draft.MailboxID, draft.ID, []string{"first@example.test"}, "")[0]
	later := createScheduledBatch(t, a, client, draft.MailboxID, draft.ID, []string{"later@example.test", "last@example.test"}, "later-batch")
	// 即使另一批的首行已结束，后续收件人仍靠它关联草稿。
	wantQueued := 1
	switch headStatus {
	case "canceled":
		if code := client.do("DELETE", "/api/mail/schedule-send/"+later[0].ID, nil, nil); code != http.StatusOK {
			t.Fatal(code)
		}
	case "sent":
		a.processScheduledSend(t.Context(), later[0].ID, "", "", "")
		wantQueued++
	}
	path := trackedRawPath(t, a, draft.ID)
	a.processScheduledSend(t.Context(), first.ID, "", "", "")
	var status, linked string
	if err := a.db.QueryRow(`SELECT status,COALESCE((SELECT draft_id FROM scheduled_sends WHERE id=?),'') FROM scheduled_sends WHERE id=?`, later[0].ID, first.ID).Scan(&status, &linked); err != nil || status != "sent" || linked != draft.ID {
		t.Fatalf("first=%q later draft=%q want %q err=%v", status, linked, draft.ID, err)
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatal(err)
	}
	if code := client.do("DELETE", "/api/mail/drafts/"+draft.ID, nil, nil); code != http.StatusOK {
		t.Fatal(code)
	}
	for i, s := range later {
		want := "canceled"
		if i == 0 && headStatus == "sent" {
			want = "sent"
		}
		a.processScheduledSend(t.Context(), s.ID, "", "", "")
		if err := a.db.QueryRow("SELECT status FROM scheduled_sends WHERE id=?", s.ID).Scan(&status); err != nil || status != want {
			t.Fatalf("later schedule status=%q err=%v", status, err)
		}
	}
	var queued int
	if err := a.db.QueryRow("SELECT COUNT(*) FROM send_queue").Scan(&queued); err != nil || queued != wantQueued {
		t.Fatalf("queued=%d err=%v", queued, err)
	}
}

func TestScheduledSendRequiresFinalStatusBeforeDraftCleanup(t *testing.T) {
	a, client, draft := draftConsistencyFixture(t)
	s := createScheduledBatch(t, a, client, draft.MailboxID, draft.ID, []string{"one@example.test"}, "")[0]
	path := trackedRawPath(t, a, draft.ID)
	// 领取后任务被中断恢复处理。迟到的成功收尾不能覆盖恢复结果或清理草稿。
	if _, err := a.db.Exec(`CREATE TRIGGER recover_on_enqueue AFTER INSERT ON send_queue BEGIN
 UPDATE scheduled_sends SET status='failed',error='interrupted' WHERE status='sending'; END`); err != nil {
		t.Fatal(err)
	}
	a.processScheduledSend(t.Context(), s.ID, "", "", "")
	var status, linked string
	if err := a.db.QueryRow("SELECT status,COALESCE(draft_id,'') FROM scheduled_sends WHERE id=?", s.ID).Scan(&status, &linked); err != nil || status != "failed" || linked != draft.ID {
		t.Fatalf("status=%q linked=%q err=%v", status, linked, err)
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatal(err)
	}
}

func TestScheduleRetryReadsEditedDraftAtBatchLimit(t *testing.T) {
	a, client, draft := draftConsistencyFixture(t)
	const batch = "full-retry"
	stamp := queueTimestamp(a.now().Add(2 * time.Hour))
	req := map[string]any{"mailboxId": draft.MailboxID, "draftId": draft.ID, "to": []string{"one@example.test"}, "subject": "old", "text": "old body", "batchId": batch, "sendAt": stamp}
	var first ScheduledSend
	if code := client.do("POST", "/api/mail/schedule-send", req, &first); code != http.StatusCreated {
		t.Fatal(code)
	}
	if code := client.do("POST", "/api/mail/drafts/"+draft.ID, map[string]any{"mailboxId": draft.MailboxID, "subject": "edited", "text": "new body"}, nil); code != http.StatusOK {
		t.Fatal(code)
	}
	checkRetry := func() {
		t.Helper()
		var retry ScheduledSend
		if code := client.do("POST", "/api/mail/schedule-send", req, &retry); code != http.StatusOK || retry.ID != first.ID || retry.Subject != "edited" || retry.Snippet != "new body" || !retry.CreatedAt.Equal(first.CreatedAt) {
			t.Fatalf("retry code=%d item=%+v", code, retry)
		}
	}
	checkRetry()
	for i := 1; i < maxScheduledBatchRows; i++ {
		if _, err := a.db.Exec("INSERT INTO scheduled_sends(id,user_id,mailbox_id,batch_id,payload_json,send_at,status,created_at,updated_at) SELECT ?,user_id,mailbox_id,batch_id,'{}',send_at,status,created_at,updated_at FROM scheduled_sends WHERE id=?", newID("sched"), first.ID); err != nil {
			t.Fatal(err)
		}
	}
	checkRetry()
	req["to"] = []string{"extra@example.test"}
	if code := client.do("POST", "/api/mail/schedule-send", req, nil); code != http.StatusBadRequest {
		t.Fatal(code)
	}
}

func TestScheduledBatchRetainsDraftLinkThroughCleanup(t *testing.T) {
	a, client, draft := draftConsistencyFixture(t)
	rows := createScheduledBatch(t, a, client, draft.MailboxID, draft.ID, []string{"first@example.test", "second@example.test"}, "long-lived-batch")
	if code := client.do("DELETE", "/api/mail/schedule-send/"+rows[0].ID, nil, nil); code != http.StatusOK {
		t.Fatal(code)
	}
	// 第一位收件人已取消，第二位仍在将来发送。只有第一条记录直接关联草稿。
	old := queueTimestamp(a.now().Add(-31 * 24 * time.Hour))
	if _, err := a.db.Exec("UPDATE scheduled_sends SET updated_at=? WHERE id=?", old, rows[0].ID); err != nil {
		t.Fatal(err)
	}
	a.cleanupStaleEvents(t.Context())
	if code := client.do("POST", "/api/mail/drafts/"+draft.ID, map[string]any{"mailboxId": draft.MailboxID, "subject": "updated after retention", "text": "revised"}, nil); code != http.StatusOK {
		t.Fatal(code)
	}
	var raw string
	if err := a.db.QueryRow("SELECT payload_json FROM scheduled_sends WHERE id=? AND status='pending'", rows[1].ID).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	var preview ScheduledSend
	applyScheduledSendPreview(&preview, raw)
	if preview.Subject != "updated after retention" || len(preview.To) != 1 || preview.To[0] != "second@example.test" {
		t.Errorf("stale sibling preview: %+v", preview)
	}
	if code := client.do("DELETE", "/api/mail/drafts/"+draft.ID, nil, nil); code != http.StatusOK {
		t.Fatal(code)
	}
	a.processScheduledSend(t.Context(), rows[1].ID, "", "", "")
	var status string
	var queued int
	if err := a.db.QueryRow("SELECT status,(SELECT COUNT(*) FROM send_queue) FROM scheduled_sends WHERE id=?", rows[1].ID).Scan(&status, &queued); err != nil || status != "canceled" || queued != 0 {
		t.Fatalf("sibling status=%q queued=%d err=%v", status, queued, err)
	}
	a.cleanupStaleEvents(t.Context())
	var retained int
	if err := a.db.QueryRow("SELECT COUNT(*) FROM scheduled_sends WHERE id=?", rows[0].ID).Scan(&retained); err != nil || retained != 0 {
		t.Fatalf("retained=%d err=%v", retained, err)
	}
}

func TestScheduledBatchRejectsDraftRebinding(t *testing.T) {
	a, client, original := draftConsistencyFixture(t)
	other := createBatchDraft(t, a, client, original.MailboxID)
	for _, tc := range []struct{ batch, draftID string }{
		{"with-draft", original.ID},
		{"without-draft", ""},
	} {
		t.Run(tc.batch, func(t *testing.T) {
			rows := createScheduledBatch(t, a, client, original.MailboxID, tc.draftID, []string{"one@example.test", "two@example.test"}, tc.batch)
			// 首条取消后，第二位收件人依然属于原批次。
			if code := client.do("DELETE", "/api/mail/schedule-send/"+rows[0].ID, nil, nil); code != http.StatusOK {
				t.Fatal(code)
			}
			req := map[string]any{"mailboxId": other.MailboxID, "draftId": other.ID, "batchId": tc.batch, "sendAt": rows[1].SendAt, "to": []string{"private@example.test"}, "subject": "private", "text": "body"}
			if code := client.do("POST", "/api/mail/schedule-send", req, nil); code != http.StatusConflict {
				t.Errorf("reusing batch returned %d", code)
			}
			if code := client.do("POST", "/api/mail/drafts/"+other.ID, map[string]any{"mailboxId": other.MailboxID, "subject": "private edit", "text": "confidential"}, nil); code != http.StatusOK {
				t.Fatal(code)
			}
			var raw string
			if err := a.db.QueryRow("SELECT payload_json FROM scheduled_sends WHERE id=? AND status='pending'", rows[1].ID).Scan(&raw); err != nil {
				t.Fatal(err)
			}
			var preview ScheduledSend
			applyScheduledSendPreview(&preview, raw)
			if preview.Subject != rows[1].Subject || preview.Snippet != rows[1].Snippet {
				t.Fatalf("other draft overwrote pending recipient: %+v", preview)
			}
		})
	}
}

func TestScheduledBatchConcurrentDraftBinding(t *testing.T) {
	a, client, first := draftConsistencyFixture(t)
	second := createBatchDraft(t, a, client, first.MailboxID)
	var userID string
	if err := a.db.QueryRow("SELECT user_id FROM mailboxes WHERE id=?", first.MailboxID).Scan(&userID); err != nil {
		t.Fatal(err)
	}
	start := make(chan struct{})
	results := make(chan error, 2)
	now := a.now()
	for _, draft := range []MailMessage{first, second} {
		go func(draft MailMessage) {
			item := ScheduledSend{ID: newID("sched"), MailboxID: draft.MailboxID, DraftID: draft.ID, SendAt: now.Add(time.Hour), Status: "pending"}
			<-start
			_, _, err := a.insertScheduledSend(t.Context(), userID, item, "concurrent-drafts", "{}", queueTimestamp(now), &draft)
			results <- err
		}(draft)
	}
	close(start)
	aErr, bErr := <-results, <-results
	if !(aErr == nil && bErr == errScheduledBatchDraftConflict || bErr == nil && aErr == errScheduledBatchDraftConflict) {
		t.Fatalf("expected one success and one draft conflict, got %v and %v", aErr, bErr)
	}
	var count int
	if err := a.db.QueryRow("SELECT COUNT(*) FROM scheduled_sends WHERE batch_id='concurrent-drafts'").Scan(&count); err != nil || count != 1 {
		t.Fatalf("batch rows=%d err=%v", count, err)
	}
}

func TestDraftMoveCancelsBatchAtomically(t *testing.T) {
	a, client, draft := draftConsistencyFixture(t)
	items := createScheduledBatch(t, a, client, draft.MailboxID, draft.ID, []string{"first@example.test", "second@example.test"}, "move-cancel")
	ctx := t.Context()
	before, err := a.maildirMessageState(ctx, draft.ID)
	if err != nil {
		t.Fatal(err)
	}
	trash, err := a.ensureFolder(ctx, draft.MailboxID, "Trash")
	if err != nil {
		t.Fatal(err)
	}
	check := func(status string) {
		t.Helper()
		for _, item := range items {
			var got, raw string
			if err := a.db.QueryRow("SELECT status,payload_json FROM scheduled_sends WHERE id=?", item.ID).Scan(&got, &raw); err != nil || got != status || (raw == "") != (status == "canceled") {
				t.Fatalf("schedule=%s status=%s payload=%d err=%v", item.ID, got, len(raw), err)
			}
		}
	}
	if _, err := a.db.Exec("CREATE TRIGGER skip_sibling BEFORE UPDATE OF status ON scheduled_sends WHEN OLD.draft_id IS NULL BEGIN SELECT RAISE(IGNORE); END"); err != nil {
		t.Fatal(err)
	}
	if err := a.moveMessageMaildir(ctx, draft.ID, trash); err == nil {
		t.Fatal("moved draft despite skipped cancellation")
	}
	if after, err := a.maildirMessageState(ctx, draft.ID); err != nil || after != before {
		t.Fatalf("draft changed: %+v err=%v", after, err)
	}
	if _, err := os.Stat(before.RawPath); err != nil {
		t.Fatal(err)
	}
	check("pending")
	if _, err := a.db.Exec("DROP TRIGGER skip_sibling"); err != nil {
		t.Fatal(err)
	}
	if code := client.do("POST", "/api/mail/messages/"+draft.ID+"/move", map[string]any{"folder": "Trash"}, nil); code != http.StatusOK {
		t.Fatal(code)
	}
	check("canceled")
	if err := a.moveMessageMaildir(ctx, draft.ID, before.FolderID); err != nil {
		t.Fatal(err)
	}
	for _, item := range items {
		a.processScheduledSend(ctx, item.ID, "", "", "")
	}
	check("canceled")
}

func TestMaildirSyncCancelsMovedDraftBatch(t *testing.T) {
	a, client, draft := draftConsistencyFixture(t)
	createScheduledBatch(t, a, client, draft.MailboxID, draft.ID, []string{"first@example.test", "second@example.test"}, "move-sync")
	old := trackedRawPath(t, a, draft.ID)
	base := filepath.Dir(filepath.Dir(filepath.Dir(old)))
	target := filepath.Join(maildirFolderPath(base, "Trash"), "cur", filepath.Base(old))
	if err := os.MkdirAll(filepath.Dir(target), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(old, target); err != nil {
		t.Fatal(err)
	}
	if _, err := a.syncMaildirOnce(t.Context()); err != nil {
		t.Fatal(err)
	}
	if got := trackedRawPath(t, a, draft.ID); got != target {
		t.Fatalf("tracked %s, want %s", got, target)
	}
	var n int
	if err := a.db.QueryRow("SELECT COUNT(*) FROM scheduled_sends WHERE batch_id='move-sync' AND status='canceled' AND payload_json=''").Scan(&n); err != nil || n != 2 {
		t.Fatalf("canceled=%d err=%v", n, err)
	}
}

func TestScheduleInsertRejectsStaleDraft(t *testing.T) {
	a, client, draft := draftConsistencyFixture(t)
	user, _ := defaultAdminUserAndMailbox(t, a)
	ctx := t.Context()
	// 按排期请求的实际顺序读取草稿，分别在插入前完成另一个窗口的保存和移动。
	for _, change := range []string{"edit", "move"} {
		selected, err := a.messageByID(ctx, draft.ID, false)
		if err != nil {
			t.Fatal(err)
		}
		if change == "edit" {
			if code := client.do("POST", "/api/mail/drafts/"+draft.ID, map[string]any{"mailboxId": draft.MailboxID, "subject": "edited", "text": "keep this"}, nil); code != http.StatusOK {
				t.Fatal(code)
			}
		} else if code := client.do("POST", "/api/mail/messages/"+draft.ID+"/move", map[string]any{"folder": "Trash"}, nil); code != http.StatusOK {
			t.Fatal(code)
		}
		for _, batch := range []string{"", "stale-" + change} {
			now := a.now()
			item := ScheduledSend{ID: newID("sched"), MailboxID: selected.MailboxID, DraftID: selected.ID, SendAt: now.Add(time.Hour), Status: "pending"}
			inserted, capped, err := a.insertScheduledSend(ctx, user.ID, item, batch, "{}", queueTimestamp(now), selected)
			if inserted || capped || err != errMessageSourceChanged {
				t.Errorf("%s batch=%q: inserted=%v capped=%v err=%v", change, batch, inserted, capped, err)
			}
		}
	}
	var count int
	if err := a.db.QueryRow("SELECT COUNT(*) FROM scheduled_sends WHERE draft_id=?", draft.ID).Scan(&count); err != nil || count != 0 {
		t.Fatalf("stale rows=%d err=%v", count, err)
	}
}

func TestScheduleBatchRejectsLateRecipientAfterDraftMove(t *testing.T) {
	a, client, draft := draftConsistencyFixture(t)
	const batch = "late-recipient"
	rows := createScheduledBatch(t, a, client, draft.MailboxID, draft.ID, []string{"one@example.test"}, batch)
	if code := client.do("POST", "/api/mail/messages/"+draft.ID+"/move", map[string]any{"folder": "Trash"}, nil); code != http.StatusOK {
		t.Fatal(code)
	}
	req := map[string]any{"mailboxId": draft.MailboxID, "to": []string{"late@example.test"}, "subject": "batch cancel", "text": "body", "sendAt": rows[0].SendAt, "batchId": batch}
	if code := client.do("POST", "/api/mail/schedule-send", req, nil); code != http.StatusConflict {
		t.Errorf("late recipient status=%d", code)
	}
	var pending int
	if err := a.db.QueryRow("SELECT COUNT(*) FROM scheduled_sends WHERE batch_id=? AND status='pending'", batch).Scan(&pending); err != nil || pending != 0 {
		t.Fatalf("late recipients=%d err=%v", pending, err)
	}
}

func TestDraftEditRechecksSnapshotBeforeWriting(t *testing.T) {
	for _, tc := range []struct {
		name, change string
		base         bool
	}{
		{"legacy client", "UPDATE messages SET subject='other edit',imap_modseq=imap_modseq+1 WHERE id=?", false},
		{"new membership", "UPDATE messages SET imap_uid=imap_uid+1000 WHERE id=?", true},
		{"disabled mailbox", "UPDATE mailboxes SET status='disabled' WHERE id=(SELECT mailbox_id FROM messages WHERE id=?)", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a, _, draft := draftConsistencyFixture(t)
			user := benchUser(t, a)
			before := trackedRawPath(t, a, draft.ID)
			payload := map[string]any{"mailboxId": draft.MailboxID, "subject": "stale edit", "text": "x"}
			if tc.base {
				payload["baseModseq"] = draft.IMAPModSeq
			}
			body, err := json.Marshal(payload)
			if err != nil {
				t.Fatal(err)
			}
			writer := a.db
			changed := false
			c := &mailQueryConnector{inner: writer.Driver(), dsn: sqliteDSN(a.config().DBPath), beforeQuery: func(n int64) {
				// After the mailbox and draft snapshots, before the attachment totals.
				if n == 3 {
					res, err := writer.Exec(tc.change, draft.ID)
					if err != nil {
						t.Fatal(err)
					}
					count, err := res.RowsAffected()
					if err != nil || count != 1 {
						t.Fatalf("changed rows=%d err=%v", count, err)
					}
					changed = true
				}
			}}
			a.db = sql.OpenDB(c)
			a.db.SetMaxOpenConns(1)
			t.Cleanup(func() { a.db.Close(); a.db = writer })
			ctx := context.WithValue(t.Context(), userContextKey, user)
			req := httptest.NewRequestWithContext(ctx, "POST", "/api/mail/drafts/"+draft.ID, strings.NewReader(string(body)))
			req.Header.Set("Content-Type", "application/json")
			rec := httptest.NewRecorder()
			a.handleSaveDraft(rec, withChiParam(req, "id", draft.ID))
			if !changed || rec.Code != http.StatusConflict {
				t.Errorf("changed=%v status=%d", changed, rec.Code)
			}
			want := draft.Subject
			if !tc.base {
				want = "other edit"
			}
			var subject, path string
			if err := writer.QueryRow("SELECT subject,raw_path FROM messages WHERE id=?", draft.ID).Scan(&subject, &path); err != nil || subject != want || path != before {
				t.Errorf("subject=%q path changed=%v err=%v", subject, path != before, err)
			}
			if _, err := os.Stat(before); err != nil {
				t.Error(err)
			}
		})
	}
}

func TestDeleteMailFolderRechecksScopeDuringEvacuation(t *testing.T) {
	for _, tc := range []struct {
		name, change string
		second       bool
	}{
		{"renamed before second move", "UPDATE folders SET name='Keep',role='keep' WHERE id=OLD.folder_id", true},
		{"disabled after last move", "UPDATE mailboxes SET status='disabled' WHERE id=OLD.mailbox_id", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := newTestApp(t)
			stopTestWorkers(a)
			a.updateConfig(func(c *Config) { c.MaildirRoot = t.TempDir() })
			_, client := testServerClient(t, a)
			_, mb := defaultAdminUserAndMailbox(t, a)
			folder := reconcileTestFolder(t, a, mb.ID, "TempWork", "")
			inbox := reconcileTestFolder(t, a, mb.ID, "Inbox", "")
			insertBulkTestMessage(t, a, mb.ID, folder, "first", 100, false, false)
			var before maildirMessageState
			if tc.second {
				insertBulkTestMessage(t, a, mb.ID, folder, "second", 101, false, false)
				var err error
				before, err = a.maildirMessageState(t.Context(), "second")
				if err != nil {
					t.Fatal(err)
				}
			}
			if _, err := a.db.Exec("CREATE TRIGGER change_scope AFTER UPDATE OF folder_id ON messages WHEN NEW.id='first' BEGIN " + tc.change + "; END"); err != nil {
				t.Fatal(err)
			}
			if code := client.do("DELETE", "/api/mail/folders/"+folder, nil, nil); code != http.StatusConflict {
				t.Errorf("stale delete returned %d", code)
			}
			if got := messageFolderID(t, a, "first"); got != inbox {
				t.Fatalf("first move lost, folder=%q", got)
			}
			if _, err := a.folderByID(t.Context(), folder, mb.ID); err != nil {
				t.Fatalf("source folder lost: %v", err)
			}
			if tc.second {
				if after, err := a.maildirMessageState(t.Context(), "second"); err != nil || after != before {
					t.Fatalf("second message changed: %+v err=%v", after, err)
				}
			}
		})
	}
}

func TestCreateMailFolderConcurrentNames(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	user, mb := defaultAdminUserAndMailbox(t, a)
	const requests = 12
	ready := sync.WaitGroup{}
	ready.Add(requests)
	start := make(chan struct{})
	codes := make(chan int, requests)
	for i := range requests {
		name := []string{"Projects", "projects"}[i%2]
		req := httptest.NewRequest(http.MethodPost, "/api/mail/folders?mailboxId="+mb.ID, strings.NewReader(jsonEncode(map[string]string{"name": name}))).WithContext(context.WithValue(t.Context(), userContextKey, user))
		go func() {
			rec := httptest.NewRecorder()
			ready.Done()
			<-start
			a.handleCreateMailFolder(rec, req)
			codes <- rec.Code
		}()
	}
	ready.Wait()
	close(start)
	counts := map[int]int{}
	for range requests {
		counts[<-codes]++
	}
	var n int
	if err := a.db.QueryRow("SELECT COUNT(*) FROM folders WHERE mailbox_id=? AND lower(name)='projects'", mb.ID).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if counts[http.StatusCreated] != 1 || counts[http.StatusConflict] != requests-1 || n != 1 {
		t.Fatalf("response codes=%v saved folders=%d", counts, n)
	}
}

type folderMutationBody struct {
	*strings.Reader
	beforeRead func()
}

func (b *folderMutationBody) Read(p []byte) (int, error) { b.beforeRead(); return b.Reader.Read(p) }
func (*folderMutationBody) Close() error                 { return nil }

func TestCreateMailFolderRejectsDisabledMailboxDuringRequest(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	user, mb := defaultAdminUserAndMailbox(t, a)
	req := httptest.NewRequest(http.MethodPost, "/api/mail/folders?mailboxId="+mb.ID, nil).WithContext(context.WithValue(t.Context(), userContextKey, user))
	req.Body = &folderMutationBody{strings.NewReader(`{"name":"Projects"}`), sync.OnceFunc(func() {
		if _, err := a.db.Exec("UPDATE mailboxes SET status='disabled' WHERE id=?", mb.ID); err != nil {
			t.Fatal(err)
		}
	})}
	rec := httptest.NewRecorder()
	a.handleCreateMailFolder(rec, req)
	var n int
	if err := a.db.QueryRow("SELECT COUNT(*) FROM folders WHERE mailbox_id=? AND name='Projects'", mb.ID).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if rec.Code != http.StatusNotFound || n != 0 {
		t.Fatalf("status=%d saved folders=%d", rec.Code, n)
	}
}

func TestRenameMailFolderRejectsStaleOwnerBeforeCommit(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	root := t.TempDir()
	a.updateConfig(func(c *Config) { c.MaildirRoot = root })
	user, mb := defaultAdminUserAndMailbox(t, a)
	folder := reconcileTestFolder(t, a, mb.ID, "Projects", "")
	box, err := a.maildirMailboxByID(t.Context(), mb.ID)
	if err != nil {
		t.Fatal(err)
	}
	base := filepath.Join(root, box.Domain, box.LocalPart, "Maildir")
	original := filepath.Join(base, ".Projects", "cur", "original")
	if err := os.MkdirAll(filepath.Dir(original), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(original, []byte("original"), 0600); err != nil {
		t.Fatal(err)
	}
	req := withChiParam(benchHandlerReq(t, user, "/api/mail/folders/"+folder+"?mailboxId="+mb.ID), "id", folder)
	req.Method = http.MethodPost
	req.Body = &folderMutationBody{strings.NewReader(`{"name":"Later"}`), sync.OnceFunc(func() {
		if _, err := a.db.Exec("UPDATE domains SET status='disabled' WHERE id=?", mb.DomainID); err != nil {
			t.Fatal(err)
		}
	})}
	rec := httptest.NewRecorder()
	a.handleRenameMailFolder(rec, req)
	f, err := a.folderByID(t.Context(), folder, mb.ID)
	if rec.Code != http.StatusConflict || err != nil || f.Name != "Projects" {
		t.Errorf("status=%d folder=%+v err=%v", rec.Code, f, err)
	}
	if _, err := os.Stat(original); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(base, ".Later")); !os.IsNotExist(err) {
		t.Fatalf("unexpected rename target: %v", err)
	}
}

func TestReorderMailFoldersRollsBackChangedScope(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	user, mb := defaultAdminUserAndMailbox(t, a)
	one := reconcileTestFolder(t, a, mb.ID, "One", "")
	two := reconcileTestFolder(t, a, mb.ID, "Two", "")
	if _, err := a.db.Exec("UPDATE folders SET sort_order=10 WHERE id IN (?,?)", one, two); err != nil {
		t.Fatal(err)
	}
	if _, err := a.db.Exec(`CREATE TRIGGER change_second_folder AFTER UPDATE OF sort_order ON folders WHEN NEW.name='One'
 BEGIN UPDATE folders SET role='drafts' WHERE name='Two' AND mailbox_id=NEW.mailbox_id; END`); err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPost, "/api/mail/folders/reorder?mailboxId="+mb.ID, strings.NewReader(jsonEncode(map[string]any{"folderIds": []string{one, two}}))).WithContext(context.WithValue(t.Context(), userContextKey, user))
	rec := httptest.NewRecorder()
	a.handleReorderMailFolders(rec, req)
	if rec.Code != http.StatusConflict {
		t.Errorf("stale reorder status=%d", rec.Code)
	}
	for _, id := range []string{one, two} {
		if f, err := a.folderByID(t.Context(), id, mb.ID); err != nil || f.SortOrder != 10 || f.Role == "drafts" {
			t.Errorf("partially reordered folder=%+v err=%v", f, err)
		}
	}
}

func TestDraftCreateFailureOnlyRemovesOriginalVersion(t *testing.T) {
	for _, tc := range []struct {
		name             string
		edited, writable bool
	}{
		{"original", false, false},
		{"edited", true, false},
		{"edited with writable Maildir", true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			edited := tc.edited
			a := newTestApp(t)
			stopTestWorkers(a)
			user, mb := defaultAdminUserAndMailbox(t, a)
			root := t.TempDir()
			if !tc.writable {
				root = filepath.Join(root, "not-a-directory")
				if err := os.WriteFile(root, []byte("unavailable"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			a.updateConfig(func(c *Config) { c.MaildirRoot = root })
			payload := map[string]any{"mailboxId": mb.ID, "subject": "initial", "text": "first", "clientToken": "draft-window", "attachments": []map[string]string{{"filename": "note.txt", "contentBase64": "YWJj"}}}
			req := httptest.NewRequest(http.MethodPost, "/api/mail/drafts", strings.NewReader(jsonEncode(payload))).WithContext(context.WithValue(t.Context(), userContextKey, user))
			rec := httptest.NewRecorder()
			// Hold publication after the initial INSERT has committed. A second writer
			// can save a new version while the original request is waiting for disk.
			maildirPathsMu.Lock()
			unlock := sync.OnceFunc(maildirPathsMu.Unlock)
			defer unlock()
			done := make(chan struct{})
			go func() { defer close(done); a.handleSaveDraft(rec, req) }()
			var id, path string
			deadline := time.Now().Add(5 * time.Second)
			for {
				err := a.db.QueryRow("SELECT m.id,a.storage_path FROM messages m JOIN attachments a ON a.message_id=m.id WHERE m.draft_token='draft-window'").Scan(&id, &path)
				if err == nil {
					break
				}
				if err != sql.ErrNoRows || time.Now().After(deadline) {
					t.Fatalf("draft did not reach publication: %v", err)
				}
				select {
				case <-done:
					t.Fatalf("early status=%d", rec.Code)
				case <-time.After(time.Millisecond):
				}
			}
			if edited {
				if _, err := a.db.Exec("UPDATE messages SET subject='saved elsewhere',imap_modseq=imap_modseq+1 WHERE id=?", id); err != nil {
					t.Fatal(err)
				}
			}
			unlock()
			<-done
			want := http.StatusInternalServerError
			if edited {
				want = http.StatusConflict
			}
			if rec.Code != want {
				t.Errorf("status=%d want %d", rec.Code, want)
			}
			var subject string
			err := a.db.QueryRow("SELECT subject FROM messages WHERE id=?", id).Scan(&subject)
			data, readErr := os.ReadFile(path)
			if edited {
				if got := trackedRawPath(t, a, id); got != "" {
					t.Error("stale initial MIME published over a newer edit")
				}
				if err != nil || subject != "saved elsewhere" || readErr != nil || string(data) != "abc" {
					t.Fatalf("newer draft lost, query=%v file=%v", err, readErr)
				}
			} else if err != sql.ErrNoRows || !os.IsNotExist(readErr) {
				t.Fatalf("original was not cleaned up: query=%v file=%v", err, readErr)
			}
		})
	}
}

func TestDraftCreateRechecksMailboxAfterTokenWait(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	user, mb := defaultAdminUserAndMailbox(t, a)
	payload := map[string]any{"mailboxId": mb.ID, "text": "first", "clientToken": "waiting-window"}
	req := httptest.NewRequest(http.MethodPost, "/api/mail/drafts", strings.NewReader(jsonEncode(payload))).WithContext(context.WithValue(t.Context(), userContextKey, user))
	rec := httptest.NewRecorder()
	key := "draft-token:" + mb.ID + ":waiting-window"
	unlock := sync.OnceFunc(a.lockMaildirMessage(key))
	defer unlock()
	done := make(chan struct{})
	go func() { defer close(done); a.handleSaveDraft(rec, req) }()
	waitForMaildirLockWaiters(t, a, key, 1)
	if _, err := a.db.Exec("UPDATE domains SET status='disabled' WHERE id=?", mb.DomainID); err != nil {
		t.Fatal(err)
	}
	unlock()
	<-done
	var n int
	if err := a.db.QueryRow("SELECT COUNT(*) FROM messages WHERE draft_token='waiting-window'").Scan(&n); err != nil {
		t.Fatal(err)
	}
	if rec.Code != http.StatusConflict || n != 0 {
		t.Fatalf("status=%d saved drafts=%d", rec.Code, n)
	}
}
