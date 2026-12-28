package app

import (
	"database/sql"
	"errors"
	"os"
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

// 预检后补到的部分成功审计不会改变队列版本。即使状态和时间戳仍匹配，
// 纯本地替换和中继替换都必须拒绝重放已交付过的信封。
func TestSubmissionHandoffRechecksLateRelayEvidence(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	a.updateConfig(func(c *Config) { c.SMTPHost = "smtp.example.test" })
	user, mb := defaultAdminUserAndMailbox(t, a)
	ctx := t.Context()
	for _, kind := range []string{"local", "relay"} {
		for _, evidence := range []string{"audit", "unknown", "deferred"} {
			t.Run(kind+"/"+evidence, func(t *testing.T) {
				mid := "<" + kind + "-" + evidence + "@example.test>"
				source := newID("msg")
				in := sendQueueInput{UserID: user.ID, MailboxID: mb.ID, SentMessageID: source, MessageID: mid, Source: sendSourceSubmission, MailFrom: mb.Address, HeaderFrom: mb.Address, Recipients: []string{"original@example.test"}, MIMEBytes: []byte("original")}
				queueID, err := a.enqueueSend(ctx, in)
				if err != nil {
					t.Fatal(err)
				}
				if _, err := a.db.Exec("UPDATE send_queue SET status='failed',last_error='temporary' WHERE id=?", queueID); err != nil {
					t.Fatal(err)
				}
				var prior submissionRelayVersion
				_, handled, err := scanSubmissionQueueState(a.db.QueryRowContext(ctx, "SELECT "+a.submissionQueueStateColumns()+" FROM send_queue WHERE id=?", queueID), &prior)
				if err != nil || handled {
					t.Fatalf("preflight handled=%t err=%v", handled, err)
				}
				reason := "recipients deferred: pending@example.test"
				if evidence == "audit" {
					a.recordSendAudit(ctx, sendAuditRetry, sendQueueStatusFailed, sendAuditInput{QueueID: queueID, UserID: user.ID, MailboxID: mb.ID, SentMessageID: source, Source: sendSourceSubmission, Error: reason})
				} else {
					if evidence == "unknown" {
						reason = unknownDeliveryReason
					}
					if _, err := a.db.Exec("UPDATE send_queue SET last_error=? WHERE id=?", reason, queueID); err != nil {
						t.Fatal(err)
					}
				}
				if _, handled, err := a.sendQueueStateForMessage(ctx, a.db, mb.ID, mid); err != nil || !handled {
					t.Fatalf("new preflight handled=%t err=%v", handled, err)
				}
				jobs := []localDeliveryJob{{sourceID: source, target: mb.ID, payload: "replacement"}}
				if kind == "local" {
					err = a.enqueueLocalSubmission(ctx, prior, jobs, mb.ID, mid, []string{mb.Address})
				} else {
					in.expectedRelay = &prior
					in.Recipients = []string{"new@example.test"}
					in.MIMEBytes = []byte("replacement")
					_, err = a.enqueueDelivery(ctx, &in, jobs)
				}
				if !errors.Is(err, errSendQueueInFlight) {
					t.Errorf("stale replacement err=%v", err)
				}
				var kept, local int
				if err := a.db.QueryRow("SELECT (SELECT count(*) FROM send_queue WHERE id=? AND status='failed' AND recipients_json=?),(SELECT count(*) FROM local_delivery_jobs WHERE source_id=?)", queueID, jsonEncode([]string{"original@example.test"}), source).Scan(&kept, &local); err != nil || kept != 1 || local != 0 {
					t.Fatalf("old relay=%d new jobs=%d err=%v", kept, local, err)
				}
			})
		}
	}
}

// 预检未见中继时，另一实例可以先交接、完成投递并清理历史。
// 写入时队列又是空的，必须按同一 Sent 副本的审计判断是否仍能交接。
func TestSubmissionHandoffRechecksClearedRelay(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	user, mb := defaultAdminUserAndMailbox(t, a)
	ctx := t.Context()
	for _, path := range []string{"local", "relay", "mixed"} {
		for _, outcome := range []string{"delivered", "unknown", "partial", "refused"} {
			t.Run(path+"/"+outcome, func(t *testing.T) {
				mid := "<" + path + "-" + outcome + "@example.test>"
				source, created, err := a.insertSentMessageOnce(ctx, storedMessage{MailboxID: mb.ID, MessageID: mid, From: mb.Address, MessageUID: newID("uid"), SentAt: a.now(), ReceivedAt: a.now()}, nil)
				if err != nil || !created {
					t.Fatalf("sent created=%t err=%v", created, err)
				}
				in := sendQueueInput{UserID: user.ID, MailboxID: mb.ID, SentMessageID: source, MessageID: mid, Source: sendSourceSubmission, MailFrom: mb.Address, HeaderFrom: mb.Address, Recipients: []string{"outside@example.test", "other@example.test"}, MIMEBytes: []byte("original"), expectedRelay: &submissionRelayVersion{}}
				in.submissionRecipients = in.Recipients
				id, err := a.enqueueDelivery(ctx, &in, nil)
				if err != nil {
					t.Fatal(err)
				}
				item, err := a.claimSendQueueItem(ctx, id)
				if err != nil {
					t.Fatal(err)
				}
				switch outcome {
				case "delivered":
					err = a.markSendQueueDelivered(ctx, item)
				case "unknown":
					a.markSendQueueFailed(ctx, item, errDeliveryUnknown)
				case "partial":
					err = a.deferSendQueueRecipients(ctx, item, map[string]string{in.Recipients[0]: "451 unavailable"})
				case "refused":
					a.failSendQueueRow(ctx, item, "550 denied")
				}
				if err != nil {
					t.Fatal(err)
				}
				if _, err = a.db.Exec("DELETE FROM send_queue WHERE id=?", id); err != nil {
					t.Fatal(err)
				}
				jobs := []localDeliveryJob{{sourceID: source, target: mb.ID, payload: "replacement"}}
				if path == "local" {
					err = a.enqueueLocalSubmission(ctx, submissionRelayVersion{}, jobs, mb.ID, mid, []string{mb.Address})
				} else {
					if path == "relay" {
						jobs = nil
					}
					_, err = a.enqueueDelivery(ctx, &in, jobs)
				}
				allowed := outcome == "refused"
				if (allowed && err != nil) || (!allowed && !errors.Is(err, errSendQueueInFlight)) {
					t.Errorf("late handoff error=%v", err)
				}
				var local, relay int
				if err := a.db.QueryRow("SELECT (SELECT count(*) FROM local_delivery_jobs WHERE source_id=?),(SELECT count(*) FROM send_queue WHERE message_id=?)", source, mid).Scan(&local, &relay); err != nil || local != boolInt(allowed && path != "relay") || relay != boolInt(allowed && path != "local") {
					t.Fatalf("local=%d relay=%d err=%v", local, relay, err)
				}
			})
		}
	}
}

// The second process sees the first process's committed Sent copy before its
// queue transaction starts. Only the winner owns the copy after handoff.
func TestSubmissionRollbackPreservesAdoptedSent(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	root := t.TempDir()
	a.updateConfig(func(c *Config) { c.SMTPHost = "smtp.example.test"; c.MaildirRoot = root })
	user, mb := defaultAdminUserAndMailbox(t, a)
	user.Role = "user"
	user.Limits.SMTPDailyLimit = 20
	ctx := t.Context()
	for _, route := range []string{"relay", "local", "mixed"} {
		t.Run(route, func(t *testing.T) {
			mid := "<adopt-" + route + "@example.test>"
			to := []string{"outside@example.test"}
			if route == "local" {
				to = []string{mb.Address}
			} else if route == "mixed" {
				to = append(to, mb.Address)
			}
			submit := func(app *App, subject string) error {
				raw := strings.Replace(submissionRaw(mb.Address, strings.Join(to, ", "), mid), "envelope test", subject, 1)
				return app.submitSMTPBytes(ctx, user, mb, mb.Address, to, []byte(raw))
			}
			var source string
			first := cloneTestApp(a)
			first.db = sql.OpenDB(adminInterleavingConnector{base: a.db.Driver(), dsn: sqliteDSN(a.config().DBPath), beforeBegin: func() {
				if source != "" {
					return
				}
				err := a.db.QueryRow("SELECT id FROM messages WHERE mailbox_id=? AND message_id=? AND raw_path<>''", mb.ID, mid).Scan(&source)
				if errors.Is(err, sql.ErrNoRows) {
					return
				}
				if err != nil {
					t.Fatal(err)
				}
				if err := submit(a, "winner"); err != nil {
					t.Fatalf("second handoff: %v", err)
				}
			}})
			defer first.db.Close()
			if err := submit(first, "loser"); !errors.Is(err, errSendQueueInFlight) || source == "" {
				t.Fatalf("first handoff: %v, second ran=%t", err, source != "")
			}
			var path string
			var keys, charges int
			err := a.db.QueryRow(`SELECT raw_path,(SELECT count(*) FROM sent_message_dedupe_keys WHERE mailbox_id=m.mailbox_id AND folder_id=m.folder_id AND message_id=m.message_id),
 (SELECT sum(recipients) FROM smtp_send_events WHERE mailbox_id=m.mailbox_id) FROM messages m WHERE id=? AND subject='winner'`, source).Scan(&path, &keys, &charges)
			if err != nil || keys != 1 {
				t.Fatalf("adopted Sent copy: keys=%d err=%v", keys, err)
			}
			if raw, err := os.ReadFile(path); err != nil || !strings.Contains(string(raw), "winner") {
				t.Fatalf("winner's Maildir copy missing or stale: %v", err)
			}
			if err := submit(a, "retry"); err != nil {
				t.Fatal(err)
			}
			var after int
			if err := a.db.QueryRow("SELECT sum(recipients) FROM smtp_send_events WHERE mailbox_id=?", mb.ID).Scan(&after); err != nil || after != charges {
				t.Fatalf("replay charged again: before=%d after=%d err=%v", charges, after, err)
			}
		})
	}
}

func TestSubmissionAdoptionAfterRollback(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	a.updateConfig(func(c *Config) { c.SMTPHost = "smtp.example.test" })
	user, mb := defaultAdminUserAndMailbox(t, a)
	ctx := t.Context()
	for _, to := range []string{mb.Address, "outside@example.test"} {
		t.Run(to, func(t *testing.T) {
			mid := "<adopt-after-rollback-" + to + ">"
			id, created, err := a.insertSentMessageOnce(ctx, storedMessage{MailboxID: mb.ID, MessageID: mid, From: mb.Address, SentAt: a.now(), ReceivedAt: a.now()}, nil)
			if err != nil || !created {
				t.Fatalf("create Sent: %t %v", created, err)
			}
			// Roll back the provisional copy between the peer's preflight and queue write.
			peer := interleaveBeforeTransaction(t, a, func() {
				if err := a.deleteMessage(ctx, id); err != nil {
					t.Fatal(err)
				}
				if _, err := a.db.Exec("DELETE FROM sent_message_dedupe_keys WHERE mailbox_id=? AND message_id=?", mb.ID, mid); err != nil {
					t.Fatal(err)
				}
			})
			raw := []byte(submissionRaw(mb.Address, to, mid))
			if err := peer.submitSMTPBytes(ctx, user, mb, mb.Address, []string{to}, raw); !errors.Is(err, errSendQueueInFlight) {
				t.Errorf("stale adoption: %v", err)
			}
			var orphan bool
			if err := a.db.QueryRow("SELECT EXISTS(SELECT 1 FROM send_queue WHERE sent_message_id=?) OR EXISTS(SELECT 1 FROM local_delivery_jobs WHERE source_id=?)", id, id).Scan(&orphan); err != nil || orphan {
				t.Fatalf("queued missing Sent copy: %t %v", orphan, err)
			}
			if err := a.submitSMTPBytes(ctx, user, mb, mb.Address, []string{to}, raw); err != nil {
				t.Fatal(err)
			}
		})
	}
}
