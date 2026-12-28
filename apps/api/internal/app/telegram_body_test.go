package app

import (
	"fmt"
	"regexp"
	"strings"
	"testing"
	"time"
)

func TestHTMLToPlainTextKeepsParagraphs(t *testing.T) {
	html := `<html><head><style>p{color:red}</style><title>标题</title></head><body>
		<h2>维护公告</h2>
		<p>香港区域将于今晚维护。</p>
		<p>预计 30 分钟。</p>
		<ul><li>节点 A</li><li>节点 B</li></ul>
		<script>alert(1)</script>
	</body></html>`
	got := htmlToPlainText(html)
	for _, want := range []string{"维护公告", "香港区域将于今晚维护。", "预计 30 分钟。", "• 节点 A\n• 节点 B"} {
		if !strings.Contains(got, want) {
			t.Fatalf("纯文本里缺少 %q，实际:\n%s", want, got)
		}
	}
	for _, unwanted := range []string{"color:red", "alert(1)", "标题", "<h2>"} {
		if strings.Contains(got, unwanted) {
			t.Fatalf("纯文本里不该出现 %q:\n%s", unwanted, got)
		}
	}
	if strings.Contains(got, "\n\n\n") {
		t.Fatalf("连续空行没有收敛:\n%q", got)
	}
}

func TestEmailPlainBodyPrefersTextPart(t *testing.T) {
	if got := emailPlainBody("正文纯文本", "<p>另一个版本</p>", "摘要"); got != "正文纯文本" {
		t.Fatalf("应优先用 text/plain，实际 %q", got)
	}
	if got := emailPlainBody("", "<p>只有 HTML</p>", "摘要"); got != "只有 HTML" {
		t.Fatalf("没有纯文本时应从 HTML 转，实际 %q", got)
	}
	if got := emailPlainBody("  ", "", "摘要兜底"); got != "摘要兜底" {
		t.Fatalf("两个正文都空时应退回摘要，实际 %q", got)
	}
	// body_text 只有一行、HTML 有段落时，用 HTML 转出来的版本
	flat := "HTML 邮件推送测试 这是第一段 这是第二段 列表一列表二"
	rich := "<h2>HTML 邮件推送测试</h2><p>这是第一段</p><p>这是第二段</p><ul><li>列表一</li><li>列表二</li></ul>"
	if got := emailPlainBody(flat, rich, ""); !strings.Contains(got, "\n") {
		t.Fatalf("剥标签来的单行正文应该改用 HTML 版本（要有换行），实际 %q", got)
	}
}

// 消息会一直留在聊天里：「今天」第二天再看就是错的，必须写绝对日期。
func TestTelegramReceivedStampUsesAbsoluteDate(t *testing.T) {
	got := telegramReceivedStamp("2026-12-04T10:53:21Z")
	if ok, _ := regexp.MatchString(`^12/04 \d{2}:\d{2}$`, got); !ok {
		t.Fatalf("收信时间应写绝对日期 12/04 HH:MM（无分隔点），实际 %q", got)
	}
	if strings.Contains(got, "今天") {
		t.Fatalf("不应出现相对时间，实际 %q", got)
	}
	if stamp := telegramReceivedStamp(""); stamp != "" {
		t.Fatalf("空时间应返回空串，实际 %q", stamp)
	}
}

// R7 BUG-010：卡片时间按 ruleDateLocation() 渲染，未配置时回退 time.Local；
// 期望值按 UTC 写死，所以测试显式固定时区并在结束时恢复。
func pinRuleDateZoneUTC(t *testing.T) {
	t.Helper()
	prev := ruleDateZone.Load()
	ruleDateZone.Store(time.UTC)
	t.Cleanup(func() { ruleDateZone.Store(prev) })
}

