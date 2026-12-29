package app

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
)

func TestMailStatsCountsOneInterceptedMessageAcrossReasons(t *testing.T) {
	a := newTestApp(t)
	user, mailbox := defaultAdminUserAndMailbox(t, a)
	ctx := t.Context()
	const sender = "blocked@example.test"
	if _, err := a.db.ExecContext(ctx, `INSERT INTO blocked_senders(id,user_id,mailbox_id,email,created_at,updated_at)
 VALUES('blocked-sender',?,?,?,'','')`, user.ID, mailbox.ID, sender); err != nil {
		t.Fatal(err)
	}
	inbox, err := a.ensureFolder(ctx, mailbox.ID, "Inbox")
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "message.eml")
	raw := fmt.Sprintf("From: %s\r\nTo: %s\r\nMessage-ID: <overlap@example.test>\r\nX-Spam-Status: Yes, score=8 required=6\r\n\r\nBody", sender, mailbox.Address)
	if err := os.WriteFile(path, []byte(raw), 0o600); err != nil {
		t.Fatal(err)
	}
	imported, _, err := a.syncMaildirFile(ctx, maildirMailbox{ID: mailbox.ID, Address: mailbox.Address}, maildirFolder{ID: inbox, Name: "Inbox"}, path)
	if err != nil || !imported {
		t.Fatalf("imported=%v err=%v", imported, err)
	}
	var messageID string
	if err := a.db.QueryRowContext(ctx, `SELECT id FROM messages WHERE message_id='<overlap@example.test>'`).Scan(&messageID); err != nil {
		t.Fatal(err)
	}
	for _, reason := range []string{spamReasonBlockedSender, spamReasonRspamd} {
		var count int
		if err := a.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM spam_interceptions WHERE message_id=? AND reason=?`, messageID, reason).Scan(&count); err != nil || count != 1 {
			t.Fatalf("reason=%s rows=%d err=%v", reason, count, err)
		}
	}
	assertCount := func(stage string) {
		t.Helper()
		for _, scope := range []string{"", "?mailboxId=" + mailbox.ID} {
			rec := httptest.NewRecorder()
			a.handleMailStats(rec, benchHandlerReq(t, user, "/api/me/stats"+scope))
			var out MailStats
			if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil || rec.Code != http.StatusOK || out.AutoSpamCount != 1 {
				t.Errorf("%s scope=%q status=%d autoSpamCount=%d want=1 err=%v", stage, scope, rec.Code, out.AutoSpamCount, err)
			}
		}
	}
	assertCount("after import")
	if _, err := a.db.ExecContext(ctx, `DELETE FROM messages WHERE id=?`, messageID); err != nil {
		t.Fatal(err)
	}
	assertCount("after deleting message")
}

// 数据统计页的「垃圾拦截」计数：只算真正被搬进垃圾邮件的拦截，
// 明细行独立于邮件存在，邮件后来被清空/删除也不减。
func TestSpamInterceptionCountsInMailStats(t *testing.T) {
	a := newTestApp(t)
	user, mailbox := defaultAdminUserAndMailbox(t, a)
	ctx := context.Background()
	accountID, inboxMirror, spamMirror := seedMirrorAccount(t, a, user.ID, mailbox.ID)

	blocked := insertExternalMappedMessage(t, a, mailbox.ID, inboxMirror, accountID, "INBOX", "blocked-import")
	a.moveBlockedMessageToSpam(ctx, blocked, mailbox.ID)
	if got := messageFolderID(t, a, blocked); got != spamMirror {
		t.Fatalf("blocked import moved to %q, want mirror spam %q", got, spamMirror)
	}

	var reason, fromAddr string
	if err := a.db.QueryRowContext(ctx, `SELECT reason,from_addr FROM spam_interceptions WHERE mailbox_id=?`, mailbox.ID).Scan(&reason, &fromAddr); err != nil {
		t.Fatalf("spam interception row missing: %v", err)
	}
	if reason != spamReasonBlockedSender {
		t.Fatalf("reason=%q, want %q", reason, spamReasonBlockedSender)
	}
	if fromAddr == "" {
		t.Fatal("spam interception did not record the sender address")
	}

	stats := func(query string) MailStats {
		t.Helper()
		rec := httptest.NewRecorder()
		req := benchHandlerReq(t, user, "/api/me/stats"+query)
		a.handleMailStats(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("stats status=%d body=%s", rec.Code, rec.Body.String())
		}
		var out MailStats
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatalf("decode stats: %v", err)
		}
		return out
	}
	if got := stats("?mailboxId=" + mailbox.ID).AutoSpamCount; got != 1 {
		t.Fatalf("single mailbox autoSpamCount=%d, want 1", got)
	}
	if got := stats("").AutoSpamCount; got != 1 {
		t.Fatalf("user-wide autoSpamCount=%d, want 1", got)
	}

	// 邮件被删掉之后次数还在：杂项统计不该因为清理垃圾箱而回落。
	if _, err := a.db.ExecContext(ctx, `DELETE FROM messages WHERE id=?`, blocked); err != nil {
		t.Fatalf("delete message: %v", err)
	}
	if got := stats("?mailboxId=" + mailbox.ID).AutoSpamCount; got != 1 {
		t.Fatalf("autoSpamCount after message delete=%d, want 1", got)
	}
}
