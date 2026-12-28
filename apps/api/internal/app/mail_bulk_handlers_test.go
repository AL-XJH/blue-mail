package app

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

func bulkTestMailbox(t *testing.T) (*App, *testClient, string, string, string) {
	t.Helper()
	a, admin, _, owner, domain := setupQuotaTest(t)
	mailbox := createTestMailbox(t, admin, domain.ID, "bulkbox", "Bulk box", "", map[string]any{
		"userId": owner.ID,
	})
	var folderID string
	if err := a.db.QueryRow(`SELECT id FROM folders WHERE mailbox_id=? AND role='inbox'`, mailbox.ID).Scan(&folderID); err != nil {
		t.Fatalf("load inbox folder: %v", err)
	}
	client := &testClient{t: t, server: admin.server}
	if code := client.do("POST", "/api/auth/login", map[string]string{
		"email": owner.Email, "password": "Password123!",
	}, nil); code != http.StatusOK {
		t.Fatalf("owner login code=%d", code)
	}
	return a, client, mailbox.ID, folderID, owner.ID
}

func insertBulkTestMessage(t *testing.T, a *App, mailboxID, folderID, id string, uid int, starred, read bool) {
	t.Helper()
	ts := "2026-11-01T10:00:00Z"
	if _, err := a.db.Exec(`INSERT INTO messages(id,mailbox_id,folder_id,message_uid,message_id,thread_id,subject,from_addr,from_name,to_addrs,
		sent_at,received_at,snippet,body_text,body_html,is_read,is_starred,size_bytes,imap_uid,created_at,updated_at)
		VALUES(? ,?, ?, ?, ?, ?, 'subject', 'a@example.com', 'A', '["bulk@example.test"]', ?, ?, 'snip', 'body', '<p>body</p>', ?, ?, 1024, ?, ?, ?)`,
		id, mailboxID, folderID, "uid_"+id, id+"@example.test", id+"@example.test", ts, ts, boolInt(read), boolInt(starred), uid, ts, ts); err != nil {
		t.Fatalf("insert message %s: %v", id, err)
	}
}

func TestBulkMessageActionMarksReadInOneRequest(t *testing.T) {
	a, client, mailboxID, folderID, _ := bulkTestMailbox(t)
	for i, id := range []string{"msg_bulk1", "msg_bulk2", "msg_bulk3"} {
		insertBulkTestMessage(t, a, mailboxID, folderID, id, i+1, false, false)
	}
	var resp struct {
		OK      bool     `json:"ok"`
		Updated int      `json:"updated"`
		Missing []string `json:"missing"`
	}
	if code := client.do("POST", "/api/mail/messages/bulk", map[string]any{
		"ids":    []string{"msg_bulk1", "msg_bulk2", "msg_bulk3"},
		"action": "read",
	}, &resp); code != http.StatusOK {
		t.Fatalf("bulk read code=%d", code)
	}
	if !resp.OK || resp.Updated != 3 {
		t.Fatalf("resp=%+v, want ok with 3 updated", resp)
	}
	var unread int
	if err := a.db.QueryRow(`SELECT COUNT(*) FROM messages WHERE id IN ('msg_bulk1','msg_bulk2','msg_bulk3') AND is_read=0`).Scan(&unread); err != nil {
		t.Fatalf("count unread: %v", err)
	}
	if unread != 0 {
		t.Fatalf("%d messages still unread", unread)
	}
}

func TestBulkMessageActionSkipsForeignAndUnknownIDs(t *testing.T) {
	a, client, mailboxID, folderID, _ := bulkTestMailbox(t)
	insertBulkTestMessage(t, a, mailboxID, folderID, "msg_owned", 1, false, false)

	// 另一封属于管理员邮箱的邮件：批量操作不能碰它。
	var adminMailboxID, adminFolderID string
	if err := a.db.QueryRow(`SELECT id FROM mailboxes WHERE user_id=(SELECT id FROM users WHERE email='admin@blue-mail.local') LIMIT 1`).Scan(&adminMailboxID); err != nil {
		t.Fatalf("load admin mailbox: %v", err)
	}
	if err := a.db.QueryRow(`SELECT id FROM folders WHERE mailbox_id=? AND role='inbox'`, adminMailboxID).Scan(&adminFolderID); err != nil {
		t.Fatalf("load admin inbox: %v", err)
	}
	insertBulkTestMessage(t, a, adminMailboxID, adminFolderID, "msg_foreign", 9001, false, false)

	var resp struct {
		OK      bool     `json:"ok"`
		Updated int      `json:"updated"`
		Missing []string `json:"missing"`
	}
	if code := client.do("POST", "/api/mail/messages/bulk", map[string]any{
		"ids":    []string{"msg_owned", "msg_foreign", "msg_ghost"},
		"action": "star",
	}, &resp); code != http.StatusOK {
		t.Fatalf("bulk star code=%d", code)
	}
	if resp.Updated != 1 {
		t.Fatalf("updated=%d, want 1", resp.Updated)
	}
	if len(resp.Missing) != 2 {
		t.Fatalf("missing=%v, want the foreign and unknown ids", resp.Missing)
	}
	var foreignStarred, ownedStarred int
	if err := a.db.QueryRow(`SELECT is_starred FROM messages WHERE id='msg_foreign'`).Scan(&foreignStarred); err != nil {
		t.Fatalf("load foreign: %v", err)
	}
	if err := a.db.QueryRow(`SELECT is_starred FROM messages WHERE id='msg_owned'`).Scan(&ownedStarred); err != nil {
		t.Fatalf("load owned: %v", err)
	}
	if foreignStarred != 0 {
		t.Fatal("bulk action touched a message from another user")
	}
	if ownedStarred != 1 {
		t.Fatal("owned message was not starred")
	}
}

func TestBulkMessageActionRejectsUnknownAction(t *testing.T) {
	_, client, mailboxID, folderID, _ := bulkTestMailbox(t)
	_ = mailboxID
	_ = folderID
	if code := client.do("POST", "/api/mail/messages/bulk", map[string]any{
		"ids": []string{"msg_any"}, "action": "explode",
	}, nil); code != http.StatusBadRequest {
		t.Fatalf("unknown action code=%d, want 400", code)
	}
	if code := client.do("POST", "/api/mail/messages/bulk", map[string]any{
		"ids": []string{}, "action": "read",
	}, nil); code != http.StatusBadRequest {
		t.Fatalf("empty ids code=%d, want 400", code)
	}
}

