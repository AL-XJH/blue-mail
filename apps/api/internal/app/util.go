package app

import (
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net"
	"net/http"
	netmail "net/mail"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/microcosm-cc/bluemonday"
)

// isPublicUnicastIP reports whether ip is a globally routable unicast address.
//
// Every outbound-connection guard shares this predicate on purpose: when the
// rules lived in one copy per feature they drifted apart, and the weaker copy
// silently became the SSRF hole.
var blockedOutboundCIDRs = func() []*net.IPNet {
	cidrs := []string{
		"0.0.0.0/8",       // 本网络
		"100.64.0.0/10",   // CGNAT / Tailscale / 阿里云元数据 100.100.100.200
		"192.0.0.0/24",    // IETF 协议分配
		"192.0.2.0/24",    // TEST-NET-1
		"198.18.0.0/15",   // benchmark
		"198.51.100.0/24", // TEST-NET-2
		"203.0.113.0/24",  // TEST-NET-3
		"240.0.0.0/4",     // 保留 + broadcast
		// 内嵌 IPv4 的 IPv6 转换前缀：Go 视为 global unicast，可跳过回环/私网判断（BUG-036）
		"64:ff9b::/96",   // NAT64 well-known
		"64:ff9b:1::/48", // NAT64 local-use
		"2002::/16",      // 6to4
		"2001::/32",      // Teredo
		// r05 BUG-003：IPv4-compatible 与 SIIT 同样内嵌 IPv4，Go 视为 global unicast
		"::/96",           // IPv4-compatible（已废弃）
		"::ffff:0:0:0/96", // SIIT IPv4-translated（注意不是 ::ffff:0:0/96，那是 IPv4-mapped，会误拦所有 IPv4）
		"100::/64",        // discard-only
		"2001:db8::/32",   // 文档地址
		"fec0::/10",       // 已废弃的站点本地地址
	}
	out := make([]*net.IPNet, 0, len(cidrs))
	for _, value := range cidrs {
		_, block, err := net.ParseCIDR(value)
		if err == nil {
			out = append(out, block)
		}
	}
	return out
}()

func isPublicUnicastIP(ip net.IP) bool {
	if ip == nil {
		return false
	}
	for _, block := range blockedOutboundCIDRs {
		if block.Contains(ip) {
			return false
		}
	}
	return ip.IsGlobalUnicast() &&
		!ip.IsLoopback() &&
		!ip.IsPrivate() &&
		!ip.IsLinkLocalUnicast() &&
		!ip.IsLinkLocalMulticast() &&
		!ip.IsMulticast() &&
		!ip.IsUnspecified()
}

// safeAttachmentContentType reduces a stored MIME type to a well-formed media
// type. The value originates from the sender's headers, so it is untrusted;
// parameters are dropped because responses are always sent as a download.
func safeAttachmentContentType(value string) string {
	mediaType, _, err := mime.ParseMediaType(strings.TrimSpace(value))
	if err != nil || mediaType == "" {
		return "application/octet-stream"
	}
	return mediaType
}

// downloadAttachmentContentType 用于下载响应头。R6 BUG-003：发件人可控的
// 活动内容类型不原样回显，避免浏览器在跳过 attachment/nosniff 的场景下按
// 同源页面渲染执行。
func downloadAttachmentContentType(value string) string {
	mediaType := safeAttachmentContentType(value)
	if activeAttachmentContentType(mediaType) {
		return "application/octet-stream"
	}
	return mediaType
}

// attachmentDownloadCSP 让附件即使被当作文档打开也处于无脚本沙箱。
const attachmentDownloadCSP = "sandbox; default-src 'none'"

func activeAttachmentContentType(mediaType string) bool {
	mediaType = strings.ToLower(mediaType)
	switch mediaType {
	case "text/html", "application/xhtml+xml", "image/svg+xml", "text/xml", "application/xml",
		"text/javascript", "application/javascript", "application/ecmascript", "text/ecmascript",
		"application/x-javascript", "text/xsl", "application/xslt+xml", "application/rdf+xml",
		"application/mathml+xml", "text/vtt", "application/pdf+xml":
		return true
	}
	return strings.HasSuffix(mediaType, "+xml")
}

// attachmentDisposition builds a Content-Disposition value that survives
// non-ASCII filenames. The quoted form is kept as an ASCII fallback for old
// clients and the RFC 5987 form carries the real name.
//
// Do not use mime.QEncoding here: RFC 2047 encoded-words are an email header
// construct and browsers render them literally in HTTP responses.
func attachmentDisposition(filename string) string {
	return contentDisposition("attachment", filename)
}

func inlineDisposition(filename string) string {
	return contentDisposition("inline", filename)
}

func contentDisposition(kind, filename string) string {
	filename = strings.TrimSpace(filename)
	if filename == "" {
		filename = "attachment"
	}
	if runes := []rune(filename); len(runes) > 120 {
		filename = string(runes[:120])
	}
	var fallback strings.Builder
	fallback.Grow(len(filename))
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
	return kind + `; filename="` + ascii + `"; filename*=UTF-8''` + rfc5987Escape(filename)
}

