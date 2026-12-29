package app

import (
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"golang.org/x/net/html"
)

func deliverSMTPTestMail(t *testing.T, a *App, client *testClient, to string) storedMessage {
	t.Helper()
	host, port, received := startFakeSMTP(t)
	a.updateConfig(func(cfg *Config) {
		cfg.SMTPHost, cfg.SMTPPort = host, port
	})
	if status := client.do("POST", "/api/admin/settings/test-smtp", map[string]string{"to": to}, nil); status != 200 {
		t.Fatal(status)
	}
	select {
	case raw := <-received:
		delivered, _, err := a.parseMaildirMessage([]byte(raw), "")
		if err != nil {
			t.Fatal(err)
		}
		return delivered
	case <-time.After(2 * time.Second):
		t.Fatal("missing SMTP message")
		return storedMessage{}
	}
}

func TestMailTemplateMissingSMTPUsesCompactLayout(t *testing.T) {
	a, client, _ := newAdminPaginationTest(t)
	if _, err := a.db.Exec("DELETE FROM mail_templates WHERE key=?", smtpTestTemplateKey); err != nil {
		t.Fatal(err)
	}
	msg := deliverSMTPTestMail(t, a, client, "recipient@example.test")
	if msg.Subject != "BlueMail Email SMTP 测试" || msg.BodyText != "这是一封 SMTP 测试邮件。" {
		t.Fatal("unexpected fallback content")
	}
	if !strings.Contains(msg.BodyHTML, "bm-card") || !strings.Contains(msg.BodyHTML, msg.BodyText) ||
		strings.Contains(msg.BodyHTML, "<table") || strings.Contains(msg.BodyHTML, "{{") {
		t.Fatal("missing fallback layout or unexpected delivery fields")
	}
}

func TestMailTemplateDefaultLayoutSurvivesPreviewAndDelivery(t *testing.T) {
	a, client, mb := newAdminPaginationTest(t)
	now := a.now().UTC()
	a.setNow(func() time.Time { return now })
	a.updateConfig(func(cfg *Config) {
		cfg.PublicHostname = strings.Repeat("a", 63) + ".example.test"
	})
	const to = "dev+ops@example.test"
	for _, base := range defaultMailTemplates() {
		path := "/api/admin/mail-templates/" + base.Key
		var preview struct{ Subject, BodyHTML, BodyText, From string }
		if status := client.do("POST", path+"/preview", map[string]string{"to": to}, &preview); status != 200 {
			t.Fatal(status)
		}
		for _, want := range []string{`<body`, `lang="zh-CN"`, `<h1`, "color-scheme: light dark", "overflow-wrap: anywhere"} {
			if !strings.Contains(preview.BodyHTML, want) {
				t.Fatalf("%s preview lost %q", base.Key, want)
			}
		}
		var delivered storedMessage
		switch base.Key {
		case "welcome":
			err := a.db.QueryRow(`SELECT subject,body_text,body_html FROM messages WHERE mailbox_id=? AND from_addr='system@blue-mail.local'`, mb.ID).Scan(&delivered.Subject, &delivered.BodyText, &delivered.BodyHTML)
			if err != nil || delivered.BodyText != base.BodyText || !strings.Contains(delivered.BodyHTML, "<strong>修改默认管理员密码</strong>") {
				t.Fatal("seeded welcome message", err)
			}
		case smtpTestTemplateKey:
			delivered = deliverSMTPTestMail(t, a, client, to)
			assertSMTPTable(t, delivered.BodyHTML, []string{
				"发件人 " + preview.From, "收件人 " + to,
				"时间 " + now.Format("2006-01-02 15:04:05 MST"), "主机 " + a.config().PublicHostname,
			})
			if !strings.Contains(delivered.BodyText, "收件人："+to) {
				t.Fatal("missing SMTP details")
			}
		}
		if delivered.Subject != preview.Subject || delivered.BodyText != preview.BodyText || delivered.BodyHTML != preview.BodyHTML {
			t.Fatalf("%s preview and delivery differ", base.Key)
		}
		var saved mailTemplateView
		if status := client.do("POST", path, mailTemplateUpdate{Subject: base.Subject, BodyText: base.BodyText, BodyHTML: base.BodyHTML}, &saved); status != 200 || saved.Customized || saved.BodyHTML != base.BodyHTML {
			t.Fatalf("%s changed on save, status %d", base.Key, status)
		}
	}
}

