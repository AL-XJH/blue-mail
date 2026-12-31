package app

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"mime"
	"net/http"
	"net/http/httptest"
	"net/textproto"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/text/encoding"
	"golang.org/x/text/encoding/japanese"
	"golang.org/x/text/encoding/simplifiedchinese"
	"golang.org/x/text/encoding/traditionalchinese"
)

func TestDecodeMIMEHeaderGB2312(t *testing.T) {
	const encoded = "=?gb2312?B?suLK1Nb3zOI=?="
	if got := decodeMIMEHeader(encoded); got != "测试主题" {
		t.Fatalf("decodeMIMEHeader(%q) = %q, want 测试主题", encoded, got)
	}
}

func TestDecodeMIMEHeaderCharsets(t *testing.T) {
	for _, charset := range []struct {
		name string
		enc  encoding.Encoding
	}{
		{"utf-8", encoding.Nop},
		{"utf-8*zh-Hans", encoding.Nop},
		{"gb2312", simplifiedchinese.GBK},
		{"gb2312*zh-CN", simplifiedchinese.GBK},
		{"GB2312", simplifiedchinese.GBK},
		{"euc-cn", simplifiedchinese.GBK},
		{"csGB2312", simplifiedchinese.GBK},
		{"gbk", simplifiedchinese.GBK},
		{"gb18030", simplifiedchinese.GB18030},
		{"big5", traditionalchinese.Big5},
		{"shift_jis", japanese.ShiftJIS},
	} {
		t.Run(charset.name, func(t *testing.T) {
			const want = "中文 Test"
			encoded, err := charset.enc.NewEncoder().String(want)
			if err != nil {
				t.Fatal(err)
			}
			for _, transfer := range []mime.WordEncoder{mime.BEncoding, mime.QEncoding} {
				header := transfer.Encode(charset.name, encoded)
				if got := decodeMIMEHeader(header); got != want {
					t.Errorf("decodeMIMEHeader(%q) = %q, want %q", header, got, want)
				}
				if got := decodeMIMEHeader("Re: " + header + "\r\n\t" + header + " suffix"); got != "Re: "+want+want+" suffix" {
					t.Errorf("folded %q header = %q", charset.name, got)
				}
			}
		})
	}
}

func TestDecodeMIMEHeaderWordSizes(t *testing.T) {
	// 非标准的长编码词也要完整读取，短词和流式路径在分界处应解码出相同的中文后缀。
	for _, size := range []int{8, 1023, 1024, 1025, 8193} {
		prefix := strings.Repeat("a", size-8)
		data := prefix + "\xb2\xe2\xca\xd4\xd6\xf7\xcc\xe2"
		for _, charset := range []string{"gb2312", "gb2312*zh"} {
			word := "=?" + charset + "?B?" + base64.StdEncoding.EncodeToString([]byte(data)) + "?="
			if got := decodeMIMEHeader(word + "\r\n\t=?utf-8?Q?_end?="); got != prefix+"测试主题 end" {
				t.Errorf("charset=%s word size=%d: unexpected decoded value (length=%d)", charset, size, len(got))
			}
		}
	}
}

func TestDecodeMIMEHeaderHZKeepsItsOwnDecoder(t *testing.T) {
	const want = "中文 Test"
	encoded, err := simplifiedchinese.HZGB2312.NewEncoder().String(want)
	if err != nil {
		t.Fatal(err)
	}
	// HZ uses only ASCII bytes, so WordEncoder would omit the MIME wrapper.
	header := "=?hz-gb-2312?B?" + base64.StdEncoding.EncodeToString([]byte(encoded)) + "?="
	if got := decodeMIMEHeader(header); got != want {
		t.Fatalf("decodeMIMEHeader(%q) = %q, want %q", header, got, want)
	}
}

func TestDecodeMIMEHeaderPreservesUndecodableInput(t *testing.T) {
	for _, value := range []string{
		"", "Plain ASCII", "普通主题", "Re: 普通主题",
		"=?unknown-charset?B?suLK1Nb3zOI=?=",
		"=?UTF-8*fr?Q?Caf=C3=A9?= =?unknown-charset*zh?B?suLK1Nb3zOI=?=",
		"=?gb2312?B?%%%?=",
		"=?gb2312?Q?=ZZ?=",
		"=?gb2312?B?unfinished",
	} {
		if got := decodeMIMEHeader(value); got != value {
			t.Errorf("decodeMIMEHeader(%q) = %q, want unchanged input", value, got)
		}
	}
}