// rfc5987Escape percent-encodes everything outside the unreserved set, which is
// always a valid subset of RFC 5987 attr-char.
func rfc5987Escape(value string) string {
	const hexDigits = "0123456789ABCDEF"
	var b strings.Builder
	b.Grow(len(value))
	for i := 0; i < len(value); i++ {
		c := value[i]
		if (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') ||
			c == '-' || c == '.' || c == '_' || c == '~' {
			b.WriteByte(c)
			continue
		}
		b.WriteByte('%')
		b.WriteByte(hexDigits[c>>4])
		b.WriteByte(hexDigits[c&0x0f])
	}
	return b.String()
}

// writeAttachmentHeaders applies the download headers shared by every
// attachment endpoint. nosniff is defence in depth: Content-Disposition already
// prevents rendering, but the media type is attacker-controlled.
func writeAttachmentHeaders(w http.ResponseWriter, contentType, filename string, size int64) {
	w.Header().Set("Content-Type", downloadAttachmentContentType(contentType))
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Content-Security-Policy", attachmentDownloadCSP)
	w.Header().Set("Content-Disposition", attachmentDisposition(filename))
	w.Header().Set("Content-Length", strconv.FormatInt(size, 10))
	// 附件是登录用户私有内容：不要留在共享缓存/浏览器磁盘缓存里。
	// 以前只有 Content-Type/Disposition，前置缓存与「退出登录后从缓存打开」
	// 都缺一条拒绝缓存的依据。
	w.Header().Set("Cache-Control", "private, no-store")
}

// inlineImageContentType reports whether an attachment may be served inline as
// an <img> subresource. SVG is deliberately excluded: it is an XML document
// that can execute script, and opening the URL directly would run it on our
// origin. Only raster formats are safe to render from the app's own origin.
func inlineImageContentType(value string) (string, bool) {
	mediaType := strings.ToLower(safeAttachmentContentType(value))
	switch mediaType {
	case "image/jpeg", "image/png", "image/gif", "image/webp", "image/bmp", "image/avif":
		return mediaType, true
	default:
		return "", false
	}
}

// inlineImageHeaderBytes bounds how much of a file we inspect to prove its real
// format; every format's magic number lives in the first few bytes.
const inlineImageHeaderBytes = 512

// inlineImageDetectedType returns the image type proven by the file's magic
// bytes, restricted to the formats we are willing to serve inline.
func inlineImageDetectedType(header []byte) string {
	switch {
	case bytes.HasPrefix(header, []byte{0x89, 'P', 'N', 'G', 0x0d, 0x0a, 0x1a, 0x0a}):
		return "image/png"
	case len(header) >= 3 && header[0] == 0xff && header[1] == 0xd8 && header[2] == 0xff:
		return "image/jpeg"
	case bytes.HasPrefix(header, []byte("GIF87a")) || bytes.HasPrefix(header, []byte("GIF89a")):
		return "image/gif"
	case len(header) >= 12 && string(header[0:4]) == "RIFF" && string(header[8:12]) == "WEBP":
		return "image/webp"
	case len(header) >= 2 && header[0] == 'B' && header[1] == 'M':
		return "image/bmp"
	case len(header) >= 12 && string(header[4:8]) == "ftyp":
		// ftyp box 的兼容 brand 列表从 offset 16 开始，每项 4 字节；只看
		// box size 覆盖到的完整项，避免把随机正文里的 avif/avis 当成格式证明。
		boxSize := int64(binary.BigEndian.Uint32(header[0:4]))
		if boxSize < 12 {
			return ""
		}
		if boxSize > int64(len(header)) {
			boxSize = int64(len(header))
		}
		if isAVIFBrand(header[8:12]) {
			return "image/avif"
		}
		for offset := int64(16); offset+4 <= boxSize; offset += 4 {
			if isAVIFBrand(header[offset : offset+4]) {
				return "image/avif"
			}
		}
	}
	return ""
}

func isAVIFBrand(brand []byte) bool {
	return len(brand) == 4 && (string(brand) == "avif" || string(brand) == "avis")
}

// inlineImageFileType proves an attachment is really an image before it is
// served inline. ?inline=1 used to trust the Content-Type recorded at import
// time, so HTML/SVG bytes labelled image/png were served with 200 + inline
// disposition; only browser behaviour kept them from rendering as a document.
// The declared type must still be an allowed image type (so an attachment
// declared text/html never qualifies), but the response uses the type proven by
// the bytes — senders that mislabel a real JPEG as image/png keep displaying.
func inlineImageFileType(f *os.File, declared string) (string, bool) {
	header := make([]byte, inlineImageHeaderBytes)
	n, err := f.Read(header)
	if err != nil && !errors.Is(err, io.EOF) {
		return "", false
	}
	// http.ServeContent needs the file rewound to the start.
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return "", false
	}
	return inlineImageDataType(header[:n], declared)
}

