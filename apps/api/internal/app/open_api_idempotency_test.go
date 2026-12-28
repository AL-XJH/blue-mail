package app

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestOpenAPISendKeepsQueueWhenReceiptsUnavailable(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	user, box := defaultAdminUserAndMailbox(t, a)
	body := jsonEncode(mailComposeInput{MailboxID: box.ID, To: []string{"recipient@example.test"}, Subject: "Queued message", Text: "mail"})
	send := func(want int) openAPISendStatus {
		t.Helper()
		r := adminMutationRequest(user, "/api/open/v1/send", body)
		r.Header.Set("Idempotency-Key", "missing-receipts")
		w := httptest.NewRecorder()
		a.handleOpenAPISendMail(w, r)
		var status openAPISendStatus
		if err := json.Unmarshal(w.Body.Bytes(), &status); err != nil || w.Code != want || (w.Header().Get("Idempotency-Replayed") == "true") != (want == http.StatusOK) {
			t.Fatalf("send status=%d want=%d err=%v", w.Code, want, err)
		}
		return status
	}
	if _, err := a.db.Exec("ALTER TABLE delivery_events RENAME TO unavailable_events"); err != nil {
		t.Fatal(err)
	}
	first := send(http.StatusCreated)
	var queueID, messageID, storedQueueID string
	if err := a.db.QueryRow("SELECT q.id,q.sent_message_id,k.queue_id FROM send_queue q JOIN send_idempotency_keys k ON k.sent_message_id=q.sent_message_id WHERE q.mailbox_id=?", box.ID).Scan(&queueID, &messageID, &storedQueueID); err != nil {
		t.Fatal(err)
	}
	if storedQueueID != queueID {
		t.Error("idempotency record lost the queue ID")
	}
	for _, status := range []openAPISendStatus{first, send(http.StatusOK)} {
		if status.QueueID != queueID || status.MessageID != messageID || status.Status != sendQueueStatusQueued || len(status.RecipientStatuses) != 0 {
			t.Errorf("unexpected send state: %+v", status)
		}
	}
	if _, err := a.db.Exec("ALTER TABLE unavailable_events RENAME TO delivery_events"); err != nil {
		t.Fatal(err)
	}
	if _, err := a.db.Exec(`INSERT INTO delivery_events(id,external_id,provider,queue_id,sent_message_id,recipient,status,occurred_at,created_at)
		VALUES('receipt','receipt','relay',?,?,'recipient@example.test','delivered',?,?)`, queueID, messageID, queueTimestamp(a.now()), queueTimestamp(a.now())); err != nil {
		t.Fatal(err)
	}
	if got := send(http.StatusOK); got.QueueID != queueID || got.Status != "delivered" || len(got.RecipientStatuses) != 1 {
		t.Fatalf("replay after recovery: %+v", got)
	}
}

func TestOpenAPISendReplayAfterClearingQueue(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	a.updateConfig(func(cfg *Config) { cfg.SMTPHost = "relay.example.test" })
	user, box := defaultAdminUserAndMailbox(t, a)
	const recipient = "recipient@example.test"
	body := jsonEncode(map[string]any{"mailboxId": box.ID, "to": []string{recipient}, "subject": "Retention", "text": "mail"})
	send := func() *httptest.ResponseRecorder {
		t.Helper()
		r := adminMutationRequest(user, "/send", body)
		r.Header.Set("Idempotency-Key", "cleared-queue")
		w := httptest.NewRecorder()
		a.handleOpenAPISendMail(w, r)
		return w
	}
	w := send()
	var original openAPISendStatus
	if err := json.Unmarshal(w.Body.Bytes(), &original); err != nil || w.Code != http.StatusCreated || original.QueueID == "" || original.MessageID == "" {
		t.Fatalf("initial send returned %d, body=%s err=%v", w.Code, w.Body, err)
	}

	w = httptest.NewRecorder()
	a.handleClearSendQueue(w, adminMutationRequest(user, "/mail/send-queue/clear", ""))
	var cleared struct{ Cleared int }
	if err := json.Unmarshal(w.Body.Bytes(), &cleared); err != nil || w.Code != http.StatusOK || cleared.Cleared != 1 {
		t.Fatalf("clear returned %d, body=%s err=%v", w.Code, w.Body, err)
	}

	w = send()
	var replay openAPISendStatus
	if err := json.Unmarshal(w.Body.Bytes(), &replay); err != nil || w.Code != http.StatusOK || w.Header().Get("Idempotency-Replayed") != "true" {
		t.Fatalf("replay returned %d, body=%s err=%v", w.Code, w.Body, err)
	}
	if replay.MessageID != original.MessageID || replay.QueueID != "" || replay.Status != sendAuditAccepted || replay.Subject != "Retention" || len(replay.Recipients) != 1 || replay.Recipients[0] != recipient {
		t.Fatalf("unexpected replay status %+v", replay)
	}
	var queued int
	if err := a.db.QueryRow("SELECT COUNT(*) FROM send_queue WHERE mailbox_id=?", box.ID).Scan(&queued); err != nil || queued != 0 {
		t.Fatalf("queued after replay=%d err=%v", queued, err)
	}

	if _, err := a.db.Exec("ALTER TABLE send_queue RENAME TO unavailable_queue"); err != nil {
		t.Fatal(err)
	}
	if w := send(); w.Code != http.StatusInternalServerError || w.Header().Get("Idempotency-Replayed") != "" {
		t.Fatalf("broken queue returned %d, body=%s", w.Code, w.Body)
	}
}