func TestMaildirLanguageTaggedSubject(t *testing.T) {
	a, mb, dir := prepareIncrementalMaildirTest(t)
	stopTestWorkers(a)
	const want = "Café"
	raw := "From: sender@example.test\r\nTo: " + mb.Address + "\r\n" +
		"Message-ID: <lang@example.test>\r\nSubject: =?UTF-8*fr?Q?Caf=C3=A9?=\r\n\r\nBody"
	if err := os.WriteFile(filepath.Join(dir, "lang.eml"), []byte(raw), 0o600); err != nil {
		t.Fatal(err)
	}
	if counts, err := a.syncMaildirOnceDetailed(t.Context()); err != nil || counts.Imported != 1 || counts.FileErrors != 0 {
		t.Fatalf("import: %+v err=%v", counts, err)
	}
	client := audit118Client(t, a)
	path := "/api/mail/messages?mailboxId=" + mb.ID + "&folder=INBOX"
	page := getMailMessagePage(t, client, path)
	if len(page.Items) != 1 {
		t.Fatalf("inbox size = %d, want 1", len(page.Items))
	}
	item := page.Items[0]
	if item.Subject != want {
		t.Errorf("list subject = %q, want %q", item.Subject, want)
	}
	var detail MailMessage
	if code := client.do("GET", "/api/mail/messages/"+item.ID+"?markRead=0", nil, &detail); code != http.StatusOK || detail.Subject != want {
		t.Errorf("detail status=%d subject=%q, want 200 %q", code, detail.Subject, want)
	}
	filtered := getMailMessagePage(t, client, path+"&subject="+url.QueryEscape(want))
	if len(filtered.Items) != 1 || filtered.Items[0].ID != item.ID {
		t.Errorf("subject filter returned %d messages, want the imported message", len(filtered.Items))
	}
}

func TestParseMaildirMessageGB2312Subject(t *testing.T) {
	raw := []byte("From: sender@example.test\r\n" +
		"To: receiver@example.test\r\n" +
		"Subject: =?gb2312?B?suLK1Nb3zOI=?=\r\n" +
		"Content-Type: text/plain; charset=utf-8\r\n\r\nSynthetic body")
	message, _, err := parseExternalIMAPRawForSnippet(raw)
	if err != nil {
		t.Fatal(err)
	}
	if message.Subject != "测试主题" {
		t.Fatalf("parsed subject = %q, want 测试主题", message.Subject)
	}
}

func TestParseMaildirMessageDecodesGBKBody(t *testing.T) {
	const want = "中文邮件正文"
	encoded, err := simplifiedchinese.GBK.NewEncoder().String(want)
	if err != nil {
		t.Fatal(err)
	}
	for _, transfer := range []string{"base64", "quoted-printable"} {
		t.Run(transfer, func(t *testing.T) {
			var body string
			switch transfer {
			case "base64":
				body = base64.StdEncoding.EncodeToString([]byte(encoded))
			case "quoted-printable":
				for _, b := range []byte(encoded) {
					body += "=" + strings.ToUpper(fmt.Sprintf("%02x", b))
				}
			}
			raw := []byte("From: sender@example.test\r\n" +
				"To: receiver@example.test\r\n" +
				"Content-Type: text/plain; charset=gbk\r\n" +
				"Content-Transfer-Encoding: " + transfer + "\r\n\r\n" + body)
			message, _, err := parseExternalIMAPRawForSnippet(raw)
			if err != nil {
				t.Fatal(err)
			}
			if message.BodyText != want {
				t.Fatalf("BodyText = %q, want %q", message.BodyText, want)
			}
		})
	}
}

func TestGB2312HeadersAlsoDecodeNames(t *testing.T) {
	const encoded = "=?gb2312?B?suLK1Nb3zOI=?="
	address, name := firstAddressParts(encoded + " <sender@example.test>")
	if address != "sender@example.test" || name != "测试主题" {
		t.Errorf("From header: address=%q name=%q", address, name)
	}
	header := textproto.MIMEHeader{"Content-Disposition": {`attachment; filename="` + encoded + `"`}}
	var parsed parsedMail
	if err := parseMailPart(header, strings.NewReader("data"), &parsed); err != nil || len(parsed.Attachments) != 1 || parsed.Attachments[0].Filename != "测试主题" {
		t.Errorf("attachments=%+v err=%v", parsed.Attachments, err)
	}
}

