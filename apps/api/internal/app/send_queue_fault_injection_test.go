package app

import (
	"bufio"
	"context"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"net/textproto"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
)

// 发信队列的异常模拟：用真实 TCP 的假 SMTP 服务器，覆盖重试、部分拒收、
// 投递结果未知、崩溃后靠投递标记收尾这四条路径。这些分支只在对方 MTA
// 异常时才会走到，平时的手工测试永远碰不到。

type fakeSMTPAttempt struct {
	Rcpts  []string
	Final  int
	Closed bool
}

type queueFakeSMTP struct {
	listener        net.Listener
	mu              sync.Mutex
	rcptCode        map[string]int
	beforeDataReply func()
	beforeReply     func()
	beforeQuitReply func()
	final           int // DATA 之后返回的状态码；0 表示直接断开（模拟结果未知）
	attempts        []fakeSMTPAttempt
	accepted        [][]byte
	wg              sync.WaitGroup
}

func startQueueFakeSMTP(t *testing.T) *queueFakeSMTP {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	f := &queueFakeSMTP{listener: ln, rcptCode: map[string]int{}, final: 250}
	t.Cleanup(func() {
		_ = ln.Close()
		f.wg.Wait()
	})
	f.wg.Add(1)
	go func() {
		defer f.wg.Done()
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			f.wg.Add(1)
			go func() {
				defer f.wg.Done()
				f.serve(conn)
			}()
		}
	}()
	return f
}

func (f *queueFakeSMTP) serve(conn net.Conn) {
	defer conn.Close()
	rd := textproto.NewReader(bufio.NewReader(conn))
	fmt.Fprint(conn, "220 fake.example.test ESMTP\r\n")
	attempt := fakeSMTPAttempt{}
	for {
		line, err := rd.ReadLine()
		if err != nil {
			f.record(attempt, nil)
			return
		}
		switch {
		case strings.HasPrefix(line, "EHLO"), strings.HasPrefix(line, "HELO"):
			fmt.Fprint(conn, "250-fake.example.test\r\n250-8BITMIME\r\n250 OK\r\n")
		case strings.HasPrefix(line, "MAIL FROM"):
			fmt.Fprint(conn, "250 OK\r\n")
		case strings.HasPrefix(line, "RCPT TO"):
			addr := strings.TrimSpace(strings.TrimSuffix(strings.TrimPrefix(line, "RCPT TO:"), ">"))
			addr = strings.TrimPrefix(addr, "<")
			attempt.Rcpts = append(attempt.Rcpts, addr)
			f.mu.Lock()
			code := f.rcptCode[addr]
			f.mu.Unlock()
			if code == 0 {
				code = 250
			}
			fmt.Fprintf(conn, "%d rcpt %s\r\n", code, addr)
		case line == "DATA":
			f.mu.Lock()
			beforeDataReply := f.beforeDataReply
			f.mu.Unlock()
			if beforeDataReply != nil {
				beforeDataReply()
			}
			fmt.Fprint(conn, "354 go ahead\r\n")
			data, readErr := rd.ReadDotBytes()
			if readErr != nil {
				f.record(attempt, nil)
				return
			}
			f.mu.Lock()
			final := f.final
			beforeReply := f.beforeReply
			beforeQuitReply := f.beforeQuitReply
			f.mu.Unlock()
			if beforeReply != nil {
				beforeReply()
			}
			if final == 0 {
				attempt.Closed = true
				f.record(attempt, nil)
				return
			}
			attempt.Final = final
			f.record(attempt, data)
			fmt.Fprintf(conn, "%d done\r\n", final)
			if final == 250 && beforeQuitReply != nil {
				if line, err := rd.ReadLine(); err == nil && line == "QUIT" {
					beforeQuitReply()
					fmt.Fprint(conn, "221 bye\r\n")
				}
			}
			return
		case line == "QUIT":
			fmt.Fprint(conn, "221 bye\r\n")
			return
		default:
			fmt.Fprint(conn, "250 OK\r\n")
		}
	}
}

func (f *queueFakeSMTP) record(attempt fakeSMTPAttempt, body []byte) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.attempts = append(f.attempts, attempt)
	if attempt.Final == 250 && body != nil {
		f.accepted = append(f.accepted, body)
	}
}

func (f *queueFakeSMTP) setRcptCode(addr string, code int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.rcptCode[addr] = code
}

func (f *queueFakeSMTP) setFinal(code int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.final = code
}

func (f *queueFakeSMTP) snapshot() (attempts []fakeSMTPAttempt, accepted int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]fakeSMTPAttempt(nil), f.attempts...), len(f.accepted)
}

func (f *queueFakeSMTP) addr() (host, port string) {
	host, port, _ = net.SplitHostPort(f.listener.Addr().String())
	return host, port
}

func queueFixture(t *testing.T, smtp *queueFakeSMTP) (a *App, queueID string) {
	t.Helper()
	a = newTestApp(t)
	stopTestWorkers(a)
	host, port := smtp.addr()
	a.updateConfig(func(cfg *Config) {
		cfg.SMTPHost = host
		cfg.SMTPPort = port
		cfg.SMTPUsername = ""
		cfg.SMTPRequireTLS = false
	})
	ctx := context.Background()
	mailboxID := adminMailboxIDForTest(t, a)
	var userID string
	if err := a.db.QueryRow(`SELECT user_id FROM mailboxes WHERE id=?`, mailboxID).Scan(&userID); err != nil {
		t.Fatalf("load mailbox owner: %v", err)
	}
	id, err := a.enqueueSend(ctx, sendQueueInput{
		UserID:        userID,
		MailboxID:     mailboxID,
		SentMessageID: "",
		MessageID:     "<queue-fault@example.test>",
		Source:        "webmail",
		MailFrom:      "admin@blue-mail.local",
		HeaderFrom:    "admin@blue-mail.local",
		Recipients:    []string{"ok@example.test"},
		MIMEBytes:     []byte("From: admin@blue-mail.local\r\nTo: ok@example.test\r\nSubject: fault\r\n\r\nbody\r\n"),
		Now:           a.now().UTC(),
	})
	if err != nil {
		t.Fatalf("enqueue: %v", err)
	}
	return a, id
}

func queueRow(t *testing.T, a *App, id string) (status string, attempts int, lastError string, nextAttempt time.Time) {
	t.Helper()
	var next string
	if err := a.db.QueryRow(`SELECT status,attempt_count,COALESCE(last_error,''),next_attempt_at FROM send_queue WHERE id=?`, id).
		Scan(&status, &attempts, &lastError, &next); err != nil {
		t.Fatalf("load queue row: %v", err)
	}
	if parsed, err := time.Parse(time.RFC3339Nano, next); err == nil {
		nextAttempt = parsed
	}
	return
}

