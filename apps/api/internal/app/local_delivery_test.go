package app

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestLocalDeliveryConvergingAliasPaths(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	_, mb := defaultAdminUserAndMailbox(t, a)
	a.updateConfig(func(cfg *Config) { cfg.CatchAllEnabled = true })
	stamp := a.now().UTC().Format(time.RFC3339Nano)
	for source, dest := range map[string]string{
		"group": "left@blue-mail.local,right@blue-mail.local",
		"left":  mb.Address + ",unlisted@blue-mail.local",
		"right": mb.Address + ",unlisted@blue-mail.local",
		"loop":  "loop@blue-mail.local",
	} {
		if _, err := a.db.Exec("INSERT INTO aliases(id,domain_id,source,destination,enabled,created_at,updated_at) VALUES(?,?,?,?,1,?,?)", newID("als"), mb.DomainID, source+"@blue-mail.local", dest, stamp, stamp); err != nil {
			t.Fatal(err)
		}
	}
	plan, err := a.resolveLocalDelivery(t.Context(), []string{"group@blue-mail.local", "unlisted@blue-mail.local"})
	if err != nil || len(plan.Missing) != 0 || len(plan.Targets) != 1 || !plan.Targets[mb.ID] || len(plan.Unknown) != 1 {
		t.Fatalf("converging routes: %+v err=%v", plan, err)
	}
	plan, err = a.resolveLocalDelivery(t.Context(), []string{"loop@blue-mail.local"})
	if err != nil || len(plan.Missing) != 1 {
		t.Fatalf("cyclic route: %+v err=%v", plan, err)
	}
}

func TestLocalDeliveryReceiptsSurvivePayloadCleanup(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	_, mb := defaultAdminUserAndMailbox(t, a)
	a.updateConfig(func(cfg *Config) { cfg.CatchAllEnabled = true })
	now := a.now().UTC()
	recipients := []string{mb.Address, "unknown1@blue-mail.local", "unknown2@blue-mail.local"}
	msg := storedMessage{MailboxID: mb.ID, MessageID: "<receipts@example.test>", From: mb.Address, To: recipients, Subject: "receipts", BodyText: "body", SentAt: now, ReceivedAt: now}
	for range 2 {
		if err := a.deliverLocalRecipients(t.Context(), "mail_receipts", recipients, msg, nil); err != nil {
			t.Fatal(err)
		}
	}
	var n int
	if err := a.db.QueryRow("SELECT COUNT(*) FROM local_delivery_jobs WHERE source_id='mail_receipts' AND payload='' AND status='delivered'").Scan(&n); err != nil || n != 2 {
		t.Fatalf("completed jobs=%d err=%v", n, err)
	}
	for _, rcpt := range recipients {
		if err := a.db.QueryRow("SELECT COUNT(*) FROM delivery_events WHERE sent_message_id='mail_receipts' AND provider='local' AND status='delivered' AND rfc_message_id=? AND recipient=?", msg.MessageID, rcpt).Scan(&n); err != nil || n != 1 {
			t.Errorf("receipts for %s=%d err=%v", rcpt, n, err)
		}
	}
}

func TestLocalDeliveryCatchAllLostLeaseDoesNotInsert(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	now := a.now().UTC()
	payload := localDeliveryPayload{Message: storedMessage{MessageID: "<stale@example.test>", From: "admin@blue-mail.local", Subject: "stale", BodyText: "body", SentAt: now, ReceivedAt: now}, CatchAll: []string{"gone@blue-mail.local"}}
	if err := a.completeCatchAllDelivery(t.Context(), "ldj_gone", "old-token", "mail_old", payload); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("lost lease error=%v, want sql.ErrNoRows", err)
	}
	var n int
	if err := a.db.QueryRow("SELECT COUNT(*) FROM messages WHERE message_id=?", payload.Message.MessageID).Scan(&n); err != nil || n != 0 {
		t.Fatalf("stale worker inserted %d messages err=%v", n, err)
	}
}

