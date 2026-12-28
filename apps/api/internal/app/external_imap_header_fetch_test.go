package app

import (
	"bufio"
	"context"
	"fmt"
	"mime"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/emersion/go-imap/v2"
	"github.com/emersion/go-imap/v2/imapclient"
)

// QQ/163 的 ENVELOPE 会让 go-imap 解析失败并断开连接，改走头部字段。
func TestExternalIMAPNeedsHeaderFetch(t *testing.T) {
	for _, host := range []string{"imap.qq.com", "imap.163.com", "imap.126.com", "yeah.net"} {
		if !externalIMAPNeedsHeaderFetch(host) {
			t.Fatalf("host %s should use header fetch", host)
		}
	}
	for _, host := range []string{"imap.gmail.com", "outlook.office365.com", "mail.example.com"} {
		if externalIMAPNeedsHeaderFetch(host) {
			t.Fatalf("host %s should not use header fetch", host)
		}
	}
}

func TestFetchBufferHeadersToExternalMessage(t *testing.T) {
	header := []byte("From: =?UTF-8?B?5byg5LiJ?= <zhangsan@qq.com>\r\n" +
		"To: bob@example.com\r\n" +
		"Cc: carol@example.com\r\n" +
		"Subject: =?UTF-8?B?5rWL6K+V6YKu5Lu2?=\r\n" +
		"Date: Mon, 02 Jan 2006 15:04:05 -0700\r\n" +
		"Message-ID: <abc123@qq.com>\r\n\r\n")
	received := time.Date(2026, 11, 28, 10, 0, 0, 0, time.UTC)
	buf := &imapclient.FetchMessageBuffer{UID: 42, InternalDate: received, RFC822Size: 2048, Flags: []imap.Flag{imap.FlagSeen}}
	msg := fetchBufferHeadersToExternalMessage("INBOX", 7, buf, header)
	if msg.UID != 42 || msg.UIDValidity != 7 || msg.SizeBytes != 2048 {
		t.Fatalf("meta=%+v", msg)
	}
	if !msg.IsRead {
		t.Fatal("expected seen flag")
	}
	if msg.Subject != "测试邮件" {
		t.Fatalf("subject=%q", msg.Subject)
	}
	if msg.MessageID != "abc123@qq.com" {
		t.Fatalf("message id=%q", msg.MessageID)
	}
	if msg.From != "zhangsan@qq.com" || msg.FromName != "张三" {
		t.Fatalf("from=%q name=%q", msg.From, msg.FromName)
	}
	if len(msg.To) != 1 || msg.To[0] != "bob@example.com" || len(msg.CC) != 1 || msg.CC[0] != "carol@example.com" {
		t.Fatalf("to=%v cc=%v", msg.To, msg.CC)
	}
	if !msg.ReceivedAt.Equal(received) {
		t.Fatalf("received=%v", msg.ReceivedAt)
	}
}

func TestExternalIMAPRemoteAddressMetadata(t *testing.T) {
	received := time.Date(2025, 3, 4, 5, 6, 7, 0, time.UTC)
	raw := []byte("From: Alice <O'Brien@EXAMPLE.test>\r\nTo: To+Tag@EXAMPLE.test\r\nCc: C'c@EXAMPLE.test\r\nReply-To: Help@example.test\r\nIn-Reply-To: <parent@example.test>\r\nReferences: <root@example.test>\r\n\r\nhello")
	buf := &imapclient.FetchMessageBuffer{UID: 42, InternalDate: received}
	header := fetchBufferHeadersToExternalMessage("INBOX", 7, buf, raw)
	detail := fetchBufferToExternalMessage("INBOX", 7, buf, raw)
	addr := func(name string) []imap.Address { return []imap.Address{{Mailbox: name, Host: "EXAMPLE.test"}} }
	buf.Envelope = &imap.Envelope{From: addr("O'Brien"), To: addr("To+Tag"), Cc: addr("C'c")}
	envelope := fetchBufferToExternalMessage("INBOX", 7, buf, nil)
	for name, remote := range map[string]externalIMAPRemoteMessage{"header": header, "detail": detail, "envelope": envelope} {
		msg := externalRemoteMessageToMailMessage(externalIMAPAccountRecord{}, remote, name == "detail")
		if msg.From != "O'Brien@example.test" || len(msg.To) != 1 || msg.To[0] != "To+Tag@example.test" || len(msg.CC) != 1 || msg.CC[0] != "C'c@example.test" || !msg.SentAt.Equal(received) {
			t.Errorf("%s: from=%s to=%v cc=%v date=%v", name, msg.From, msg.To, msg.CC, msg.SentAt)
		}
		if name == "detail" && (msg.FromName != "Alice" || msg.ReplyTo != "Help@example.test" || msg.InReplyTo != "<parent@example.test>" || msg.References != "<root@example.test>") {
			t.Errorf("detail metadata missing: %s %s %s %s", msg.FromName, msg.ReplyTo, msg.InReplyTo, msg.References)
		}
	}
}