// inlineImageDataType 是内存版的同一判定：远端 IMAP 直连模式直接拿到部件字节，
// 没有可回卷的文件句柄。
func inlineImageDataType(data []byte, declared string) (string, bool) {
	if _, ok := inlineImageContentType(declared); !ok {
		return "", false
	}
	header := data
	if len(header) > inlineImageHeaderBytes {
		header = header[:inlineImageHeaderBytes]
	}
	detected := inlineImageDetectedType(header)
	if detected == "" {
		return "", false
	}
	return detected, true
}

func writeInlineImageHeaders(w http.ResponseWriter, contentType, filename string) {
	w.Header().Set("Content-Type", contentType)
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Content-Disposition", inlineDisposition(filename))
	// 即使有人把图片 URL 直接粘到地址栏（inline 响应会被当页面渲染），
	// 也不允许这份附件执行任何脚本或加载任何子资源。
	w.Header().Set("Content-Security-Policy", "default-src 'none'; sandbox")
	w.Header().Set("Cache-Control", "private, no-store")
}

type HTMLPolicy struct{ policy *bluemonday.Policy }

func NewHTMLPolicy() *HTMLPolicy {
	p := bluemonday.UGCPolicy()
	// 内嵌图片引用（cid:…）在入库时必须留着：阅读器会把它映射到附件接口
	// （?inline=1）才能真正显示。以前 UGCPolicy 直接删掉 src，正文永远碎图。
	// 只放行 cid 协议本身，前端仍会把 <a href="cid:…"> 摘掉，不会变成可点链接。
	p.AllowURLSchemeWithCustomPolicy("cid", func(u *url.URL) bool {
		if u == nil || !strings.EqualFold(u.Scheme, "cid") {
			return false
		}
		id := strings.TrimSpace(u.Opaque)
		if id == "" || len(id) > 512 {
			return false
		}
		return !strings.ContainsAny(id, "\r\n	")
	})
	// 有些发信方（尤其是营销/支付通知）直接把图片 base64 塞进 src="data:image/…"。
	// UGCPolicy 默认会删掉非标准协议的 src，正文就只剩一个空 <img>。只放行
	// gif/png/jpeg/webp 的 base64 内联图，且前端 iframe 的 CSP 已经允许 data:。
	p.AllowDataURIImages()
	p.AllowElements("html", "head", "body", "center", "font")
	p.AllowAttrs("style").Globally()
	p.AllowAttrs("class").Matching(bluemonday.SpaceSeparatedTokens).Globally()
	p.AllowAttrs("align", "valign").Matching(bluemonday.Paragraph).Globally()
	p.AllowAttrs("width", "height").Matching(bluemonday.NumberOrPercent).Globally()
	p.AllowAttrs("bgcolor", "color").Matching(regexp.MustCompile(`(?i)^#[0-9a-f]{3,8}$|^[a-z][a-z0-9 -]{0,31}$`)).Globally()
	p.AllowAttrs("border", "cellpadding", "cellspacing").Matching(bluemonday.Number).OnElements("table")
	p.AllowStyles("table-layout").MatchingEnum("auto", "fixed").OnElements("table")
	// 表格分隔线和引用竖线常只设置一侧边框，沿用 border 的值过滤规则。
	p.AllowStyles(
		"background", "background-color", "background-image", "border", "border-collapse", "border-color",
		"border-top", "border-top-color", "border-top-style", "border-top-width",
		"border-right", "border-right-color", "border-right-style", "border-right-width",
		"border-bottom", "border-bottom-color", "border-bottom-style", "border-bottom-width",
		"border-left", "border-left-color", "border-left-style", "border-left-width",
		"border-radius", "border-spacing", "border-style", "border-width", "box-shadow", "color", "display",
		"font", "font-family", "font-size", "font-style", "font-weight", "height", "letter-spacing",
		"line-height", "margin", "margin-bottom", "margin-left", "margin-right", "margin-top", "max-width",
		"min-width", "opacity", "padding", "padding-bottom", "padding-left", "padding-right", "padding-top",
		"text-align", "text-decoration", "text-transform", "vertical-align", "white-space", "width",
	).MatchingHandler(safeEmailCSSValue).Globally()
	return &HTMLPolicy{policy: p}
}

func (p *HTMLPolicy) Sanitize(s string) string {
	if p == nil || p.policy == nil {
		// 策略没构造出来时不能原样放行（那是把未过滤的 HTML 直接写进阅读器）；
		// 退到 strict：保留文本、丢掉全部标记。
		return bluemonday.StrictPolicy().Sanitize(s)
	}
	styles, withoutStyles := extractSafeEmailStyles(s)
	clean := p.policy.Sanitize(withoutStyles)
	if len(styles) == 0 {
		return clean
	}
	return strings.Join(styles, "") + clean
}

var emailStyleTagRe = regexp.MustCompile(`(?is)<style\b([^>]*)>(.*?)</style>`)
var htmlNonContentTagRe = regexp.MustCompile(`(?is)<(style|script|head|title|noscript)\b[^>]*>.*?</\s*(style|script|head|title|noscript)\s*>`)

