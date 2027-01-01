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
	"slices"
	"strings"
	"testing"
	"time"
)

type telegramReplyReadFault struct {
	adminCountingConnector
	stage                     string
	fail, rowError            bool
	hits, closed, legacyReads int
}

func (f *telegramReplyReadFault) Connect(ctx context.Context) (driver.Conn, error) {
	conn, err := f.adminCountingConnector.Connect(ctx)
	if err != nil {
		return nil, err
	}
	return &telegramReplyReadFaultConn{Conn: conn, fault: f}, nil
}

type telegramReplyReadFaultConn struct {
	driver.Conn
	fault *telegramReplyReadFault
}

func (c *telegramReplyReadFaultConn) QueryContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Rows, error) {
	f := c.fault
	stage := ""
	switch {
	case query == telegramReplyExactSQL:
		stage = "exact"
	case query == telegramReplyLegacySQL:
		stage = "legacy"
		f.legacyReads++
	case strings.Contains(query, "FROM mailboxes WHERE id=? AND user_id=? AND status='active'"):
		stage = "mailbox"
	case strings.HasPrefix(query, "SELECT from_addr,COALESCE(reply_to,'')"):
		stage = "message"
	}
	if !f.fail || stage != f.stage {
		return c.Conn.(driver.QueryerContext).QueryContext(ctx, query, args)
	}
	f.hits++
	if !f.rowError {
		return nil, errors.New("temporary reply read failure")
	}
	rows, err := c.Conn.(driver.QueryerContext).QueryContext(ctx, query, args)
	if err != nil {
		return nil, err
	}
	return &telegramReplyReadFaultRows{Rows: rows, fault: f}, nil
}

type telegramReplyReadFaultRows struct {
	driver.Rows
	fault *telegramReplyReadFault
}

func (r *telegramReplyReadFaultRows) Next([]driver.Value) error {
	return errors.New("temporary reply row read failure")
}

func (r *telegramReplyReadFaultRows) Close() error {
	r.fault.closed++
	return r.Rows.Close()
}

