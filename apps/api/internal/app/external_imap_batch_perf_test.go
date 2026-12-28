package app

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"
)

func seedExternalIMAPUIDBatch(tb testing.TB, a *App, count int) ([]externalIMAPRemoteMessage, externalIMAPAccountRecord) {
	tb.Helper()
	var userID, mailboxID string
	if err := a.db.QueryRowContext(tb.Context(), `SELECT u.id,m.id FROM users u JOIN mailboxes m ON m.user_id=u.id ORDER BY m.created_at LIMIT 1`).Scan(&userID, &mailboxID); err != nil {
		tb.Fatal(err)
	}
	stamp := queueTimestamp(a.now())
	if _, err := a.db.ExecContext(tb.Context(), `INSERT INTO external_imap_accounts(id,user_id,mailbox_id,name,host,port,tls_mode,username,password_ciphertext,storage_mode,sync_read_state,enabled,last_status,created_at,updated_at)
		VALUES('ximap_uid_batch',?,?,?,'imap.example.test',993,'tls','remote@example.test','ciphertext','local',0,1,'idle',?,?)`, userID, mailboxID, "UID batch", stamp, stamp); err != nil {
		tb.Fatal(err)
	}
	account := externalIMAPAccountRecord{ExternalIMAPAccount: ExternalIMAPAccount{ID: "ximap_uid_batch", UserID: userID, MailboxID: mailboxID}}
	tx, err := a.db.BeginTx(tb.Context(), nil)
	if err != nil {
		tb.Fatal(err)
	}
	items := make([]externalIMAPRemoteMessage, count)
	for i := range count {
		uid := uint32(i + 1)
		items[i] = externalIMAPRemoteMessage{UID: uid, UIDValidity: 7, Folder: "INBOX"}
		if i%2 == 1 {
			continue
		}
		if _, err := tx.ExecContext(tb.Context(), `INSERT INTO external_imap_messages(account_id,remote_folder,uid_validity,uid,message_id,local_message_id,is_read,is_starred,created_at,updated_at)
			VALUES(?,?,?,?,?,'',0,0,?,?)`, account.ID, "INBOX", 7, uid, fmt.Sprintf("<uid-%d@example.test>", uid), stamp, stamp); err != nil {
			tb.Fatal(err)
		}
	}
	if err := tx.Commit(); err != nil {
		tb.Fatal(err)
	}
	return items, account
}

func TestExternalIMAPUIDExistenceLoadsMappingsInBatches(t *testing.T) {
	a := newTestApp(t)
	items, account := seedExternalIMAPUIDBatch(t, a, 1000)
	calls := countDeliverySQL(t, a)
	calls.Store(0)
	existing, err := a.knownExternalIMAPUIDs(t.Context(), account.ID, "INBOX", items)
	if err != nil {
		t.Fatal(err)
	}
	if calls.Load() != 3 || len(existing) != 500 {
		t.Fatalf("queries=%d existing=%d, want 3 queries and 500 existing UIDs", calls.Load(), len(existing))
	}
	for _, uid := range []uint32{1, 999} {
		if !existing[externalIMAPUIDKey{uidValidity: 7, uid: uid}] {
			t.Errorf("existing UID %d missing", uid)
		}
	}
	for _, uid := range []uint32{2, 1000} {
		if existing[externalIMAPUIDKey{uidValidity: 7, uid: uid}] {
			t.Errorf("missing UID %d marked existing", uid)
		}
	}
}

func BenchmarkExternalIMAPUIDExistence(b *testing.B) {
	a := benchNewApp(b)
	items, account := seedExternalIMAPUIDBatch(b, a, 1000)
	calls := countDeliverySQL(b, a)
	b.Run("batched", func(b *testing.B) {
		calls.Store(0)
		b.ResetTimer()
		for b.Loop() {
			if _, err := a.knownExternalIMAPUIDs(b.Context(), account.ID, "INBOX", items); err != nil {
				b.Fatal(err)
			}
		}
		b.ReportMetric(float64(calls.Load())/float64(b.N), "sql/op")
	})
	b.Run("one_query_per_uid", func(b *testing.B) {
		calls.Store(0)
		b.ResetTimer()
		for b.Loop() {
			for _, item := range items {
				a.externalIMAPRemoteMessageExists(b.Context(), account.ID, "INBOX", item.UIDValidity, item.UID)
			}
		}
		b.ReportMetric(float64(calls.Load())/float64(b.N), "sql/op")
	})
}