func extractSafeEmailStyles(value string) ([]string, string) {
	styles := []string{}
	withoutStyles := emailStyleTagRe.ReplaceAllStringFunc(value, func(tag string) string {
		match := emailStyleTagRe.FindStringSubmatch(tag)
		if len(match) != 3 {
			return ""
		}
		attrs, css := match[1], strings.TrimSpace(match[2])
		if !safeEmailStyleAttrs(attrs) || !safeEmailCSSBlock(css) {
			return ""
		}
		styles = append(styles, `<style type="text/css">`+css+`</style>`)
		return ""
	})
	return styles, withoutStyles
}

func safeEmailStyleAttrs(attrs string) bool {
	attrs = strings.ToLower(strings.TrimSpace(attrs))
	if attrs == "" {
		return true
	}
	return regexp.MustCompile(`^\s*type\s*=\s*["']?text/css["']?\s*$`).MatchString(attrs)
}

func safeEmailCSSBlock(value string) bool {
	value = strings.ToLower(strings.TrimSpace(value))
	if value == "" || len(value) > 50000 {
		return false
	}
	// CSS 允许反斜杠转义（@\69 mport、u\72 l），只查字面量会被跳过；
	// 邮件 CSS 不需要 @ 规则或转义，直接拒绝这两个字符。
	unsafe := []string{"expression", "javascript:", "vbscript:", "data:", "behavior", "-moz-binding", "@import", "</", "url(", "image-set(", "cross-fade(", "element(", "src(", "attr(", "\\", "@"}
	for _, token := range unsafe {
		if strings.Contains(value, token) {
			return false
		}
	}
	return true
}

func safeEmailCSSValue(value string) bool {
	value = strings.ToLower(strings.TrimSpace(value))
	if value == "" || len(value) > 512 {
		return false
	}
	unsafe := []string{"expression", "javascript:", "vbscript:", "data:", "behavior", "-moz-binding", "@import", "</", "url(", "\\", "@"}
	for _, token := range unsafe {
		if strings.Contains(value, token) {
			return false
		}
	}
	return true
}

func newID(prefix string) string {
	buf := make([]byte, 16)
	_, _ = rand.Read(buf)
	return prefix + "_" + base64.RawURLEncoding.EncodeToString(buf)
}

func randomToken() string {
	buf := make([]byte, 32)
	_, _ = rand.Read(buf)
	return base64.RawURLEncoding.EncodeToString(buf)
}