func TestBulkActionsRequireActiveMailboxAndDomain(t *testing.T) {
	a, client, mailboxID, folderID, _ := bulkTestMailbox(t)
	const id = "msg_inactive"
	insertBulkTestMessage(t, a, mailboxID, folderID, id, 1, false, false)
	for _, stmt := range []string{
		"UPDATE mailboxes SET status='disabled' WHERE id=?",
		"UPDATE domains SET status='disabled' WHERE id=(SELECT domain_id FROM mailboxes WHERE id=?)",
	} {
		if _, err := a.db.Exec("UPDATE mailboxes SET status='active' WHERE id=?", mailboxID); err != nil {
			t.Fatal(err)
		}
		if _, err := a.db.Exec(stmt, mailboxID); err != nil {
			t.Fatal(err)
		}
		var resp struct {
			Updated int
			Missing []string
		}
		if code := client.do("POST", "/api/mail/messages/bulk", map[string]any{"ids": []string{id}, "action": "star"}, &resp); code != http.StatusOK || resp.Updated != 0 || len(resp.Missing) != 1 || resp.Missing[0] != id {
			t.Errorf("%s bulk code=%d resp=%+v", stmt, code, resp)
		}
		if code := client.do("POST", "/api/mail/read-all", map[string]string{"mailboxId": mailboxID, "folder": "Inbox"}, nil); code != http.StatusNotFound {
			t.Errorf("%s read-all code=%d", stmt, code)
		}
	}
	var read, starred int
	if err := a.db.QueryRow("SELECT is_read,is_starred FROM messages WHERE id=?", id).Scan(&read, &starred); err != nil || read != 0 || starred != 0 {
		t.Fatalf("read=%d starred=%d err=%v", read, starred, err)
	}
}
func BenchmarkBulkRepeatRead(b *testing.B) {
	a, _, _ := benchSeed(b, 100)
	stopTestWorkers(a)
	user := benchUser(b, a)
	if _, err := a.db.Exec("UPDATE messages SET is_read=1 WHERE id LIKE 'bench-msg-%'"); err != nil {
		b.Fatal(err)
	}
	var ids []string
	for i := 0; i < 100; i++ {
		ids = append(ids, fmt.Sprintf("bench-msg-%d", i))
	}
	payload, err := json.Marshal(map[string]any{"ids": ids, "action": "read"})
	if err != nil {
		b.Fatal(err)
	}
	queries := countMailQueries(b, a)
	for b.Loop() {
		req := httptest.NewRequest(http.MethodPost, "/api/mail/messages/bulk", bytes.NewReader(payload))
		rec := httptest.NewRecorder()
		a.handleBulkMessageAction(rec, req.WithContext(context.WithValue(req.Context(), userContextKey, user)))
		var result struct{ Updated int }
		if err := json.Unmarshal(rec.Body.Bytes(), &result); err != nil || result.Updated != 100 {
			b.Fatal(rec.Body.String())
		}
	}
	b.ReportMetric(float64(queries.Load())/float64(b.N), "queries/op")
}
func TestBulkRepeatReadKeepsModSeq(t *testing.T) {
	a, ctx, _ := benchSeed(t, 2)
	stopTestWorkers(a)
	user := benchUser(t, a)
	apply := func() {
		req := httptest.NewRequest(http.MethodPost, "/api/mail/messages/bulk", bytes.NewBufferString(`{"ids":["bench-msg-0","bench-msg-1"],"action":"read"}`))
		rec := httptest.NewRecorder()
		a.handleBulkMessageAction(rec, req.WithContext(context.WithValue(req.Context(), userContextKey, user)))
		var result struct {
			Updated int
			OK      bool
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &result); err != nil || !result.OK || result.Updated != 2 {
			t.Fatal(rec.Body.String())
		}
	}
	state := func(id string) maildirMessageState {
		m, err := a.maildirMessageState(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		return m
	}
	alreadyRead, unread := state("bench-msg-0"), state("bench-msg-1")
	apply()
	changed := state("bench-msg-1")
	if !changed.IsRead || changed.IMAPModSeq <= unread.IMAPModSeq || state("bench-msg-0") != alreadyRead {
		t.Fatalf("unexpected flag transition %+v -> %+v", unread, changed)
	}
	apply()
	if state("bench-msg-0") != alreadyRead || state("bench-msg-1") != changed {
		t.Fatal("replaying read changed message metadata")
	}
}

func TestBulkFlagsBatchQueriesAndPartialFailure(t *testing.T) {
	a, ctx, _ := benchSeed(t, 100)
	stopTestWorkers(a)
	user := benchUser(t, a)
	var ids []string
	for i := 99; i >= 0; i-- {
		ids = append(ids, fmt.Sprintf("bench-msg-%d", i))
	}
	ids = append(ids, ids[0], "unknown")
	if _, err := a.db.Exec(`UPDATE messages SET is_starred=1 WHERE id LIKE 'bench-msg-%'`); err != nil {
		t.Fatal(err)
	}
	queries := countMailQueries(t, a)
	apply := func(action string) (int, []string) {
		t.Helper()
		data, err := json.Marshal(map[string]any{"ids": ids, "action": action})
		if err != nil {
			t.Fatal(err)
		}
		req := httptest.NewRequest(http.MethodPost, "/api/mail/messages/bulk", bytes.NewReader(data))
		rec := httptest.NewRecorder()
		a.handleBulkMessageAction(rec, req.WithContext(context.WithValue(ctx, userContextKey, user)))
		var result struct {
			Updated         int
			Missing, Failed []string
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &result); err != nil || rec.Code != 200 || len(result.Missing) != 1 || result.Missing[0] != "unknown" {
			t.Fatal(rec.Body.String())
		}
		return result.Updated, result.Failed
	}
	if n, failed := apply("star"); n != 100 || len(failed) != 0 {
		t.Fatalf("updated=%d failed=%v", n, failed)
	}
	if n := queries.Load(); n > 2 {
		t.Fatalf("repeat star used %d queries", n)
	}
	if _, err := a.db.Exec(`CREATE TRIGGER reject_unstar BEFORE UPDATE OF is_starred ON messages WHEN OLD.id IN ('bench-msg-2','bench-msg-70') BEGIN SELECT RAISE(ABORT,'blocked'); END`); err != nil {
		t.Fatal(err)
	}
	if n, failed := apply("unstar"); n != 98 || len(failed) != 2 || failed[0] != "bench-msg-70" || failed[1] != "bench-msg-2" {
		t.Fatalf("updated=%d failed=%v", n, failed)
	}
	var invalid int
	if err := a.db.QueryRow(`SELECT COUNT(*) FROM messages WHERE id LIKE 'bench-msg-%' AND (is_starred<>(id IN ('bench-msg-2','bench-msg-70')) OR is_read<>(CAST(substr(id,11) AS INTEGER)%3=0))`).Scan(&invalid); err != nil || invalid != 0 {
		t.Fatalf("invalid=%d err=%v", invalid, err)
	}
}

func TestBulkFlagsBatchAcrossFolders(t *testing.T) {
	a, _, mailboxID, inbox, ownerID := bulkTestMailbox(t)
	stopTestWorkers(a)
	archive, err := a.ensureFolder(t.Context(), mailboxID, "Archive")
	if err != nil {
		t.Fatal(err)
	}
	ids := []string{"multi-0", "multi-1", "multi-2", "multi-3"}
	folders := []string{inbox, archive, inbox, archive}
	for i, id := range ids {
		insertBulkTestMessage(t, a, mailboxID, folders[i], id, 100+i, false, false)
	}
	if _, err := a.db.Exec(`UPDATE folders SET highest_modseq=CASE WHEN id=? THEN 40 ELSE 70 END WHERE id IN (?,?)`, inbox, inbox, archive); err != nil {
		t.Fatal(err)
	}
	user := &User{ID: ownerID}
	queries := countMailQueries(t, a)
	queries.Store(0)
	data, err := json.Marshal(map[string]any{"ids": ids, "action": "star"})
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPost, "/api/mail/messages/bulk", bytes.NewReader(data))
	rec := httptest.NewRecorder()
	a.handleBulkMessageAction(rec, req.WithContext(context.WithValue(req.Context(), userContextKey, user)))
	var result struct{ Updated int }
	if err := json.Unmarshal(rec.Body.Bytes(), &result); err != nil || rec.Code != http.StatusOK || result.Updated != len(ids) {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	if got := queries.Load(); got > 8 {
		t.Fatalf("cross-folder batch used %d queries", got)
	}
	for i, id := range ids {
		var starred int
		var modseq int64
		if err := a.db.QueryRow(`SELECT is_starred,imap_modseq FROM messages WHERE id=?`, id).Scan(&starred, &modseq); err != nil {
			t.Fatal(err)
		}
		want := int64(41 + i/2)
		if folders[i] == archive {
			want = int64(71 + i/2)
		}
		if starred != 1 || modseq != want {
			t.Fatalf("id=%s starred=%d modseq=%d want=%d", id, starred, modseq, want)
		}
	}
}

func TestFilelessFlagBatchRollsBackAfterMessageMoves(t *testing.T) {
	a, _, mailboxID, inbox, _ := bulkTestMailbox(t)
	stopTestWorkers(a)
	ctx := t.Context()
	archive, err := a.ensureFolder(ctx, mailboxID, "Archive")
	if err != nil {
		t.Fatal(err)
	}
	ids := []string{"stays-in-inbox", "moved-to-archive"}
	states := make(map[string]maildirMessageState, len(ids))
	for i, id := range ids {
		insertBulkTestMessage(t, a, mailboxID, inbox, id, 100+i, false, false)
		state, err := a.maildirMessageState(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		states[id] = state
	}
	if err := a.moveMessageMaildir(ctx, ids[1], archive); err != nil {
		t.Fatal(err)
	}
	before := make(map[string]maildirMessageState, len(ids))
	for _, id := range ids {
		state, err := a.maildirMessageState(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		before[id] = state
	}
	highest := func() int64 {
		t.Helper()
		var seq int64
		if err := a.db.QueryRowContext(ctx, "SELECT highest_modseq FROM folders WHERE id=?", inbox).Scan(&seq); err != nil {
			t.Fatal(err)
		}
		return seq
	}
	seq := highest()
	if committed, err := a.setFilelessFlagsBatch(ctx, states, ids, false, true, nil); err != nil || committed {
		t.Fatalf("stale batch committed=%v, err=%v", committed, err)
	}
	for _, id := range ids {
		if state, err := a.maildirMessageState(ctx, id); err != nil || state != before[id] {
			t.Fatalf("message %s changed: got %+v, want %+v, err=%v", id, state, before[id], err)
		}
	}
	if got := highest(); got != seq {
		t.Fatalf("inbox highest MODSEQ advanced from %d to %d", seq, got)
	}
}

func TestBulkMixedFailuresExplainEachOwnedMessage(t *testing.T) {
	a, client, mb, inbox, _ := bulkTestMailbox(t)
	stopTestWorkers(a)
	archive, err := a.ensureFolder(t.Context(), mb, "Archive")
	if err != nil {
		t.Fatal(err)
	}
	for i, id := range []string{"move_ok", "move_blocked", "move_blocked2"} {
		insertBulkTestMessage(t, a, mb, inbox, id, 100+i, false, false)
	}
	insertBulkTestMessage(t, a, mb, archive, "already", 900, false, false)
	if _, err := a.db.Exec("CREATE TRIGGER reject_bulk BEFORE UPDATE OF folder_id ON messages WHEN OLD.id LIKE 'move_blocked%' BEGIN SELECT RAISE(ABORT,'private storage path'); END"); err != nil {
		t.Fatal(err)
	}
	var result struct {
		OK              bool
		Updated         int
		Missing, Failed []string
		Error           string
		FailureDetails  []struct{ ID, Code, Message string }
	}
	ids := []string{"already", "missing", "move_blocked", "move_ok", "already", "move_blocked2"}
	if code := client.do("POST", "/api/mail/messages/bulk", map[string]any{"ids": ids, "action": "archive"}, &result); code != http.StatusOK {
		t.Fatal(code)
	}
	if result.OK || result.Updated != 1 || len(result.Missing) != 1 || result.Missing[0] != "missing" || len(result.Failed) != 3 || len(result.FailureDetails) != 3 {
		t.Fatalf("result=%+v", result)
	}
	for i, id := range []string{"already", "move_blocked", "move_blocked2"} {
		detail := result.FailureDetails[i]
		want := "local_update_failed"
		if i == 0 {
			want = "already_in_folder"
		}
		if result.Failed[i] != id || detail.ID != id || detail.Code != want || detail.Message == "" || strings.Contains(detail.Message, "private storage path") {
			t.Fatalf("failure %d=%+v", i, detail)
		}
	}
	if result.Error != "邮件已在该文件夹中（1 封）；本地邮件更新失败（2 封）" {
		t.Errorf("summary=%q", result.Error)
	}
}

func TestBulkDeleteExplainsMissingRemoteTrash(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	a.updateConfig(func(c *Config) { c.ExternalIMAPEnabled = true })
	client := audit118Client(t, a)
	_, mb := defaultAdminUserAndMailbox(t, a)
	inbox := reconcileTestFolder(t, a, mb.ID, "Inbox", "inbox")
	reconcileTestMessage(t, a, mb.ID, inbox, "no_trash")
	insertExternalIMAPPendingTestAccount(t, a, "account_no_trash", mb.UserID, mb.ID)
	reconcileTestMapping(t, a, "account_no_trash", "INBOX", 1, 1, "no_trash")
	a.saveExternalIMAPFolderSnapshot(t.Context(), "account_no_trash", []externalIMAPRemoteFolder{{Name: "INBOX", Role: "Inbox"}})
	var result struct {
		Updated        int
		Error          string
		FailureDetails []struct{ ID, Code, Message string }
	}
	if code := client.do("POST", "/api/mail/messages/bulk", map[string]any{"ids": []string{"mail_no_trash"}, "action": "delete"}, &result); code != 200 || result.Updated != 0 || result.Error != externalIMAPNoTrashMessage || len(result.FailureDetails) != 1 || result.FailureDetails[0].Code != "remote_trash_missing" || folderIDOfMessage(t, a, "mail_no_trash") != inbox {
		t.Fatalf("code=%d result=%+v", code, result)
	}
}

func TestBulkDeleteSameMessageIDOnlyAppliesSelectedActionOnce(t *testing.T) {
	a, client, mailboxID, _, ownerID := bulkTestMailbox(t)
	stopTestWorkers(a)
	const account = "same_id_bulk"
	insertExternalIMAPPendingTestAccount(t, a, account, ownerID, mailboxID)
	inbox := reconcileTestFolder(t, a, mailboxID, "外部 · test · 收件箱", "inbox")
	trash := reconcileTestFolder(t, a, mailboxID, "外部 · test · 已删除邮件", "trash")
	reconcileTestState(t, a, account, "INBOX", inbox, 1)
	reconcileTestState(t, a, account, "Trash", trash, 1)
	a.saveExternalIMAPFolderSnapshot(t.Context(), account, []externalIMAPRemoteFolder{{Name: "INBOX", Role: "Inbox"}, {Name: "Trash", Role: "Trash"}})
	for i, id := range []string{"a", "b"} {
		reconcileTestMessage(t, a, mailboxID, inbox, id)
		reconcileTestMapping(t, a, account, "INBOX", 1, uint32(i+1), id)
	}
	reconcileTestMessage(t, a, mailboxID, trash, "old")
	reconcileTestMapping(t, a, account, "Trash", 1, 10, "old")
	if _, err := a.db.Exec("UPDATE messages SET message_id='<same@example.test>' WHERE mailbox_id=?", mailboxID); err != nil {
		t.Fatal(err)
	}
	factory := &bulkDeleteBatchingFactory{client: &bulkDeleteBatchingClient{}}
	a.externalIMAP = factory
	remove := func() {
		t.Helper()
		var resp struct {
			Updated int
			Failed  []string
		}
		if code := client.do("POST", "/api/mail/messages/bulk", map[string]any{"action": "delete", "ids": []string{"mail_a", "mail_b"}}, &resp); code != http.StatusOK || resp.Updated != 2 || len(resp.Failed) != 0 {
			t.Errorf("code=%d resp=%+v", code, resp)
		}
	}
	remove()
	var n int
	if err := a.db.QueryRow("SELECT COUNT(*) FROM messages WHERE folder_id=?", trash).Scan(&n); err != nil || n != 3 || factory.opens != 1 {
		t.Errorf("first delete left %d messages in Trash, connections=%d err=%v", n, factory.opens, err)
	}
	remove()
	if err := a.db.QueryRow("SELECT COUNT(*) FROM messages WHERE folder_id=? AND id='mail_old'", trash).Scan(&n); err != nil || n != 1 || factory.opens != 2 {
		t.Errorf("old copy count=%d connections=%d err=%v", n, factory.opens, err)
	}
}

func bulkFlagPayload(tb testing.TB, action string) []byte {
	tb.Helper()
	var ids []string
	for i := 99; i >= 0; i-- {
		ids = append(ids, fmt.Sprintf("bench-msg-%d", i))
	}
	data, err := json.Marshal(map[string]any{"action": action, "ids": ids})
	if err != nil {
		tb.Fatal(err)
	}
	return data
}

func BenchmarkBulkChangeStars(b *testing.B) {
	a, _, _ := seedReadAllBatch(b)
	user := benchUser(b, a)
	if _, err := a.db.Exec("UPDATE messages SET is_starred=0 WHERE id LIKE 'bench-msg-%'"); err != nil {
		b.Fatal(err)
	}
	payloads := [][]byte{bulkFlagPayload(b, "star"), bulkFlagPayload(b, "unstar")}
	queries := countMailQueries(b, a)
	i := 0
	for b.Loop() {
		req := httptest.NewRequest(http.MethodPost, "/api/mail/messages/bulk", bytes.NewReader(payloads[i%2]))
		rec := httptest.NewRecorder()
		a.handleBulkMessageAction(rec, req.WithContext(context.WithValue(req.Context(), userContextKey, user)))
		var result struct{ Updated int }
		if err := json.Unmarshal(rec.Body.Bytes(), &result); err != nil || result.Updated != 100 {
			b.Fatal(rec.Body.String())
		}
		i++
	}
	b.ReportMetric(float64(queries.Load())/float64(b.N), "queries/op")
}

func TestBulkChangeFlagsPreservesFolderSequence(t *testing.T) {
	a, mb, folder := seedReadAllBatch(t)
	other, err := a.ensureFolder(t.Context(), mb, "SecondBatch")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a.db.Exec("UPDATE messages SET is_starred=0,folder_id=CASE WHEN CAST(substr(id,11) AS INTEGER)%2=0 THEN ? ELSE ? END WHERE id LIKE 'bench-msg-%'", folder, other); err != nil {
		t.Fatal(err)
	}
	if _, err := a.db.Exec("UPDATE folders SET highest_modseq=CASE WHEN id=? THEN 100 ELSE 200 END WHERE id IN (?,?)", folder, folder, other); err != nil {
		t.Fatal(err)
	}
	user := benchUser(t, a)
	queries := countMailQueries(t, a)
	for step, action := range []string{"star", "read", "unstar", "unread"} {
		req := httptest.NewRequest(http.MethodPost, "/api/mail/messages/bulk", bytes.NewReader(bulkFlagPayload(t, action)))
		rec := httptest.NewRecorder()
		queries.Store(0)
		a.handleBulkMessageAction(rec, req.WithContext(context.WithValue(req.Context(), userContextKey, user)))
		var result struct{ Updated int }
		if err := json.Unmarshal(rec.Body.Bytes(), &result); err != nil || result.Updated != 100 || queries.Load() > 4 {
			t.Fatalf("%s queries=%d %s", action, queries.Load(), rec.Body.String())
		}
		var invalid int
		err = a.db.QueryRow(`SELECT COUNT(*) FROM messages m JOIN folders f ON f.id=m.folder_id WHERE m.id LIKE 'bench-msg-%' AND
 (is_starred<>? OR is_read<>? OR highest_modseq<>CASE WHEN f.id=? THEN 100 ELSE 200 END + ? OR imap_modseq<>highest_modseq-CAST(substr(m.id,11) AS INTEGER)/2)`, boolInt(step < 2), boolInt(step == 1 || step == 2), folder, (step+1)*50).Scan(&invalid)
		if err != nil || invalid != 0 {
			t.Fatalf("%s invalid=%d err=%v", action, invalid, err)
		}
	}
}

func TestBulkMoveExistingFolderPreservesMaildir(t *testing.T) {
	a, mb, inbox, base, _ := maildirCrashFixture(t)
	stopTestWorkers(a)
	client := audit118Client(t, a)
	target := reconcileTestFolder(t, a, mb, "Project A", "custom")
	id, _ := insertCrashFixtureMessage(t, a, mb, inbox, "<bulk-move@example.test>")
	already, _ := insertCrashFixtureMessage(t, a, mb, target, "<already@example.test>")
	old := trackedRawPath(t, a, id)
	raw, err := os.ReadFile(old)
	if err != nil {
		t.Fatal(err)
	}
	type result struct {
		OK             bool
		Updated        int
		Missing        []string
		FailureDetails []bulkFailureDetail
	}
	move := func(folder string, want int) result {
		t.Helper()
		var got result
		if code := client.do("POST", "/api/mail/messages/bulk", map[string]any{"action": "move", "ids": []string{id, "missing", id, already}, "folder": folder}, &got); code != want {
			t.Fatalf("folder %q code=%d want=%d", folder, code, want)
		}
		return got
	}
	for _, bad := range []string{"", "  ", "../Inbox", ".Trash", "a/b"} {
		move(bad, http.StatusBadRequest)
	}
	if got := move("Nonexistent", 200); got.Updated != 0 || len(got.FailureDetails) != 2 || got.FailureDetails[0].Code != "folder_not_found" {
		t.Fatalf("unknown target: %+v", got)
	}
	var count int
	if err := a.db.QueryRow("SELECT count(*) FROM folders WHERE mailbox_id=? AND name='Nonexistent'", mb).Scan(&count); err != nil || count != 0 || trackedRawPath(t, a, id) != old {
		t.Fatalf("unexpected mutation: count=%d err=%v", count, err)
	}
	got := move(" project  A ", 200)
	if got.OK || got.Updated != 1 || len(got.Missing) != 1 || got.Missing[0] != "missing" || len(got.FailureDetails) != 1 || got.FailureDetails[0].ID != already || got.FailureDetails[0].Code != "already_in_folder" {
		t.Fatalf("move: %+v", got)
	}
	path := trackedRawPath(t, a, id)
	data, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(data, raw) || filepath.Dir(path) != filepath.Join(maildirFolderPath(base, "Project A"), "cur") || messageFolderID(t, a, id) != target {
		t.Fatalf("move path=%s err=%v", path, err)
	}
	if _, err := os.Stat(old); !os.IsNotExist(err) {
		t.Fatalf("old path: %v", err)
	}
	if got := move("Project A", 200); got.Updated != 0 || len(got.FailureDetails) != 2 || trackedRawPath(t, a, id) != path {
		t.Fatalf("retry: %+v", got)
	}
}

func TestBulkMoveSeparatesLocalAndMirrorFolders(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	a.updateConfig(func(c *Config) { c.ExternalIMAPEnabled = true; c.ExternalIMAPSecretKey = "test-secret" })
	client := audit118Client(t, a)
	user, mb := defaultAdminUserAndMailbox(t, a)
	account, inbox, spam := seedMirrorAccount(t, a, user.ID, mb.ID)
	remote := insertExternalMappedMessage(t, a, mb.ID, inbox, account, "INBOX", "bulk-mirror")
	localFolder := reconcileTestFolder(t, a, mb.ID, "Receipts", "custom")
	local := insertSearchProbeMessage(t, a, mb.ID, localFolder, "<local@example.test>", "local", nil, nil)
	factory := &bulkDeleteBatchingFactory{client: &bulkDeleteBatchingClient{}}
	a.externalIMAP = factory
	move := func(folder string, ids []string, want int, reason string) {
		t.Helper()
		var got struct {
			Updated        int
			FailureDetails []bulkFailureDetail
		}
		code := client.do("POST", "/api/mail/messages/bulk", map[string]any{"action": "move", "ids": ids, "folder": folder}, &got)
		if code != 200 || got.Updated != want || len(got.FailureDetails) != len(ids)-want || len(got.FailureDetails) > 0 && got.FailureDetails[0].Code != reason {
			t.Fatalf("%q code=%d result=%+v", folder, code, got)
		}
	}
	move("Receipts", []string{remote}, 0, "mirror_required")
	move("Inbox", []string{remote}, 0, "already_in_folder")
	if factory.opens != 0 || messageFolderID(t, a, remote) != inbox {
		t.Fatal("rejected move reached IMAP or changed folder")
	}
	move("外部 · Gmail · 垃圾邮件", []string{local, remote}, 1, "folder_not_found")
	if factory.opens != 1 || len(factory.client.moves) != 1 || messageFolderID(t, a, local) != localFolder || messageFolderID(t, a, remote) != spam {
		t.Fatalf("moves=%v opens=%d", factory.client.moves, factory.opens)
	}
}

func TestBulkDeleteRejectsMovedSelection(t *testing.T) {
	a, ctx, mailbox := invariantFixture(t)
	stopTestWorkers(a)
	id, msg, _ := insertInboxMessage(t, a, ctx, mailbox, "<stale-selection@example.test>", false)
	selected := msgPtr(msg, id)
	archive, err := a.ensureFolder(ctx, mailbox, "Archive")
	if err != nil {
		t.Fatal(err)
	}
	trash, err := a.ensureFolder(ctx, mailbox, "Trash")
	if err != nil {
		t.Fatal(err)
	}
	if err := a.moveMessageMaildir(ctx, id, archive); err != nil {
		t.Fatal(err)
	}
	before, err := a.maildirMessageState(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	for _, target := range []string{"", trash} {
		if err := a.finishBulkDelete(ctx, selected, nil, target, nil); err == nil {
			t.Fatalf("accepted stale selection for target %q", target)
		}
		if got, err := a.maildirMessageState(ctx, id); err != nil || got != before {
			t.Fatalf("after stale move: %+v, want %+v, err=%v", got, before, err)
		}
		if _, err := os.Stat(before.RawPath); err != nil {
			t.Fatal(err)
		}
	}
}

func TestBulkLabelActionsScopeAndRetries(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	client := audit118Client(t, a)
	owner, mb := defaultAdminUserAndMailbox(t, a)
	domain := mustDefaultDomainID(t, a)
	other := createTestMailbox(t, client, domain, "second-label-box", "Other owned", "", map[string]any{"userId": owner.ID})
	foreign := createTestMailbox(t, client, domain, "foreign-label-box", "Other user", "Password123!", nil)
	for _, box := range []Mailbox{*mb, other, foreign} {
		inbox := reconcileTestFolder(t, a, box.ID, "Inbox", "inbox")
		reconcileTestMessage(t, a, box.ID, inbox, box.ID)
	}
	inbox := reconcileTestFolder(t, a, mb.ID, "Inbox", "inbox")
	reconcileTestMessage(t, a, mb.ID, inbox, "import")
	insertExternalIMAPPendingTestAccount(t, a, "label_account", owner.ID, mb.ID)
	reconcileTestMapping(t, a, "label_account", "INBOX", 1, 1, "import")
	first, err := a.ensureLabel(t.Context(), mb.ID, "VIP", "#123456")
	if err != nil {
		t.Fatal(err)
	}
	second, err := a.ensureLabel(t.Context(), other.ID, "vip", "#654321")
	if err != nil {
		t.Fatal(err)
	}
	id1, id2, hidden := "mail_"+mb.ID, "mail_"+other.ID, "mail_"+foreign.ID
	ids := []string{id1, id2, id1, "mail_import", hidden, "absent"}
	const endpoint = "/api/mail/messages/bulk"
	apply := func(action, label string, want int) {
		t.Helper()
		var resp struct {
			OK              bool
			Updated         int
			Missing, Failed []string
			FailureDetails  []bulkFailureDetail
		}
		if code := client.do("POST", endpoint, map[string]any{"ids": ids, "action": action, "labelId": label}, &resp); code != 200 || resp.Updated != want || strings.Join(resp.Missing, ",") != "mail_import,"+hidden+",absent" {
			t.Fatalf("%s %s status=%d result=%+v", action, label, code, resp)
		}
		if want == 1 {
			if resp.OK || len(resp.Failed) != 1 || resp.Failed[0] != id2 || len(resp.FailureDetails) != 1 || resp.FailureDetails[0].Code != "label_not_found" {
				t.Fatalf("mixed labels: %+v", resp)
			}
		} else if !resp.OK || len(resp.Failed) != 0 {
			t.Errorf("unexpected failures: %+v", resp)
		}
	}
	check := func(want1, want2 bool) {
		t.Helper()
		for id, want := range map[string]string{id1: first.ID, id2: second.ID, "mail_import": "", hidden: ""} {
			labels, err := a.labelsForMessage(t.Context(), id)
			if id == id1 && !want1 || id == id2 && !want2 {
				want = ""
			}
			if err != nil || want == "" && len(labels) != 0 || want != "" && (len(labels) != 1 || labels[0].ID != want) {
				t.Errorf("%s labels=%+v err=%v want %s", id, labels, err, want)
			}
		}
	}
	for _, label := range []string{"", "all:  "} {
		if code := client.do("POST", endpoint, map[string]any{"ids": ids, "action": "label", "labelId": label}, nil); code != 400 {
			t.Errorf("empty label status=%d", code)
		}
	}
	apply("label", first.ID, 1)
	check(true, false)
	for range 2 {
		apply("label", "all:vip", 2)
		check(true, true)
	}
	apply("unlabel", first.ID, 1)
	check(false, true)
	for range 2 {
		apply("unlabel", "all:vip", 2)
		check(false, false)
	}
	if _, err := a.db.Exec("CREATE TRIGGER block_label BEFORE INSERT ON message_labels BEGIN SELECT RAISE(IGNORE); END"); err != nil {
		t.Fatal(err)
	}
	if code := client.do("POST", endpoint, map[string]any{"ids": ids, "action": "label", "labelId": "all:vip"}, nil); code != 500 {
		t.Errorf("skipped update status=%d", code)
	}
	check(false, false)
}

func TestBulkLabelsRequireLabelPermission(t *testing.T) {
	a, ctx, mb := benchSeed(t, 1)
	stopTestWorkers(a)
	user := &User{ID: benchUser(t, a).ID, Role: "user", Permissions: []string{PermissionMailOrganize}}
	label, err := a.ensureLabel(ctx, mb, "Work", "")
	if err != nil {
		t.Fatal(err)
	}
	for _, action := range []string{"label", "unlabel"} {
		body, err := json.Marshal(map[string]any{"ids": []string{"bench-msg-0"}, "action": action, "labelId": label.ID})
		if err != nil {
			t.Fatal(err)
		}
		req := httptest.NewRequest("POST", "/api/mail/messages/bulk", bytes.NewReader(body))
		rec := httptest.NewRecorder()
		a.handleBulkMessageAction(rec, req.WithContext(context.WithValue(ctx, userContextKey, user)))
		if rec.Code != http.StatusForbidden {
			t.Errorf("%s status=%d", action, rec.Code)
		}
	}
}

func TestBulkMixedFlagsMaintainRequestOrder(t *testing.T) {
	a, mb, folder, ids, path := seedMixedReadBatch(t)
	if _, err := a.db.Exec("UPDATE folders SET highest_modseq=700 WHERE id=?", folder); err != nil {
		t.Fatal(err)
	}
	owned := make(map[string]*MailMessage)
	for _, id := range ids {
		owned[id] = &MailMessage{ID: id, MailboxID: mb, FolderID: folder}
	}
	user := benchUser(t, a)
	queries := countMailQueries(t, a)
	updated, err := a.applyBulkFlags(t.Context(), user.ID, ids, "read", owned)
	if err != nil || len(updated) != len(ids) || queries.Load() > 4 {
		t.Fatalf("updated=%d queries=%d err=%v", len(updated), queries.Load(), err)
	}
	for i, id := range ids {
		state, err := a.maildirMessageState(t.Context(), id)
		if err != nil || !updated[id] || !state.IsRead || state.IMAPModSeq != int64(701+i) {
			t.Fatalf("%s state=%+v want MODSEQ=%d err=%v", id, state, 701+i, err)
		}
		if i == len(ids)/2 {
			if state.RawPath != path+"S" {
				t.Fatalf("path=%q", state.RawPath)
			}
			if _, err := os.Stat(state.RawPath); err != nil {
				t.Fatal(err)
			}
		}
	}
}

func TestBulkFlagMappingsDistinguishFoldersFromAccounts(t *testing.T) {
	a, first, _, mb := seedMixedThread(t)
	stopTestWorkers(a)
	req := httptest.NewRequest(http.MethodPost, "/api/mail/messages/bulk", bytes.NewBufferString(`{"action":"unstar","ids":["mail_one","mail_joint","mail_local","absent"],"externalAccountId":"`+first+`"}`))
	rec := httptest.NewRecorder()
	a.handleBulkMessageAction(rec, req.WithContext(context.WithValue(req.Context(), userContextKey, &User{ID: mb.UserID})))
	var result struct {
		Updated         int
		Failed, Missing []string
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &result); err != nil || rec.Code != 200 || result.Updated != 2 || len(result.Failed) != 1 || result.Failed[0] != "mail_joint" || len(result.Missing) != 1 || result.Missing[0] != "absent" {
		t.Fatal(rec.Body.String())
	}
	var correct int
	if err := a.db.QueryRow("SELECT COUNT(*) FROM messages WHERE id IN ('mail_one','mail_joint','mail_local') AND is_starred=(id='mail_joint')").Scan(&correct); err != nil || correct != 3 {
		t.Fatalf("correct flags=%d err=%v", correct, err)
	}
}

func BenchmarkBulkDeleteLocalTrash(b *testing.B) {
	a, _, trash := seedClearBatch(b, 100)
	user := benchUser(b, a)
	payload := bulkFlagPayload(b, "delete")
	queries := countMailQueries(b, a)
	if _, err := a.db.Exec("CREATE TEMP TABLE originals AS SELECT * FROM messages WHERE folder_id=?", trash.ID); err != nil {
		b.Fatal(err)
	}
	queries.Store(0)
	for b.Loop() {
		req := httptest.NewRequest(http.MethodPost, "/api/mail/messages/bulk", bytes.NewReader(payload))
		rec := httptest.NewRecorder()
		a.handleBulkMessageAction(rec, req.WithContext(context.WithValue(req.Context(), userContextKey, user)))
		var result struct{ Updated int }
		if err := json.Unmarshal(rec.Body.Bytes(), &result); err != nil || result.Updated != 100 {
			b.Fatal(rec.Body.String())
		}
		b.StopTimer()
		if _, err := a.db.Exec("INSERT INTO messages SELECT * FROM originals"); err != nil {
			b.Fatal(err)
		}
		b.StartTimer()
	}
	b.ReportMetric(float64(queries.Load())/float64(b.N), "queries/op")
}

func TestBulkDeleteSelectedLocalTrash(t *testing.T) {
	a, _, trash := seedClearBatch(t, 101)
	user := benchUser(t, a)
	queries := countMailQueries(t, a)
	req := httptest.NewRequest(http.MethodPost, "/api/mail/messages/bulk", bytes.NewReader(bulkFlagPayload(t, "delete")))
	rec := httptest.NewRecorder()
	a.handleBulkMessageAction(rec, req.WithContext(context.WithValue(req.Context(), userContextKey, user)))
	var result struct{ Updated int }
	if err := json.Unmarshal(rec.Body.Bytes(), &result); err != nil || result.Updated != 100 || queries.Load() != 2 {
		t.Fatalf("queries=%d body=%s", queries.Load(), rec.Body.String())
	}
	var n int
	var id string
	if err := a.db.QueryRow("SELECT COUNT(*),MIN(id) FROM messages WHERE folder_id=?", trash.ID).Scan(&n, &id); err != nil || n != 1 || id != "bench-msg-100" {
		t.Fatalf("remaining=%d id=%s err=%v", n, id, err)
	}
}

func TestBulkDeleteLocalTrashPartialFailure(t *testing.T) {
	a, _, trash := seedClearBatch(t, 3)
	if _, err := a.db.Exec(`CREATE TRIGGER keep_selected BEFORE DELETE ON messages WHEN OLD.id='bench-msg-1' BEGIN SELECT RAISE(IGNORE); END`); err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPost, "/api/mail/messages/bulk", strings.NewReader(`{"action":"delete","ids":["bench-msg-2","missing","bench-msg-1","bench-msg-2","bench-msg-0"]}`))
	rec := httptest.NewRecorder()
	a.handleBulkMessageAction(rec, req.WithContext(context.WithValue(req.Context(), userContextKey, benchUser(t, a))))
	var result struct {
		Updated         int
		Failed, Missing []string
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &result); err != nil || result.Updated != 2 || len(result.Failed) != 1 || result.Failed[0] != "bench-msg-1" || len(result.Missing) != 1 || result.Missing[0] != "missing" {
		t.Fatal(rec.Body.String())
	}
	if got := messageFolderID(t, a, "bench-msg-1"); got != trash.ID {
		t.Fatal(got)
	}
}

func TestBulkDeleteDoesNotAdoptMappingAddedAfterSelection(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	a.updateConfig(func(c *Config) { c.MaildirRoot = ""; c.ExternalIMAPEnabled = true })
	client := audit118Client(t, a)
	_, mb := defaultAdminUserAndMailbox(t, a)
	inbox := reconcileTestFolder(t, a, mb.ID, "Inbox", "inbox")
	trash := reconcileTestFolder(t, a, mb.ID, "Trash", "trash")
	insertExternalIMAPPendingTestAccount(t, a, "late_import", mb.UserID, mb.ID)
	reconcileTestState(t, a, "late_import", "Trash", trash, 1)
	reconcileTestMessage(t, a, mb.ID, inbox, "first")
	reconcileTestMessage(t, a, mb.ID, trash, "second")
	// 模拟选中两封本地邮件后，第一封移入 Trash 时同步器为第二封补上远端映射。
	if _, err := a.db.Exec(`CREATE TRIGGER late_mapping AFTER UPDATE OF folder_id ON messages WHEN NEW.id='mail_first' BEGIN
 INSERT INTO external_imap_messages(account_id,remote_folder,uid_validity,uid,message_id,local_message_id,is_read,is_starred,created_at,updated_at)
 VALUES('late_import','Trash',1,7,'second','mail_second',0,0,'',''); END`); err != nil {
		t.Fatal(err)
	}
	factory := &bulkDeleteBatchingFactory{client: &bulkDeleteBatchingClient{}}
	a.externalIMAP = factory
	var resp struct {
		Updated int
		Failed  []string
	}
	code := client.do("POST", "/api/mail/messages/bulk", map[string]any{"ids": []string{"mail_first", "mail_second"}, "action": "delete"}, &resp)
	if code != 200 || resp.Updated != 1 || len(resp.Failed) != 1 || resp.Failed[0] != "mail_second" || factory.opens != 0 {
		t.Fatalf("status=%d resp=%+v remote opens=%d", code, resp, factory.opens)
	}
	for _, id := range []string{"mail_first", "mail_second"} {
		if got := messageFolderID(t, a, id); got != trash {
			t.Fatalf("%s folder=%q", id, got)
		}
	}
	accounts, err := a.externalIMAPAccountIDsForMessage(t.Context(), "mail_second")
	if err != nil || len(accounts) != 1 || !accounts["late_import"] {
		t.Fatalf("accounts=%v err=%v", accounts, err)
	}
}

func TestBulkActionsRejectTrailingJSONBeforeWriting(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	user, mb := defaultAdminUserAndMailbox(t, a)
	inbox := reconcileTestFolder(t, a, mb.ID, "Inbox", "inbox")
	insertBulkTestMessage(t, a, mb.ID, inbox, "trailing", 9801, false, false)
	for _, tc := range []struct {
		handler http.HandlerFunc
		body    string
	}{
		{a.handleReadAllFolder, fmt.Sprintf(`{"mailboxId":%q,"folder":"Inbox"} {"preview":true}`, mb.ID)},
		{a.handleBulkMessageAction, `{"action":"star","ids":["trailing"]} {`},
	} {
		r := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(tc.body))
		rec := httptest.NewRecorder()
		tc.handler(rec, r.WithContext(context.WithValue(r.Context(), userContextKey, user)))
		if rec.Code != http.StatusBadRequest {
			t.Errorf("body %q status=%d response=%s", tc.body, rec.Code, rec.Body)
		}
	}
	if state, err := a.maildirMessageState(t.Context(), "trailing"); err != nil || state.IsRead || state.IsStarred {
		t.Fatalf("state=%+v err=%v", state, err)
	}
}

func BenchmarkOtherMessageCopies(b *testing.B) {
	a, ctx, mb := benchSeed(b, 5000)
	queries := countMailQueries(b, a)
	b.ReportAllocs()
	for b.Loop() {
		copies, err := a.otherMessageCopies(ctx, mb, "<bench-123@example.test>", "bench-msg-123")
		if err != nil || len(copies) != 0 {
			b.Fatalf("copies=%v err=%v", copies, err)
		}
	}
	b.ReportMetric(float64(queries.Load())/float64(b.N), "queries/op")
}

func TestOtherMessageCopiesUsesMailboxIndex(t *testing.T) {
	a, ctx, mb := benchSeed(t, 500)
	stopTestWorkers(a)
	const mid = "<bench-123@example.test>"
	if _, err := a.db.Exec("UPDATE messages SET message_id=? WHERE id='bench-msg-4'", mid); err != nil {
		t.Fatal(err)
	}
	copies, err := a.otherMessageCopies(ctx, mb, mid, "bench-msg-123")
	if err != nil || len(copies) != 1 || copies[0].ID != "bench-msg-4" {
		t.Fatalf("copies=%v err=%v", copies, err)
	}
	rows, err := a.db.QueryContext(ctx, "EXPLAIN QUERY PLAN "+otherMessageCopiesSQL, mb, mid, "bench-msg-123")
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
	if !strings.Contains(strings.Join(plan, " "), "idx_messages_mailbox_message_id") {
		t.Fatalf("copy lookup plan %v", plan)
	}
}

func TestLocalTrashDeletePreservesChangedSelection(t *testing.T) {
	for _, action := range []string{"clear", "bulk", "single"} {
		t.Run(action, func(t *testing.T) {
			a, mb, trash := seedClearBatch(t, 2)
			ctx := t.Context()
			const id = "bench-msg-0"
			path, err := a.storeAttachmentBytesWithDB(ctx, a.db, id, AttachmentInput{Filename: "keep.txt"}, []byte("keep"))
			if err != nil {
				t.Fatal(err)
			}
			state, err := a.maildirMessageState(ctx, id)
			if err != nil {
				t.Fatal(err)
			}
			unlock := sync.OnceFunc(a.lockMaildirMessage(id))
			defer unlock()
			done := make(chan error, 1)
			user := benchUser(t, a)
			go func() {
				if action == "clear" {
					n, remaining, err := a.clearMessagesInFolder(ctx, mb, trash, "", "", 2)
					if err != nil || n != 1 || remaining != 1 {
						done <- fmt.Errorf("cleared=%d remaining=%d err=%v", n, remaining, err)
						return
					}
				} else {
					ids := []string{id, "bench-msg-1"}
					if action == "single" {
						ids = ids[:1]
					}
					data, _ := json.Marshal(map[string]any{"action": "delete", "ids": ids})
					req := httptest.NewRequest(http.MethodPost, "/api/mail/messages/bulk", bytes.NewReader(data))
					rec := httptest.NewRecorder()
					a.handleBulkMessageAction(rec, req.WithContext(context.WithValue(ctx, userContextKey, user)))
					var result struct {
						Updated int
						Failed  []string
					}
					if err := json.Unmarshal(rec.Body.Bytes(), &result); err != nil || rec.Code != 200 || result.Updated != len(ids)-1 || len(result.Failed) != 1 || result.Failed[0] != id {
						done <- fmt.Errorf("status=%d body=%s", rec.Code, rec.Body)
						return
					}
				}
				done <- nil
			}()
			waitForMaildirLockWaiters(t, a, id, 1)
			if err := a.persistMaildirFlagsLocked(ctx, id, state, state.IsRead, !state.IsStarred); err != nil {
				t.Fatal(err)
			}
			unlock()
			if err := <-done; err != nil {
				t.Error(err)
			}
			if got, err := a.maildirMessageState(ctx, id); err != nil || got.IMAPModSeq <= state.IMAPModSeq || got.IsStarred == state.IsStarred {
				t.Errorf("updated message=%+v err=%v", got, err)
			}
			if data, err := os.ReadFile(path); err != nil || string(data) != "keep" {
				t.Errorf("attachment=%q err=%v", data, err)
			}
		})
	}
}

func TestMailActionsRejectAmbiguousWrites(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	user, mb := defaultAdminUserAndMailbox(t, a)
	trash := reconcileTestFolder(t, a, mb.ID, "Trash", "trash")
	for i, id := range []string{"keep-one", "keep-two"} {
		insertBulkTestMessage(t, a, mb.ID, trash, id, 9810+i, false, false)
	}
	check := func(handler http.HandlerFunc, body string) {
		t.Helper()
		r := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(body))
		rec := httptest.NewRecorder()
		handler(rec, r.WithContext(context.WithValue(r.Context(), userContextKey, user)))
		if rec.Code != http.StatusBadRequest {
			t.Errorf("%s status=%d body=%s", body, rec.Code, rec.Body)
		}
	}
	check(a.handleBulkMessageAction, `{"action":"read","Action":"star","ids":["keep-one"]}`)
	check(a.handleBulkMessageAction, `{"action":"read","ids":["keep-one"],"ids":["keep-two"]}`)
	for _, limit := range []string{`"limit":1,"Limit":2`, `"limit":null`, `"limit":0`, `"limit":-1`} {
		check(a.handleReadAllFolder, fmt.Sprintf(`{"mailboxId":%q,"folder":"Trash",%s}`, mb.ID, limit))
		check(a.handleClearMailFolder, fmt.Sprintf(`{"mailboxId":%q,"folderId":%q,%s}`, mb.ID, trash, limit))
	}
	for _, id := range []string{"keep-one", "keep-two"} {
		if state, err := a.maildirMessageState(t.Context(), id); err != nil || state.IsRead || state.IsStarred {
			t.Errorf("%s state=%+v err=%v", id, state, err)
		}
	}
}

func TestBulkMoveRejectsMappingAddedWhileWaiting(t *testing.T) {
	for _, mode := range []string{"database", "rename", "rebuild", "target-mirror"} {
		t.Run(mode, func(t *testing.T) {
			a, box, inbox, base, _ := maildirCrashFixture(t)
			stopTestWorkers(a)
			user, mb := defaultAdminUserAndMailbox(t, a)
			insertExternalIMAPPendingTestAccount(t, a, "late_move", mb.UserID, box)
			reconcileTestState(t, a, "late_move", "INBOX", inbox, 1)
			archive := reconcileTestFolder(t, a, box, "Archive", "archive")
			if mode == "database" {
				a.updateConfig(func(c *Config) { c.MaildirRoot = "" })
			}
			const id = "mail_waiting"
			reconcileTestMessage(t, a, box, inbox, "waiting")
			if mode == "rename" || mode == "target-mirror" {
				if err := a.writeMessageToNewMaildirFolder(t.Context(), id, inbox); err != nil {
					t.Fatal(err)
				}
			}
			before, err := a.maildirMessageState(t.Context(), id)
			if err != nil {
				t.Fatal(err)
			}
			counters := func() (out [3]int64) {
				if err := a.db.QueryRow("SELECT s.highest_modseq,d.highest_modseq,d.uid_next FROM folders s,folders d WHERE s.id=? AND d.id=?", inbox, archive).Scan(&out[0], &out[1], &out[2]); err != nil {
					t.Fatal(err)
				}
				return
			}
			previous := counters()
			unlock := sync.OnceFunc(a.lockMaildirMessage(id))
			defer unlock()
			done := make(chan *httptest.ResponseRecorder, 1)
			req := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(`{"action":"archive","ids":["mail_waiting"]}`))
			go func() {
				rec := httptest.NewRecorder()
				a.handleBulkMessageAction(rec, req.WithContext(context.WithValue(req.Context(), userContextKey, user)))
				done <- rec
			}()
			waitForMaildirLockWaiters(t, a, id, 1)
			if mode == "target-mirror" {
				// 解析本地目标以后，外部账号把该目录绑定为镜像。
				reconcileTestState(t, a, "late_move", "Archive", archive, 1)
			} else {
				reconcileTestMapping(t, a, "late_move", "INBOX", 1, 5, "waiting")
			}
			unlock()
			rec := <-done
			var resp struct {
				Updated int
				Failed  []string
			}
			if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil || rec.Code != 200 || resp.Updated != 0 || len(resp.Failed) != 1 || resp.Failed[0] != id {
				t.Errorf("response=%d %s", rec.Code, rec.Body)
			}
			if after, err := a.maildirMessageState(t.Context(), id); err != nil || before != after || counters() != previous {
				t.Errorf("before=%+v after=%+v err=%v", before, after, err)
			}
			if before.RawPath != "" {
				if _, err := os.Stat(before.RawPath); err != nil {
					t.Error(err)
				}
			}
			if entries, err := os.ReadDir(filepath.Join(maildirFolderPath(base, "Archive"), "cur")); len(entries) != 0 || err != nil && !os.IsNotExist(err) {
				t.Errorf("target entries=%v err=%v", entries, err)
			}
		})
	}
}

