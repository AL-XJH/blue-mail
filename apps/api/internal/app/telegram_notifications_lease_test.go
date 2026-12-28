package app

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"
)

func TestTelegramDeliveryStopsOnLeaseChange(t *testing.T) {
	for _, scenario := range []string{"before-send", "after-success", "before-fallback", "success"} {
		t.Run(scenario, func(t *testing.T) {
			a := newTelegramTestApp(t)
			user, mb := defaultAdminUserAndMailbox(t, a)
			secret, err := a.encryptNotificationSecret(testTelegramBotToken)
			if err != nil {
				t.Fatal(err)
			}
			settings := telegramSettingsRecord{UserID: user.ID, ChatID: "123", BotTokenCiphertext: secret}
			stamp := queueTimestamp(a.now())
			if _, err := a.db.Exec(`INSERT INTO telegram_notification_outbox(id,event_key,user_id,mailbox_id,message_id,rule_id,payload_json,next_attempt_at,created_at,updated_at) VALUES('out','key',?,?,'msg','rule','{}',?,?,?)`, user.ID, mb.ID, stamp, stamp, stamp); err != nil {
				t.Fatal(err)
			}
			item, err := a.claimTelegramNotification(t.Context(), "out")
			if err != nil {
				t.Fatal(err)
			}
			transfer := func() {
				if _, err := a.db.Exec(`UPDATE telegram_notification_outbox SET lease_token='next',telegram_message_id=777,chat_id='456',delivered_parts=1 WHERE id='out'`); err != nil {
					t.Error(err)
				}
			}
			if scenario == "before-send" {
				transfer()
			}
			var calls atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if calls.Add(1) == 1 {
					if scenario == "after-success" || scenario == "before-fallback" {
						transfer()
					}
					if scenario == "before-fallback" {
						w.WriteHeader(400)
						io.WriteString(w, `{"ok":false,"description":"BUTTON_TYPE_INVALID"}`)
						return
					}
				}
				if calls.Load() > 1 {
					io.WriteString(w, `{"ok":true,"result":{"message_id":56}}`)
					return
				}
				io.WriteString(w, `{"ok":true,"result":{"message_id":55}}`)
			}))
			defer server.Close()
			a.telegramAPIBaseURL = server.URL
			payload := telegramNotificationPayload{Parts: []string{"first", "second"}, Code: "123456"}
			err = a.deliverTelegramMessage(t.Context(), settings, payload, item.id, item.leaseToken, 0)
			var token, chat string
			var parts, id, delivered int
			if scanErr := a.db.QueryRow(`SELECT lease_token,delivered_parts,chat_id,telegram_message_id,delivered_at IS NOT NULL FROM telegram_notification_outbox WHERE id='out'`).Scan(&token, &parts, &chat, &id, &delivered); scanErr != nil {
				t.Fatal(scanErr)
			}
			if scenario == "success" {
				if err != nil || calls.Load() != 2 || token != "" || delivered != 1 || parts != 2 || chat != "123" || id != 55 {
					t.Fatalf("success calls=%d parts=%d chat=%q id=%d err=%v", calls.Load(), parts, chat, id, err)
				}
				return
			}
			want := int32(1)
			if scenario == "before-send" {
				want = 0
			}
			if !errors.Is(err, sql.ErrNoRows) || calls.Load() != want || token != "next" || delivered != 0 || parts != 1 || chat != "456" || id != 777 {
				t.Fatalf("stale worker calls=%d parts=%d chat=%q id=%d err=%v", calls.Load(), parts, chat, id, err)
			}
		})
	}
}

