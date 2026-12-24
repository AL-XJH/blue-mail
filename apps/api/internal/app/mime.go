package app

import (
	"bytes"
	"crypto/tls"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"mime"
	"mime/multipart"
	"net"
	netmail "net/mail"
	"net/smtp"
	"net/textproto"
	"strings"
	"time"
)

const smtpSessionTimeout = 45 * time.Second

// errDeliveryUnknown 表示「正文字节已经写完、但没读到服务器的最终响应」。
// 这时邮件可能已经被接受，重试会造成重复投递，必须当成不可重试处理。
var errDeliveryUnknown = errors.New("smtp: delivery outcome unknown")

// idleConn 把单一的 45 秒总超时改成「每次读写各自 45 秒空闲超时」：
// 大附件在慢线路上传输超过 45 秒是正常的，原来会在 DATA 中途被掐断。
type idleConn struct {
	net.Conn
	d time.Duration
}

func (c *idleConn) Read(p []byte) (int, error) {
	_ = c.Conn.SetReadDeadline(time.Now().Add(c.d))
	return c.Conn.Read(p)
}

func (c *idleConn) Write(p []byte) (int, error) {
	_ = c.Conn.SetWriteDeadline(time.Now().Add(c.d))
	return c.Conn.Write(p)
}

type MIMEMessage struct {
	From        string
	FromName    string
	To          []string
	CC          []string
	BCC         []string
	Subject     string
	Text        string
	HTML        string
	MessageID   string
	InReplyTo   string
	References  string
	ReplyTo     string
	Date        time.Time
	Attachments []AttachmentInput
}

