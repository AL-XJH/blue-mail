package app

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"
)

func TestInsertMessageStoresReceivedAtUTC(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	_, mailbox := defaultAdminUserAndMailbox(t, a)
	folderID, err := a.ensureFolder(context.Background(), mailbox.ID, "TZWrite")
	if err != nil {
		t.Fatal(err)
	}
	cst := time.FixedZone("CST", 8*3600)
	received := time.Date(2026, 11, 29, 18, 0, 0, 0, cst)
	id, err := a.insertMessage(context.Background(), storedMessage{
		MailboxID:  mailbox.ID,
		FolderID:   folderID,
		MessageUID: newID("uid"),
		MessageID:  "<tz-write@example.test>",
		Subject:    "tz write",
		From:       "sender@example.test",
		To:         []string{mailbox.Address},
		SentAt:     received,
		ReceivedAt: received,
		Snippet:    "tz",
		BodyText:   "tz",
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	var stored string
	if err := a.db.QueryRow(`SELECT received_at FROM messages WHERE id=?`, id).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	if !strings.HasSuffix(stored, "Z") {
		t.Fatalf("received_at = %q, want UTC (Z suffix)", stored)
	}
	parsed, err := time.Parse(time.RFC3339Nano, stored)
	if err != nil || !parsed.Equal(received) {
		t.Fatalf("received_at = %q parses %v err=%v, want instant %v", stored, parsed, err, received)
	}
}

// Legacy external-IMAP rows stored INTERNALDATE verbatim ("...+08:00"). Because the
// list cursor compares received_at as text, those rows made page 2 skip every mail
// in the offset window. The migration must rewrite them before pagination runs.
func TestMailMessageListPaginatesAfterLegacyOffsetMigration(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	server := httptest.NewServer(a.Router())
	t.Cleanup(server.Close)
	client := &testClient{t: t, server: server}
	if code := client.do("POST", "/api/auth/login", map[string]string{"email": "admin@blue-mail.local", "password": "ChangeMe123!"}, nil); code != http.StatusOK {
		t.Fatalf("login code=%d", code)
	}
	_, mailbox := defaultAdminUserAndMailbox(t, a)
	folderID, err := a.ensureFolder(context.Background(), mailbox.ID, "LegacyTZ")
	if err != nil {
		t.Fatal(err)
	}
	base := time.Date(2026, 11, 29, 10, 0, 0, 0, time.UTC)
	cst := time.FixedZone("CST", 8*3600)
	ids := make([]string, 0, 35)
	for i := 0; i < 35; i++ {
		received := base.Add(-time.Duration(i) * time.Minute)
		id := insertPaginationTestMessage(t, a, mailbox, folderID, received, false)
		if _, err := a.db.Exec(`UPDATE messages SET received_at=? WHERE id=?`, received.In(cst).Format(time.RFC3339Nano), id); err != nil {
			t.Fatal(err)
		}
		ids = append(ids, id)
	}
	// The startup migration ran on an empty table and set the marker; clear it so
	// this call scans the rows we just planted, exactly like an upgrade would.
	if _, err := a.db.Exec(`DELETE FROM system_settings WHERE key='messageReceivedAtUTC'`); err != nil {
		t.Fatal(err)
	}
	if err := a.migrateMessageReceivedAtUTC(context.Background()); err != nil {
		t.Fatal(err)
	}
	var remaining int
	if err := a.db.QueryRow(`SELECT COUNT(*) FROM messages WHERE folder_id=? AND received_at NOT LIKE '%Z'`, folderID).Scan(&remaining); err != nil {
		t.Fatal(err)
	}
	if remaining != 0 {
		t.Fatalf("non-UTC rows after migration = %d, want 0", remaining)
	}

	first := getMailMessagePage(t, client, "/api/mail/messages?folder=LegacyTZ")
	assertMailMessageIDs(t, first.Items, ids[:mailMessagesPageSize])
	second := getMailMessagePage(t, client, "/api/mail/messages?folder=LegacyTZ&cursor="+url.QueryEscape(first.NextCursor))
	assertMailMessageIDs(t, second.Items, ids[mailMessagesPageSize:])
	if second.NextCursor != "" {
		t.Fatalf("second page nextCursor=%q, want empty", second.NextCursor)
	}
}
