package app

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestRuleForwardDuplicateEnqueuePreservesDelivery(t *testing.T) {
	smtp := startQueueFakeSMTP(t)
	a := newTestApp(t)
	stopTestWorkers(a)
	host, port := smtp.addr()
	a.updateConfig(func(c *Config) { c.SMTPHost = host; c.SMTPPort = port })
	user, mb := defaultAdminUserAndMailbox(t, a)
	const target = "outside@example.test"
	stamp := queueTimestamp(a.now())
	state := forwardAddressState{ID: forwardAddressID(target), Email: target, VerifiedAt: stamp, CreatedAt: stamp, UpdatedAt: stamp}
	if ok, err := a.saveForwardAddressState(t.Context(), user.ID, "", state); err != nil || !ok {
		t.Fatalf("verify target: %v %v", ok, err)
	}
	in := sendQueueInput{UserID: user.ID, MailboxID: mb.ID, MessageID: "local:mail_forward", Source: ruleForwardSource("rule1"), MailFrom: mb.Address, HeaderFrom: mb.Address, Recipients: []string{target}, MIMEBytes: []byte("From: " + mb.Address + "\r\n\r\nbody")}
	id, err := a.enqueueSend(t.Context(), in)
	if err != nil || id == "" {
		t.Fatalf("first enqueue: %s %v", id, err)
	}
	// 两个调用都已通过规则层的预查询，后一个在首次投递前或之后才写入。
	for _, want := range []string{"queued", "delivered"} {
		again, err := a.enqueueSend(t.Context(), in)
		if again != "" || !errors.Is(err, errRuleForwardAlreadyQueued) {
			t.Errorf("duplicate while %s: id=%s err=%v", want, again, err)
		}
		if got, _, _, _ := queueRow(t, a, id); got != want {
			t.Errorf("status=%s want %s", got, want)
		}
		a.processSendQueueItem(t.Context(), id)
	}
	var audits int
	if err := a.db.QueryRow("SELECT COUNT(*) FROM send_audit_events WHERE queue_id=? AND event='queued'", id).Scan(&audits); err != nil || audits != 1 {
		t.Errorf("queued audits=%d err=%v", audits, err)
	}
	if attempts, accepted := smtp.snapshot(); len(attempts) != 1 || accepted != 1 {
		t.Fatalf("attempts=%v accepted=%d", attempts, accepted)
	}
}

func TestRuleForwardChecksFinalMessageSizeBeforeQueue(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	root := t.TempDir()
	a.updateConfig(func(c *Config) { c.SubmissionMaxMessageMB = 1; c.SMTPHost = "smtp.example.test"; c.MaildirRoot = root })
	user, mb := defaultAdminUserAndMailbox(t, a)
	const target = "remote@example.test"
	stamp := queueTimestamp(a.now())
	if ok, err := a.saveForwardAddressState(t.Context(), user.ID, "", forwardAddressState{ID: forwardAddressID(target), Email: target, VerifiedAt: stamp, CreatedAt: stamp}); !ok || err != nil {
		t.Fatalf("verified=%v err=%v", ok, err)
	}
	folder, err := a.ensureFolder(t.Context(), mb.ID, "Inbox")
	if err != nil {
		t.Fatal(err)
	}
	const header = "From: sender@example.test\r\nSubject: near limit\r\n\r\n"
	prefix, suppressed, err := prepareRuleForwardMIME([]byte(header), mb.Address)
	if err != nil || suppressed {
		t.Fatal(err)
	}
	const limit = 1 << 20
	for _, tc := range []struct {
		name     string
		size     int
		fromFile bool
	}{
		{"headers-over", limit - len(prefix) + 1, true},
		{"raw-over", limit + 1, true},
		{"rebuilt-over", limit + 1, false},
		{"exact", limit - len(prefix), true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			msg := storedMessage{MailboxID: mb.ID, FolderID: folder, MessageID: "<" + tc.name + "@example.test>", MessageUID: newID("uid"), From: "sender@example.test", To: []string{mb.Address}, ReceivedAt: a.now(), SentAt: a.now(), BodyText: strings.Repeat("x", tc.size)}
			if tc.fromFile {
				msg.RawPath = filepath.Join(root, tc.name)
				if err := os.WriteFile(msg.RawPath, []byte(header+msg.BodyText), 0600); err != nil {
					t.Fatal(err)
				}
				msg.BodyText = "preview"
			}
			id, err := a.insertMessage(t.Context(), msg, nil)
			if err != nil {
				t.Fatal(err)
			}
			err = a.enqueueRuleForward(t.Context(), mb.ID, id, "size-rule", []string{target})
			want := 0
			if tc.name == "exact" {
				want = 1
				if err != nil {
					t.Fatal(err)
				}
			} else if !errors.Is(err, errMessageTooLarge) {
				t.Errorf("oversize error=%v", err)
			}
			var count int
			if err := a.db.QueryRow("SELECT count(*) FROM send_queue WHERE message_id=?", "local:"+id).Scan(&count); err != nil || count != want {
				t.Fatalf("queued=%d want=%d err=%v", count, want, err)
			}
		})
	}
}

func seedVerifiedForwardRecipients(tb testing.TB, a *App, userID string) []string {
	tb.Helper()
	stamp := queueTimestamp(a.now())
	targets := []string{"a@example.test", "b@example.test", "c@example.test", "d@example.test", "e@example.test"}
	for _, email := range targets {
		state := forwardAddressState{ID: forwardAddressID(email), Email: email, VerifiedAt: stamp, CreatedAt: stamp, UpdatedAt: stamp}
		if ok, err := a.saveForwardAddressState(tb.Context(), userID, "", state); !ok || err != nil {
			tb.Fatalf("save target: %v %v", ok, err)
		}
	}
	return targets
}

