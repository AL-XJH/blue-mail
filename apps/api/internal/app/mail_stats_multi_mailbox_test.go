package app

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

// 空邮箱不能额外计数。两个邮箱都有邮件时，同名同角色文件夹只返回一行。
func TestMailStatsMultiMailboxIgnoresEmptyMailboxPlaceholder(t *testing.T) {
	a, ctx, mailboxID := invariantFixture(t)
	insertInboxMessage(t, a, ctx, mailboxID, "<multi-1@example.test>", false)
	insertInboxMessage(t, a, ctx, mailboxID, "<multi-2@example.test>", true)

	var ownerID, domainID string
	if err := a.db.QueryRowContext(ctx, `SELECT user_id, domain_id FROM mailboxes WHERE id=?`, mailboxID).Scan(&ownerID, &domainID); err != nil {
		t.Fatal(err)
	}
	var baseline, baselineUnread int64
	if err := a.db.QueryRowContext(ctx, `SELECT COUNT(*), COALESCE(SUM(CASE WHEN is_read=0 THEN 1 ELSE 0 END),0) FROM messages WHERE mailbox_id=?`, mailboxID).Scan(&baseline, &baselineUnread); err != nil {
		t.Fatal(err)
	}
	// 同一用户下的第二个邮箱，一封邮件都没有。
	now := a.now().UTC().Format(time.RFC3339Nano)
	if _, err := a.db.ExecContext(ctx, `INSERT INTO mailboxes(id,user_id,domain_id,local_part,address,display_name,password_hash,quota_mb,status,created_at,updated_at)
		VALUES(?,?,?,?,?,?,?,?,?,?,?)`, "mbx_stats_empty", ownerID, domainID, "empty-stats", "empty-stats@example.test", "empty", "hash", 1024, "active", now, now); err != nil {
		t.Fatal(err)
	}

	user := &User{ID: ownerID}
	call := func(handler http.HandlerFunc, target string, out any) {
		req := httptest.NewRequest(http.MethodGet, target, nil)
		req = req.WithContext(context.WithValue(req.Context(), userContextKey, user))
		rec := httptest.NewRecorder()
		handler(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("%s: status=%d body=%s", target, rec.Code, rec.Body.String())
		}
		if err := json.Unmarshal(rec.Body.Bytes(), out); err != nil {
			t.Fatalf("%s: %v", target, err)
		}
	}

	var full MailStats
	call(a.handleMailStats, "/api/me/stats", &full)
	var summary MailStatsSummary
	call(a.handleMailStatsSummary, "/api/me/stats/summary", &summary)

	if full.TotalMessages != baseline {
		t.Fatalf("multi-mailbox totalMessages=%d, want %d (the empty mailbox must not add a placeholder message)", full.TotalMessages, baseline)
	}
	if summary.TotalMessages != baseline {
		t.Fatalf("summary totalMessages=%d, want %d", summary.TotalMessages, baseline)
	}
	if full.TotalMessages != summary.TotalMessages {
		t.Fatalf("stats total=%d vs summary total=%d", full.TotalMessages, summary.TotalMessages)
	}
	if full.UnreadMessages != baselineUnread || summary.UnreadMessages != baselineUnread {
		t.Fatalf("unread stats=%d summary=%d, want %d", full.UnreadMessages, summary.UnreadMessages, baselineUnread)
	}

	id, _, _ := insertInboxMessage(t, a, ctx, "mbx_stats_empty", "<multi-3@example.test>", false)
	if _, err := a.db.ExecContext(ctx, "UPDATE messages SET is_starred=1 WHERE id=?", id); err != nil {
		t.Fatal(err)
	}
	for _, query := range []string{"", "?mailboxId=mbx_stats_empty"} {
		var detail MailStats
		var totals MailStatsSummary
		call(a.handleMailStats, "/api/me/stats"+query, &detail)
		call(a.handleMailStatsSummary, "/api/me/stats/summary"+query, &totals)
		want := MailStatsFolderCount{Folder: "Inbox", Role: "inbox"}
		if err := a.db.QueryRowContext(ctx, `SELECT COUNT(*),SUM(1-is_read),SUM(size_bytes) FROM messages
			WHERE (mailbox_id='mbx_stats_empty' OR (?='' AND mailbox_id=?)) AND folder_id IN (SELECT id FROM folders WHERE role='inbox')`,
			query, mailboxID).Scan(&want.Count, &want.Unread, &want.Bytes); err != nil {
			t.Fatal(err)
		}
		var inboxes []MailStatsFolderCount
		for _, folder := range detail.ByFolder {
			if folder.Role == "inbox" {
				inboxes = append(inboxes, folder)
			}
		}
		if len(inboxes) != 1 || inboxes[0] != want {
			t.Fatalf("scope %q: inboxes=%+v, want one %+v", query, inboxes, want)
		}
		if detail.TotalMessages != totals.TotalMessages || detail.UnreadMessages != totals.UnreadMessages ||
			detail.StorageBytes != totals.StorageBytes || detail.StarredMessages != totals.StarredMessages || totals.StarredMessages != 1 {
			t.Fatalf("scope %q: detail=%+v, summary=%+v", query, detail, totals)
		}
	}
}