func TestLocalDeliveryCatchAllCannotReviveExpiredLease(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	now := a.now().UTC()
	a.setNow(func() time.Time { return now })
	_, err := a.db.Exec("INSERT INTO local_delivery_jobs(id,source_id,target_mailbox_id,payload,status,next_attempt_at,lease_token,lease_until,created_at,updated_at) VALUES('expired-job','mail_expired','catchall','{}','sending',?,'expired-token',?,?,?)", localDeliveryTimestamp(now.Add(-time.Second)), localDeliveryTimestamp(now.Add(-time.Second)), localDeliveryTimestamp(now), localDeliveryTimestamp(now))
	if err != nil {
		t.Fatal(err)
	}
	payload := localDeliveryPayload{Message: storedMessage{MessageID: "<expired@example.test>", From: "admin@blue-mail.local", Subject: "expired", BodyText: "body", SentAt: now, ReceivedAt: now}, CatchAll: []string{"gone@blue-mail.local"}}
	if err := a.completeCatchAllDelivery(t.Context(), "expired-job", "expired-token", "mail_expired", payload); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("expired lease error=%v, want sql.ErrNoRows", err)
	}
	var n int
	if err := a.db.QueryRow("SELECT COUNT(*) FROM messages WHERE message_id=?", payload.Message.MessageID).Scan(&n); err != nil || n != 0 {
		t.Fatalf("expired worker inserted %d messages err=%v", n, err)
	}
}

func TestLocalDeliveryReceiptFailureRetriesAtomically(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	_, mb := defaultAdminUserAndMailbox(t, a)
	now := a.now().UTC()
	a.updateConfig(func(c *Config) { c.CatchAllEnabled = true; c.MaildirRoot = t.TempDir() })
	unknown := localDeliveryBatch(81)
	msg := storedMessage{MailboxID: mb.ID, MessageID: "<receipt-failure@example.test>", From: mb.Address, To: []string{mb.Address}, BodyText: "body", SentAt: now, ReceivedAt: now}
	if _, err := a.db.Exec(`CREATE TRIGGER block_receipts BEFORE INSERT ON delivery_events WHEN NEW.provider='local'
		AND NEW.recipient IN ('admin@blue-mail.local','missing80@blue-mail.local') BEGIN SELECT RAISE(ABORT,'receipt unavailable'); END`); err != nil {
		t.Fatal(err)
	}
	if err := a.deliverLocalRecipients(t.Context(), "mail_receipt_retry", append(unknown, mb.Address), msg, nil); err != nil {
		t.Fatal(err)
	}
	check := func(wantStatus string, wantCopies, wantEvents int) {
		t.Helper()
		var jobs, copies, events int
		if err := a.db.QueryRow(`SELECT
			(SELECT COUNT(*) FROM local_delivery_jobs WHERE source_id='mail_receipt_retry' AND status=? AND (payload='')=(status='delivered')),
			(SELECT COUNT(*) FROM messages WHERE message_id=?),
			(SELECT COUNT(*) FROM delivery_events WHERE sent_message_id='mail_receipt_retry')`, wantStatus, msg.MessageID).Scan(&jobs, &copies, &events); err != nil {
			t.Fatal(err)
		}
		if jobs != 2 || copies != wantCopies || events != wantEvents {
			t.Fatalf("%s jobs=%d copies=%d events=%d, want 2/%d/%d", wantStatus, jobs, copies, events, wantCopies, wantEvents)
		}
	}
	// The ordinary job has a durable message id. Catch-all and its first batch must roll back.
	check("queued", 1, 0)
	if _, err := a.db.Exec("DROP TRIGGER block_receipts"); err != nil {
		t.Fatal(err)
	}
	a.setNow(func() time.Time { return now.Add(10 * time.Minute) })
	for _, target := range []string{mb.ID, localCatchAllJobTarget} {
		var id string
		if err := a.db.QueryRow("SELECT id FROM local_delivery_jobs WHERE source_id='mail_receipt_retry' AND target_mailbox_id=?", target).Scan(&id); err != nil {
			t.Fatal(err)
		}
		a.processLocalDelivery(t.Context(), id)
	}
	check("delivered", 82, 82)
}