func TestMailTemplateNoticesWithoutStylesheet(t *testing.T) {
	policy := NewHTMLPolicy()
	for _, base := range defaultMailTemplates() {
		rendered := renderMailTemplate(base, templateRenderData{From: "ops@example.test", To: "dev@example.test"})
		_, inline := extractSafeEmailStyles(policy.Sanitize(rendered.HTML))
		doc, err := html.Parse(strings.NewReader(inline))
		if err != nil {
			t.Fatal(err)
		}
		var brand, title string
		for n := range doc.Descendants() {
			if n.Type != html.ElementNode {
				continue
			}
			switch n.Data {
			case "h1":
				title = renderMailText(n, false, mailTextBullets)
			case "p":
				if slices.Contains(n.Attr, html.Attribute{Key: "lang", Val: "en"}) {
					brand = renderMailText(n, false, mailTextBullets)
				}
			case "img", "svg":
				t.Fatal("notice branding should work with images blocked")
			}
		}
		if brand != "BlueMail Email" || title == "" || !strings.Contains(base.Subject, title) {
			t.Fatalf("%s lost the accessible wordmark or heading", base.Key)
		}
		if base.Key == "welcome" {
			if !strings.Contains(inline, "MX/<wbr>") || !strings.HasSuffix(mailHTMLText(inline, false), base.BodyText) {
				t.Fatal("welcome instructions should wrap without changing the readable text")
			}
		}
	}
}

func assertSMTPTable(t *testing.T, source string, wantRows []string) {
	t.Helper()
	doc, err := html.Parse(strings.NewReader(source))
	if err != nil {
		t.Fatal(err)
	}
	var caption string
	var rows []string
	for n := range doc.Descendants() {
		if n.Type != html.ElementNode {
			continue
		}
		switch n.Data {
		case "caption":
			caption = renderMailText(n, false, mailTextBullets)
		case "tr":
			header := n.FirstChild
			if header == nil || header.Data != "th" || !slices.Contains(header.Attr, html.Attribute{Key: "scope", Val: "row"}) {
				t.Fatal("SMTP details need a row header for every field")
			}
			rows = append(rows, renderMailText(n, false, mailTextBullets))
		}
	}
	if caption != "投递信息" || !slices.Equal(rows, wantRows) {
		t.Fatal("unexpected SMTP table caption or reading order")
	}
}

func TestMailTemplateLongSMTPDetails(t *testing.T) {
	data := templateRenderData{
		From:           "ops&reports+monthly@example.test",
		To:             "周报" + strings.Repeat("x", 62) + "@example.test",
		PublicHostname: strings.Repeat("m", 63) + ".example.test",
	}
	tpl := MailTemplate{Key: smtpTestTemplateKey, BodyHTML: smtpTestHTML, BodyText: "{{from}} {{to}} {{publicHostname}}"}
	rendered := renderMailTemplate(tpl, data)
	clean := NewHTMLPolicy().Sanitize(rendered.HTML)
	details := mailHTMLText(clean, false)
	for _, value := range []string{data.From, data.To, data.PublicHostname} {
		if !strings.Contains(details, value) || !strings.Contains(rendered.Text, value) {
			t.Fatal("optional line breaks changed SMTP field text")
		}
	}
	if !strings.Contains(clean, "ops&amp;") || strings.Contains(clean, strings.Repeat("m", 16)) || strings.Contains(clean, strings.Repeat("x", 16)) || !strings.Contains(clean, "<wbr>") {
		t.Fatal("missing escaping or break opportunities in sanitized SMTP table")
	}
	tpl.BodyHTML = "<p>{{from}}</p>"
	if got := renderMailTemplate(tpl, data).HTML; got != "<p>ops&amp;reports+monthly@example.test</p>" {
		t.Fatal("custom templates must only escape the placeholder")
	}
}