func TestExternalRemoteMessageDecodesSubject(t *testing.T) {
	var account externalIMAPAccountRecord
	account.ID, account.MailboxID = "external-test", "mailbox-test"
	for _, includeBody := range []bool{false, true} {
		msg := externalRemoteMessageToMailMessage(account, externalIMAPRemoteMessage{
			Folder: "INBOX", UID: 1, Subject: "=?gb2312?B?suLK1Nb3zOI=?=",
		}, includeBody)
		if msg.Subject != "测试主题" {
			t.Errorf("includeBody=%v: subject=%q, want 测试主题", includeBody, msg.Subject)
		}
	}
}

func TestStoredEncodedSubjectReadPaths(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	server := httptest.NewServer(a.Router())
	defer server.Close()
	admin := &testClient{t: t, server: server}
	if code := admin.do("POST", "/api/auth/login", map[string]string{"email": "admin@blue-mail.local", "password": "ChangeMe123!"}, nil); code != http.StatusOK {
		t.Fatalf("login code=%d", code)
	}
	_, mailbox := defaultAdminUserAndMailbox(t, a)
	folderID, err := a.ensureFolder(t.Context(), mailbox.ID, "INBOX")
	if err != nil {
		t.Fatal(err)
	}
	const encoded = "=?gb2312?B?suLK1Nb3zOI=?="
	const body = "Synthetic body: =?gb2312?B?suLK1Nb3zOI=?="
	// Simulate a message stored before the charset fix, without reimporting it.
	id, err := a.insertMessage(t.Context(), storedMessage{
		MailboxID: mailbox.ID, FolderID: folderID, MessageUID: newID("uid"),
		MessageID: "<encoded-subject@example.test>", Subject: encoded,
		From: "sender@example.test", To: []string{mailbox.Address},
		SentAt: a.now(), ReceivedAt: a.now(), BodyText: body, IsStarred: true,
	}, []AttachmentInput{{Filename: "synthetic.txt", ContentType: "text/plain", ContentBase64: base64.StdEncoding.EncodeToString([]byte(body))}})
	if err != nil {
		t.Fatal(err)
	}
	label, err := a.ensureLabel(t.Context(), mailbox.ID, "Synthetic label", "#888888")
	if err != nil {
		t.Fatal(err)
	}
	if code := admin.do("POST", "/api/mail/messages/"+id+"/labels", map[string]string{"name": label.Name}, nil); code != http.StatusOK {
		t.Fatalf("add label code=%d", code)
	}
	checkList := func(client *testClient, path string) {
		t.Helper()
		page := getMailMessagePage(t, client, path)
		for _, item := range page.Items {
			if item.ID == id {
				if item.Subject != "测试主题" {
					t.Errorf("GET %s: subject=%q, want 测试主题", path, item.Subject)
				}
				return
			}
		}
		t.Errorf("GET %s: message missing", path)
	}
	checkDetail := func(client *testClient, path string) {
		t.Helper()
		var msg MailMessage
		if code := client.do("GET", path, nil, &msg); code != http.StatusOK {
			t.Fatalf("GET %s code=%d", path, code)
		}
		if msg.Subject != "测试主题" || msg.BodyText != body {
			t.Errorf("GET %s: subject=%q body=%q", path, msg.Subject, msg.BodyText)
		}
	}
	for _, path := range []string{
		"/api/mail/messages?mailboxId=" + mailbox.ID + "&folder=INBOX",
		"/api/mail/starred?mailboxId=" + mailbox.ID,
		"/api/mail/messages?mailboxId=" + mailbox.ID + "&labelId=" + label.ID,
		"/api/mail/threads?mailboxId=" + mailbox.ID,
		"/api/mail/messages/" + id + "/thread",
		"/api/admin/messages?mailboxId=" + mailbox.ID,
	} {
		checkList(admin, path)
	}
	checkDetail(admin, "/api/mail/messages/"+id+"?markRead=0")
	checkDetail(admin, "/api/admin/messages/"+id)

	viewer := createTestMailbox(t, admin, mustDefaultDomainID(t, a), "subject-viewer", "Subject Viewer", "Password123!", nil)
	client := &testClient{t: t, server: server}
	if code := client.do("POST", "/api/auth/login", map[string]string{"email": viewer.Address, "password": "Password123!"}, nil); code != http.StatusOK {
		t.Fatalf("viewer login code=%d", code)
	}
	listPath := "/api/mail/messages?mailboxId=" + url.QueryEscape(mailbox.ID) + "&folder=INBOX"
	detailPath := "/api/mail/messages/" + id + "?markRead=0"
	for _, path := range []string{listPath, detailPath} {
		if code := client.do("GET", path, nil, nil); code != http.StatusNotFound {
			t.Fatalf("unshared GET %s code=%d, want 404", path, code)
		}
	}
	var share MailboxShare
	if code := admin.do("POST", "/api/me/mailbox-shares", map[string]any{
		"mailboxId": mailbox.ID, "sharedWithUserId": viewer.UserID, "scope": "all", "expiresInDays": 0,
	}, &share); code != http.StatusCreated {
		t.Fatalf("create share code=%d", code)
	}
	checkList(client, listPath)
	checkDetail(client, detailPath)
	if code := admin.do("DELETE", "/api/me/mailbox-shares/"+share.ID, nil, nil); code != http.StatusOK {
		t.Fatalf("revoke share code=%d", code)
	}
	for _, path := range []string{listPath, detailPath} {
		if code := client.do("GET", path, nil, nil); code != http.StatusNotFound {
			t.Fatalf("revoked GET %s code=%d, want 404", path, code)
		}
	}
	var storedSubject, storedBody string
	if err := a.db.QueryRow(`SELECT subject,body_text FROM messages WHERE id=?`, id).Scan(&storedSubject, &storedBody); err != nil {
		t.Fatal(err)
	}
	if storedSubject != encoded || storedBody != body {
		t.Fatalf("read mutated stored content: subject=%q body=%q", storedSubject, storedBody)
	}
}