func TestLocalDeliveryRetryAfterPermanentDeletion(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	_, mb := defaultAdminUserAndMailbox(t, a)
	a.updateConfig(func(c *Config) { c.MaildirRoot = t.TempDir() })
	ctx := t.Context()
	now := a.now().UTC()
	msg := storedMessage{MessageID: "<deleted-retry@example.test>", From: mb.Address, To: []string{mb.Address}, BodyText: "body", SentAt: now, ReceivedAt: now}
	// Fail finalization after the recipient can already read the message.
	if _, err := a.db.Exec(`CREATE TRIGGER block_receipt BEFORE INSERT ON delivery_events WHEN NEW.provider='local'
		BEGIN SELECT RAISE(ABORT,'receipt unavailable'); END`); err != nil {
		t.Fatal(err)
	}
	if err := a.deliverLocalRecipients(ctx, "mail_deleted_retry", msg.To, msg, nil); err != nil {
		t.Fatal(err)
	}
	var job, original, rawPath string
	if err := a.db.QueryRow(`SELECT j.id,j.message_id,m.raw_path FROM local_delivery_jobs j JOIN messages m ON m.id=j.message_id
		WHERE j.source_id='mail_deleted_retry' AND j.status='queued' AND m.mailbox_id=?`, mb.ID).Scan(&job, &original, &rawPath); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(rawPath); err != nil {
		t.Fatal(err)
	}
	for range 2 { // Move to Trash, then permanently delete.
		current, err := a.messageByID(ctx, original, false)
		if err != nil {
			t.Fatal(err)
		}
		if err := a.applyMessageDelete(ctx, current); err != nil {
			t.Fatal(err)
		}
	}
	check := func(wantStatus string, wantAttempts, wantEvents int) {
		t.Helper()
		var jobs, copies, events int
		if err := a.db.QueryRow(`SELECT
			(SELECT COUNT(*) FROM local_delivery_jobs WHERE id=? AND message_id=? AND status=? AND attempts=? AND lease_token='' AND (payload='')=(status='delivered')),
			(SELECT COUNT(*) FROM messages WHERE mailbox_id=? AND message_id=?),
			(SELECT COUNT(*) FROM delivery_events WHERE sent_message_id='mail_deleted_retry' AND status='delivered' AND recipient=?)`,
			job, original, wantStatus, wantAttempts, mb.ID, msg.MessageID, mb.Address).Scan(&jobs, &copies, &events); err != nil {
			t.Fatal(err)
		}
		files, err := os.ReadDir(filepath.Dir(rawPath))
		if err != nil {
			t.Fatal(err)
		}
		if jobs != 1 || copies != 0 || len(files) != 0 || events != wantEvents {
			t.Fatalf("%s jobs with original ID=%d copies=%d inbox files=%d receipts=%d, want 1/0/0/%d", wantStatus, jobs, copies, len(files), events, wantEvents)
		}
	}
	check("queued", 1, 0)
	a.setNow(func() time.Time { return now.Add(10 * time.Minute) })
	a.processLocalDelivery(ctx, job)
	check("queued", 2, 0) // A second receipt failure must also leave the deletion intact.
	if _, err := a.db.Exec("DROP TRIGGER block_receipt"); err != nil {
		t.Fatal(err)
	}
	a.setNow(func() time.Time { return now.Add(20 * time.Minute) })
	a.processLocalDelivery(ctx, job)
	a.processLocalDelivery(ctx, job)
	check("delivered", 3, 1)
}