func TestMailTemplateSMTPBreaksPreserveLabelsAndAccents(t *testing.T) {
	data := templateRenderData{
		From:           "ops+reports@example.test",
		To:             strings.Repeat("e\u0301", 21) + "@example.test",
		PublicHostname: strings.Repeat("é", 30) + ".example.test",
	}
	tpl := MailTemplate{Key: smtpTestTemplateKey, BodyHTML: smtpTestHTML}
	clean := NewHTMLPolicy().Sanitize(renderMailTemplate(tpl, data).HTML)
	assertSMTPTable(t, clean, []string{
		"发件人 " + data.From, "收件人 " + data.To,
		"时间 " + data.Time.Format("2006-01-02 15:04:05 MST"), "主机 " + data.PublicHostname,
	})
	if !strings.Contains(clean, "ops+<wbr>reports@<wbr>example.<wbr>test") ||
		strings.Contains(clean, "<wbr>\u0301") || strings.Contains(clean, strings.Repeat("e\u0301", 10)) ||
		strings.Contains(clean, strings.Repeat("é", 10)) {
		t.Fatal("SMTP wrap points split a label or leave an unbreakable accented field")
	}
}

func TestMailTemplateLegacyLayoutPreservesRevisionsAndCustomizations(t *testing.T) {
	legacy := map[string]string{
		"welcome":           "<p>你的自建邮箱 Webmail 已经初始化完成。</p><p>请尽快修改默认管理员密码，并配置 MX/SPF/DKIM/DMARC。</p>",
		smtpTestTemplateKey: "<p>这是一封 SMTP 测试邮件。</p><p>发件人：{{from}}<br>收件人：{{to}}<br>时间：{{time}}<br>主机：{{publicHostname}}</p>",
	}
	for _, base := range defaultMailTemplates() {
		old := base
		old.BodyHTML = legacy[base.Key]
		view := templateView(old)
		if view.Revision != hashToken(jsonEncode(old)) || view.Customized || view.BodyHTML != base.BodyHTML {
			t.Fatalf("unexpected legacy view for %s", base.Key)
		}
		data := templateRenderData{To: "a&b@example.test"}
		rendered := renderMailTemplate(old, data)
		if rendered.HTML != renderMailTemplate(base, data).HTML {
			t.Fatalf("legacy layout used for %s", base.Key)
		}
		if base.Key == smtpTestTemplateKey && !strings.Contains(rendered.HTML, "a&amp;b@example.test") {
			t.Fatal("unescaped SMTP recipient")
		}
		for _, field := range []string{"name", "subject", "text", "html"} {
			custom := old
			switch field {
			case "name":
				custom.Name += "!"
			case "subject":
				custom.Subject += "!"
			case "text":
				custom.BodyText += "!"
			case "html":
				custom.BodyHTML += "!"
			}
			view := templateView(custom)
			if !view.Customized || view.BodyHTML != custom.BodyHTML || strings.Contains(renderMailTemplate(custom, data).HTML, "bm-notice") {
				t.Fatalf("custom %s ignored for %s", field, base.Key)
			}
		}
	}
}

// Historical built-in markup is fixed independently of the current layout.
const previousNoticeEmblem = `<span class="bm-emblem" style="display: inline-block; width: 32px; height: 32px; margin-right: 10px; vertical-align: middle; border-radius: 10px; background-color: #1761cd; box-shadow: 0 2px 5px rgba(20,83,172,0.2)">` +
	`<span style="display: block; margin: 9px 6px; height: 14px; border-radius: 3px; background-color: #ffffff">` +
	`<span style="display: block; width: 0; border-style: solid; border-width: 8px 10px 0; border-color: #1761cd transparent transparent">` +
	`<span style="display: block; width: 0; margin: -8px 0 0 -8px; border-style: solid; border-width: 6px 8px 0; border-color: #ffffff transparent transparent"></span></span></span></span>`

const previousNoticeTypography = `.bm-notice, .bm-notice caption { font-size: max(16px, 1rem) !important; }
.bm-notice .bm-card { max-width: max(560px, 35rem) !important; }
.bm-notice .bm-brand, .bm-notice table, .bm-notice .bm-advice [lang="en"] { font-size: max(15px, 0.9375rem) !important; }
.bm-notice .bm-brand { line-height: max(32px, 1.5em) !important; }
.bm-notice h1 { font-size: clamp(max(24px, 1.5rem), 4vw, max(28px, 1.75rem)) !important; }`