func BuildMIME(m MIMEMessage) ([]byte, error) {
	var buf bytes.Buffer
	writeHeader := func(k, v string) {
		if strings.TrimSpace(v) == "" {
			return
		}
		// Defence in depth: recipients are validated upstream by dedupeEmails, but a
		// header value that still carries CR or LF would split into extra headers.
		// Folding whitespace is not produced here, so any such byte is an injection.
		v = strings.NewReplacer("\r", " ", "\n", " ").Replace(v)
		writeFoldedMIMEHeader(&buf, k, v)
	}
	writeHeader("From", formatAddressHeader(m.FromName, m.From))
	writeHeader("Reply-To", m.ReplyTo)
	writeHeader("To", strings.Join(m.To, ", "))
	writeHeader("Cc", strings.Join(m.CC, ", "))
	if len(m.To) == 0 && len(m.CC) == 0 && len(m.BCC) > 0 {
		// 只有密送时也必须有一个收件人头，否则不少中继/过滤器会直接判无效或加分。
		writeHeader("To", "undisclosed-recipients:;")
	}
	writeHeader("Subject", mime.QEncoding.Encode("utf-8", m.Subject))
	writeHeader("Message-ID", m.MessageID)
	writeHeader("In-Reply-To", m.InReplyTo)
	writeHeader("References", m.References)
	writeHeader("Date", m.Date.Format(time.RFC1123Z))
	writeHeader("MIME-Version", "1.0")

	mixed := multipart.NewWriter(&buf)
	writeHeader("Content-Type", `multipart/mixed; boundary="`+mixed.Boundary()+`"`)
	buf.WriteString("\r\n")

	// 内嵌图必须与正文同处一个 multipart/related 并带 Content-ID，客户端才
	// 认得出 cid: 引用。重建 raw（保存草稿、刷新 Sent 副本、原件缺失重建）
	// 以前把这些部件当普通附件平铺在 multipart/mixed 里，IMAP 客户端打开
	// 草稿/已发送副本时内嵌图全是碎图。
	inlineParts := 0
	for i := range m.Attachments {
		if contentIDHeaderValue(m.Attachments[i].ContentID) != "" {
			inlineParts++
		}
	}
	var related *multipart.Writer
	altParent := mixed
	if inlineParts > 0 {
		relBoundary := multipart.NewWriter(io.Discard).Boundary()
		relPart, err := mixed.CreatePart(textprotoMIMEHeader(map[string]string{
			"Content-Type": `multipart/related; type="multipart/alternative"; boundary="` + relBoundary + `"`,
		}))
		if err != nil {
			return nil, err
		}
		related = multipart.NewWriter(relPart)
		if err := related.SetBoundary(relBoundary); err != nil {
			return nil, err
		}
		altParent = related
	}

	altBoundary := multipart.NewWriter(io.Discard).Boundary()
	altMixedHeader := textprotoMIMEHeader(map[string]string{"Content-Type": `multipart/alternative; boundary="` + altBoundary + `"`})
	altMixedPart, err := altParent.CreatePart(altMixedHeader)
	if err != nil {
		return nil, err
	}
	alt := multipart.NewWriter(altMixedPart)
	if err := alt.SetBoundary(altBoundary); err != nil {
		return nil, err
	}
	textHeader := textprotoMIMEHeader(map[string]string{"Content-Type": `text/plain; charset="utf-8"`, "Content-Transfer-Encoding": "base64"})
	textPart, err := alt.CreatePart(textHeader)
	if err != nil {
		return nil, err
	}
	if err := writeBase64(textPart, strings.NewReader(m.Text)); err != nil {
		return nil, err
	}
	htmlHeader := textprotoMIMEHeader(map[string]string{"Content-Type": `text/html; charset="utf-8"`, "Content-Transfer-Encoding": "base64"})
	htmlPart, err := alt.CreatePart(htmlHeader)
	if err != nil {
		return nil, err
	}
	if err := writeBase64(htmlPart, strings.NewReader(m.HTML)); err != nil {
		return nil, err
	}
	if err := alt.Close(); err != nil {
		return nil, err
	}
	if related != nil {
		for i := range m.Attachments {
			att := &m.Attachments[i]
			if contentIDHeaderValue(att.ContentID) == "" {
				continue
			}
			if err := writeMIMEAttachmentPart(related, att, true); err != nil {
				return nil, err
			}
		}
		if err := related.Close(); err != nil {
			return nil, err
		}
	}

	for i := range m.Attachments {
		att := &m.Attachments[i]
		if contentIDHeaderValue(att.ContentID) != "" {
			continue
		}
		if err := writeMIMEAttachmentPart(mixed, att, false); err != nil {
			return nil, err
		}
	}
	if err := mixed.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// writeFoldedMIMEHeader wraps long header values at existing whitespace. To/Cc
// lists and References can exceed RFC 5322's 998-octet line limit, and strict
// relays may reject or split such a line. Continuations start with one space so
// unfolding restores the original header value.
func writeFoldedMIMEHeader(buf *bytes.Buffer, name, value string) {
	const (
		softLimit = 78
		hardLimit = 998
	)
	prefix := name + ": "
	for {
		if len(prefix)+len(value) <= softLimit {
			buf.WriteString(prefix)
			buf.WriteString(value)
			buf.WriteString("\r\n")
			return
		}
		available := max(1, softLimit-len(prefix))
		foldAt := -1
		for i := min(available, len(value)); i > 0; i-- {
			if value[i-1] == ' ' || value[i-1] == '\t' {
				foldAt = i - 1
				break
			}
		}
		if foldAt == 0 {
			foldAt = -1
		}
		if foldAt < 0 {
			limit := min(len(value), hardLimit-len(prefix))
			for i := min(available, len(value)); i < limit; i++ {
				if value[i] == ' ' || value[i] == '\t' {
					foldAt = i
					break
				}
			}
		}
		// A single token longer than the hard limit cannot be folded without
		// changing its meaning; keep it intact rather than corrupting the header.
		if foldAt <= 0 {
			buf.WriteString(prefix)
			buf.WriteString(value)
			buf.WriteString("\r\n")
			return
		}
		buf.WriteString(prefix)
		// #49：不能 TrimRight，否则折行点前的连续空格在解折后丢失；续行前缀只补回 foldAt 那一个空白。
		buf.WriteString(value[:foldAt])
		buf.WriteString("\r\n")
		value = value[foldAt+1:]
		prefix = " "
	}
}

// safeOutboundAttachmentContentType 把客户端传来的 Content-Type 收敛成可以
// 安全写进 MIME 头的值：它是请求体里的普通字段，带 CR/LF 就能在附件部件里
// 插出额外头部。参数部分（charset/name 等）一律丢弃，只保留 type/subtype。
// 与 util.go 的 safeAttachmentContentType 区别在于这里是「写出去的信」而不是
// 「读回来的响应」，所以额外做可见 ASCII 白名单。
func safeOutboundAttachmentContentType(raw string) string {
	const fallback = "application/octet-stream"
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return fallback
	}
	for _, r := range raw {
		// 只允许可见 ASCII：任何控制字符（含 \r \n \t）都可能改变头结构，
		// 非 ASCII 也没必要出现在 media type 里。
		if r < 0x20 || r == 0x7f || r > 0x7e {
			return fallback
		}
	}
	mediaType, _, err := mime.ParseMediaType(raw)
	if err != nil || !strings.Contains(mediaType, "/") {
		return fallback
	}
	return mediaType
}

