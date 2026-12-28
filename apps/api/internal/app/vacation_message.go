package app

import (
	"net/mail"
	"strings"
	"time"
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
// 借自动回复泄露实际接收地址。自动回复始终只投给唯一的原作者。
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
// 也不能从编码词中注入换行，或在模板中放大任意长度的原文。
func (s vacationSettings) replyTo(msg storedMessage, mailbox, sender string, now time.Time) storedMessage {
	original, _ := truncateRunes(msg.Subject, 200)
	replacer := strings.NewReplacer("{{subject}}", normalizeMailSubject(original), "{{sender}}", sender,
		"{{mailbox}}", mailbox, "{{endAt}}", s.EndAt)
	subject, _ := truncateRunes(strings.TrimSpace(replacer.Replace(s.Subject)), 200)
	body, _ := truncateRunes(replacer.Replace(s.Body), 10000)
	parent := formatMessageIDHeader(msg.MessageID)
	if len(parent) > 512 {
		parent = ""
	}
	return storedMessage{
		VacationReply: true, From: mailbox, To: []string{sender},
		MessageID: "<" + newID("msg") + "@" + deliveryDomainName(mailbox) + ">", InReplyTo: parent, References: parent,
		Subject: subject, BodyText: body, BodyHTML: plainMailHTML(body), Snippet: snippetFrom(body, ""),
		SentAt: now, ReceivedAt: now,
	}
}

func buildVacationMIME(m MIMEMessage) ([]byte, error) {
	raw, err := BuildMIME(m)
	if err != nil {
		return nil, err
	}
	const prefix = "Auto-Submitted: auto-replied\r\nX-Auto-Response-Suppress: All\r\n"
	return append([]byte(prefix), raw...), nil
}
