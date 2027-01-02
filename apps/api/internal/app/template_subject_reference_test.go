package app

import (
	"html"
	"strings"
	"testing"
)

func TestMailTemplateBodyReferencesRenderedSubject(t *testing.T) {
	for _, tc := range []struct {
		name, subject, inputSubject, to, want string
	}{
		{"fixed", "Delivery report", "", "reader@example.test", "Delivery report"},
		{"variable", "Report for {{to}}", "", "dev&ops@example.test", "Report for dev&ops@example.test"},
		{"normalized", "First\r\nSecond", "", "reader@example.test", "First  Second"},
		{"input subject in title", "Re: {{subject}}", "Planning <next>", "reader@example.test", "Re: Planning <next>"},
		{"literal placeholder in value", "Report {{to}}", "", "{{from}}", "Report {{from}}"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tpl := MailTemplate{Subject: tc.subject, BodyText: "Title: {{subject}}", BodyHTML: "<p>{{subject}}</p>"}
			got := renderMailTemplate(tpl, templateRenderData{Subject: tc.inputSubject, To: tc.to, From: "sender@example.test"})
			if got.Subject != tc.want || got.Text != "Title: "+tc.want || got.HTML != "<p>"+html.EscapeString(tc.want)+"</p>" {
				t.Fatalf("rendered title=%q text=%q html=%q; want subject %q", got.Subject, got.Text, got.HTML, tc.want)
			}
		})
	}
}

func TestMailTemplateSubjectReferencePreviewAndSMTP(t *testing.T) {
	a, client, _ := newAdminPaginationTest(t)
	const path = "/api/admin/mail-templates/smtp_test"
	const to = "dev+ops@example.test"
	const subject = "投递报告 · " + to
	draft := map[string]string{
		"subject":  "投递报告 · {{to}}",
		"bodyText": "{{subject}}",
		"bodyHtml": "<p>{{subject}}</p>",
	}
	var saved mailTemplateView
	if status := client.do("POST", path, draft, &saved); status != 200 {
		t.Fatal("save", status)
	}
	for _, useDraft := range []bool{false, true} {
		request := map[string]any{"to": to}
		if useDraft {
			request["draft"] = draft
		}
		var preview struct{ Subject, BodyText, BodyHTML string }
		if status := client.do("POST", path+"/preview", request, &preview); status != 200 || preview.Subject != subject || preview.BodyText != subject || !strings.Contains(preview.BodyHTML, html.EscapeString(subject)) {
			t.Errorf("draft=%t preview=%+v status=%d", useDraft, preview, status)
		}
	}
	delivered := deliverSMTPTestMail(t, a, client, to)
	if delivered.Subject != subject || delivered.BodyText != subject || !strings.Contains(delivered.BodyHTML, html.EscapeString(subject)) {
		t.Errorf("SMTP title=%q text=%q html=%q", delivered.Subject, delivered.BodyText, delivered.BodyHTML)
	}
	tpl, err := a.mailTemplate(t.Context(), smtpTestTemplateKey)
	if err != nil || templateView(tpl).Revision != saved.Revision {
		t.Fatalf("render changed the saved template: %v", err)
	}
}