// writeMIMEAttachmentPart 写一个附件部件。inline 为真时带 Content-ID 与
// inline 处置，供正文 cid: 引用；否则是普通附件。
func writeMIMEAttachmentPart(w *multipart.Writer, att *AttachmentInput, inline bool) error {
	data, err := att.contentBytes()
	if err != nil {
		return err
	}
	contentType := safeOutboundAttachmentContentType(att.ContentType)
	filename := strings.TrimSpace(att.Filename)
	if filename == "" {
		filename = "attachment"
	}
	disposition := "attachment"
	headers := map[string]string{
		"Content-Type":              contentType + "; " + mimeFilenameParameter("name", filename),
		"Content-Transfer-Encoding": "base64",
	}
	if inline {
		disposition = "inline"
		headers["Content-ID"] = "<" + contentIDHeaderValue(att.ContentID) + ">"
	}
	headers["Content-Disposition"] = disposition + "; " + mimeFilenameParameter("filename", filename)
	part, err := w.CreatePart(textprotoMIMEHeader(headers))
	if err != nil {
		return err
	}
	return writeBase64(part, bytes.NewReader(data))
}

// mimeFilenameParameter emits an RFC 2231 extended parameter with an ASCII
// quoted-string fallback. RFC 2047 encoded-words are not valid inside MIME
// parameters, so strict clients would show =?utf-8?q?...?= literally.
func mimeFilenameParameter(name, filename string) string {
	var fallback strings.Builder
	for _, r := range filename {
		switch {
		case r < 0x20 || r == 0x7f:
			// Drop control characters, including CR and LF.
		case r > 0x7e || r == '"' || r == '\\':
			fallback.WriteByte('_')
		default:
			fallback.WriteRune(r)
		}
	}
	ascii := strings.TrimSpace(fallback.String())
	if ascii == "" {
		ascii = "attachment"
	}
	return name + `="` + ascii + `"; ` + name + `*=UTF-8''` + rfc5987Escape(filename)
}

// contentIDHeaderValue 把 Content-ID 规范成可安全写进头部的形式：数据库里
// 的值可能是原始头部片段，CR/LF 或尖括号混进来会拆出额外的头。空值表示
// 这个附件不是内嵌资源。
func contentIDHeaderValue(value string) string {
	contentID := normalizeContentID(value)
	var b strings.Builder
	for _, r := range contentID {
		if r <= 0x20 || r == 0x7f || r == '<' || r == '>' {
			continue
		}
		b.WriteRune(r)
	}
	return b.String()
}

// privateMIMECopy adds sender-only metadata to a wire message. Callers must
// restrict it to Drafts/Sent; recipient copies and SMTP always use the original.
func privateMIMECopy(raw []byte, bcc []string) []byte {
	bcc = dedupeEmails(bcc)
	if len(bcc) == 0 {
		return raw
	}
	header := "Bcc: " + strings.Join(bcc, ", ") + "\r\n"
	result := make([]byte, 0, len(header)+len(raw))
	result = append(result, header...)
	return append(result, raw...)
}