// 4xx 是临时性错误：必须重试、且重试成功后收件人只收到一封。
func TestSendQueueRetriesTemporaryFailureAndDeliversOnce(t *testing.T) {
	smtp := startQueueFakeSMTP(t)
	smtp.setRcptCode("ok@example.test", 451)
	a, id := queueFixture(t, smtp)
	ctx := context.Background()

	if err := a.processDueSendQueue(ctx); err != nil {
		t.Fatalf("first pass: %v", err)
	}
	status, attempts, lastError, next := queueRow(t, a, id)
	if status != sendQueueStatusFailed {
		t.Fatalf("status=%q want failed after 451", status)
	}
	if attempts != 1 {
		t.Fatalf("attempt_count=%d want 1", attempts)
	}
	if !strings.Contains(lastError, "451") {
		t.Fatalf("last_error=%q, want the 451 reply", lastError)
	}
	if !next.After(a.now().UTC()) {
		t.Fatalf("next_attempt_at=%v, want a future retry", next)
	}
	if _, accepted := smtp.snapshot(); accepted != 0 {
		t.Fatalf("server accepted %d messages after 451, want 0", accepted)
	}

	// 对方恢复：把重试时间提前，下一轮应当投递成功，且只有一封。
	smtp.setRcptCode("ok@example.test", 250)
	if _, err := a.db.Exec(`UPDATE send_queue SET next_attempt_at=? WHERE id=?`, a.now().UTC().Add(-time.Minute).Format(time.RFC3339Nano), id); err != nil {
		t.Fatalf("rewind retry: %v", err)
	}
	if err := a.processDueSendQueue(ctx); err != nil {
		t.Fatalf("second pass: %v", err)
	}
	status, attempts, _, _ = queueRow(t, a, id)
	if status != sendQueueStatusDelivered {
		t.Fatalf("status=%q want delivered", status)
	}
	if attempts != 2 {
		t.Fatalf("attempt_count=%d want 2", attempts)
	}
	if _, accepted := smtp.snapshot(); accepted != 1 {
		t.Fatalf("server accepted %d messages, want exactly 1（重试不能变成重复投递）", accepted)
	}
}

