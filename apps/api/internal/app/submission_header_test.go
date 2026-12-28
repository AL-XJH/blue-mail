package app

import (
	"bytes"
	"context"
	"fmt"
	"net/textproto"
	"strings"
	"testing"
)

func TestReadMessageHeaderSlicesBodyWithoutCopy(t *testing.T) {
	cases := []struct {
		name string
		raw  string
		want string
	}{
		{"crlf", "From: a@example.com\r\nSubject: hi\r\n\r\nbody line\r\n", "body line\r\n"},
		{"lf", "From: a@example.com\nSubject: hi\n\nbody line\n", "body line\n"},
		{"empty body", "From: a@example.com\r\nSubject: hi\r\n\r\n", ""},
		{"multiline header", "From: a@example.com\r\nTo: b@example.com,\r\n c@example.com\r\n\r\nhello", "hello"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			raw := []byte(tc.raw)
			header, body, err := readMessageHeader(raw)
			if err != nil {
				t.Fatalf("readMessageHeader: %v", err)
			}
			if got := string(body); got != tc.want {
				t.Fatalf("body = %q, want %q", got, tc.want)
			}
			if header.Get("From") != "a@example.com" {
				t.Fatalf("From = %q", header.Get("From"))
			}
			// 正文必须是 raw 的切片，不能再复制一份。
			if len(body) > 0 && &body[0] != &raw[len(raw)-len(body)] {
				t.Fatalf("body was copied instead of sliced")
			}
		})
	}
}

// 大于一个 bufio 缓冲区（4096 字节）的邮件曾经只切出末尾一小段正文，
// 这里用 8KB 正文锁住这个回归。
func TestReadMessageHeaderSlicesLargeBody(t *testing.T) {
	body := strings.Repeat("0123456789abcdef", 512) // 8192 字节
	raw := []byte("From: a@example.com\r\nSubject: big\r\nTo: b@example.com\r\n\r\n" + body)
	if len(raw) <= 4096 {
		t.Fatalf("test payload must exceed one bufio buffer, got %d bytes", len(raw))
	}
	header, got, err := readMessageHeader(raw)
	if err != nil {
		t.Fatalf("readMessageHeader: %v", err)
	}
	if header.Get("Subject") != "big" {
		t.Fatalf("Subject = %q", header.Get("Subject"))
	}
	if string(got) != body {
		t.Fatalf("body length = %d, want %d (head=%q)", len(got), len(body), string(got[:min(32, len(got))]))
	}
	if &got[0] != &raw[len(raw)-len(body)] {
		t.Fatal("body was copied instead of sliced")
	}
}

func TestSerializeMessageKeepsBodyIntact(t *testing.T) {
	raw := []byte("From: a@example.com\r\nSubject: hi\r\n\r\n" + "x")
	header, body, err := readMessageHeader(raw)
	if err != nil {
		t.Fatalf("readMessageHeader: %v", err)
	}
	out := serializeMessage(header, body)
	if string(out[len(out)-1:]) != "x" {
		t.Fatalf("body lost in serialize: %q", string(out))
	}
	if header.Get("Subject") != "hi" {
		t.Fatalf("Subject = %q", header.Get("Subject"))
	}
}

func BenchmarkSerializeSubmission(b *testing.B) {
	for _, tc := range []struct {
		name          string
		size, headers int
	}{
		{"small", 1024, 1}, {"attachment", 4 << 20, 16},
	} {
		b.Run(tc.name, func(b *testing.B) {
			h := textproto.MIMEHeader{"From": {"a@example.test"}, "Subject": {"hi"}}
			for range tc.headers {
				h.Add("X-Trace", strings.Repeat("t", 640))
			}
			body := bytes.Repeat([]byte{'x'}, tc.size)
			b.SetBytes(int64(len(body)))
			for b.Loop() {
				out := serializeMessage(h, body)
				if len(out) <= len(body) || out[len(out)-1] != 'x' {
					b.Fatal("missing body")
				}
			}
		})
	}
}

func TestSerializeMessageRepeatedHeadersAndBinaryBody(t *testing.T) {
	h := textproto.MIMEHeader{"x-trace": {"first\r\nInjected: no", strings.Repeat("z", 1024)}, "Subject": {"hi"}}
	body := []byte{0, 255, '\r', '\n'}
	want := "Subject: hi\r\nX-Trace: first Injected: no\r\nX-Trace: " + strings.Repeat("z", 1024) + "\r\n\r\n"
	if got := serializeMessage(h, body); !bytes.Equal(got, append([]byte(want), body...)) {
		t.Fatalf("unexpected serialized message %q", got)
	}
}

func TestSubmissionRefoldsLongHeadersBeforeRelay(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	user, mb := defaultAdminUserAndMailbox(t, a)
	var to, refs []string
	for i := 0; i < 80; i++ {
		to = append(to, fmt.Sprintf("recipient%02d@example.test", i))
		refs = append(refs, fmt.Sprintf("<parent%02d@example.test>", i))
	}
	raw := submissionRaw(mb.Address, strings.Join(to, ",\r\n "), "<long-headers@example.test>", "References: "+strings.Join(refs, "\r\n\t"), "Bcc: private@example.test")
	prepared, msg, _, err := a.prepareSubmittedMessage(context.Background(), user, []byte(raw), mb, mb.Address, append(to, "private@example.test"))
	if err != nil {
		t.Fatal(err)
	}
	headers, _, _ := bytes.Cut(prepared, []byte("\r\n\r\n"))
	for _, line := range bytes.Split(headers, []byte("\r\n")) {
		if len(line) > 998 {
			t.Errorf("%q... has %d octets", line[:16], len(line))
		}
	}
	h, body, err := readMessageHeader(prepared)
	if err != nil {
		t.Fatal(err)
	}
	if h.Get("To") != strings.Join(to, ", ") || h.Get("References") != strings.Join(refs, " ") || string(body) != "hello" {
		t.Fatal("recipient list, thread references or body changed")
	}
	if len(msg.To) != len(to) || len(msg.BCC) != 1 || msg.BCC[0] != "private@example.test" || bytes.Contains(headers, []byte("private@example.test")) {
		t.Fatal("visible or blind recipients changed")
	}
}

// A long address list expands on folding. Start at an allocation boundary so
// even a few additional CRLFs require more space for the attachment.
func BenchmarkSerializeSubmissionFoldedAttachment(b *testing.B) {
	to := strings.Repeat("recipient@example.test, ", 99) + "last@example.test"
	header := textproto.MIMEHeader{"To": {to}}
	body := bytes.Repeat([]byte{'x'}, (4<<20)-len(to)-len("To: \r\n\r\n"))
	b.SetBytes(int64(len(body)))
	var out []byte
	for b.Loop() {
		out = serializeMessage(header, body)
	}
	h, decoded, err := readMessageHeader(out)
	if err != nil || h.Get("To") != to || !bytes.Equal(body, decoded) {
		b.Fatalf("folded message changed: %v", err)
	}
}