func TestExternalIMAPLegacyCharsetHeadersAndEnvelope(t *testing.T) {
	const name = "=?GB2312?B?1cXI/Sy/zbf+?="
	const subject = "=?GBK?B?suLK1NPKvP4=?="
	header := []byte("Subject: " + subject + "\r\nFrom: " + name + " <Help@EXAMPLE.test>\r\nTo: " + name + " <To@example.test>, bob@example.test\r\nCc: " + name + " <Copy@example.test>\r\n\r\n")
	compat := fetchBufferHeadersToExternalMessage("INBOX", 1, &imapclient.FetchMessageBuffer{UID: 1}, header)
	a := newTestApp(t)
	conn, peer := net.Pipe()
	client := imapclient.New(conn, a.externalIMAPClientOptions("imap.example.test"))
	defer client.Close()
	defer peer.Close()
	go func() {
		defer peer.Close()
		fmt.Fprint(peer, "* PREAUTH [CAPABILITY IMAP4rev1] ready\r\n")
		lines := bufio.NewScanner(peer)
		for lines.Scan() {
			tag, cmd, _ := strings.Cut(lines.Text(), " ")
			switch {
			case strings.HasPrefix(cmd, "SELECT "):
				fmt.Fprintf(peer, "* 1 EXISTS\r\n* OK [UIDVALIDITY 1] selected\r\n%s OK selected\r\n", tag)
			case strings.HasPrefix(cmd, "UID SEARCH "):
				fmt.Fprintf(peer, "* SEARCH 1\r\n%s OK searched\r\n", tag)
			case strings.HasPrefix(cmd, "UID FETCH "):
				fmt.Fprintf(peer, "* 1 FETCH (UID 1 ENVELOPE (NIL %q ((%q NIL \"Help\" \"EXAMPLE.test\")) NIL NIL ((NIL NIL \"To\" \"example.test\")(NIL NIL \"bob\" \"example.test\")) ((NIL NIL \"Copy\" \"example.test\")) NIL NIL NIL))\r\n%s OK fetched\r\n", subject, name, tag)
			default:
				fmt.Fprintf(peer, "%s BAD unexpected command\r\n", tag)
			}
		}
	}()
	if err := client.WaitGreeting(); err != nil {
		t.Fatal(err)
	}
	c := &goExternalIMAPClient{client: client}
	list, _, _, err := c.FetchSummaries(t.Context(), "INBOX", "", "", 20, "")
	if err != nil || len(list) != 1 {
		t.Fatalf("list=%v err=%v", list, err)
	}
	for path, remote := range map[string]externalIMAPRemoteMessage{"header": compat, "envelope": list[0]} {
		msg := externalRemoteMessageToMailMessage(externalIMAPAccountRecord{}, remote, false)
		if msg.Subject != "测试邮件" || msg.From != "Help@example.test" || msg.FromName != "张三,客服" || strings.Join(msg.To, ",") != "To@example.test,bob@example.test" || strings.Join(msg.CC, ",") != "Copy@example.test" {
			t.Errorf("%s: subject=%q from=%q %q to=%v cc=%v", path, msg.Subject, msg.From, msg.FromName, msg.To, msg.CC)
		}
	}
}

func TestExternalIMAPRemoteSubjectDecodedOnce(t *testing.T) {
	const encoded = "=?UTF-8?B?PT9VVEYtOD9RP2xpdGVyYWw/PQ==?="
	const literal = "=?UTF-8?Q?literal?="
	raw := []byte("From: a@example.test\r\nSubject: " + encoded + "\r\n\r\nbody")
	buf := &imapclient.FetchMessageBuffer{UID: 1}
	// go-imap 已经对 ENVELOPE 调用了 WordDecoder。
	envelope := &imapclient.FetchMessageBuffer{UID: 1, Envelope: &imap.Envelope{Subject: literal}}
	for path, remote := range map[string]externalIMAPRemoteMessage{
		"unparsed": {UID: 1, Folder: "INBOX", Subject: encoded},
		"header":   fetchBufferHeadersToExternalMessage("INBOX", 1, buf, raw),
		"envelope": fetchBufferToExternalMessage("INBOX", 1, envelope, nil),
		"body":     fetchBufferToExternalMessage("INBOX", 1, buf, raw),
	} {
		for _, detail := range []bool{false, true} {
			if got := externalRemoteMessageToMailMessage(externalIMAPAccountRecord{}, remote, detail).Subject; got != literal {
				t.Errorf("%s detail=%v: subject=%q, want %q", path, detail, got, literal)
			}
		}
	}
}