func TestBulkFlagsRecheckSourcesAfterLockWait(t *testing.T) {
	a, first, second, mb := seedMixedThread(t)
	stopTestWorkers(a)
	user := &User{ID: mb.UserID}
	ids := []string{"mail_local", "mail_one", "mail_two"}
	req := httptest.NewRequest(http.MethodPost, "/api/mail/messages/bulk", strings.NewReader(jsonEncode(map[string]any{"action": "unstar", "ids": ids})))
	rec := httptest.NewRecorder()
	unlock := sync.OnceFunc(a.lockMaildirMessage(ids[0]))
	defer unlock()
	done := make(chan struct{})
	go func() {
		defer close(done)
		a.handleBulkMessageAction(rec, req.WithContext(context.WithValue(req.Context(), userContextKey, user)))
	}()
	waitForMaildirLockWaiters(t, a, ids[0], 1)
	// 原本地邮件被接管，单账号邮件分别变成多账号和换绑另一个账号。
	reconcileTestMapping(t, a, first, "INBOX", 1, 10, "local")
	reconcileTestMapping(t, a, second, "INBOX", 1, 11, "one")
	if _, err := a.db.Exec("UPDATE external_imap_messages SET account_id=?,uid=13 WHERE local_message_id='mail_two'", first); err != nil {
		t.Fatal(err)
	}
	unlock()
	<-done
	var result struct {
		Updated int
		Failed  []string
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &result); err != nil || rec.Code != 200 || result.Updated != 0 || len(result.Failed) != len(ids) {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body)
	}
	for _, id := range ids {
		if state, err := a.maildirMessageState(t.Context(), id); err != nil || !state.IsStarred {
			t.Fatalf("%s state=%+v err=%v", id, state, err)
		}
	}
}

