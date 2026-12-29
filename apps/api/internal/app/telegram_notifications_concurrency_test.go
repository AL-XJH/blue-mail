package app

import (
	"context"
	"database/sql"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// A save started while enabled needs no password for an unchanged target. It
// must not turn delivery back on if a revocation commits during getMe.
func TestTelegramSettingsStaleSaveCannotUndoRevocation(t *testing.T) {
	for _, action := range []string{"disable", "delete"} {
		t.Run(action, func(t *testing.T) {
			a := newTelegramTestApp(t)
			user, _ := defaultAdminUserAndMailbox(t, a)
			ciphertext, err := a.encryptNotificationSecret(testTelegramBotToken)
			if err != nil {
				t.Fatal(err)
			}
			stamp := queueTimestamp(a.now())
			if _, err := a.db.Exec(`INSERT INTO telegram_notification_settings(user_id,bot_token_ciphertext,chat_id,enabled,webhook_secret,created_at,updated_at) VALUES(?,?,'123',1,?,?,?)`, user.ID, ciphertext, hashTelegramWebhookSecret("original"), stamp, stamp); err != nil {
				t.Fatal(err)
			}
			request := func(method, body string) *http.Request {
				req := httptest.NewRequest(method, "/api/me/telegram", strings.NewReader(body))
				req.Header.Set("Content-Type", "application/json")
				return req.WithContext(context.WithValue(req.Context(), userContextKey, user))
			}
			var calls atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				if strings.HasSuffix(r.URL.Path, "/getMe") {
					rec := httptest.NewRecorder()
					if action == "delete" {
						a.handleDeleteTelegramSettings(rec, request("DELETE", ""))
					} else {
						a.handleSaveTelegramSettings(rec, request("POST", `{"chatId":"123","enabled":false}`))
					}
					if rec.Code != 200 {
						t.Errorf("revocation returned %d: %s", rec.Code, rec.Body.String())
					}
				}
				io.WriteString(w, `{"ok":true,"result":{"username":"test_bot"}}`)
			}))
			defer server.Close()
			a.telegramAPIBaseURL = server.URL
			rec := httptest.NewRecorder()
			a.handleSaveTelegramSettings(rec, request("POST", `{"chatId":"123","enabled":true}`))
			current, err := a.telegramSettingsRecord(t.Context(), user.ID)
			if rec.Code != http.StatusConflict || calls.Load() != 1 || current.Enabled || action == "delete" && !errors.Is(err, sql.ErrNoRows) || action == "disable" && err != nil {
				t.Fatalf("stale save status=%d calls=%d enabled=%t err=%v", rec.Code, calls.Load(), current.Enabled, err)
			}
		})
	}
}