func BenchmarkRuleForwardRecipientCheck(b *testing.B) {
	a := benchNewApp(b)
	calls := countDeliverySQL(b, a)
	recipients := seedVerifiedForwardRecipients(b, a, "owner")
	for _, size := range []int{1, len(recipients)} {
		b.Run(map[int]string{1: "single", 5: "five"}[size], func(b *testing.B) {
			calls.Store(0)
			for b.Loop() {
				if ok, err := a.ruleForwardAddressesVerified(b.Context(), "owner", recipients[:size]); !ok || err != nil {
					b.Fatalf("verification %v %v", ok, err)
				}
			}
			b.ReportMetric(float64(calls.Load())/float64(b.N), "sql/op")
		})
	}
}

func TestRuleForwardBatchChecksEveryRecipient(t *testing.T) {
	a := newTestApp(t)
	calls := countDeliverySQL(t, a)
	user, mb := defaultAdminUserAndMailbox(t, a)
	targets := seedVerifiedForwardRecipients(t, a, user.ID)
	seedVerifiedForwardRecipients(t, a, "another-owner")
	item := sendQueueItem{MailboxID: mb.ID, UserID: user.ID, MailFrom: mb.Address, Source: ruleForwardSource("rule"), Recipients: append(targets, targets[0])}
	check := func(want, fail bool) {
		t.Helper()
		calls.Store(0)
		ok, err := a.sendQueueSenderActive(t.Context(), item)
		if ok != want || (err != nil) != fail || calls.Load() != 2 {
			t.Fatalf("sender active=%v err=%v SQL=%d", ok, err, calls.Load())
		}
	}
	check(true, false)
	last := targets[len(targets)-1]
	key := forwardAddressSettingKey(user.ID, forwardAddressID(last))
	for _, tc := range []struct {
		state forwardAddressState
		fail  bool
	}{
		{forwardAddressState{ID: forwardAddressID(last), Email: last}, false},
		{forwardAddressState{ID: forwardAddressID(last), Email: targets[0], VerifiedAt: "verified"}, false},
		{forwardAddressState{ID: forwardAddressID(targets[0]), Email: last, VerifiedAt: "verified"}, true},
	} {
		if _, err := a.db.Exec("UPDATE system_settings SET value=? WHERE key=?", jsonEncode(tc.state), key); err != nil {
			t.Fatal(err)
		}
		check(false, tc.fail)
	}
	if _, err := a.db.Exec("DELETE FROM system_settings WHERE key=?", key); err != nil {
		t.Fatal(err)
	}
	check(false, false)
}

func seedRuleForwardBackfill(tb testing.TB, a *App) (string, string, []string) {
	tb.Helper()
	a.updateConfig(func(c *Config) { c.TelegramNotifyMaxAgeMinutes = 60; c.SMTPHost = "smtp.example.test" })
	var mailbox, owner string
	if err := a.db.QueryRow("SELECT id,user_id FROM mailboxes LIMIT 1").Scan(&mailbox, &owner); err != nil {
		tb.Fatal(err)
	}
	targets := seedVerifiedForwardRecipients(tb, a, owner)
	inbox, err := a.ensureFolder(tb.Context(), mailbox, "Inbox")
	if err != nil {
		tb.Fatal(err)
	}
	old := a.now().Add(-24 * time.Hour)
	msg := storedMessage{MailboxID: mailbox, FolderID: inbox, MessageUID: newID("uid"), MessageID: "<backfill@example.test>", From: "sender@example.test", ReceivedAt: old, SentAt: old, BodyText: strings.Repeat("x", 1<<20)}
	id, err := a.insertMessage(tb.Context(), msg, nil)
	if err != nil {
		tb.Fatal(err)
	}
	return mailbox, id, targets
}

func BenchmarkRuleForwardBackfill(b *testing.B) {
	a := benchNewApp(b)
	calls := countDeliverySQL(b, a)
	mailbox, id, targets := seedRuleForwardBackfill(b, a)
	calls.Store(0)
	for b.Loop() {
		if err := a.enqueueRuleForward(b.Context(), mailbox, id, "backfill", targets); err != nil {
			b.Fatal(err)
		}
	}
	b.ReportMetric(float64(calls.Load())/float64(b.N), "sql/op")
}

func TestRuleForwardSkipsOldAndQueuedBeforeBodyLoad(t *testing.T) {
	a := newTestApp(t)
	calls := countDeliverySQL(t, a)
	mailbox, id, targets := seedRuleForwardBackfill(t, a)
	check := func() {
		t.Helper()
		calls.Store(0)
		if err := a.enqueueRuleForward(t.Context(), mailbox, id, "backfill", targets); err != nil || calls.Load() != 1 {
			t.Fatalf("skip SQL=%d err=%v", calls.Load(), err)
		}
	}
	check()
	if _, err := a.db.Exec("UPDATE messages SET received_at=?,body_text='fresh' WHERE id=?", queueTimestamp(a.now()), id); err != nil {
		t.Fatal(err)
	}
	if err := a.enqueueRuleForward(t.Context(), mailbox, id, "backfill", targets); err != nil {
		t.Fatal(err)
	}
	check()
	var n int
	if err := a.db.QueryRow("SELECT COUNT(*) FROM send_queue WHERE mailbox_id=? AND source=? AND message_id=?", mailbox, ruleForwardSource("backfill"), "local:"+id).Scan(&n); err != nil || n != 1 {
		t.Fatalf("queued=%d err=%v", n, err)
	}
}
