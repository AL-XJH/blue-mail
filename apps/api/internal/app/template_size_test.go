package app

import (
	"net/http"
	"strconv"
	"strings"
	"testing"
)

func TestMailTemplateSaveRejectsUnpreviewableContent(t *testing.T) {
	a, client, _ := newAdminPaginationTest(t)
	const path = "/api/admin/mail-templates/smtp_test"
	const limit = 256 << 10
	for _, tc := range []struct {
		name         string
		draft        mailTemplateUpdate
		previewDraft bool
	}{
		{"large plain text", mailTemplateUpdate{Subject: "large", BodyText: strings.Repeat("x", 300<<10)}, false},
		{"generated HTML expansion", mailTemplateUpdate{Subject: "expanded", BodyText: strings.Repeat("x\n", 40<<10)}, true},
		{"generated plain text", mailTemplateUpdate{Subject: "html", BodyHTML: strings.Repeat("x", 140<<10)}, false},
		{"UTF-8 bytes", mailTemplateUpdate{Subject: "unicode", BodyText: strings.Repeat("邮", 50<<10)}, false},
		{"one byte over", mailTemplateUpdate{Subject: "s", BodyText: "t", BodyHTML: strings.Repeat("h", limit-1)}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var before mailTemplateView
			if code := client.do(http.MethodPost, path, map[string]string{"subject": "keep", "bodyText": "original body"}, &before); code != http.StatusOK {
				t.Fatalf("seed template: status=%d", code)
			}
			var result struct{ Error string }
			code := client.do(http.MethodPost, path, tc.draft, &result)
			if code != http.StatusRequestEntityTooLarge {
				previewCode := client.do(http.MethodPost, path+"/preview", map[string]any{}, nil)
				t.Errorf("save status=%d, want 413; saved preview status=%d", code, previewCode)
			} else if !strings.Contains(result.Error, strconv.Itoa(limit)) {
				t.Errorf("size error omits byte limit: %q", result.Error)
			}
			after, err := a.mailTemplate(t.Context(), smtpTestTemplateKey)
			if err != nil {
				t.Fatal(err)
			}
			if templateView(after).Revision != before.Revision {
				t.Error("rejected save changed the stored template or revision")
			}
			var preview struct{ Revision, Subject, BodyText string }
			if code := client.do(http.MethodPost, path+"/preview", map[string]any{}, &preview); code != http.StatusOK {
				t.Errorf("original preview status=%d, want 200", code)
			} else if preview.Revision != before.Revision || preview.Subject != "keep" || preview.BodyText != "original body" {
				t.Error("rejected save changed the original preview")
			}
			if tc.previewDraft {
				if code := client.do(http.MethodPost, path+"/preview", map[string]any{"draft": tc.draft}, &result); code != http.StatusRequestEntityTooLarge {
					t.Errorf("normalized draft preview status=%d, want 413", code)
				}
			}
		})
	}
}

func TestMailTemplateSaveSizeBoundaryRemainsPreviewable(t *testing.T) {
	a, client, _ := newAdminPaginationTest(t)
	const path = "/api/admin/mail-templates/smtp_test"
	const limit = 256 << 10
	for _, tc := range []struct {
		name    string
		size    int
		padding string
	}{
		{"below limit", limit - 1, ""},
		{"exact limit", limit, ""},
		{"trimmed content", limit, strings.Repeat(" ", 64)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			bodyHTML := strings.Repeat("h", tc.size-2)
			var saved mailTemplateView
			if code := client.do(http.MethodPost, path, map[string]string{
				"subject":  tc.padding + "s" + tc.padding,
				"bodyText": tc.padding + "t" + tc.padding,
				"bodyHtml": tc.padding + bodyHTML + tc.padding,
			}, &saved); code != http.StatusOK {
				t.Fatalf("save status=%d, want 200", code)
			}
			stored, err := a.mailTemplate(t.Context(), smtpTestTemplateKey)
			if err != nil {
				t.Fatal(err)
			}
			if size := len(stored.Subject) + len(stored.BodyText) + len(stored.BodyHTML); size != tc.size {
				t.Fatalf("stored size=%d, want %d", size, tc.size)
			}
			var preview struct{ Revision, Subject, BodyText, BodyHTML string }
			if code := client.do(http.MethodPost, path+"/preview", map[string]any{}, &preview); code != http.StatusOK {
				t.Fatalf("preview status=%d, want 200", code)
			}
			if preview.Revision != saved.Revision || preview.Subject != "s" || preview.BodyText != "t" || preview.BodyHTML != bodyHTML {
				t.Error("preview differs from the saved template")
			}
		})
	}
}

func TestMailTemplateLegacySizeErrorAllowsReduction(t *testing.T) {
	a, client, _ := newAdminPaginationTest(t)
	const path = "/api/admin/mail-templates/smtp_test"
	const limit = 256 << 10
	if _, err := a.db.Exec("UPDATE mail_templates SET subject=?,body_text=?,body_html=? WHERE key=?",
		"s", "t", strings.Repeat("h", limit-1), smtpTestTemplateKey); err != nil {
		t.Fatal(err)
	}
	before, err := a.mailTemplate(t.Context(), smtpTestTemplateKey)
	if err != nil {
		t.Fatal(err)
	}
	revision := templateView(before).Revision
	var result struct{ Error string }
	if code := client.do(http.MethodPost, path+"/preview", map[string]any{}, &result); code != http.StatusRequestEntityTooLarge {
		t.Fatalf("legacy preview status=%d, want 413", code)
	}
	for _, count := range []int{limit + 1, limit} {
		if !strings.Contains(result.Error, strconv.Itoa(count)) {
			t.Errorf("size error %q omits byte count %d", result.Error, count)
		}
	}
	after, err := a.mailTemplate(t.Context(), smtpTestTemplateKey)
	if err != nil || templateView(after).Revision != revision {
		t.Fatalf("preview changed the legacy template: %v", err)
	}
	var saved mailTemplateView
	if code := client.do(http.MethodPost, path, map[string]string{"subject": "reduced", "bodyText": "usable body", "revision": revision}, &saved); code != http.StatusOK {
		t.Fatalf("reduce legacy template status=%d, want 200", code)
	}
	var preview struct{ Revision, Subject, BodyText string }
	if code := client.do(http.MethodPost, path+"/preview", map[string]any{}, &preview); code != http.StatusOK {
		t.Fatalf("reduced preview status=%d, want 200", code)
	}
	if preview.Revision != saved.Revision || preview.Subject != "reduced" || preview.BodyText != "usable body" {
		t.Error("reduced preview differs from the saved template")
	}
}