// On the last allowed attempt, a worker may never get a second chance to
// publish delivered_at. Reject any separate write after the final receipt.
func TestTelegramFinalReceiptCommitsTerminalState(t *testing.T) {
	a := newTelegramTestApp(t)
	user, mb := defaultAdminUserAndMailbox(t, a)
	secret, err := a.encryptNotificationSecret(testTelegramBotToken)
	if err != nil {
		t.Fatal(err)
	}
	now := queueTimestamp(a.now())
	if _, err := a.db.Exec(`INSERT INTO telegram_notification_settings(user_id,bot_token_ciphertext,chat_id,enabled,created_at,updated_at) VALUES(?,?,'123',1,?,?)`, user.ID, secret, now, now); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		id       string
		progress int
	}{{"current", 0}, {"legacy", 1}} {
		if _, err := a.db.Exec(`INSERT INTO telegram_notification_outbox(id,event_key,user_id,mailbox_id,message_id,rule_id,payload_json,next_attempt_at,created_at,updated_at,attempt_count,delivered_parts,last_error)
 VALUES(?,?,?,?,'msg','rule','{"text":"hello"}',?,?,?,?,?,'previous error')`, tc.id, tc.id, user.ID, mb.ID, now, now, now, telegramNotificationMaxAttempts-1, tc.progress); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := a.db.Exec(`CREATE TRIGGER no_second_write BEFORE UPDATE ON telegram_notification_outbox WHEN OLD.id='current' AND OLD.delivered_parts=1 AND OLD.delivered_at IS NULL BEGIN SELECT RAISE(ABORT,'offline after receipt'); END`); err != nil {
		t.Fatal(err)
	}
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		io.WriteString(w, `{"ok":true,"result":{"message_id":1234}}`)
	}))
	defer server.Close()
	a.telegramAPIBaseURL = server.URL
	if err := a.processDueTelegramNotifications(t.Context()); err != nil {
		t.Fatal(err)
	}
	if calls.Load() != 1 {
		t.Fatalf("sent %d requests, want only the current notification", calls.Load())
	}
	for _, id := range []string{"current", "legacy"} {
		var complete, messageID int
		err := a.db.QueryRow(`SELECT delivered_at IS NOT NULL AND lease_until IS NULL AND lease_owner='' AND lease_token='' AND delivered_parts=1 AND last_error='' AND attempt_count=?,telegram_message_id FROM telegram_notification_outbox WHERE id=?`, telegramNotificationMaxAttempts, id).Scan(&complete, &messageID)
		if err != nil || complete != 1 || id == "current" && messageID != 1234 {
			t.Errorf("%s complete=%d messageID=%d err=%v", id, complete, messageID, err)
		}
	}
}

func TestTelegramClaimErrorDoesNotStarveLaterJobs(t *testing.T) {
	a := newTelegramTestApp(t)
	user, mb := defaultAdminUserAndMailbox(t, a)
	now := a.now().UTC()
	secret, err := a.encryptNotificationSecret(testTelegramBotToken)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a.db.Exec(`INSERT INTO telegram_notification_settings(user_id,bot_token_ciphertext,chat_id,enabled,created_at,updated_at) VALUES(?,?,'123',1,?,?)`, user.ID, secret, queueTimestamp(now), queueTimestamp(now)); err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, `{"ok":true,"result":{"message_id":42}}`)
	}))
	defer server.Close()
	a.telegramAPIBaseURL = server.URL
	for i, id := range []string{"broken", "healthy"} {
		stamp := queueTimestamp(now.Add(time.Duration(i-2) * time.Minute))
		if _, err := a.db.Exec(`INSERT INTO telegram_notification_outbox(id,event_key,user_id,mailbox_id,message_id,rule_id,payload_json,next_attempt_at,created_at,updated_at) VALUES(?,?,?,?,'msg','rule','{"text":"hello"}',?,?,?)`, id, id, user.ID, mb.ID, stamp, stamp, stamp); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := a.db.Exec(`CREATE TRIGGER block_claim BEFORE UPDATE ON telegram_notification_outbox WHEN OLD.id='broken' BEGIN SELECT RAISE(ABORT,'offline'); END`); err != nil {
		t.Fatal(err)
	}
	if err := a.processDueTelegramNotifications(t.Context()); err == nil {
		t.Error("missing claim error")
	}
	var attempts int
	if err := a.db.QueryRow("SELECT attempt_count FROM telegram_notification_outbox WHERE id='healthy' AND delivered_at IS NOT NULL").Scan(&attempts); err != nil || attempts != 1 {
		t.Errorf("later notification attempts=%d err=%v", attempts, err)
	}
}

