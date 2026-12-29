package app

import (
	"bufio"
	"context"
	"net"
	"strings"
	"testing"
	"time"

	smtpserver "github.com/emersion/go-smtp"
)

func TestSubmissionShutdownStopsBothListenersBeforeDrain(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	servers := &SubmissionServers{Plain: a.newSubmissionServer(":0", nil), TLS: a.newSubmissionServer(":0", nil)}
	// Both listeners use the same SMTP server. Keep a greeted connection open
	// on each one so neither Shutdown can finish until both Accept loops exit.
	stopped := make(chan error, 2)
	var conns []net.Conn
	for _, server := range []*smtpserver.Server{servers.Plain, servers.TLS} {
		l, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		defer l.Close()
		go func() { stopped <- server.Serve(l) }()
		conn, err := net.DialTimeout("tcp", l.Addr().String(), 3*time.Second)
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close()
		conns = append(conns, conn)
		_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
		if line := readSMTPReply(t, bufio.NewReader(conn)); !strings.HasPrefix(line, "220 "+a.config().PublicHostname+" LapisMail ") {
			t.Fatal(line)
		}
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- servers.Shutdown(ctx) }()
	for range conns {
		select {
		case err := <-stopped:
			if err != nil {
				t.Fatal(err)
			}
		case err := <-done:
			t.Fatalf("shutdown returned before connections drained: %v", err)
		case <-ctx.Done():
			t.Fatal("one listener still accepting during drain")
		}
	}
	for _, conn := range conns {
		_ = conn.Close()
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if err := servers.Shutdown(ctx); err != nil {
		t.Fatal(err)
	}
}