func TestLocalDeliveryMaildirRetryWithReusedMessageID(t *testing.T) {
	for _, change := range []string{"sender", "body", "attachment", "identical"} {
		t.Run(change, func(t *testing.T) {
			a, box, inbox, base, mb := maildirCrashFixture(t)
			stopTestWorkers(a)
			ctx, now := t.Context(), a.now().UTC()
			msg := storedMessage{MessageID: "<local-retry@example.test>", Subject: "retry", From: "sender@example.test", To: []string{mb.Address}, BodyText: "first", SentAt: now, ReceivedAt: now}
			part := AttachmentInput{Filename: "item.bin", ContentType: "application/octet-stream", ContentBase64: "QUFB"}
			// Fail the Maildir write after the job has committed its recipient row.
			dir := filepath.Join(base, "new")
			if err := os.MkdirAll(dir, 0700); err != nil {
				t.Fatal(err)
			}
			block := filepath.Join(base, "tmp")
			if err := os.WriteFile(block, nil, 0600); err != nil {
				t.Fatal(err)
			}
			if err := a.deliverLocalRecipients(ctx, "mail_local_retry", msg.To, msg, []AttachmentInput{part}); err != nil {
				t.Fatal(err)
			}
			var job, id string
			if err := a.db.QueryRow(`SELECT j.id,m.id FROM local_delivery_jobs j JOIN messages m ON m.id=j.message_id
				WHERE j.source_id='mail_local_retry' AND j.status='queued' AND m.mailbox_id=? AND m.raw_path=''`, mb.ID).Scan(&job, &id); err != nil {
				t.Fatal(err)
			}
			if err := os.Remove(block); err != nil {
				t.Fatal(err)
			}

			incoming, attachment := msg, part
			wantImport := change != "identical"
			switch change {
			case "sender":
				incoming.From = "other@example.test"
			case "body":
				incoming.BodyText = "other"
			case "attachment":
				attachment.ContentBase64 = "QkJC" // Same name and length, different bytes.
			}
			raw, err := buildStoredMIMEForFolder(incoming, []AttachmentInput{attachment}, "Inbox")
			if err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(dir, "incoming")
			if err := os.WriteFile(path, raw, 0600); err != nil {
				t.Fatal(err)
			}
			// Retry before a full scan can backfill the local copy itself.
			added, changed, err := a.syncMaildirFile(ctx, mb, maildirFolder{ID: inbox, Name: "Inbox"}, path)
			if err != nil || added != wantImport || changed != !wantImport {
				t.Errorf("scan added=%t changed=%t err=%v", added, changed, err)
			}
			wantPath := path
			if wantImport {
				wantPath = ""
			}
			if trackedRawPath(t, a, id) != wantPath {
				t.Error("unexpected local path before retry")
			}
			a.setNow(func() time.Time { return now.Add(10 * time.Minute) })
			a.processLocalDelivery(ctx, job)
			if counts, err := a.syncMaildirOnceDetailed(ctx); err != nil || counts.Imported != 0 || counts.FileErrors != 0 {
				t.Fatalf("rescan imported=%d errors=%d err=%v", counts.Imported, counts.FileErrors, err)
			}
			var localPath string
			if err := a.db.QueryRow(`SELECT m.raw_path FROM local_delivery_jobs j JOIN messages m ON m.id=j.message_id
				WHERE j.id=? AND m.id=? AND j.status='delivered'`, job, id).Scan(&localPath); err != nil {
				t.Fatal(err)
			}
			if got := messageCountByID(t, a, box, msg.MessageID); got != 1+boolInt(wantImport) || (localPath != path) != wantImport {
				t.Errorf("after retry copies=%d shared path=%t", got, localPath == path)
			}
			if data, err := os.ReadFile(path); err != nil || string(data) != string(raw) {
				t.Errorf("incoming original changed after retry, err=%v", err)
			}
			data, err := os.ReadFile(localPath)
			if err != nil {
				t.Fatal(err)
			}
			saved, parts, err := a.parseMaildirMessage(data, mb.Address)
			if err != nil || saved.From != msg.From || saved.BodyText != msg.BodyText || len(parts) != 1 {
				t.Fatalf("wrong local sender, body or attachment count after retry, err=%v", err)
			}
			if content, err := parts[0].contentBytes(); err != nil || string(content) != "AAA" {
				t.Errorf("wrong local attachment after retry, err=%v", err)
			}
		})
	}
}