const previousNoticeStart = `<style type="text/css">body.bm-mail, html:has(> body.bm-mail) { color-scheme: light dark; background-color: light-dark(#f2f6fc, #0d1626) !important; }
.bm-notice { color-scheme: light dark; overflow-wrap: anywhere; padding: clamp(12px, 4vw, 32px) clamp(8px, 2.5vw, 20px) !important; }
.bm-notice .bm-card { box-sizing: border-box; padding: clamp(20px, 5vw, 32px) clamp(12px, 4vw, 32px) !important; background-color: light-dark(#ffffff, #162438) !important; color: light-dark(#132e50, #f1f6ff) !important; border-color: light-dark(#d7e3f2, #364c67) !important; }
.bm-notice .bm-brand, .bm-notice strong, .bm-notice caption { color: light-dark(#1155aa, #a3d1ff) !important; }
.bm-notice .bm-emblem { background-image: linear-gradient(145deg, #3186f5, #114ab7); }
` + previousNoticeTypography + `
.bm-notice .bm-intro { color: light-dark(#405a78, #c3d5ec) !important; text-wrap: balance; }
.bm-notice .bm-panel { background-color: light-dark(#f0f6ff, #203550) !important; padding-inline: clamp(10px, 3vw, 18px) !important; }
.bm-notice .bm-advice { border-color: light-dark(#2870da, #83bbff) !important; text-wrap: balance; }
.bm-notice table { table-layout: fixed; font-variant-numeric: tabular-nums; }
.bm-notice tr { border-color: light-dark(#cfdef1, #425d7c) !important; }
.bm-notice th { width: clamp(3.8em, 15vw, 5.5em) !important; color: light-dark(#405c7e, #b7cde7) !important; }
.bm-notice td { text-wrap: balance; unicode-bidi: isolate; }</style>
<body class="bm-mail" lang="zh-CN" style="margin: 0; background-color: #f2f6fc">
<div class="bm-notice" lang="zh-CN" dir="ltr" style="padding: 16px 8px; font-family: system-ui, Segoe UI, Arial, sans-serif; font-size: 16px; line-height: 1.65; text-align: left">
  <div class="bm-card" style="max-width: 560px; margin: 0 auto; padding: 20px 12px; border: 1px solid #d7e3f2; border-radius: 20px; background-color: #ffffff; color: #132e50; box-shadow: 0 8px 24px rgba(21,49,85,0.08)">
    <p class="bm-brand" lang="en" style="margin: 0 0 20px; color: #1155aa; font-size: 15px; font-weight: 700; letter-spacing: 0.2px; line-height: 32px">` + previousNoticeEmblem + `BlueMail Email</p>
    <h1 style="margin: 0 0 6px; font-size: 24px; line-height: 1.35">`

const previousNoticeEnd = `
  </div>
</div>
</body>`

const previousWelcomeHTML = previousNoticeStart + `欢迎使用</h1>
    <p class="bm-intro" style="margin: 0; color: #405a78">你的自建邮箱 <span lang="en">Webmail</span> 已经初始化完成。</p>
    <p class="bm-panel bm-advice" style="margin: 20px 0 0; padding: 14px 10px; border: 1px solid #2870da; border-width: 0 0 0 4px; border-radius: 12px; background-color: #f0f6ff">请尽快<span style="display: inline-block"><strong>修改默认管理员密码</strong>，</span><span style="display: inline-block">并配置 <span lang="en" style="font-size: 15px; font-weight: 500">MX/<wbr>SPF/<wbr>DKIM/<wbr>DMARC</span>。</span></p>` + previousNoticeEnd

const previousSmtpTestIntro = previousNoticeStart + `SMTP 测试</h1>
    <p class="bm-intro" style="margin: 0; color: #405a78">这是一封 SMTP 测试邮件。</p>`

