package app

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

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
