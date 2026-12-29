package app

import (
	"strings"
	"testing"
	"time"
)

// Follow a plain-text draft through the preview endpoint, the HTML-only reader
// and both notification layouts. Literal markup in an instruction stays text.
func TestLane9TemplatePlainDraftCard(t *testing.T) {
	a, client, _ := newAdminPaginationTest(t)
	const to = "r&d@example.test"
	const path = "/api/admin/mail-templates/welcome/preview"
	const heading = "欢迎 & 入门"
	lines := []string{
		"你好，{{to}}", "", "示例 <b>标题</b> & 正文", "第一步", "第二步", "第三步",
		"第四步", "第五步", "第六步", "第七步", "第八步", "第九步", "第十步", "完成后请归档。",
	}
	draft := map[string]string{"subject": heading, "bodyText": strings.Join(lines, "\n")}
	var preview struct{ Subject, From, BodyText, BodyHTML string }
	if status := client.do("POST", path, map[string]any{"to": to, "draft": draft}, &preview); status != 200 {
		t.Fatalf("preview HTTP %d", status)
	}
	lines[0] = "你好，" + to
	want := strings.Join(lines, "\n")
	if preview.Subject != heading || preview.BodyText != want || htmlToPlainText(preview.BodyHTML) != want {
		t.Fatalf("draft alternatives differ: subject=%q text=%q html=%q", preview.Subject, preview.BodyText, preview.BodyHTML)
	}
	raw := "From: " + preview.From + "\r\nContent-Type: text/html; charset=utf-8\r\n\r\n" + preview.BodyHTML
	message, _, err := a.parseMaildirMessage([]byte(raw), to)
	if err != nil {
		t.Fatal(err)
	}
	if message.BodyText != want || message.Snippet != strings.Join(strings.Fields(want), " ") {
		t.Fatalf("HTML reader lost a line or a literal: text=%q snippet=%q", message.BodyText, message.Snippet)
	}
	content := telegramMessageContent{Subject: preview.Subject, FromAddress: preview.From, Body: emailPlainBody(message.BodyText, message.BodyHTML, message.Snippet)}
	// Count the blank line after the greeting in the compact card's twelve lines.
	const header = "<b>欢迎 &amp; 入门</b>\n<code>system</code>\n<blockquote>"
	const intro = "你好，r&amp;d@example.test\n\n示例 &lt;b&gt;标题&lt;/b&gt; &amp; 正文\n"
	compact := header + intro + strings.Join(lines[3:12], "\n") + "\n…</blockquote>"
	if parts := telegramMessagePartsFor(content); len(parts) != 1 || parts[0] != compact {
		t.Fatalf("unexpected compact card: %q", parts)
	}
	expanded := header + intro + strings.Join(lines[3:], "\n") + "</blockquote>"
	if got := telegramCardHTML(content, true); got != expanded {
		t.Fatalf("expanded card lost the final instructions: %q", got)
	}
}

func TestLane9TemplateDefaultReadingOrder(t *testing.T) {
	a, client, _ := newAdminPaginationTest(t)
	now := a.now().UTC()
	a.setNow(func() time.Time { return now })
	const to = "review&desk@example.test"
	for _, key := range []string{"welcome", "smtp_test"} {
		t.Run(key, func(t *testing.T) {
			path := "/api/admin/mail-templates/" + key
			var saved mailTemplateView
			if status := client.do("POST", path, map[string]string{"subject": "Custom", "bodyText": "Custom notice"}, &saved); status != 200 || !saved.Customized {
				t.Fatalf("customize HTTP %d", status)
			}
			type rendered struct{ Subject, BodyText, BodyHTML string }
			preview := func(defaults bool) rendered {
				t.Helper()
				var out rendered
				if status := client.do("POST", path+"/preview", map[string]any{"to": to, "defaults": defaults}, &out); status != 200 {
					t.Fatalf("preview HTTP %d", status)
				}
				return out
			}
			base := preview(true)
			if base.Subject == "" || !strings.Contains(base.BodyText, "\n\n") || strings.Contains(base.BodyText, "{{") {
				t.Fatalf("missing title, paragraph break or substitution: %q %q", base.Subject, base.BodyText)
			}
			if key == "smtp_test" {
				details := []string{"发件人：" + a.config().AdminEmail, "收件人：" + to, "时间：" + now.Format("2006-01-02 15:04:05 UTC"), "主机：" + a.config().PublicHostname}
				if !strings.HasSuffix(base.BodyText, "\n\n"+strings.Join(details, "\n")) {
					t.Fatalf("SMTP fields out of order: %q", base.BodyText)
				}
			}
			if got := htmlToPlainText(base.BodyHTML); got != base.BodyText {
				t.Fatalf("HTML reading order %q differs from plain part %q", got, base.BodyText)
			}
			if preview(false).BodyText != "Custom notice" {
				t.Fatal("previewing defaults replaced the live notice")
			}
			if status := client.do("POST", path+"/reset", map[string]string{"revision": saved.Revision}, nil); status != 200 {
				t.Fatalf("reset HTTP %d", status)
			}
			if got := preview(false); got != base {
				t.Fatalf("reset and preview disagree: got %+v, want %+v", got, base)
			}
		})
	}
}
