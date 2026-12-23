package app

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestClearSendQueueCancelsQueuedAndFailed(t *testing.T) {
	a := newTestApp(t)
	ts := httptest.NewServer(a.Router())
	defer ts.Close()
	client := &testClient{t: t, server: ts}

	var login map[string]any
	if code := client.do("POST", "/api/auth/login", map[string]string{"email": "admin@blue-mail.local", "password": "ChangeMe123!"}, &login); code != http.StatusOK {
		t.Fatalf("login code=%d", code)
	}
	user, mb := defaultAdminUserAndMailbox(t, a)
	now := a.now().UTC()
	enqueue := func(subject string) string {
		id, err := a.enqueueSend(context.Background(), sendQueueInput{
			UserID:     user.ID,
			MailboxID:  mb.ID,
			MessageID:  "<clear-" + subject + "@example.test>",
			Source:     sendSourceWebmail,
			MailFrom:   mb.Address,
			HeaderFrom: mb.Address,
			Recipients: []string{"person@example.test"},
			MIMEBytes:  []byte(fmt.Sprintf("From: %s\r\nTo: person@example.test\r\nSubject: %s\r\n\r\nbody", mb.Address, subject)),
			Now:        now,
		})
		if err != nil {
			t.Fatalf("enqueue %s: %v", subject, err)
		}
		return id
	}
	queued1 := enqueue("queued-one")
	queued2 := enqueue("queued-two")
	failed := enqueue("failed-one")
	delivered := enqueue("delivered-one")
	sending := enqueue("sending-one")
	if _, err := a.db.Exec(`UPDATE send_queue SET status=?,last_error='failed' WHERE id=?`, sendQueueStatusFailed, failed); err != nil {
		t.Fatal(err)
	}
	if _, err := a.db.Exec(`UPDATE send_queue SET status=? WHERE id=?`, sendQueueStatusDelivered, delivered); err != nil {
		t.Fatal(err)
	}
	if _, err := a.db.Exec(`UPDATE send_queue SET status=? WHERE id=?`, sendQueueStatusSending, sending); err != nil {
		t.Fatal(err)
	}

	var resp struct {
		OK       bool `json:"ok"`
		Canceled int  `json:"canceled"`
		Cleared  int  `json:"cleared"`
		Sending  int  `json:"sending"`
	}
	if code := client.do("POST", "/api/mail/send-queue/clear?mailboxId="+mb.ID, nil, &resp); code != http.StatusOK {
		t.Fatalf("clear code=%d", code)
	}
	if !resp.OK || resp.Canceled != 3 || resp.Cleared != 4 || resp.Sending != 1 {
		t.Fatalf("clear resp=%+v", resp)
	}
	for _, id := range []string{queued1, queued2, failed, delivered} {
		var count int
		if err := a.db.QueryRow(`SELECT COUNT(*) FROM send_queue WHERE id=?`, id).Scan(&count); err != nil {
			t.Fatal(err)
		}
		if count != 0 {
			t.Fatalf("id=%s still present after clear", id)
		}
	}
	var sendingStatus string
	if err := a.db.QueryRow(`SELECT status FROM send_queue WHERE id=?`, sending).Scan(&sendingStatus); err != nil {
		t.Fatal(err)
	}
	if sendingStatus != sendQueueStatusSending {
		t.Fatalf("sending item status=%q", sendingStatus)
	}
}