func hashToken(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

func normalizeDomain(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	s = strings.TrimSuffix(s, ".")
	return s
}

// domainRe mirrors localPartRe for the right-hand side of an address. Without it
// normalizeDomain would let embedded CR/LF through, and every recipient string
// eventually reaches BuildMIME, which writes headers verbatim.
var domainRe = regexp.MustCompile(`^[a-z0-9]([a-z0-9\-]*[a-z0-9])?(\.[a-z0-9]([a-z0-9\-]*[a-z0-9])?)*$`)

// validDomainName 在 domainRe 之外再加 DNS 长度上限：整名不超过 253 字节，
// 每个 label 不超过 63 字节。只靠正则时，超长域名能入库，但永远解析不了。
func validDomainName(name string) bool {
	if name == "" || len(name) > 253 || !domainRe.MatchString(name) {
		return false
	}
	for _, label := range strings.Split(name, ".") {
		if len(label) > 63 {
			return false
		}
	}
	return true
}

var errEmailRewritten = errors.New("邮箱地址包含不允许的字符")

// normalizeEmailStrict 用于创建入口：只容忍去掉首尾空白和转小写。
// normalizeEmail 删掉字符、去掉首尾的点或域名末尾的点都算改写，此时直接拒绝，
// 不悄悄存成另一个地址。登录、查找类入口仍然用宽松的 normalizeEmail。
func normalizeEmailStrict(s string) (string, error) {
	trimmed := strings.ToLower(strings.TrimSpace(s))
	normalized := normalizeEmail(s)
	if normalized != trimmed {
		return "", errEmailRewritten
	}
	return normalized, nil
}

var errInvalidDisplayText = errors.New("包含不允许的控制字符或不可见字符")
var errDisplayTextTooLong = errors.New("内容过长")

// validateDisplayText 校验显示名、签名这类会进入邮件头或界面的文本：拒绝 C0/C1 控制字符
// （allowNewline 为 true 时允许 \n、\r、\t）、Unicode 双向控制符、零宽字符和非法 UTF-8，
// 并按 rune 数限制长度。
func validateDisplayText(s string, maxRunes int, allowNewline bool) error {
	count := 0
	for _, r := range s {
		count++
		switch {
		case r == 0xFFFD:
			return errInvalidDisplayText
		case allowNewline && (r == '\n' || r == '\r' || r == '\t'):
		case r < 0x20 || r == 0x7f || (r >= 0x80 && r <= 0x9f):
			return errInvalidDisplayText
		case r == 0x061C || r == 0x200E || r == 0x200F || (r >= 0x202A && r <= 0x202E) || (r >= 0x2066 && r <= 0x2069):
			return errInvalidDisplayText
		case (r >= 0x200B && r <= 0x200D) || r == 0x2060 || r == 0xFEFF:
			return errInvalidDisplayText
		}
	}
	if maxRunes > 0 && count > maxRunes {
		return errDisplayTextTooLong
	}
	return nil
}

// validRecipientAddress reports whether an already-normalized address is safe to
// place in a mail header.
//
// This deliberately follows normalizeRuleForwardAddress: parse, re-normalize, then
// require the parse to agree with the normalized form. Any address that survives a
// round-trip through net/mail cannot contain a bare CR or LF.
func validRecipientAddress(email string) bool {
	if email == "" || len(email) > 320 {
		return false
	}
	if strings.ContainsAny(email, "\r\n") {
		return false
	}
	local, domain, ok := strings.Cut(email, "@")
	if !ok || local == "" || domain == "" {
		return false
	}
	if !validDomainName(domain) {
		return false
	}
	parsed, err := netmail.ParseAddress(email)
	return err == nil && strings.EqualFold(parsed.Address, email)
}

var localPartRe = regexp.MustCompile(`[^a-z0-9._%+\-]`)

func normalizeLocalPart(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	s = localPartRe.ReplaceAllString(s, "")
	s = strings.Trim(s, ".")
	return s
}

func normalizeEmail(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	if !strings.Contains(s, "@") {
		return s
	}
	parts := strings.SplitN(s, "@", 2)
	return normalizeLocalPart(parts[0]) + "@" + normalizeDomain(parts[1])
}

// normalizeRecipientAddress prepares an envelope recipient for delivery.
//
// Only the domain is normalized. normalizeEmail strips every character outside
// [a-z0-9._%+-] from the local part, which is right for our own mailbox names but
// silently redirects mail addressed to an external person: o'brien@example.com
// became obrien@example.com, and `"john doe"@example.com` lost its quoting.
// RFC 5322 local parts are case and syntax sensitive, so the envelope keeps them
// exactly as the sender wrote them.
func normalizeRecipientAddress(s string) string {
	s = strings.TrimSpace(s)
	for len(s) >= 2 && strings.HasPrefix(s, "<") && strings.HasSuffix(s, ">") {
		s = strings.TrimSpace(s[1 : len(s)-1])
	}
	s = strings.TrimSpace(strings.ReplaceAll(strings.ReplaceAll(s, "\r", ""), "\n", ""))
	at := strings.LastIndex(s, "@")
	if at <= 0 || at == len(s)-1 {
		return s
	}
	return s[:at] + "@" + normalizeDomain(s[at+1:])
}

// dedupeRecipientAddresses validates and de-duplicates envelope recipients while
// keeping external local parts intact. Duplicates are detected case-insensitively
// because every real MTA treats the pair as the same mailbox.
func dedupeRecipientAddresses(items []string) []string {
	out, _ := dedupeRecipientAddressesWithDropped(items)
	return out
}

// combineRecipientAddresses keeps header groups intact while counting each
// envelope address once, using the same normalization as the delivery paths.
func combineRecipientAddresses(groups ...[]string) []string {
	var items []string
	for _, group := range groups {
		items = append(items, group...)
	}
	return dedupeRecipientAddresses(items)
}

// dedupeRecipientAddressesWithDropped is the strict form for callers that must
// not silently lose recipients: the second return value lists the entries that
// failed validation.
func dedupeRecipientAddressesWithDropped(items []string) ([]string, []string) {
	seen := map[string]bool{}
	out := make([]string, 0, len(items))
	var dropped []string
	for _, item := range items {
		if strings.TrimSpace(item) == "" {
			continue
		}
		email := normalizeRecipientAddress(recipientAddress(item))
		if !validRecipientAddress(email) {
			dropped = append(dropped, strings.TrimSpace(item))
			continue
		}
		key := strings.ToLower(email)
		if seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, email)
	}
	return out, dropped
}

var errInvalidRecipient = errors.New("invalid recipient address")

// dedupeRecipientAddressesStrict rejects the whole request when any supplied
// address is invalid. The handler can then tell the sender exactly which entry
// was refused instead of delivering the message to the remaining recipients.
func dedupeRecipientAddressesStrict(items []string) ([]string, error) {
	out, dropped := dedupeRecipientAddressesWithDropped(items)
	if len(dropped) > 0 {
		return nil, fmt.Errorf("%w: %s", errInvalidRecipient, strings.Join(dropped, ", "))
	}
	return out, nil
}

// recipientAddress turns a header-style recipient ("Support" <support@example.com>)
// into the bare address. The webmail To field is free text and Reply-To headers are
// stored verbatim, so both can carry a display name; normalizing the whole string
// used to mangle it into an invalid address and silently drop the recipient.
func recipientAddress(item string) string {
	parsed, err := netmail.ParseAddress(strings.TrimSpace(item))
	if err == nil && parsed.Address != "" {
		return parsed.Address
	}
	return item
}

// dedupeEmails normalizes, validates and de-duplicates recipient addresses.
//
// 收件人地址一律走 dedupeRecipientAddresses：只归一化域、保留 local part 原样。
// 旧实现对整串跑 normalizeEmail，会把 `o'brien@example.com` 改成
// `obrien@example.com`（投给另一个人），`"john doe"@example.com` 直接变非法
// 被丢弃。内部邮箱的 local part 本来就是 [a-z0-9._%+-]，本地投递侧另有
// normalizeEmail 兜底；外域必须按 RFC 5322 原样保留。
func dedupeEmails(items []string) []string {
	return dedupeRecipientAddresses(items)
}

