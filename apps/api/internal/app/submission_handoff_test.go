package app

import (
	"errors"
	"strings"
	"testing"
	"time"

	smtpserver "github.com/emersion/go-smtp"
)

func TestSubmissionDeliveryHandoffRollback(t *testing.T) {
	for _, tc := range []struct {
		name, blocked string
		mixed         bool
	}{
		{"mixed-local-fails", "local_delivery_jobs", true},
		{"mixed-relay-fails", "send_queue", true},
		{"local-only-fails", "local_delivery_jobs", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := newTestApp(t)
			stopTestWorkers(a)
			a.updateConfig(func(c *Config) {
				c.SMTPHost = "smtp.example.test"
				if !tc.mixed {
					c.SMTPHost = ""
				}
			})
			s := submissionEnvelopeSession(t, a)
			s.user.Role = "user"
			s.user.Limits.SMTPDailyLimit = 2
			rcpts := []string{s.mailbox.Address}
			if tc.mixed {
				rcpts = append(rcpts, "outside@example.test")
			}
			const mid = "<handoff@example.test>"
			raw := submissionRaw(s.mailbox.Address, strings.Join(rcpts, ", "), mid)
			submit := func() error {
				return a.submitSMTPMessage(t.Context(), s.user, s.mailbox, s.mailbox.Address, rcpts, strings.NewReader(raw))
			}
			if _, err := a.db.Exec("CREATE TRIGGER block_job BEFORE INSERT ON " + tc.blocked + " BEGIN SELECT RAISE(ABORT,'job unavailable'); END"); err != nil {
				t.Fatal(err)
			}
			if err := submit(); err == nil {
				t.Fatal("accepted failed handoff")
			}
			check := func(want int) {
				t.Helper()
				var queued, jobs, local, charged, copies, keys, accepted int
				if err := a.db.QueryRow(`SELECT (SELECT COUNT(*) FROM send_queue WHERE message_id=?),
 (SELECT COUNT(*) FROM local_delivery_jobs),
 (SELECT COUNT(*) FROM local_delivery_jobs WHERE status='delivered'),
 (SELECT COALESCE(SUM(recipients),0) FROM smtp_send_events WHERE mailbox_id=?),
 (SELECT COUNT(*) FROM messages WHERE message_id=?),
 (SELECT COUNT(*) FROM sent_message_dedupe_keys WHERE message_id=?),
 (SELECT COUNT(*) FROM send_audit_events WHERE source='submission' AND event IN ('queued','accepted'))`, mid, s.mailbox.ID, mid, mid).Scan(&queued, &jobs, &local, &charged, &copies, &keys, &accepted); err != nil {
					t.Fatal(err)
				}
				relay := 0
				if tc.mixed {
					relay = want
				}
				if queued != relay || jobs != want || local != want || charged != want*len(rcpts) || copies != 2*want || keys != want || accepted != 2*relay {
					t.Errorf("want deliveries=%d: relay=%d jobs=%d local=%d charged=%d copies=%d keys=%d audits=%d", want, queued, jobs, local, charged, copies, keys, accepted)
				}
			}
			check(0)
			if _, err := a.db.Exec("DROP TRIGGER block_job"); err != nil {
				t.Fatal(err)
			}
			for range 2 {
				if err := submit(); err != nil {
					t.Fatal(err)
				}
			}
			check(1)
		})
	}
}

