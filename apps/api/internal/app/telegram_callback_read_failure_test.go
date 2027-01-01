package app

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

type telegramCallbackReadFault struct {
	adminCountingConnector
	stage        string
	err          error
	rowError     bool
	hits, closed int
}

func (f *telegramCallbackReadFault) Connect(ctx context.Context) (driver.Conn, error) {
	conn, err := f.adminCountingConnector.Connect(ctx)
	if err != nil {
		return nil, err
	}
	return &telegramCallbackReadFaultConn{Conn: conn, fault: f}, nil
}

type telegramCallbackReadFaultConn struct {
	driver.Conn
	fault *telegramCallbackReadFault
}

func (c *telegramCallbackReadFaultConn) ExecContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Result, error) {
	return c.Conn.(driver.ExecerContext).ExecContext(ctx, query, args)
}

func (c *telegramCallbackReadFaultConn) QueryContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Rows, error) {
	f := c.fault
	outbox := strings.HasPrefix(query, "SELECT o.payload_json,o.chat_id FROM telegram_notification_outbox o")
	if f.err == nil || (f.stage == "outbox") != outbox {
		return c.Conn.(driver.QueryerContext).QueryContext(ctx, query, args)
	}
	f.hits++
	if !f.rowError {
		return nil, f.err
	}
	rows, err := c.Conn.(driver.QueryerContext).QueryContext(ctx, query, args)
	if err != nil {
		return nil, err
	}
	return &telegramCallbackReadFaultRows{Rows: rows, fault: f}, nil
}

type telegramCallbackReadFaultRows struct {
	driver.Rows
	fault *telegramCallbackReadFault
}

func (r *telegramCallbackReadFaultRows) Next([]driver.Value) error { return r.fault.err }
func (r *telegramCallbackReadFaultRows) Close() error {
	r.fault.closed++
	return r.Rows.Close()
}

type telegramCallbackReadCall struct {
	method     string
	Text       string
	Chat       string `json:"chat_id"`
	MessageID  int64  `json:"message_id"`
	CallbackID string `json:"callback_query_id"`
}

type telegramCallbackReadFixture struct {
	app          *App
	settings     telegramSettingsRecord
	callback     telegramCallbackQuery
	payload      telegramNotificationPayload
	calls        chan telegramCallbackReadCall
	summaryCalls atomic.Int32
}

func newTelegramCallbackReadFixture(t *testing.T) *telegramCallbackReadFixture {
	t.Helper()
	f := &telegramCallbackReadFixture{app: newTelegramTestApp(t), calls: make(chan telegramCallbackReadCall, 8)}
	a := f.app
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
	ai := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.summaryCalls.Add(1)
		io.WriteString(w, `{"choices":[{"message":{"content":"summary marker"}}]}`)
	}))
	t.Cleanup(ai.Close)
	a.updateConfig(func(cfg *Config) {
		cfg.TelegramSummaryEnabled = true
		cfg.SummaryAIBaseURL = ai.URL
		cfg.SummaryAIKey, cfg.SummaryAIModel = "test", "test"
	})
	user, mailbox := defaultAdminUserAndMailbox(t, a)
	cipher, err := a.encryptNotificationSecret(testTelegramBotToken)
	if err != nil {
		t.Fatal(err)
	}
	stamp := queueTimestamp(a.now())
	if _, err := a.db.Exec(`INSERT INTO telegram_notification_settings
		(user_id,bot_token_ciphertext,chat_id,enabled,created_at,updated_at) VALUES (?,?,'-123',1,?,?)`, user.ID, cipher, stamp, stamp); err != nil {
		t.Fatal(err)
	}
	f.settings, err = a.telegramSettingsRecord(t.Context(), user.ID)
	if err != nil {
		t.Fatal(err)
	}
	f.payload = telegramNotificationPayload{
		Text: "card", TranslatedCard: "delivered card",
		Body: strings.Repeat("word ", 590) + "end of the first page " + strings.Repeat("中文", 100),
	}
	if _, err := a.db.Exec(`INSERT INTO telegram_notification_outbox
		(id,event_key,user_id,mailbox_id,message_id,rule_id,payload_json,next_attempt_at,created_at,updated_at,delivered_at,telegram_message_id,chat_id)
		VALUES ('notice','callback-read',?,?,'mail','',?,?,?,?,?,77,'-123')`,
		user.ID, mailbox.ID, jsonEncode(f.payload), stamp, stamp, stamp, stamp); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal([]byte(`{"id":"callback","message":{"message_id":77,"chat":{"id":-123,"type":"group"}}}`), &f.callback); err != nil {
		t.Fatal(err)
	}
	return f
}

func (f *telegramCallbackReadFixture) result(t *testing.T, method, text string) {
	t.Helper()
	if len(f.calls) != 2 {
		t.Fatalf("callback API calls=%d, want acknowledgment and %s", len(f.calls), method)
	}
	ack, result := <-f.calls, <-f.calls
	if ack.method != "answerCallbackQuery" || ack.CallbackID != f.callback.ID {
		t.Errorf("first callback call=%s id=%q", ack.method, ack.CallbackID)
	}
	if result.method != method || result.Chat != "-123" || !strings.Contains(result.Text, text) {
		t.Errorf("callback result method=%s chat=%q text=%q, want %s containing %q", result.method, result.Chat, result.Text, method, text)
	}
	if method == "editMessageText" && result.MessageID != f.callback.Message.MessageID {
		t.Errorf("edited message=%d, want original message", result.MessageID)
	}
}