func TestLocalDeliveryPreservesInlineContentID(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	a.updateConfig(func(c *Config) { c.CatchAllEnabled = true; c.MaildirRoot = t.TempDir() })
	_, mb := defaultAdminUserAndMailbox(t, a)
	msg, atts, err := a.parseMaildirMessage([]byte(inlineImageRawMail), mb.Address)
	if err != nil {
		t.Fatal(err)
	}
	msg.MessageID = "<local-inline@example.test>"
	msg.MailboxID = mb.ID
	atts = append([]AttachmentInput{{Filename: "plain.txt", ContentType: "text/plain", ContentBase64: "YQ=="}}, atts...)
	recipients := []string{mb.Address, "unlisted@blue-mail.local"}
	if err := a.deliverLocalRecipients(t.Context(), "mail_inline", recipients, msg, atts); err != nil {
		t.Fatal(err)
	}
	for _, addr := range recipients {
		var plain, inline int
		if err := a.db.QueryRow("SELECT COUNT(CASE WHEN a.filename='plain.txt' AND a.content_id='' THEN 1 END),COUNT(CASE WHEN a.content_type='image/png' AND a.content_id='logo@example.test' THEN 1 END) FROM messages m JOIN attachments a ON a.message_id=m.id WHERE m.message_id=? AND m.recipient_addr=?", msg.MessageID, addr).Scan(&plain, &inline); err != nil {
			t.Fatal(err)
		}
		if plain != 1 || inline != 1 {
			t.Errorf("%s plain=%d inline=%d", addr, plain, inline)
		}
	}
}

