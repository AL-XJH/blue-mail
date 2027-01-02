package app

import (
	"encoding/json"
	"fmt"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestSendCountsDistinctEnvelopeRecipientsAcrossHeaders(t *testing.T) {
	for _, scheduled := range []bool{false, true} {
		for _, count := range []int{1, maxRecipientsPerMessage, maxRecipientsPerMessage + 1} {
			t.Run(fmt.Sprintf("scheduled=%t/recipients=%d", scheduled, count), func(t *testing.T) {
				a, _, client, mb := limitedScheduleFixture(t, PermissionLimits{SMTPDailyLimit: count + 1})
				to, cc, bcc := make([]string, count), make([]string, count), make([]string, count)
				for i := range to {
					to[i] = fmt.Sprintf("Person%d@example.test", i)
					cc[i] = strings.ToUpper(to[i])
					bcc[i] = strings.ToLower(to[i])
				}
				at := a.now().UTC().Add(time.Hour)
				if _, err := a.db.Exec(`INSERT INTO smtp_send_events(id,user_id,mailbox_id,created_at,recipients) VALUES('prior',?,?,?,1)`,
					mb.UserID, mb.ID, queueTimestamp(a.now().UTC())); err != nil {
					t.Fatal(err)
				}
				req := map[string]any{
					"mailboxId": mb.ID, "to": to, "cc": cc, "bcc": bcc,
					"subject": "cross header recipients", "text": "one envelope per address",
				}
				path := "/api/mail/send"
				if scheduled {
					path = "/api/mail/schedule-send"
					req["sendAt"] = at
				}
				want := http.StatusCreated
				if count > maxRecipientsPerMessage {
					want = http.StatusBadRequest
				}
				if code := client.do("POST", path, req, nil); code != want {
					t.Fatalf("send HTTP=%d, want %d", code, want)
				}
				if count > maxRecipientsPerMessage {
					var queued, scheduledRows, charges int
					if err := a.db.QueryRow(`SELECT (SELECT COUNT(*) FROM send_queue),(SELECT COUNT(*) FROM scheduled_sends),(SELECT SUM(recipients) FROM smtp_send_events)`).Scan(&queued, &scheduledRows, &charges); err != nil {
						t.Fatal(err)
					}
					if queued != 0 || scheduledRows != 0 || charges != 1 {
						t.Fatalf("rejected send queued=%d scheduled=%d charges=%d", queued, scheduledRows, charges)
					}
					return
				}
				if scheduled {
					a.setNow(func() time.Time { return at })
					if err := a.processDueScheduledSends(t.Context()); err != nil {
						t.Fatal(err)
					}
					var status string
					if err := a.db.QueryRow(`SELECT status FROM scheduled_sends`).Scan(&status); err != nil || status != "sent" {
						t.Fatalf("schedule status=%s err=%v", status, err)
					}
				}
				var raw, toJSON, ccJSON, bccJSON string
				var charged int
				if err := a.db.QueryRow(`SELECT sq.recipients_json,m.to_addrs,m.cc_addrs,m.bcc_addrs,
 (SELECT SUM(recipients) FROM smtp_send_events WHERE user_id=?)
 FROM send_queue sq JOIN messages m ON m.id=sq.sent_message_id`, mb.UserID).Scan(&raw, &toJSON, &ccJSON, &bccJSON, &charged); err != nil {
					t.Fatal(err)
				}
				var envelope []string
				if err := json.Unmarshal([]byte(raw), &envelope); err != nil {
					t.Fatal(err)
				}
				if !reflect.DeepEqual(envelope, to) || charged != count+1 {
					t.Errorf("envelope=%v charged=%d, want %d recipients and %d charged", envelope, charged, count, count+1)
				}
				for i, raw := range []string{toJSON, ccJSON, bccJSON} {
					var header []string
					if err := json.Unmarshal([]byte(raw), &header); err != nil {
						t.Fatal(err)
					}
					want := [][]string{to, dedupeRecipientAddresses(cc), bcc}[i]
					if !reflect.DeepEqual(header, want) {
						t.Errorf("header %d=%v, want %v", i, header, want)
					}
				}
			})
		}
	}
}