func TestTelegramCallbackReadFailureCanRetry(t *testing.T) {
	for _, stage := range []string{"outbox", "user"} {
		for _, mode := range []string{"query", "rows"} {
			t.Run(stage+"/"+mode, func(t *testing.T) {
				f := newTelegramCallbackReadFixture(t)
				fault := &telegramCallbackReadFault{
					adminCountingConnector: adminCountingConnector{f.app.db.Driver(), sqliteDSN(f.app.config().DBPath), &adminSQLCounts{}},
					stage:                  stage, rowError: mode == "rows",
				}
				instance := cloneTestApp(f.app)
				instance.telegramAPIBaseURL = f.app.telegramAPIBaseURL
				instance.db = sql.OpenDB(fault)
				instance.db.SetMaxOpenConns(1)
				t.Cleanup(func() { instance.db.Close() })
				readError := errors.New("temporary callback read failure")
				fault.err = readError
				if _, _, err := instance.telegramOutboxContent(t.Context(), f.settings, "notice", f.callback.Message.Chat, 77); !errors.Is(err, readError) {
					t.Errorf("content lookup lost original read error: %v", err)
				}
				for _, action := range []struct{ name, want string }{{"p", "word"}, {"p2", strings.Repeat("中文", 100)}, {"l", "delivered card"}, {"s", "summary marker"}} {
					t.Run(action.name, func(t *testing.T) {
						f.callback.Data = action.name + ":notice"
						fault.err, fault.hits, fault.closed = readError, 0, 0
						before := f.summaryCalls.Load()
						instance.handleTelegramCallback(t.Context(), f.settings, &f.callback)
						f.result(t, "sendMessage", "暂时无法读取这条推送，请稍后重试。")
						if fault.hits != 1 || mode == "rows" && fault.closed != 1 || fault.counts.writes != 0 || instance.db.Stats().InUse != 0 {
							t.Errorf("failed callback hits=%d closed=%d writes=%d inUse=%d", fault.hits, fault.closed, fault.counts.writes, instance.db.Stats().InUse)
						}
						if f.summaryCalls.Load() != before {
							t.Fatal("failed content lookup called summary service")
						}
						fault.err = nil
						instance.handleTelegramCallback(t.Context(), f.settings, &f.callback)
						f.result(t, "editMessageText", action.want)
						wantSummary := before
						if action.name == "s" {
							wantSummary++
						}
						if f.summaryCalls.Load() != wantSummary || fault.counts.writes != 0 || instance.db.Stats().InUse != 0 {
							t.Errorf("recovered callback summary=%d writes=%d inUse=%d", f.summaryCalls.Load(), fault.counts.writes, instance.db.Stats().InUse)
						}
					})
				}
				var stored string
				if err := f.app.db.QueryRow("SELECT payload_json FROM telegram_notification_outbox WHERE id='notice'").Scan(&stored); err != nil || stored != jsonEncode(f.payload) {
					t.Errorf("callback changed stored content: %v", err)
				}
			})
		}
	}
}

func TestTelegramCallbackMissingAndMalformedContent(t *testing.T) {
	for _, tc := range []struct{ name, raw, want string }{
		{"missing", "", "这条推送已经找不到了"},
		{"syntax", `{"body":`, "这条推送内容无法解析，请在网页端查看邮件。"},
		{"type", `{"body":false}`, "这条推送内容无法解析，请在网页端查看邮件。"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newTelegramCallbackReadFixture(t)
			if tc.raw == "" {
				if _, err := f.app.db.Exec("DELETE FROM telegram_notification_outbox WHERE id='notice'"); err != nil {
					t.Fatal(err)
				}
			} else if _, err := f.app.db.Exec("UPDATE telegram_notification_outbox SET payload_json=? WHERE id='notice'", tc.raw); err != nil {
				t.Fatal(err)
			}
			for _, action := range []string{"p", "p2", "l", "s"} {
				f.callback.Data = action + ":notice"
				f.app.handleTelegramCallback(t.Context(), f.settings, &f.callback)
				f.result(t, "sendMessage", tc.want)
			}
			if f.summaryCalls.Load() != 0 || f.app.db.Stats().InUse != 0 {
				t.Errorf("unavailable content summary=%d inUse=%d", f.summaryCalls.Load(), f.app.db.Stats().InUse)
			}
			if tc.raw != "" {
				if _, err := f.app.db.Exec("UPDATE telegram_notification_outbox SET payload_json=? WHERE id='notice'", jsonEncode(f.payload)); err != nil {
					t.Fatal(err)
				}
				f.callback.Data = "l:notice"
				f.app.handleTelegramCallback(t.Context(), f.settings, &f.callback)
				f.result(t, "editMessageText", "delivered card")
			}
		})
	}
}