func BenchmarkExternalIMAPMappingFlagUpdate(b *testing.B) {
	a := benchNewApp(b)
	items, account := seedExternalIMAPUIDBatch(b, a, 200)
	targets := make(externalIMAPFlagTargets, 0, len(items)/2)
	for i, item := range items {
		if i%2 == 0 {
			targets = append(targets, externalIMAPFlagTarget{uid: item.UID})
		}
	}
	calls := countDeliverySQL(b, a)
	b.Run("batched", func(b *testing.B) {
		calls.Store(0)
		b.ResetTimer()
		for b.Loop() {
			if err := a.markExternalIMAPMappingsRead(b.Context(), account.ID, "INBOX", 7, targets, true); err != nil {
				b.Fatal(err)
			}
		}
		b.ReportMetric(float64(calls.Load())/float64(b.N), "sql/op")
	})
	b.Run("one_update_per_uid", func(b *testing.B) {
		calls.Store(0)
		b.ResetTimer()
		for b.Loop() {
			for _, target := range targets {
				if err := a.markExternalIMAPMappingsRead(b.Context(), account.ID, "INBOX", 7, externalIMAPFlagTargets{target}, false); err != nil {
					b.Fatal(err)
				}
			}
		}
		b.ReportMetric(float64(calls.Load())/float64(b.N), "sql/op")
	})
}

func seedExternalIMAPArchive(b *testing.B) (*App, externalIMAPAccountRecord) {
	a, ctx, mailboxID := benchSeed(b, 10000)
	_, account := seedExternalIMAPUIDBatch(b, a, 0)
	if _, err := a.db.ExecContext(ctx, `INSERT INTO external_imap_messages(account_id,remote_folder,uid_validity,uid,message_id,local_message_id,created_at,updated_at)
 SELECT ?,'Archive',7,CAST(substr(id,11) AS INTEGER)+1,message_id,id,created_at,updated_at FROM messages WHERE mailbox_id=? AND id LIKE 'bench-msg-%'`, account.ID, mailboxID); err != nil {
		b.Fatal(err)
	}
	return a, account
}

func BenchmarkExternalIMAPPruneHealthy(b *testing.B) {
	a, account := seedExternalIMAPArchive(b)
	calls := countDeliverySQL(b, a)
	for b.Loop() {
		a.pruneOrphanExternalIMAPMessages(b.Context(), account.ID)
	}
	b.ReportMetric(float64(calls.Load())/float64(b.N), "sql/op")
	var n int
	if err := a.db.QueryRow("SELECT COUNT(*) FROM external_imap_messages WHERE account_id=?", account.ID).Scan(&n); err != nil || n != 10000 {
		b.Fatalf("mappings=%d err=%v", n, err)
	}
}

func BenchmarkExternalIMAPCrossFolderImport(b *testing.B) {
	a, account := seedExternalIMAPArchive(b)
	ctx, mailboxID := b.Context(), account.MailboxID
	folderID, err := a.ensureFolder(ctx, mailboxID, "Inbox")
	if err != nil {
		b.Fatal(err)
	}
	msg := storedMessage{MailboxID: mailboxID, FolderID: folderID, MessageID: "<bench-9999@example.test>", Subject: "copy", From: "sender@example.test"}
	item := externalIMAPRemoteMessage{UIDValidity: 7}
	calls := countDeliverySQL(b, a)
	for b.Loop() {
		// 每次模拟新 UID 空间的首次映射，避免同一文件夹重复认领。
		item.UIDValidity++
		item.UID = 1
		id, reused, err := a.insertExternalIMAPMessageOnce(ctx, account, "INBOX", item, msg, nil, false, false)
		if err != nil || !reused || id != "bench-msg-9999" {
			b.Fatalf("id=%q reused=%v err=%v", id, reused, err)
		}
	}
	b.ReportMetric(float64(calls.Load())/float64(b.N), "sql/op")
}