const previousSmtpRowStart = `<tr style="border: 1px solid #cfdef1; border-width: 1px 0 0"><th scope="row" style="width: 3.8em; padding: 10px 0; text-align: left; vertical-align: top; color: #405c7e">`
const previousSmtpRowValue = `</th><td dir="ltr" style="padding: 10px 0; vertical-align: top">`

const previousSmtpTestHTML = previousSmtpTestIntro + `
    <div class="bm-panel" style="margin: 20px 0 0; padding: 4px 6px; border-radius: 14px; background-color: #f0f6ff">
      <table width="100%" cellpadding="0" cellspacing="0" style="width: 100%; border-collapse: collapse; font-size: 15px; line-height: 1.6; color: inherit">
        <caption style="padding: 10px 0; text-align: left; font-size: 16px; font-weight: 700; color: #1155aa">投递信息</caption>
        <tbody>
          ` + previousSmtpRowStart + "发件人" + previousSmtpRowValue + `{{from}}</td></tr>
          ` + previousSmtpRowStart + "收件人" + previousSmtpRowValue + `{{to}}</td></tr>
          ` + previousSmtpRowStart + "时间" + previousSmtpRowValue + `{{time}}</td></tr>
          ` + previousSmtpRowStart + "主机" + previousSmtpRowValue + `{{publicHostname}}</td></tr>
        </tbody>
      </table>
    </div>` + previousNoticeEnd

func TestMailTemplateReaderSizeUpgrade(t *testing.T) {
	const previousHeading = ".bm-notice h1 { font-size: clamp(24px, 4vw, 28px) !important; }"
	policy := NewHTMLPolicy()
	previous := map[string]string{"welcome": previousWelcomeHTML, smtpTestTemplateKey: previousSmtpTestHTML}
	for _, base := range defaultMailTemplates() {
		for _, markup := range []string{previous[base.Key], strings.Replace(previous[base.Key], previousNoticeTypography, previousHeading, 1)} {
			old := base
			old.BodyHTML = markup
			view := templateView(old)
			if old.BodyHTML == base.BodyHTML || view.Customized || view.Revision != hashToken(jsonEncode(old)) || view.BodyHTML != base.BodyHTML {
				t.Fatalf("%s: previous built-in should use the new layout with its stored revision", base.Key)
			}
			rendered := renderMailTemplate(old, templateRenderData{To: "dev@example.test"})
			styles, fallback := extractSafeEmailStyles(policy.Sanitize(rendered.HTML))
			if len(styles) != 1 || !strings.Contains(styles[0], noticeTypography) || !strings.Contains(fallback, "font-size: 24px") || !strings.Contains(fallback, "font-size: 16px") {
				t.Fatalf("%s: reader sizing or inline fallback missing", base.Key)
			}
			custom := old
			custom.BodyHTML = strings.Replace(old.BodyHTML, "font-size: 24px", "font-size: 26px", 1)
			if got := templateView(custom); !got.Customized || got.BodyHTML != custom.BodyHTML {
				t.Fatalf("%s: custom heading size overwritten", base.Key)
			}
		}
	}
}