func TestTelegramSuccessPersistsAfterShutdown(t *testing.T) {
	a := newTelegramTestApp(t)
	user, mb := defaultAdminUserAndMailbox(t, a)
	secret, err := a.encryptNotificationSecret(testTelegramBotToken)
	if err != nil {
		t.Fatal(err)
	}
	now := a.now().UTC()
	stamp := queueTimestamp(now)
	if _, err := a.db.Exec("INSERT INTO telegram_notification_settings(user_id,bot_token_ciphertext,chat_id,enabled,last_error,created_at,updated_at) VALUES(?,?,'123',1,'previous failure',?,?)", user.ID, secret, stamp, stamp); err != nil {
		t.Fatal(err)
	}
	if _, err := a.db.Exec(`INSERT INTO telegram_notification_outbox(id,event_key,user_id,mailbox_id,message_id,rule_id,payload_json,next_attempt_at,created_at,updated_at)
 VALUES('out','key',?,?,'msg','rule','{"text":"hello"}',?,?,?)`, user.ID, mb.ID, stamp, stamp, stamp); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		io.WriteString(w, `{"ok":true,"result":{"message_id":42}}`)
	}))
	defer server.Close()
	a.telegramAPIBaseURL = server.URL
	// 在客户端读完成功响应、保存回执取时间时模拟 worker 停机。
	a.setNow(func() time.Time {
		if calls.Load() > 0 {
			cancel()
		}
		return now
	})
	if err := a.processDueTelegramNotifications(ctx); err != nil {
		t.Fatal(err)
	}
	if ctx.Err() == nil {
		t.Fatal("worker was not canceled during receipt processing")
	}
	if err := a.processDueTelegramNotifications(t.Context()); err != nil {
		t.Fatal(err)
	}
	var delivered string
	if err := a.db.QueryRow("SELECT delivered_at FROM telegram_notification_outbox WHERE id='out' AND lease_until IS NULL AND telegram_message_id=42").Scan(&delivered); err != nil || delivered != stamp || calls.Load() != 1 {
		t.Fatalf("delivered=%q calls=%d err=%v", delivered, calls.Load(), err)
	}
	settings, err := a.telegramSettingsRecord(t.Context(), user.ID)
	if err != nil || !settings.LastDeliveredAt.Equal(now) || settings.LastError != "" {
		t.Fatalf("last delivery=%v last error=%q err=%v", settings.LastDeliveredAt, settings.LastError, err)
	}
}

func TestTelegramFailurePersistsAfterShutdown(t *testing.T) {
	a := newTelegramTestApp(t)
	user, mb := defaultAdminUserAndMailbox(t, a)
	now := a.now().UTC()
	a.setNow(func() time.Time { return now })
	stamp := queueTimestamp(now)
	if _, err := a.db.Exec(`INSERT INTO telegram_notification_outbox(id,event_key,user_id,mailbox_id,message_id,rule_id,payload_json,next_attempt_at,created_at,updated_at) VALUES('out','key',?,?,'msg','rule','{}',?,?,?)`, user.ID, mb.ID, stamp, stamp, stamp); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	item, err := a.claimTelegramNotification(ctx, "out")
	cancel()
	if err != nil {
		t.Fatal(err)
	}
	a.failTelegramNotification(ctx, item.id, item.userID, item.attempt, item.leaseToken, &telegramDeliveryError{message: "rate limited", retryAfter: 2 * time.Minute})
	var token, next, reason string
	if err := a.db.QueryRow("SELECT lease_token,next_attempt_at,last_error FROM telegram_notification_outbox WHERE id='out'").Scan(&token, &next, &reason); err != nil || token != "" || next != queueTimestamp(now.Add(2*time.Minute)) || reason != "rate limited" {
		t.Fatalf("token=%q next=%s reason=%q err=%v", token, next, reason, err)
	}
}

