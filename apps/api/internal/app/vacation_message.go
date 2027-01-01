package app

import (
	"net/mail"
	"strings"
	"time"
	"unicode/utf8"
)

// 在原始头仍可见时判定。不能只读 Get 返回的第一个值，重复的
// Auto-Submitted: no 可能掩盖后面的 auto-replied。
func vacationHeadersSuppressed(header mail.Header, from string) bool {
	if len(header["From"]) != 1 {
		return true
	}
	authors, err := parseAddressHeader(header.Get("From"))
	if err != nil || len(authors) != 1 || !strings.EqualFold(authors[0].Address, from) {
		return true
	}
	for key, values := range header {
		name := strings.ToLower(strings.TrimSpace(key))
		if strings.HasPrefix(name, "list-") {
			return true
		}
		switch name {
		case "to", "cc", "bcc":
			// 重复字段可用于恢复草稿，但不能据此判定应自动回复。
			if len(values) > 1 {
				return true
			}
		case "x-loop", "x-auto-response-suppress", "x-autoreply", "x-autorespond", "x-auto-reply",
			"x-bluemail-auto-forwarded", "x-failed-recipients", "mailing-list", "x-mailing-list", "feedback-id":
			return true
		case "return-path":
			// 不向空反向路径或与作者不同的信封地址回信，忽略 Reply-To。
			if len(values) != 1 || !strings.EqualFold(strings.TrimSpace(values[0]), "<"+from+">") {
				return true
			}
		case "auto-submitted":
			for _, value := range values {
				if !strings.EqualFold(strings.TrimSpace(value), "no") {
					return true
				}
			}
		case "precedence":
			for _, value := range values {
				for _, word := range strings.FieldsFunc(strings.ToLower(value), func(r rune) bool {
					return r == ' ' || r == '\t' || r == ',' || r == ';' || r == '('
				}) {
					switch word {
					case "bulk", "junk", "list", "auto_reply", "auto-reply":
						return true
					}
				}
			}
		case "content-type":
			for _, value := range values {
				kind, _, _ := strings.Cut(value, ";")
				switch strings.ToLower(strings.TrimSpace(kind)) {
				case "multipart/report", "message/delivery-status", "message/disposition-notification", "message/feedback-report":
					return true
				}
			}
		case "x-spam-status", "x-spam-flag":
			for _, value := range values {
				if messageJudgedSpamHeader(value) {
					return true
				}
			}
		}
	}
	return false
}

// 只有可见收件人才能从该邮箱收到回复。别名、统一收件和密送不能
// 借自动回复暴露实际接收地址。自动回复始终只投给唯一的原作者。
func vacationSender(msg storedMessage, mailbox string) string {
	if msg.SuppressVacation || msg.VacationReply || msg.SpamVerdict || !validRecipientAddress(msg.From) {
		return ""
	}
	sender := strings.ToLower(msg.From)
	if baseRecipient(sender) == baseRecipient(mailbox) {
		return ""
	}
	local, _, _ := strings.Cut(baseRecipient(sender), "@")
	switch local {
	case "mailer-daemon", "mailerdaemon", "postmaster", "daemon", "noreply", "no-reply", "no_reply",
		"donotreply", "do-not-reply", "bounce", "bounces", "listserv", "majordomo", "automated", "autoreply", "auto-reply":
		return ""
	}
	if strings.HasPrefix(local, "owner-") || strings.HasSuffix(local, "-request") ||
		strings.HasPrefix(local, "bounce-") || strings.HasPrefix(local, "bounces-") || strings.HasSuffix(local, "-bounces") {
		return ""
	}
	for _, addresses := range [][]string{msg.To, msg.CC} {
		for _, addr := range addresses {
			addr = strings.ToLower(addr)
			if addr == mailbox || baseRecipient(addr) == mailbox {
				return msg.From
			}
		}
	}
	return ""
}