func TestMailParseEncodedCommasStayInsideDisplayNames(t *testing.T) {
	const name = "测试, Team"
	encoded, err := simplifiedchinese.GBK.NewEncoder().String(name)
	if err != nil {
		t.Fatal(err)
	}
	word := mime.BEncoding.Encode("gb2312", encoded)
	raw := "From: " + word + " <Sender@EXAMPLE.TEST>\r\n" +
		"To: " + word + " <Client@EXAMPLE.TEST>, second@example.test\r\n" +
		"Cc: " + word + " <copy@example.test>\r\n" +
		"Bcc: " + word + " <hidden@example.test>\r\n\r\nHello"
	msg, _, err := parseExternalIMAPRawForSnippet([]byte(raw))
	if err != nil {
		t.Fatal(err)
	}
	if msg.From != "Sender@example.test" || msg.FromName != name || strings.Join(msg.To, ",") != "Client@example.test,second@example.test" || strings.Join(msg.CC, ",") != "copy@example.test" || strings.Join(msg.BCC, ",") != "hidden@example.test" {
		t.Fatalf("From=%q %q To=%v Cc=%v Bcc=%v", msg.From, msg.FromName, msg.To, msg.CC, msg.BCC)
	}
}

func TestBuildMIMEFoldsLongASCIISubjectWithoutChangingIt(t *testing.T) {
	for _, subject := range []string{strings.Repeat("x", 990), "Re: " + strings.Repeat("0123", 600) + "  end", strings.Repeat("试验", 200)} {
		raw, err := BuildMIME(MIMEMessage{Subject: subject, From: "sender@example.test", To: []string{"recipient@example.test"}, Text: "body"})
		if err != nil {
			t.Fatal(err)
		}
		header, _, _ := strings.Cut(string(raw), "\r\n\r\n")
		for line := range strings.SplitSeq(header, "\r\n") {
			if len(line) > 998 {
				t.Fatalf("header line is %d bytes", len(line))
			}
		}
		msg, _, err := parseExternalIMAPRawForSnippet(raw)
		if err != nil || msg.Subject != subject {
			t.Fatalf("subject changed on round trip: got %d bytes, want %d, err=%v", len(msg.Subject), len(subject), err)
		}
	}
}