func TestTelegramEnqueueRechecksBinding(t *testing.T) {
	a := newTelegramTestApp(t)
	user, mb := defaultAdminUserAndMailbox(t, a)
	ctx := t.Context()
	secret, err := a.encryptNotificationSecret(testTelegramBotToken)
	if err != nil {
		t.Fatal(err)
	}
	at := a.now().UTC()
	stamp := queueTimestamp(at)
	inbox, err := a.ensureFolder(ctx, mb.ID, "Inbox")
	if err != nil {
		t.Fatal(err)
	}
	id, err := a.insertMessage(ctx, storedMessage{MailboxID: mb.ID, FolderID: inbox, MessageUID: newID("uid"), MessageID: "<switch@example.test>", From: "sender@example.test", To: []string{mb.Address}, Subject: "private", BodyText: "private mail", ReceivedAt: at, SentAt: at}, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, change string
		manual, want bool
	}{
		{"new-chat", `UPDATE telegram_notification_settings SET chat_id='456'`, false, false},
		{"rotated-secret", `UPDATE telegram_notification_settings SET webhook_secret='new'`, true, false},
		{"disabled", `UPDATE telegram_notification_settings SET enabled=0`, false, false},
		{"deleted", `DELETE FROM telegram_notification_settings`, true, false},
		{"mailbox-disabled", "UPDATE mailboxes SET status='disabled'", true, false},
		{"delivery-progress", `UPDATE telegram_notification_settings SET updated_at='2025-01-01T00:00:00Z'`, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := a.db.Exec(`INSERT INTO telegram_notification_settings(user_id,bot_token_ciphertext,chat_id,enabled,webhook_secret,created_at,updated_at) VALUES(?,?,'123',1,'original',?,?)`, user.ID, secret, stamp, stamp); err != nil {
				t.Fatal(err)
			}
			// Stop workers and use the enqueue timestamp to interleave a settings
			// commit after reading the mail, before the outbox write.
			changed := false
			a.setNow(func() time.Time {
				if !changed {
					changed = true
					if _, err := a.db.Exec(tc.change+" WHERE user_id=?", user.ID); err != nil {
						t.Fatal(err)
					}
				}
				return at
			})
			added, err := a.enqueueTelegramNotification(ctx, user.ID, mb.ID, id, tc.name, tc.manual)
			a.setNow(func() time.Time { return at })
			if tc.name == "mailbox-disabled" {
				if _, err := a.db.Exec("UPDATE mailboxes SET status='active' WHERE id=?", mb.ID); err != nil {
					t.Fatal(err)
				}
			}
			if err != nil || !changed || added != tc.want {
				t.Errorf("changed=%t added=%t err=%v", changed, added, err)
			}
			var n int
			if err := a.db.QueryRow(`SELECT COUNT(*) FROM telegram_notification_outbox WHERE message_id=?`, id).Scan(&n); err != nil || n != boolInt(tc.want) {
				t.Errorf("outbox count=%d err=%v", n, err)
			}
			if _, err := a.db.Exec(`DELETE FROM telegram_notification_outbox WHERE user_id=?`, user.ID); err != nil {
				t.Fatal(err)
			}
			if _, err := a.db.Exec(`DELETE FROM telegram_notification_settings WHERE user_id=?`, user.ID); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestTelegramTestDeliveryFencesBinding(t *testing.T) {
	for _, tc := range []struct {
		name         string
		before, fail bool
		status       int
	}{
		{"before-claim", true, false, http.StatusConflict},
		{"during-success", false, false, http.StatusOK},
		{"during-failure", false, true, http.StatusBadGateway},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := newTelegramTestApp(t)
			user, _ := defaultAdminUserAndMailbox(t, a)
			secret, err := a.encryptNotificationSecret(testTelegramBotToken)
			if err != nil {
				t.Fatal(err)
			}
			now := a.now().UTC()
			stamp := queueTimestamp(now)
			if _, err := a.db.Exec(`INSERT INTO telegram_notification_settings(user_id,bot_token_ciphertext,chat_id,enabled,webhook_secret,created_at,updated_at) VALUES(?,?,'123',1,'original',?,?)`, user.ID, secret, stamp, stamp); err != nil {
				t.Fatal(err)
			}
			rotate := func() {
				if _, err := a.db.Exec(`UPDATE telegram_notification_settings SET webhook_secret='rotated', last_error='current' WHERE user_id=?`, user.ID); err != nil {
					t.Error(err)
				}
			}
			if tc.before {
				a.setNow(func() time.Time { a.setNow(func() time.Time { return now }); rotate(); return now })
			}
			var calls atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				if !tc.before {
					rotate()
				}
				if tc.fail {
					w.WriteHeader(http.StatusBadRequest)
					io.WriteString(w, `{"ok":false,"description":"previous"}`)
					return
				}
				io.WriteString(w, `{"ok":true,"result":true}`)
			}))
			defer server.Close()
			a.telegramAPIBaseURL = server.URL
			req := httptest.NewRequest(http.MethodPost, "/api/me/telegram/test", nil)
			rec := httptest.NewRecorder()
			a.handleTestTelegramSettings(rec, req.WithContext(context.WithValue(req.Context(), userContextKey, user)))
			var tested, delivered sql.NullString
			var lastError string
			if err := a.db.QueryRow(`SELECT last_test_at,last_delivered_at,last_error FROM telegram_notification_settings WHERE user_id=?`, user.ID).Scan(&tested, &delivered, &lastError); err != nil {
				t.Fatal(err)
			}
			if rec.Code != tc.status || calls.Load() != int32(boolInt(!tc.before)) || tested.Valid == tc.before || delivered.Valid || lastError != "current" {
				t.Fatalf("status=%d calls=%d tested=%v delivered=%v error=%q", rec.Code, calls.Load(), tested.Valid, delivered.Valid, lastError)
			}
		})
	}
}