func TestExternalIMAPCrossFolderLookupUsesMessageIndex(t *testing.T) {
	a := newTestApp(t)
	rows, err := a.db.Query("EXPLAIN QUERY PLAN "+externalIMAPCrossFolderCopySQL, "mb", "<copy@example.test>", "account", "INBOX", "account", "INBOX", 7)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var plan []string
	for rows.Next() {
		var id, parent, unused int
		var detail string
		if err := rows.Scan(&id, &parent, &unused, &detail); err != nil {
			t.Fatal(err)
		}
		plan = append(plan, detail)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	detail := strings.Join(plan, " | ")
	t.Log(detail)
	if !strings.Contains(detail, "idx_messages_mailbox_message_id") || !strings.Contains(detail, "local_message_id=?") {
		t.Fatalf("expected indexed message and mapping lookups: %s", detail)
	}
}

func TestPruneOrphanExternalIMAPBatchesAndRollsBack(t *testing.T) {
	a := newTestApp(t)
	_, account := seedExternalIMAPUIDBatch(t, a, 0)
	calls := countDeliverySQL(t, a)
	stamp := queueTimestamp(a.now())
	if _, err := a.db.Exec(`WITH RECURSIVE seq(i) AS (VALUES(1) UNION ALL SELECT i+1 FROM seq WHERE i<50)
 INSERT INTO external_imap_folder_states(account_id,remote_folder,uid_validity,last_uid,created_at,updated_at)
 SELECT ?,'folder-'||i,1,50,?,? FROM seq`, account.ID, stamp, stamp); err != nil {
		t.Fatal(err)
	}
	if _, err := a.db.Exec(`INSERT INTO external_imap_messages(account_id,remote_folder,uid_validity,uid,local_message_id,created_at,updated_at)
 SELECT account_id,remote_folder,1,42,'gone-'||remote_folder,created_at,updated_at FROM external_imap_folder_states WHERE account_id=?`, account.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := a.db.Exec(`CREATE TRIGGER block_prune BEFORE DELETE ON external_imap_messages BEGIN SELECT RAISE(ABORT,'blocked'); END`); err != nil {
		t.Fatal(err)
	}
	check := func(want, sqlCount int) {
		t.Helper()
		calls.Store(0)
		a.pruneOrphanExternalIMAPMessages(t.Context(), account.ID)
		if n := calls.Load(); n != int64(sqlCount) {
			t.Fatalf("SQL calls=%d want %d", n, sqlCount)
		}
		var mappings, advanced int
		if err := a.db.QueryRow(`SELECT (SELECT COUNT(*) FROM external_imap_messages WHERE account_id=?),COUNT(*) FROM external_imap_folder_states WHERE account_id=? AND last_uid=50`, account.ID, account.ID).Scan(&mappings, &advanced); err != nil || mappings != want || advanced != want {
			t.Fatalf("mappings=%d advanced=%d want=%d err=%v", mappings, advanced, want, err)
		}
	}
	check(50, 3)
	if _, err := a.db.Exec("DROP TRIGGER block_prune"); err != nil {
		t.Fatal(err)
	}
	check(0, 3)
	check(0, 1)
}

func seedIMAPDeletionMappings(tb testing.TB, a *App, accountID, messageID string) {
	tb.Helper()
	stamp := queueTimestamp(a.now())
	if _, err := a.db.Exec(`WITH RECURSIVE seq(i) AS (VALUES(1) UNION ALL SELECT i+1 FROM seq WHERE i<50)
 INSERT INTO external_imap_messages(account_id,remote_folder,uid_validity,uid,local_message_id,created_at,updated_at)
 SELECT ?,'label-'||i,7,i,?,?,? FROM seq`, accountID, messageID, stamp, stamp); err != nil {
		tb.Fatal(err)
	}
}

func BenchmarkExternalIMAPDeletion(b *testing.B) {
	a := benchNewApp(b)
	_, account := seedExternalIMAPUIDBatch(b, a, 0)
	calls := countDeliverySQL(b, a)
	var total int64
	for b.Loop() {
		b.StopTimer()
		seedIMAPDeletionMappings(b, a, account.ID, "local")
		if _, err := a.db.Exec("DELETE FROM external_imap_deleted_messages"); err != nil {
			b.Fatal(err)
		}
		calls.Store(0)
		b.StartTimer()
		a.recordExternalIMAPDeletion(b.Context(), "local")
		total += calls.Load()
	}
	b.ReportMetric(float64(total)/float64(b.N), "sql/op")
	var n int
	if err := a.db.QueryRow("SELECT COUNT(*) FROM external_imap_deleted_messages").Scan(&n); err != nil || n != 50 {
		b.Fatalf("tombstones=%d err=%v", n, err)
	}
}

func TestRecordExternalIMAPDeletionMultipleLabels(t *testing.T) {
	a := newTestApp(t)
	_, account := seedExternalIMAPUIDBatch(t, a, 2)
	calls := countDeliverySQL(t, a)
	seedIMAPDeletionMappings(t, a, account.ID, "local")
	if _, err := a.db.Exec(`INSERT INTO external_imap_deleted_messages(account_id,remote_folder,uid_validity,uid,created_at) VALUES(?,'label-1',7,1,?)`, account.ID, queueTimestamp(a.now())); err != nil {
		t.Fatal(err)
	}
	if _, err := a.db.Exec(`CREATE TRIGGER block_label BEFORE DELETE ON external_imap_messages WHEN OLD.uid=23 BEGIN SELECT RAISE(ABORT,'blocked'); END`); err != nil {
		t.Fatal(err)
	}
	check := func(expectedMappings, expectedDeleted, expectedCalls int) {
		t.Helper()
		calls.Store(0)
		a.recordExternalIMAPDeletion(t.Context(), "local")
		if n := calls.Load(); n != int64(expectedCalls) {
			t.Fatalf("SQL calls=%d want=%d", n, expectedCalls)
		}
		var mappings, deleted int
		if err := a.db.QueryRow(`SELECT COUNT(*),(SELECT COUNT(*) FROM external_imap_deleted_messages WHERE account_id=? AND uid_validity=7 AND remote_folder='label-'||uid) FROM external_imap_messages WHERE account_id=?`, account.ID, account.ID).Scan(&mappings, &deleted); err != nil || mappings != expectedMappings || deleted != expectedDeleted {
			t.Fatalf("mappings=%d tombstones=%d err=%v", mappings, deleted, err)
		}
	}
	check(51, 1, 3)
	if _, err := a.db.Exec("DROP TRIGGER block_label"); err != nil {
		t.Fatal(err)
	}
	check(1, 50, 3)
	check(1, 50, 1)
}

func BenchmarkExternalIMAPIdleFolder(b *testing.B) {
	a := benchNewApp(b)
	calls := countDeliverySQL(b, a)
	_, account := seedExternalIMAPUIDBatch(b, a, 0)
	folder := externalIMAPRemoteFolder{Name: "INBOX", UIDValidity: 7}
	client := &externalIMAPPendingTestClient{}
	if _, err := a.db.Exec(`WITH RECURSIVE seq(i) AS (VALUES(1) UNION ALL SELECT i+1 FROM seq WHERE i<30000)
 INSERT INTO external_imap_deleted_messages(account_id,remote_folder,uid_validity,uid,created_at)
 SELECT ?,'INBOX',7,i,? FROM seq`, account.ID, queueTimestamp(a.now())); err != nil {
		b.Fatal(err)
	}
	syncFolder := func() {
		client.fetchAfter = client.fetchAfter[:0]
		if _, _, _, err := a.syncExternalIMAPFolder(b.Context(), account, client, folder); err != nil {
			b.Fatal(err)
		}
	}
	syncFolder()
	calls.Store(0)
	for b.Loop() {
		syncFolder()
	}
	b.ReportMetric(float64(calls.Load())/float64(b.N), "sql/op")
}

func TestExternalIMAPTombstoneBatchScope(t *testing.T) {
	a := newTestApp(t)
	calls := countDeliverySQL(t, a)
	items, account := seedExternalIMAPUIDBatch(t, a, 1000)
	for _, value := range []struct {
		folder        string
		validity, uid int
	}{
		{"INBOX", 7, 2}, {"INBOX", 7, 1000}, {"INBOX", 7, 1002}, {"Sent", 7, 4}, {"INBOX", 8, 6}, {"INBOX", 0, 8},
	} {
		if _, err := a.db.Exec("INSERT INTO external_imap_deleted_messages VALUES(?,?,?,?,?)", account.ID, value.folder, value.validity, value.uid, queueTimestamp(a.now())); err != nil {
			t.Fatal(err)
		}
	}
	calls.Store(0)
	known, err := a.knownExternalIMAPUIDs(t.Context(), account.ID, "INBOX", items)
	if err != nil || calls.Load() != 3 || len(known) != 502 || !known[externalIMAPUIDKey{7, 2}] || !known[externalIMAPUIDKey{7, 1000}] {
		t.Fatalf("known=%d queries=%d err=%v", len(known), calls.Load(), err)
	}
	known, err = a.knownExternalIMAPUIDs(t.Context(), account.ID, "INBOX", []externalIMAPRemoteMessage{{UIDValidity: 0, UID: 8}, {UIDValidity: 8, UID: 6}, {UIDValidity: 8, UID: 2}})
	if err != nil || len(known) != 1 || !known[externalIMAPUIDKey{8, 6}] {
		t.Fatalf("mixed validities=%v err=%v", known, err)
	}
}

func TestExternalIMAPTombstoneReadFailureStopsImport(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	_, account := seedExternalIMAPUIDBatch(t, a, 0)
	client := &externalIMAPPendingTestClient{items: uidValidityRescanItems("tombstone", 1, 7, 2)}
	folder := externalIMAPRemoteFolder{Name: "INBOX", UIDValidity: 7}
	if _, err := a.db.Exec("ALTER TABLE external_imap_deleted_messages RENAME TO hidden_tombstones"); err != nil {
		t.Fatal(err)
	}
	n, _, _, err := a.syncExternalIMAPFolder(t.Context(), account, client, folder)
	state, loadErr := a.loadExternalIMAPFolderState(t.Context(), account.ID, folder.Name)
	if err == nil || n != 0 || loadErr != nil || state.LastUID != 0 {
		t.Fatalf("imported=%d err=%v state=%+v loadErr=%v", n, err, state, loadErr)
	}
	if _, err := a.db.Exec("ALTER TABLE hidden_tombstones RENAME TO external_imap_deleted_messages"); err != nil {
		t.Fatal(err)
	}
	if _, err := a.db.Exec("INSERT INTO external_imap_deleted_messages VALUES(?,'INBOX',7,1,?)", account.ID, queueTimestamp(a.now())); err != nil {
		t.Fatal(err)
	}
	if n, skipped, failed, err := a.syncExternalIMAPFolder(t.Context(), account, client, folder); err != nil || n != 1 || skipped != 1 || failed != 0 {
		t.Fatalf("imported=%d skipped=%d failed=%d err=%v", n, skipped, failed, err)
	}
}

func BenchmarkExternalIMAPMirrorName(b *testing.B) {
	a := benchNewApp(b)
	stopTestWorkers(a)
	_, account := seedExternalIMAPUIDBatch(b, a, 0)
	if _, err := a.db.Exec(`WITH RECURSIVE seq(i) AS (VALUES(1) UNION ALL SELECT i+1 FROM seq WHERE i<10000)
 INSERT INTO external_imap_folder_states(account_id,remote_folder,local_folder_id,created_at,updated_at)
 SELECT ?,'Folder-'||i,'mirror-'||i,?,? FROM seq`, account.ID, queueTimestamp(a.now()), queueTimestamp(a.now())); err != nil {
		b.Fatal(err)
	}
	name := a.externalIMAPLocalFolderName(b.Context(), account, "INBOX")
	id, err := a.ensureFolder(b.Context(), account.MailboxID, name)
	if err != nil {
		b.Fatal(err)
	}
	if err := a.saveExternalIMAPFolderState(b.Context(), account.ID, "INBOX", id, 7, 1, queueTimestamp(a.now())); err != nil {
		b.Fatal(err)
	}
	for b.Loop() {
		if got := a.externalIMAPLocalFolderName(b.Context(), account, "INBOX"); got != name {
			b.Fatalf("name=%q want %q", got, name)
		}
	}
}

func TestExternalIMAPMirrorStateReusesAndRepairsFolder(t *testing.T) {
	a := newTestApp(t)
	calls := countDeliverySQL(t, a)
	_, account := seedExternalIMAPUIDBatch(t, a, 0)
	folder := externalIMAPRemoteFolder{Name: "INBOX", UIDValidity: 7}
	client := &externalIMAPPendingTestClient{}
	ctx := t.Context()
	syncFolder := func() {
		t.Helper()
		calls.Store(0)
		if _, _, _, err := a.syncExternalIMAPFolder(ctx, account, client, folder); err != nil {
			t.Fatal(err)
		}
	}
	syncFolder()
	state, err := a.loadExternalIMAPFolderState(ctx, account.ID, folder.Name)
	if err != nil || state.LocalFolderID == "" || state.LocalMailboxID != account.MailboxID {
		t.Fatalf("state=%+v err=%v", state, err)
	}
	syncFolder()
	if n := calls.Load(); n != 3 {
		t.Fatalf("unchanged mirror SQL=%d want 3", n)
	}
	account.Name = "changed"
	syncFolder()
	renamed, err := a.loadExternalIMAPFolderState(ctx, account.ID, folder.Name)
	if err != nil || renamed.LocalFolderID != state.LocalFolderID || !strings.Contains(renamed.LocalFolderName, "changed") {
		t.Fatalf("rename=%+v err=%v", renamed, err)
	}
	// 首次保存接口不能覆盖已建立的游标，直接构造旧库中的悬空镜像。
	if _, err := a.db.ExecContext(ctx, "UPDATE external_imap_folder_states SET local_folder_id='gone',last_uid=42 WHERE account_id=? AND remote_folder=?", account.ID, folder.Name); err != nil {
		t.Fatal(err)
	}
	syncFolder()
	repaired, err := a.loadExternalIMAPFolderState(ctx, account.ID, folder.Name)
	if err != nil || repaired.LocalFolderID != state.LocalFolderID || repaired.LastUID != 42 || client.fetchAfter[len(client.fetchAfter)-1] != 42 {
		t.Fatalf("repair=%+v after=%v err=%v", repaired, client.fetchAfter, err)
	}
}

// 两条远端 SEARCH 都命中已有镜像，无新增邮件或标志变化。
func BenchmarkExternalIMAPSyncedFlags(b *testing.B) {
	a, account := seedExternalIMAPArchive(b)
	calls := countDeliverySQL(b, a)
	account.StorageMode = externalIMAPStorageLocal
	account.SyncReadState = true
	folder := externalIMAPRemoteFolder{Name: "Archive", UIDValidity: 7}
	client := &externalIMAPFlagChangeClient{}
	syncFolder := func() {
		if _, _, _, err := a.syncExternalIMAPFolder(b.Context(), account, client, folder); err != nil {
			b.Fatal(err)
		}
	}
	syncFolder()
	state, err := a.loadExternalIMAPFolderState(b.Context(), account.ID, folder.Name)
	if err != nil || state.LocalFolderID == "" {
		b.Fatalf("state=%+v err=%v", state, err)
	}
	if _, err := a.db.Exec("UPDATE messages SET folder_id=?,is_read=1,is_starred=CASE WHEN id='bench-msg-40' THEN 1 ELSE 0 END WHERE id LIKE 'bench-msg-%'", state.LocalFolderID); err != nil {
		b.Fatal(err)
	}
	if _, err := a.db.Exec("UPDATE external_imap_messages SET is_read=1,is_starred=CASE WHEN uid=41 THEN 1 ELSE 0 END WHERE account_id=?", account.ID); err != nil {
		b.Fatal(err)
	}
	calls.Store(0)
	for b.Loop() {
		syncFolder()
	}
	b.ReportMetric(float64(calls.Load())/float64(b.N), "sql/op")
}

func TestExternalIMAPFlagQueryPlan(t *testing.T) {
	a, _, _ := benchSeed(t, 1000)
	_, account := seedExternalIMAPUIDBatch(t, a, 1000)
	rows, err := a.db.Query("EXPLAIN QUERY PLAN "+a.externalIMAPFlagRowsSQL(), account.ID, "INBOX", "mirror", account.MailboxID, 7)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var plan string
	for rows.Next() {
		var id, parent, unused int
		var detail string
		if err := rows.Scan(&id, &parent, &unused, &detail); err != nil {
			t.Fatal(err)
		}
		plan += detail + " | "
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(plan, "(account_id=? AND remote_folder=? AND uid_validity=?)") || !strings.Contains(plan, "(id=?)") {
		t.Errorf("want UID scope and message ID seek, got %s", plan)
	}
}

func seedIMAPMutationBatch(tb testing.TB, a *App, n int) []*MailMessage {
	tb.Helper()
	_, account := seedExternalIMAPUIDBatch(tb, a, n*2)
	if _, err := a.db.Exec(`UPDATE external_imap_messages SET local_message_id='msg-'||uid WHERE account_id=?`, account.ID); err != nil {
		tb.Fatal(err)
	}
	if _, err := a.db.Exec(`INSERT INTO external_imap_folder_states(account_id,remote_folder,local_folder_id,uid_validity,created_at,updated_at) VALUES(?,'INBOX','inbox-id',7,'2026','2026')`, account.ID); err != nil {
		tb.Fatal(err)
	}
	a.saveExternalIMAPFolderSnapshot(tb.Context(), account.ID, []externalIMAPRemoteFolder{{Name: "INBOX", Role: "Inbox"}, {Name: "Trash", Role: "Trash"}})
	a.externalIMAP = &sortedCopyUIDFactory{client: &sortedCopyUIDClient{}}
	messages := make([]*MailMessage, n)
	for i := range messages {
		messages[i] = &MailMessage{ID: fmt.Sprintf("msg-%d", 2*i+1), FolderID: "inbox-id", MailboxID: account.MailboxID}
	}
	return messages
}

func BenchmarkExternalIMAPBulkMutation(b *testing.B) {
	a := benchNewApp(b)
	calls := countDeliverySQL(b, a)
	messages := seedIMAPMutationBatch(b, a, 200)
	for _, op := range []string{"moveWithinFolder", "delete"} {
		b.Run(op, func(b *testing.B) {
			calls.Store(0)
			for b.Loop() {
				var failed map[string]error
				if op == "delete" {
					failed = a.externalIMAPDeleteManyOnServer(b.Context(), messages)
				} else {
					failed = a.externalIMAPMoveManyOnServer(b.Context(), messages, "inbox-id", "Inbox")
				}
				if len(failed) != 0 {
					b.Fatal(failed)
				}
			}
			b.ReportMetric(float64(calls.Load())/float64(b.N), "sql/op")
		})
	}
}

func TestExternalIMAPBulkMutationBatchesAndRejectsStale(t *testing.T) {
	a := newTestApp(t)
	calls := countDeliverySQL(t, a)
	messages := seedIMAPMutationBatch(t, a, 201)
	for _, stmt := range []string{
		`UPDATE external_imap_messages SET uid_validity=6 WHERE uid=1`,
		`DELETE FROM external_imap_messages WHERE uid=401`,
	} {
		if _, err := a.db.Exec(stmt); err != nil {
			t.Fatal(err)
		}
	}
	calls.Store(0)
	failed := a.externalIMAPDeleteManyOnServer(t.Context(), messages)
	if len(failed) != 2 || failed["msg-1"] == nil || failed["msg-401"] == nil || calls.Load() != 5 {
		t.Fatalf("delete failed=%v SQL=%d", failed, calls.Load())
	}
	// 即使另有可用的 All Mail 映射，过期的当前文件夹 UID 也不能用于移动。
	if _, err := a.db.Exec(`INSERT INTO external_imap_messages(account_id,remote_folder,uid_validity,uid,local_message_id,created_at,updated_at)
 VALUES('ximap_uid_batch','[Gmail]/All Mail',5,11,'msg-1','2026','2026')`); err != nil {
		t.Fatal(err)
	}
	calls.Store(0)
	failed = a.externalIMAPMoveManyOnServer(t.Context(), messages, "inbox-id", "Inbox")
	if len(failed) != 2 || failed["msg-1"] == nil || failed["msg-401"] == nil || calls.Load() != 4 {
		t.Fatalf("move failed=%v SQL=%d", failed, calls.Load())
	}
	if _, err := a.db.Exec(`UPDATE external_imap_folder_states SET uid_validity=6 WHERE remote_folder='INBOX'`); err != nil {
		t.Fatal(err)
	}
	failed = a.externalIMAPMoveManyOnServer(t.Context(), messages[:2], "inbox-id", "Inbox")
	if len(failed) != 1 || failed["msg-3"] == nil {
		t.Fatalf("new generation failed=%v", failed)
	}
}

func seedExternalIMAPOrder(tb testing.TB, a *App, n int) (externalIMAPAccountRecord, []string) {
	tb.Helper()
	_, account := seedExternalIMAPUIDBatch(tb, a, 0)
	account.StorageMode = externalIMAPStorageLocal
	stamp := queueTimestamp(a.now())
	if _, err := a.db.Exec(`WITH RECURSIVE seq(i) AS (VALUES(1) UNION ALL SELECT i+1 FROM seq WHERE i<?)
 INSERT INTO folders(id,mailbox_id,name,role,sort_order,uid_validity,uid_next,highest_modseq,created_at)
 SELECT 'ordered-'||i,?,'Remote '||i,'',i*10,1,1,1,? FROM seq`, n, account.MailboxID, stamp); err != nil {
		tb.Fatal(err)
	}
	if _, err := a.db.Exec(`INSERT INTO external_imap_folder_states(account_id,remote_folder,local_folder_id,uid_validity,last_uid,created_at,updated_at)
 SELECT ?,name,id,1,0,?,? FROM folders WHERE mailbox_id=? AND id LIKE 'ordered-%'`, account.ID, stamp, stamp, account.MailboxID); err != nil {
		tb.Fatal(err)
	}
	names := make([]string, n)
	for i := range n {
		names[i] = fmt.Sprintf("Remote %d", i+1)
	}
	return account, names
}

func BenchmarkExternalIMAPFolderOrder(b *testing.B) {
	a := benchNewApp(b)
	calls := countDeliverySQL(b, a)
	account, names := seedExternalIMAPOrder(b, a, 500)
	calls.Store(0)
	for b.Loop() {
		slices.Reverse(names)
		if err := a.replaceExternalIMAPFolderOrder(b.Context(), account, names); err != nil {
			b.Fatal(err)
		}
	}
	b.ReportMetric(float64(calls.Load())/float64(b.N), "sql/op")
}

func TestExternalIMAPFolderOrderBatchesAndRollback(t *testing.T) {
	a := newTestApp(t)
	calls := countDeliverySQL(t, a)
	account, names := seedExternalIMAPOrder(t, a, 500)
	slices.Reverse(names)
	calls.Store(0)
	if err := a.replaceExternalIMAPFolderOrder(t.Context(), account, names); err != nil || calls.Load() != 8 {
		t.Fatalf("save SQL=%d err=%v", calls.Load(), err)
	}
	assertReversed := func() {
		t.Helper()
		got := a.externalIMAPFolderOrder(t.Context(), account.ID)
		if !slices.Equal(got, names) {
			t.Fatalf("unexpected order: %v", got)
		}
		var n int
		if err := a.db.QueryRow(`SELECT COUNT(*) FROM folders f JOIN external_imap_folder_order o ON f.name=o.remote_folder WHERE o.account_id=? AND f.sort_order=(o.position+1)*10`, account.ID).Scan(&n); err != nil || n != 500 {
			t.Fatalf("matching mirrors=%d err=%v", n, err)
		}
	}
	assertReversed()
	calls.Store(0)
	if err := a.replaceExternalIMAPFolderOrder(t.Context(), account, append(names, " Remote 1 ", "")); err != nil || calls.Load() != 5 {
		t.Fatalf("unchanged SQL=%d err=%v", calls.Load(), err)
	}
	if _, err := a.db.Exec(`CREATE TRIGGER fail_late_reorder BEFORE UPDATE OF sort_order ON folders WHEN OLD.id='ordered-99' BEGIN SELECT RAISE(ABORT,'mirror update failed'); END`); err != nil {
		t.Fatal(err)
	}
	original := slices.Clone(names)
	slices.Reverse(original)
	if err := a.replaceExternalIMAPFolderOrder(t.Context(), account, original); err == nil {
		t.Fatal("ignored failed mirror write")
	}
	assertReversed()
	calls.Store(0)
	if err := a.replaceExternalIMAPHiddenFolders(t.Context(), account.ID, names); err != nil || calls.Load() != 4 {
		t.Fatalf("hidden SQL=%d err=%v", calls.Load(), err)
	}
	if got, err := a.externalIMAPHiddenFolderSet(t.Context(), account.ID); err != nil || len(got) != 500 || !got["Remote 1"] || !got["Remote 500"] {
		t.Fatalf("hidden count=%d err=%v", len(got), err)
	}
}

// Replaying a batch after an interrupted cleanup must not fetch any bodies.
func BenchmarkExternalIMAPPendingMapped(b *testing.B) {
	a := benchNewApp(b)
	calls := countDeliverySQL(b, a)
	_, account := seedExternalIMAPUIDBatch(b, a, 2*externalIMAPPendingBatch)
	folder := externalIMAPRemoteFolder{Name: "INBOX", UIDValidity: 7}
	client := &externalIMAPPendingTestClient{}
	var total int64
	for b.Loop() {
		b.StopTimer()
		if _, err := a.db.Exec(`INSERT INTO external_imap_pending_fetches(account_id,remote_folder,uid_validity,uid,next_attempt_at,created_at,updated_at)
 SELECT account_id,remote_folder,uid_validity,uid,'',created_at,updated_at FROM external_imap_messages WHERE account_id=?`, account.ID); err != nil {
			b.Fatal(err)
		}
		calls.Store(0)
		b.StartTimer()
		_, skipped, _, stop, err := a.retryExternalIMAPPendingFetches(b.Context(), account, client, folder, "", false)
		if err != nil || stop || skipped != externalIMAPPendingBatch || len(client.fetchAfter) != 0 {
			b.Fatalf("skipped=%d stop=%t fetches=%d err=%v", skipped, stop, len(client.fetchAfter), err)
		}
		total += calls.Load()
	}
	b.ReportMetric(float64(total)/float64(b.N), "sql/op")
}

func TestExternalIMAPPendingMappedBatchCleanup(t *testing.T) {
	a := newTestApp(t)
	calls := countDeliverySQL(t, a)
	_, account := seedExternalIMAPUIDBatch(t, a, 5)
	folder := externalIMAPRemoteFolder{Name: "INBOX", UIDValidity: 7}
	now := a.now().UTC()
	for _, uid := range []uint32{1, 2, 3, 4} {
		seedExternalIMAPPendingRow(t, a, account.ID, 7, uid, now)
	}
	seedExternalIMAPPendingRow(t, a, account.ID, 8, 1, now)
	seedExternalIMAPPendingRow(t, a, account.ID, 7, 5, now.Add(time.Hour))
	if _, err := a.db.Exec("INSERT INTO external_imap_deleted_messages(account_id,remote_folder,uid_validity,uid,created_at) VALUES(?,'INBOX',7,2,?)", account.ID, queueTimestamp(now)); err != nil {
		t.Fatal(err)
	}
	if _, err := a.db.Exec("CREATE TRIGGER block_batch BEFORE DELETE ON external_imap_pending_fetches WHEN OLD.uid=3 BEGIN SELECT RAISE(ABORT,'offline'); END"); err != nil {
		t.Fatal(err)
	}
	client := &externalIMAPPendingTestClient{}
	checkRemaining := func(want int) {
		t.Helper()
		var remaining int
		if err := a.db.QueryRow("SELECT COUNT(*) FROM external_imap_pending_fetches").Scan(&remaining); err != nil || remaining != want {
			t.Fatalf("remaining=%d want=%d err=%v", remaining, want, err)
		}
	}
	_, skipped, _, stop, err := a.retryExternalIMAPPendingFetches(t.Context(), account, client, folder, "", false)
	if err == nil || !stop || skipped != 0 || len(client.fetchAfter) != 0 {
		t.Fatalf("failed batch skipped=%d stop=%v fetches=%v err=%v", skipped, stop, client.fetchAfter, err)
	}
	checkRemaining(6)
	if _, err := a.db.Exec("DROP TRIGGER block_batch"); err != nil {
		t.Fatal(err)
	}
	calls.Store(0)
	_, skipped, _, stop, err = a.retryExternalIMAPPendingFetches(t.Context(), account, client, folder, "", false)
	if err != nil || stop || skipped != 4 || !slices.Equal(client.fetchAfter, []uint32{3}) || calls.Load() != 4 {
		t.Fatalf("skipped=%d stop=%v fetches=%v SQL=%d err=%v", skipped, stop, client.fetchAfter, calls.Load(), err)
	}
	checkRemaining(2)
	var protected int
	if err := a.db.QueryRow("SELECT COUNT(*) FROM external_imap_pending_fetches WHERE uid_validity=8 OR uid=5").Scan(&protected); err != nil || protected != 2 {
		t.Fatalf("protected=%d err=%v", protected, err)
	}
}