func TestBulkFlagsRecheckMappingsBetweenWrites(t *testing.T) {
	a, box, inbox, _, _ := maildirCrashFixture(t)
	stopTestWorkers(a)
	user, mb := defaultAdminUserAndMailbox(t, a)
	insertExternalIMAPPendingTestAccount(t, a, "late_flag", mb.UserID, box)
	reconcileTestState(t, a, "late_flag", "INBOX", inbox, 1)
	ids := []string{"first", "file", "fileless", "last"}
	for i, id := range ids {
		insertBulkTestMessage(t, a, box, inbox, id, 9000+i, false, false)
		if i < 2 {
			if err := a.writeMessageToNewMaildirFolder(t.Context(), id, inbox); err != nil {
				t.Fatal(err)
			}
		}
	}
	path := trackedRawPath(t, a, "file")
	if _, err := a.db.Exec(`CREATE TRIGGER map_during_flag AFTER UPDATE OF is_starred ON messages WHEN NEW.id='first' BEGIN
 INSERT INTO external_imap_messages(account_id,remote_folder,uid_validity,uid,message_id,local_message_id,is_read,is_starred,created_at,updated_at)
 VALUES('late_flag','INBOX',1,7,'file','file',0,0,'',''),('late_flag','INBOX',1,8,'fileless','fileless',0,0,'',''); END`); err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPost, "/api/mail/messages/bulk", strings.NewReader(jsonEncode(map[string]any{"action": "star", "ids": ids})))
	rec := httptest.NewRecorder()
	a.handleBulkMessageAction(rec, req.WithContext(context.WithValue(req.Context(), userContextKey, user)))
	var result struct {
		Updated int
		Failed  []string
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &result); err != nil || rec.Code != 200 || result.Updated != 2 || strings.Join(result.Failed, ",") != "file,fileless" {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body)
	}
	if got := trackedRawPath(t, a, "file"); got != path {
		t.Fatalf("path=%s want %s", got, path)
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatal(err)
	}
	for i, id := range ids {
		if state, err := a.maildirMessageState(t.Context(), id); err != nil || state.IsStarred != (i == 0 || i == 3) {
			t.Fatalf("%s state=%+v err=%v", id, state, err)
		}
	}
}

