package app

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/emersion/go-imap/v2"
	"github.com/emersion/go-imap/v2/imapclient"
)

// 同步里单封取信/解析/入库失败时，last_uid 仍然前进（不能一封坏信卡死后面
// 所有邮件），但失败的那封必须记进待重试表，按 UID 单独重取。否则它永久
// 留在远端、本地永远缺这一封。
type externalIMAPPendingTestClient struct {
	items       []externalIMAPRemoteMessage
	raw         map[uint32][]byte
	rawFailures int
	uidValidity uint32
	fetchAfter  []uint32
}

func (c *externalIMAPPendingTestClient) Close() error { return nil }

func (c *externalIMAPPendingTestClient) ListFolders(context.Context) ([]externalIMAPRemoteFolder, error) {
	return nil, nil
}

func (c *externalIMAPPendingTestClient) FetchSummaries(context.Context, string, string, string, int, string) ([]externalIMAPRemoteMessage, string, int, error) {
	return nil, "", 0, nil
}

func (c *externalIMAPPendingTestClient) FetchNew(_ context.Context, _ string, afterUID uint32, limit int) ([]externalIMAPRemoteMessage, error) {
	c.fetchAfter = append(c.fetchAfter, afterUID)
	out := make([]externalIMAPRemoteMessage, 0, len(c.items))
	for _, item := range c.items {
		if item.UID > afterUID {
			out = append(out, item)
		}
	}
	if limit > 0 && len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

func (c *externalIMAPPendingTestClient) FetchRaw(_ context.Context, folder string, uid uint32) ([]byte, externalIMAPRemoteMessage, error) {
	if c.rawFailures > 0 {
		c.rawFailures--
		return nil, externalIMAPRemoteMessage{}, errors.New("synthetic raw fetch failure")
	}
	raw, ok := c.raw[uid]
	if !ok {
		return nil, externalIMAPRemoteMessage{}, errors.New("synthetic missing raw body")
	}
	return raw, externalIMAPRemoteMessage{UID: uid, UIDValidity: c.uidValidity, Folder: folder}, nil
}

func (c *externalIMAPPendingTestClient) FetchAttachments(context.Context, string, uint32) ([]Attachment, error) {
	return nil, nil
}

func (c *externalIMAPPendingTestClient) FetchPart(context.Context, string, uint32, string) ([]byte, Attachment, error) {
	return nil, Attachment{}, nil
}

func (c *externalIMAPPendingTestClient) SetRead(context.Context, string, uint32, bool) error {
	return nil
}

func insertExternalIMAPPendingTestAccount(t *testing.T, a *App, accountID, userID, mailboxID string) externalIMAPAccountRecord {
	t.Helper()
	now := a.now().UTC().Format(time.RFC3339Nano)
	if _, err := a.db.Exec(`INSERT INTO external_imap_accounts(id,user_id,mailbox_id,name,host,port,tls_mode,username,password_ciphertext,storage_mode,sync_read_state,enabled,last_status,created_at,updated_at)
		VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`, accountID, userID, mailboxID, "pending retry", "imap.example.test", 993, externalIMAPTLS, "remote@example.test", "ciphertext", externalIMAPStorageLocal, 1, 1, "idle", now, now); err != nil {
		t.Fatal(err)
	}
	return externalIMAPAccountRecord{ExternalIMAPAccount: ExternalIMAPAccount{
		ID: accountID, UserID: userID, MailboxID: mailboxID,
		Username: "remote@example.test", StorageMode: externalIMAPStorageLocal,
	}}
}

func seedExternalIMAPPendingRow(t *testing.T, a *App, accountID string, uidValidity, uid uint32, next time.Time) {
	t.Helper()
	stamp := a.now().UTC().Format(time.RFC3339Nano)
	if _, err := a.db.Exec(`INSERT INTO external_imap_pending_fetches
		(account_id,remote_folder,uid_validity,uid,attempts,last_error,next_attempt_at,created_at,updated_at)
		VALUES(?,?,?,?,1,'seeded',?,?,?)`, accountID, "INBOX", uidValidity, uid, next.UTC().Format(time.RFC3339Nano), stamp, stamp); err != nil {
		t.Fatal(err)
	}
}

func TestExternalIMAPFailedMessageIsRetriedFromPendingTable(t *testing.T) {
	a := newTestApp(t)
	_, mailbox := defaultAdminUserAndMailbox(t, a)
	account := insertExternalIMAPPendingTestAccount(t, a, "ximap_pending_retry", mailbox.UserID, mailbox.ID)
	base := a.now().UTC()
	a.setNow(func() time.Time { return base })

	client := &externalIMAPPendingTestClient{
		items: []externalIMAPRemoteMessage{
			{UID: 1, UIDValidity: 7, Folder: "INBOX", IsRead: true,
				Raw: []byte("From: sender@example.test\r\nTo: remote@example.test\r\nSubject: first\r\nMessage-ID: <pending-one@example.test>\r\n\r\nbody one")},
			{UID: 2, UIDValidity: 7, Folder: "INBOX", IsRead: false},
		},
		raw: map[uint32][]byte{
			2: []byte("From: sender@example.test\r\nTo: remote@example.test\r\nSubject: retry me\r\nMessage-ID: <pending-two@example.test>\r\n\r\nbody two"),
		},
		rawFailures: 1,
		uidValidity: 7,
	}
	folder := externalIMAPRemoteFolder{Name: "INBOX", UIDValidity: 7}

	imported, _, failed, err := a.syncExternalIMAPFolder(t.Context(), account, client, folder)
	if err != nil {
		t.Fatalf("first sync: %v", err)
	}
	if imported != 1 || failed != 1 {
		t.Fatalf("first sync imported=%d failed=%d, want 1 and 1", imported, failed)
	}
	var pending int
	if err := a.db.QueryRow(`SELECT COUNT(*) FROM external_imap_pending_fetches WHERE account_id=? AND uid=2`, account.ID).Scan(&pending); err != nil {
		t.Fatal(err)
	}
	if pending != 1 {
		t.Fatalf("failed UID was not scheduled for retry (pending rows=%d)", pending)
	}

	// 过了 5 分钟退避窗口，同一文件夹再同步一次：增量扫描从 last_uid=2 开始
	// 什么也看不到，只有待重试表能把 UID 2 取回来。
	a.setNow(func() time.Time { return base.Add(6 * time.Minute) })
	imported, _, failed, err = a.syncExternalIMAPFolder(t.Context(), account, client, folder)
	if err != nil {
		t.Fatalf("retry sync: %v", err)
	}
	if imported != 1 || failed != 0 {
		t.Fatalf("retry sync imported=%d failed=%d, want 1 and 0", imported, failed)
	}
	if err := a.db.QueryRow(`SELECT COUNT(*) FROM external_imap_pending_fetches WHERE account_id=?`, account.ID).Scan(&pending); err != nil {
		t.Fatal(err)
	}
	if pending != 0 {
		t.Fatalf("pending rows after successful retry=%d, want 0", pending)
	}
	var copies int
	if err := a.db.QueryRow(`SELECT COUNT(*) FROM messages WHERE mailbox_id=? AND message_id='<pending-two@example.test>'`, mailbox.ID).Scan(&copies); err != nil {
		t.Fatal(err)
	}
	if copies != 1 {
		t.Fatalf("retried message stored %d times, want 1", copies)
	}
	if !a.externalIMAPRemoteMessageExists(t.Context(), account.ID, "INBOX", 7, 2) {
		t.Fatal("retried UID has no external mapping")
	}
}

func TestExternalIMAPPendingFetchGivesUpAfterMaxAttempts(t *testing.T) {
	a := newTestApp(t)
	_, mailbox := defaultAdminUserAndMailbox(t, a)
	account := insertExternalIMAPPendingTestAccount(t, a, "ximap_pending_giveup", mailbox.UserID, mailbox.ID)
	base := a.now().UTC()
	a.setNow(func() time.Time { return base })

	client := &externalIMAPPendingTestClient{
		items: []externalIMAPRemoteMessage{
			{UID: 1, UIDValidity: 7, Folder: "INBOX", Raw: []byte("From: sender@example.test\r\nTo: remote@example.test\r\nSubject: one\r\nMessage-ID: <giveup-one@example.test>\r\n\r\nbody")},
			{UID: 2, UIDValidity: 7, Folder: "INBOX"},
		},
		raw:         map[uint32][]byte{2: []byte("From: sender@example.test\r\nTo: remote@example.test\r\nSubject: two\r\nMessage-ID: <giveup-two@example.test>\r\n\r\nbody")},
		rawFailures: 100,
		uidValidity: 7,
	}
	folder := externalIMAPRemoteFolder{Name: "INBOX", UIDValidity: 7}
	if _, _, _, err := a.syncExternalIMAPFolder(t.Context(), account, client, folder); err != nil {
		t.Fatalf("first sync: %v", err)
	}

	for i := 0; i < externalIMAPPendingMaxAttempts; i++ {
		a.setNow(func() time.Time { return base.Add(time.Duration(i+1) * 25 * time.Hour) })
		if _, _, _, err := a.syncExternalIMAPFolder(t.Context(), account, client, folder); err != nil {
			t.Fatalf("retry %d: %v", i+1, err)
		}
	}
	var pending int
	if err := a.db.QueryRow(`SELECT COUNT(*) FROM external_imap_pending_fetches WHERE account_id=?`, account.ID).Scan(&pending); err != nil {
		t.Fatal(err)
	}
	if pending != 0 {
		t.Fatalf("pending rows after giving up=%d, want 0", pending)
	}
}

func TestExternalIMAPPendingFetchClearedWhenUIDValidityChanges(t *testing.T) {
	a := newTestApp(t)
	_, mailbox := defaultAdminUserAndMailbox(t, a)
	account := insertExternalIMAPPendingTestAccount(t, a, "ximap_pending_uidv", mailbox.UserID, mailbox.ID)
	base := a.now().UTC()
	a.setNow(func() time.Time { return base })
	now := base.Format(time.RFC3339Nano)
	if _, err := a.db.Exec(`INSERT INTO external_imap_folder_states(account_id,remote_folder,local_folder_id,uid_validity,last_uid,last_sync_at,created_at,updated_at)
		VALUES(?,?,?,?,?,?,?,?)`, account.ID, "INBOX", "", 7, 5, now, now, now); err != nil {
		t.Fatal(err)
	}
	seedExternalIMAPPendingRow(t, a, account.ID, 7, 2, base.Add(-time.Minute))

	client := &externalIMAPPendingTestClient{
		items: []externalIMAPRemoteMessage{
			{UID: 1, UIDValidity: 8, Folder: "INBOX", Raw: []byte("From: sender@example.test\r\nTo: remote@example.test\r\nSubject: new space\r\nMessage-ID: <uidv-eight@example.test>\r\n\r\nbody")},
		},
		raw:         map[uint32][]byte{},
		uidValidity: 8,
	}
	// 旧 UID 空间里的待重试项不能被拿去找新 UID。
	imported, _, _, err := a.syncExternalIMAPFolder(t.Context(), account, client, externalIMAPRemoteFolder{Name: "INBOX", UIDValidity: 8})
	if err != nil {
		t.Fatalf("sync after uidvalidity change: %v", err)
	}
	if imported != 1 {
		t.Fatalf("imported=%d, want 1", imported)
	}
	for _, after := range client.fetchAfter {
		if after == 1 {
			t.Fatalf("stale pending UID was retried in the new UID space (FetchNew after=1)")
		}
	}
	var pending int
	if err := a.db.QueryRow(`SELECT COUNT(*) FROM external_imap_pending_fetches WHERE account_id=?`, account.ID).Scan(&pending); err != nil {
		t.Fatal(err)
	}
	if pending != 0 {
		t.Fatalf("pending rows after uidvalidity change=%d, want 0", pending)
	}
}

func TestExternalIMAPPendingFetchDroppedWhenMessageDeletedRemotely(t *testing.T) {
	a := newTestApp(t)
	_, mailbox := defaultAdminUserAndMailbox(t, a)
	account := insertExternalIMAPPendingTestAccount(t, a, "ximap_pending_gone", mailbox.UserID, mailbox.ID)
	base := a.now().UTC()
	a.setNow(func() time.Time { return base })
	now := base.Format(time.RFC3339Nano)
	if _, err := a.db.Exec(`INSERT INTO external_imap_folder_states(account_id,remote_folder,local_folder_id,uid_validity,last_uid,last_sync_at,created_at,updated_at)
		VALUES(?,?,?,?,?,?,?,?)`, account.ID, "INBOX", "", 7, 2, now, now, now); err != nil {
		t.Fatal(err)
	}
	seedExternalIMAPPendingRow(t, a, account.ID, 7, 2, base.Add(-time.Minute))

	client := &externalIMAPPendingTestClient{
		items: []externalIMAPRemoteMessage{
			{UID: 1, UIDValidity: 7, Folder: "INBOX", IsRead: true, Raw: []byte("From: sender@example.test\r\nTo: remote@example.test\r\nSubject: still here\r\nMessage-ID: <gone-one@example.test>\r\n\r\nbody")},
		},
		raw:         map[uint32][]byte{},
		uidValidity: 7,
	}
	if _, skipped, _, err := a.syncExternalIMAPFolder(t.Context(), account, client, externalIMAPRemoteFolder{Name: "INBOX", UIDValidity: 7}); err != nil {
		t.Fatalf("sync: %v", err)
	} else if skipped != 1 {
		t.Fatalf("skipped=%d, want 1 (deleted remote UID)", skipped)
	}
	var pending int
	if err := a.db.QueryRow(`SELECT COUNT(*) FROM external_imap_pending_fetches WHERE account_id=?`, account.ID).Scan(&pending); err != nil {
		t.Fatal(err)
	}
	if pending != 0 {
		t.Fatalf("pending rows for deleted remote message=%d, want 0", pending)
	}
	var copies int
	if err := a.db.QueryRow(`SELECT COUNT(*) FROM messages WHERE mailbox_id=? AND message_id='<gone-two@example.test>'`, mailbox.ID).Scan(&copies); err != nil {
		t.Fatal(err)
	}
	if copies != 0 {
		t.Fatalf("deleted remote message was re-imported %d times", copies)
	}
}

func TestExternalIMAPPendingFetchUsesExactUID(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	a.updateConfig(func(c *Config) { c.ExternalIMAPMaxMessageMB = 1 })
	_, mailbox := defaultAdminUserAndMailbox(t, a)
	account := insertExternalIMAPPendingTestAccount(t, a, "ximap_pending_exact", mailbox.UserID, mailbox.ID)
	trace := &remoteAttachmentTestTrace{}
	client := newDeliveryIMAPClientWithOptions(t, imap.CapSet{imap.CapIMAP4rev1: {}, imap.CapUIDPlus: {}}, &imapclient.Options{DebugWriter: trace})
	ctx := t.Context()
	remote := &goExternalIMAPClient{client: client, headerOnly: true, maxMessageBytes: a.externalIMAPMaxMessageBytes()}
	const folderName = "INBOX"
	appendMessage := func(raw string) uint32 {
		t.Helper()
		cmd := client.Append(folderName, int64(len(raw)), nil)
		if _, err := io.WriteString(cmd, raw); err != nil {
			t.Fatal(err)
		}
		if err := cmd.Close(); err != nil {
			t.Fatal(err)
		}
		data, err := cmd.Wait()
		if err != nil || data.UID == 0 {
			t.Fatalf("APPEND data=%v err=%v", data, err)
		}
		return uint32(data.UID)
	}
	raw := func(id string) string {
		return submissionRaw("sender@example.test", "receiver@example.test", "<"+id+"@example.test>")
	}
	gone := appendMessage(raw("deleted"))
	small := appendMessage(raw("small"))
	large := appendMessage(raw("large") + strings.Repeat("x", 1<<20))
	selected, err := client.Select(folderName, nil).Wait()
	if err != nil {
		t.Fatal(err)
	}
	if err := remote.DeleteMessage(ctx, folderName, gone); err != nil {
		t.Fatal(err)
	}
	local, err := a.ensureFolder(ctx, mailbox.ID, "Retry")
	if err != nil {
		t.Fatal(err)
	}
	folder := externalIMAPRemoteFolder{Name: folderName, UIDValidity: selected.UIDValidity}
	now := a.now()
	if err := a.saveExternalIMAPFolderState(ctx, account.ID, folderName, local, folder.UIDValidity, large, queueTimestamp(now)); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name                  string
		uid, validity         uint32
		imported, skipped     int
		metadata, body, stale bool
	}{
		{name: "deleted", uid: gone, validity: folder.UIDValidity, skipped: 1, metadata: true},
		{name: "present", uid: small, validity: folder.UIDValidity, imported: 1, metadata: true, body: true},
		{name: "oversized", uid: large, validity: folder.UIDValidity, skipped: 1, metadata: true},
		{name: "past end", uid: large + 1, validity: folder.UIDValidity, skipped: 1},
		{name: "stale generation", uid: small, validity: folder.UIDValidity + 1, stale: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			retryFolder := folder
			retryFolder.UIDValidity = tc.validity
			seedExternalIMAPPendingRow(t, a, account.ID, tc.validity, tc.uid, now.Add(-time.Minute))
			trace.takeCommands()
			imported, skipped, failed, stop, err := a.retryExternalIMAPPendingFetches(ctx, account, remote, retryFolder, local, false)
			if imported != tc.imported || skipped != tc.skipped || failed != 0 || stop != tc.stale ||
				(tc.stale && !errors.Is(err, errExternalIMAPUIDChanged)) || (!tc.stale && err != nil) {
				t.Fatalf("imported=%d skipped=%d failed=%d stop=%t err=%v", imported, skipped, failed, stop, err)
			}
			var pending, attempts int
			wantPending := 0
			if tc.stale {
				wantPending = 1
			}
			if err := a.db.QueryRow(`SELECT COUNT(*), COALESCE(SUM(attempts),0) FROM external_imap_pending_fetches WHERE account_id=?`, account.ID).Scan(&pending, &attempts); err != nil || pending != wantPending || attempts != wantPending {
				t.Fatalf("pending=%d attempts=%d want=%d err=%v", pending, attempts, wantPending, err)
			}
			commands := trace.takeCommands()
			want := 1
			if tc.metadata {
				want++
			}
			if tc.body {
				want++
			}
			if len(commands) != want || !strings.HasPrefix(commands[0], "SELECT ") {
				t.Fatalf("expected one SELECT and %d UID FETCH commands, got %q", want-1, commands)
			}
			prefix := fmt.Sprintf("UID FETCH %d ", tc.uid)
			if tc.metadata && (!strings.HasPrefix(commands[1], prefix) || !strings.Contains(commands[1], "RFC822.SIZE") || strings.Contains(commands[1], "BODY")) {
				t.Errorf("unexpected metadata command: %q", commands[1])
			}
			if tc.body && (!strings.HasPrefix(commands[2], prefix) || !strings.Contains(commands[2], "BODY.PEEK[]")) {
				t.Errorf("unexpected body command: %q", commands[2])
			}
		})
	}
	for _, uid := range []uint32{gone, small, large, large + 1} {
		if got := a.externalIMAPRemoteMessageExists(ctx, account.ID, folderName, folder.UIDValidity, uid); got != (uid == small) {
			t.Errorf("unexpected mapping for UID %d: %t", uid, got)
		}
	}
	state, err := a.loadExternalIMAPFolderState(ctx, account.ID, folderName)
	if err != nil || state.LastUID != large || state.UIDValidity != folder.UIDValidity {
		t.Errorf("retry changed the cursor: %+v err=%v", state, err)
	}
}