func TestTelegramCardTextLayout(t *testing.T) {
	pinRuleDateZoneUTC(t)
	card := telegramCardText("您的临时验证码", "ChatGPT", "noreply@chatgpt.example", "me@example.test", "2026-12-04T10:53:21Z")
	want := "您的临时验证码\n" + telegramCardDivider + "\nFrom\t:\tChatGPT <noreply@chatgpt.example>\nTo\t\t:\tme@example.test\nDate\t:\t12/04 10:53"
	if card != want {
		t.Fatalf("卡片版式不对：\nwant %q\n got %q", want, card)
	}
}

// 新卡片把正文放进引用块，最多 12 行；第 13 行只留省略号。
func TestTelegramCardCarriesBodyInQuote(t *testing.T) {
	pinRuleDateZoneUTC(t)
	parts := telegramMessagePartsFor(telegramMessageContent{
		From: "Sender", Subject: "主题", Body: "这段正文应该出现在推送卡片里", ReceivedAt: "2026-12-04T10:53:21Z",
	})
	if len(parts) != 1 {
		t.Fatalf("卡片应只有一条，实际 %d", len(parts))
	}
	card := parts[0]
	if !strings.HasPrefix(card, "<b>主题</b>\nSender\n\n") {
		t.Fatalf("卡片标题/发件人不对：%q", card)
	}
	if !strings.Contains(card, "<blockquote>这段正文应该出现在推送卡片里") {
		t.Fatalf("正文没有进引用块：%q", card)
	}
	if !strings.HasSuffix(card, "</blockquote>\n<i>12/04 10:53</i>") {
		t.Fatalf("卡片尾部时间不对：%q", card)
	}
}

func TestTelegramCardWithoutBodyKeepsMetadataCompact(t *testing.T) {
	pinRuleDateZoneUTC(t)
	card := telegramCardHTML(telegramMessageContent{
		Subject: "更新 & 提醒", From: "研发 & 支持", Body: " \n ", ReceivedAt: "2026-12-04T10:53:21Z",
	}, false)
	want := "<b>更新 &amp; 提醒</b>\n研发 &amp; 支持\n<i>12/04 10:53</i>"
	if card != want || !telegramLooksLikeHTML(card) {
		t.Fatalf("empty card = %q, want %q rendered as HTML", card, want)
	}
}

// 长链接按 mail2telegram 的做法原样保留，不再压成「链接」两个字。
func TestTelegramBodyHTMLKeepsLongLinksVerbatim(t *testing.T) {
	url := "https://example.test/track?token=" + strings.Repeat("a", 200)
	got := telegramBodyHTML("请查收 "+url+" 谢谢", false)
	if !strings.Contains(got, url) {
		t.Fatalf("长链接应原样保留，实际：%q", got)
	}
	if strings.Contains(got, "链接") || strings.Contains(got, "<a href") {
		t.Fatalf("不应替换或包装长链接，实际：%q", got)
	}
}

func TestTelegramBodyHTMLKeepsTwelveLinesThenEllipsis(t *testing.T) {
	lines := make([]string, 0, 14)
	for i := 1; i <= 14; i++ {
		lines = append(lines, fmt.Sprintf("第 %02d 行", i))
	}
	got := telegramBodyHTML(strings.Join(lines, "\n"), false)
	if !strings.Contains(got, "第 12 行") {
		t.Fatalf("第 12 行应保留：%q", got)
	}
	if strings.Contains(got, "第 13 行") {
		t.Fatalf("第 13 行应被截掉：%q", got)
	}
	if strings.Count(got, "…") != 1 || !strings.HasSuffix(got, "\n…") {
		t.Fatalf("第 13 行应只有一个省略号：%q", got)
	}
}