type remoteSubjectTestClient struct{ remoteFilterTestClient }

func (c *remoteSubjectTestClient) FetchRaw(context.Context, string, uint32) ([]byte, externalIMAPRemoteMessage, error) {
	return c.items[0].Raw, c.items[0], nil
}

func (*remoteSubjectTestClient) FetchAttachments(context.Context, string, uint32) ([]Attachment, error) {
	return nil, nil
}

func TestExternalIMAPRemoteSubjectHTTP(t *testing.T) {
	a, _, admin := newExternalReadSyncTestApp(t)
	user, mailbox := defaultAdminUserAndMailbox(t, a)
	account, _, _ := seedExternalReadSyncAccount(t, a, mailbox.ID, user.ID, false, nil)
	if _, err := a.db.Exec("UPDATE external_imap_accounts SET storage_mode='remote' WHERE id=?", account); err != nil {
		t.Fatal(err)
	}
	const encoded = "=?gb2312?B?suLK1Nb3zOI=?="
	const raw = "From: a@example.test\r\nSubject: " + encoded + "\r\n\r\nbody"
	client := &remoteSubjectTestClient{}
	client.items = []externalIMAPRemoteMessage{{UID: 1, Folder: "INBOX", Subject: encoded, Raw: []byte(raw)}}
	a.externalIMAP = remoteAttachmentTestFactory{client}
	path := "/api/mail/external-accounts/" + account + "/messages"
	var list struct{ Items []MailMessage }
	if code := admin.do(http.MethodGet, path, nil, &list); code != http.StatusOK || len(list.Items) != 1 {
		t.Fatalf("list code=%d items=%d", code, len(list.Items))
	}
	if list.Items[0].Subject != "测试主题" {
		t.Errorf("list subject=%q", list.Items[0].Subject)
	}
	id := list.Items[0].ID
	var detail MailMessage
	if code := admin.do(http.MethodGet, path+"/"+id, nil, &detail); code != http.StatusOK || detail.Subject != "测试主题" ||
		len(detail.Attachments) != 1 || detail.Attachments[0].Filename != "测试主题.eml" {
		t.Errorf("detail code=%d subject=%q attachments=%v", code, detail.Subject, detail.Attachments)
	}
	rec := externalAttachmentRequest(t, a, user.ID, account, id, "raw", "")
	_, params, err := mime.ParseMediaType(rec.Header().Get("Content-Disposition"))
	if rec.Code != http.StatusOK || err != nil || params["filename"] != "测试主题.eml" || rec.Body.String() != raw {
		t.Errorf("download code=%d filename=%q err=%v original=%t", rec.Code, params["filename"], err, rec.Body.String() == raw)
	}
}

func BenchmarkExternalIMAPRemoteSubject(b *testing.B) {
	const encoded = "=?gb2312?B?suLK1Nb3zOI=?="
	buf := &imapclient.FetchMessageBuffer{UID: 1}
	header := []byte("Subject: " + encoded + "\r\n\r\n")
	b.Run("fetch", func(b *testing.B) {
		for b.Loop() {
			msg := fetchBufferHeadersToExternalMessage("INBOX", 1, buf, header)
			externalRemoteMessageToMailMessage(externalIMAPAccountRecord{}, msg, false)
		}
	})
	for _, tc := range []struct {
		name string
		msg  externalIMAPRemoteMessage
	}{
		{"header", fetchBufferHeadersToExternalMessage("INBOX", 1, buf, header)},
		{"unparsed", externalIMAPRemoteMessage{UID: 1, Folder: "INBOX", Subject: encoded}},
	} {
		b.Run(tc.name, func(b *testing.B) {
			for b.Loop() {
				externalRemoteMessageToMailMessage(externalIMAPAccountRecord{}, tc.msg, false)
			}
		})
	}
}
