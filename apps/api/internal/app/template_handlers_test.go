package app

import (
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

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