func TestTelegramStopsAtMailboxRevocation(t *testing.T) {
	for _, scenario := range []string{"mailbox", "domain", "between-parts", "permissions-between-parts", "permissions-before-fallback"} {
		t.Run(scenario, func(t *testing.T) {
			a := newTelegramTestApp(t)
			user, mb := defaultAdminUserAndMailbox(t, a)
			secret, err := a.encryptNotificationSecret(testTelegramBotToken)
			if err != nil {
				t.Fatal(err)
			}
			now := queueTimestamp(a.now())
			if _, err := a.db.Exec("INSERT INTO telegram_notification_settings(user_id,bot_token_ciphertext,chat_id,enabled,created_at,updated_at) VALUES(?,?,'123',1,?,?)", user.ID, secret, now, now); err != nil {
				t.Fatal(err)
			}
			payload := telegramNotificationPayload{Parts: []string{"first", "second"}}
			if scenario == "permissions-before-fallback" {
				payload.Code = "123456"
			}
			if _, err := a.db.Exec("INSERT INTO telegram_notification_outbox(id,event_key,user_id,mailbox_id,message_id,rule_id,payload_json,next_attempt_at,created_at,updated_at) VALUES('out','key',?,?,'msg','rule',?,?,?,?)", user.ID, mb.ID, jsonEncode(payload), now, now, now); err != nil {
				t.Fatal(err)
			}
			disable := func() {
				query, id := "UPDATE mailboxes SET status='disabled' WHERE id=?", mb.ID
				if scenario == "domain" {
					query, id = "UPDATE domains SET status='disabled' WHERE id=?", mb.DomainID
				}
				if _, err := a.db.Exec(query, id); err != nil {
					t.Error(err)
				}
			}
			var calls atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if calls.Add(1) == 1 {
					switch scenario {
					case "between-parts":
						disable()
					case "permissions-between-parts", "permissions-before-fallback":
						if _, err := a.db.Exec("UPDATE users SET role='user' WHERE id=?", user.ID); err != nil {
							t.Error(err)
						}
						if _, err := a.db.Exec("UPDATE permission_groups SET permissions_json='[]' WHERE id=?", PermissionGroupRegular); err != nil {
							t.Error(err)
						}
						if scenario == "permissions-before-fallback" {
							w.WriteHeader(http.StatusBadRequest)
							io.WriteString(w, `{"ok":false,"description":"BUTTON_TYPE_INVALID"}`)
							return
						}
					}
				}
				io.WriteString(w, `{"ok":true,"result":{"message_id":42}}`)
			}))
			defer server.Close()
			a.telegramAPIBaseURL = server.URL
			var want int32
			if scenario != "domain" && scenario != "mailbox" {
				want = 1
			} else {
				disable()
			}
			if err := a.processDueTelegramNotifications(t.Context()); err != nil {
				t.Fatal(err)
			}
			if calls.Load() != want {
				t.Errorf("sent %d parts, want %d", calls.Load(), want)
			}
			var delivered int
			if err := a.db.QueryRow("SELECT COUNT(*) FROM telegram_notification_outbox WHERE delivered_at IS NOT NULL").Scan(&delivered); err != nil || delivered != 0 {
				t.Errorf("delivered=%d err=%v", delivered, err)
			}
		})
	}
}

