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
	"unicode/utf8"

	"golang.org/x/text/unicode/bidi"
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

var mimeHeaderBreaks = strings.NewReplacer("\r", " ", "\n", " ")

func BuildMIME(m MIMEMessage) ([]byte, error) {
	return buildMIME(m, nil)
}

// 仅在重建草稿和已发送原文时传入密送地址，直接写入同一个缓冲区。
// SMTP 和收件人副本始终走 BuildMIME，不能从 m.BCC 写出密送头。
func buildPrivateMIME(m MIMEMessage) ([]byte, error) {
	return buildMIME(m, dedupeEmails(m.BCC))
}

func buildMIME(m MIMEMessage, privateBCC []string) ([]byte, error) {
	var buf bytes.Buffer
	// 大附件逐行编码时，Buffer 翻倍扩容会反复复制已写入的内容。只按实际负载预留，
	// 封顶仅限制预分配，不影响原文重建，也不代替附件解码和发送大小校验。
	payload := base64WrappedLength(int64(len(m.Text))) + base64WrappedLength(int64(len(m.HTML)))
	for i := range m.Attachments {
		att := &m.Attachments[i]
		size := len(att.decodedContent)
		if !att.contentDecoded {
			size = base64.StdEncoding.DecodedLen(len(strings.TrimSpace(att.ContentBase64)))
		}
		payload += base64WrappedLength(int64(size))
	}
	if payload >= 32<<10 {
		buf.Grow(int(min(payload+8192+int64(len(m.Attachments))*512, postfixMessageSizeLimit)))
	}
	if err := writeMIME(&buf, m, privateBCC, &mimePartWriter{}); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// mimeWireSize measures the same headers and multipart framing as BuildMIME.
// Body and attachment lengths are counted directly after base64 line wrapping.
func mimeWireSize(m MIMEMessage) (int64, error) {
	var framing bytes.Buffer
	parts := mimePartWriter{sizeOnly: true}
	if err := writeMIME(&framing, m, nil, &parts); err != nil {
		return 0, err
	}
	return int64(framing.Len()) + parts.payloadSize, nil
}

type mimePartWriter struct {
	block       base64LineWriter
	sizeOnly    bool
	payloadSize int64
}

func (p *mimePartWriter) writeText(dst io.Writer, body string) error {
	if p.sizeOnly {
		// Empty parts still write a CRLF.
		p.payloadSize += max(2, base64WrappedLength(int64(len(body))))
		return nil
	}
	return p.block.write(dst, strings.NewReader(body))
}

func (p *mimePartWriter) writeBytes(dst io.Writer, data []byte) error {
	if p.sizeOnly {
		p.payloadSize += max(2, base64WrappedLength(int64(len(data))))
		return nil
	}
	return p.block.write(dst, bytes.NewReader(data))
}

func writeMIME(buf *bytes.Buffer, m MIMEMessage, privateBCC []string, payload *mimePartWriter) error {
	writeHeader := func(k, v string) {
		if strings.TrimSpace(v) == "" {
			return
		}
		// Defence in depth: recipients are validated upstream by dedupeEmails, but a
		// header value that still carries CR or LF would split into extra headers.
		// Folding whitespace is not produced here, so any such byte is an injection.
		v = mimeHeaderBreaks.Replace(v)
		writeFoldedMIMEHeader(buf, k, v)
	}
	writeHeader("Bcc", strings.Join(privateBCC, ", "))
	writeHeader("From", formatAddressHeader(m.FromName, m.From))
	writeHeader("Reply-To", m.ReplyTo)
	writeHeader("To", strings.Join(m.To, ", "))
	writeHeader("Cc", strings.Join(m.CC, ", "))
	if len(m.To) == 0 && len(m.CC) == 0 && len(m.BCC) > 0 {
		// 只有密送时也必须有一个收件人头，否则不少中继/过滤器会直接判无效或加分。
		writeHeader("To", "undisclosed-recipients:;")
	}
	writeHeader("Subject", encodeMIMESubject(m.Subject))
	writeHeader("Message-ID", m.MessageID)
	writeHeader("In-Reply-To", m.InReplyTo)
	writeHeader("References", m.References)
	writeHeader("Date", m.Date.Format(time.RFC1123Z))
	writeHeader("MIME-Version", "1.0")

	mixed := multipart.NewWriter(buf)
	writeHeader("Content-Type", `multipart/mixed; boundary="`+mixed.Boundary()+`"`)
	buf.WriteString("\r\n")

	// 内嵌图必须与正文同处一个 multipart/related 并带 Content-ID，客户端才
	// 认得出 cid: 引用。重建 raw（保存草稿、刷新 Sent 副本、原件缺失重建）
	// 以前把这些部件当普通附件平铺在 multipart/mixed 里，IMAP 客户端打开
	// 草稿/已发送副本时内嵌图全是碎图。
	// 同一封信的各部件顺序写入，复用编码缓冲区。每个附件的头只规范化一次。
	parts := make([]mimeAttachmentPart, len(m.Attachments))
	hasInline := false
	for i := range m.Attachments {
		att := &m.Attachments[i]
		parts[i] = mimeAttachmentPart{input: att, contentType: safeOutboundAttachmentContentType(att.ContentType), cid: contentIDHeaderValue(att.ContentID)}
		hasInline = hasInline || parts[i].inline()
	}
	var related *multipart.Writer
	altParent := mixed
	if hasInline {
		relBoundary := multipart.NewWriter(io.Discard).Boundary()
		relPart, err := mixed.CreatePart(textprotoMIMEHeader(map[string]string{
			"Content-Type": `multipart/related; type="multipart/alternative"; boundary="` + relBoundary + `"`,
		}))
		if err != nil {
			return err
		}
		related = multipart.NewWriter(relPart)
		if err := related.SetBoundary(relBoundary); err != nil {
			return err
		}
		altParent = related
	}

	altBoundary := multipart.NewWriter(io.Discard).Boundary()
	altMixedHeader := textprotoMIMEHeader(map[string]string{"Content-Type": `multipart/alternative; boundary="` + altBoundary + `"`})
	altMixedPart, err := altParent.CreatePart(altMixedHeader)
	if err != nil {
		return err
	}
	alt := multipart.NewWriter(altMixedPart)
	if err := alt.SetBoundary(altBoundary); err != nil {
		return err
	}
	textHeader := textprotoMIMEHeader(map[string]string{"Content-Type": `text/plain; charset="utf-8"`, "Content-Transfer-Encoding": "base64"})
	textPart, err := alt.CreatePart(textHeader)
	if err != nil {
		return err
	}
	if err := payload.writeText(textPart, m.Text); err != nil {
		return err
	}
	htmlHeader := textprotoMIMEHeader(map[string]string{"Content-Type": `text/html; charset="utf-8"`, "Content-Transfer-Encoding": "base64"})
	htmlPart, err := alt.CreatePart(htmlHeader)
	if err != nil {
		return err
	}
	if err := payload.writeText(htmlPart, m.HTML); err != nil {
		return err
	}
	if err := alt.Close(); err != nil {
		return err
	}
	if related != nil {
		for _, part := range parts {
			if part.inline() {
				if err := part.write(related, payload); err != nil {
					return err
				}
			}
		}
		if err := related.Close(); err != nil {
			return err
		}
	}
	for _, part := range parts {
		if !part.inline() {
			if err := part.write(mixed, payload); err != nil {
				return err
			}
		}
	}
	if err := mixed.Close(); err != nil {
		return err
	}
	return nil
}

// WordEncoder 原样返回可打印 ASCII。连续长串没有可折行的空格，
// 直接折行又会改变主题。用相邻编码词保留原文，包括折行处的空白。
func encodeMIMESubject(subject string) string {
	encoded := mime.QEncoding.Encode("utf-8", subject)
	if encoded != subject || strings.TrimSpace(subject) == "" {
		return encoded
	}
	// 解折时解析器会把折行处的连续空格和制表符合并为一个空格。
	// 字面量编码词也需保护，否则收件方会把主题里的示例再次解码。
	lineLen := len("Subject: ") + len(subject)
	fragileSpace := lineLen > 78 && (strings.Contains(subject, "  ") || strings.ContainsRune(subject, '\t'))
	if lineLen <= 998 && !fragileSpace && !strings.Contains(subject, "=?") && strings.TrimSpace(subject) == subject {
		return encoded
	}
	// 只剩 ASCII，每 45 字节对应 60 个 Base64 字符，加上包装仍在 75 字符以内。
	var out strings.Builder
	for len(subject) > 0 {
		n := min(45, len(subject))
		if out.Len() > 0 {
			out.WriteByte(' ')
		}
		out.WriteString("=?utf-8?B?")
		out.WriteString(base64.StdEncoding.EncodeToString([]byte(subject[:n])))
		out.WriteString("?=")
		subject = subject[n:]
	}
	return out.String()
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

type mimeAttachmentPart struct {
	input            *AttachmentInput
	contentType, cid string
}

// 有 Content-ID 的纯文本和 HTML 附件仍须保留 attachment，避免被解析为正文。
func (p mimeAttachmentPart) inline() bool {
	return p.cid != "" && p.contentType != "text/plain" && p.contentType != "text/html"
}

func (p mimeAttachmentPart) write(w *multipart.Writer, payload *mimePartWriter) error {
	att := p.input
	data, err := att.contentBytes()
	if err != nil {
		return err
	}
	contentType := p.contentType
	filename := strings.TrimSpace(att.Filename)
	if filename == "" {
		filename = "attachment"
	}
	disposition := "attachment"
	headers := map[string]string{
		"Content-Type":              contentType + ";" + mimeFilenameParameter("name", filename),
		"Content-Transfer-Encoding": "base64",
	}
	if p.inline() {
		disposition = "inline"
	}
	if cid := p.cid; cid != "" {
		headers["Content-ID"] = "<" + cid + ">"
	}
	headers["Content-Disposition"] = disposition + ";" + mimeFilenameParameter("filename", filename)
	part, err := w.CreatePart(textprotoMIMEHeader(headers))
	if err != nil {
		return err
	}
	return payload.writeBytes(part, data)
}

// mimeFilenameParameter folds at parameter boundaries and uses RFC 2231
// continuations for long values. Each encoded segment ends at a rune boundary.
func mimeFilenameParameter(name, filename string) string {
	const lineLimit = 78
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
	// Allow for indentation, parameter name, equals sign, quotes and semicolon.
	ascii = truncateAttachmentFilename(ascii, lineLimit-len(name)-5)
	var out strings.Builder
	fmt.Fprintf(&out, "\r\n %s=\"%s\";", name, ascii)
	encoded := rfc5987Escape(filename)
	prefix := "\r\n " + name + "*=UTF-8''"
	if len(prefix)-2+len(encoded) <= lineLimit {
		out.WriteString(prefix)
		out.WriteString(encoded)
		return out.String()
	}
	for segment := 0; len(filename) > 0; segment++ {
		prefix := fmt.Sprintf(" %s*%d*=", name, segment)
		if segment == 0 {
			prefix += "UTF-8''"
		}
		out.WriteString("\r\n")
		out.WriteString(prefix)
		room := lineLimit - len(prefix) - 1 // Reserve space for the semicolon.
		for len(filename) > 0 {
			_, n := utf8.DecodeRuneInString(filename)
			encodedRune := rfc5987Escape(filename[:n])
			if len(encodedRune) > room {
				break
			}
			out.WriteString(encodedRune)
			room -= len(encodedRune)
			filename = filename[n:]
		}
		if len(filename) > 0 {
			out.WriteByte(';')
		}
	}
	return out.String()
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
	var result bytes.Buffer
	writeFoldedMIMEHeader(&result, "Bcc", strings.Join(bcc, ", "))
	result.Write(raw)
	return result.Bytes()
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

// 每 57 字节正好编码为 76 列。用固定大小的块读取，避免 strings.Reader.WriteTo
// 把整段正文转成 []byte，并把多行及其 CRLF 合并为一次 multipart 写入。
const mimeLinesPerBlock = 8

type base64LineWriter struct {
	raw     [57 * mimeLinesPerBlock]byte
	wrapped [78 * mimeLinesPerBlock]byte
}

func writeBase64(w io.Writer, r io.Reader) error {
	var block base64LineWriter
	return block.write(w, r)
}

func (block *base64LineWriter) write(w io.Writer, r io.Reader) error {
	empty := true
	for {
		n := 0
		for n < len(block.raw) {
			read, err := r.Read(block.raw[n:])
			n += read
			if err == io.EOF {
				break
			}
			if err != nil {
				return err
			}
		}
		if n == 0 && !empty {
			return nil
		}
		end := 0
		for start := 0; start < n; start += 57 {
			line := block.raw[start:min(start+57, n)]
			base64.StdEncoding.Encode(block.wrapped[end:], line)
			end += base64.StdEncoding.EncodedLen(len(line))
			block.wrapped[end], block.wrapped[end+1] = '\r', '\n'
			end += 2
		}
		if n == 0 {
			end = copy(block.wrapped[:], "\r\n")
		}
		written, writeErr := w.Write(block.wrapped[:end])
		if writeErr != nil {
			return writeErr
		}
		if written != end {
			return io.ErrShortWrite
		}
		if n < len(block.raw) {
			return nil
		}
		empty = false
	}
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
	host, tlsConfig := smtpRelayConfig(cfg)
	addr := net.JoinHostPort(host, cfg.SMTPPort)
	var auth smtp.Auth
	if cfg.SMTPUsername != "" {
		auth = smtp.PlainAuth("", cfg.SMTPUsername, cfg.SMTPPassword, host)
	}
	if cfg.SMTPRequireTLS && cfg.SMTPPort == "465" {
		return sendSMTPImplicitTLS(addr, host, tlsConfig, auth, from, recipients, mimeBytes)
	}
	return sendSMTPWithSTARTTLS(addr, host, tlsConfig, cfg.SMTPRequireTLS, auth, from, recipients, mimeBytes)
}

// net/smtp 的客户端与 PlainAuth 必须使用相同的中继主机名。回环投递时
// PublicHostname 只用于证书验证和 SNI，隐式 TLS 和 STARTTLS 共用此配置。
func smtpRelayConfig(cfg Config) (string, *tls.Config) {
	host := strings.TrimSpace(cfg.SMTPHost)
	if strings.HasPrefix(host, "[") && strings.HasSuffix(host, "]") && net.ParseIP(host[1:len(host)-1]) != nil {
		host = host[1 : len(host)-1]
	}
	tlsName := host
	if isLoopbackSMTPHost(host) && strings.TrimSpace(cfg.PublicHostname) != "" {
		tlsName = strings.TrimSpace(cfg.PublicHostname)
	}
	return host, &tls.Config{ServerName: tlsName, MinVersion: tls.VersionTLS12}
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
	return sendSMTPWithSTARTTLS(addr, host, &tls.Config{ServerName: host, MinVersion: tls.VersionTLS12}, false, auth, from, recipients, mimeBytes)
}

func sendSMTPWithSTARTTLS(addr, host string, tlsConfig *tls.Config, requireTLS bool, auth smtp.Auth, from string, recipients []string, mimeBytes []byte) (smtpSendResult, error) {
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
		if err := client.StartTLS(tlsConfig); err != nil {
			return smtpSendResult{}, err
		}
	} else if requireTLS {
		return smtpSendResult{}, errors.New("smtp server does not support STARTTLS")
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

func sendSMTPImplicitTLS(addr, host string, tlsConfig *tls.Config, auth smtp.Auth, from string, recipients []string, mimeBytes []byte) (smtpSendResult, error) {
	if auth != nil {
		auth = implicitTLSAuth{Auth: auth}
	}
	dialer := &net.Dialer{Timeout: 10 * time.Second}
	conn, err := tls.DialWithDialer(dialer, "tcp", addr, tlsConfig)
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

// plainMailHTML 仅用于没有富文本的邮件。保留 p/br 结构供引用折叠和不支持
// CSS 的客户端使用。pre-wrap 会把残留的 CR 也显示为换行，须先统一行尾。
func plainMailHTML(text string) string {
	if text == "" {
		return "<p></p>"
	}
	if strings.Contains(text, "\r") {
		text = strings.ReplaceAll(text, "\r\n", "\n")
		text = strings.ReplaceAll(text, "\r", "\n")
	}
	// plaintext 让每个换行后的段落独立排版。只支持 dir 的客户端及再次
	// 清洗过的邮件用首个强方向字符兜底（清洗策略不保留 dir=auto）。
	dir := plainMailDirection(text)
	const layout = "margin:0;line-height:1.65;white-space:pre-wrap;word-wrap:break-word;overflow-wrap:anywhere;text-align:start;unicode-bidi:plaintext;"
	// 普通正文限制宽屏行长，颜色继承阅读器。对齐的报表用等宽字体并留足列宽。
	typography := "font-family:system-ui,Segoe UI,Arial,sans-serif;font-size:1rem;max-width:72ch"
	if plainMailHasColumns(text) {
		typography = "font-family:ui-monospace,SFMono-Regular,Menlo,Consolas,monospace;font-size:0.9375rem"
	} else if dir == "rtl" {
		typography += ";margin-left:auto"
	}
	return `<p dir="` + dir + `" style="` + layout + typography + `">` + htmlEscape(text) + "</p>"
}

// 连续两行都有制表符分列，或第二列的左边缘或右边缘对齐。忽略段首缩进和行尾空格。
func plainMailHasColumns(text string) bool {
	if !strings.Contains(text, "\t") && !strings.Contains(text, "  ") {
		return false
	}
	prevStart, prevEnd := 0, 0
	for line := range strings.SplitSeq(text, "\n") {
		line = strings.Trim(line, " \t")
		start, end := 0, 0
		if strings.ContainsRune(line, '\t') {
			start = -1
		} else if i := strings.Index(line, "  "); i >= 0 {
			rest := strings.TrimLeft(line[i:], " ")
			field, _, _ := strings.Cut(rest, " ")
			start = utf8.RuneCountInString(line[:len(line)-len(rest)])
			end = start + utf8.RuneCountInString(field)
		}
		if (start != 0 && start == prevStart) || (end != 0 && end == prevEnd) {
			return true
		}
		prevStart, prevEnd = start, end
	}
	return false
}

func plainMailDirection(text string) string {
	for _, r := range text {
		prop, _ := bidi.LookupRune(r)
		switch prop.Class() {
		case bidi.L:
			return "ltr"
		case bidi.R, bidi.AL:
			return "rtl"
		}
	}
	return "ltr"
}