func TestFolderActionsDistinguishStorageFailuresFromMissingScope(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	user, mb := defaultAdminUserAndMailbox(t, a)
	check := func(handler http.HandlerFunc, field string, want int) {
		t.Helper()
		body := fmt.Sprintf(`{"mailboxId":%q,%s}`, mb.ID, field)
		r := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(body))
		rec := httptest.NewRecorder()
		handler(rec, r.WithContext(context.WithValue(r.Context(), userContextKey, user)))
		if rec.Code != want {
			t.Errorf("%s: status %d, want %d: %s", field, rec.Code, want, rec.Body)
		}
	}
	const folder = `"folder":"Missing"`
	const folderID = `"folderId":"missing"`
	const label = `"labelId":"missing"`
	check(a.handleReadAllFolder, folder, 404)
	check(a.handleReadAllFolder, label, 404)
	check(a.handleClearMailFolder, folderID, 404)
	for _, table := range []string{"mail_labels", "folders", "mailboxes"} {
		if _, err := a.db.Exec("ALTER TABLE " + table + " RENAME TO unavailable_" + table); err != nil {
			t.Fatal(err)
		}
		if table == "mail_labels" {
			check(a.handleReadAllFolder, label, 503)
			continue
		}
		check(a.handleReadAllFolder, folder, 503)
		check(a.handleClearMailFolder, folderID, 503)
	}
}

