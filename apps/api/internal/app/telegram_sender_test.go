package app

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestTelegramSenderCardPreservesDisplayName(t *testing.T) {
	for _, tc := range []struct {
		name, from, address, want string
	}{
		{"north", "Support @ North", "support@example.test", "Support @ North"},
		{"south", "Support @ South", "support@example.test", "Support @ South"},
		{"email-like name", "Support@North", "support@example.test", "Support@North"},
		{"address in name", "Support support@example.test North", "support@example.test", "Support support@example.test North"},
		{"angle brackets in name", "Support <North>", "support@example.test", "Support &lt;North&gt;"},
		{"whitespace", "  Support\t @ \n North  ", "support@example.test", "Support @ North"},
		{"legacy quoted address", `"Support @ North" <support@example.test>`, "", "Support @ North"},
		{"legacy unquoted address", "Support @ North <support@example.test>", "", "Support @ North"},
		{"legacy appended address", "Support @ North support@example.test", "", "Support @ North"},
		{"legacy bare address", "support@example.test", "", "support"},
		{"legacy name only", "Support @ North", "", "Support @ North"},
		{"address fallback", " ", "support@example.test", "support"},
		{"bracketed address fallback", "", "<support@example.test>", "support"},
		{"unknown", " ", " ", "未知发件人"},
		{"unicode limit", strings.Repeat("名", 81), "support@example.test", strings.Repeat("名", 80) + "…"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, full := range []bool{false, true} {
				card := telegramCardHTML(telegramMessageContent{From: tc.from, FromAddress: tc.address, Subject: "Subject", Body: "Body"}, full)
				lines := strings.Split(card, "\n")
				if len(lines) < 2 {
					t.Fatalf("full=%t card has no sender line", full)
				}
				if lines[1] != tc.want {
					t.Errorf("full=%t sender=%q, want %q", full, lines[1], tc.want)
				}
			}
		})
	}
}

func TestTelegramSenderOutboxPreservesDisplayName(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	user, mailbox, id := seedTelegramBackfill(t, a)
	for _, tc := range []struct {
		name, from, want string
	}{
		{"north", "Support @ North", "Support @ North"},
		{"south", "Support @ South", "Support @ South"},
		{"email-like name", "Support@North", "Support@North"},
		{"angle brackets in name", "Support <North>", "Support <North>"},
		{"whitespace", "  Support\t @ \n North  ", "Support @ North"},
		{"address fallback", "", "sender"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := a.db.Exec(`UPDATE messages SET from_name=?,body_text='Body',received_at=? WHERE id=?`, tc.from, queueTimestamp(a.now()), id); err != nil {
				t.Fatal(err)
			}
			if added, err := a.enqueueTelegramNotification(t.Context(), user, mailbox, id, tc.name, false); err != nil || !added {
				t.Fatalf("enqueue added=%t err=%v", added, err)
			}
			var raw string
			if err := a.db.QueryRow(`SELECT payload_json FROM telegram_notification_outbox WHERE message_id=? AND rule_id=?`, id, tc.name).Scan(&raw); err != nil {
				t.Fatal(err)
			}
			var payload telegramNotificationPayload
			if err := json.Unmarshal([]byte(raw), &payload); err != nil {
				t.Fatal(err)
			}
			if payload.From != tc.want || payload.FromAddress != "sender@example.test" {
				t.Errorf("stored sender=(%q, %q), want name %q and original address", payload.From, payload.FromAddress, tc.want)
			}
			if len(payload.Parts) != 1 {
				t.Fatalf("queued %d parts, want one card", len(payload.Parts))
			}
			wantLine := telegramEscapeText(tc.want)
			for _, card := range append(payload.Parts, payload.Text, telegramCardHTML(telegramMessageContent{From: payload.From, FromAddress: payload.FromAddress, Subject: payload.Subject, Body: payload.Body}, true)) {
				if lines := strings.Split(card, "\n"); len(lines) < 2 || lines[1] != wantLine {
					t.Errorf("queued or rebuilt card lost sender %q", tc.want)
				}
			}
		})
	}
}