func TestTelegramTestCooldownFractionalBoundary(t *testing.T) {
	a := newTelegramTestApp(t)
	user, _ := defaultAdminUserAndMailbox(t, a)
	secret, err := a.encryptNotificationSecret(testTelegramBotToken)
	if err != nil {
		t.Fatal(err)
	}
	now := a.now().UTC().Truncate(time.Second)
	a.setNow(func() time.Time { return now })
	last := now.Add(-telegramNotificationTestCooldown + time.Nanosecond).Format(time.RFC3339Nano)
	if _, err := a.db.Exec(`INSERT INTO telegram_notification_settings(user_id,bot_token_ciphertext,chat_id,enabled,last_test_at,created_at,updated_at) VALUES(?,?,'123',1,?,?,?)`, user.ID, secret, last, last, last); err != nil {
		t.Fatal(err)
	}
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		io.WriteString(w, `{"ok":true,"result":true}`)
	}))
	defer server.Close()
	a.telegramAPIBaseURL = server.URL
	for _, want := range []int{http.StatusTooManyRequests, http.StatusOK} {
		req := httptest.NewRequest(http.MethodPost, "/api/me/telegram/test", nil)
		rec := httptest.NewRecorder()
		a.handleTestTelegramSettings(rec, req.WithContext(context.WithValue(req.Context(), userContextKey, user)))
		if rec.Code != want || want == http.StatusTooManyRequests && rec.Header().Get("Retry-After") != "1" {
			t.Errorf("got %d Retry-After=%q want %d", rec.Code, rec.Header().Get("Retry-After"), want)
		}
		now = now.Add(time.Nanosecond)
	}
	if calls.Load() != 1 {
		t.Fatalf("requests=%d", calls.Load())
	}
}

func TestTelegramOutboxExactLeaseAndRetryBoundary(t *testing.T) {
	a := newTelegramTestApp(t)
	user, mb := defaultAdminUserAndMailbox(t, a)
	now := time.Date(2026, 12, 26, 12, 0, 0, 500000000, time.UTC)
	a.setNow(func() time.Time { return now })
	stamp := queueTimestamp(now)
	later := queueTimestamp(now.Add(time.Nanosecond))
	for _, id := range []string{"leased", "future"} {
		due := later
		var until any
		if id == "leased" {
			due = stamp
			until = later
		}
		if _, err := a.db.Exec("INSERT INTO telegram_notification_outbox(id,event_key,user_id,mailbox_id,message_id,rule_id,payload_json,next_attempt_at,created_at,updated_at,lease_token,lease_until) VALUES(?,?,?,?,'msg','rule','{}',?,?,?,'owner',?)", id, id, user.ID, mb.ID, due, stamp, stamp, until); err != nil {
			t.Fatal(err)
		}
		if _, err := a.claimTelegramNotification(t.Context(), id); !errors.Is(err, sql.ErrNoRows) {
			t.Errorf("early claim %s err=%v", id, err)
		}
	}
	// 没有绑定配置，轮询一旦领取就会清理该任务。
	for _, want := range []int{2, 0} {
		if err := a.processDueTelegramNotifications(t.Context()); err != nil {
			t.Fatal(err)
		}
		var n int
		if err := a.db.QueryRow("SELECT COUNT(*) FROM telegram_notification_outbox").Scan(&n); err != nil || n != want {
			t.Errorf("at %s remaining=%d want=%d err=%v", now, n, want, err)
		}
		now = now.Add(time.Nanosecond)
	}
}