func jsonEncode(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}

func jsonDecodeSlice(s string) []string {
	switch s {
	case "", "null":
		return nil
	case "[]":
		return []string{}
	}
	// Decode short, unescaped single-recipient rows without copying the address.
	// Limit the scan and the input retained by the returned substring.
	if n := len(s); n >= 5 && n <= 324 && s[:2] == `["` && s[n-2:] == `"]` {
		plain := true
		for i := 2; i < n-2; i++ {
			if c := s[i]; c < ' ' || c >= 0x7f || c == '"' || c == '\\' {
				plain = false
				break
			}
		}
		if plain {
			return []string{s[2 : n-2]}
		}
	}
	var out []string
	// Compact recipient lists can reserve their slice without interpreting JSON.
	// Escapes may skew the hint; the full decoder still determines every value.
	if len(s) >= 256 && s[:2] == "[\"" {
		count := strings.Count(s[:min(len(s), 16<<10)], "\",\"") + 1
		if count >= 16 && count <= 256 {
			out = make([]string, 0, count)
		}
	}
	if err := json.Unmarshal([]byte(s), &out); err != nil {
		return nil
	}
	return out
}

func respondJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}

func respondError(w http.ResponseWriter, status int, msg string) {
	respondJSON(w, status, map[string]any{"error": msg})
}

const maxJSONRequestBodyBytes int64 = 64 << 20

// 认证类请求体只有邮箱、口令、验证码这类短字段。默认 64MB 会让匿名
// 请求（登录/注册/2FA）用超大 body 把内存打满，这类端点单独收窄。
const maxAuthRequestBodyBytes int64 = 16 << 10

func decodeJSON(r *http.Request, dst any) error {
	return decodeJSONWithLimit(r, dst, maxJSONRequestBodyBytes)
}

func decodeAuthJSON(r *http.Request, dst any) error {
	return decodeJSONWithLimit(r, dst, maxAuthRequestBodyBytes)
}

func decodeJSONWithLimit(r *http.Request, dst any, limit int64) error {
	defer r.Body.Close()
	body := http.MaxBytesReader(nil, r.Body, limit)
	dec := json.NewDecoder(body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		// 不把 encoding/json 原文（含 Go 结构体名、字段类型）回显给客户端（BUG-004/034）。
		// 超限错误原样返回，调用方仍可据此回 413。
		var syntaxErr *json.SyntaxError
		var typeErr *json.UnmarshalTypeError
		switch {
		case errors.As(err, &typeErr):
			if typeErr.Field != "" {
				return fmt.Errorf("invalid request body: field %s has wrong type", typeErr.Field)
			}
			return errors.New("invalid request body")
		case errors.As(err, &syntaxErr), err.Error() == "unexpected EOF":
			return errors.New("invalid request body")
		case strings.HasPrefix(err.Error(), "json: unknown field "):
			// 与类型错误统一成固定格式，不透传解码器原文（r10 BUG-001）。
			return fmt.Errorf("invalid request body: unknown field %s", strings.Trim(strings.TrimPrefix(err.Error(), "json: unknown field "), `"`))
		}
		return err
	}
	// Decode stops after the first value. Include buffered and unread bytes in
	// the same size limit without allocating for a second JSON document.
	tail := io.MultiReader(dec.Buffered(), body)
	var buf [1024]byte
	for {
		n, err := tail.Read(buf[:])
		for _, b := range buf[:n] {
			switch b {
			case ' ', '\t', '\n', '\r':
			default:
				return errors.New("invalid request body")
			}
		}
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
	}
}

func boolInt(v bool) int {
	if v {
		return 1
	}
	return 0
}

func intBool(v int) bool { return v != 0 }

func nullableString(v string) any {
	if strings.TrimSpace(v) == "" {
		return nil
	}
	return v
}

func parseTime(v string) time.Time {
	t, _ := time.Parse(time.RFC3339Nano, v)
	return t
}

// messageTimestampLayout 是 messages 里时间列的存储格式。
//
// 必须是定宽（小数固定 9 位）：分页游标、after/before 过滤都拿 received_at 做
// 字符串（行值）比较，而 time.RFC3339Nano 会裁掉尾部零，`.12Z` 的字典序排在
// `.1Z` 之前——与时间顺序相反，翻页会跳过或重复邮件。
const messageTimestampLayout = "2006-01-02T15:04:05.000000000Z"

func messageTimestamp(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.UTC().Format(messageTimestampLayout)
}