// 一个收件人被 550：其余收件人照常投递，被拒的地址要留回执。
func TestSendQueueRecordsPermanentRejectionPerRecipient(t *testing.T) {
	smtp := startQueueFakeSMTP(t)
	smtp.setRcptCode("bad@example.test", 550)
	a := newTestApp(t)
	stopTestWorkers(a)
	host, port := smtp.addr()
	a.updateConfig(func(cfg *Config) {
		cfg.SMTPHost = host
		cfg.SMTPPort = port
		cfg.SMTPUsername = ""
		cfg.SMTPRequireTLS = false
	})
	ctx := context.Background()
	mailboxID := adminMailboxIDForTest(t, a)
	var userID string
	if err := a.db.QueryRow(`SELECT user_id FROM mailboxes WHERE id=?`, mailboxID).Scan(&userID); err != nil {
		t.Fatal(err)
	}
	id, err := a.enqueueSend(ctx, sendQueueInput{
		UserID: userID, MailboxID: mailboxID, MessageID: "<partial@example.test>", Source: "webmail",
		MailFrom: "admin@blue-mail.local", HeaderFrom: "admin@blue-mail.local",
		Recipients: []string{"ok@example.test", "bad@example.test"},
		MIMEBytes:  []byte("From: admin@blue-mail.local\r\nTo: ok@example.test\r\nSubject: p\r\n\r\nb\r\n"),
		Now:        a.now().UTC(),
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := a.processDueSendQueue(ctx); err != nil {
		t.Fatalf("pass: %v", err)
	}
	status, _, _, _ := queueRow(t, a, id)
	if status != sendQueueStatusDelivered {
		t.Fatalf("status=%q want delivered（还有人被接受就不该整封失败）", status)
	}
	attempts, accepted := smtp.snapshot()
	if accepted != 1 {
		t.Fatalf("accepted=%d want 1", accepted)
	}
	if len(attempts) != 1 || len(attempts[0].Rcpts) != 2 {
		t.Fatalf("attempts=%+v want one session with two RCPT", attempts)
	}
	var reason string
	if err := a.db.QueryRow(`SELECT COALESCE(reason,'') FROM delivery_events WHERE queue_id=? AND recipient=? AND status='rejected'`, id, "bad@example.test").Scan(&reason); err != nil {
		t.Fatalf("missing rejection event for bad@example.test: %v", err)
	}
	if !strings.Contains(reason, "550") && !strings.Contains(reason, "5.1.1") && !strings.Contains(reason, "rcpt") {
		t.Fatalf("rejection reason %q does not describe the failure", reason)
	}
}

// 写完正文但没读到最终应答：对方很可能已经收下，不能自动重试（会重复投递）。
func TestSendQueueDoesNotRetryUnknownDelivery(t *testing.T) {
	smtp := startQueueFakeSMTP(t)
	smtp.setFinal(0) // 收到 DATA 后直接断开
	a, id := queueFixture(t, smtp)
	ctx := context.Background()

	if err := a.processDueSendQueue(ctx); err != nil {
		t.Fatalf("pass: %v", err)
	}
	status, attempts, lastError, next := queueRow(t, a, id)
	if status != sendQueueStatusFailed {
		t.Fatalf("status=%q want failed", status)
	}
	if attempts != 1 {
		t.Fatalf("attempt_count=%d want 1", attempts)
	}
	if next.Sub(a.now().UTC()) < 24*time.Hour {
		t.Fatalf("next_attempt_at=%v: 结果未知的行不应在短时间内自动重投", next)
	}
	if lastError == "" {
		t.Fatal("last_error empty: 用户看不到为什么没发出去")
	}

	// 再跑两轮也不许重新连接（否则就是重复投递）。
	if err := a.processDueSendQueue(ctx); err != nil {
		t.Fatalf("pass 2: %v", err)
	}
	if err := a.processDueSendQueue(ctx); err != nil {
		t.Fatalf("pass 3: %v", err)
	}
	if attemptsNow, accepted := smtp.snapshot(); len(attemptsNow) != 1 || accepted != 0 {
		t.Fatalf("attempts=%d accepted=%d, want 1 attempt and 0 accepted (no retry after unknown delivery)", len(attemptsNow), accepted)
	}
}

// 进程在「SMTP 已接受、DB 还没标记 delivered」之间被杀：投递标记让恢复流程收尾，
// 不能再发一次。
func TestSendQueueMarkedDeliveredAfterCrashIsNotResent(t *testing.T) {
	smtp := startQueueFakeSMTP(t)
	a, id := queueFixture(t, smtp)
	ctx := context.Background()

	item, err := a.claimSendQueueItem(ctx, id)
	if err != nil {
		t.Fatalf("claim: %v", err)
	}
	if err := a.writeSendQueueDeliveredMarker(item.ID); err != nil {
		t.Fatalf("write marker: %v", err)
	}
	// 租约过期 = 这个 worker 已经不在了
	if _, err := a.db.Exec(`UPDATE send_queue SET lease_until=? WHERE id=?`, a.now().UTC().Add(-time.Minute).Format(time.RFC3339Nano), id); err != nil {
		t.Fatalf("expire lease: %v", err)
	}

	if err := a.processDueSendQueue(ctx); err != nil {
		t.Fatalf("recovery pass: %v", err)
	}
	status, _, _, _ := queueRow(t, a, id)
	if status != sendQueueStatusDelivered {
		t.Fatalf("status=%q want delivered via marker", status)
	}
	if attempts, accepted := smtp.snapshot(); len(attempts) != 0 || accepted != 0 {
		t.Fatalf("恢复流程发出了 %d 次连接（accepted=%d），投递标记没起作用", len(attempts), accepted)
	}
}

// 旧 worker 丢失租约后写入的 marker 不能结束接管后的新 attempt。
// marker 必须绑定写入它的 lease token，否则恢复会把旧结果误当成新投递的结果。
func TestSendQueueStaleMarkerDoesNotCompleteNewLease(t *testing.T) {
	smtp := startQueueFakeSMTP(t)
	a, id := queueFixture(t, smtp)
	ctx := context.Background()

	old, err := a.claimSendQueueItem(ctx, id)
	if err != nil {
		t.Fatalf("claim old attempt: %v", err)
	}
	// 先让无标记的旧尝试过期并重新排队，再模拟旧 worker 迟到的结果。
	// 仅过期还没有换过投递尝试时，原 token 的标记仍然有效。
	if _, err := a.db.Exec("UPDATE send_queue SET lease_until='' WHERE id=?", id); err != nil {
		t.Fatal(err)
	}
	if err := a.recoverStaleSendQueueItems(ctx); err != nil {
		t.Fatal(err)
	}
	if status, attempts, _, _ := queueRow(t, a, id); status != "queued" || attempts != 0 {
		t.Fatalf("before late marker: %s attempts=%d", status, attempts)
	}
	if err := a.writeSendQueueMarker(old.ID, sendQueueMarkerPayload{LeaseToken: old.LeaseToken}); err != nil {
		t.Fatalf("write old marker: %v", err)
	}
	if err := a.processDueSendQueue(ctx); err != nil {
		t.Fatalf("recovery and retry: %v", err)
	}
	status, attempts, _, _ := queueRow(t, a, id)
	if status != sendQueueStatusDelivered {
		t.Fatalf("status=%q want delivered after retry", status)
	}
	if attempts != 1 {
		t.Fatalf("attempt_count=%d want 1", attempts)
	}
	if sessions, accepted := smtp.snapshot(); len(sessions) != 1 || accepted != 1 {
		t.Fatalf("SMTP sessions=%d accepted=%d, want one new delivery", len(sessions), accepted)
	}
}

// 收件人全被 5xx：整封失败且不再重试（重试也不会有不同结果）。
func TestSendQueueAllRecipientsRejectedIsPermanent(t *testing.T) {
	smtp := startQueueFakeSMTP(t)
	smtp.setRcptCode("ok@example.test", 550)
	a, id := queueFixture(t, smtp)
	ctx := context.Background()

	if err := a.processDueSendQueue(ctx); err != nil {
		t.Fatalf("pass: %v", err)
	}
	status, attempts, _, next := queueRow(t, a, id)
	if status != sendQueueStatusFailed || attempts != 1 {
		t.Fatalf("status=%q attempts=%d, want failed/1", status, attempts)
	}
	if next.Sub(a.now().UTC()) < 24*time.Hour {
		t.Fatalf("next_attempt_at=%v: 全 5xx 不该退避重试", next)
	}
}

func TestSendQueuePartialAcceptanceSurvivesFailedReschedule(t *testing.T) {
	for _, tc := range []struct{ name, trigger string }{
		{"queue update", "BEFORE UPDATE OF recipients_json ON send_queue"},
		{"rejection event", "BEFORE INSERT ON delivery_events"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			smtp := startQueueFakeSMTP(t)
			smtp.setRcptCode("later@example.test", 451)
			smtp.setRcptCode("bad@example.test", 550)
			a, id := queueFixture(t, smtp)

			if _, err := a.db.Exec(`UPDATE send_queue SET recipients_json='["ok@example.test","bad@example.test","later@example.test"]' WHERE id=?`, id); err != nil {
				t.Fatal(err)
			}
			if _, err := a.db.Exec(`CREATE TRIGGER fail_receipt ` + tc.trigger + ` BEGIN SELECT RAISE(ABORT, 'write failed'); END`); err != nil {
				t.Fatal(err)
			}
			if err := a.processDueSendQueue(t.Context()); err != nil {
				t.Fatal(err)
			}
			if _, accepted := smtp.snapshot(); accepted != 1 {
				t.Fatalf("accepted=%d, want 1", accepted)
			}
			if _, err := a.db.Exec(`DROP TRIGGER fail_receipt`); err != nil {
				t.Fatal(err)
			}
			if _, err := a.db.Exec(`UPDATE send_queue SET lease_until=? WHERE id=?`, queueTimestamp(a.now().UTC().Add(-time.Minute)), id); err != nil {
				t.Fatal(err)
			}
			if err := a.processDueSendQueue(t.Context()); err != nil {
				t.Fatal(err)
			}
			if attempts, accepted := smtp.snapshot(); len(attempts) != 1 || accepted != 1 {
				t.Fatalf("recovery repeated delivery: %+v", attempts)
			}
			checkPartialQueueRetry(t, a, id, smtp)
		})
	}
}

func checkPartialQueueRetry(t *testing.T, a *App, id string, smtp *queueFakeSMTP) {
	t.Helper()
	status, attempts, reason, next := queueRow(t, a, id)
	if status != sendQueueStatusFailed || attempts != 1 || !strings.Contains(reason, "451") || sendQueueRetryState(status, attempts, 5, next, a.now()) != "scheduled" {
		t.Fatalf("status=%s attempts=%d reason=%s next=%s", status, attempts, reason, next)
	}
	var count int
	if err := a.db.QueryRow(`SELECT COUNT(*) FROM delivery_events WHERE queue_id=? AND recipient='bad@example.test' AND status='rejected' AND reason LIKE '550%'`, id).Scan(&count); err != nil || count != 1 {
		t.Fatalf("rejections=%d, err=%v", count, err)
	}
	smtp.setRcptCode("later@example.test", 250)
	if _, err := a.db.Exec(`UPDATE send_queue SET next_attempt_at=? WHERE id=?`, queueTimestamp(a.now().UTC().Add(-time.Minute)), id); err != nil {
		t.Fatal(err)
	}
	if err := a.processDueSendQueue(t.Context()); err != nil {
		t.Fatal(err)
	}
	sessions, accepted := smtp.snapshot()
	if accepted != 2 || len(sessions) != 2 || strings.Join(sessions[1].Rcpts, ",") != "later@example.test" {
		t.Fatalf("retry must target only the deferred recipient, got %+v", sessions)
	}
	if state, _, _, _ := queueRow(t, a, id); state != sendQueueStatusDelivered {
		t.Fatalf("status=%s after retry", state)
	}
}

func TestSendQueueUnknownReplySurvivesFailedWriteback(t *testing.T) {
	smtp := startQueueFakeSMTP(t)
	smtp.setFinal(0)
	a, id := queueFixture(t, smtp)
	if _, err := a.db.Exec("CREATE TRIGGER block_unknown BEFORE UPDATE ON send_queue WHEN NEW.status='failed' BEGIN SELECT RAISE(ABORT,'offline'); END"); err != nil {
		t.Fatal(err)
	}
	a.processSendQueueItem(t.Context(), id)
	if status, _, _, _ := queueRow(t, a, id); status != "sending" {
		t.Fatalf("expected interrupted writeback, got %s", status)
	}
	if _, err := a.db.Exec("DROP TRIGGER block_unknown"); err != nil {
		t.Fatal(err)
	}
	if _, err := a.db.Exec("UPDATE send_queue SET lease_until='' WHERE id=?", id); err != nil {
		t.Fatal(err)
	}
	smtp.setFinal(250)
	if err := a.processDueSendQueue(t.Context()); err != nil {
		t.Fatal(err)
	}
	if attempts, accepted := smtp.snapshot(); len(attempts) != 1 || accepted != 0 {
		t.Fatalf("ambiguous DATA was replayed: attempts=%+v accepted=%d", attempts, accepted)
	}
	status, count, reason, next := queueRow(t, a, id)
	if status != "failed" || count != 1 || !sendQueueFailureOutcomeUnknown(reason) || !next.After(a.now().Add(sendQueueTerminalAttemptHorizon)) {
		t.Fatalf("status=%s count=%d reason=%q next=%v", status, count, reason, next)
	}
	var payload string
	if err := a.db.QueryRow("SELECT mime_base64 FROM send_queue WHERE id=?", id).Scan(&payload); err != nil || payload != "" {
		t.Fatalf("payload length=%d err=%v", len(payload), err)
	}
	if ok, err := a.hasSendQueueDeliveredMarker(id); err != nil || ok {
		t.Fatalf("stale marker=%v err=%v", ok, err)
	}
}

func TestSendQueueTransientFailureExcludesPermanentRecipients(t *testing.T) {
	for _, stage := range []string{"rcpt", "data"} {
		t.Run(stage, func(t *testing.T) {
			smtp := startQueueFakeSMTP(t)
			a, id := queueFixture(t, smtp)
			const bad = "bad@example.test"
			const later = "later@example.test"
			const other = "other@example.test"
			rcpts := []string{bad, later, other}
			if _, err := a.db.Exec("UPDATE send_queue SET recipients_json=? WHERE id=?", jsonEncode(rcpts), id); err != nil {
				t.Fatal(err)
			}
			smtp.setRcptCode(bad, 550)
			if stage == "rcpt" {
				smtp.setRcptCode(later, 451)
			} else {
				smtp.setFinal(451)
				smtp.setRcptCode(other, 450)
			}
			a.processSendQueueItem(t.Context(), id)
			status, count, _, next := queueRow(t, a, id)
			if status != "failed" || count != 1 || next.After(a.now().Add(time.Hour)) {
				t.Fatalf("status=%s attempts=%d next=%v", status, count, next)
			}
			var n int
			if err := a.db.QueryRow("SELECT COUNT(*) FROM delivery_events WHERE queue_id=? AND status='rejected' AND recipient=?", id, bad).Scan(&n); err != nil || n != 1 {
				t.Fatalf("permanent receipts=%d err=%v", n, err)
			}
			smtp.setRcptCode(bad, 250)
			smtp.setRcptCode(later, 250)
			smtp.setRcptCode(other, 250)
			smtp.setFinal(250)
			a.setNow(func() time.Time { return next.Add(time.Second) })
			a.processSendQueueItem(t.Context(), id)
			attempts, _ := smtp.snapshot()
			if len(attempts) != 2 || strings.Join(attempts[1].Rcpts, ",") != later+","+other || attempts[1].Final != 250 {
				t.Fatalf("SMTP attempts=%+v", attempts)
			}
		})
	}
}

func TestSendQueueRecoveryRestoresRejectedReceipts(t *testing.T) {
	smtp := startQueueFakeSMTP(t)
	a, id := queueFixture(t, smtp)
	const bad = "rejected@example.test"
	smtp.setRcptCode(bad, 550)
	if _, err := a.db.Exec("UPDATE send_queue SET recipients_json=? WHERE id=?", jsonEncode([]string{"ok@example.test", bad}), id); err != nil {
		t.Fatal(err)
	}
	if _, err := a.db.Exec("CREATE TRIGGER block_rejection BEFORE INSERT ON delivery_events BEGIN SELECT RAISE(ABORT,'offline'); END"); err != nil {
		t.Fatal(err)
	}
	a.processSendQueueItem(t.Context(), id)
	recoverQueue := func() {
		t.Helper()
		if _, err := a.db.Exec("UPDATE send_queue SET lease_until='' WHERE id=?", id); err != nil {
			t.Fatal(err)
		}
		if err := a.processDueSendQueue(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	recoverQueue()
	if status, _, _, _ := queueRow(t, a, id); status != "sending" {
		t.Errorf("published incomplete outcome: %s", status)
	}
	if _, err := a.db.Exec("DROP TRIGGER block_rejection"); err != nil {
		t.Fatal(err)
	}
	recoverQueue()
	if status, _, _, _ := queueRow(t, a, id); status != "delivered" {
		t.Errorf("recovered status=%s", status)
	}
	var n int
	if err := a.db.QueryRow("SELECT COUNT(*) FROM delivery_events WHERE queue_id=? AND recipient=? AND status='rejected'", id, bad).Scan(&n); err != nil || n != 1 {
		t.Errorf("rejected events=%d err=%v", n, err)
	}
	if attempts, accepted := smtp.snapshot(); len(attempts) != 1 || accepted != 1 {
		t.Errorf("SMTP attempts=%v accepted=%d", attempts, accepted)
	}
	if ok, err := a.hasSendQueueDeliveredMarker(id); err != nil || ok {
		t.Errorf("marker remains=%v err=%v", ok, err)
	}
}
func TestSendQueueReceiptAndMarkerFailureDoesNotReportDelivered(t *testing.T) {
	smtp := startQueueFakeSMTP(t)
	smtp.setRcptCode("rejected@example.test", 550)
	a, id := queueFixture(t, smtp)
	if _, err := a.db.Exec("UPDATE send_queue SET recipients_json=? WHERE id=?", jsonEncode([]string{"ok@example.test", "rejected@example.test"}), id); err != nil {
		t.Fatal(err)
	}
	if _, err := a.db.Exec("CREATE TRIGGER block_rejection BEFORE INSERT ON delivery_events BEGIN SELECT RAISE(ABORT,'offline'); END"); err != nil {
		t.Fatal(err)
	}
	markerDir := filepath.Join(a.config().DataDir, sendQueueDeliveredMarkerDir)
	smtp.mu.Lock()
	smtp.beforeReply = func() {
		if err := os.RemoveAll(markerDir); err != nil {
			t.Errorf("remove marker directory: %v", err)
		}
		if err := os.WriteFile(markerDir, []byte("block"), 0o600); err != nil {
			t.Errorf("block marker directory: %v", err)
		}
	}
	smtp.mu.Unlock()
	a.processSendQueueItem(t.Context(), id)
	status, attempts, reason, next := queueRow(t, a, id)
	if status != sendQueueStatusFailed || attempts != 1 || !sendQueueFailureOutcomeUnknown(reason) || !next.After(a.now().Add(sendQueueTerminalAttemptHorizon)) {
		t.Fatalf("status=%s attempts=%d reason=%q next=%v", status, attempts, reason, next)
	}
	var payload string
	if err := a.db.QueryRow("SELECT mime_base64 FROM send_queue WHERE id=?", id).Scan(&payload); err != nil || payload != "" {
		t.Fatalf("payload length=%d err=%v", len(payload), err)
	}
}

func TestSendQueueShutdownWaitsForInFlightSMTP(t *testing.T) {
	smtp := startQueueFakeSMTP(t)
	a, id := queueFixture(t, smtp)
	received, reply := make(chan struct{}), make(chan struct{})
	release := sync.OnceFunc(func() { close(reply) })
	defer release()
	smtp.mu.Lock()
	smtp.beforeReply = func() { close(received); <-reply }
	smtp.mu.Unlock()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- a.processDueSendQueue(ctx) }()
	select {
	case <-received:
	case <-time.After(3 * time.Second):
		t.Fatal("SMTP did not receive DATA")
	}
	cancel()
	select {
	case err := <-done:
		release()
		t.Fatalf("worker exited before final SMTP reply: %v", err)
	case <-time.After(100 * time.Millisecond):
	}
	release()
	select {
	case err := <-done:
		if err != context.Canceled {
			t.Errorf("worker exit=%v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("worker stuck after final SMTP reply")
	}
	if status, _, _, _ := queueRow(t, a, id); status != "delivered" {
		t.Fatalf("shutdown status=%s", status)
	}
}

func TestSendQueueRecoversAcceptedDataWhileQuitStalls(t *testing.T) {
	smtp := startQueueFakeSMTP(t)
	a, id := queueFixture(t, smtp)
	// Simulate a failed database write followed by shutdown before the relay
	// answers QUIT. Recovery must be possible from the DATA result alone.
	if _, err := a.db.Exec("CREATE TRIGGER block_delivered BEFORE UPDATE ON send_queue WHEN NEW.status='delivered' BEGIN SELECT RAISE(ABORT,'offline'); END"); err != nil {
		t.Fatal(err)
	}
	quit, reply := make(chan struct{}), make(chan struct{})
	smtp.mu.Lock()
	smtp.beforeQuitReply = func() { close(quit); <-reply }
	smtp.mu.Unlock()
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		defer close(done)
		a.processSendQueueItem(ctx, id)
	}()
	defer func() {
		cancel()
		close(reply)
		<-done
	}()
	select {
	case <-quit:
	case <-time.After(3 * time.Second):
		t.Fatal("relay did not receive QUIT")
	}
	cancel()
	if _, err := a.db.Exec("DROP TRIGGER block_delivered"); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if _, err := a.db.Exec("UPDATE send_queue SET lease_until='' WHERE id=? AND status='sending'", id); err != nil {
			t.Fatal(err)
		}
		if err := a.processDueSendQueue(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	if status, tries, reason, _ := queueRow(t, a, id); status != sendQueueStatusDelivered || tries != 1 {
		t.Errorf("recovered status=%s attempts=%d reason=%q", status, tries, reason)
	}
	if sessions, accepted := smtp.snapshot(); len(sessions) != 1 || accepted != 1 {
		t.Errorf("sessions=%d accepted=%d", len(sessions), accepted)
	}
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("worker still waiting for QUIT")
	}
}

func TestSendQueueDeliveredMarkerSurvivesRepeatedTakeover(t *testing.T) {
	smtp := startQueueFakeSMTP(t)
	a, id := queueFixture(t, smtp)
	if _, err := a.db.Exec("CREATE TRIGGER block_delivered BEFORE UPDATE ON send_queue WHEN NEW.status='delivered' BEGIN SELECT RAISE(ABORT,'offline'); END"); err != nil {
		t.Fatal(err)
	}
	a.processSendQueueItem(t.Context(), id)
	var previous string
	for i := range 3 {
		var token string
		if err := a.db.QueryRow("SELECT lease_token FROM send_queue WHERE id=? AND status='sending'", id).Scan(&token); err != nil || token == "" || token == previous {
			t.Fatalf("takeover %d token unchanged or missing: %v", i, err)
		}
		if previous != "" {
			if ok, err := a.renewSendQueueLease(sendQueueItem{ID: id, LeaseToken: previous}); err != nil || ok {
				t.Fatalf("lost owner renewed: %t err=%v", ok, err)
			}
		}
		previous = token
		if i == 2 {
			if _, err := a.db.Exec("DROP TRIGGER block_delivered"); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := a.db.Exec("UPDATE send_queue SET lease_until='' WHERE id=?", id); err != nil {
			t.Fatal(err)
		}
		if err := a.processDueSendQueue(t.Context()); err != nil {
			t.Fatal(err)
		}
		if sessions, accepted := smtp.snapshot(); len(sessions) != 1 || accepted != 1 {
			t.Fatalf("takeover %d: SMTP sessions=%d accepted=%d", i, len(sessions), accepted)
		}
	}
	if status, attempts, _, _ := queueRow(t, a, id); status != "delivered" || attempts != 1 {
		t.Fatalf("status=%s attempts=%d", status, attempts)
	}
}

// The relay has received the full DATA body before the original lease expires.
func TestSendQueueTakeoverDoesNotResendUnconfirmedDATA(t *testing.T) {
	for _, tc := range []struct {
		name             string
		code             int
		waitPastRecovery bool
	}{
		{name: "late acceptance", code: 250},
		{name: "late rejection", code: 451},
		{name: "no result at second takeover", code: 250, waitPastRecovery: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			smtp := startQueueFakeSMTP(t)
			a, id := queueFixture(t, smtp)
			ctx := t.Context()
			waiting, reply, done := make(chan struct{}), make(chan struct{}), make(chan struct{})
			release := sync.OnceFunc(func() { close(reply) })
			defer release()
			smtp.setFinal(tc.code)
			smtp.mu.Lock()
			smtp.beforeReply = func() { close(waiting); <-reply }
			smtp.mu.Unlock()
			go func() { defer close(done); a.processSendQueueItem(ctx, id) }()
			select {
			case <-waiting:
			case <-time.After(4 * time.Second):
				t.Fatal("first session did not reach DATA")
			}
			smtp.mu.Lock()
			smtp.beforeReply = nil
			smtp.mu.Unlock()

			expire := func() {
				t.Helper()
				if _, err := a.db.Exec("UPDATE send_queue SET lease_until='' WHERE id=?", id); err != nil {
					t.Fatal(err)
				}
				if err := a.processDueSendQueue(ctx); err != nil {
					t.Fatal(err)
				}
			}
			expire()
			if status, tries, _, _ := queueRow(t, a, id); status != "sending" || tries != 1 {
				t.Fatalf("during first recovery: status=%s attempts=%d", status, tries)
			}
			if tc.waitPastRecovery {
				expire()
				status, tries, reason, _ := queueRow(t, a, id)
				if status != "failed" || tries != 1 || !sendQueueFailureOutcomeUnknown(reason) {
					t.Fatalf("without result: status=%s attempts=%d reason=%q", status, tries, reason)
				}
			}
			release()
			select {
			case <-done:
			case <-time.After(4 * time.Second):
				t.Fatal("late reply did not finish")
			}

			if !tc.waitPastRecovery {
				expire()
			}
			status, tries, reason, next := queueRow(t, a, id)
			sessions, accepted := smtp.snapshot()
			if tries != 1 || len(sessions) != 1 {
				t.Fatalf("status=%s attempts=%d SMTP sessions=%d accepted=%d", status, tries, len(sessions), accepted)
			}
			switch {
			case tc.waitPastRecovery:
				if status != "failed" || !sendQueueFailureOutcomeUnknown(reason) || accepted != 1 {
					t.Fatalf("late reply after terminal recovery: status=%s reason=%q accepted=%d", status, reason, accepted)
				}
				var payload string
				if err := a.db.QueryRow("SELECT mime_base64 FROM send_queue WHERE id=?", id).Scan(&payload); err != nil || payload != "" {
					t.Fatalf("unknown delivery still has payload=%t err=%v", payload != "", err)
				}
				user, _ := defaultAdminUserAndMailbox(t, a)
				router := chi.NewRouter()
				router.Post("/send/{id}/retry", a.handleOpenAPIRetrySend)
				w := httptest.NewRecorder()
				router.ServeHTTP(w, adminMutationRequest(user, "/send/"+id+"/retry", ""))
				if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), unknownDeliveryReason) {
					t.Fatalf("manual retry: status=%d body=%s", w.Code, w.Body.String())
				}
				a.processSendQueueItem(ctx, id)
				if sessions, _ := smtp.snapshot(); len(sessions) != 1 {
					t.Fatalf("retried unknown delivery: sessions=%d", len(sessions))
				}
			case tc.code == 451:
				if status != "failed" || !strings.HasPrefix(reason, "451") || accepted != 0 ||
					sendQueueRetryState(status, tries, 5, next, a.now()) != "scheduled" {
					t.Fatalf("late rejection: status=%s reason=%q accepted=%d next=%v", status, reason, accepted, next)
				}
			default:
				if status != "delivered" || accepted != 1 {
					t.Fatalf("late acceptance: status=%s accepted=%d", status, accepted)
				}
			}
			files, err := os.ReadDir(filepath.Join(a.config().DataDir, sendQueueDeliveredMarkerDir))
			if err != nil || len(files) != 0 {
				t.Fatalf("marker cleanup: files=%d err=%v", len(files), err)
			}
		})
	}
}

func TestSendQueueDoesNotWriteDATAWithoutCurrentClaim(t *testing.T) {
	for _, mode := range []string{"claim taken over", "write fails"} {
		t.Run(mode, func(t *testing.T) {
			smtp := startQueueFakeSMTP(t)
			a, id := queueFixture(t, smtp)
			ctx := t.Context()
			if _, err := a.db.Exec("UPDATE send_queue SET max_attempts=1 WHERE id=?", id); err != nil {
				t.Fatal(err)
			}
			switch mode {
			case "claim taken over":
				waiting, resume, done := make(chan struct{}), make(chan struct{}), make(chan struct{})
				release := sync.OnceFunc(func() { close(resume) })
				defer release()
				smtp.mu.Lock()
				smtp.beforeDataReply = func() { close(waiting); <-resume }
				smtp.mu.Unlock()
				go func() { defer close(done); a.processSendQueueItem(ctx, id) }()
				select {
				case <-waiting:
				case <-time.After(4 * time.Second):
					t.Fatal("first session did not issue DATA")
				}
				smtp.mu.Lock()
				smtp.beforeDataReply = nil
				smtp.mu.Unlock()
				if _, err := a.db.Exec("UPDATE send_queue SET lease_until='' WHERE id=?", id); err != nil {
					t.Fatal(err)
				}
				if err := a.recoverStaleSendQueueItems(ctx); err != nil {
					t.Fatal(err)
				}
				release()
				select {
				case <-done:
				case <-time.After(4 * time.Second):
					t.Fatal("expired claim did not close")
				}
			case "write fails":
				if _, err := a.db.Exec(`CREATE TRIGGER deny_data_phase BEFORE UPDATE OF lease_token ON send_queue
					WHEN NEW.lease_token LIKE 'smtp_data_%' BEGIN SELECT RAISE(ABORT, 'offline'); END`); err != nil {
					t.Fatal(err)
				}
				a.processSendQueueItem(ctx, id)
				if _, err := a.db.Exec("DROP TRIGGER deny_data_phase"); err != nil {
					t.Fatal(err)
				}
			}
			status, tries, reason, _ := queueRow(t, a, id)
			if status != "queued" || tries != 0 || reason != "" {
				t.Fatalf("unsent claim: status=%s attempts=%d reason=%q", status, tries, reason)
			}
			a.processSendQueueItem(ctx, id)
			status, tries, _, _ = queueRow(t, a, id)
			_ = smtp.listener.Close()
			smtp.wg.Wait()
			sessions, accepted := smtp.snapshot()
			if status != "delivered" || tries != 1 || accepted != 1 || len(sessions) != 2 || sessions[0].Final != 0 {
				t.Fatalf("status=%s attempts=%d SMTP=%+v accepted=%d", status, tries, sessions, accepted)
			}
		})
	}
}

func TestSendQueuePermanentDataFailureKeepsDeferredRecipients(t *testing.T) {
	smtp := startQueueFakeSMTP(t)
	smtp.setRcptCode("bad@example.test", 550)
	smtp.setRcptCode("later@example.test", 451)
	smtp.setFinal(554)
	a, id := queueFixture(t, smtp)
	if _, err := a.db.Exec(`UPDATE send_queue SET recipients_json='["ok@example.test","bad@example.test","later@example.test"]' WHERE id=?`, id); err != nil {
		t.Fatal(err)
	}
	a.processSendQueueItem(t.Context(), id)
	status, attempts, reason, next := queueRow(t, a, id)
	if sendQueueRetryState(status, attempts, 5, next, a.now()) != "scheduled" || !strings.Contains(reason, "451") {
		t.Fatalf("deferred RCPT lost: status=%s reason=%s next=%v", status, reason, next)
	}
	for addr, code := range map[string]string{"ok@example.test": "554", "bad@example.test": "550"} {
		var reason string
		if err := a.db.QueryRow("SELECT reason FROM delivery_events WHERE queue_id=? AND recipient=? AND status='rejected'", id, addr).Scan(&reason); err != nil || !strings.HasPrefix(reason, code) {
			t.Errorf("%s: rejection=%q err=%v", addr, reason, err)
		}
	}
	smtp.setRcptCode("later@example.test", 250)
	smtp.setFinal(250)
	if _, err := a.db.Exec("UPDATE send_queue SET next_attempt_at='' WHERE id=?", id); err != nil {
		t.Fatal(err)
	}
	a.processSendQueueItem(t.Context(), id)
	sessions, accepted := smtp.snapshot()
	if len(sessions) != 2 || accepted != 1 || strings.Join(sessions[1].Rcpts, ",") != "later@example.test" {
		t.Fatalf("attempts=%+v accepted=%d", sessions, accepted)
	}
}

func TestSendQueueRecoversExplicitFailureWithoutReplayingRejectedRecipients(t *testing.T) {
	for _, tc := range []struct {
		name, trigger string
		final         int
		reject        bool
	}{
		{"temporary-receipt", "BEFORE INSERT ON delivery_events", 451, true},
		{"temporary-state", "BEFORE UPDATE OF recipients_json ON send_queue", 451, true},
		{"permanent-state", "BEFORE UPDATE OF recipients_json ON send_queue", 554, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			smtp := startQueueFakeSMTP(t)
			a, id := queueFixture(t, smtp)
			const bad = "bad@example.test"
			if tc.reject {
				smtp.setRcptCode(bad, 550)
				if _, err := a.db.Exec("UPDATE send_queue SET recipients_json=? WHERE id=?", jsonEncode([]string{bad, "ok@example.test"}), id); err != nil {
					t.Fatal(err)
				}
			}
			smtp.setFinal(tc.final)
			if _, err := a.db.Exec("CREATE TRIGGER offline " + tc.trigger + " BEGIN SELECT RAISE(ABORT,'offline'); END"); err != nil {
				t.Fatal(err)
			}
			a.processSendQueueItem(t.Context(), id)
			if _, err := a.db.Exec("DROP TRIGGER offline"); err != nil {
				t.Fatal(err)
			}
			if _, err := a.db.Exec("UPDATE send_queue SET lease_until='' WHERE id=?", id); err != nil {
				t.Fatal(err)
			}
			smtp.setFinal(250)
			smtp.setRcptCode(bad, 250)
			if err := a.processDueSendQueue(t.Context()); err != nil {
				t.Fatal(err)
			}
			status, tries, reason, next := queueRow(t, a, id)
			if status != "failed" || tries != 1 || !strings.HasPrefix(reason, fmt.Sprint(tc.final)) {
				t.Fatalf("status=%s attempts=%d reason=%q", status, tries, reason)
			}
			sessions, accepted := smtp.snapshot()
			if len(sessions) != 1 || accepted != 0 {
				t.Fatalf("recovery sent SMTP: %+v", sessions)
			}
			if tc.reject {
				var count int
				if err := a.db.QueryRow("SELECT COUNT(*) FROM delivery_events WHERE queue_id=? AND recipient=? AND status='rejected'", id, bad).Scan(&count); err != nil || count != 1 {
					t.Fatalf("rejections=%d err=%v", count, err)
				}
				if !next.After(a.now()) || next.After(a.now().Add(time.Hour)) {
					t.Fatalf("retry time=%v", next)
				}
				a.setNow(func() time.Time { return next.Add(time.Second) })
				if err := a.processDueSendQueue(t.Context()); err != nil {
					t.Fatal(err)
				}
				sessions, accepted = smtp.snapshot()
				if len(sessions) != 2 || accepted != 1 || strings.Join(sessions[1].Rcpts, ",") != "ok@example.test" {
					t.Fatalf("retry sent to rejected recipient: %+v", sessions)
				}
			} else if !next.After(a.now().Add(sendQueueTerminalAttemptHorizon)) {
				t.Fatalf("permanent failure scheduled at %v", next)
			}
			files, err := os.ReadDir(filepath.Join(a.config().DataDir, sendQueueDeliveredMarkerDir))
			if err != nil || len(files) != 0 {
				t.Fatalf("markers=%d err=%v", len(files), err)
			}
		})
	}
}