func TestLocalMutationsRecheckActiveMailboxAfterLockWait(t *testing.T) {
	for _, action := range []string{"clear", "delete", "single", "archive"} {
		t.Run(action, func(t *testing.T) {
			a, mb, trash := seedClearBatch(t, 2)
			user := benchUser(t, a)
			handler := a.handleBulkMessageAction
			body := fmt.Sprintf(`{"ids":["bench-msg-0","bench-msg-1"],"action":%q}`, action)
			if action == "clear" {
				handler = a.handleClearMailFolder
				body = fmt.Sprintf(`{"mailboxId":%q,"folderId":%q}`, mb.ID, trash.ID)
			} else if action == "single" {
				body = `{"ids":["bench-msg-0"],"action":"delete"}`
			}
			req := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(body))
			unlock := sync.OnceFunc(a.lockMaildirMessage("bench-msg-0"))
			defer unlock()
			done := make(chan *httptest.ResponseRecorder, 1)
			go func() {
				rec := httptest.NewRecorder()
				handler(rec, req.WithContext(context.WithValue(req.Context(), userContextKey, user)))
				done <- rec
			}()
			waitForMaildirLockWaiters(t, a, "bench-msg-0", 1)
			disable := "UPDATE mailboxes SET status='disabled' WHERE id=?"
			if action == "clear" || action == "archive" {
				disable = "UPDATE domains SET status='disabled' WHERE id=(SELECT domain_id FROM mailboxes WHERE id=?)"
			}
			if _, err := a.db.Exec(disable, mb.ID); err != nil {
				t.Fatal(err)
			}
			unlock()
			rec := <-done
			var result struct{ Updated, Cleared int }
			if err := json.Unmarshal(rec.Body.Bytes(), &result); err != nil || rec.Code != 200 || result.Updated != 0 || result.Cleared != 0 {
				t.Errorf("response %d %s", rec.Code, rec.Body)
			}
			var n int
			if err := a.db.QueryRow("SELECT COUNT(*) FROM messages WHERE folder_id=?", trash.ID).Scan(&n); err != nil || n != 2 {
				t.Errorf("trash count=%d, want 2, err=%v", n, err)
			}
		})
	}
}