// queueTimestamp 用于 send_queue 的排期/租约列（next_attempt_at、created_at、
// updated_at、lease_until、delivered_at）和 webhook/telegram 通知 outbox 的
// next_attempt_at。这些列都是 VARCHAR 文本，worker 的到期谓词
// （next_attempt_at<=?、lease_until<=?）以及 idx_send_queue_due 这类索引范围扫描
// 都按字符串字典序比较，所以写入方必须统一用这个定宽布局。
// time.RFC3339Nano 会裁掉尾部零：同一秒内 "...45Z" 的字典序排在 "...45.5Z"
// 之后，窗口内到期判断和 ORDER BY 的顺序都会和时间顺序相反。
func queueTimestamp(t time.Time) string {
	return messageTimestamp(t)
}

func nullableTime(v sql.NullString) *time.Time {
	if !v.Valid || v.String == "" {
		return nil
	}
	t := parseTime(v.String)
	// parseTime 吞错返回零值：库里存了非 RFC3339 的字符串时不能当成 0001-01-01
	// 这个「真实时间」往外吐，那会变成「从未过期」「排在所有记录之前」。
	if t.IsZero() {
		return nil
	}
	return &t
}

const messageSnippetLimit = 160

func snippetFrom(text, html string) string {
	if strings.TrimSpace(text) == "" {
		// Match the reader's paragraph, list, cell and image-alt boundaries.
		// A preview should show link text without expanding the destination.
		text = mailHTMLText(html, false)
	}
	const limit = messageSnippetLimit
	preview := make([]rune, 0, limit)
	for word := range strings.FieldsSeq(text) {
		// Newsletter preheaders often pad with alternating nonbreaking spaces
		// and invisible characters. Keep joiners inside words and emoji intact.
		if strings.Trim(word, "\u034f\u200b\u200c\u200d\u2060\ufeff") == "" {
			continue
		}
		if len(preview) > 0 {
			if len(preview) >= limit-1 {
				return string(preview) + "…"
			}
			preview = append(preview, ' ')
		}
		for _, r := range word {
			if len(preview) == limit {
				return string(preview) + "…"
			}
			preview = append(preview, r)
		}
	}
	return string(preview)
}

func stripTags(s string) string {
	s = htmlNonContentTagRe.ReplaceAllString(s, " ")
	var b strings.Builder
	inTag := false
	for _, r := range s {
		switch r {
		case '<':
			inTag = true
		case '>':
			inTag = false
		default:
			if !inTag {
				if unicode.IsSpace(r) {
					b.WriteRune(' ')
				} else {
					b.WriteRune(r)
				}
			}
		}
	}
	return strings.Join(strings.Fields(b.String()), " ")
}

// badRequest 只用于请求内容导致的校验错误。数据库、网络等内部错误不能交给
// 它，否则会被错误地报成 400 并把内部错误文本原样返回给调用方；内部错误
// 应使用 respondInternalError。
func badRequest(w http.ResponseWriter, err error) {
	msg := "bad request"
	if err != nil {
		msg = err.Error()
	}
	respondError(w, http.StatusBadRequest, msg)
}

func (a *App) respondInternalError(w http.ResponseWriter, err error) {
	a.log.Error("request failed", "error", err)
	respondError(w, http.StatusInternalServerError, "internal server error")
}

func requireString(name, value string) error {
	if strings.TrimSpace(value) == "" {
		return fmt.Errorf("%s is required", name)
	}
	return nil
}

var errNotFound = errors.New("not found")

// maxPasswordBytes is bcrypt's hard input limit. golang.org/x/crypto returns
// ErrPasswordTooLong beyond it, which callers would otherwise surface as a 500.
const maxPasswordBytes = 72

// validatePasswordLength enforces both bounds in one place.
//
// The lower bound counts bytes rather than runes to stay consistent with what bcrypt
// consumes; the message says characters because that is what a user can act on.
//
// 决策2：长度 10..72 字节（清单写的上限是 128，但 bcrypt 只接受 72 字节，取更严的 72），
// 至少 1 个字母和 1 个数字，拒绝常见弱口令。与账户 localpart 的相似度检查见
// validatePasswordForAccount。
func validatePasswordLength(password string) error {
	if len(password) < minPasswordBytes {
		return fmt.Errorf("密码至少需要 %d 个字符", minPasswordBytes)
	}
	if len(password) > maxPasswordBytes {
		return fmt.Errorf("密码过长，最多 %d 字节（一个中文字符约占 3 字节）", maxPasswordBytes)
	}
	return validatePasswordStrength(password)
}

const minPasswordBytes = 10

// validatePasswordForAccount 是所有设置/修改密码入口的统一校验：基础规则之外，
// 还拒绝与邮箱 localpart 相同或高度相似的密码（大小写不敏感、只比较字母数字）。
func validatePasswordForAccount(password, email string) error {
	if err := validatePasswordLength(password); err != nil {
		return err
	}
	local := email
	if at := strings.LastIndex(local, "@"); at >= 0 {
		local = local[:at]
	}
	if passwordResemblesLocalPart(password, local) {
		return errors.New("密码不能与邮箱前缀相同或过于相似")
	}
	return nil
}

func alnumLower(value string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(value) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
		}
	}
	return b.String()
}