func TestSendQueueShutdownBeforeSMTPRefundsFinalAttempt(t *testing.T) {
	smtp := startQueueFakeSMTP(t)
	a, id := queueFixture(t, smtp)
	if _, err := a.db.Exec("UPDATE send_queue SET max_attempts=1 WHERE id=?", id); err != nil {
		t.Fatal(err)
	}
	// 领取后，在 SMTP 连接前最后一次核对租约时停机。
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	now := a.now().UTC()
	calls := 0
	a.setNow(func() time.Time {
		calls++
		if calls == 2 {
			cancel()
		}
		return now
	})
	a.processSendQueueItem(ctx, id)
	status, attempts, reason, _ := queueRow(t, a, id)
	if ctx.Err() == nil || status != "queued" || attempts != 0 || reason != "" {
		t.Fatalf("cancel=%v status=%s attempts=%d reason=%q", ctx.Err(), status, attempts, reason)
	}
	a.processSendQueueItem(t.Context(), id)
	status, attempts, _, _ = queueRow(t, a, id)
	if _, n := smtp.snapshot(); n != 1 || attempts != 1 || status != "delivered" {
		t.Fatalf("accepted=%d attempts=%d status=%s", n, attempts, status)
	}
}

func TestSendQueueExpiryBeforeSMTPRefundsFinalAttempt(t *testing.T) {
	smtp := startQueueFakeSMTP(t)
	a, id := queueFixture(t, smtp)
	ctx := t.Context()
	if _, err := a.db.Exec("UPDATE send_queue SET max_attempts=1 WHERE id=?", id); err != nil {
		t.Fatal(err)
	}
	// 模拟领取后进程长时间暂停，恢复执行时租约已到期，还没有发起 SMTP 对话。
	if _, err := a.db.Exec(`CREATE TRIGGER expire_claim AFTER UPDATE OF status ON send_queue
 WHEN NEW.status='sending' BEGIN UPDATE send_queue SET lease_until=NEW.updated_at WHERE id=NEW.id; END`); err != nil {
		t.Fatal(err)
	}
	a.processSendQueueItem(ctx, id)
	if _, err := a.db.Exec("DROP TRIGGER expire_claim"); err != nil {
		t.Fatal(err)
	}
	if err := a.recoverStaleSendQueueItems(ctx); err != nil {
		t.Fatal(err)
	}
	status, attempts, reason, _ := queueRow(t, a, id)
	if calls, _ := smtp.snapshot(); len(calls) != 0 || status != "queued" || attempts != 0 || reason != "" {
		t.Fatalf("SMTP=%v status=%s attempts=%d error=%q", calls, status, attempts, reason)
	}
	a.processSendQueueItem(ctx, id)
	status, attempts, _, _ = queueRow(t, a, id)
	if calls, n := smtp.snapshot(); len(calls) != 1 || n != 1 || status != "delivered" || attempts != 1 {
		t.Fatalf("SMTP=%v accepted=%d status=%s attempts=%d", calls, n, status, attempts)
	}
}