func TestLocalMoveRechecksFolderMembershipAfterLock(t *testing.T) {
	for _, action := range []string{"archive", "delete", "delete folder", "flag only"} {
		t.Run(action, func(t *testing.T) {
			a := newTestApp(t)
			stopTestWorkers(a)
			a.updateConfig(func(c *Config) { c.MaildirRoot = "" })
			user, mb := defaultAdminUserAndMailbox(t, a)
			ctx := context.WithValue(t.Context(), userContextKey, user)
			source := reconcileTestFolder(t, a, mb.ID, "Review", "review")
			inbox := reconcileTestFolder(t, a, mb.ID, "Inbox", "inbox")
			archive := reconcileTestFolder(t, a, mb.ID, "Archive", "archive")
			id := insertPaginationTestMessage(t, a, mb, source, a.now(), false)
			state := func() maildirMessageState {
				t.Helper()
				s, err := a.maildirMessageState(ctx, id)
				if err != nil {
					t.Fatal(err)
				}
				return s
			}
			before := state()
			unlock := sync.OnceFunc(a.lockMaildirMessage(id))
			defer unlock()
			rec := httptest.NewRecorder()
			done := make(chan struct{})
			go func() {
				defer close(done)
				switch action {
				case "delete folder":
					req := httptest.NewRequestWithContext(ctx, http.MethodDelete, "/?mailboxId="+mb.ID, nil)
					a.handleDeleteMailFolder(rec, withChiParam(req, "id", source))
				case "delete":
					req := httptest.NewRequestWithContext(ctx, http.MethodDelete, "/", nil)
					a.handleDeleteMessage(rec, withChiParam(req, "id", id))
				default:
					data, _ := json.Marshal(map[string]any{"action": "archive", "ids": []string{id}})
					a.handleBulkMessageAction(rec, httptest.NewRequestWithContext(ctx, http.MethodPost, "/", bytes.NewReader(data)))
				}
			}()
			waitForMaildirLockWaiters(t, a, id, 1)
			if action == "flag only" {
				if err := a.persistMaildirFlagsLocked(ctx, id, before, before.IsRead, true); err != nil {
					t.Fatal(err)
				}
			} else {
				// Complete two database-only moves while the handler waits for the same message.
				for _, target := range []string{inbox, source} {
					if err := a.commitMaildirPath(ctx, id, state(), target, "", true); err != nil {
						t.Fatal(err)
					}
				}
				if state().IMAPUID == before.IMAPUID {
					t.Fatal("round trip did not allocate a new UID")
				}
			}
			current := state()
			unlock()
			<-done
			if action == "flag only" {
				if got := state(); rec.Code != 200 || got.FolderID != archive || !got.IsStarred {
					t.Fatalf("flag update prevented archive or lost star: %+v, status=%d", got, rec.Code)
				}
				return
			}
			if got := state(); got != current {
				t.Fatalf("stale action changed membership: %+v -> %+v", current, got)
			}
			if action == "archive" {
				var res struct {
					Updated int
					Failed  []string
				}
				if err := json.Unmarshal(rec.Body.Bytes(), &res); err != nil || rec.Code != 200 || res.Updated != 0 || len(res.Failed) != 1 || res.Failed[0] != id {
					t.Fatalf("bulk status=%d result=%+v err=%v", rec.Code, res, err)
				}
			} else if rec.Code != http.StatusConflict {
				t.Fatalf("status=%d, want conflict", rec.Code)
			}
		})
	}
}

