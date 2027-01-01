package app

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

type telegramFlagEventFixture struct {
	app      *App
	settings telegramSettingsRecord
	callback telegramCallbackQuery
	id       string
	calls    chan telegramCallbackReadCall
}

func newTelegramFlagEventFixture(t *testing.T) *telegramFlagEventFixture {
	t.Helper()
	f := &telegramFlagEventFixture{app: newTelegramTestApp(t), calls: make(chan telegramCallbackReadCall, 4)}
	a := f.app
	a.updateConfig(func(cfg *Config) { cfg.MaildirRoot = t.TempDir() })
	user, mailbox := defaultAdminUserAndMailbox(t, a)
	f.id, _, _ = insertInboxMessage(t, a, t.Context(), mailbox.ID, "<telegram-flags@example.test>", false)
	cipher, err := a.encryptNotificationSecret(testTelegramBotToken)
	if err != nil {
		t.Fatal(err)
	}
	stamp := queueTimestamp(a.now())
	if _, err := a.db.Exec(`INSERT INTO telegram_notification_settings
		(user_id,bot_token_ciphertext,chat_id,enabled,created_at,updated_at) VALUES (?,?,'123',1,?,?)`, user.ID, cipher, stamp, stamp); err != nil {
		t.Fatal(err)
	}
	f.settings, err = a.telegramSettingsRecord(t.Context(), user.ID)
	if err != nil {
		t.Fatal(err)
	}
	payload := telegramNotificationPayload{Text: "card", Body: "local message body"}
	if _, err := a.db.Exec(`INSERT INTO telegram_notification_outbox
		(id,event_key,user_id,mailbox_id,message_id,rule_id,payload_json,next_attempt_at,created_at,updated_at,delivered_at,telegram_message_id,chat_id)
		VALUES ('notice','flag-events',?,?,?,'',?,?,?,?,?,55,'123')`,
		user.ID, mailbox.ID, f.id, jsonEncode(payload), stamp, stamp, stamp, stamp); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal([]byte(`{"id":"flag-callback","from":{"id":123},"message":{"message_id":55,"chat":{"type":"private","id":123}}}`), &f.callback); err != nil {
		t.Fatal(err)
	}
	bot := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var call telegramCallbackReadCall
		if err := json.NewDecoder(r.Body).Decode(&call); err != nil {
			t.Error(err)
		}
		call.method = r.URL.Path[strings.LastIndex(r.URL.Path, "/")+1:]
		f.calls <- call
		io.WriteString(w, `{"ok":true,"result":true}`)
	}))
	t.Cleanup(bot.Close)
	a.telegramAPIBaseURL = bot.URL
	return f
}

func (f *telegramFlagEventFixture) click(t *testing.T, action, wantMethod string) {
	t.Helper()
	f.callback.Data = action + ":notice"
	f.app.handleTelegramCallback(t.Context(), f.settings, &f.callback)
	if len(f.calls) != 2 {
		t.Fatalf("%s API calls=%d, want acknowledgment and %s", action, len(f.calls), wantMethod)
	}
	ack, result := <-f.calls, <-f.calls
	if ack.method != "answerCallbackQuery" || result.method != wantMethod {
		t.Fatalf("%s API methods=%s,%s", action, ack.method, result.method)
	}
}

func TestTelegramLocalFlagChangesPublishSyncEvents(t *testing.T) {
	f := newTelegramFlagEventFixture(t)
	a := f.app
	calls := countDeliverySQL(t, a)
	events, stop := a.subscribeSyncEvents(f.settings.UserID)
	defer stop()
	second, stopSecond := a.subscribeSyncEvents(f.settings.UserID)
	defer stopSecond()
	checkEvents := func(t *testing.T, want int) {
		t.Helper()
		for i, stream := range []<-chan struct{}{events, second} {
			if got := len(stream); got != want {
				t.Errorf("stream %d events=%d, want %d", i, got, want)
			}
			select {
			case <-stream:
			default:
			}
		}
	}
	state := func(t *testing.T) maildirMessageState {
		t.Helper()
		s, err := a.maildirMessageState(t.Context(), f.id)
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	before := state(t)
	f.click(t, "p", "editMessageText")
	checkEvents(t, 0)
	if after := state(t); after != before {
		t.Fatal("preview changed mail state")
	}
	for _, tc := range []struct {
		flag          string
		read, starred bool
		fileFlags     string
	}{
		{"read", true, false, "S"},
		{"star", true, true, "FS"},
		{"unread", false, true, "F"},
		{"unstar", false, false, ""},
	} {
		t.Run(tc.flag, func(t *testing.T) {
			before := state(t)
			beforeCalls := calls.Load()
			f.click(t, tc.flag+":1", "editMessageText")
			t.Logf("changed callback SQL calls=%d", calls.Load()-beforeCalls)
			checkEvents(t, 1)
			after := state(t)
			if after.IsRead != tc.read || after.IsStarred != tc.starred || after.IMAPModSeq <= before.IMAPModSeq || after.IMAPUID != before.IMAPUID {
				t.Fatalf("before=%+v after=%+v", before, after)
			}
			_, _, flags, _ := splitMaildirName(filepath.Base(after.RawPath))
			if flags != tc.fileFlags {
				t.Fatalf("file flags=%q, want %q", flags, tc.fileFlags)
			}
			if _, err := os.Stat(after.RawPath); err != nil {
				t.Fatal(err)
			}
			beforeCalls = calls.Load()
			f.click(t, tc.flag+":1", "editMessageText")
			t.Logf("repeated callback SQL calls=%d", calls.Load()-beforeCalls)
			f.click(t, "p", "editMessageText")
			checkEvents(t, 0)
			if replay := state(t); replay != after {
				t.Fatal("repeated flag or preview changed mail state")
			}
		})
	}
}

func TestTelegramLocalFlagFailureDoesNotPublishSyncEvents(t *testing.T) {
	f := newTelegramFlagEventFixture(t)
	a := f.app
	events, stop := a.subscribeSyncEvents(f.settings.UserID)
	defer stop()
	for _, flag := range []string{"read", "star"} {
		t.Run(flag, func(t *testing.T) {
			if _, err := a.db.Exec(`CREATE TRIGGER fail_telegram_flag BEFORE UPDATE OF is_read,is_starred ON messages
			 BEGIN SELECT RAISE(ABORT,'temporary flag write failure'); END`); err != nil {
				t.Fatal(err)
			}
			before, err := a.maildirMessageState(t.Context(), f.id)
			if err != nil {
				t.Fatal(err)
			}
			f.click(t, flag+":1", "sendMessage")
			if len(events) != 0 {
				t.Fatal("failed flag change published an event")
			}
			if after, err := a.maildirMessageState(t.Context(), f.id); err != nil || after != before {
				t.Fatalf("failed flag change altered state: %+v -> %+v, err=%v", before, after, err)
			}
			if _, err := os.Stat(before.RawPath); err != nil {
				t.Fatal(err)
			}
			if _, err := a.db.Exec("DROP TRIGGER fail_telegram_flag"); err != nil {
				t.Fatal(err)
			}
			f.click(t, flag+":1", "editMessageText")
			if len(events) != 1 {
				t.Errorf("successful retry events=%d, want 1", len(events))
			}
			select {
			case <-events:
			default:
			}
		})
	}
}