func TestSubmissionLocalReplacementRetiresFailedRelay(t *testing.T) {
	smtp := startQueueFakeSMTP(t)
	a := newTestApp(t)
	stopTestWorkers(a)
	host, port := smtp.addr()
	a.updateConfig(func(c *Config) { c.SMTPHost = host; c.SMTPPort = port; c.SMTPRequireTLS = false })
	s := submissionEnvelopeSession(t, a)
	s.user.Role = "user"
	s.user.Limits.SMTPDailyLimit = 10
	const mid = "<replace-relay@example.test>"
	const old = "original@example.test"
	submit := func(recipient string) error {
		raw := submissionRaw(s.mailbox.Address, recipient, mid)
		return a.submitSMTPMessage(t.Context(), s.user, s.mailbox, s.mailbox.Address, []string{recipient}, strings.NewReader(raw))
	}
	if err := submit(old); err != nil {
		t.Fatal(err)
	}
	smtp.setRcptCode(old, 451)
	if err := a.processDueSendQueue(t.Context()); err != nil {
		t.Fatal(err)
	}
	if _, err := a.db.Exec("CREATE TRIGGER block_local BEFORE INSERT ON local_delivery_jobs BEGIN SELECT RAISE(ABORT,'local queue unavailable'); END"); err != nil {
		t.Fatal(err)
	}
	if err := submit(s.mailbox.Address); err == nil {
		t.Fatal("accepted failed local replacement")
	}
	var count int
	if err := a.db.QueryRow("SELECT COUNT(*) FROM send_queue WHERE message_id=? AND status='failed' AND mime_base64<>''", mid).Scan(&count); err != nil || count != 1 {
		t.Fatalf("old relay lost after rollback: count=%d err=%v", count, err)
	}
	if _, err := a.db.Exec("DROP TRIGGER block_local"); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := submit(s.mailbox.Address); err != nil {
			t.Fatal(err)
		}
	}
	smtp.setRcptCode(old, 250)
	if _, err := a.db.Exec("UPDATE send_queue SET next_attempt_at='' WHERE message_id=?", mid); err != nil {
		t.Fatal(err)
	}
	if err := a.processDueSendQueue(t.Context()); err != nil {
		t.Fatal(err)
	}
	if _, accepted := smtp.snapshot(); accepted != 0 {
		t.Errorf("delivered superseded message to original external recipient")
	}
	var queued, delivered, charged int
	if err := a.db.QueryRow(`SELECT (SELECT COUNT(*) FROM send_queue WHERE message_id=?), (SELECT COUNT(*) FROM local_delivery_jobs WHERE status='delivered'),(SELECT COUNT(*) FROM smtp_send_events WHERE mailbox_id=?)`, mid, s.mailbox.ID).Scan(&queued, &delivered, &charged); err != nil || queued != 0 || delivered != 1 || charged != 2 {
		t.Fatalf("relay=%d local=%d charges=%d err=%v", queued, delivered, charged, err)
	}
}

// Both workers saw the same failed local submission and no relay during DATA.
// Replay the two possible commit orders without relying on goroutine timing.
func TestSubmissionConcurrentLocalAndRelayReplacement(t *testing.T) {
	for _, first := range []string{"relay", "local", "mixed"} {
		t.Run(first, func(t *testing.T) {
			a := newTestApp(t)
			stopTestWorkers(a)
			a.updateConfig(func(c *Config) { c.SMTPHost = "smtp.example.test" })
			user, mb := defaultAdminUserAndMailbox(t, a)
			ctx := t.Context()
			const mid = "<race@example.test>"
			source := newID("msg")
			prior := submissionRelayVersion{}
			jobs := func(payload string) []localDeliveryJob {
				return []localDeliveryJob{{sourceID: source, target: mb.ID, payload: payload}}
			}
			local := func() error {
				return a.enqueueLocalSubmission(ctx, prior, jobs("local"), mb.ID, mid, []string{mb.Address})
			}
			if err := local(); err != nil {
				t.Fatal(err)
			}
			if _, err := a.db.Exec(`UPDATE local_delivery_jobs SET status='failed',payload='original' WHERE source_id=?`, source); err != nil {
				t.Fatal(err)
			}
			relay := func() error {
				in := &sendQueueInput{UserID: user.ID, MailboxID: mb.ID, SentMessageID: source, MessageID: mid, Source: sendSourceSubmission,
					MailFrom: mb.Address, HeaderFrom: mb.Address, Recipients: []string{"outside@example.test"}, MIMEBytes: []byte("relay"), expectedRelay: &prior}
				in.submissionRecipients = in.Recipients
				var targets []localDeliveryJob
				if first != "relay" {
					targets = jobs("mixed")
					in.submissionRecipients = append(in.submissionRecipients, mb.Address)
				}
				_, err := a.enqueueDelivery(ctx, in, targets)
				return err
			}
			winner, loser := relay, local
			wantRelay, wantStatus, wantPayload := 1, "failed", "original"
			if first == "local" {
				winner, loser = local, relay
				wantRelay, wantStatus, wantPayload = 0, "queued", "local"
			} else if first == "mixed" {
				wantStatus, wantPayload = "queued", "mixed"
			}
			if err := winner(); err != nil {
				t.Fatal(err)
			}
			if err := loser(); !errors.Is(err, errSendQueueInFlight) {
				t.Errorf("stale handoff returned %v", err)
			}
			var count int
			var status, payload string
			if err := a.db.QueryRow(`SELECT (SELECT count(*) FROM send_queue WHERE message_id=?),status,payload FROM local_delivery_jobs WHERE source_id=?`, mid, source).Scan(&count, &status, &payload); err != nil {
				t.Fatal(err)
			}
			if count != wantRelay || status != wantStatus || payload != wantPayload {
				t.Fatalf("relay=%d local=%s payload=%s", count, status, payload)
			}
		})
	}
}

