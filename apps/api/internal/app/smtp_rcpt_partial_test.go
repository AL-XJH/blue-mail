package app

import (
	"bufio"
	"io"
	"net"
	"net/smtp"
	"net/textproto"
	"strings"
	"testing"
	"time"
)

// rcptFakeServer 按顺序回应 RCPT：replies[i] 第 i 个收件人的应答，DATA 一律 250。
// 返回的 done channel 在服务器读到 QUIT 或连接断开后关闭。
func rcptFakeServer(t *testing.T, conn net.Conn, replies []string) {
	t.Helper()
	go func() {
		defer conn.Close()
		rd := textproto.NewReader(bufio.NewReader(conn))
		io.WriteString(conn, "220 test.example.test ESMTP\r\n")
		index := 0
		for {
			line, err := rd.ReadLine()
			if err != nil {
				return
			}
			switch {
			case strings.HasPrefix(line, "EHLO"), strings.HasPrefix(line, "HELO"):
				io.WriteString(conn, "250 test.example.test\r\n")
			case strings.HasPrefix(line, "RCPT TO:"):
				reply := "250 OK\r\n"
				if index < len(replies) {
					reply = replies[index]
				}
				index++
				io.WriteString(conn, reply)
			case line == "DATA":
				io.WriteString(conn, "354 Send data\r\n")
				if _, err := rd.ReadDotBytes(); err != nil {
					return
				}
				io.WriteString(conn, "250 Queued\r\n")
			case line == "QUIT":
				return
			default:
				io.WriteString(conn, "250 OK\r\n")
			}
		}
	}()
}

// R2-146：第一个收件人已经 250、第二个回临时 4xx 时，整封不能判「可重试」——
// 重发会让第一个地址收到两封。信照发，第二个地址留回执。
func TestSMTPTemporaryRejectionAfterAcceptedRecipientKeepsDelivery(t *testing.T) {
	clientConn, serverConn := net.Pipe()
	t.Cleanup(func() { clientConn.Close() })
	rcptFakeServer(t, serverConn, []string{"250 OK\r\n", "451 4.2.0 Temporary local problem\r\n"})

	client, err := smtp.NewClient(&idleConn{Conn: clientConn, d: 5 * time.Second}, "test.example.test")
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()

	result, err := sendSMTPMessage(client, nil, "sender@example.test",
		[]string{"first@example.test", "second@example.test"},
		[]byte("Subject: hello\r\n\r\nbody\r\n"), nil)
	if err != nil {
		t.Fatalf("accepted recipient must not be retried as whole-message failure: %v", err)
	}
	if len(result.Rejected) != 1 {
		t.Fatalf("rejected=%v", result.Rejected)
	}
	if reason := result.Rejected["second@example.test"]; !strings.Contains(reason, "451") {
		t.Fatalf("temporary rejection not recorded: %q", reason)
	}
}

// 对照：一个收件人都还没被接受时的临时 4xx 仍是整封可重试（不能悄悄吞掉）。
func TestSMTPTemporaryRejectionBeforeAcceptedRecipientFailsWholeMessage(t *testing.T) {
	clientConn, serverConn := net.Pipe()
	t.Cleanup(func() { clientConn.Close() })
	rcptFakeServer(t, serverConn, []string{"451 4.2.0 Temporary local problem\r\n", "250 OK\r\n"})

	client, err := smtp.NewClient(&idleConn{Conn: clientConn, d: 5 * time.Second}, "test.example.test")
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()

	if _, err := sendSMTPMessage(client, nil, "sender@example.test",
		[]string{"first@example.test", "second@example.test"},
		[]byte("Subject: hello\r\n\r\nbody\r\n"), nil); err == nil {
		t.Fatal("temporary failure before any accepted recipient must remain retryable")
	} else if permanentSMTPFailure(err) {
		t.Fatalf("451 must stay retryable: %v", err)
	}
}
