package app

import (
	"strings"
	"testing"
	"time"
)

func TestSendQueueRechecksAuthorizationBeforeRelay(t *testing.T) {
	smtp := startQueueFakeSMTP(t)
	a, _, _, other, _ := setupQuotaTest(t)
	stopTestWorkers(a)
	host, port := smtp.addr()
	a.updateConfig(func(c *Config) { c.SMTPHost = host; c.SMTPPort = port; c.SMTPRequireTLS = false; c.SMTPUsername = "" })
	user, mb := defaultAdminUserAndMailbox(t, a)
	const grant = "support@example.test"
	const target = "person@example.test"
	stamp := queueTimestamp(a.now())
	if _, err := a.db.Exec("INSERT INTO send_as_grants(id,mailbox_id,address,display_name,enabled,created_at,updated_at) VALUES(?,?,?,'Support',1,?,?)", newID("sag"), mb.ID, grant, stamp, stamp); err != nil {
		t.Fatal(err)
	}
	enqueue := func(from, source string) string {
		t.Helper()
		id, err := a.enqueueSend(t.Context(), sendQueueInput{UserID: user.ID, MailboxID: mb.ID, Source: source, MailFrom: from, HeaderFrom: from, Recipients: []string{target}, MIMEBytes: []byte("From: " + from + "\r\nSubject: test\r\n\r\nbody")})
		if err != nil || id == "" {
			t.Fatalf("enqueue id=%q err=%v", id, err)
		}
		return id
	}
	check := func(id, want string) {
		t.Helper()
		a.processSendQueueItem(t.Context(), id)
		status, _, reason, next := queueRow(t, a, id)
		if status != want || (want == "failed" && next.Before(a.now().Add(48*time.Hour))) {
			t.Errorf("status=%s reason=%q next=%v want %s", status, reason, next, want)
		}
	}
	check(enqueue(grant, sendSourceSubmission), "delivered")
	grantID := enqueue(grant, sendSourceSubmission)
	if _, err := a.db.Exec("UPDATE send_as_grants SET enabled=0 WHERE mailbox_id=?", mb.ID); err != nil {
		t.Fatal(err)
	}
	check(grantID, "failed")
	state := forwardAddressState{ID: forwardAddressID(target), Email: target, VerifiedAt: stamp, CreatedAt: stamp, UpdatedAt: stamp}
	if ok, err := a.saveForwardAddressState(t.Context(), user.ID, "", state); err != nil || !ok {
		t.Fatalf("save target ok=%v err=%v", ok, err)
	}
	check(enqueue(mb.Address, ruleForwardSource("verified")), "delivered")
	forwardID := enqueue(mb.Address, ruleForwardSource("removed"))
	if err := a.deleteForwardAddressState(t.Context(), user.ID, state.ID); err != nil {
		t.Fatal(err)
	}
	check(forwardID, "failed")
	ownerID := enqueue(mb.Address, sendSourceWebmail)
	if _, err := a.db.Exec("UPDATE mailboxes SET user_id=? WHERE id=?", other.ID, mb.ID); err != nil {
		t.Fatal(err)
	}
	check(ownerID, "failed")
	if attempts, accepted := smtp.snapshot(); len(attempts) != 2 || accepted != 2 {
		t.Fatalf("attempts=%v accepted=%d", attempts, accepted)
	}
}

func TestSendQueueTemporarySenderLookupFailure(t *testing.T) {
	smtp := startQueueFakeSMTP(t)
	a, id := queueFixture(t, smtp)
	if _, err := a.db.Exec("UPDATE send_queue SET mail_from='alias@blue-mail.local' WHERE id=?", id); err != nil {
		t.Fatal(err)
	}
	if _, err := a.db.Exec("ALTER TABLE aliases RENAME TO unavailable_aliases"); err != nil {
		t.Fatal(err)
	}
	a.processSendQueueItem(t.Context(), id)
	status, attempts, _, next := queueRow(t, a, id)
	if status != "failed" || attempts != 1 || !next.After(a.now()) || next.After(a.now().Add(time.Minute)) {
		t.Fatalf("status=%s attempts=%d next=%v", status, attempts, next)
	}
	if got, _ := smtp.snapshot(); len(got) != 0 {
		t.Fatalf("unexpected smtp delivery %v", got)
	}
}

func TestSendQueueAliasRequiresActiveSourceAndExactDestination(t *testing.T) {
	smtp := startQueueFakeSMTP(t)
	a := newTestApp(t)
	stopTestWorkers(a)
	host, port := smtp.addr()
	a.updateConfig(func(c *Config) { c.SMTPHost = host; c.SMTPPort = port; c.SMTPRequireTLS = false; c.SMTPUsername = "" })
	s := submissionEnvelopeSession(t, a)
	const alias = "support@second.test"
	now := queueTimestamp(a.now())
	if _, err := a.db.Exec(`INSERT INTO domains(id,name,status,dkim_selector,dkim_public_key,dkim_private_key,dns_status,created_at,updated_at)
 SELECT 'second-domain','second.test','active',dkim_selector,dkim_public_key,dkim_private_key,dns_status,?,? FROM domains WHERE id=?`, now, now, s.mailbox.DomainID); err != nil {
		t.Fatal(err)
	}
	if _, err := a.db.Exec(`INSERT INTO aliases(id,domain_id,source,destination,enabled,created_at,updated_at)
 VALUES ('support-alias','second-domain',?,'other@second.test, ad''min@blue-mail.local',1,?,?)`, alias, now, now); err != nil {
		t.Fatal(err)
	}
	if err := s.Mail(alias, nil); err == nil {
		t.Error("different destination treated as the authenticated mailbox")
	}
	if _, err := a.db.Exec("UPDATE aliases SET destination='other@second.test, ADMIN@blue-mail.local' WHERE source=?", alias); err != nil {
		t.Fatal(err)
	}
	if err := s.Mail(alias, nil); err != nil {
		t.Fatal(err)
	}
	const rcpt = "ok@example.test"
	const mid = "<alias-domain@example.test>"
	if err := s.Rcpt(rcpt, nil); err != nil {
		t.Fatal(err)
	}
	if err := s.Data(strings.NewReader(submissionRaw(alias, rcpt, mid))); err != nil {
		t.Fatal(err)
	}
	var id string
	if err := a.db.QueryRow("SELECT id FROM send_queue WHERE message_id=?", mid).Scan(&id); err != nil {
		t.Fatal(err)
	}
	if _, err := a.db.Exec("UPDATE domains SET status='disabled' WHERE id='second-domain'"); err != nil {
		t.Fatal(err)
	}
	if err := s.Mail(alias, nil); err == nil {
		t.Error("disabled alias domain still accepted at MAIL")
	}
	a.processSendQueueItem(t.Context(), id)
	if status, _, reason, _ := queueRow(t, a, id); status != "failed" {
		t.Errorf("status=%s reason=%q", status, reason)
	}
	if attempts, _ := smtp.snapshot(); len(attempts) != 0 {
		t.Errorf("unexpected relay attempts: %v", attempts)
	}
}