func buildPrivateMIME(m MIMEMessage) ([]byte, error) {
	raw, err := BuildMIME(m)
	if err != nil {
		return nil, err
	}
	return privateMIMECopy(raw, m.BCC), nil
}

func formatAddressHeader(name, address string) string {
	address = strings.TrimSpace(address)
	name = strings.TrimSpace(name)
	if address == "" || name == "" || strings.EqualFold(name, address) {
		return address
	}
	return (&netmail.Address{Name: name, Address: address}).String()
}

func textprotoMIMEHeader(values map[string]string) textproto.MIMEHeader {
	h := textproto.MIMEHeader{}
	for k, v := range values {
		h.Set(k, v)
	}
	return h
}

func writeBase64(w io.Writer, r io.Reader) error {
	lineWriter := &base64LineWriter{w: w}
	encoder := base64.NewEncoder(base64.StdEncoding, lineWriter)
	if _, err := io.Copy(encoder, r); err != nil {
		return err
	}
	if err := encoder.Close(); err != nil {
		return err
	}
	return lineWriter.close()
}

type base64LineWriter struct {
	w       io.Writer
	lineLen int
	wrote   bool
}

func (w *base64LineWriter) Write(p []byte) (int, error) {
	written := 0
	for len(p) > 0 {
		if w.lineLen == 76 {
			if _, err := io.WriteString(w.w, "\r\n"); err != nil {
				return written, err
			}
			w.lineLen = 0
		}
		nextLineLen := min(len(p), 76-w.lineLen)
		n, err := w.w.Write(p[:nextLineLen])
		w.lineLen += n
		written += n
		p = p[n:]
		w.wrote = w.wrote || n > 0
		if err != nil {
			return written, err
		}
		if n != nextLineLen {
			return written, io.ErrShortWrite
		}
	}
	return written, nil
}

func (w *base64LineWriter) close() error {
	if w.lineLen == 0 && w.wrote {
		return nil
	}
	_, err := io.WriteString(w.w, "\r\n")
	return err
}

// smtpSendResult records per-recipient failures that did not abort the whole
// message. That covers a permanent 5xx RCPT rejection, and also a temporary
// refusal that arrives after some other recipient was already accepted — the
// message is sent either way, so retrying would duplicate it for the accepted
// addresses. The caller must persist these instead of reporting a clean delivery.
type smtpSendResult struct {
	Rejected map[string]string
	// Deferred 是已有收件人被接受之后才收到的临时性 4xx 地址。整封不能重发
	// （会让已接受的人收到两次），但这些地址本身必须单独重试，不能当作永久拒收。
	Deferred map[string]string
}

func (a *App) sendSMTP(from string, recipients []string, mimeBytes []byte) (smtpSendResult, error) {
	return sendSMTPWithConfig(*a.config(), from, recipients, mimeBytes)
}

func sendSMTPWithConfig(cfg Config, from string, recipients []string, mimeBytes []byte) (smtpSendResult, error) {
	addr := net.JoinHostPort(cfg.SMTPHost, cfg.SMTPPort)
	var auth smtp.Auth
	if cfg.SMTPUsername != "" {
		auth = smtp.PlainAuth("", cfg.SMTPUsername, cfg.SMTPPassword, cfg.SMTPHost)
	}
	// 本机回环投递（后端 → 容器内 Postfix 127.0.0.1）时，Postfix 的证书只签发给了
	// mail.alxjh.cn 等 DNS 名、不含 127.0.0.1 IP SAN。用 IP 当 TLS ServerName 会报
	// "cannot validate certificate for 127.0.0.1"，导致所有外投邮件在本地握手失败。
	// 回环连接改用本机域名 PublicHostname 做证书名校验（仍完整校验证书链与有效期）。
	tlsServerName := cfg.SMTPHost
	if isLoopbackSMTPHost(cfg.SMTPHost) && strings.TrimSpace(cfg.PublicHostname) != "" {
		tlsServerName = strings.TrimSpace(cfg.PublicHostname)
	}
	if !cfg.SMTPRequireTLS {
		return sendSMTPPlainTLSName(addr, cfg.SMTPHost, tlsServerName, auth, from, recipients, mimeBytes)
	}
	if cfg.SMTPPort == "465" {
		return sendSMTPImplicitTLS(addr, cfg.SMTPHost, auth, from, recipients, mimeBytes)
	}
	return sendSMTPStartTLS(addr, tlsServerName, auth, from, recipients, mimeBytes)
}