func TestTelegramPreflightErrorRefundsLastAttemptAndContinues(t *testing.T) {
	a := newTelegramTestApp(t)
	user, mb := defaultAdminUserAndMailbox(t, a)
	now := a.now().UTC()
	a.setNow(func() time.Time { return now })
	stamp := queueTimestamp(now)
	secret, err := a.encryptNotificationSecret(testTelegramBotToken)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a.db.Exec("INSERT INTO telegram_notification_settings(user_id,bot_token_ciphertext,chat_id,enabled,created_at,updated_at) VALUES(?,?,'123',1,?,?)", user.ID, secret, stamp, stamp); err != nil {
		t.Fatal(err)
	}
	for i, id := range []string{"broken", "healthy"} {
		due := queueTimestamp(now.Add(time.Duration(i-2) * time.Minute))
		if _, err := a.db.Exec(`INSERT INTO telegram_notification_outbox(id,event_key,user_id,mailbox_id,message_id,rule_id,payload_json,next_attempt_at,created_at,updated_at,attempt_count) VALUES(?,?,?,?,'msg','rule','{"text":"hello"}',?,?,?,?)`, id, id, user.ID, mb.ID, due, stamp, stamp, telegramNotificationMaxAttempts-1); err != nil {
			t.Fatal(err)
		}
	}
	// 只让第一条任务在领取后读取设置时发生 Scan 错误。
	if _, err := a.db.Exec(`CREATE TRIGGER preflight_fault AFTER UPDATE OF lease_token ON telegram_notification_outbox WHEN NEW.lease_token<>'' BEGIN
 UPDATE telegram_notification_settings SET enabled=CASE WHEN NEW.id='broken' THEN 'invalid' ELSE 1 END; END`); err != nil {
		t.Fatal(err)
	}
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		io.WriteString(w, `{"ok":true,"result":{"message_id":42}}`)
	}))
	defer server.Close()
	a.telegramAPIBaseURL = server.URL
	if err := a.processDueTelegramNotifications(t.Context()); err == nil {
		t.Error("missing settings error")
	}
	var token, due string
	var attempts int
	if err := a.db.QueryRow("SELECT lease_token,next_attempt_at,attempt_count FROM telegram_notification_outbox WHERE id='broken' AND lease_until IS NULL").Scan(&token, &due, &attempts); err != nil || token != "" || attempts != telegramNotificationMaxAttempts-1 || !parseTime(due).After(now) {
		t.Fatalf("token=%q attempts=%d next=%s err=%v", token, attempts, due, err)
	}
	if calls.Load() != 1 {
		t.Fatalf("healthy notifications sent=%d", calls.Load())
	}
	if _, err := a.db.Exec("DROP TRIGGER preflight_fault"); err != nil {
		t.Fatal(err)
	}
	now = parseTime(due)
	if err := a.processDueTelegramNotifications(t.Context()); err != nil || calls.Load() != 2 {
		t.Fatalf("retry calls=%d err=%v", calls.Load(), err)
	}
}

