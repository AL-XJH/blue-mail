package app

import (
	"fmt"
	"io"
	"net"
	"net/mail"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func enableVacation(t *testing.T, c *testClient) {
	t.Helper()
	var response map[string]any
	if code := c.do("POST", vacationPath, map[string]any{"enabled": true, "subject": "Away: {{subject}}", "body": "Thanks {{sender}}, I am away."}, &response); code != 200 || response["active"] != true {
		t.Fatalf("enable: %d %+v", code, response)
	}
}

func checkVacationCount(t *testing.T, a *App, want int, query string, args ...any) {
	t.Helper()
	var got int
	if err := a.db.QueryRow(query, args...).Scan(&got); err != nil || got != want {
		t.Fatalf("%s: got %d, want %d, err=%v", query, got, want, err)
	}
}

func TestVacationLocalDeliveryNoRelayOrLoop(t *testing.T) {
	a, ts, admin := vacationFixture(t)
	user, from := defaultAdminUserAndMailbox(t, a)
	to := createTestMailbox(t, admin, from.DomainID, "away", "Away", "Password123!", nil)
	c := loginAs(t, ts, to.Address, "Password123!")
	enableVacation(t, c)
	var other vacationSettings
	if code := admin.do("GET", vacationPath, nil, &other); code != 200 || other.Enabled || other.Body != "" {
		t.Fatalf("leaked settings %d %+v", code, other)
	}
	enableVacation(t, admin)
	root := t.TempDir()
	a.updateConfig(func(cfg *Config) { cfg.SMTPHost = ""; cfg.MaildirRoot = root })
	ctx := t.Context()
	// 提交的自动邮件经本地队列重建后仍不能触发回复。
	raw := fmt.Sprintf("From: %s\r\nTo: %s\r\nAuto-Submitted: auto-replied\r\nSubject: automatic\r\nMessage-ID: <bot@example.test>\r\n\r\nAuto", from.Address, to.Address)
	if err := a.submitSMTPBytes(ctx, user, from, from.Address, []string{to.Address}, []byte(raw)); err != nil {
		t.Fatal(err)
	}
	checkVacationCount(t, a, 1, "SELECT count(*) FROM messages WHERE mailbox_id=? AND subject='automatic'", to.ID)
	checkVacationCount(t, a, 0, "SELECT count(*) FROM vacation_replies")
	var sent MailMessage
	for i := 0; i < 2; i++ {
		if code := admin.do("POST", "/api/mail/send", map[string]any{"mailboxId": from.ID, "to": []string{to.Address}, "subject": "Meeting", "text": "Keep private"}, &sent); code != 201 {
			t.Fatalf("local send %d", code)
		}
	}
	checkVacationCount(t, a, 2, "SELECT count(*) FROM messages WHERE mailbox_id=? AND subject='Meeting'", to.ID)
	checkVacationCount(t, a, 1, "SELECT count(*) FROM vacation_replies")
	checkVacationCount(t, a, 1, "SELECT count(*) FROM smtp_send_events WHERE user_id=?", to.UserID)
	checkVacationCount(t, a, 1, "SELECT count(*) FROM send_audit_events WHERE source='vacation' AND event='accepted'")
	checkVacationCount(t, a, 0, "SELECT count(*) FROM send_queue")
	checkVacationCount(t, a, 0, "SELECT count(*) FROM local_delivery_jobs WHERE status<>'delivered'")
	var path, parent, body string
	if err := a.db.QueryRow(`SELECT raw_path,in_reply_to,body_text FROM messages WHERE mailbox_id=? AND from_addr=? AND subject='Away: Meeting'`, from.ID, to.Address).Scan(&path, &parent, &body); err != nil {
		t.Fatal(err)
	}
	if parent == "" || !strings.Contains(body, from.Address) || strings.Contains(body, "Keep private") {
		t.Fatalf("unexpected local reply parent=%q body=%q", parent, body)
	}
	data, err := os.ReadFile(path)
	if err != nil || !strings.Contains(string(data), "Auto-Submitted: auto-replied\r\n") {
		t.Fatalf("local Maildir reply missing loop guard: %v", err)
	}
}

func importVacationMail(t *testing.T, a *App, mb *Mailbox, sender, headers string) {
	t.Helper()
	folder, err := a.ensureFolder(t.Context(), mb.ID, "Inbox")
	if err != nil {
		t.Fatal(err)
	}
	id := newID("incoming")
	raw := fmt.Sprintf("From: Person <%s>\r\nTo: %s\r\nSubject: Plans\r\nMessage-ID: <%s@example.test>\r\n%s\r\nPersonal contents", sender, mb.Address, id, headers)
	path := filepath.Join(t.TempDir(), id)
	if err := os.WriteFile(path, []byte(raw), 0600); err != nil {
		t.Fatal(err)
	}
	ok, _, err := a.syncMaildirFile(t.Context(), maildirMailbox{ID: mb.ID, Address: mb.Address}, maildirFolder{ID: folder, Name: "Inbox"}, path)
	if !ok || err != nil {
		t.Fatalf("import: %v %v", ok, err)
	}
}

type vacationSMTPConn struct {
	net.Conn
	io.Reader
}

func (c vacationSMTPConn) Read(p []byte) (int, error) { return c.Reader.Read(p) }

func TestVacationMaildirToSMTP(t *testing.T) {
	a, _, admin := vacationFixture(t)
	user, mb := defaultAdminUserAndMailbox(t, a)
	second := createTestMailbox(t, admin, mb.DomainID, "other", "Other", "", map[string]any{"userId": user.ID})
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	host, port, err := net.SplitHostPort(listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	received, commands := make(chan string, 1), make(chan string, 1)
	go func() {
		conn, err := listener.Accept()
		if err != nil {
			return
		}
		var wire strings.Builder
		handleFakeSMTPConn(vacationSMTPConn{conn, io.TeeReader(conn, &wire)}, received)
		commands <- wire.String()
	}()
	a.updateConfig(func(c *Config) { c.SMTPHost = host; c.SMTPPort = port })
	start := a.now().UTC()
	a.setNow(func() time.Time { return start })
	const sender = "human@example.test"
	importVacationMail(t, a, mb, sender, "")
	enableVacation(t, admin)
	importVacationMail(t, a, mb, second.Address, "")
	importVacationMail(t, a, mb, sender, "Precedence: bulk\r\n")
	importVacationMail(t, a, mb, sender, "Auto-Submitted: auto-generated\r\n")
	importVacationMail(t, a, mb, sender, "Return-Path: <>\r\n")
	importVacationMail(t, a, mb, sender, "Authentication-Results: relay; dmarc=fail\r\n")
	importVacationMail(t, a, mb, sender, "Date: "+start.Add(-48*time.Hour).Format(time.RFC1123Z)+"\r\n")
	checkVacationCount(t, a, 0, "SELECT count(*) FROM vacation_replies")
	checkVacationCount(t, a, 0, "SELECT count(*) FROM send_queue")
	importVacationMail(t, a, mb, sender, "Reply-To: unrelated@example.test\r\nReturn-Path: <human@example.test>\r\n")
	var queueID, rcpts string
	if err := a.db.QueryRow("SELECT id,recipients_json FROM send_queue WHERE source='vacation' AND mail_from=?", mb.Address).Scan(&queueID, &rcpts); err != nil || rcpts != jsonEncode([]string{sender}) {
		t.Fatalf("queue %v recipients %s", err, rcpts)
	}
	a.processSendQueueItem(t.Context(), queueID)
	select {
	case raw := <-received:
		msg, err := mail.ReadMessage(strings.NewReader(raw))
		if err != nil {
			t.Fatal(err)
		}
		if msg.Header.Get("To") != sender || msg.Header.Get("Auto-Submitted") != "auto-replied" || msg.Header.Get("Subject") != "Away: Plans" {
			t.Fatalf("bad SMTP headers: %+v", msg.Header)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("SMTP receiver saw no reply")
	}
	select {
	case wire := <-commands:
		if !strings.Contains(wire, "\r\nMAIL FROM:<>\r\n") || !strings.Contains(wire, "\r\nRCPT TO:<"+sender+">\r\n") {
			t.Error("expected null SMTP reverse path and the original sender as recipient")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("SMTP session did not finish")
	}
	a.setNow(func() time.Time { return start.Add(24*time.Hour - time.Nanosecond) })
	importVacationMail(t, a, &second, "Human+tag@example.test", "")
	checkVacationCount(t, a, 1, "SELECT count(*) FROM send_queue")
	a.setNow(func() time.Time { return start.Add(24 * time.Hour) })
	importVacationMail(t, a, &second, sender, "")
	checkVacationCount(t, a, 2, "SELECT count(*) FROM send_queue")
	checkVacationCount(t, a, 1, "SELECT count(*) FROM vacation_replies")
}

func TestVacationConcurrentArrivalsAndQuotaRollback(t *testing.T) {
	a, ts, admin := vacationFixture(t)
	updateRegularPermissionGroupWithLimits(t, admin, regularUserDefaultPermissions(), PermissionLimits{SMTPDailyLimit: 1, MaxAttachmentMB: 10})
	mb := createTestMailbox(t, admin, mustDefaultDomainID(t, a), "away", "Away", "Password123!", nil)
	c := loginAs(t, ts, mb.Address, "Password123!")
	enableVacation(t, c)
	if _, err := a.db.Exec(`CREATE TRIGGER vacation_fault BEFORE INSERT ON send_queue BEGIN SELECT RAISE(ABORT,'queue failure'); END`); err != nil {
		t.Fatal(err)
	}
	importVacationMail(t, a, &mb, "human@example.test", "")
	checkVacationCount(t, a, 1, "SELECT count(*) FROM messages WHERE mailbox_id=?", mb.ID)
	checkVacationCount(t, a, 0, "SELECT count(*) FROM vacation_replies")
	checkVacationCount(t, a, 0, "SELECT count(*) FROM smtp_send_events")
	if _, err := a.db.Exec("DROP TRIGGER vacation_fault"); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			importVacationMail(t, a, &mb, "human@example.test", "")
		})
	}
	wg.Wait()
	importVacationMail(t, a, &mb, "different@example.test", "")
	checkVacationCount(t, a, 10, "SELECT count(*) FROM messages WHERE mailbox_id=?", mb.ID)
	checkVacationCount(t, a, 1, "SELECT count(*) FROM vacation_replies")
	checkVacationCount(t, a, 1, "SELECT count(*) FROM smtp_send_events")
	checkVacationCount(t, a, 1, "SELECT count(*) FROM send_queue WHERE recipients_json=?", jsonEncode([]string{"human@example.test"}))
}

func TestVacationRelayRechecksPermissionsAndWindow(t *testing.T) {
	a, ts, admin := vacationFixture(t)
	smtp := startQueueFakeSMTP(t)
	host, port := smtp.addr()
	a.updateConfig(func(c *Config) { c.SMTPHost = host; c.SMTPPort = port })
	mb := createTestMailbox(t, admin, mustDefaultDomainID(t, a), "away", "Away", "Password123!", nil)
	c := loginAs(t, ts, mb.Address, "Password123!")
	enableVacation(t, c)
	queue := func(sender string) string {
		t.Helper()
		importVacationMail(t, a, &mb, sender, "")
		var id string
		if err := a.db.QueryRow("SELECT id FROM send_queue WHERE source='vacation' AND recipients_json=?", jsonEncode([]string{sender})).Scan(&id); err != nil {
			t.Fatal(err)
		}
		return id
	}
	checkSkipped := func(id string) {
		t.Helper()
		a.processSendQueueItem(t.Context(), id)
		if status, _, _, _ := queueRow(t, a, id); status != "failed" {
			t.Errorf("vacation relay status %q after revocation", status)
		}
	}
	id := queue("one@example.test")
	updateRegularPermissionGroup(t, admin, []string{PermissionMailAccess, PermissionMailRead, PermissionMailSend})
	checkSkipped(id)
	importVacationMail(t, a, &mb, "two@example.test", "")
	checkVacationCount(t, a, 1, "SELECT COUNT(*) FROM send_queue")
	updateRegularPermissionGroup(t, admin, regularUserDefaultPermissions())
	id = queue("two@example.test")
	if code := c.do("POST", vacationPath, map[string]bool{"enabled": false}, nil); code != 200 {
		t.Fatal(code)
	}
	checkSkipped(id)
	end := a.now().Add(time.Hour)
	if code := c.do("POST", vacationPath, map[string]any{"enabled": true, "endAt": end.Format(time.RFC3339Nano)}, nil); code != 200 {
		t.Fatal(code)
	}
	id = queue("three@example.test")
	a.setNow(func() time.Time { return end })
	checkSkipped(id)
	importVacationMail(t, a, &mb, "four@example.test", "")
	checkVacationCount(t, a, 3, "SELECT COUNT(*) FROM send_queue")
	if attempts, _ := smtp.snapshot(); len(attempts) != 0 {
		t.Errorf("unexpected SMTP attempts: %v", attempts)
	}
}