func isLoopbackSMTPHost(host string) bool {
	h := strings.ToLower(strings.TrimSpace(host))
	if h == "localhost" {
		return true
	}
	ip := net.ParseIP(strings.Trim(h, "[]"))
	return ip != nil && ip.IsLoopback()
}

func sendSMTPPlain(addr, host string, auth smtp.Auth, from string, recipients []string, mimeBytes []byte) (smtpSendResult, error) {
	return sendSMTPPlainTLSName(addr, host, host, auth, from, recipients, mimeBytes)
}

func sendSMTPPlainTLSName(addr, host, tlsName string, auth smtp.Auth, from string, recipients []string, mimeBytes []byte) (smtpSendResult, error) {
	conn, err := net.DialTimeout("tcp", addr, 10*time.Second)
	if err != nil {
		return smtpSendResult{}, err
	}
	client, err := smtp.NewClient(&idleConn{Conn: conn, d: smtpSessionTimeout}, host)
	if err != nil {
		_ = conn.Close()
		return smtpSendResult{}, err
	}
	defer client.Close()
	// R7 BUG-006：未强制 TLS 时也做机会式 STARTTLS；仅在中继未通告时才明文继续。
	// 通告了却升级失败则报错，不回退明文（避免降级）。
	if ok, _ := client.Extension("STARTTLS"); ok {
		if err := client.StartTLS(&tls.Config{ServerName: tlsName, MinVersion: tls.VersionTLS12}); err != nil {
			return smtpSendResult{}, err
		}
	}
	return sendSMTPMessage(client, auth, from, recipients, mimeBytes)
}

// implicitTLSAuth 告诉 net/smtp 连接已经是 TLS：idleConn 嵌入 *tls.Conn 后，
// smtp.NewClient 的 conn.(*tls.Conn) 断言失败，PlainAuth 会以
// "unencrypted connection" 拒绝认证。只在 tls.DialWithDialer 建立的 465
// 会话上使用，握手已完成并校验了 ServerName，并不放宽明文路径的保护。
type implicitTLSAuth struct{ smtp.Auth }

func (a implicitTLSAuth) Start(server *smtp.ServerInfo) (string, []byte, error) {
	info := *server
	info.TLS = true
	return a.Auth.Start(&info)
}

func sendSMTPImplicitTLS(addr, host string, auth smtp.Auth, from string, recipients []string, mimeBytes []byte) (smtpSendResult, error) {
	if auth != nil {
		auth = implicitTLSAuth{Auth: auth}
	}
	dialer := &net.Dialer{Timeout: 10 * time.Second}
	conn, err := tls.DialWithDialer(dialer, "tcp", addr, &tls.Config{ServerName: host, MinVersion: tls.VersionTLS12})
	if err != nil {
		return smtpSendResult{}, err
	}
	client, err := smtp.NewClient(&idleConn{Conn: conn, d: smtpSessionTimeout}, host)
	if err != nil {
		_ = conn.Close()
		return smtpSendResult{}, err
	}
	defer client.Close()
	return sendSMTPMessage(client, auth, from, recipients, mimeBytes)
}

