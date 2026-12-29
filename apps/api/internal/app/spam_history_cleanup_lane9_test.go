package app

import (
	"fmt"
	"net/http"
	"os"
	"testing"
)

func TestLane9HistoricalSpamStatsAcrossCleanupAndRestart(t *testing.T) {
	legacy := newTestApp(t)
	stopTestWorkers(legacy)
	ctx := t.Context()
	legacy.updateConfig(func(cfg *Config) { cfg.MaildirRoot = t.TempDir() })
	cfg := *legacy.config()
	setup, admin := testServerClient(t, legacy)
	_, primary := defaultAdminUserAndMailbox(t, legacy)
	secondary := createTestMailbox(t, admin, primary.DomainID, "secondary-review", "Secondary", "", map[string]any{"userId": primary.UserID})
	password := newID("fixture") + "Aa7!"
	foreign := createTestMailbox(t, admin, primary.DomainID, "separate-review", "Separate", password, nil)
	// Provisioning can seed an Inbox welcome message. Track it as baseline mail.
	baseline := func(box Mailbox) int64 {
		t.Helper()
		var n int64
		if err := legacy.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM messages WHERE mailbox_id=?", box.ID).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	basePrimary, baseSecondary, baseForeign := baseline(*primary), baseline(secondary), baseline(foreign)

	seed := func(box Mailbox, folder, label, header, body string) (string, string) {
		t.Helper()
		folderID, err := legacy.ensureFolder(ctx, box.ID, folder)
		if err != nil {
			t.Fatal(err)
		}
		mid := "<" + label + "@example.test>"
		id := insertRawMessageForTest(t, legacy, box.ID, folderID, box.Address, mid, body)
		raw := fmt.Sprintf("From: sender@example.test\r\nTo: %s\r\nMessage-ID: %s\r\nSubject: %s\r\n%s\r\n%s\r\n", box.Address, mid, label, header, body)
		if err := legacy.writeRawMessageToMaildir(ctx, id, []byte(raw), false); err != nil {
			t.Fatal(err)
		}
		return id, trackedRawPath(t, legacy, id)
	}
	const verdict = "X-Spam-Status: Yes, score=9 required=6\r\n"
	judged, judgedPath := seed(*primary, "Spam", "historical", verdict, "Automatically filed")
	manual, manualPath := seed(*primary, "Spam", "manual", "", "X-Spam-Status: Yes, quoted in the body")
	_, inboxPath := seed(*primary, "Inbox", "inbox", verdict, "Still in Inbox")
	prior, secondaryPath := seed(secondary, "Spam", "already-counted", verdict, "Already recorded")
	_, foreignPath := seed(foreign, "Spam", "another-owner", verdict, "Separate account")

	// Recreate the upgrade boundary with two historical receipts for one verdict.
	if _, err := legacy.db.ExecContext(ctx, "DROP INDEX idx_spam_interceptions_message_reason"); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"original-verdict", "duplicate-verdict"} {
		if _, err := legacy.db.ExecContext(ctx, "INSERT INTO spam_interceptions(id,user_id,mailbox_id,message_id,from_addr,reason,created_at) VALUES(?,?,?,?,?,?,?)", id, secondary.UserID, secondary.ID, prior, "sender@example.test", spamReasonRspamd, messageTimestamp(legacy.now())); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := legacy.db.ExecContext(ctx, "UPDATE system_settings SET value='v1' WHERE key=?", spamVerdictBackfillMarker); err != nil {
		t.Fatal(err)
	}
	setup.Close()
	if err := legacy.Close(); err != nil {
		t.Fatal(err)
	}

	type totals struct{ messages, spamFolder, verdicts int64 }
	checkStats := func(client *testClient, boxID string, want totals) {
		t.Helper()
		path := "/api/me/stats"
		if boxID != "" {
			path += "?mailboxId=" + boxID
		}
		var stats MailStats
		if code := client.do(http.MethodGet, path, nil, &stats); code != http.StatusOK {
			t.Fatalf("stats for %q: status=%d", boxID, code)
		}
		got := totals{messages: stats.TotalMessages, verdicts: stats.AutoSpamCount}
		for _, f := range stats.ByFolder {
			if f.Role == "spam" {
				got.spamFolder += f.Count
			}
		}
		if got != want {
			t.Fatalf("stats for %q: got %+v, want %+v", boxID, got, want)
		}
	}
	withRestart := func(check func(*App, *testClient, *testClient)) {
		t.Helper()
		a, err := New(cfg, legacy.log)
		if err != nil {
			t.Fatal(err)
		}
		defer func() {
			if err := a.Close(); err != nil {
				t.Error(err)
			}
		}()
		stopTestWorkers(a)
		server, owner := testServerClient(t, a)
		defer server.Close()
		check(a, owner, loginAs(t, server, foreign.Address, password))
	}
	cleanup := func(client *testClient, boxID string, status int, want int64) {
		t.Helper()
		var receipt struct {
			OK       bool
			Affected int64
		}
		got := client.do(http.MethodPost, "/api/me/cleanup", map[string]string{"mailboxId": boxID, "target": "empty-spam"}, &receipt)
		if got != status || (status == http.StatusOK && (!receipt.OK || receipt.Affected != want)) {
			t.Fatalf("cleanup %q: status=%d receipt=%+v, want status=%d affected=%d", boxID, got, receipt, status, want)
		}
	}

	withRestart(func(_ *App, owner, other *testClient) {
		checkStats(owner, primary.ID, totals{basePrimary + 3, 2, 1})
		checkStats(owner, secondary.ID, totals{baseSecondary + 1, 1, 1})
		checkStats(owner, "", totals{basePrimary + baseSecondary + 4, 3, 2})
		checkStats(other, "", totals{baseForeign + 1, 1, 1})
		if code := other.do(http.MethodGet, "/api/me/stats?mailboxId="+primary.ID, nil, nil); code != http.StatusNotFound {
			t.Fatalf("foreign mailbox statistics: status=%d", code)
		}
		cleanup(other, primary.ID, http.StatusNotFound, 0)
		cleanup(owner, primary.ID, http.StatusOK, 2)
		for _, id := range []string{judged, manual} {
			if code := owner.do(http.MethodGet, "/api/mail/messages/"+id+"?markRead=0", nil, nil); code != http.StatusNotFound {
				t.Fatalf("cleared message %q: status=%d", id, code)
			}
		}
		for _, path := range []string{judgedPath, manualPath} {
			if _, err := os.Stat(path); !os.IsNotExist(err) {
				t.Fatalf("maildir cleanup left a raw message: %v", err)
			}
		}
		checkStats(owner, primary.ID, totals{basePrimary + 1, 0, 1})
	})

	withRestart(func(a *App, owner, other *testClient) {
		cleanup(owner, primary.ID, http.StatusOK, 0)
		checkStats(owner, primary.ID, totals{basePrimary + 1, 0, 1})
		checkStats(owner, secondary.ID, totals{baseSecondary + 1, 1, 1})
		checkStats(owner, "", totals{basePrimary + baseSecondary + 2, 1, 2})
		checkStats(other, foreign.ID, totals{baseForeign + 1, 1, 1})
		for _, path := range []string{inboxPath, secondaryPath, foreignPath} {
			if _, err := os.Stat(path); err != nil {
				t.Fatalf("unaffected raw message missing: %v", err)
			}
		}
		var id, marker string
		if err := a.db.QueryRowContext(ctx, "SELECT id FROM spam_interceptions WHERE message_id=? AND reason=?", prior, spamReasonRspamd).Scan(&id); err != nil || id != "original-verdict" {
			t.Fatalf("original historical receipt not preserved: id=%q err=%v", id, err)
		}
		if err := a.db.QueryRowContext(ctx, "SELECT value FROM system_settings WHERE key=?", spamVerdictBackfillMarker).Scan(&marker); err != nil || marker != spamVerdictBackfillVersion {
			t.Fatalf("completion marker=%q err=%v", marker, err)
		}
	})
}