// 一整段没有换行的长正文也必须按手机气泡宽度折行后再数 12 行，
// 否则 500 字的一段只算一行，用户实际会看到几十行。
func TestTelegramBodyHTMLWrapsLongParagraphToTwelveLines(t *testing.T) {
	body := strings.Repeat("这是一段很长的正文，", 80)
	got := telegramBodyHTML(body, false)
	lines := strings.Split(got, "\n")
	if len(lines) != telegramBodyMaxLines+1 {
		t.Fatalf("应输出 %d 行正文加省略号，实际 %d 行：%q", telegramBodyMaxLines, len(lines), got)
	}
	if lines[len(lines)-1] != telegramTruncatedHint {
		t.Fatalf("最后一行应是省略号，实际 %q", lines[len(lines)-1])
	}
	for i, line := range lines[:telegramBodyMaxLines] {
		if line == "" {
			t.Fatalf("第 %d 行为空", i+1)
		}
		if width := telegramDisplayWidth(line); width > telegramBodyLineMaxColumns {
			t.Fatalf("第 %d 行宽 %d 列，超过 %d 列：%q", i+1, width, telegramBodyLineMaxColumns, line)
		}
	}
}

// 5000 字主题必须截断，否则整条消息超过 Telegram 4096 上限会被判永久失败。
func TestTelegramCardTruncatesLongSubject(t *testing.T) {
	card := telegramCardText(strings.Repeat("S", 5000), "Sender", "", "", "")
	if got := telegramVisibleRuneLen(card); got > 4096 {
		t.Fatalf("卡片可见长度 %d，超过 4096", got)
	}
	if !strings.Contains(card, "…") {
		t.Fatalf("超长主题应带省略号：%q", card[:80])
	}
}

// 卡片是纯文本（parse_mode 已关闭），HTML 特殊字符原样显示，不再转义。
func TestTelegramCardKeepsHTMLLiteral(t *testing.T) {
	card := telegramCardText("A & B <C>", "S & T", "", "", "")
	if !strings.Contains(card, "A & B <C>") || !strings.Contains(card, "S & T") {
		t.Fatalf("纯文本卡片不该转义：%q", card)
	}
	if strings.Contains(card, "&amp;") || strings.Contains(card, "&lt;") {
		t.Fatalf("纯文本卡片出现了 HTML 实体：%q", card)
	}
}

// 曾经为 Linux.do（Discourse）通知做过另一套消息头、剥尾巴、按钮跳话题；
// 用户要求取消这套特殊处理，所有邮件统一卡片。
func TestTelegramCardIgnoresSenderDomain(t *testing.T) {
	card := telegramCardText("[福利羊毛] nodaroo免费vps", "noreply", "noreply@linux.do", "me@example.test", "")
	if !strings.HasPrefix(card, "[福利羊毛] nodaroo免费vps\n"+telegramCardDivider+"\n") {
		t.Fatalf("Linux.do 邮件也应走普通卡片：%q", card)
	}
	if strings.Contains(card, "<blockquote>") || strings.Contains(card, "<i>") {
		t.Fatalf("卡片里不该出现引用块/斜体：%q", card)
	}
}

func TestEmailPlainBodyPrefersHTMLWhenPlainTextIsCSS(t *testing.T) {
	plain := `body { margin: 0; padding: 0; width: 100% !important; }
@media screen and (max-width: 600px) { .wrap { width: 100% !important; } }
Outstanding invoice OD-7K2M9R4Q — $84.00 not yet paid.`
	html := `<html><body><p>Outstanding invoice OD-7K2M9R4Q — $84.00 not yet paid.</p><p>Complete your renewal payment.</p></body></html>`
	got := emailPlainBody(plain, html, "")
	if strings.Contains(got, "@media") || strings.Contains(got, "!important") {
		t.Fatalf("CSS leaked into plain body: %.200q", got)
	}
	if !strings.Contains(got, "Outstanding invoice") || !strings.Contains(got, "Complete your renewal payment") {
		t.Fatalf("HTML body was not used: %.300q", got)
	}
	if snippet := snippetFrom(got, html); strings.Contains(snippet, "@media") {
		t.Fatalf("CSS leaked into snippet: %q", snippet)
	}
}
