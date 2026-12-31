package app

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"mime"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/emersion/go-imap/v2/imapclient"
	"github.com/go-chi/chi/v5"
)

// externalAttachmentRequest 直接调 handler，跳过路由但保留 chi 参数与登录用户。
func externalAttachmentRequest(t *testing.T, a *App, userID, accountID, messageID, partID string, rangeHeader string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, "/api/mail/external-accounts/"+accountID+"/attachments/"+messageID+"/"+partID, nil)
	// withChiParam 每次都会新建 RouteContext，连续调用会只剩最后一个参数；
	// 这里一次性把所有参数放进同一个 route context。
	rctx := chi.NewRouteContext()
	rctx.URLParams.Add("id", accountID)
	rctx.URLParams.Add("remoteId", messageID)
	rctx.URLParams.Add("partId", partID)
	req = req.WithContext(context.WithValue(req.Context(), chi.RouteCtxKey, rctx))
	req = req.WithContext(context.WithValue(req.Context(), userContextKey, &User{ID: userID}))
	if rangeHeader != "" {
		req.Header.Set("Range", rangeHeader)
	}
	rec := httptest.NewRecorder()
	a.handleExternalIMAPAttachment(rec, req)
	return rec
}

// 外部导入件的附件 storage_path 来自数据库，打开前必须证明它落在附件目录里：
// 常规附件接口一直有这道检查，外部导入件这边以前直接 os.ReadFile。
func TestExternalIMAPAttachmentRejectsPathOutsideAttachmentsDir(t *testing.T) {
	a, _, _ := newExternalReadSyncTestApp(t)
	user, mailbox := defaultAdminUserAndMailbox(t, a)
	accountID, _, ids := seedExternalReadSyncAccount(t, a, mailbox.ID, user.ID, true, []uint32{101})

	outside := filepath.Join(t.TempDir(), "secret.txt")
	if err := os.WriteFile(outside, []byte("TOP-SECRET"), 0o644); err != nil {
		t.Fatal(err)
	}
	attID := newID("att")
	if _, err := a.db.Exec(`INSERT INTO attachments(id,message_id,filename,content_type,size_bytes,storage_path,created_at)
		VALUES(?,?,?,?,?,?,?)`, attID, ids[0], "x.txt", "text/plain", 10, outside, a.now().UTC().Format("2006-01-02T15:04:05Z07:00")); err != nil {
		t.Fatal(err)
	}

	rec := externalAttachmentRequest(t, a, user.ID, accountID, ids[0], attID, "")
	if rec.Code != http.StatusNotFound {
		t.Fatalf("status=%d, want 404 for path outside attachments root", rec.Code)
	}
	if strings.Contains(rec.Body.String(), "TOP-SECRET") {
		t.Fatal("outside file content leaked through external attachment endpoint")
	}
}