func TestSubmissionMixedReplayAfterRelayFailure(t *testing.T) {
	for _, tc := range []struct {
		name           string
		moved, cleanup bool
	}{
		{"sent", false, false},
		{"archived", true, false},
		{"local job expired", false, true},
		{"archived and local job expired", true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			smtp := startQueueFakeSMTP(t)
			a := newTestApp(t)
			stopTestWorkers(a)
			host, port := smtp.addr()
			a.updateConfig(func(c *Config) { c.SMTPHost = host; c.SMTPPort = port; c.SMTPRequireTLS = false })
			s := submissionEnvelopeSession(t, a)
			s.user.Role = "user"
			s.user.Limits.SMTPDailyLimit = 10
			const mid = "<mixed-replay@example.test>"
			const outside = "remote@example.test"
			submit := func(remote string) error {
				rcpts := []string{s.mailbox.Address, remote}
				raw := submissionRaw(s.mailbox.Address, strings.Join(rcpts, ", "), mid)
				return a.submitSMTPMessage(t.Context(), s.user, s.mailbox, s.mailbox.Address, rcpts, strings.NewReader(raw))
			}
			if err := submit(outside); err != nil {
				t.Fatal(err)
			}
			smtp.setRcptCode(outside, 451)
			if err := a.processDueSendQueue(t.Context()); err != nil {
				t.Fatal(err)
			}
			id, _, _, _, _ := sentCopyForTest(t, a, s.mailbox.ID, mid)
			wantJobs := 1
			if tc.cleanup {
				res, err := a.db.Exec(localDeliveryCleanupSQL, localDeliveryTimestamp(a.now().Add(time.Second)))
				if err != nil {
					t.Fatal(err)
				}
				if n, err := res.RowsAffected(); err != nil || n != 1 {
					t.Fatalf("local jobs removed = %d, err = %v", n, err)
				}
				wantJobs = 0
			}
			if tc.moved {
				archive, err := a.ensureFolder(t.Context(), s.mailbox.ID, "Archive")
				if err != nil {
					t.Fatal(err)
				}
				if _, err := a.db.Exec("UPDATE messages SET folder_id=? WHERE id=?", archive, id); err != nil {
					t.Fatal(err)
				}
			}
			if err := submit(outside); err != nil {
				t.Fatal(err)
			}
			var smtpErr *smtpserver.SMTPError
			if err := submit("new@example.test"); !errors.As(err, &smtpErr) || smtpErr.Code != 554 {
				t.Errorf("changed recipients after local delivery: %v", err)
			}
			var jobs, charges, attempts int
			var source, status string
			if err := a.db.QueryRow(`SELECT (SELECT count(*) FROM local_delivery_jobs WHERE status='delivered'),
 (SELECT count(*) FROM smtp_send_events WHERE mailbox_id=?),sent_message_id,status,attempt_count FROM send_queue WHERE message_id=?`, s.mailbox.ID, mid).Scan(&jobs, &charges, &source, &status, &attempts); err != nil {
				t.Fatal(err)
			}
			if jobs != wantJobs || charges != 1 || source != id || status != "failed" || attempts != 1 {
				t.Fatalf("jobs=%d charges=%d source=%s want=%s relay=%s attempts=%d", jobs, charges, source, id, status, attempts)
			}
		})
	}
}