func sendSMTPStartTLS(addr, host string, auth smtp.Auth, from string, recipients []string, mimeBytes []byte) (smtpSendResult, error) {
	conn, err := net.DialTimeout("tcp", addr, 10*time.Second)
	if err != nil {
		return smtpSendResult{}, err
	}
	client, err := smtp.NewClient(&idleConn{Conn: conn, d: smtpSessionTimeout}, host)
	if err != nil {
		_ = conn.Close()
		return smtpSendResult{}, err
	}
	defer client.Close()
	if ok, _ := client.Extension("STARTTLS"); !ok {
		return smtpSendResult{}, errors.New("smtp server does not support STARTTLS")
	}
	if err := client.StartTLS(&tls.Config{ServerName: host, MinVersion: tls.VersionTLS12}); err != nil {
		return smtpSendResult{}, err
	}
	return sendSMTPMessage(client, auth, from, recipients, mimeBytes)
}

func sendSMTPMessage(client *smtp.Client, auth smtp.Auth, from string, recipients []string, mimeBytes []byte) (smtpSendResult, error) {
	result := smtpSendResult{}
	if auth != nil {
		if err := client.Auth(auth); err != nil {
			return result, err
		}
	}
	if err := client.Mail(from); err != nil {
		return result, err
	}
	// 一个收件人被拒（拼错的地址、对方域 550）不能拖垮整封信：跳过 5xx 的收件人，
	// 一个都没接受才算失败。已经有人被接受（250）之后出现的临时性 4xx 也不能让整封
	// 变成「可重试」—— 重发会让已经收信的人再收一封。这类地址记进 Rejected，信照发，
	// 但对账时能看到哪几个地址这次没送到。
	accepted := 0
	var firstErr error
	reject := func(rcpt string, err error) {
		if result.Rejected == nil {
			result.Rejected = map[string]string{}
		}
		result.Rejected[rcpt] = err.Error()
		if firstErr == nil {
			firstErr = err
		}
	}
	for _, rcpt := range recipients {
		if err := client.Rcpt(rcpt); err != nil {
			var smtpErr *textproto.Error
			permanent := errors.As(err, &smtpErr) && smtpErr.Code >= 500 && smtpErr.Code < 600
			if permanent {
				reject(rcpt, err)
				continue
			}
			if accepted > 0 {
				// 仍记入 Rejected（本次未送达），同时标 Deferred，队列据此只为这些地址重试。
				reject(rcpt, err)
				if result.Deferred == nil {
					result.Deferred = map[string]string{}
				}
				result.Deferred[rcpt] = err.Error()
				continue
			}
			return result, err
		}
		accepted++
	}
	if accepted == 0 {
		if firstErr != nil {
			return result, firstErr
		}
		return result, errors.New("smtp: no recipient accepted")
	}
	wc, err := client.Data()
	if err != nil {
		return result, err
	}
	if _, err := wc.Write(mimeBytes); err != nil {
		// Write 中途失败时仍要 Close：它会补发 DATA 结束符并读取服务器的最终应答。
		// 只有拿到明确的 SMTP 拒绝应答才能确认未投递；否则按结果未知处理，避免重复投递。
		closeErr := wc.Close()
		var smtpErr *textproto.Error
		if errors.As(closeErr, &smtpErr) {
			return result, closeErr
		}
		return result, fmt.Errorf("%w: %v", errDeliveryUnknown, err)
	}
	if err := wc.Close(); err != nil {
		// 明确的 SMTP 应答仍按状态码分类：4xx 重试、5xx 永久失败。
		// 只有没收到应答的传输错误才无法确定对方是否已收信。
		var smtpErr *textproto.Error
		if errors.As(err, &smtpErr) {
			return result, err
		}
		return result, fmt.Errorf("%w: %v", errDeliveryUnknown, err)
	}
	// 走到这里服务器已经返回 250，邮件确定被接受。QUIT 只是礼貌收尾：
	// 把它的错误当成发送失败会让上层重试，收件人收到两封一样的信。
	_ = client.Quit()
	return result, nil
}

func htmlEscape(s string) string {
	s = strings.ReplaceAll(s, "&", "&amp;")
	s = strings.ReplaceAll(s, "<", "&lt;")
	s = strings.ReplaceAll(s, ">", "&gt;")
	s = strings.ReplaceAll(s, "\n", "<br>")
	return s
}
