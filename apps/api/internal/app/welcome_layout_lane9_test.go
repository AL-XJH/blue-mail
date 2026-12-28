package app

import (
	"slices"
	"strings"
	"testing"

	"golang.org/x/net/html"
)

// Exercise the same welcome renderer used when provisioning the first mailbox.
// Resetting the template must not restyle mail that was already delivered.
func TestLane9WelcomePreviewAndInboxAcrossReset(t *testing.T) {
	a, admin, box := newAdminPaginationTest(t)
	const path = "/api/admin/mail-templates/welcome"
	const subject = "设置邮箱 · {{to}}"
	const text = `开始使用 & 设置

1. 核对 {{to}}
2. 阅读入门指南

来自 {{from}}`
	const markup = `<img src="https://assets.example.test/mark.png" alt="蓝色邮箱" width="32" height="32">
<h2>开始使用 &amp; 设置</h2>
<ol><li>核对 <strong>{{to}}</strong></li><li><a href="https://example.test/start?view=mail&amp;lang=zh">阅读入门指南</a></li></ol>
<p>来自 {{from}}</p>`
	draft := map[string]string{"subject": subject, "bodyText": text, "bodyHtml": markup}
	type rendered struct{ Subject, BodyText, BodyHTML, To, From string }
	preview := func(request map[string]any) rendered {
		t.Helper()
		var msg rendered
		if code := admin.do("POST", path+"/preview", request, &msg); code != 200 || msg.To != box.Address || msg.From != "system@blue-mail.local" {
			t.Fatalf("welcome preview status=%d from=%q to=%q", code, msg.From, msg.To)
		}
		return msg
	}
	defaults := preview(map[string]any{"defaults": true})
	if defaults.BodyText == "" || defaults.BodyHTML == "" {
		t.Fatal("missing built-in welcome alternative")
	}
	custom := preview(map[string]any{"draft": draft})
	wantText := `开始使用 & 设置

1. 核对 ` + box.Address + `
2. 阅读入门指南

来自 system@blue-mail.local`
	if custom.Subject != "设置邮箱 · "+box.Address || custom.BodyText != wantText {
		t.Fatalf("draft subject=%q text=%q", custom.Subject, custom.BodyText)
	}
	lane9CheckWelcomeStructure(t, custom.BodyHTML, box.Address)
	if code := admin.do("POST", path, draft, nil); code != 200 || preview(map[string]any{}) != custom {
		t.Fatalf("saved welcome differs from draft (HTTP %d)", code)
	}

	// Keep the originally provisioned message in the mailbox. Even when subjects
	// and timestamps coincide, only inspect the new arrival at each step.
	inbox := "/api/mail/messages?mailboxId=" + box.ID
	deliver := func(want rendered) string {
		t.Helper()
		before := getMailMessagePage(t, admin, inbox).Items
		if err := a.seedWelcomeMessage(t.Context(), box.ID); err != nil {
			t.Fatal(err)
		}
		after := getMailMessagePage(t, admin, inbox).Items
		if len(after) != len(before)+1 {
			t.Fatalf("inbox size %d -> %d", len(before), len(after))
		}
		for _, m := range after {
			if slices.ContainsFunc(before, func(old MailMessage) bool { return old.ID == m.ID }) {
				continue
			}
			summary := []rune(strings.Join(strings.Fields(want.BodyText), " "))
			if len(summary) > 160 {
				summary = append(summary[:160], '…')
			}
			if m.IsRead || m.Subject != want.Subject || m.Snippet != string(summary) {
				t.Fatalf("inbox subject=%q snippet=%q read=%v", m.Subject, m.Snippet, m.IsRead)
			}
			return m.ID
		}
		t.Fatal("missing new welcome message")
		return ""
	}
	customID := deliver(custom)
	if got := preview(map[string]any{"defaults": true}); got != defaults {
		t.Fatal("customization changed the default preview")
	}
	if code := admin.do("POST", path+"/reset", nil, nil); code != 200 || preview(map[string]any{}) != defaults {
		t.Fatalf("reset differs from built-in preview (HTTP %d)", code)
	}
	resetID := deliver(defaults)
	for _, prefix := range []string{"/api/admin/messages/", "/api/mail/messages/"} {
		for id, want := range map[string]rendered{customID: custom, resetID: defaults} {
			var m MailMessage
			code := admin.do("GET", prefix+id, nil, &m)
			if code != 200 || m.ID != id || m.Subject != want.Subject || m.BodyText != want.BodyText ||
				m.From != want.From || !slices.Equal(m.To, []string{want.To}) {
				t.Fatalf("%s status=%d subject=%q text=%q", prefix, code, m.Subject, m.BodyText)
			}
			if id == customID {
				lane9CheckWelcomeStructure(t, m.BodyHTML, box.Address)
			} else if m.BodyHTML != want.BodyHTML {
				t.Errorf("%s reset HTML differs from preview", prefix)
			}
		}
	}
}

func lane9CheckWelcomeStructure(t *testing.T, body, address string) {
	t.Helper()
	doc, err := html.Parse(strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	var content []string
	for node := range doc.Descendants() {
		if node.Type != html.ElementNode {
			continue
		}
		attr := func(key string) string {
			for _, a := range node.Attr {
				if a.Key == key {
					return a.Val
				}
			}
			return ""
		}
		switch node.Data {
		case "img":
			content = append(content, attr("alt"), attr("width")+"x"+attr("height"))
		case "h2", "li", "p":
			if node.Data == "li" && node.Parent.Data != "ol" {
				t.Fatal("steps lost ordered list semantics")
			}
			var label strings.Builder
			for child := range node.Descendants() {
				if child.Type == html.TextNode {
					label.WriteString(child.Data)
				}
			}
			content = append(content, node.Data+" "+label.String())
		case "a":
			content = append(content, attr("href"))
		}
	}
	want := []string{"蓝色邮箱", "32x32", "h2 开始使用 & 设置", "li 核对 " + address, "li 阅读入门指南", "https://example.test/start?view=mail&lang=zh", "p 来自 system@blue-mail.local"}
	if !slices.Equal(content, want) {
		t.Fatalf("welcome reading order=%q, want %q", content, want)
	}
}
