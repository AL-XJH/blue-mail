package app

import (
	"strings"
	"testing"
)

func TestSubmissionLocalRetryWithRelayConfigured(t *testing.T) {
	a, admin, sender := newAdminPaginationTest(t)
	recipient := createTestMailbox(t, admin, sender.DomainID, "retry-local", "Retry", "Password123!", nil)
	user, _ := defaultAdminUserAndMailbox(t, a)
	user.Role = "user"
	user.Limits.SMTPDailyLimit = 1
	ctx := t.Context()
	const messageID = "<local-retry@blue-mail.local>"
	submit := func() error {
		raw := submissionRaw(sender.Address, recipient.Address, messageID)
		return a.submitSMTPMessage(ctx, user, sender, sender.Address, []string{recipient.Address}, strings.NewReader(raw))
	}
	if err := submit(); err != nil {
		t.Fatal(err)
	}
	if err := submit(); err != nil {
		t.Errorf("duplicate charged quota: %v", err)
	}
	archive, err := a.ensureFolder(ctx, sender.ID, "Archive")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a.db.ExecContext(ctx, `UPDATE messages SET folder_id=? WHERE mailbox_id=? AND message_id=?`, archive, sender.ID, messageID); err != nil {
		t.Fatal(err)
	}
	user.Limits.SMTPDailyLimit = 10
	if err := submit(); err != nil {
		t.Fatal(err)
	}
	for _, mailboxID := range []string{sender.ID, recipient.ID} {
		var count int
		if err := a.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM messages WHERE mailbox_id=? AND message_id=?", mailboxID, messageID).Scan(&count); err != nil || count != 1 {
			t.Errorf("mailbox %s has %d copies, want one: %v", mailboxID, count, err)
		}
	}
	var used int
	if err := a.db.QueryRowContext(ctx, "SELECT SUM(recipients) FROM smtp_send_events WHERE user_id=?", user.ID).Scan(&used); err != nil || used != 1 {
		t.Errorf("charged %d recipients, want one: %v", used, err)
	}
}

func TestLocalDeliveryReceiptsBeforePayloadCleanup(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	a.updateConfig(func(cfg *Config) { cfg.CatchAllEnabled = true })
	user, sender := defaultAdminUserAndMailbox(t, a)
	const messageID = "<receipt-local@blue-mail.local>"
	recipients := []string{sender.Address, "unknown1@blue-mail.local", "unknown2@blue-mail.local"}
	raw := submissionRaw(sender.Address, strings.Join(recipients, ", "), messageID)
	if err := a.submitSMTPMessage(t.Context(), user, sender, sender.Address, recipients, strings.NewReader(raw)); err != nil {
		t.Fatal(err)
	}
	var sentID string
	if err := a.db.QueryRow("SELECT id FROM messages WHERE mailbox_id=? AND message_id=? AND is_read=1", sender.ID, messageID).Scan(&sentID); err != nil {
		t.Fatal(err)
	}
	var jobs int
	if err := a.db.QueryRow("SELECT COUNT(*) FROM local_delivery_jobs WHERE source_id=? AND status='delivered' AND payload=''", sentID).Scan(&jobs); err != nil || jobs != 2 {
		t.Fatalf("cleaned jobs=%d, want 2: %v", jobs, err)
	}
	for _, recipient := range recipients {
		var count int
		if err := a.db.QueryRow("SELECT COUNT(*) FROM delivery_events WHERE provider='local' AND status='delivered' AND sent_message_id=? AND rfc_message_id=? AND recipient=?", sentID, messageID, recipient).Scan(&count); err != nil || count != 1 {
			t.Errorf("receipts for %s=%d, want 1: %v", recipient, count, err)
		}
	}
}

func TestSubmissionLocalOrphanKeyIgnoresAnotherSendersDeletedCopy(t *testing.T) {
	a, admin, first := newAdminPaginationTest(t)
	user, _ := defaultAdminUserAndMailbox(t, a)
	second := createTestMailbox(t, admin, first.DomainID, "second-source", "Second", "", map[string]any{"userId": user.ID})
	recipient := createTestMailbox(t, admin, first.DomainID, "shared-target", "Target", "", map[string]any{"userId": user.ID})
	const mid = "<same-local-id@example.test>"
	ctx := t.Context()
	submit := func(mb *Mailbox) {
		t.Helper()
		raw := submissionRaw(mb.Address, recipient.Address, mid)
		if err := a.submitSMTPBytes(ctx, user, mb, mb.Address, []string{recipient.Address}, []byte(raw)); err != nil {
			t.Fatal(err)
		}
	}
	submit(first)
	sent, _, _, _, _ := sentCopyForTest(t, a, first.ID, mid)
	if err := a.deleteMessage(ctx, sent); err != nil {
		t.Fatal(err)
	}
	// 第二个邮箱的旧交接记录已清理，只留下去重键。第一个邮箱仍有完整的本地交接信封。
	folder, err := a.ensureFolder(ctx, second.ID, "Sent")
	if err != nil {
		t.Fatal(err)
	}
	if err := a.insertSentDedupeKeyWithDB(ctx, a.db, second.ID, folder, mid); err != nil {
		t.Fatal(err)
	}
	submit(&second)
	submit(first)
	submit(&second)
	var copies, senders int
	if err := a.db.QueryRow("SELECT COUNT(*),COUNT(DISTINCT from_addr) FROM messages WHERE mailbox_id=? AND message_id=?", recipient.ID, mid).Scan(&copies, &senders); err != nil || copies != 2 || senders != 2 {
		t.Fatalf("copies=%d senders=%d err=%v", copies, senders, err)
	}
}