func telegramReplyReadFixture(t *testing.T, legacy bool) (*App, telegramSettingsRecord, *telegramIncomingMessage, <-chan string) {
	t.Helper()
	a := newTelegramTestApp(t)
	a.updateConfig(func(cfg *Config) { cfg.SMTPHost, cfg.SMTPPort = "127.0.0.1", "1" })
	user, mailbox := defaultAdminUserAndMailbox(t, a)
	cipher, err := a.encryptNotificationSecret(testTelegramBotToken)
	if err != nil {
		t.Fatal(err)
	}
	settings := telegramSettingsRecord{UserID: user.ID, ChatID: "123", BotTokenCiphertext: cipher, Enabled: true}
	receipts := make(chan string, 4)
	bot := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Text string
			Chat string `json:"chat_id"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
			return
		}
		if body.Chat != "123" || !strings.HasSuffix(r.URL.Path, "/sendMessage") {
			t.Error("unexpected reply receipt destination")
		}
		receipts <- body.Text
		io.WriteString(w, `{"ok":true,"result":{"message_id":99}}`)
	}))
	t.Cleanup(bot.Close)
	a.telegramAPIBaseURL = bot.URL
	inbox, err := a.ensureFolder(t.Context(), mailbox.ID, "Inbox")
	if err != nil {
		t.Fatal(err)
	}
	for i, name := range []string{"earlier", "latest"} {
		now := a.now().Add(time.Duration(i-1) * time.Hour)
		id, err := a.insertMessage(t.Context(), storedMessage{
			MailboxID: mailbox.ID, FolderID: inbox, MessageUID: newID("uid"), MessageID: "<" + name + "@example.test>",
			From: name + "@example.test", Subject: name, To: []string{mailbox.Address},
			SentAt: now, ReceivedAt: now, BodyText: "Original message",
		}, nil)
		if err != nil {
			t.Fatal(err)
		}
		telegramID := 77 + i
		if legacy && i == 0 {
			telegramID = 0
		}
		stamp := queueTimestamp(now)
		if _, err := a.db.Exec(`INSERT INTO telegram_notification_outbox
			(id,event_key,user_id,mailbox_id,message_id,rule_id,payload_json,next_attempt_at,created_at,updated_at,delivered_at,telegram_message_id,chat_id)
			VALUES (?,?,?,?,?,'','{}',?,?,?,?,?,'123')`, name, name, user.ID, mailbox.ID, id, stamp, stamp, stamp, stamp, telegramID); err != nil {
			t.Fatal(err)
		}
	}
	msg := &telegramIncomingMessage{Chat: telegramChat{ID: 123}, MessageID: 80, Text: "Please confirm.", ReplyToMessage: &telegramReplyTo{MessageID: 77}}
	return a, settings, msg, receipts
}

func telegramReplyReadReceipt(t *testing.T, receipts <-chan string, want string) {
	t.Helper()
	select {
	case got := <-receipts:
		if got != want {
			t.Errorf("reply receipt=%q, want %q", got, want)
		}
	default:
		t.Error("missing reply receipt")
	}
}

func TestTelegramReplyReadFailureRetriesOriginalNotification(t *testing.T) {
	for _, stage := range []string{"exact", "legacy", "mailbox", "message"} {
		for _, mode := range []string{"query", "rows"} {
			t.Run(stage+"/"+mode, func(t *testing.T) {
				a, settings, msg, receipts := telegramReplyReadFixture(t, stage == "legacy")
				fault := &telegramReplyReadFault{
					adminCountingConnector: adminCountingConnector{a.db.Driver(), sqliteDSN(a.config().DBPath), &adminSQLCounts{}},
					stage:                  stage, fail: true, rowError: mode == "rows",
				}
				instance := cloneTestApp(a)
				instance.telegramAPIBaseURL = a.telegramAPIBaseURL
				instance.db = sql.OpenDB(fault)
				instance.db.SetMaxOpenConns(1)
				t.Cleanup(func() { instance.db.Close() })
				instance.handleTelegramReply(t.Context(), settings, msg)
				telegramReplyReadReceipt(t, receipts, "暂时无法读取原邮件，请稍后重试回复同一条推送。")
				wantLegacy := 0
				if stage == "legacy" {
					wantLegacy = 1
				}
				if fault.hits != 1 || fault.legacyReads != wantLegacy || fault.counts.writes != 0 || mode == "rows" && fault.closed != 1 {
					t.Errorf("fault hits=%d legacy reads=%d writes=%d closed=%d", fault.hits, fault.legacyReads, fault.counts.writes, fault.closed)
				}
				var queued int
				if err := a.db.QueryRow("SELECT COUNT(*) FROM send_queue").Scan(&queued); err != nil || queued != 0 {
					t.Fatalf("failed lookup queued=%d err=%v", queued, err)
				}

				// Repeating the same reply after the read recovers must still target
				// the earlier notification, even though a newer one is available.
				fault.fail = false
				instance.handleTelegramReply(t.Context(), settings, msg)
				telegramReplyReadReceipt(t, receipts, "已回复 earlier@example.test")
				var recipientJSON, subject, parent string
				if err := a.db.QueryRow(`SELECT q.recipients_json,m.subject,m.in_reply_to FROM send_queue q
					JOIN messages m ON m.id=q.sent_message_id`).Scan(&recipientJSON, &subject, &parent); err != nil {
					t.Fatal(err)
				}
				var recipients []string
				if err := json.Unmarshal([]byte(recipientJSON), &recipients); err != nil || !slices.Equal(recipients, []string{"earlier@example.test"}) || subject != "Re: earlier" || parent != "<earlier@example.test>" {
					t.Errorf("recovered reply recipients=%v subject=%q parent=%q err=%v", recipients, subject, parent, err)
				}
				if err := a.db.QueryRow("SELECT COUNT(*) FROM send_queue").Scan(&queued); err != nil || queued != 1 {
					t.Errorf("recovered reply queued=%d err=%v", queued, err)
				}
			})
		}
	}
}

func TestTelegramReplyMissingTargetsKeepNotFoundReceipts(t *testing.T) {
	for _, tc := range []struct{ name, query, want string }{
		{"notification", "DELETE FROM telegram_notification_outbox", "没找到这条推送对应的邮件，请直接回复最新一条推送。"},
		{"mailbox", "UPDATE telegram_notification_outbox SET mailbox_id='missing' WHERE id='earlier'", "原邮箱已不存在，无法回复。"},
		{"message", "UPDATE telegram_notification_outbox SET message_id='missing' WHERE id='earlier'", "原邮件已不存在，无法回复。"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a, settings, msg, receipts := telegramReplyReadFixture(t, false)
			if _, err := a.db.Exec(tc.query); err != nil {
				t.Fatal(err)
			}
			a.handleTelegramReply(t.Context(), settings, msg)
			telegramReplyReadReceipt(t, receipts, tc.want)
			var queued int
			if err := a.db.QueryRow("SELECT COUNT(*) FROM send_queue").Scan(&queued); err != nil || queued != 0 {
				t.Errorf("missing target queued=%d err=%v", queued, err)
			}
		})
	}
}