// 外部导入件的 raw_path 同样必须过 maildir 根校验。
func TestExternalIMAPRawDownloadRejectsPathOutsideMaildirRoot(t *testing.T) {
	a, _, _ := newExternalReadSyncTestApp(t)
	user, mailbox := defaultAdminUserAndMailbox(t, a)
	accountID, _, ids := seedExternalReadSyncAccount(t, a, mailbox.ID, user.ID, true, []uint32{102})

	outside := filepath.Join(t.TempDir(), "secret.eml")
	if err := os.WriteFile(outside, []byte("TOP-SECRET-EML"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := a.db.Exec(`UPDATE messages SET raw_path=? WHERE id=?`, outside, ids[0]); err != nil {
		t.Fatal(err)
	}
	rec := externalAttachmentRequest(t, a, user.ID, accountID, ids[0], "raw", "")
	if rec.Code != http.StatusNotFound {
		t.Fatalf("status=%d, want 404 for raw path outside maildir root", rec.Code)
	}
	if strings.Contains(rec.Body.String(), "TOP-SECRET-EML") {
		t.Fatal("outside file content leaked through external raw download")
	}
}

// 合法的外部附件要走 ServeContent：Range 请求返回 206，大附件可续传。
func TestExternalIMAPAttachmentSupportsRange(t *testing.T) {
	a, _, _ := newExternalReadSyncTestApp(t)
	calls := countDeliverySQL(t, a)
	user, mailbox := defaultAdminUserAndMailbox(t, a)
	accountID, _, ids := seedExternalReadSyncAccount(t, a, mailbox.ID, user.ID, true, []uint32{103, 104})

	dir := filepath.Join(a.config().DataDir, "attachments", ids[0])
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "hello.txt")
	if err := os.WriteFile(path, []byte("hello world"), 0o644); err != nil {
		t.Fatal(err)
	}
	attID := newID("att")
	if _, err := a.db.Exec(`INSERT INTO attachments(id,message_id,filename,content_type,size_bytes,storage_path,created_at)
		VALUES(?,?,?,?,?,?,?)`, attID, ids[0], "hello.txt", "text/plain", 11, path, a.now().UTC().Format("2006-01-02T15:04:05Z07:00")); err != nil {
		t.Fatal(err)
	}
	calls.Store(0)
	rec := externalAttachmentRequest(t, a, user.ID, accountID, ids[0], attID, "bytes=0-4")
	if n := calls.Load(); n != 2 {
		t.Fatalf("SQL=%d, want 2", n)
	}
	if rec.Code != http.StatusPartialContent {
		t.Fatalf("status=%d, want 206 (Range request)", rec.Code)
	}
	if got := rec.Body.String(); got != "hello" {
		t.Fatalf("body=%q, want %q", got, "hello")
	}
	if cr := rec.Header().Get("Content-Range"); !strings.HasPrefix(cr, "bytes 0-4/11") {
		t.Fatalf("Content-Range=%q", cr)
	}
	for _, tc := range []struct{ message, reason string }{{ids[1], "attachment not found"}, {"unknown", "message not found"}} {
		rec := externalAttachmentRequest(t, a, user.ID, accountID, tc.message, attID, "")
		if rec.Code != http.StatusNotFound || !strings.Contains(rec.Body.String(), tc.reason) {
			t.Fatalf("wrong message: %d %s", rec.Code, rec.Body.String())
		}
	}
	if _, err := a.db.Exec("DELETE FROM external_imap_messages WHERE local_message_id=?", ids[0]); err != nil {
		t.Fatal(err)
	}
	for _, part := range []string{attID, "raw"} {
		rec := externalAttachmentRequest(t, a, user.ID, accountID, ids[0], part, "")
		if rec.Code != http.StatusNotFound || !strings.Contains(rec.Body.String(), "message not found") {
			t.Fatalf("missing mapping: %d %s", rec.Code, rec.Body.String())
		}
	}

}

// 附件读取的公共路径（maildir 重写 / 规则转发拿原附件）也必须校验 storage_path：
// 脏一行就会被读进待发邮件或重建出来的 eml 里。
func TestAttachmentInputsRejectPathOutsideAttachmentsRoot(t *testing.T) {
	a, _, _ := newExternalReadSyncTestApp(t)
	user, mailbox := defaultAdminUserAndMailbox(t, a)
	_, _, ids := seedExternalReadSyncAccount(t, a, mailbox.ID, user.ID, true, []uint32{105})
	ctx := context.Background()

	outside := filepath.Join(t.TempDir(), "secret.bin")
	if err := os.WriteFile(outside, []byte("TOP-SECRET-BIN"), 0o644); err != nil {
		t.Fatal(err)
	}
	attID := newID("att")
	if _, err := a.db.Exec(`INSERT INTO attachments(id,message_id,filename,content_type,size_bytes,storage_path,created_at)
		VALUES(?,?,?,?,?,?,?)`, attID, ids[0], "x.bin", "application/octet-stream", 10, outside, a.now().UTC().Format("2006-01-02T15:04:05Z07:00")); err != nil {
		t.Fatal(err)
	}
	if _, err := a.attachmentInputsForMessage(ctx, ids[0]); err == nil {
		t.Fatal("attachmentInputsForMessage accepted a path outside the attachments root")
	}
	if _, err := a.attachmentInputsForMessageRaw(ctx, ids[0]); err == nil {
		t.Fatal("attachmentInputsForMessageRaw accepted a path outside the attachments root")
	}

	// 正常路径仍然读得到，避免守卫把合法附件一起拦掉。
	dir := filepath.Join(a.config().DataDir, "attachments", ids[0])
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "ok.txt")
	if err := os.WriteFile(path, []byte("hello"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := a.db.Exec(`UPDATE attachments SET storage_path=? WHERE id=?`, path, attID); err != nil {
		t.Fatal(err)
	}
	inputs, err := a.attachmentInputsForMessage(ctx, ids[0])
	if err != nil || len(inputs) != 1 || inputs[0].Filename != "x.bin" {
		t.Fatalf("valid attachment inputs=%+v err=%v", inputs, err)
	}
}

// 合法的 raw 下载同样要支持 Range。
func TestExternalIMAPRawDownloadSupportsRange(t *testing.T) {
	a, _, _ := newExternalReadSyncTestApp(t)
	calls := countDeliverySQL(t, a)
	user, mailbox := defaultAdminUserAndMailbox(t, a)
	accountID, folderID, ids := seedExternalReadSyncAccount(t, a, mailbox.ID, user.ID, true, []uint32{104})
	_ = folderID

	root := a.config().MaildirRoot
	path := filepath.Join(root, "example.test", "admin", "Maildir", "cur", "raw.eml")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("From: a@example.test\r\nSubject: raw\r\n\r\nbody"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := a.db.Exec(`UPDATE messages SET raw_path=? WHERE id=?`, path, ids[0]); err != nil {
		t.Fatal(err)
	}
	calls.Store(0)
	rec := externalAttachmentRequest(t, a, user.ID, accountID, ids[0], "raw", "bytes=0-9")
	if n := calls.Load(); n != 2 {
		t.Fatalf("SQL=%d, want 2", n)
	}
	if rec.Code != http.StatusPartialContent {
		t.Fatalf("status=%d, want 206 (Range request)", rec.Code)
	}
	if got := rec.Body.String(); got != "From: a@ex" {
		t.Fatalf("body=%q", got)
	}
}

// 详情接口在邮件没有附件时会补一个虚拟的 message/rfc822「原文」附件，大小取自
// raw_path 的 os.Stat。这个路径同样来自数据库，必须先过 Maildir 根校验，
// 否则写脏一行就能在不返回内容的情况下探测任意文件是否存在及大小。
func TestExternalIMAPMessageSkipsRawAttachmentOutsideMaildirRoot(t *testing.T) {
	a, _, _ := newExternalReadSyncTestApp(t)
	calls := countDeliverySQL(t, a)
	user, mailbox := defaultAdminUserAndMailbox(t, a)
	accountID, _, ids := seedExternalReadSyncAccount(t, a, mailbox.ID, user.ID, true, []uint32{106})
	outside := filepath.Join(t.TempDir(), "secret.eml")
	if err := os.WriteFile(outside, []byte("TOP-SECRET-EML"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := a.db.Exec(`UPDATE messages SET raw_path=? WHERE id=?`, outside, ids[0]); err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodGet, "/api/mail/external-accounts/"+accountID+"/messages/"+ids[0], nil)
	rctx := chi.NewRouteContext()
	rctx.URLParams.Add("id", accountID)
	rctx.URLParams.Add("remoteId", ids[0])
	req = req.WithContext(context.WithValue(req.Context(), chi.RouteCtxKey, rctx))
	req = req.WithContext(context.WithValue(req.Context(), userContextKey, &User{ID: user.ID}))
	rec := httptest.NewRecorder()
	calls.Store(0)
	a.handleExternalIMAPMessage(rec, req)
	if n := calls.Load(); n != 6 {
		t.Fatalf("SQL=%d, want 6", n)
	}
	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d, want 200", rec.Code)
	}
	var msg MailMessage
	if err := json.Unmarshal(rec.Body.Bytes(), &msg); err != nil {
		t.Fatal(err)
	}
	if len(msg.Attachments) != 0 || msg.HasAttachments {
		t.Fatalf("dirty raw_path produced a raw attachment: %+v", msg.Attachments)
	}
}

// 回滚清理时同样不能拿 DB 里的 storage_path 直接 unlink：附件根外的文件必须保留，
// 只有行本身被删掉。根内的合法附件照常清理。
func TestDeleteAttachmentsExceptSkipsPathsOutsideAttachmentsRoot(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	ctx := context.Background()
	_, mb := defaultAdminUserAndMailbox(t, a)
	drafts, err := a.ensureFolder(ctx, mb.ID, "Drafts")
	if err != nil {
		t.Fatal(err)
	}
	id, err := a.insertMessage(ctx, storedMessage{MailboxID: mb.ID, FolderID: drafts, MessageUID: newID("uid"),
		MessageID: "<att-guard@example.test>", From: mb.Address, Subject: "att", BodyText: "x", SentAt: a.now(), ReceivedAt: a.now()}, nil)
	if err != nil {
		t.Fatal(err)
	}
	now := a.now().UTC().Format("2006-01-02T15:04:05Z07:00")
	outside := filepath.Join(t.TempDir(), "keep.txt")
	if err := os.WriteFile(outside, []byte("KEEP"), 0o644); err != nil {
		t.Fatal(err)
	}
	insideDir := filepath.Join(a.config().DataDir, "attachments", id)
	if err := os.MkdirAll(insideDir, 0o755); err != nil {
		t.Fatal(err)
	}
	inside := filepath.Join(insideDir, "ok.txt")
	if err := os.WriteFile(inside, []byte("ok"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{outside, inside} {
		if _, err := a.db.Exec(`INSERT INTO attachments(id,message_id,filename,content_type,size_bytes,storage_path,created_at)
			VALUES(?,?,?,?,?,?,?)`, newID("att"), id, "x.txt", "text/plain", 4, path, now); err != nil {
			t.Fatal(err)
		}
	}
	a.deleteAttachmentsExcept(ctx, id, nil)
	if _, err := os.Stat(outside); err != nil {
		t.Fatalf("file outside the attachments root was removed: %v", err)
	}
	if _, err := os.Stat(inside); !os.IsNotExist(err) {
		t.Fatalf("legit orphan attachment inside the root still exists: %v", err)
	}
	var rows int
	if err := a.db.QueryRow(`SELECT COUNT(*) FROM attachments WHERE message_id=?`, id).Scan(&rows); err != nil || rows != 0 {
		t.Fatalf("attachment rows=%d err=%v, want 0", rows, err)
	}
}

type remoteAttachmentTestFactory struct{ client externalIMAPClient }

func (f remoteAttachmentTestFactory) openExternalIMAPClient(context.Context, externalIMAPAccountRecord) (externalIMAPClient, error) {
	return f.client, nil
}

// 多次 HTTP 请求复用测试服务器上的同一个会话。
type remoteAttachmentTestClient struct{ *goExternalIMAPClient }

func (remoteAttachmentTestClient) Close() error { return nil }

func TestExternalIMAPRemoteRawDownloadRequiresBody(t *testing.T) {
	a, _, _ := newExternalReadSyncTestApp(t)
	user, mb := defaultAdminUserAndMailbox(t, a)
	account, _, _ := seedExternalReadSyncAccount(t, a, mb.ID, user.ID, false, nil)
	if _, err := a.db.Exec("UPDATE external_imap_accounts SET storage_mode='remote' WHERE id=?", account); err != nil {
		t.Fatal(err)
	}
	const raw = "From: a@example.test\r\nSubject: original\r\n\r\nhello\r\n"
	const encoded = "From: a@example.test\r\nSubject: =?gb2312?B?suLK1Nb3zOI=?=\r\nContent-Type: multipart/mixed; boundary=xyz\r\n\r\n--xyz\r\ninvalid part header\r\n"
	for _, tc := range []struct {
		name, body, filename    string
		bodyItem, envelope      string
		sizeLimit, reportedSize int
		status                  int
	}{
		{name: "omitted", status: http.StatusBadRequest},
		{name: "nil", bodyItem: " BODY[] NIL", status: http.StatusBadRequest},
		{name: "empty literal", bodyItem: " BODY[] {0}\r\n", filename: "message.eml", status: http.StatusOK},
		{name: "full literal", body: raw, filename: "original.eml", status: http.StatusOK},
		{name: "empty envelope subject", envelope: "NIL", body: raw, filename: "original.eml", status: http.StatusOK},
		// The decoded envelope subject is itself an encoded word. Only sanitize it for the filename.
		{name: "decode envelope once", envelope: "\"=?UTF-8?B?PT9VVEYtOD9RP2xpdGVyYWw/PQ==?=\"", body: raw, filename: "=-UTF-8-Q-literal-=.eml", status: http.StatusOK},
		{name: "no subject", body: "From: a@example.test\r\n\r\nbody", filename: "(no subject).eml", status: http.StatusOK},
		{name: "encoded subject with malformed MIME body", body: encoded, filename: "测试主题.eml", status: http.StatusOK},
		{name: "size preflight", body: raw, sizeLimit: len(raw) - 1, reportedSize: len(raw), status: http.StatusRequestEntityTooLarge},
		{name: "literal size", body: raw, sizeLimit: len(raw) - 1, reportedSize: 1, status: http.StatusRequestEntityTooLarge},
		{name: "at size limit", body: raw, filename: "original.eml", sizeLimit: len(raw), reportedSize: len(raw), status: http.StatusOK},
	} {
		t.Run(tc.name, func(t *testing.T) {
			conn, peer := net.Pipe()
			trace := &remoteAttachmentTestTrace{}
			client := imapclient.New(&imapCommandTraceConn{conn, trace}, nil)
			defer client.Close()
			defer peer.Close()
			_ = peer.SetDeadline(time.Now().Add(5 * time.Second))
			go func() {
				defer peer.Close()
				fmt.Fprint(peer, "* PREAUTH [CAPABILITY IMAP4rev1] ready\r\n")
				lines := bufio.NewScanner(peer)
				for lines.Scan() {
					tag, cmd, _ := strings.Cut(lines.Text(), " ")
					switch {
					case strings.HasPrefix(cmd, "SELECT "):
						fmt.Fprintf(peer, "* 1 EXISTS\r\n* OK [UIDVALIDITY 7] selected\r\n%s OK selected\r\n", tag)
					case strings.HasPrefix(cmd, "UID FETCH 1 ") && strings.Contains(cmd, "BODY.PEEK[]"):
						bodyItem := tc.bodyItem
						if tc.body != "" {
							bodyItem = fmt.Sprintf(" BODY[] {%d}\r\n%s", len(tc.body), tc.body)
						}
						if tc.envelope != "" {
							bodyItem = " ENVELOPE (NIL " + tc.envelope + " NIL NIL NIL NIL NIL NIL NIL NIL)" + bodyItem
						}
						fmt.Fprintf(peer, "* 1 FETCH (UID 1%s)\r\n%s OK fetched\r\n", bodyItem, tag)
					case strings.HasPrefix(cmd, "UID FETCH 1 ") && strings.Contains(cmd, "RFC822.SIZE"):
						fmt.Fprintf(peer, "* 1 FETCH (UID 1 RFC822.SIZE %d)\r\n%s OK fetched\r\n", tc.reportedSize, tag)
					default:
						fmt.Fprintf(peer, "%s BAD unexpected command\r\n", tag)
					}
				}
			}()
			if err := client.WaitGreeting(); err != nil {
				t.Fatal(err)
			}
			a.externalIMAP = remoteAttachmentTestFactory{&goExternalIMAPClient{client: client, headerOnly: tc.envelope == "", maxMessageBytes: int64(tc.sizeLimit)}}
			rec := externalAttachmentRequest(t, a, user.ID, account, encodeExternalRemoteID("INBOX", 1), "raw", "")
			commands := trace.takeCommands()
			if rec.Code != tc.status {
				t.Fatalf("status=%d, want %d, commands=%q", rec.Code, tc.status, commands)
			}
			if len(commands) < 2 || strings.Contains(commands[len(commands)-1], "ENVELOPE") != (tc.envelope != "") {
				t.Fatalf("unexpected fetch commands: %q", commands)
			}
			switch tc.status {
			case http.StatusOK:
				_, params, err := mime.ParseMediaType(rec.Header().Get("Content-Disposition"))
				if rec.Body.String() != tc.body || rec.Header().Get("Content-Type") != "message/rfc822" || err != nil || params["filename"] != tc.filename {
					t.Fatalf("unexpected download headers=%v original=%t", rec.Header(), rec.Body.String() == tc.body)
				}
			case http.StatusRequestEntityTooLarge:
				wantBodyFetch := tc.reportedSize <= tc.sizeLimit
				if rec.Header().Get("Content-Disposition") != "" || strings.Contains(commands[len(commands)-1], "BODY.PEEK[]") != wantBodyFetch {
					t.Fatalf("unexpected oversize response headers=%v commands=%q", rec.Header(), commands)
				}
			default:
				if rec.Header().Get("Content-Disposition") != "" || !strings.Contains(rec.Body.String(), "failed to load remote message") {
					t.Fatalf("unexpected error headers=%v body=%q", rec.Header(), rec.Body.String())
				}
			}
		})
	}
}

func TestExternalIMAPRemoteMessageKeepsAttachmentUIDValidity(t *testing.T) {
	a, _, _ := newExternalReadSyncTestApp(t)
	user, mb := defaultAdminUserAndMailbox(t, a)
	account, _, _ := seedExternalReadSyncAccount(t, a, mb.ID, user.ID, false, nil)
	if _, err := a.db.Exec("UPDATE external_imap_accounts SET storage_mode='remote' WHERE id=?", account); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name         string
		validity     uint32
		status       int
		alternatives bool
	}{
		{"unchanged", 7, http.StatusOK, false},
		{"changed", 8, http.StatusConflict, false},
		{"selected alternative resources", 7, http.StatusOK, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			conn, peer := net.Pipe()
			client := imapclient.New(conn, nil)
			defer client.Close()
			defer peer.Close()
			attachmentFetches := make(chan struct{}, 1)
			go func() {
				defer peer.Close()
				fmt.Fprint(peer, "* PREAUTH [CAPABILITY IMAP4rev1] ready\r\n")
				lines := bufio.NewScanner(peer)
				validity := uint32(7)
				for lines.Scan() {
					tag, cmd, _ := strings.Cut(lines.Text(), " ")
					switch {
					case strings.HasPrefix(cmd, "SELECT "):
						fmt.Fprintf(peer, "* 1 EXISTS\r\n* OK [UIDVALIDITY %d] selected\r\n%s OK selected\r\n", validity, tag)
						validity = tc.validity
					case strings.HasPrefix(cmd, "UID FETCH 1 ") && strings.Contains(cmd, "BODY.PEEK[]"):
						raw := "From: a@example.test\r\nSubject: original\r\nMIME-Version: 1.0\r\nContent-Type: multipart/mixed; boundary=xyz\r\n\r\n" +
							"--xyz\r\nContent-Type: text/plain\r\n\r\noriginal body\r\n" +
							"--xyz\r\nContent-Type: application/octet-stream; name=report.bin\r\nContent-Transfer-Encoding: base64\r\n\r\naGVsbG8=\r\n--xyz--\r\n"
						if tc.alternatives {
							raw = alternativeWithRelatedResources()
						}
						fmt.Fprintf(peer, "* 1 FETCH (UID 1 BODY[] {%d}\r\n%s)\r\n%s OK fetched\r\n", len(raw), raw, tag)
					case strings.HasPrefix(cmd, "UID FETCH 1 ") && strings.Contains(cmd, "BODYSTRUCTURE"):
						attachmentFetches <- struct{}{}
						if tc.alternatives {
							const plain = `("TEXT" "PLAIN" NIL NIL NIL "7BIT" 14 1)`
							const html = `("TEXT" "HTML" NIL NIL NIL "7BIT" 48 1)`
							const outer = `("IMAGE" "PNG" ("NAME" "outer.png") "<outer@example.test>" NIL "7BIT" 14)`
							const basic = `("IMAGE" "PNG" ("NAME" "basic.png") "<logo@example.test>" NIL "7BIT" 14)`
							const complete = `("IMAGE" "PNG" ("NAME" "complete.png") "<logo@example.test>" NIL "7BIT" 17)`
							const blank = `("IMAGE" "PNG" ("NAME" "blank.png") "<logo@example.test>" NIL "7BIT" 14)`
							const calendar = `("TEXT" "CALENDAR" NIL NIL NIL "7BIT" 28 2)`
							const download = `("APPLICATION" "OCTET-STREAM" ("NAME" "download.bin") NIL NIL "7BIT" 8)`
							const alternative = "(" + plain + "(" + html + basic + ` "RELATED")` + calendar + "(" + complete + html + ` "RELATED")` +
								"(" + html + blank + ` "RELATED")` + html + ` "ALTERNATIVE")`
							fmt.Fprintf(peer, "* 1 FETCH (UID 1 BODYSTRUCTURE (%s%s%s %q))\r\n%s OK fetched\r\n", outer, alternative, download, "MIXED", tag)
							continue
						}
						filename := "report.bin"
						if tc.validity != 7 {
							filename = "replacement.bin"
						}
						fmt.Fprintf(peer, "* 1 FETCH (UID 1 BODYSTRUCTURE ((\"TEXT\" \"PLAIN\" NIL NIL NIL \"7BIT\" 13 1)(\"APPLICATION\" \"OCTET-STREAM\" (\"NAME\" %q) NIL NIL \"BASE64\" 8) \"MIXED\"))\r\n%s OK fetched\r\n", filename, tag)
					default:
						fmt.Fprintf(peer, "%s BAD unexpected command\r\n", tag)
					}
				}
			}()
			if err := client.WaitGreeting(); err != nil {
				t.Fatal(err)
			}
			a.externalIMAP = remoteAttachmentTestFactory{remoteAttachmentTestClient{&goExternalIMAPClient{client: client}}}
			id := encodeExternalRemoteID("INBOX", 1)
			req := httptest.NewRequest(http.MethodGet, "/api/mail/external-accounts/"+account+"/messages/"+id, nil)
			rctx := chi.NewRouteContext()
			rctx.URLParams.Add("id", account)
			rctx.URLParams.Add("remoteId", id)
			ctx := context.WithValue(req.Context(), chi.RouteCtxKey, rctx)
			ctx = context.WithValue(ctx, userContextKey, &User{ID: user.ID})
			rec := httptest.NewRecorder()
			a.handleExternalIMAPMessage(rec, req.WithContext(ctx))
			if rec.Code != tc.status {
				t.Fatalf("status=%d, want %d, body=%s", rec.Code, tc.status, rec.Body)
			}
			if tc.status == http.StatusConflict {
				if len(attachmentFetches) != 0 || strings.Contains(rec.Body.String(), "original body") {
					t.Fatalf("stale mail was fetched or returned: %s", rec.Body)
				}
				return
			}
			var msg MailMessage
			if err := json.Unmarshal(rec.Body.Bytes(), &msg); err != nil {
				t.Fatal(err)
			}
			if tc.alternatives {
				if msg.ID != id || msg.BodyText != "plain fallback" || !strings.Contains(msg.BodyHTML, "<p>complete</p>") || !msg.HasAttachments || len(msg.Attachments) != 3 {
					t.Fatalf("unexpected message: %+v", msg)
				}
				for i, want := range []struct{ id, filename string }{{"1", "outer.png"}, {"2.4.1", "complete.png"}, {"3", "download.bin"}} {
					if got := msg.Attachments[i]; got.ID != want.id || got.Filename != want.filename || got.MessageID != id {
						t.Errorf("attachment %d = %+v, want %+v", i, got, want)
					}
				}
				return
			}
			if msg.ID != id || strings.TrimSpace(msg.BodyText) != "original body" || !msg.HasAttachments || len(msg.Attachments) != 1 || msg.Attachments[0].Filename != "report.bin" || msg.Attachments[0].ID != "2" {
				t.Fatalf("unexpected message: %+v", msg)
			}
		})
	}
}

// DebugWriter mixes responses and commands. A response split mid-line can
// hide the next command, so record only client writes before sending them.
type imapCommandTraceConn struct {
	net.Conn
	trace *remoteAttachmentTestTrace
}

func (c *imapCommandTraceConn) Write(p []byte) (int, error) {
	c.trace.mu.Lock()
	c.trace.buf.Write(p)
	c.trace.mu.Unlock()
	return c.Conn.Write(p)
}

type remoteAttachmentTestTrace struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (tr *remoteAttachmentTestTrace) takeCommands() []string {
	tr.mu.Lock()
	defer tr.mu.Unlock()
	defer tr.buf.Reset()
	var commands []string
	for _, line := range strings.Split(tr.buf.String(), "\r\n") {
		tag, command, _ := strings.Cut(line, " ")
		if tag == "" || tag[0] != 'T' {
			continue
		}
		if strings.HasPrefix(command, "SELECT ") || strings.HasPrefix(command, "UID FETCH ") || strings.HasPrefix(command, "UID SEARCH ") {
			commands = append(commands, command)
		}
	}
	return commands
}

func TestExternalIMAPRemoteAttachmentRange(t *testing.T) {
	a, _, _ := newExternalReadSyncTestApp(t)
	user, mb := defaultAdminUserAndMailbox(t, a)
	account, _, _ := seedExternalReadSyncAccount(t, a, mb.ID, user.ID, false, nil)
	if _, err := a.db.Exec("UPDATE external_imap_accounts SET storage_mode='remote' WHERE id=?", account); err != nil {
		t.Fatal(err)
	}
	trace := &remoteAttachmentTestTrace{}
	client := newDeliveryIMAPClientWithTrace(t, nil, trace)
	raw := "From: Alice <a@example.test>\r\nSubject: report\r\nMIME-Version: 1.0\r\nContent-Type: multipart/mixed; boundary=xyz\r\n\r\n" +
		"--xyz\r\nContent-Type: text/plain\r\n\r\nnotes\r\n" +
		"--xyz\r\nContent-Type: text/html\r\nContent-Disposition: attachment; filename=report.html\r\nContent-Transfer-Encoding: base64\r\n\r\naGVsbG8gd29ybGQ=\r\n--xyz--\r\n"
	appendCmd := client.Append("INBOX", int64(len(raw)), nil)
	if _, err := appendCmd.Write([]byte(raw)); err != nil {
		t.Fatal(err)
	}
	if err := appendCmd.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := appendCmd.Wait(); err != nil {
		t.Fatal(err)
	}
	a.externalIMAP = remoteAttachmentTestFactory{remoteAttachmentTestClient{&goExternalIMAPClient{client: client, maxMessageBytes: 1024}}}
	for _, tc := range []struct {
		part, requested, body, contentType, contentRange string
		status                                           int
	}{
		{"2", "bytes=6-", "world", "application/octet-stream", "bytes 6-10/11", 206},
		{"2", "bytes=-3", "rld", "application/octet-stream", "bytes 8-10/11", 206},
		{"2", "", "hello world", "application/octet-stream", "", 200},
		{"raw", "bytes=0-4", "From:", "message/rfc822", "bytes 0-4/" + strconv.Itoa(len(raw)), 206},
		{"raw", "", raw, "message/rfc822", "", 200},
		{"2", "bytes=11-20", "", "", "bytes */11", 416},
	} {
		rec := externalAttachmentRequest(t, a, user.ID, account, encodeExternalRemoteID("INBOX", 1), tc.part, tc.requested)
		commands := trace.takeCommands()
		if tc.part != "raw" && (len(commands) != 3 || !strings.HasPrefix(commands[0], "SELECT ") ||
			!strings.HasPrefix(commands[1], "UID FETCH 1 ") || !strings.Contains(commands[1], "BODYSTRUCTURE") ||
			!strings.HasPrefix(commands[2], "UID FETCH 1 ") || !strings.Contains(commands[2], "BODY.PEEK[2]")) {
			t.Fatalf("part download should send one SELECT and two UID FETCH commands, got %q", commands)
		}
		h := rec.Header()
		if tc.part == "raw" {
			if len(commands) != 3 || !strings.HasPrefix(commands[0], "SELECT ") ||
				!strings.HasPrefix(commands[1], "UID FETCH 1 ") || !strings.Contains(commands[1], "RFC822.SIZE") || strings.Contains(commands[1], "BODY") ||
				!strings.HasPrefix(commands[2], "UID FETCH 1 ") || !strings.Contains(commands[2], "BODY.PEEK[]") ||
				strings.Contains(commands[2], "FLAGS") || strings.Contains(commands[2], "INTERNALDATE") || strings.Contains(commands[2], "RFC822.SIZE") {
				t.Fatalf("raw download should send a size preflight and a body fetch without detail metadata, got %q", commands)
			}
			if !strings.Contains(h.Get("Content-Disposition"), "report.eml") {
				t.Fatalf("unexpected EML filename: %q", h.Get("Content-Disposition"))
			}
		}
		if rec.Code != tc.status || h.Get("Content-Range") != tc.contentRange {
			t.Fatalf("%+v got %d headers=%v body=%s", tc, rec.Code, h, rec.Body)
		}
		if rec.Code == 416 {
			continue
		}
		if rec.Body.String() != tc.body || h.Get("Content-Length") != strconv.Itoa(len(tc.body)) || h.Get("Accept-Ranges") != "bytes" || h.Get("Content-Type") != tc.contentType || h.Get("Cache-Control") != "private, no-store" || h.Get("X-Content-Type-Options") != "nosniff" || h.Get("Content-Security-Policy") != attachmentDownloadCSP || !strings.HasPrefix(h.Get("Content-Disposition"), "attachment") {
			t.Fatalf("%+v got headers=%v body=%s", tc, h, rec.Body)
		}
	}
}