func TestOpenAPISendKeyFullRetentionWindow(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	uid := mustAdminUserID(t, a)
	ctx := context.Background()
	base := time.Date(2026, 2, 3, 4, 5, 6, 0, time.UTC)
	for _, tc := range []struct {
		name     string
		fraction time.Duration
	}{
		{"whole", 0}, {"short", 100 * time.Millisecond}, {"long", 100*time.Millisecond + time.Nanosecond},
	} {
		t.Run(tc.name, func(t *testing.T) {
			created := base.Add(tc.fraction)
			reserve := func(at time.Time, hash string, want error) {
				t.Helper()
				a.setNow(func() time.Time { return at })
				_, replayed, err := a.reserveOpenAPISendIdempotency(ctx, uid, tc.name, hash)
				if replayed || !errors.Is(err, want) {
					t.Fatalf("at %s replayed=%v err=%v want %v", at, replayed, err, want)
				}
			}
			reserve(created, "original", nil)
			expires := created.Add(24 * time.Hour)
			reserve(expires.Add(-time.Nanosecond), "other", errIdempotencyKeyReused)
			reserve(expires, "other", nil)
			reserve(expires.Add(time.Nanosecond), "other", errIdempotencyKeyInProgress)
		})
	}
}

func TestOpenAPISendReleasesCanceledReservation(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	user, box := defaultAdminUserAndMailbox(t, a)
	body := jsonEncode(map[string]any{"mailboxId": box.ID, "to": []string{box.Address}, "text": "mail"})
	r := adminMutationRequest(user, "/send", body)
	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()
	r.Header.Set("Idempotency-Key", "disconnected")
	// Disconnect after reservation, when the sender gets its MIME timestamp.
	stamp := a.now()
	calls := 0
	a.setNow(func() time.Time {
		calls++
		if calls == 2 {
			cancel()
		}
		return stamp
	})
	w := httptest.NewRecorder()
	a.handleOpenAPISendMail(w, r.WithContext(ctx))
	if ctx.Err() == nil || w.Code < 400 {
		t.Fatalf("send status=%d canceled=%v", w.Code, ctx.Err())
	}
	var n int
	if err := a.db.QueryRow("SELECT COUNT(*) FROM send_idempotency_keys WHERE user_id=? AND idempotency_key='disconnected'", user.ID).Scan(&n); err != nil || n != 0 {
		t.Fatalf("reservations after cancellation=%d err=%v", n, err)
	}
	w = httptest.NewRecorder()
	r = adminMutationRequest(user, "/send", body)
	r.Header.Set("Idempotency-Key", "disconnected")
	a.handleOpenAPISendMail(w, r)
	if w.Code != 201 {
		t.Fatalf("retry status=%d", w.Code)
	}
}

func TestOpenAPIFailedSendReleasesKeyAfterDisconnect(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	user, mb := defaultAdminUserAndMailbox(t, a)
	a.updateConfig(func(cfg *Config) { cfg.SMTPHost = "127.0.0.1" })
	const key = "client-disconnected"
	r := adminMutationRequest(user, "/api/open/v1/send", jsonEncode(map[string]any{"mailboxId": mb.ID, "to": []string{"recipient@example.org"}, "subject": "send test"}))
	r.Header.Set("Idempotency-Key", key)
	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()
	now := a.now()
	reserved := false
	a.setNow(func() time.Time {
		if !reserved {
			var count int
			if err := a.db.QueryRow("SELECT COUNT(*) FROM send_idempotency_keys WHERE user_id=? AND idempotency_key=?", user.ID, key).Scan(&count); err != nil {
				t.Fatal(err)
			}
			if count == 1 {
				reserved = true
				cancel()
			}
		}
		return now
	})
	w := httptest.NewRecorder()
	a.handleOpenAPISendMail(w, r.WithContext(ctx))
	if !reserved || w.Code < 400 {
		t.Fatalf("reserved=%v status=%d", reserved, w.Code)
	}
	if _, replayed, err := a.reserveOpenAPISendIdempotency(t.Context(), user.ID, key, "new request"); err != nil || replayed {
		t.Fatalf("failed request still owns key: %v", err)
	}
}