// Both submitters saw no relay. The winner's local delivery and queue cleanup
// commit before the other submitter enters its handoff transaction.
func TestSubmissionHandoffRechecksLocalReceiptAfterCleanup(t *testing.T) {
	for _, path := range []string{"local", "relay", "mixed"} {
		t.Run(path, func(t *testing.T) {
			a := newTestApp(t)
			stopTestWorkers(a)
			a.updateConfig(func(c *Config) { c.SMTPHost = "smtp.example.test" })
			s := submissionEnvelopeSession(t, a)
			mb := s.mailbox
			ctx := t.Context()
			const mid = "<late-handoff@example.test>"
			prior := submissionRelayVersion{}
			raw := []byte(submissionRaw(mb.Address, mb.Address, mid))
			if err := a.submitSMTPBytes(ctx, s.user, mb, mb.Address, []string{mb.Address}, raw); err != nil {
				t.Fatal(err)
			}
			source, _, _, _, _ := sentCopyForTest(t, a, mb.ID, mid)
			if _, err := a.db.Exec(localDeliveryCleanupSQL, localDeliveryTimestamp(a.now().Add(time.Minute))); err != nil {
				t.Fatal(err)
			}
			if retry, err := a.localDeliveryNeedsRequeue(ctx, source); err != nil || retry {
				t.Fatalf("preflight: retry=%v err=%v", retry, err)
			}
			jobs := []localDeliveryJob{{sourceID: source, target: mb.ID, payload: "late"}}
			var err error
			if path == "local" {
				err = a.enqueueLocalSubmission(ctx, prior, jobs, mb.ID, mid, []string{mb.Address})
			} else {
				in := &sendQueueInput{UserID: s.user.ID, MailboxID: mb.ID, SentMessageID: source, MessageID: mid, Source: sendSourceSubmission, MailFrom: mb.Address, HeaderFrom: mb.Address, Recipients: []string{"outside@example.test"}, MIMEBytes: raw, expectedRelay: &prior}
				in.submissionRecipients = in.Recipients
				if path == "relay" {
					jobs = nil
				} else {
					in.submissionRecipients = append(in.submissionRecipients, mb.Address)
				}
				_, err = a.enqueueDelivery(ctx, in, jobs)
			}
			if !errors.Is(err, errSendQueueInFlight) {
				t.Errorf("late handoff error=%v, want in-flight conflict", err)
			}
			var local, relay, envelopes, receipts int
			if err := a.db.QueryRow(`SELECT (SELECT COUNT(*) FROM local_delivery_jobs), (SELECT COUNT(*) FROM send_queue),
   (SELECT COUNT(*) FROM local_submission_envelopes), (SELECT COUNT(*) FROM delivery_events WHERE sent_message_id=? AND status='delivered' AND provider='local')`, source).Scan(&local, &relay, &envelopes, &receipts); err != nil || local != 0 || relay != 0 || envelopes != 0 || receipts != 1 {
				t.Fatalf("local=%d relay=%d envelopes=%d receipts=%d err=%v", local, relay, envelopes, receipts, err)
			}
		})
	}
}