func TestMIMESubjectPreservesSignificantASCII(t *testing.T) {
	for _, subject := range []string{strings.Repeat("A", 65) + "    report for May", strings.Repeat("B", 65) + "\treport for May", "Example =?utf-8?Q?not_a_decoded_word?="} {
		raw, err := BuildMIME(MIMEMessage{From: "sender@example.test", To: []string{"to@example.test"}, Subject: subject, Text: "body"})
		if err != nil {
			t.Fatal(err)
		}
		msg, _, err := parseExternalIMAPRawForSnippet(raw)
		if err != nil || msg.Subject != subject {
			t.Errorf("subject=%q want=%q err=%v", msg.Subject, subject, err)
		}
	}
}

func TestMailParseDecodesHeaderWordsExactlyOnce(t *testing.T) {
	const literal = "=?utf-8?Q?Example_Name?="
	encoded := "=?utf-8?B?" + base64.StdEncoding.EncodeToString([]byte(literal)) + "?="
	for _, name := range []string{encoded, `"=?utf-8?Q?Example_Name?="`} {
		raw := "From: " + name + " <sender@example.test>\r\nSubject: why?=  =?utf-8?Q?one?=\r\n\t=?utf-8?Q?_two?=\r\n\r\nmessage"
		msg, _, err := parseExternalIMAPRawForSnippet([]byte(raw))
		if err != nil || msg.FromName != literal || msg.From != "sender@example.test" || msg.Subject != "why?=  one two" {
			t.Errorf("header=%q From=%q name=%q subject=%q err=%v", name, msg.From, msg.FromName, msg.Subject, err)
		}
	}
}

func TestMailBodyCharsetFallback(t *testing.T) {
	const want = "中文邮件正文"
	gbk, err := simplifiedchinese.GBK.NewEncoder().String(want)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ name, media, payload, text string }{
		{"legacy meta", "text/html", `<meta charset=gb2312><p>` + gbk + `</p><script>alert(1)</script>`, want},
		{"http equiv", "text/html", `<meta http-equiv="Content-Type" content="text/html; charset=gbk"><p>` + gbk + `</p>`, want},
		{"no declaration", "text/html", "<p>Caf\xe9</p>", "Café"},
		{"UTF-8 beats stale meta", "text/html", "<meta charset=gbk><p>" + want + "</p>", want},
		{"explicit MIME beats meta", "text/html; charset=gb2312", "<meta charset=windows-1252><p>" + gbk + "</p>", want},
		{"little endian BOM", "text/plain", "\xff\xfe\x2d\x4e\x87\x65", "中文"},
		{"big endian BOM", "text/html", "\xfe\xff\x4e\x2d\x65\x87", "中文"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			raw := "Content-Type: " + tc.media + "\r\nContent-Transfer-Encoding: base64\r\n\r\n" + base64.StdEncoding.EncodeToString([]byte(tc.payload))
			msg, files, err := parseExternalIMAPRawForSnippet([]byte(raw))
			if err != nil || len(files) != 0 || msg.BodyText != tc.text || msg.Snippet != tc.text || !strings.Contains(msg.BodyHTML, tc.text) || strings.Contains(msg.BodyHTML, "alert") {
				t.Fatalf("text=%q html=%q snippet=%q files=%d err=%v", msg.BodyText, msg.BodyHTML, msg.Snippet, len(files), err)
			}
		})
	}
}

func TestMailDateMustRemainRepresentableInUTC(t *testing.T) {
	for _, date := range []string{"31 Dec 9999 23:59:59 -0100", "01 Jan 0000 00:00:00 +0100"} {
		t.Run(date, func(t *testing.T) {
			raw := []byte("From: sender@example.test\r\nDate: " + date + "\r\n\r\nBody")
			msg, _, err := parseExternalIMAPRawForSnippet(raw)
			if err != nil {
				t.Fatal(err)
			}
			if !msg.SentAt.IsZero() || msg.ReceivedAt.IsZero() || !parseTime(messageTimestamp(msg.ReceivedAt)).Equal(msg.ReceivedAt) {
				t.Errorf("sent=%v received=%v", msg.SentAt, msg.ReceivedAt)
			}
			if _, err := json.Marshal([]time.Time{msg.SentAt, msg.ReceivedAt}); err != nil {
				t.Errorf("mail dates cannot be serialized: %v", err)
			}
		})
	}
	if got := parseMailDate("31 Dec 9999 23:59:59 +0100"); got.Year() != 9999 || got.Hour() != 22 {
		t.Errorf("valid boundary date=%v", got)
	}
}