func TestExternalIMAPPendingWriteFailureStopsCursor(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	_, mb := defaultAdminUserAndMailbox(t, a)
	account := insertExternalIMAPPendingTestAccount(t, a, "ximap_retry_write", mb.UserID, mb.ID)
	folder := externalIMAPRemoteFolder{Name: "INBOX", UIDValidity: 7}
	client := &externalIMAPPendingTestClient{items: uidValidityRescanItems("retry-write", 1, 7, 3), uidValidity: 7, rawFailures: 1}
	client.raw = map[uint32][]byte{2: client.items[1].Raw}
	client.items[1].Raw = nil
	if _, err := a.db.Exec("CREATE TRIGGER block_pending BEFORE INSERT ON external_imap_pending_fetches BEGIN SELECT RAISE(ABORT,'offline'); END"); err != nil {
		t.Fatal(err)
	}
	imported, _, _, err := a.syncExternalIMAPFolder(t.Context(), account, client, folder)
	state, loadErr := a.loadExternalIMAPFolderState(t.Context(), account.ID, folder.Name)
	if err == nil || imported != 1 || loadErr != nil || state.LastUID != 1 {
		t.Fatalf("imported=%d sync err=%v state=%+v err=%v", imported, err, state, loadErr)
	}
	if _, err := a.db.Exec("DROP TRIGGER block_pending"); err != nil {
		t.Fatal(err)
	}
	if n, _, failed, err := a.syncExternalIMAPFolder(t.Context(), account, client, folder); err != nil || failed != 0 || n != 2 {
		t.Fatalf("retry imported=%d failures=%d err=%v", n, failed, err)
	}
}