func TestTelegramLastAttemptInterruptedBeforePart(t *testing.T) {
	for _, scenario := range []string{"renewal-error", "shutdown-between-parts", "expired-before-send"} {
		t.Run(scenario, func(t *testing.T) {
			a := newTelegramTestApp(t)
			user, mb := defaultAdminUserAndMailbox(t, a)
			cipher, err := a.encryptNotificationSecret(testTelegramBotToken)
			if err != nil {
				t.Fatal(err)
			}
			now := a.now().UTC()
			stamp := queueTimestamp(now)
			if _, err := a.db.Exec("INSERT INTO telegram_notification_settings(user_id,bot_token_ciphertext,chat_id,enabled,created_at,updated_at) VALUES(?,?,'123',1,?,?)", user.ID, cipher, stamp, stamp); err != nil {
				t.Fatal(err)
			}
			payload := telegramNotificationPayload{Parts: []string{"first", "second"}}
			if _, err := a.db.Exec(`INSERT INTO telegram_notification_outbox(id,event_key,user_id,mailbox_id,message_id,rule_id,payload_json,next_attempt_at,created_at,updated_at,attempt_count,last_error)
 VALUES('out','key',?,?,'msg','rule',?,?,?,?,?,'previous')`, user.ID, mb.ID, jsonEncode(payload), stamp, stamp, stamp, telegramNotificationMaxAttempts-1); err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			var calls atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var body struct{ Text string }
				if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
					t.Error(err)
				}
				n := calls.Add(1)
				if n > 2 || body.Text != payload.Parts[n-1] {
					t.Errorf("unexpected part %d: %q", n, body.Text)
				}
				io.WriteString(w, `{"ok":true,"result":{"message_id":42}}`)
			}))
			defer server.Close()
			a.telegramAPIBaseURL = server.URL
			// 第一次成功返回后，在保存进度取时间时停机；保存使用独立上下文。
			a.setNow(func() time.Time {
				if scenario == "shutdown-between-parts" && calls.Load() == 1 {
					cancel()
				}
				return now
			})
			var trigger string
			switch scenario {
			case "renewal-error":
				trigger = `CREATE TRIGGER interrupt BEFORE UPDATE OF lease_until ON telegram_notification_outbox
 WHEN OLD.lease_token<>'' AND NEW.lease_token=OLD.lease_token BEGIN SELECT RAISE(ABORT,'renewal unavailable'); END`
			case "expired-before-send":
				trigger = `CREATE TRIGGER interrupt AFTER UPDATE OF lease_token ON telegram_notification_outbox
 WHEN NEW.lease_token<>'' BEGIN UPDATE telegram_notification_outbox SET lease_until=NEW.updated_at WHERE id=NEW.id; END`
			}
			if trigger != "" {
				if _, err := a.db.Exec(trigger); err != nil {
					t.Fatal(err)
				}
			}
			err = a.processDueTelegramNotifications(ctx)
			if scenario == "shutdown-between-parts" && !errors.Is(err, context.Canceled) {
				t.Errorf("shutdown error=%v", err)
			}
			if scenario == "renewal-error" && err == nil {
				t.Error("missing renewal error")
			}
			var attempts, parts int
			var due, reason, token string
			wantParts := 0
			if scenario == "shutdown-between-parts" {
				wantParts = 1
			}
			if err := a.db.QueryRow(`SELECT attempt_count,delivered_parts,next_attempt_at,last_error,lease_token FROM telegram_notification_outbox WHERE id='out' AND delivered_at IS NULL AND lease_until IS NULL`).Scan(&attempts, &parts, &due, &reason, &token); err != nil || attempts != telegramNotificationMaxAttempts-1 || parts != wantParts || int(calls.Load()) != wantParts || !parseTime(due).After(now) || reason != "previous" || token != "" {
				t.Fatalf("attempts=%d parts=%d due=%s reason=%s token=%q calls=%d err=%v", attempts, parts, due, reason, token, calls.Load(), err)
			}
			if trigger != "" {
				if _, err := a.db.Exec("DROP TRIGGER interrupt"); err != nil {
					t.Fatal(err)
				}
			}
			now = parseTime(due)
			if err := a.processDueTelegramNotifications(t.Context()); err != nil {
				t.Fatal(err)
			}
			if err := a.db.QueryRow("SELECT attempt_count,delivered_parts FROM telegram_notification_outbox WHERE id='out' AND delivered_at IS NOT NULL").Scan(&attempts, &parts); err != nil || attempts != telegramNotificationMaxAttempts || parts != 2 || calls.Load() != 2 {
				t.Fatalf("attempts=%d parts=%d calls=%d err=%v", attempts, parts, calls.Load(), err)
			}
		})
	}
}

func TestTelegramInvalidPartProgressFailsWithoutSending(t *testing.T) {
	a := newTelegramTestApp(t)
	user, mb := defaultAdminUserAndMailbox(t, a)
	cipher, err := a.encryptNotificationSecret(testTelegramBotToken)
	if err != nil {
		t.Fatal(err)
	}
	stamp := queueTimestamp(a.now())
	if _, err := a.db.Exec("INSERT INTO telegram_notification_settings(user_id,bot_token_ciphertext,chat_id,enabled,created_at,updated_at) VALUES(?,?,'123',1,?,?)", user.ID, cipher, stamp, stamp); err != nil {
		t.Fatal(err)
	}
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		io.WriteString(w, `{"ok":true,"result":{"message_id":42}}`)
	}))
	defer server.Close()
	a.telegramAPIBaseURL = server.URL
	for _, tc := range []struct {
		id, payload string
		parts       int
	}{
		{"negative", `{"text":"legacy"}`, -1},
		{"excess", `{"parts":["single"]}`, 2},
		{"empty", "null", 0},
		{"blank-tail", `{"parts":["first","  "]}`, 0},
	} {
		if _, err := a.db.Exec(`INSERT INTO telegram_notification_outbox(id,event_key,user_id,mailbox_id,message_id,rule_id,payload_json,delivered_parts,next_attempt_at,created_at,updated_at) VALUES(?,?,?,?,'msg','rule',?,?,?,?,?)`, tc.id, tc.id, user.ID, mb.ID, tc.payload, tc.parts, stamp, stamp, stamp); err != nil {
			t.Fatal(err)
		}
	}
	if err := a.processDueTelegramNotifications(t.Context()); err != nil {
		t.Fatal(err)
	}
	var failed int
	if err := a.db.QueryRow("SELECT COUNT(*) FROM telegram_notification_outbox WHERE delivered_at IS NULL AND lease_token='' AND lease_until IS NULL AND attempt_count=? AND last_error<>''", telegramNotificationMaxAttempts).Scan(&failed); err != nil || failed != 4 || calls.Load() != 0 {
		t.Fatalf("failed=%d requests=%d err=%v", failed, calls.Load(), err)
	}
}