func TestLocalDeliveryRejectsRewrittenAddressAndBrokenAlias(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	s := submissionEnvelopeSession(t, a)
	a.updateConfig(func(c *Config) { c.SMTPHost = "smtp.example.test"; c.CatchAllEnabled = true })
	stamp := queueTimestamp(a.now())
	const rewritten = "ad'min@blue-mail.local"
	for source, dest := range map[string]string{"broken": "ok@example.test,bad@bad_domain", "indirect": rewritten, "empty": ", ,"} {
		if _, err := a.db.Exec("INSERT INTO aliases(id,domain_id,source,destination,enabled,created_at,updated_at) VALUES(?,?,?,?,1,?,?)", newID("als"), s.mailbox.DomainID, source+"@blue-mail.local", dest, stamp, stamp); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.Mail(s.mailbox.Address, nil); err != nil {
		t.Fatal(err)
	}
	for _, rcpt := range []string{rewritten, "indirect@blue-mail.local", "broken@blue-mail.local", "empty@blue-mail.local"} {
		plan, err := a.resolveLocalDelivery(t.Context(), []string{rcpt})
		if err != nil || len(plan.Missing) == 0 || plan.Targets[s.mailbox.ID] {
			t.Errorf("%s plan=%+v err=%v", rcpt, plan, err)
		}
		if err := s.Rcpt(rcpt, nil); err == nil {
			t.Errorf("RCPT accepted %q", rcpt)
		}
	}
	if err := s.Rcpt("O'Brien@outside.test", nil); err != nil {
		t.Fatal(err)
	}
	if len(s.recipients) != 1 || s.recipients[0] != "O'Brien@outside.test" {
		t.Fatalf("accepted recipients=%v", s.recipients)
	}
}

func TestLocalDeliveryRechecksRecipientUnderWriteLock(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	_, mb := defaultAdminUserAndMailbox(t, a)
	now := a.now().UTC()
	a.updateConfig(func(c *Config) { c.MaildirRoot = t.TempDir() })
	msg := storedMessage{MessageID: "<inactive-during-delivery@example.test>", From: mb.Address, To: []string{mb.Address}, BodyText: "body", SentAt: now, ReceivedAt: now}
	// 模拟预检后、事务内落库前域名被停用。
	if _, err := a.db.Exec(`CREATE TRIGGER disable_target AFTER UPDATE OF lease_until ON local_delivery_jobs
 WHEN OLD.status='sending' AND NEW.status='sending' BEGIN
 UPDATE domains SET status='disabled' WHERE id=(SELECT domain_id FROM mailboxes WHERE id=NEW.target_mailbox_id); END`); err != nil {
		t.Fatal(err)
	}
	if err := a.deliverLocalRecipients(t.Context(), "mail_recheck", msg.To, msg, nil); err != nil {
		t.Fatal(err)
	}
	var id string
	check := func(wantStatus string, want int) {
		t.Helper()
		var status string
		var copies, receipts int
		if err := a.db.QueryRow(`SELECT id,status,(SELECT COUNT(*) FROM messages WHERE message_id=?),
 (SELECT COUNT(*) FROM delivery_events WHERE sent_message_id='mail_recheck') FROM local_delivery_jobs WHERE source_id='mail_recheck'`, msg.MessageID).Scan(&id, &status, &copies, &receipts); err != nil || status != wantStatus || copies != want || receipts != want {
			t.Fatalf("status=%s copies=%d receipts=%d err=%v", status, copies, receipts, err)
		}
	}
	check("queued", 0)
	if _, err := a.db.Exec("DROP TRIGGER disable_target"); err != nil {
		t.Fatal(err)
	}
	a.setNow(func() time.Time { return now.Add(10 * time.Minute) })
	a.processLocalDelivery(t.Context(), id)
	check("delivered", 1)
}

func TestLocalDeliveryShutdownReleasesLease(t *testing.T) {
	for _, interrupted := range []bool{true, false} {
		name := "failure-before-shutdown"
		if interrupted {
			name = "interrupted-during-delivery"
		}
		t.Run(name, func(t *testing.T) {
			a := newTestApp(t)
			stopTestWorkers(a)
			seedLocalTerminalFailure(t, a, 4)
			now := a.now().UTC()
			if interrupted {
				_, mb := defaultAdminUserAndMailbox(t, a)
				payload := localDeliveryPayload{Message: storedMessage{MessageID: "<shutdown@example.test>", From: mb.Address, To: []string{mb.Address}, BodyText: "body", SentAt: now, ReceivedAt: now}}
				if _, err := a.db.Exec("UPDATE local_delivery_jobs SET payload=? WHERE id='fail-job'", jsonEncode(payload)); err != nil {
					t.Fatal(err)
				}
			}
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			// 第一次读时钟用于领取，下一次在正常投递中或解析失败的写回阶段触发停机。
			claimed := false
			a.setNow(func() time.Time {
				if claimed {
					cancel()
				}
				claimed = true
				return now
			})
			a.processLocalDelivery(ctx, "fail-job")
			if ctx.Err() == nil {
				t.Fatal("shutdown was not triggered")
			}
			var status, token, until string
			var attempts, events int
			if err := a.db.QueryRow(`SELECT status,lease_token,lease_until,attempts,(SELECT COUNT(*) FROM delivery_events WHERE sent_message_id='fail-source' AND status='failed') FROM local_delivery_jobs WHERE id='fail-job'`).Scan(&status, &token, &until, &attempts, &events); err != nil {
				t.Fatal(err)
			}
			wantStatus, wantAttempts, wantEvents := "failed", localDeliveryMaxAttempts, 1
			if interrupted {
				wantStatus, wantAttempts, wantEvents = "queued", localDeliveryMaxAttempts-1, 0
			}
			if status != wantStatus || token != "" || until != "" || attempts != wantAttempts || events != wantEvents {
				t.Fatalf("status=%s lease=%q expires=%s attempts=%d receipts=%d", status, token, until, attempts, events)
			}
		})
	}
}

func TestLocalCatchAllReplaySeparatesSenders(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	a.updateConfig(func(c *Config) { c.CatchAllEnabled = true })
	now := a.now().UTC()
	const target = "unlisted@blue-mail.local"
	const mid = "<shared@example.test>"
	for _, source := range []string{"first", "second"} {
		msg := storedMessage{MessageID: mid, From: source + "@blue-mail.local", To: []string{target}, BodyText: source, SentAt: now, ReceivedAt: now}
		for range 2 {
			if err := a.deliverLocalRecipients(t.Context(), source, msg.To, msg, nil); err != nil {
				t.Fatal(err)
			}
		}
		var copies, receipts int
		if err := a.db.QueryRow(`SELECT COUNT(*),(SELECT COUNT(*) FROM delivery_events WHERE sent_message_id=? AND status='delivered' AND recipient=?) FROM messages WHERE mailbox_id IS NULL AND message_id=? AND recipient_addr=? AND from_addr=? AND body_text=?`, source, target, mid, target, msg.From, source).Scan(&copies, &receipts); err != nil || copies != 1 || receipts != 1 {
			t.Errorf("%s copies=%d receipts=%d err=%v", source, copies, receipts, err)
		}
	}
}

func TestLocalDeliveryTerminalReceiptsRollbackTogether(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	now := a.now().UTC()
	a.setNow(func() time.Time { return now })
	seedLocalTerminalFailure(t, a, 4)
	recipients := localDeliveryBatch(deliveryEventBatchSize + 1)
	if _, err := a.db.Exec(`UPDATE local_delivery_jobs SET target_mailbox_id='catchall',payload=json_set(payload,'$.CatchAll',json(?)) WHERE id='fail-job'`, jsonEncode(recipients)); err != nil {
		t.Fatal(err)
	}
	if _, err := a.db.Exec(`CREATE TRIGGER block_last_receipt BEFORE INSERT ON delivery_events WHEN (SELECT COUNT(*) FROM delivery_events WHERE sent_message_id='fail-source')>=80 BEGIN SELECT RAISE(ABORT,'unavailable'); END`); err != nil {
		t.Fatal(err)
	}
	check := func(status string, attempts, receipts int) {
		t.Helper()
		var state, token, payload string
		var n, count int
		err := a.db.QueryRow(`SELECT status,lease_token,payload,attempts,(SELECT COUNT(*) FROM delivery_events WHERE sent_message_id='fail-source' AND provider='local' AND status='failed' AND reason='local_delivery_failed') FROM local_delivery_jobs WHERE id='fail-job'`).Scan(&state, &token, &payload, &n, &count)
		if err != nil || state != status || n != attempts || count != receipts || token != "" || payload == "" {
			t.Fatalf("state=%s attempts=%d receipts=%d token=%q payload=%d err=%v", state, n, count, token, len(payload), err)
		}
	}
	a.processLocalDelivery(t.Context(), "fail-job")
	check("queued", localDeliveryMaxAttempts-1, 0)
	if _, err := a.db.Exec("DROP TRIGGER block_last_receipt"); err != nil {
		t.Fatal(err)
	}
	a.processLocalDelivery(t.Context(), "fail-job")
	check("queued", localDeliveryMaxAttempts-1, 0)
	var retry string
	if err := a.db.QueryRow("SELECT next_attempt_at FROM local_delivery_jobs WHERE id='fail-job'").Scan(&retry); err != nil {
		t.Fatal(err)
	}
	now = parseTime(retry)
	a.processLocalDelivery(t.Context(), "fail-job")
	check("failed", localDeliveryMaxAttempts, len(recipients))
	a.processLocalDelivery(t.Context(), "fail-job")
	check("failed", localDeliveryMaxAttempts, len(recipients))
}