func TestExternalIMAPPendingHonorsDeletionAndSizeLimit(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	a.updateConfig(func(c *Config) { c.ExternalIMAPMaxMessageMB = 1 })
	_, mb := defaultAdminUserAndMailbox(t, a)
	account := insertExternalIMAPPendingTestAccount(t, a, "ximap_retry_policy", mb.UserID, mb.ID)
	folder := externalIMAPRemoteFolder{Name: "INBOX", UIDValidity: 7}
	now := a.now().UTC()
	stamp := now.Format(time.RFC3339Nano)
	if err := a.saveExternalIMAPFolderState(t.Context(), account.ID, folder.Name, "", 7, 2, stamp); err != nil {
		t.Fatal(err)
	}
	for _, uid := range []uint32{1, 2} {
		seedExternalIMAPPendingRow(t, a, account.ID, 7, uid, now.Add(-time.Minute))
	}
	if _, err := a.db.Exec("INSERT INTO external_imap_deleted_messages(account_id,remote_folder,uid_validity,uid,created_at) VALUES(?,'INBOX',7,1,?)", account.ID, stamp); err != nil {
		t.Fatal(err)
	}
	client := &externalIMAPSyncTestClient{items: uidValidityRescanItems("retry-policy", 1, 7, 3)}
	client.items[1].SizeBytes = 2 << 20
	client.items[1].Raw = nil
	imported, skipped, failed, err := a.syncExternalIMAPFolder(t.Context(), account, client, folder)
	if err != nil || imported != 1 || skipped != 2 || failed != 0 || client.rawFetches != 0 {
		t.Fatalf("imported=%d skipped=%d failed=%d body fetches=%d err=%v", imported, skipped, failed, client.rawFetches, err)
	}
	var n int
	if err := a.db.QueryRow("SELECT COUNT(*) FROM external_imap_pending_fetches WHERE account_id=?", account.ID).Scan(&n); err != nil || n != 0 {
		t.Fatalf("pending=%d err=%v", n, err)
	}
}