func TestTelegramTranslationChecksLease(t *testing.T) {
	for _, scenario := range []string{"takeover", "canceled", "expired", "revoked", "during-translation"} {
		t.Run(scenario, func(t *testing.T) {
			resetTranslateCache(t)
			defer resetTranslateCache(t)
			a := newTelegramTestApp(t)
			a.updateConfig(func(cfg *Config) { cfg.MailTranslateEnabled = true; cfg.TelegramTranslateEnabled = true })
			user, mb := defaultAdminUserAndMailbox(t, a)
			cipher, err := a.encryptNotificationSecret(testTelegramBotToken)
			if err != nil {
				t.Fatal(err)
			}
			stamp := queueTimestamp(a.now())
			if _, err := a.db.Exec("INSERT INTO telegram_notification_settings(user_id,bot_token_ciphertext,chat_id,enabled,created_at,updated_at) VALUES(?,?,'123',1,?,?)", user.ID, cipher, stamp, stamp); err != nil {
				t.Fatal(err)
			}
			payload := telegramNotificationPayload{Text: "test", Body: "The selected message contains enough text to require a translation before sending."}
			if _, err := a.db.Exec("INSERT INTO telegram_notification_outbox(id,event_key,user_id,mailbox_id,message_id,rule_id,payload_json,next_attempt_at,created_at,updated_at) VALUES('out','key',?,?,'msg','rule',?,?,?,?)", user.ID, mb.ID, jsonEncode(payload), stamp, stamp, stamp); err != nil {
				t.Fatal(err)
			}
			item, err := a.claimTelegramNotification(t.Context(), "out")
			if err != nil {
				t.Fatal(err)
			}
			settings, err := a.telegramDeliverySettings(t.Context(), item)
			if err != nil {
				t.Fatal(err)
			}
			transfer := "UPDATE telegram_notification_outbox SET lease_token='next' WHERE id='out'"
			query := map[string]string{
				"takeover": transfer,
				"canceled": "DELETE FROM telegram_notification_outbox WHERE id='out'",
				"expired":  "UPDATE telegram_notification_outbox SET lease_until=updated_at WHERE id='out'",
				"revoked":  "UPDATE mailboxes SET status='disabled'",
			}[scenario]
			if query != "" {
				if _, err := a.db.Exec(query); err != nil {
					t.Fatal(err)
				}
			}
			var translations, sends atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/translate" {
					translations.Add(1)
					if scenario == "during-translation" {
						if _, err := a.db.Exec(transfer); err != nil {
							t.Error(err)
						}
					}
					io.WriteString(w, `[["正文译文","en"]]`)
					return
				}
				sends.Add(1)
				io.WriteString(w, `{"ok":true,"result":{"message_id":1}}`)
			}))
			defer server.Close()
			old := googleDictEndpoint
			googleDictEndpoint = server.URL + "/translate"
			defer func() { googleDictEndpoint = old }()
			a.telegramAPIBaseURL = server.URL
			err = a.deliverTelegramMessage(t.Context(), settings, payload, item.id, item.leaseToken, 0)
			if !errors.Is(err, errTelegramPartNotSent) || !errors.Is(err, sql.ErrNoRows) || int(translations.Load()) != boolInt(scenario == "during-translation") || sends.Load() != 0 {
				t.Fatalf("translations=%d sends=%d err=%v", translations.Load(), sends.Load(), err)
			}
		})
	}
}
