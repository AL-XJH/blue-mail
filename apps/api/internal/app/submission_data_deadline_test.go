package app

import (
	"bufio"
	"context"
	"encoding/base64"
	"fmt"
	"net"
	"strings"
	"testing"
	"time"
)

func readSMTPReply(t *testing.T, r *bufio.Reader) string {
	t.Helper()
	var last string
	for {
		line, err := r.ReadString('\n')
		if err != nil {
			t.Fatalf("read SMTP reply: %v (last=%q)", err, last)
		}
		line = strings.TrimRight(line, "\r\n")
		last = line
		if len(line) < 4 || line[3] == ' ' {
			return line
		}
	}
}

// go-smtp only arms ReadTimeout when it reads a command line; the DATA body is
// read byte by byte without refreshing it. Server.ReadTimeout therefore used to
// be the deadline for the whole message, so a 35 MiB upload needed a sustained
// 6.5 Mbit/s and a short stall killed an otherwise valid submission.
func TestSubmissionSlowDataBodyOutlivesServerReadTimeout(t *testing.T) {
	a := newTestApp(t)
	// Local delivery keeps the test independent of the send queue worker.
	a.updateConfig(func(cfg *Config) { cfg.SMTPHost = "" })

	probe, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := probe.Addr().String()
	_ = probe.Close()

	srv := a.newSubmissionServer(addr, nil)
	srv.ReadTimeout = 300 * time.Millisecond
	srv.WriteTimeout = 10 * time.Second
	// The test speaks plain SMTP; AUTH over a non-TLS connection is normally refused.
	srv.AllowInsecureAuth = true
	go func() { _ = srv.ListenAndServe() }()
	defer func() { _ = srv.Shutdown(context.Background()) }()

	var conn net.Conn
	for attempt := 0; attempt < 50; attempt++ {
		conn, err = net.Dial("tcp", addr)
		if err == nil {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if conn == nil {
		t.Fatalf("dial submission server: %v", err)
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(30 * time.Second))
	r := bufio.NewReader(conn)

	expect := func(want string, args ...any) {
		t.Helper()
		got := readSMTPReply(t, r)
		if !strings.HasPrefix(got, want) {
			t.Fatalf("SMTP reply = %q, want prefix %q", got, fmt.Sprintf(want, args...))
		}
	}
	send := func(line string) {
		t.Helper()
		if _, err := conn.Write([]byte(line + "\r\n")); err != nil {
			t.Fatalf("write %q: %v", line, err)
		}
	}

	expect("220")
	send("EHLO test")
	expect("250")
	token := base64.StdEncoding.EncodeToString([]byte("\x00admin@blue-mail.local\x00ChangeMe123!"))
	send("AUTH PLAIN " + token)
	expect("235")
	send("MAIL FROM:<admin@blue-mail.local>")
	expect("250")
	send("RCPT TO:<admin@blue-mail.local>")
	expect("250")
	send("DATA")
	expect("354")

	header := strings.Join([]string{
		"From: admin@blue-mail.local",
		"To: admin@blue-mail.local",
		"Subject: slow upload",
		"Message-ID: <slow-data-deadline@example.test>",
		"Date: Sat, 29 Nov 2026 10:00:00 +0000",
		"Content-Type: text/plain; charset=utf-8",
		"",
	}, "\r\n") + "\r\n"
	if _, err := conn.Write([]byte(header)); err != nil {
		t.Fatal(err)
	}
	// Two pauses longer than ReadTimeout: the total exceeds it while every single
	// read still arrives well inside the DATA idle timeout.
	for _, chunk := range []string{"slow part one\r\n", "slow part two\r\n"} {
		time.Sleep(250 * time.Millisecond)
		if _, err := conn.Write([]byte(chunk)); err != nil {
			t.Fatalf("slow chunk write: %v", err)
		}
	}
	if _, err := conn.Write([]byte(".\r\n")); err != nil {
		t.Fatal(err)
	}
	expect("250")
	send("QUIT")

	var body string
	if err := a.db.QueryRow(`SELECT body_text FROM messages WHERE message_id=?`, "<slow-data-deadline@example.test>").Scan(&body); err != nil {
		t.Fatalf("slow submission was not stored: %v", err)
	}
	if !strings.Contains(body, "slow part two") {
		t.Fatalf("stored body lost its tail: %q", body)
	}
}