func TestExternalIMAPPendingRescanReusesExistingCopy(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	_, mb := defaultAdminUserAndMailbox(t, a)
	account := insertExternalIMAPPendingTestAccount(t, a, "ximap_retry_rescan", mb.UserID, mb.ID)
	folder := externalIMAPRemoteFolder{Name: "INBOX", UIDValidity: 7}
	client := &externalIMAPPendingTestClient{items: uidValidityRescanItems("retry-rescan", 1, 7, 1)}
	syncFolder := func() {
		t.Helper()
		if _, _, _, err := a.syncExternalIMAPFolder(t.Context(), account, client, folder); err != nil {
			t.Fatal(err)
		}
	}
	syncFolder()
	folder.UIDValidity = 8
	client.items = uidValidityRescanItems("retry-rescan", 5, 8, 1)
	client.raw = map[uint32][]byte{5: client.items[0].Raw}
	client.uidValidity = 8
	client.items[0].Raw = nil
	client.rawFailures = 1
	syncFolder()
	if _, err := a.db.Exec("UPDATE external_imap_pending_fetches SET next_attempt_at='' WHERE account_id=?", account.ID); err != nil {
		t.Fatal(err)
	}
	syncFolder()
	var n int
	if err := a.db.QueryRow("SELECT COUNT(*) FROM messages WHERE mailbox_id=? AND message_id='<uidv-rescan-retry-rescan-1@example.test>'", mb.ID).Scan(&n); err != nil || n != 1 {
		t.Fatalf("local copies=%d err=%v", n, err)
	}
	if got := folderRescanMarker(t, a, account.ID, folder.Name); got != 0 {
		t.Fatalf("rescan marker=%d", got)
	}
	if got := countUIDValidityRows(t, a, account.ID, folder.Name, 8); got != 1 {
		t.Fatalf("new mappings=%d", got)
	}
}

func TestExternalIMAPRescanDoesNotReuseMappedCopyTwice(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	_, mb := defaultAdminUserAndMailbox(t, a)
	account := insertExternalIMAPPendingTestAccount(t, a, "ximap_rescan_two", mb.UserID, mb.ID)
	for _, validity := range []uint32{7, 8} {
		items := uidValidityRescanItems("shared", 1, validity, 2)
		items[1].Raw = items[0].Raw
		if _, _, _, err := a.syncExternalIMAPFolder(t.Context(), account, &externalIMAPSyncTestClient{items: items}, externalIMAPRemoteFolder{Name: "INBOX", UIDValidity: validity}); err != nil {
			t.Fatal(err)
		}
		var n int
		if err := a.db.QueryRow("SELECT COUNT(DISTINCT local_message_id) FROM external_imap_messages WHERE account_id=? AND uid_validity=?", account.ID, validity).Scan(&n); err != nil || n != 2 {
			t.Fatalf("UID validity %d distinct copies=%d err=%v", validity, n, err)
		}
	}
}

