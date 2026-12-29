package app

import (
	"bytes"
	"encoding/base64"
	"net/mail"
	"strings"
	"testing"

	"golang.org/x/net/html"
)

func TestForwardVerificationMailPresentation(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	user, mb := defaultAdminUserAndMailbox(t, a)
	a.updateConfig(func(c *Config) { c.SMTPHost = "smtp.example.test" })
	const target = "recipient@example.test"
	const code = "012345"
	state := forwardAddressState{Email: target, VerificationMessageID: "<verification@example.test>"}
	if err := a.enqueueForwardVerification(t.Context(), user, mb, state, code); err != nil {
		t.Fatal(err)
	}
	var encoded string
	if err := a.db.QueryRow("SELECT mime_base64 FROM send_queue WHERE source=? AND message_id=?", sendSourceForwardVerification, state.VerificationMessageID).Scan(&encoded); err != nil {
		t.Fatal(err)
	}
	raw, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil {
		t.Fatal(err)
	}
	wire, err := mail.ReadMessage(bytes.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	if wire.Header.Get("Auto-Submitted") != "auto-generated" || wire.Header.Get("To") != target {
		t.Fatal("verification envelope changed")
	}
	msg, _, err := a.parseMaildirMessage(raw, target)
	if err != nil {
		t.Fatal(err)
	}
	const plain = "你正在验证此邮箱作为自动转发目标。\n\n验证码：" + code + "\n\n验证码 10 分钟内有效。若非本人操作，请忽略此邮件。"
	if msg.Subject != "LapisMail 自动转发验证" || msg.FromName != "LapisMail" || strings.TrimSpace(msg.BodyText) != plain || !strings.Contains(msg.BodyHTML, "#1d56d3") {
		t.Fatal("verification subject or plain text changed")
	}
	// 通过收件端清洗后，关闭样式仍要能辨认标题、完整复制带前导零的验证码。
	doc, err := html.Parse(strings.NewReader(msg.BodyHTML))
	if err != nil {
		t.Fatal(err)
	}
	var headings, codes, localizedCards, notices, durations int
	var theme string
	for n := range doc.Descendants() {
		if n.Type != html.ElementNode {
			continue
		}
		switch n.Data {
		case "style":
			// 收件清洗会移除媒体查询。检查实际留给阅读器的样式。
			if n.FirstChild != nil && n.FirstChild.Type == html.TextNode {
				theme += n.FirstChild.Data
			}
		case "h1":
			if strings.TrimSpace(renderMailText(n, false, false)) == "自动转发验证" {
				headings++
			}
		case "div":
			if verificationAttr(n, "class") == "bm-verify-card" && verificationAttr(n, "lang") == "zh-CN" {
				localizedCards++
			}
		case "p":
			if verificationAttr(n, "class") == "bm-verify-note" && strings.Contains(verificationAttr(n, "style"), "border-width: 1px 0 0") {
				notices++
			}
		case "b":
			if n.Parent != nil && verificationAttr(n.Parent, "class") == "bm-verify-note" &&
				renderMailText(n, false, false) == "10 分钟" && strings.Contains(verificationAttr(n, "style"), "white-space: nowrap") {
				durations++
			}
		case "strong":
			if verificationAttr(n, "dir") == "ltr" && n.FirstChild != nil && n.FirstChild == n.LastChild && n.FirstChild.Type == html.TextNode && n.FirstChild.Data == code {
				codes++
			}
		case "img", "a", "script":
			t.Errorf("unexpected element %s in verification mail", n.Data)
		}
	}
	if !strings.Contains(theme, "color-scheme:light dark") || !strings.Contains(theme, "light-dark(#1d56d3,#dceaff)") || !strings.Contains(theme, "clamp(") {
		t.Error("verification mail lost adaptive colors or narrow-screen code sizing on import")
	}
	visible := renderMailText(doc, false, false)
	if headings != 1 || codes != 1 || strings.Count(visible, code) != 1 || !strings.Contains(visible, "10 分钟内有效") || !strings.Contains(visible, "若非本人操作，请忽略此邮件。") {
		t.Errorf("verification mail lost heading, code or safety notice (headings=%d codes=%d)", headings, codes)
	}
	if localizedCards != 1 || notices != 1 || durations != 1 {
		t.Errorf("verification card lost its language, notice separator or expiration badge (cards=%d notices=%d durations=%d)", localizedCards, notices, durations)
	}
}

func verificationAttr(n *html.Node, key string) string {
	for _, attr := range n.Attr {
		if attr.Key == key {
			return attr.Val
		}
	}
	return ""
}