// passwordResemblesLocalPart：规范化后相等、互相包含（localpart ≥4 时），
// 或去掉 localpart 后只剩纯数字/很短的后缀（如 alice2024!!）都视为高度相似。
func passwordResemblesLocalPart(password, localPart string) bool {
	p, l := alnumLower(password), alnumLower(localPart)
	if l == "" || p == "" {
		return false
	}
	if p == l {
		return true
	}
	if len(l) >= 4 && (strings.Contains(p, l) || strings.Contains(l, p)) {
		rest := strings.Replace(p, l, "", 1)
		if rest == p || len(rest) <= 4 || strings.Trim(rest, "0123456789") == "" {
			return true
		}
	}
	return false
}

// commonWeakPasswords：常见口令（小写比较）。基础表 + 常见词根 × 常见后缀生成，
// 总数 ≥200（见 TestCommonWeakPasswordsSize）。
var commonWeakPasswords = buildCommonWeakPasswords()

func buildCommonWeakPasswords() map[string]struct{} {
	set := map[string]struct{}{}
	for _, p := range []string{
		"password", "password1", "password123", "passw0rd", "qwertyuiop",
		"qwerty123", "iloveyou", "abcdefgh", "abcd1234", "1qaz2wsx",
		"qwer1234", "asdfghjkl", "admin123", "letmein1", "welcome1",
		"1q2w3e4r5t", "1qaz2wsx3edc", "qazwsxedc", "zxcvbnm123", "q1w2e3r4t5",
		"a1b2c3d4e5", "abc123456", "abc1234567", "aa123456", "aa12345678",
		"qwe123456", "asd123456", "zxc123456", "woaini1314", "woaini520",
		"5201314abc", "p@ssw0rd", "p@ssword1", "passw0rd1", "1234qwer",
		"123456abc", "123456qwe", "12345678a", "123456789a", "a123456789",
	} {
		set[p] = struct{}{}
	}
	roots := []string{
		"password", "admin", "administrator", "root", "qwerty", "welcome", "letmein",
		"iloveyou", "monkey", "dragon", "master", "sunshine", "princess", "football",
		"baseball", "superman", "batman", "trustno1", "shadow", "michael", "login",
		"changeme", "default", "secret", "email", "mail", "woaini", "test", "guest", "user",
	}
	suffixes := []string{"1", "12", "123", "1234", "12345", "123456", "2024", "2025", "2026", "!", "@123", "666", "888"}
	for _, root := range roots {
		set[root] = struct{}{}
		for _, s := range suffixes {
			set[root+s] = struct{}{}
		}
	}
	return set
}

// validatePasswordStrength 是最小强度规则：拒绝纯数字、单一字符重复和常见弱口令。
// 邮箱账户同时开放 SMTP/IMAP/POP3，弱口令容易被批量尝试。
func validatePasswordStrength(password string) error {
	allDigits, allSame := true, true
	var first rune
	for i, r := range password {
		if r < '0' || r > '9' {
			allDigits = false
		}
		if i == 0 {
			first = r
		} else if r != first {
			allSame = false
		}
	}
	if allDigits {
		return errors.New("密码不能全部是数字")
	}
	hasLetter, hasDigit := false, false
	for _, r := range password {
		switch {
		case r >= '0' && r <= '9':
			hasDigit = true
		case unicode.IsLetter(r):
			hasLetter = true
		}
	}
	if !hasLetter || !hasDigit {
		return errors.New("密码至少需要包含 1 个字母和 1 个数字")
	}
	if allSame {
		return errors.New("密码不能由同一个字符重复组成")
	}
	if _, weak := commonWeakPasswords[strings.ToLower(password)]; weak {
		return errors.New("密码过于常见，请换一个更难猜的密码")
	}
	return nil
}

// requireCleanLocalPart normalizes a user-supplied mailbox prefix and rejects it if
// normalization had to change anything.
//
// normalizeLocalPart silently strips characters outside its allow-list, so a request
// for "a/b" would quietly create "ab" — a different address than the user asked for,
// with no indication in the response. Reserved-prefix checks also read more
// predictably when the stored value equals the submitted one.
func requireCleanLocalPart(value string) (string, error) {
	trimmed := strings.TrimSpace(value)
	normalized := normalizeLocalPart(trimmed)
	if normalized == "" {
		return "", errors.New("邮箱前缀无效")
	}
	if normalized != strings.ToLower(trimmed) {
		return "", errors.New("邮箱前缀只能包含字母、数字以及 . _ % - ，且不能以点开头或结尾")
	}
	// 「+」是投递别名分隔符：Postfix/Dovecot 会先把它截掉再匹配邮箱和 home。
	// 允许建 user+tag@ 这样的邮箱行时，这行永远收不到属于自己的信，登录却会
	// 落到 user@ 的 maildir（同域跨账号读信）；没有 user@ 且开了 catch-all 时
	// 直接落到整个域的 __unregistered__。别名投递仍然照旧支持 user+tag。
	if strings.Contains(normalized, "+") {
		return "", errors.New("邮箱前缀不能包含 +（+ 是投递别名分隔符，会被投到去掉后缀的地址）")
	}
	if len(normalized) > 64 {
		return "", errors.New("邮箱前缀过长")
	}
	return normalized, nil
}