func TestExternalIMAPStopsOnUIDValidityChangeDuringFetch(t *testing.T) {
	for _, stage := range []string{"batch", "body", "pending", "pending-body"} {
		t.Run(stage, func(t *testing.T) {
			a := newTestApp(t)
			stopTestWorkers(a)
			_, mb := defaultAdminUserAndMailbox(t, a)
			account := insertExternalIMAPPendingTestAccount(t, a, "ximap_changed", mb.UserID, mb.ID)
			folder := externalIMAPRemoteFolder{Name: "INBOX", UIDValidity: 7}
			now := a.now().UTC()
			if err := a.saveExternalIMAPFolderState(t.Context(), account.ID, folder.Name, "", 7, 10, queueTimestamp(now)); err != nil {
				t.Fatal(err)
			}
			uid := uint32(11)
			wantPending := 0
			if stage == "pending" || stage == "pending-body" {
				uid = 4
				seedExternalIMAPPendingRow(t, a, account.ID, 7, uid, now.Add(-time.Minute))
				wantPending = 1
			}
			client := &externalIMAPPendingTestClient{items: uidValidityRescanItems("changed", uid, 8, 1), uidValidity: 8}
			if stage == "body" || stage == "pending-body" {
				client.raw = map[uint32][]byte{uid: client.items[0].Raw}
				client.items[0].Raw = nil
				client.items[0].UIDValidity = 7
			}
			imported, _, _, err := a.syncExternalIMAPFolder(t.Context(), account, client, folder)
			if err == nil || imported != 0 {
				t.Errorf("mixed generations accepted: imported=%d err=%v", imported, err)
			}
			state, err := a.loadExternalIMAPFolderState(t.Context(), account.ID, folder.Name)
			if err != nil || state.UIDValidity != 7 || state.LastUID != 10 {
				t.Errorf("cursor=%+v err=%v", state, err)
			}
			var pending, mapped int
			if err := a.db.QueryRow(`SELECT (SELECT COUNT(*) FROM external_imap_pending_fetches WHERE account_id=? AND attempts=1),(SELECT COUNT(*) FROM external_imap_messages WHERE account_id=?)`, account.ID, account.ID).Scan(&pending, &mapped); err != nil || pending != wantPending || mapped != 0 {
				t.Errorf("pending=%d mapped=%d err=%v", pending, mapped, err)
			}
			folder.UIDValidity = 8
			client.items[0].UIDValidity = 8
			if n, _, _, err := a.syncExternalIMAPFolder(t.Context(), account, client, folder); err != nil || n != 1 {
				t.Fatalf("new generation import=%d err=%v", n, err)
			}
		})
	}
}

func TestExternalIMAPPendingDatabaseFailuresReachSync(t *testing.T) {
	for _, stage := range []string{"list", "scan", "retry", "delete"} {
		t.Run(stage, func(t *testing.T) {
			a := newTestApp(t)
			stopTestWorkers(a)
			_, mb := defaultAdminUserAndMailbox(t, a)
			account := insertExternalIMAPPendingTestAccount(t, a, "ximap_pending_fault", mb.UserID, mb.ID)
			folder := externalIMAPRemoteFolder{Name: "INBOX", UIDValidity: 7}
			now := a.now().UTC()
			if err := a.saveExternalIMAPFolderState(t.Context(), account.ID, folder.Name, "", 7, 2, queueTimestamp(now)); err != nil {
				t.Fatal(err)
			}
			seedExternalIMAPPendingRow(t, a, account.ID, 7, 2, now.Add(-time.Minute))
			client := &externalIMAPPendingTestClient{items: uidValidityRescanItems("pending-fault", 1, 7, 3), uidValidity: 7}
			var inject, restore string
			switch stage {
			case "list":
				inject = "ALTER TABLE external_imap_pending_fetches RENAME TO hidden_pending"
				restore = "ALTER TABLE hidden_pending RENAME TO external_imap_pending_fetches"
			case "scan":
				inject = "UPDATE external_imap_pending_fetches SET uid=-1"
				restore = "UPDATE external_imap_pending_fetches SET uid=2"
			case "retry":
				client.raw = map[uint32][]byte{2: client.items[1].Raw}
				client.items[1].Raw = nil
				client.rawFailures = 1
				inject = "CREATE TRIGGER block_pending BEFORE UPDATE ON external_imap_pending_fetches BEGIN SELECT RAISE(ABORT,'offline'); END"
				restore = "DROP TRIGGER block_pending"
			case "delete":
				inject = "CREATE TRIGGER block_pending BEFORE DELETE ON external_imap_pending_fetches BEGIN SELECT RAISE(ABORT,'offline'); END"
				restore = "DROP TRIGGER block_pending"
			}
			if _, err := a.db.Exec(inject); err != nil {
				t.Fatal(err)
			}
			n, _, _, err := a.syncExternalIMAPFolder(t.Context(), account, client, folder)
			state, loadErr := a.loadExternalIMAPFolderState(t.Context(), account.ID, folder.Name)
			if err == nil || loadErr != nil || state.LastUID != 2 || (stage == "delete" && n != 1) {
				t.Errorf("imported=%d err=%v state=%+v loadErr=%v", n, err, state, loadErr)
			}
			if _, err := a.db.Exec(restore); err != nil {
				t.Fatal(err)
			}
			if _, _, failed, err := a.syncExternalIMAPFolder(t.Context(), account, client, folder); err != nil || failed != 0 {
				t.Fatalf("retry failed=%d err=%v", failed, err)
			}
			var pending, copies int
			if err := a.db.QueryRow("SELECT (SELECT COUNT(*) FROM external_imap_pending_fetches),(SELECT COUNT(*) FROM external_imap_messages WHERE account_id=?)", account.ID).Scan(&pending, &copies); err != nil || pending != 0 || copies != 2 {
				t.Fatalf("pending=%d mappings=%d err=%v", pending, copies, err)
			}
		})
	}
}

// 在批量检查和正文返回之间，另一轮导入并被用户删除的 UID 不能复活。
type deletingDuringFetchClient struct {
	*externalIMAPPendingTestClient
	onFetch func()
}

func (c *deletingDuringFetchClient) FetchRaw(ctx context.Context, folder string, uid uint32) ([]byte, externalIMAPRemoteMessage, error) {
	c.onFetch()
	return c.externalIMAPPendingTestClient.FetchRaw(ctx, folder, uid)
}