func TestFlagWritesRejectChangedVersionsBetweenGroups(t *testing.T) {
	for _, action := range []string{"bulk star", "read all"} {
		t.Run(action, func(t *testing.T) {
			a, box, inbox, _, _ := maildirCrashFixture(t)
			stopTestWorkers(a)
			user, _ := defaultAdminUserAndMailbox(t, a)
			ctx := t.Context()
			ids := []string{"first", "file", "moved", "edited", "last"}
			for i, id := range ids {
				insertBulkTestMessage(t, a, box, inbox, id, 500+i, false, false)
				if i < 2 {
					if err := a.writeMessageToNewMaildirFolder(ctx, id, inbox); err != nil {
						t.Fatal(err)
					}
				}
			}
			path := trackedRawPath(t, a, "file")
			// Simulate another writer after the locked snapshot. The file and
			// one fileless message have new versions but unchanged flag bits.
			if _, err := a.db.Exec(`CREATE TRIGGER change_later_versions AFTER UPDATE OF is_starred,is_read ON messages WHEN NEW.id='first' BEGIN
 UPDATE folders SET highest_modseq=highest_modseq+2 WHERE id=NEW.folder_id;
 UPDATE messages SET imap_uid=imap_uid+500 WHERE id='moved';
 UPDATE messages SET imap_modseq=(SELECT highest_modseq FROM folders WHERE id=NEW.folder_id)-(id='file') WHERE id IN ('file','edited'); END`); err != nil {
				t.Fatal(err)
			}
			if action == "bulk star" {
				data := jsonEncode(map[string]any{"action": "star", "ids": ids})
				req := httptest.NewRequestWithContext(context.WithValue(ctx, userContextKey, user), http.MethodPost, "/", strings.NewReader(data))
				rec := httptest.NewRecorder()
				a.handleBulkMessageAction(rec, req)
				var result struct {
					Updated int
					Failed  []string
				}
				if err := json.Unmarshal(rec.Body.Bytes(), &result); err != nil || rec.Code != 200 || result.Updated != 2 || strings.Join(result.Failed, ",") != "file,moved,edited" {
					t.Errorf("status=%d result=%+v err=%v", rec.Code, result, err)
				}
			} else if updated, err := a.markFolderMessagesRead(ctx, unreadFolderScope(box, inbox), ids); err != nil || strings.Join(updated, ",") != "first,last" {
				t.Errorf("updated=%v err=%v", updated, err)
			}
			for _, id := range ids {
				state, err := a.maildirMessageState(ctx, id)
				changed := id == "first" || id == "last"
				if err != nil || state.IsStarred != (changed && action == "bulk star") || state.IsRead != (changed && action == "read all") {
					t.Errorf("id=%s read=%v starred=%v err=%v", id, state.IsRead, state.IsStarred, err)
				}
			}
			if got := trackedRawPath(t, a, "file"); got != path {
				t.Error("stale flag update changed the stored path")
			}
			if _, err := os.Stat(path); err != nil {
				t.Error("original Maildir file missing after stale flag update")
			}
		})
	}
}

func TestPermanentDeletePreservesReboundRemoteUIDs(t *testing.T) {
	for _, action := range []string{"single", "bulk", "clear"} {
		t.Run(action, func(t *testing.T) {
			a := newTestApp(t)
			stopTestWorkers(a)
			a.updateConfig(func(c *Config) { c.ExternalIMAPEnabled = true })
			client := audit118Client(t, a)
			_, mb := defaultAdminUserAndMailbox(t, a)
			const account, id = "remote_rebind", "mail_rebound"
			insertExternalIMAPPendingTestAccount(t, a, account, mb.UserID, mb.ID)
			trash := reconcileTestFolder(t, a, mb.ID, "外部 · Test · Trash", "trash")
			reconcileTestState(t, a, account, "Trash", trash, 1)
			reconcileTestMessage(t, a, mb.ID, trash, "rebound")
			reconcileTestMapping(t, a, account, "Trash", 1, 7, "rebound")
			a.saveExternalIMAPFolderSnapshot(t.Context(), account, []externalIMAPRemoteFolder{{Name: "Trash", Role: "Trash"}})
			factory := &bulkDeleteBatchingFactory{client: &bulkDeleteBatchingClient{}}
			a.externalIMAP = factory
			unlock := sync.OnceFunc(a.lockMaildirMessage(id))
			defer unlock()
			done := make(chan int, 1)
			var result struct {
				Updated, Cleared, Remaining int
				Failed                      []string
			}
			go func() {
				switch action {
				case "single":
					done <- client.do("DELETE", "/api/mail/messages/"+id, nil, nil)
				case "bulk":
					done <- client.do("POST", "/api/mail/messages/bulk", map[string]any{"ids": []string{id}, "action": "delete"}, &result)
				case "clear":
					done <- client.do("POST", "/api/mail/clear-folder", map[string]string{"mailboxId": mb.ID, "externalAccountId": account, "remoteFolder": "Trash"}, &result)
				}
			}()
			// Remote deletion has returned. Reconciliation can change the mapping without the message lock.
			waitForMaildirLockWaiters(t, a, id, 1)
			switch action {
			case "single":
				if _, err := a.db.Exec("UPDATE external_imap_messages SET uid=8 WHERE local_message_id=?", id); err != nil {
					t.Fatal(err)
				}
			case "bulk":
				if _, err := a.db.Exec("UPDATE external_imap_messages SET uid_validity=2 WHERE local_message_id=?", id); err != nil {
					t.Fatal(err)
				}
			case "clear":
				reconcileTestMapping(t, a, account, "Trash", 1, 8, "rebound")
			}
			unlock()
			code := <-done
			if factory.opens != 1 || action != "single" && fmt.Sprint(factory.client.deleteAll) != "[[7]]" {
				t.Fatalf("remote opens=%d deletes=%v", factory.opens, factory.client.deleteAll)
			}
			switch action {
			case "single":
				if code != 409 {
					t.Errorf("status=%d", code)
				}
			case "bulk":
				if code != 200 || result.Updated != 0 || len(result.Failed) != 1 || result.Failed[0] != id {
					t.Errorf("status=%d result=%+v", code, result)
				}
			case "clear":
				if code != 200 || result.Cleared != 0 || result.Remaining != 1 {
					t.Errorf("status=%d result=%+v", code, result)
				}
			}
			var kept, tombstones int
			err := a.db.QueryRow(`SELECT COUNT(*),(SELECT COUNT(*) FROM external_imap_deleted_messages WHERE account_id=?)
    FROM messages m JOIN external_imap_messages em ON em.local_message_id=m.id WHERE m.id=? AND m.folder_id=? AND (em.uid=8 OR em.uid_validity=2)`, account, id, trash).Scan(&kept, &tombstones)
			if err != nil || kept != 1 || tombstones != 0 {
				t.Fatalf("kept=%d tombstones=%d err=%v", kept, tombstones, err)
			}
		})
	}
}