func TestTelegramFailureDoesNotOverwriteNewBinding(t *testing.T) {
	a := newTelegramTestApp(t)
	user, mb := defaultAdminUserAndMailbox(t, a)
	stamp := queueTimestamp(a.now())
	if _, err := a.db.Exec("INSERT INTO telegram_notification_settings(user_id,bot_token_ciphertext,chat_id,enabled,created_at,updated_at) VALUES(?,'cipher','123',1,?,?)", user.ID, stamp, stamp); err != nil {
		t.Fatal(err)
	}
	// 模拟失败状态落库后、更新设置展示信息之前的重新绑定和待发任务清理。
	if _, err := a.db.Exec(`CREATE TRIGGER rotate_on_failure AFTER UPDATE OF last_error ON telegram_notification_outbox WHEN NEW.id='previous' BEGIN
 UPDATE telegram_notification_settings SET chat_id='456',webhook_secret='new',last_error='current' WHERE user_id=NEW.user_id;
 DELETE FROM telegram_notification_outbox WHERE user_id=NEW.user_id AND delivered_at IS NULL;
 END`); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"previous", "active"} {
		if _, err := a.db.Exec("INSERT INTO telegram_notification_outbox(id,event_key,user_id,mailbox_id,message_id,rule_id,payload_json,next_attempt_at,created_at,updated_at) VALUES(?,?,?,?,'msg','rule','{}',?,?,?)", id, id, user.ID, mb.ID, stamp, stamp, stamp); err != nil {
			t.Fatal(err)
		}
		item, err := a.claimTelegramNotification(t.Context(), id)
		if err != nil {
			t.Fatal(err)
		}
		a.failTelegramNotification(t.Context(), id, user.ID, item.attempt, item.leaseToken, errors.New(id))
		settings, err := a.telegramSettingsRecord(t.Context(), user.ID)
		want := "current"
		if id == "active" {
			want = "active"
		}
		if err != nil || settings.LastError != want || settings.ChatID != "456" {
			t.Errorf("%s chat=%q reason=%q err=%v", id, settings.ChatID, settings.LastError, err)
		}
	}
}

func TestTelegramReceiptFailureDoesNotResendAcceptedMessage(t *testing.T) {
	for _, name := range []string{"transient", "persistent"} {
		t.Run(name, func(t *testing.T) {
			a := newTelegramTestApp(t)
			user, mb := defaultAdminUserAndMailbox(t, a)
			cipher, err := a.encryptNotificationSecret(testTelegramBotToken)
			if err != nil {
				t.Fatal(err)
			}
			now := a.now().UTC()
			a.setNow(func() time.Time { return now })
			stamp := queueTimestamp(now)
			if _, err := a.db.Exec("INSERT INTO telegram_notification_settings(user_id,bot_token_ciphertext,chat_id,enabled,created_at,updated_at) VALUES(?,?,'123',1,?,?)", user.ID, cipher, stamp, stamp); err != nil {
				t.Fatal(err)
			}
			if _, err := a.db.Exec(`INSERT INTO telegram_notification_outbox(id,event_key,user_id,mailbox_id,message_id,rule_id,payload_json,next_attempt_at,created_at,updated_at) VALUES('out','key',?,?,'msg','rule','{"text":"hello"}',?,?,?)`, user.ID, mb.ID, stamp, stamp, stamp); err != nil {
				t.Fatal(err)
			}
			// SQLite RAISE(FAIL) 保留此前的计数写入，可以只让首次回执更新失败。
			if _, err := a.db.Exec("CREATE TABLE receipt_attempts (n INTEGER)"); err != nil {
				t.Fatal(err)
			}
			guard := "WHEN NOT EXISTS (SELECT 1 FROM receipt_attempts)"
			if name == "persistent" {
				guard = ""
			}
			if _, err := a.db.Exec("CREATE TRIGGER block_receipt BEFORE UPDATE OF delivered_parts ON telegram_notification_outbox " + guard + " BEGIN INSERT INTO receipt_attempts VALUES(1); SELECT RAISE(FAIL,'private database detail'); END"); err != nil {
				t.Fatal(err)
			}
			var calls atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				io.WriteString(w, `{"ok":true,"result":{"message_id":42}}`)
			}))
			defer server.Close()
			a.telegramAPIBaseURL = server.URL
			for range 2 {
				if err := a.processDueTelegramNotifications(t.Context()); err != nil {
					t.Fatal(err)
				}
				now = now.Add(time.Hour)
			}
			var attempts, parts, mid int
			var delivered bool
			var reason string
			if err := a.db.QueryRow("SELECT attempt_count,delivered_parts,telegram_message_id,delivered_at IS NOT NULL,last_error FROM telegram_notification_outbox WHERE id='out' AND lease_token='' AND lease_until IS NULL").Scan(&attempts, &parts, &mid, &delivered, &reason); err != nil {
				t.Fatal(err)
			}
			if calls.Load() != 1 {
				t.Errorf("sendMessage called %d times", calls.Load())
			}
			if name == "persistent" {
				if delivered || attempts != telegramNotificationMaxAttempts || !strings.Contains(reason, "accepted") || strings.Contains(reason, "private") {
					t.Errorf("delivered=%v attempts=%d error=%q", delivered, attempts, reason)
				}
			} else if !delivered || parts != 1 || attempts != 1 || mid != 42 || reason != "" {
				t.Errorf("delivered=%v attempts=%d parts=%d id=%d error=%q", delivered, attempts, parts, mid, reason)
			}
		})
	}
}