func TestExternalIMAPDeletionDuringBodyFetch(t *testing.T) {
	for _, pending := range []bool{false, true} {
		t.Run(map[bool]string{true: "pending", false: "incremental"}[pending], func(t *testing.T) {
			a := newTestApp(t)
			stopTestWorkers(a)
			ctx := t.Context()
			_, mb := defaultAdminUserAndMailbox(t, a)
			account := insertExternalIMAPPendingTestAccount(t, a, "ximap_delete_during_fetch", mb.UserID, mb.ID)
			folder := externalIMAPRemoteFolder{Name: "INBOX", UIDValidity: 7}
			id, err := a.ensureFolder(ctx, mb.ID, a.externalIMAPLocalFolderName(ctx, account, folder.Name))
			if err != nil {
				t.Fatal(err)
			}
			item := uidValidityRescanItems("deleted-during-fetch", 1, 7, 1)[0]
			raw := item.Raw
			item.Raw = nil
			if pending {
				if err := a.saveExternalIMAPFolderState(ctx, account.ID, folder.Name, id, 7, 1, queueTimestamp(a.now())); err != nil {
					t.Fatal(err)
				}
				seedExternalIMAPPendingRow(t, a, account.ID, 7, 1, a.now().Add(-time.Hour))
			}
			client := &deletingDuringFetchClient{externalIMAPPendingTestClient: &externalIMAPPendingTestClient{items: []externalIMAPRemoteMessage{item}, raw: map[uint32][]byte{1: raw}, uidValidity: 7}}
			called := false
			client.onFetch = func() {
				called = true
				first, _, err := a.insertExternalIMAPMessageOnce(ctx, account, folder.Name, item, storedMessage{MailboxID: mb.ID, FolderID: id, MessageID: "<other@example.test>", ReceivedAt: a.now()}, nil, false, false)
				if err != nil || first == "" {
					t.Fatalf("first insert=%q err=%v", first, err)
				}
				a.recordExternalIMAPDeletion(ctx, first)
				if _, err := a.db.Exec("DELETE FROM messages WHERE id=?", first); err != nil {
					t.Fatal(err)
				}
			}
			n, skipped, failed, err := a.syncExternalIMAPFolder(ctx, account, client, folder)
			if !called || err != nil || n != 0 || skipped != 1 || failed != 0 {
				t.Fatalf("called=%t imported=%d skipped=%d failed=%d err=%v", called, n, skipped, failed, err)
			}
			var copies, mappings, tombstones, retries int
			if err := a.db.QueryRow(`SELECT (SELECT COUNT(*) FROM messages WHERE folder_id=?),(SELECT COUNT(*) FROM external_imap_messages WHERE account_id=?),(SELECT COUNT(*) FROM external_imap_deleted_messages WHERE account_id=?),(SELECT COUNT(*) FROM external_imap_pending_fetches WHERE account_id=?)`, id, account.ID, account.ID, account.ID).Scan(&copies, &mappings, &tombstones, &retries); err != nil || copies != 0 || mappings != 0 || tombstones != 1 || retries != 0 {
				t.Fatalf("copies=%d mappings=%d tombstones=%d retries=%d err=%v", copies, mappings, tombstones, retries, err)
			}
			state, err := a.loadExternalIMAPFolderState(ctx, account.ID, folder.Name)
			if err != nil || state.LastUID != 1 {
				t.Fatalf("cursor=%+v err=%v", state, err)
			}
		})
	}
}

func TestExternalIMAPPendingBackoffSurvivesCursorFailure(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	_, mb := defaultAdminUserAndMailbox(t, a)
	account := insertExternalIMAPPendingTestAccount(t, a, "ximap_cursor_fault", mb.UserID, mb.ID)
	folder := externalIMAPRemoteFolder{Name: "INBOX", UIDValidity: 7}
	now := a.now().UTC()
	a.setNow(func() time.Time { return now })
	client := &externalIMAPPendingTestClient{items: uidValidityRescanItems("cursor-fault", 1, 7, 2), uidValidity: 7, rawFailures: 1}
	client.raw = map[uint32][]byte{1: client.items[0].Raw}
	client.items[0].Raw = nil
	if _, err := a.db.Exec("CREATE TRIGGER block_cursor BEFORE INSERT ON external_imap_folder_states BEGIN SELECT RAISE(ABORT,'offline'); END"); err != nil {
		t.Fatal(err)
	}
	if n, _, failed, err := a.syncExternalIMAPFolder(t.Context(), account, client, folder); err == nil || n != 1 || failed != 1 {
		t.Fatalf("first scan imported=%d failed=%d err=%v", n, failed, err)
	}
	if _, err := a.db.Exec("DROP TRIGGER block_cursor"); err != nil {
		t.Fatal(err)
	}
	if n, skipped, failed, err := a.syncExternalIMAPFolder(t.Context(), account, client, folder); err != nil || n != 0 || skipped != 2 || failed != 0 {
		t.Fatalf("before backoff imported=%d skipped=%d failed=%d err=%v", n, skipped, failed, err)
	}
	state, err := a.loadExternalIMAPFolderState(t.Context(), account.ID, folder.Name)
	if err != nil || state.LastUID != 2 {
		t.Fatalf("state=%+v err=%v", state, err)
	}
	a.setNow(func() time.Time { return now.Add(6 * time.Minute) })
	if n, _, failed, err := a.syncExternalIMAPFolder(t.Context(), account, client, folder); err != nil || n != 1 || failed != 0 {
		t.Fatalf("retry imported=%d failed=%d err=%v", n, failed, err)
	}
	var pending int
	if err := a.db.QueryRow("SELECT COUNT(*) FROM external_imap_pending_fetches WHERE account_id=?", account.ID).Scan(&pending); err != nil || pending != 0 {
		t.Fatalf("pending=%d err=%v", pending, err)
	}
}

// RFC822.SIZE 低报时，实际抓取正文才知道超过单封限制。
type oversizedExternalIMAPBodyClient struct{ *externalIMAPPendingTestClient }

func (c *oversizedExternalIMAPBodyClient) FetchRaw(_ context.Context, _ string, _ uint32) ([]byte, externalIMAPRemoteMessage, error) {
	return nil, externalIMAPRemoteMessage{}, errExternalIMAPMessageTooLarge
}

