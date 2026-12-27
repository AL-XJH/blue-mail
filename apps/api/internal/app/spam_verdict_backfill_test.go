package app

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

func TestSpamVerdictBackfillRetriesUnreadableMessage(t *testing.T) {
	a := newTestApp(t)
	ctx := context.Background()
	_, mailbox := defaultAdminUserAndMailbox(t, a)
	folderID, err := a.ensureFolder(ctx, mailbox.ID, "Spam")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a.db.ExecContext(ctx, `UPDATE folders SET role='spam' WHERE id=?`, folderID); err != nil {
		t.Fatal(err)
	}
	if _, err := a.db.ExecContext(ctx, `DELETE FROM system_settings WHERE key=?`, spamVerdictBackfillMarker); err != nil {
		t.Fatal(err)
	}

	messageID := "mail_spam_backfill_retry"
	missingUntilFixed := t.TempDir() // Opening a directory as a message returns a read error.
	now := messageTimestamp(a.now().UTC())
	if _, err := a.db.ExecContext(ctx, `INSERT INTO messages(id,mailbox_id,folder_id,recipient_addr,message_uid,message_id,subject,from_addr,to_addrs,sent_at,received_at,snippet,body_text,body_html,raw_path,created_at,updated_at)
		VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`, messageID, mailbox.ID, folderID, mailbox.Address, newID("uid"), "<spam-backfill@example.test>", "spam", "sender@example.test", `[]`, now, now, "", "", "", missingUntilFixed, now, now); err != nil {
		t.Fatal(err)
	}
	if err := a.backfillSpamVerdicts(ctx); err == nil {
		t.Fatal("backfill accepted an unreadable message and wrote its completion marker")
	}
	var markerCount int
	if err := a.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM system_settings WHERE key=?`, spamVerdictBackfillMarker).Scan(&markerCount); err != nil {
		t.Fatal(err)
	}
	if markerCount != 0 {
		t.Fatal("backfill completion marker was written despite a read error")
	}

	path := filepath.Join(t.TempDir(), "message.eml")
	contents := fmt.Sprintf("X-Spam-Status: Yes, score=8 required=6\r\nFrom: sender@example.test\r\n\r\n%s", string(make([]byte, 8<<20)))
	if err := os.WriteFile(path, []byte(contents), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := a.db.ExecContext(ctx, `UPDATE messages SET raw_path=? WHERE id=?`, path, messageID); err != nil {
		t.Fatal(err)
	}
	if err := a.backfillSpamVerdicts(ctx); err != nil {
		t.Fatalf("backfill after restoring the message: %v", err)
	}
	var interceptions int
	if err := a.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM spam_interceptions WHERE message_id=? AND reason=?`, messageID, spamReasonRspamd).Scan(&interceptions); err != nil {
		t.Fatal(err)
	}
	if interceptions != 1 {
		t.Fatalf("recorded spam interceptions=%d, want 1", interceptions)
	}
	if err := a.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM system_settings WHERE key=? AND value=?`, spamVerdictBackfillMarker, spamVerdictBackfillVersion).Scan(&markerCount); err != nil {
		t.Fatal(err)
	}
	if markerCount != 1 {
		t.Fatal("backfill completion marker was not written after success")
	}
}

func seedSpamBackfill(tb testing.TB, a *App, n int) {
	tb.Helper()
	var mb string
	if err := a.db.QueryRow("SELECT id FROM mailboxes LIMIT 1").Scan(&mb); err != nil {
		tb.Fatal(err)
	}
	folder, err := a.ensureFolder(tb.Context(), mb, "Spam")
	if err != nil {
		tb.Fatal(err)
	}
	dir := tb.TempDir()
	for i := 1; i <= n; i++ {
		path := filepath.Join(dir, fmt.Sprintf("spam-%d", i))
		if err := os.WriteFile(path, []byte("X-Spam-Status: Yes, score=8 required=6\r\n\r\nbody"), 0600); err != nil {
			tb.Fatal(err)
		}
	}
	if _, err := a.db.Exec(`WITH RECURSIVE seq(i) AS (VALUES(1) UNION ALL SELECT i+1 FROM seq WHERE i<?)
 INSERT INTO messages(id,mailbox_id,folder_id,recipient_addr,message_uid,message_id,subject,from_addr,to_addrs,sent_at,received_at,snippet,body_text,body_html,raw_path,created_at,updated_at)
 SELECT 'spam-'||i,?,?,'admin@blue-mail.local','uid-'||i,'mid-'||i,'spam','sender-'||i,'[]','2026','2026','','','',?||i,'2026','2026' FROM seq`, n, mb, folder, filepath.Join(dir, "spam-")); err != nil {
		tb.Fatal(err)
	}
	if _, err := a.db.Exec("DELETE FROM system_settings WHERE key=?", spamVerdictBackfillMarker); err != nil {
		tb.Fatal(err)
	}
}

func BenchmarkSpamVerdictBackfill(b *testing.B) {
	a := benchNewApp(b)
	calls := countDeliverySQL(b, a)
	seedSpamBackfill(b, a, 500)
	var total int64
	for b.Loop() {
		b.StopTimer()
		if _, err := a.db.Exec("DELETE FROM spam_interceptions; DELETE FROM system_settings WHERE key='spamVerdictBackfill'"); err != nil {
			b.Fatal(err)
		}
		calls.Store(0)
		b.StartTimer()
		if err := a.backfillSpamVerdicts(b.Context()); err != nil {
			b.Fatal(err)
		}
		total += calls.Load()
	}
	b.ReportMetric(float64(total)/float64(b.N), "sql/op")
	var n int
	if err := a.db.QueryRow("SELECT COUNT(*) FROM spam_interceptions").Scan(&n); err != nil || n != 500 {
		b.Fatalf("spam=%d err=%v", n, err)
	}
}

func TestSpamVerdictBackfillBatchesAndSkipsRecorded(t *testing.T) {
	a := newTestApp(t)
	calls := countDeliverySQL(t, a)
	seedSpamBackfill(t, a, 503)
	if _, err := a.db.Exec("UPDATE messages SET raw_path=? WHERE id='spam-2'", t.TempDir()); err != nil {
		t.Fatal(err)
	}
	calls.Store(0)
	if err := a.backfillSpamVerdicts(t.Context()); err == nil {
		t.Fatal("expected read error")
	}
	if n := calls.Load(); n > 6 {
		t.Fatalf("SQL calls=%d", n)
	}
	var n int
	if err := a.db.QueryRow(`SELECT COUNT(*) FROM spam_interceptions s JOIN messages m ON s.message_id=m.id JOIN mailboxes mb ON m.mailbox_id=mb.id
 WHERE s.mailbox_id=m.mailbox_id AND s.user_id=mb.user_id AND s.from_addr=m.from_addr AND s.reason=?`, spamReasonRspamd).Scan(&n); err != nil || n != 502 {
		t.Fatalf("recorded=%d err=%v", n, err)
	}
	// 已成功的行即使原文后来不可读，也不应阻塞剩余记录的回填。
	if _, err := a.db.Exec("UPDATE messages SET raw_path=? WHERE id='spam-1'", t.TempDir()); err != nil {
		t.Fatal(err)
	}
	if _, err := a.db.Exec("UPDATE messages SET raw_path='' WHERE id='spam-2'"); err != nil {
		t.Fatal(err)
	}
	calls.Store(0)
	if err := a.backfillSpamVerdicts(t.Context()); err != nil || calls.Load() != 3 {
		t.Fatalf("retry calls=%d err=%v", calls.Load(), err)
	}
}