func TestMailTemplateSingleFormatAlternatives(t *testing.T) {
	a, client, _ := newAdminPaginationTest(t)
	const path = "/api/admin/mail-templates/smtp_test"
	const to = "dev+ops@example.test"
	for _, tc := range []struct {
		name, text, rich, wantText string
		wantHTML                   []string
	}{
		{
			name:     "aligned plain report",
			text:     "{{to}}\r\n\r\nPlan    10\r\nMail    20\r</p><img src=x>",
			wantText: to + "\r\n\r\nPlan    10\r\nMail    20\r</p><img src=x>",
			wantHTML: []string{"monospace", "pre-wrap", to + "<br><br>Plan    10<br>Mail    20<br>&lt;/p&gt;&lt;img src=x&gt;"},
		},
		{
			name:     "right to left prose",
			text:     "مرحباً\n{{to}}\n消息已送达。",
			wantText: "مرحباً\n" + to + "\n消息已送达。",
			wantHTML: []string{`dir="rtl"`, "line-height", "max-width", "مرحباً<br>" + to + "<br>消息已送达。"},
		},
		{
			name:     "reader auto-links",
			text:     "查看 https://example.test/settings 了解详情。",
			wantText: "查看 https://example.test/settings 了解详情。",
			wantHTML: []string{"body.bm-plain > p a[href] { color: light-dark(", "a[href]:focus-visible", "查看 https://example.test/settings 了解详情。"},
		},
		{
			name:     "structured HTML",
			rich:     `<h1>A &amp; B</h1><ol><li>{{to}}</li><li><a href="https://example.test/">查看</a></li></ol><p><img alt="进度" src="cid:progress">&amp;lt;</p><script>bad()</script>`,
			wantText: "A & B\n\n1. " + to + "\n2. 查看\n\n进度 &lt;",
			wantHTML: []string{"<h1>A &amp; B</h1>", "<ol>", `alt="进度"`},
		},
		{
			name: "explicit alternatives",
			text: "Plain {{to}}", rich: "<p>Rich {{to}}</p>",
			wantText: "Plain " + to, wantHTML: []string{"<p>Rich " + to + "</p>"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			draft := mailTemplateUpdate{Subject: "Report", BodyText: tc.text, BodyHTML: tc.rich}
			var preview struct{ BodyText, BodyHTML string }
			if code := client.do("POST", path+"/preview", map[string]any{"draft": draft, "to": to}, &preview); code != 200 {
				t.Fatal(code)
			}
			if preview.BodyText != tc.wantText || strings.Contains(preview.BodyHTML, "bad()") {
				t.Fatalf("unexpected preview text %q or unsanitized HTML", preview.BodyText)
			}
			if tc.rich == "" {
				for _, want := range []string{`<body class="bm-plain"`, "color-scheme: light dark", "unicode-bidi: plaintext", "overflow-wrap: anywhere"} {
					if !strings.Contains(preview.BodyHTML, want) {
						t.Fatalf("generated alternative lost %q after sanitization", want)
					}
				}
			} else if strings.Contains(preview.BodyHTML, "bm-plain") {
				t.Fatal("explicit HTML must retain its own layout")
			}
			for _, want := range tc.wantHTML {
				if !strings.Contains(preview.BodyHTML, want) {
					t.Fatalf("missing %q in preview", want)
				}
			}
			if code := client.do("POST", path, draft, nil); code != 200 {
				t.Fatal(code)
			}
			msg := deliverSMTPTestMail(t, a, client, to)
			if msg.BodyText != preview.BodyText || msg.BodyHTML != preview.BodyHTML {
				t.Fatal("preview and delivered alternatives differ")
			}
		})
	}
}

func TestMailTemplateRevisionGuardsUpdateAndReset(t *testing.T) {
	a, client, _ := newAdminPaginationTest(t)
	now := a.now().UTC()
	a.setNow(func() time.Time { return now })
	const listPath = "/api/admin/mail-templates"
	const path = listPath + "/smtp_test"
	read := func() mailTemplateView {
		t.Helper()
		var list struct{ Items []mailTemplateView }
		if status := client.do("GET", listPath, nil, &list); status != 200 {
			t.Fatal(status)
		}
		for _, item := range list.Items {
			if item.Key == smtpTestTemplateKey {
				return item
			}
		}
		t.Fatal("template missing")
		return mailTemplateView{}
	}
	original := read()
	if original.Customized || original.Revision == "" {
		t.Fatal(original)
	}
	edit := map[string]string{"subject": "first", "bodyText": "message", "revision": original.Revision}
	var first, second mailTemplateView
	if status := client.do("POST", path, edit, &first); status != 200 || !first.Customized || first.Revision == original.Revision || read().Revision != first.Revision {
		t.Fatal(status, first)
	}
	edit["subject"] = "second"
	if status := client.do("POST", path, edit, nil); status != 409 {
		t.Fatal(status)
	}
	if status := client.do("POST", path+"/reset", map[string]string{"revision": original.Revision}, nil); status != 409 {
		t.Fatal(status)
	}
	if read().Subject != "first" {
		t.Fatal("stale write applied")
	}
	edit["revision"] = first.Revision
	if status := client.do("POST", path, edit, &second); status != 200 || second.Revision == first.Revision || second.Subject != "second" || !second.UpdatedAt.After(*first.UpdatedAt) {
		t.Fatal(status, second)
	}
	var reset mailTemplateView
	if status := client.do("POST", path+"/reset", map[string]string{"revision": second.Revision}, &reset); status != 200 || reset.Customized || reset.Subject != original.Subject || reset.Revision == original.Revision || reset.Revision != read().Revision {
		t.Fatal(status, reset)
	}
	delete(edit, "revision")
	if status := client.do("POST", path, edit, nil); status != 200 {
		t.Fatal(status)
	}
	if status := client.do("POST", path+"/reset", nil, nil); status != 200 || read().Customized {
		t.Fatal(status)
	}
	if status := client.do("POST", listPath+"/unknown", edit, nil); status != 404 {
		t.Fatal(status)
	}
}