func TestExternalIMAPOversizedRawBodyDoesNotRetry(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	a.updateConfig(func(c *Config) { c.ExternalIMAPMaxMessageMB = 1 })
	_, mb := defaultAdminUserAndMailbox(t, a)
	account := insertExternalIMAPPendingTestAccount(t, a, "ximap_large_raw", mb.UserID, mb.ID)
	folder := externalIMAPRemoteFolder{Name: "INBOX", UIDValidity: 7}
	if err := a.saveExternalIMAPFolderState(t.Context(), account.ID, folder.Name, "", 7, 1, queueTimestamp(a.now())); err != nil {
		t.Fatal(err)
	}
	seedExternalIMAPPendingRow(t, a, account.ID, 7, 1, a.now().Add(-time.Minute))
	items := uidValidityRescanItems("large-raw", 1, 7, 3)
	for i := range 2 {
		items[i].Raw = nil
		items[i].SizeBytes = 10
	}
	client := &oversizedExternalIMAPBodyClient{&externalIMAPPendingTestClient{items: items, uidValidity: 7}}
	n, skipped, failed, err := a.syncExternalIMAPFolder(t.Context(), account, client, folder)
	if err != nil || n != 1 || skipped != 2 || failed != 0 {
		t.Errorf("imported=%d skipped=%d failed=%d err=%v", n, skipped, failed, err)
	}
	var pending int
	if err := a.db.QueryRow("SELECT COUNT(*) FROM external_imap_pending_fetches WHERE account_id=?", account.ID).Scan(&pending); err != nil || pending != 0 {
		t.Errorf("pending=%d err=%v", pending, err)
	}
	state, err := a.loadExternalIMAPFolderState(t.Context(), account.ID, folder.Name)
	if err != nil || state.LastUID != 3 {
		t.Errorf("state=%+v err=%v", state, err)
	}
}

func TestExternalIMAPPendingExactRetryBoundary(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	_, mb := defaultAdminUserAndMailbox(t, a)
	account := insertExternalIMAPPendingTestAccount(t, a, "ximap_retry_boundary", mb.UserID, mb.ID)
	base := a.now().UTC().Truncate(time.Second)
	folder := externalIMAPRemoteFolder{Name: "INBOX", UIDValidity: 7}
	// 旧格式省略整秒的小数或小数末尾的 0。
	for i, d := range []time.Duration{0, 500 * time.Millisecond, 500*time.Millisecond + time.Nanosecond} {
		seedExternalIMAPPendingRow(t, a, account.ID, 7, uint32(i+1), base.Add(d))
	}
	for i, d := range []time.Duration{0, 500 * time.Millisecond, 500*time.Millisecond + time.Nanosecond} {
		a.setNow(func() time.Time { return base.Add(d) })
		// 空远端会清掉本轮到期 UID，未到期的条目必须保留。
		client := &externalIMAPPendingTestClient{}
		_, skipped, failed, stop, err := a.retryExternalIMAPPendingFetches(t.Context(), account, client, folder, "", false)
		if err != nil || stop || failed != 0 || skipped != 1 || len(client.fetchAfter) != 1 || client.fetchAfter[0] != uint32(i) {
			t.Fatalf("at %v: fetchAfter=%v skipped=%d failed=%d stop=%v err=%v", d, client.fetchAfter, skipped, failed, stop, err)
		}
	}
}

// 旧连接还在等待正文时，新一轮同步已经切换 UID 空间。仅在最后写游标时
// 检查版本太晚，正文、映射、重试项都不应重新进入本地数据库。
func TestExternalIMAPGenerationChangesDuringBodyFetch(t *testing.T) {
	for _, stage := range []string{"new", "retry", "new-failure", "retry-failure"} {
		t.Run(stage, func(t *testing.T) {
			a := newTestApp(t)
			stopTestWorkers(a)
			_, mb := defaultAdminUserAndMailbox(t, a)
			ctx := t.Context()
			account := insertExternalIMAPPendingTestAccount(t, a, "ximap_late_"+stage, mb.UserID, mb.ID)
			folder := externalIMAPRemoteFolder{Name: "INBOX", UIDValidity: 7}
			id, err := a.ensureFolder(ctx, mb.ID, a.externalIMAPLocalFolderName(ctx, account, folder.Name))
			if err != nil {
				t.Fatal(err)
			}
			last := uint32(0)
			if stage == "retry" || stage == "retry-failure" {
				last = 1
				seedExternalIMAPPendingRow(t, a, account.ID, 7, 1, a.now().Add(-time.Hour))
			}
			if err := a.saveExternalIMAPFolderState(ctx, account.ID, folder.Name, id, 7, last, queueTimestamp(a.now())); err != nil {
				t.Fatal(err)
			}
			item := uidValidityRescanItems(stage, 1, 7, 1)[0]
			raw := item.Raw
			item.Raw = nil
			client := &deletingDuringFetchClient{externalIMAPPendingTestClient: &externalIMAPPendingTestClient{items: []externalIMAPRemoteMessage{item}, raw: map[uint32][]byte{1: raw}, uidValidity: 7}}
			if stage == "new-failure" || stage == "retry-failure" {
				client.rawFailures = 1
			}
			switched := false
			client.onFetch = func() {
				newer := externalIMAPRemoteFolder{Name: folder.Name, UIDValidity: 8}
				if _, _, _, err := a.syncExternalIMAPFolder(ctx, account, &externalIMAPSyncTestClient{}, newer); err != nil {
					t.Fatal(err)
				}
				switched = true
			}
			imported, _, _, err := a.syncExternalIMAPFolder(ctx, account, client, folder)
			var copies, mapped, pending int
			dbErr := a.db.QueryRow("SELECT (SELECT count(*) FROM messages WHERE folder_id=?),(SELECT count(*) FROM external_imap_messages WHERE account_id=?),(SELECT count(*) FROM external_imap_pending_fetches WHERE account_id=?)", id, account.ID, account.ID).Scan(&copies, &mapped, &pending)
			if !switched || !errors.Is(err, errExternalIMAPUIDChanged) || imported != 0 || dbErr != nil || copies != 0 || mapped != 0 || pending != 0 {
				t.Fatalf("switched=%t imported=%d copies=%d mapped=%d pending=%d err=%v dbErr=%v", switched, imported, copies, mapped, pending, err, dbErr)
			}
			state, err := a.loadExternalIMAPFolderState(ctx, account.ID, folder.Name)
			if err != nil || state.UIDValidity != 8 || state.LastUID != 0 {
				t.Fatalf("cursor=%+v err=%v", state, err)
			}
		})
	}
}