// 只替换一轮白名单变量。原信主题是外部输入，不能执行其中的模板，
// 也不能从编码词中带入换行，或在模板中放大任意长度的原文。
func (s vacationSettings) replyTo(msg storedMessage, mailbox, sender string, now time.Time) storedMessage {
	original, _ := truncateRunes(msg.Subject, 200)
	original = normalizeMailSubject(original)
	replacerForSubject := func(value string) *strings.Replacer {
		return strings.NewReplacer("{{subject}}", value, "{{sender}}", sender,
			"{{mailbox}}", mailbox, "{{endAt}}", s.EndAt)
	}
	replacer := replacerForSubject(original)
	subject := strings.TrimSpace(replacer.Replace(s.Subject))
	if count := strings.Count(s.Subject, "{{subject}}"); count > 0 && utf8.RuneCountInString(subject) > 200 {
		// 先保留固定文字和其他变量，再按占位次数分配原主题长度。
		fixed := replacerForSubject("").Replace(s.Subject)
		budget := max(0, 200-utf8.RuneCountInString(fixed)) / count
		shortened := ""
		if budget > 0 {
			shortened, _ = truncateRunes(original, budget)
		}
		subject = strings.TrimSpace(replacerForSubject(shortened).Replace(s.Subject))
	}
	subject, _ = truncateRunes(subject, 200)
	body, _ := truncateRunes(replacer.Replace(s.Body), 10000)
	parent := formatMessageIDHeader(msg.MessageID)
	if len(parent) > 512 {
		parent = ""
	}
	return storedMessage{
		VacationReply: true, From: mailbox, To: []string{sender},
		MessageID: "<" + newID("msg") + "@" + deliveryDomainName(mailbox) + ">", InReplyTo: parent, References: parent,
		Subject: subject, BodyText: body, BodyHTML: vacationReplyHTML(body), Snippet: snippetFrom(body, ""),
		SentAt: now, ReceivedAt: now,
	}
}

// 只给用户的原文加信纸边框，不重复主题或添加固定语言的落款。继续由
// plainMailHTML 处理转义、段落方向和等宽列。把基础样式与媒体查询分开，
// 收件端过滤 @media 后仍能折行，并可在支持 light-dark 的阅读器中跟随主题。
func vacationReplyHTML(body string) string {
	return `<!doctype html>
<html><head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width,initial-scale=1">
<meta name="color-scheme" content="light dark">
<style>
.bm-away { color-scheme:light dark; background-color:light-dark(#f4f7fb,#101827) !important; padding:clamp(12px,4vw,24px) !important; }
.bm-away-letter { background-color:light-dark(#ffffff,#192538) !important; color:light-dark(#172b47,#f1f5f9) !important; border-color:light-dark(#dce5f0,#465976) !important; border-top-color:light-dark(#1d56d3,#5593f7) !important; padding:clamp(14px,5vw,28px) !important; box-shadow:0 4px 16px light-dark(rgba(23,43,71,0.08),rgba(0,0,0,0.2)) !important; }
.bm-away-letter p { overflow-wrap:anywhere; unicode-bidi:plaintext; text-align:start; tab-size:4; }
</style>
<style>
@media (prefers-color-scheme:dark) {
  .bm-away { background-color:#101827 !important; }
  .bm-away-letter { background-color:#192538 !important; color:#f1f5f9 !important; border-color:#465976 !important; border-top-color:#5593f7 !important; box-shadow:0 4px 16px rgba(0,0,0,0.2) !important; }
}
</style></head>
<body style="margin:0">
<div class="bm-away" style="padding:16px 12px;background-color:#f4f7fb">
<div class="bm-away-letter" style="max-width:36rem;margin:0 auto;padding:16px;background-color:#ffffff;color:#172b47;border:1px solid #dce5f0;border-width:3px 1px 1px;border-color:#1d56d3 #dce5f0 #dce5f0;border-radius:14px;box-shadow:0 4px 16px rgba(23,43,71,0.08)">` + plainMailHTML(body) + `</div>
</div></body></html>`
}

func buildVacationMIME(m MIMEMessage) ([]byte, error) {
	raw, err := BuildMIME(m)
	if err != nil {
		return nil, err
	}
	const prefix = "Auto-Submitted: auto-replied\r\nX-Auto-Response-Suppress: All\r\n"
	return append([]byte(prefix), raw...), nil
}