func TestMailTemplateWriteRechecksAdminSession(t *testing.T) {
	for _, suffix := range []string{"", "/reset"} {
		a, client, _ := newAdminPaginationTest(t)
		const path = "/api/admin/mail-templates/welcome"
		if status := client.do("POST", path, map[string]string{"subject": "keep", "bodyText": "text"}, nil); status != 200 {
			t.Fatal(status)
		}
		instance := interleaveBeforeTransaction(t, a, func() {
			if _, err := a.db.Exec("DELETE FROM sessions"); err != nil {
				t.Fatal(err)
			}
		})
		body := `{"subject":"unexpected","bodyText":"text"}`
		if suffix != "" {
			body = ""
		}
		req := httptest.NewRequest("POST", path+suffix, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.AddCookie(client.cookie)
		w := httptest.NewRecorder()
		instance.Router().ServeHTTP(w, req)
		saved, err := a.mailTemplate(t.Context(), "welcome")
		if err != nil || saved.Subject != "keep" || w.Code != 401 || w.Header().Get("X-BlueMail-Session") != "expired" {
			t.Fatalf("%s: %v %s %d %s", suffix, err, saved.Subject, w.Code, w.Body.String())
		}
	}
}

func TestMailTemplatePreviewSavedDraftAndDefault(t *testing.T) {
	a, client, _ := newAdminPaginationTest(t)
	const path = "/api/admin/mail-templates/smtp_test"
	const preview = path + "/preview"
	var saved mailTemplateView
	if status := client.do("POST", path, map[string]string{"subject": "saved {{to}}", "bodyText": "user {{from}}"}, &saved); status != 200 {
		t.Fatal(status)
	}
	var out struct{ Subject, BodyText, BodyHTML, From, To, Revision string }
	if status := client.do("POST", preview, map[string]any{}, &out); status != 200 || out.Revision != saved.Revision || out.Subject != "saved "+a.config().AdminEmail || out.BodyText != "user "+a.config().AdminEmail {
		t.Fatal(status, out)
	}
	draft := map[string]string{"subject": "hello {{to}}\r\n", "bodyHtml": `<p onclick="bad()">{{from}} &amp; {{to}}</p><script>bad()</script>`}
	const to = "dev&ops@example.org"
	if status := client.do("POST", preview, map[string]any{"to": to, "draft": draft}, &out); status != 200 || out.Subject != "hello "+to || out.BodyText != a.config().AdminEmail+" & "+to || strings.Contains(out.BodyHTML, "bad") || !strings.Contains(out.BodyHTML, "dev&amp;ops@example.org") {
		t.Fatal(status, out)
	}
	if status := client.do("POST", preview, map[string]bool{"defaults": true}, &out); status != 200 || out.Subject != "BlueMail Email SMTP 测试" || strings.Contains(out.BodyText, "{{") {
		t.Fatal(status, out)
	}
	for _, req := range []map[string]any{{"draft": draft, "defaults": true}, {"draft": map[string]string{"subject": "unsafe", "bodyHtml": "<script>x</script>"}}, {"to": "not-email"}, {"to": "one@example.org\r\nBcc: two@example.org"}, {"smtpPassword": "unknown"}} {
		if status := client.do("POST", preview, req, nil); status != 400 {
			t.Fatal(status, req)
		}
	}
	draft["revision"] = "stale"
	if status := client.do("POST", preview, map[string]any{"draft": draft}, nil); status != 409 {
		t.Fatal(status)
	}
	tpl, err := a.mailTemplate(t.Context(), smtpTestTemplateKey)
	if err != nil || templateView(tpl).Revision != saved.Revision {
		t.Fatal("preview modified saved template", err)
	}
	if status := client.do("POST", "/api/admin/mail-templates/missing/preview", map[string]any{}, nil); status != 404 {
		t.Fatal(status)
	}
}

func TestMailTemplatePreviewRequiresViewPermission(t *testing.T) {
	_, admin, _ := newAdminPaginationTest(t)
	const path = "/api/admin/mail-templates/welcome"
	for _, tc := range []struct {
		email, permission string
		status            int
	}{{"view@example.test", PermissionTemplatesView, 200}, {"edit@example.test", PermissionDomainsView, 403}} {
		group := createPermissionGroupAsAdmin(t, admin, tc.permission, []string{tc.permission})
		createUserWithGroups(t, admin, tc.email, []string{group})
		user := loginAs(t, admin.server, tc.email, "Password123!")
		if status := user.do("POST", path+"/preview", map[string]any{}, nil); status != tc.status {
			t.Fatal(tc.permission, status)
		}
		if status := user.do("POST", path, map[string]string{"subject": "forbidden", "bodyText": "text"}, nil); status != 403 {
			t.Fatal(status)
		}
	}
}

func TestMailTemplateRollsBackUnexpectedStoredRevision(t *testing.T) {
	a, client, _ := newAdminPaginationTest(t)
	const path = "/api/admin/mail-templates/smtp_test"
	var original mailTemplateView
	if code := client.do("POST", path, map[string]string{"subject": "before", "bodyText": "original"}, &original); code != 200 {
		t.Fatal(code)
	}
	for _, tc := range []struct{ path, change string }{
		{path, "body_text='rewritten'"},
		{path + "/reset", "updated_at=OLD.updated_at"},
	} {
		if _, err := a.db.Exec("CREATE TRIGGER change_template AFTER UPDATE OF subject ON mail_templates BEGIN UPDATE mail_templates SET " + tc.change + " WHERE key=NEW.key; END"); err != nil {
			t.Fatal(err)
		}
		payload := map[string]string{"revision": original.Revision}
		if tc.path == path {
			payload["subject"], payload["bodyText"] = "edit", "changed"
		}
		if code := client.do("POST", tc.path, payload, nil); code != 500 {
			t.Errorf("%s returned %d, want 500", tc.path, code)
		}
		stored, err := a.mailTemplate(t.Context(), smtpTestTemplateKey)
		if err != nil || templateView(stored).Revision != original.Revision {
			t.Fatalf("unexpected template change after failed save: %v", err)
		}
		if _, err := a.db.Exec("DROP TRIGGER change_template"); err != nil {
			t.Fatal(err)
		}
	}
}

func TestMailTemplateExpiryRollsBackUpdateAndReset(t *testing.T) {
	a, counts := countedAdminApp(t)
	user, _ := defaultAdminUserAndMailbox(t, a)
	call := sessionWriteRequests(t, a, counts, user.ID)
	const path = "/api/admin/mail-templates/welcome"
	if w := call("POST", path, `{"subject":"keep","bodyText":"original"}`, false); w.Code != 200 {
		t.Fatalf("seed status=%d", w.Code)
	}
	revision := func() string {
		t.Helper()
		tpl, err := a.mailTemplate(t.Context(), "welcome")
		if err != nil {
			t.Fatal(err)
		}
		return templateView(tpl).Revision
	}
	before := revision()
	for _, tc := range []struct{ suffix, body string }{
		{"", `{"subject":"edit","bodyText":"changed"}`},
		{"/reset", ""},
	} {
		call("POST", path+tc.suffix, tc.body, true)
		if revision() != before {
			t.Errorf("expired POST %s changed the stored template revision", path+tc.suffix)
		}
	}
	if w := call("POST", path+"/reset", `{"revision":"`+before+`"}`, false); w.Code != 200 || revision() == before {
		t.Fatalf("retry status=%d", w.Code)
	}
}