func TestSendQueueUnsentRefundCannotReleaseNewOwner(t *testing.T) {
	smtp := startQueueFakeSMTP(t)
	a, id := queueFixture(t, smtp)
	ctx := t.Context()
	first, err := a.claimSendQueueItem(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a.db.Exec("UPDATE send_queue SET lease_until=updated_at WHERE id=?", id); err != nil {
		t.Fatal(err)
	}
	if err := a.recoverStaleSendQueueItems(ctx); err != nil {
		t.Fatal(err)
	}
	current, err := a.claimSendQueueItem(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	a.releaseUnsentClaim(ctx, id, first.LeaseToken)
	status, attempts, _, _ := queueRow(t, a, id)
	if !a.sendQueueLeaseHeld(ctx, current) || status != "sending" || attempts != 1 {
		t.Fatalf("status=%s attempts=%d", status, attempts)
	}
}

func TestSendQueueClaimReadFailurePreservesFinalAttempt(t *testing.T) {
	smtp := startQueueFakeSMTP(t)
	a, id := queueFixture(t, smtp)
	ctx := t.Context()
	if _, err := a.db.Exec("UPDATE send_queue SET status='failed',last_error='451 retry',attempt_count=4,max_attempts=5 WHERE id=?", id); err != nil {
		t.Fatal(err)
	}
	// 领取写入已执行，但读取任务时无法将 max_attempts 扫描为整数。
	if _, err := a.db.Exec(`CREATE TRIGGER break_claim_read AFTER UPDATE OF status ON send_queue
 WHEN NEW.status='sending' BEGIN UPDATE send_queue SET max_attempts='unreadable' WHERE id=NEW.id; END`); err != nil {
		t.Fatal(err)
	}
	if item, err := a.claimSendQueueItem(ctx, id); err == nil || !strings.Contains(err.Error(), "unreadable") || item.ID != "" {
		t.Fatalf("claim id=%q err=%v", item.ID, err)
	}
	if _, err := a.db.Exec("DROP TRIGGER break_claim_read"); err != nil {
		t.Fatal(err)
	}
	status, attempts, reason, _ := queueRow(t, a, id)
	if status != "failed" || attempts != 4 || reason != "451 retry" {
		t.Fatalf("status=%s attempts=%d reason=%q", status, attempts, reason)
	}
	if err := a.processDueSendQueue(ctx); err != nil {
		t.Fatal(err)
	}
	status, attempts, _, _ = queueRow(t, a, id)
	if calls, n := smtp.snapshot(); len(calls) != 1 || n != 1 || status != "delivered" || attempts != 5 {
		t.Fatalf("SMTP=%v accepted=%d status=%s attempts=%d", calls, n, status, attempts)
	}
}