func TestTelegramRetriesFailureWritebackWithoutSendingAgain(t *testing.T) {
	for _, mode := range []string{"permanent", "rate-limit", "preflight", "reclaimed"} {
		t.Run(mode, func(t *testing.T) {
			a := newTelegramTestApp(t)
			now := a.now().UTC()
			a.setNow(func() time.Time { return now })
			item := seedTelegramPreflight(t, a)
			// FAIL 保留触发器之前写入的计数。首次清租失败后模拟租约已被接管。
			if _, err := a.db.Exec("CREATE TABLE failed_once(n INTEGER)"); err != nil {
				t.Fatal(err)
			}
			takeover := ""
			if mode == "reclaimed" {
				takeover = "UPDATE telegram_notification_outbox SET lease_token='replacement' WHERE id=OLD.id;"
			}
			if _, err := a.db.Exec(`CREATE TRIGGER fail_release BEFORE UPDATE OF lease_token ON telegram_notification_outbox
 WHEN NEW.lease_token='' AND NOT EXISTS (SELECT 1 FROM failed_once) BEGIN
 INSERT INTO failed_once VALUES (1); ` + takeover + ` SELECT RAISE(FAIL,'temporary write error'); END`); err != nil {
				t.Fatal(err)
			}
			wantAttempts, wantError, wantToken, wantNext := item.attempt, "rejected", "", now.Add(4*time.Minute)
			if mode == "preflight" {
				if err := a.deferTelegramPreflight(t.Context(), item); err != nil {
					t.Fatal(err)
				}
				wantAttempts, wantError, wantNext = 0, "", now.Add(sendRetryDelay(1))
			} else {
				a.failTelegramNotification(t.Context(), item.id, item.userID, item.attempt, item.leaseToken, &telegramDeliveryError{message: "rejected", retryAfter: 4 * time.Minute, permanent: mode == "permanent"})
				if mode == "permanent" {
					wantAttempts = telegramNotificationMaxAttempts
				}
				if mode == "reclaimed" {
					wantToken, wantError, wantNext = "replacement", "", now
				}
			}
			var attempts int
			var taskError, settingsError, token, next string
			err := a.db.QueryRow(`SELECT o.attempt_count,o.last_error,s.last_error,o.lease_token,o.next_attempt_at FROM telegram_notification_outbox o JOIN telegram_notification_settings s ON s.user_id=o.user_id WHERE o.id=?`, item.id).Scan(&attempts, &taskError, &settingsError, &token, &next)
			if err != nil || attempts != wantAttempts || taskError != wantError || settingsError != wantError || token != wantToken || next != queueTimestamp(wantNext) {
				t.Fatalf("attempts=%d task=%q settings=%q lease matches=%t next=%s err=%v", attempts, taskError, settingsError, token == wantToken, next, err)
			}
		})
	}
}