// LIST 对账可能在另一个实例等待正文时解除或迁移镜像。游标最后才保存，
// 此时拒绝写游标已无法撤销本地副本、旧名称映射及重试任务。
func TestExternalIMAPMirrorChangesDuringBodyFetch(t *testing.T) {
	for _, tc := range []struct {
		name          string
		fail, pending bool
	}{
		{"detach", false, false}, {"detach-failure", true, true}, {"rename", false, true}, {"rename-failure", true, false}, {"remap", false, false}, {"first-sync", false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := newTestApp(t)
			stopTestWorkers(a)
			ctx := t.Context()
			_, mb := defaultAdminUserAndMailbox(t, a)
			account := insertExternalIMAPPendingTestAccount(t, a, "ximap_mirror", mb.UserID, mb.ID)
			folder := externalIMAPRemoteFolder{Name: "INBOX", UIDValidity: 7}
			local := reconcileTestFolder(t, a, mb.ID, a.externalIMAPLocalFolderName(ctx, account, folder.Name), "")
			var last uint32
			if tc.pending {
				last = 1
				seedExternalIMAPPendingRow(t, a, account.ID, 7, 1, a.now().Add(-time.Hour))
			}
			if tc.name != "first-sync" {
				if err := a.saveExternalIMAPFolderState(ctx, account.ID, folder.Name, local, 7, last, queueTimestamp(a.now())); err != nil {
					t.Fatal(err)
				}
			}
			item := uidValidityRescanItems(tc.name, 1, 7, 1)[0]
			raw := item.Raw
			item.Raw = nil
			client := &deletingDuringFetchClient{externalIMAPPendingTestClient: &externalIMAPPendingTestClient{items: []externalIMAPRemoteMessage{item}, raw: map[uint32][]byte{1: raw}, uidValidity: 7, rawFailures: boolInt(tc.fail)}}
			changed := false
			client.onFetch = func() {
				changed = true
				switch tc.name {
				case "first-sync":
					replacement := reconcileTestFolder(t, a, mb.ID, "Replacement", "")
					reconcileTestState(t, a, account.ID, folder.Name, replacement, 7)
				case "remap":
					replacement := reconcileTestFolder(t, a, mb.ID, "Replacement", "")
					if _, err := a.db.Exec("UPDATE external_imap_folder_states SET local_folder_id=? WHERE account_id=?", replacement, account.ID); err != nil {
						t.Fatal(err)
					}
				case "rename", "rename-failure":
					a.reconcileExternalIMAPFolders(ctx, account, []externalIMAPRemoteFolder{{Name: "New", UIDValidity: 7}})
				default:
					a.reconcileExternalIMAPFolders(ctx, account, []externalIMAPRemoteFolder{{Name: "Other", UIDValidity: 9}})
				}
			}
			imported, _, _, err := a.syncExternalIMAPFolder(ctx, account, client, folder)
			var copies, mapped, pending int
			dbErr := a.db.QueryRow("SELECT (SELECT count(*) FROM messages WHERE folder_id=?),(SELECT count(*) FROM external_imap_messages WHERE account_id=? AND remote_folder='INBOX'),(SELECT count(*) FROM external_imap_pending_fetches WHERE account_id=? AND remote_folder='INBOX')", local, account.ID, account.ID).Scan(&copies, &mapped, &pending)
			if !changed || !errors.Is(err, errExternalIMAPUIDChanged) || imported != 0 || dbErr != nil || copies != 0 || mapped != 0 || pending != 0 {
				t.Fatalf("changed=%v imported=%d copies=%d mappings=%d pending=%d err=%v dbErr=%v", changed, imported, copies, mapped, pending, err, dbErr)
			}
			if tc.name == "rename" {
				if err := a.db.QueryRow("SELECT count(*) FROM external_imap_pending_fetches WHERE account_id=? AND remote_folder='New' AND attempts=1", account.ID).Scan(&pending); err != nil || pending != 1 {
					t.Fatalf("migrated retries=%d err=%v", pending, err)
				}
			}
		})
	}
}

// Two instances can select the same due row before either receives its body.
func TestExternalIMAPLateFailurePreservesConcurrentRetry(t *testing.T) {
	for _, tc := range []struct {
		name     string
		attempts int
		success  bool
		want     int
	}{
		{"initial", 0, false, 1}, {"initial-success", 0, true, 0}, {"retry", 1, false, 2}, {"retry-success", 1, true, 0}, {"last-slot", externalIMAPPendingMaxAttempts - 1, false, externalIMAPPendingMaxAttempts}, {"exhausted", externalIMAPPendingMaxAttempts, false, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := newTestApp(t)
			stopTestWorkers(a)
			_, mb := defaultAdminUserAndMailbox(t, a)
			ctx := t.Context()
			account := insertExternalIMAPPendingTestAccount(t, a, "ximap_overlapping", mb.UserID, mb.ID)
			folder := externalIMAPRemoteFolder{Name: "INBOX", UIDValidity: 7}
			local := reconcileTestFolder(t, a, mb.ID, a.externalIMAPLocalFolderName(ctx, account, folder.Name), "")
			var last uint32
			if tc.attempts > 0 {
				last = 1
				seedExternalIMAPPendingRow(t, a, account.ID, 7, 1, a.now().Add(-time.Hour))
				if _, err := a.db.Exec("UPDATE external_imap_pending_fetches SET attempts=? WHERE account_id=?", tc.attempts, account.ID); err != nil {
					t.Fatal(err)
				}
			}
			if err := a.saveExternalIMAPFolderState(ctx, account.ID, folder.Name, local, 7, last, queueTimestamp(a.now())); err != nil {
				t.Fatal(err)
			}
			item := uidValidityRescanItems(tc.name, 1, 7, 1)[0]
			raw := item.Raw
			item.Raw = nil
			slow := &deletingDuringFetchClient{externalIMAPPendingTestClient: &externalIMAPPendingTestClient{items: []externalIMAPRemoteMessage{item}, uidValidity: 7}}
			slow.onFetch = func() {
				fast := &externalIMAPPendingTestClient{items: []externalIMAPRemoteMessage{item}, uidValidity: 7, raw: map[uint32][]byte{1: raw}, rawFailures: boolInt(!tc.success)}
				if n, _, failed, err := a.syncExternalIMAPFolder(ctx, account, fast, folder); err != nil || n != boolInt(tc.success) || failed != boolInt(!tc.success) {
					t.Fatalf("fast sync imported=%d failed=%d err=%v", n, failed, err)
				}
			}
			if _, _, failed, err := a.syncExternalIMAPFolder(ctx, account, slow, folder); failed != 1 || (err != nil && !(tc.attempts == 0 && errors.Is(err, errExternalIMAPUIDChanged))) {
				t.Fatalf("slow sync failed=%d err=%v", failed, err)
			}
			var got int
			if err := a.db.QueryRow("SELECT COALESCE(MAX(attempts),0) FROM external_imap_pending_fetches WHERE account_id=?", account.ID).Scan(&got); err != nil || got != tc.want {
				t.Fatalf("attempts=%d want %d err=%v", got, tc.want, err)
			}
		})
	}
}
