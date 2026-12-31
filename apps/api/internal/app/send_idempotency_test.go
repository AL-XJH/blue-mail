package app

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestSendLocalQueueFailureAllowsRetry(t *testing.T) {
	for _, tc := range []struct {
		name, path string
		mixed      bool
	}{
		{"webmail-local", "/api/mail/send", false},
		{"webmail-mixed", "/api/mail/send", true},
		{"openapi-local", "/api/open/send", false},
		{"openapi-mixed", "/api/open/v1/send", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := newTestApp(t)
			stopTestWorkers(a)
			user, mb := defaultAdminUserAndMailbox(t, a)
			to := []string{mb.Address}
			if tc.mixed {
				to = append(to, "recipient@example.test")
			}
			user.Role = "user"
			user.Limits.SMTPDailyLimit = len(to)
			body := jsonEncode(mailComposeInput{MailboxID: mb.ID, To: to, Subject: "local queue retry", Text: "once"})
			send := func(want int) {
				t.Helper()
				r := adminMutationRequest(user, tc.path, body)
				r.Header.Set("Idempotency-Key", "local-queue-retry")
				w := httptest.NewRecorder()
				if tc.path == "/api/mail/send" {
					a.handleMailSend(w, r)
				} else {
					a.handleOpenAPISendMail(w, r)
				}
				if w.Code != want {
					t.Errorf("send status = %d, want %d", w.Code, want)
				}
			}
			check := func(want int) {
				t.Helper()
				var copies, charges, keys, accepted, relay, jobs, delivered int
				if err := a.db.QueryRow(`SELECT
					(SELECT count(*) FROM messages WHERE subject='local queue retry'),
					(SELECT count(*) FROM smtp_send_events),
					(SELECT count(*) FROM send_idempotency_keys),
					(SELECT count(*) FROM send_audit_events WHERE event='accepted'),
					(SELECT count(*) FROM send_queue),
					(SELECT count(*) FROM local_delivery_jobs),
					(SELECT count(*) FROM local_delivery_jobs WHERE status='delivered')`).Scan(&copies, &charges, &keys, &accepted, &relay, &jobs, &delivered); err != nil {
					t.Fatal(err)
				}
				// Self-delivery creates one Sent and one Inbox copy.
				if copies != 2*want || charges != want || keys != want || accepted != want || relay != (len(to)-1)*want || jobs != want || delivered != want {
					t.Errorf("want %d accepted sends, got copies=%d charges=%d keys=%d accepted=%d relay=%d jobs=%d delivered=%d", want, copies, charges, keys, accepted, relay, jobs, delivered)
				}
			}
			if _, err := a.db.Exec(`CREATE TRIGGER block_local_job BEFORE INSERT ON local_delivery_jobs
				BEGIN SELECT RAISE(ABORT, 'local queue unavailable'); END`); err != nil {
				t.Fatal(err)
			}
			send(http.StatusInternalServerError)
			check(0)
			if _, err := a.db.Exec("DROP TRIGGER block_local_job"); err != nil {
				t.Fatal(err)
			}
			send(http.StatusCreated)
			send(http.StatusOK)
			check(1)
		})
	}
}

func TestWebmailSendKeepsQueuedJobAfterInlineFailure(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	user, mb := defaultAdminUserAndMailbox(t, a)
	if _, err := a.db.Exec(`CREATE TRIGGER block_local_receipt BEFORE INSERT ON delivery_events
		WHEN NEW.provider='local' BEGIN SELECT RAISE(ABORT, 'receipt unavailable'); END`); err != nil {
		t.Fatal(err)
	}
	body := jsonEncode(mailComposeInput{MailboxID: mb.ID, To: []string{mb.Address}, Subject: "inline retry", Text: "once", ClientToken: "inline-retry"})
	for _, want := range []int{http.StatusCreated, http.StatusOK} {
		w := httptest.NewRecorder()
		a.handleMailSend(w, adminMutationRequest(user, "/api/mail/send", body))
		if w.Code != want {
			t.Fatalf("send status = %d, want %d", w.Code, want)
		}
	}
	var id string
	if err := a.db.QueryRow("SELECT id FROM local_delivery_jobs WHERE status='queued' AND attempts=1").Scan(&id); err != nil {
		t.Fatalf("pending retry: %v", err)
	}
	if _, err := a.db.Exec("DROP TRIGGER block_local_receipt"); err != nil {
		t.Fatal(err)
	}
	retryAt := a.now().Add(10 * time.Minute)
	a.setNow(func() time.Time { return retryAt })
	a.processLocalDelivery(t.Context(), id)
	var status string
	var copies int
	if err := a.db.QueryRow(`SELECT status, (SELECT count(*) FROM messages WHERE subject='inline retry')
		FROM local_delivery_jobs WHERE id=?`, id).Scan(&status, &copies); err != nil {
		t.Fatal(err)
	}
	if status != "delivered" || copies != 2 {
		t.Fatalf("after retry status=%s copies=%d, want delivered and 2", status, copies)
	}
}

func TestWebmailSendClientTokenIsIdempotent(t *testing.T) {
	a := newTestApp(t)
	ts := httptest.NewServer(a.Router())
	defer ts.Close()
	admin := &testClient{t: t, server: ts}
	var login map[string]any
	if code := admin.do("POST", "/api/auth/login", map[string]string{"email": "admin@blue-mail.local", "password": "ChangeMe123!"}, &login); code != http.StatusOK {
		t.Fatalf("admin login=%d", code)
	}
	domainID := mustDefaultDomainID(t, a)
	alice := createTestMailbox(t, admin, domainID, "idem-sender", "Idem Sender", "Password123!", nil)
	bob := createTestMailbox(t, admin, domainID, "idem-recipient", "Idem Recipient", "Password123!", nil)
	client := &testClient{t: t, server: ts}
	if code := client.do("POST", "/api/auth/login", map[string]string{"email": alice.Address, "password": "Password123!"}, &login); code != http.StatusOK {
		t.Fatalf("alice login=%d", code)
	}
	payload := map[string]any{
		"to":          []string{bob.Address},
		"subject":     "idempotent send",
		"text":        "once",
		"html":        "<p>once</p>",
		"clientToken": "compose-send-token-1",
	}
	var first, second MailMessage
	if code := client.do("POST", "/api/mail/send", payload, &first); code != http.StatusCreated {
		t.Fatalf("first send=%d", code)
	}
	var replayBody map[string]any
	if code := client.do("POST", "/api/mail/send", payload, &replayBody); code != http.StatusOK {
		t.Fatalf("replay send=%d body=%v", code, replayBody)
	}
	second.ID, _ = replayBody["id"].(string)
	if first.ID == "" || first.ID != second.ID {
		t.Fatalf("duplicate sends: first=%q second=%q", first.ID, second.ID)
	}
	var count int
	if err := a.db.QueryRow(`SELECT COUNT(*) FROM messages WHERE mailbox_id=? AND subject='idempotent send'`, alice.ID).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 1 {
		t.Fatalf("sent copies=%d, want 1", count)
	}
}
