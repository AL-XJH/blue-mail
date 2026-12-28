package app

import (
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The same mixed message can arrive before or after its filing rule is saved.
// An inline part with a damaged filename is still a file, even when it comes
// before the body and contains the exact word used by the rule.
func TestLane9MaildirCalendarRuleBeforeAndAfterImport(t *testing.T) {
	a, box, _, base, mb := maildirCrashFixture(t)
	stopTestWorkers(a)
	_, client := testServerClient(t, a)
	api := &testClient{t: t, server: client.server, bearer: createTestAPITokenWithScopes(t, client, "calendar-reader", []string{"messages:read"})}
	dir := filepath.Join(base, "new")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	const invitation = "\ufeffbegin:vcalendar\r\nVERSION:2.0\r\nBEGIN:VEVENT\r\nSUMMARY:Planning\r\nEND:VEVENT\r\nend:vcalendar"
	const note = "Conference notes for review. Fileonlymarker."
	const body = "Conference agenda"
	const other = "Personal agenda"
	deliver := func(name, visible string) {
		t.Helper()
		raw := strings.Join([]string{
			"From: planner@example.test", "To: " + mb.Address, "Subject: agenda " + name, "Message-ID: <" + name + "@example.test>",
			"MIME-Version: 1.0", "Content-Type: multipart/mixed; boundary=outer", "",
			"--outer", "Content-Type: text/plain; charset=utf-8", "Content-Disposition: inline; filename=work notes.txt", "", note,
			"--outer", "Content-Type: multipart/alternative; boundary=meeting", "",
			"--meeting", "Content-Type: text/plain; charset=utf-8", "", visible,
			"--meeting", "Content-Type: text/calendar; method=REQUEST; charset=utf-8", "", invitation,
			"--meeting--", "--outer--", "",
		}, "\r\n")
		if err := os.WriteFile(filepath.Join(dir, name), []byte(raw), 0600); err != nil {
			t.Fatal(err)
		}
	}
	scan := func(imported int) {
		t.Helper()
		counts, err := a.syncMaildirOnceDetailed(t.Context())
		if err != nil || counts.Imported != imported || counts.FileErrors != 0 {
			t.Fatalf("scan: imported=%d want=%d file errors=%d err=%v", counts.Imported, imported, counts.FileErrors, err)
		}
	}
	deliver("previous", body)
	deliver("previous-other", other)
	scan(2)
	var rule MailRule
	if code := client.do("POST", "/api/me/rules", map[string]any{
		"name": "File conference invitations", "mailboxId": box, "applyToExisting": true, "matchMode": "all",
		"conditions": []MailRuleCondition{
			{Field: "body", Operator: "contains", Value: "conference"},
			{Field: "attachment", Operator: "equals", Value: "invite.ics"},
			{Field: "attachment", Operator: "equals", Value: "text/plain"},
		},
		"actions": []MailRuleAction{{Type: "label", Value: "Meetings"}, {Type: "move", Value: "Archive"}, {Type: "star"}},
	}, &rule); code != 201 || rule.AppliedExistingCount != 1 || rule.AppliedExistingFailed != 0 {
		t.Fatalf("save rule status=%d applied=%d failed=%d", code, rule.AppliedExistingCount, rule.AppliedExistingFailed)
	}
	deliver("incoming", body)
	deliver("incoming-other", other)
	scan(2)
	scan(0)

	list := "/api/mail/messages?mailboxId=" + box + "&folder="
	open := "/api/open/v1/mailboxes/" + box + "/messages?folder=all&q="
	ids := map[string]string{}
	for _, tc := range []struct {
		folder, body, suffix string
		filed                bool
	}{
		{"Archive", body, "", true}, {"Inbox", other, "-other", false},
	} {
		page := getMailMessagePage(t, client, list+tc.folder+"&q=has%3Acalendar+filename%3Aattachment.bin+body%3Aagenda")
		if len(page.Items) != 2 || page.TotalCount != 2 {
			t.Fatalf("%s calendar hits=%d total=%d", tc.folder, len(page.Items), page.TotalCount)
		}
		for _, m := range page.Items {
			if m.IsStarred != tc.filed || m.IsRead || m.Snippet != tc.body || !m.HasAttachments || m.Folder != tc.folder {
				t.Fatalf("%s: starred=%t read=%t snippet=%q folder=%s", m.Subject, m.IsStarred, m.IsRead, m.Snippet, m.Folder)
			}
			if tc.filed && (len(m.Labels) != 1 || m.Labels[0].Name != "Meetings") || !tc.filed && len(m.Labels) != 0 {
				t.Fatalf("%s labels=%v", m.Subject, m.Labels)
			}
			ids[m.MessageID] = m.ID
		}
		for _, name := range []string{"previous", "incoming"} {
			key := "<" + name + tc.suffix + "@example.test>"
			if ids[key] == "" {
				t.Fatalf("%s missing %s", tc.folder, key)
			}
		}
		assertMailMessageIDs(t, getMailMessagePage(t, client, list+tc.folder+"&q=fileonlymarker").Items, nil)
	}
	assertMailMessageIDs(t, getMailMessagePage(t, api, open+"fileonlymarker").Items, nil)
	hits := getMailMessagePage(t, api, open+"conference")
	if len(hits.Items) != 2 || !pageHasMessageID(hits, "<previous@example.test>") || !pageHasMessageID(hits, "<incoming@example.test>") {
		t.Fatalf("Open API body matches=%d want the two invitations", len(hits.Items))
	}

	// A manual move back to Inbox must survive a full rescan without re-filing
	// the message or changing either download identity.
	id := ids["<incoming@example.test>"]
	detail := func() MailMessage {
		t.Helper()
		var m MailMessage
		if code := api.do("GET", "/api/open/v1/messages/"+id, nil, &m); code != 200 || m.BodyText != body || strings.Contains(m.BodyHTML, "Fileonlymarker") || len(m.Attachments) != 2 {
			t.Fatalf("detail: status=%d text=%q files=%d", code, m.BodyText, len(m.Attachments))
		}
		return m
	}
	before := detail()
	var result struct{ Updated int }
	if code := client.do("POST", "/api/mail/messages/bulk", map[string]any{"action": "unarchive", "ids": []string{id}}, &result); code != 200 || result.Updated != 1 {
		t.Fatalf("unarchive: status=%d updated=%d", code, result.Updated)
	}
	a.maildirRuns = maildirFullScanEvery - 1
	scan(0)
	after := detail()
	if before.Folder != "Archive" || after.Folder != "Inbox" || !after.IsStarred || after.IMAPModSeq <= 0 {
		t.Fatalf("after rescan: folder %s -> %s starred=%t", before.Folder, after.Folder, after.IsStarred)
	}
	assertMailMessageIDs(t, getMailMessagePage(t, client, list+"Inbox&q=has%3Acalendar+body%3Aconference").Items, []string{id})
	want := map[string]string{"invite.ics": invitation, "attachment.bin": note}
	oldIDs := map[string]string{}
	for _, att := range before.Attachments {
		oldIDs[att.Filename] = att.ID
	}
	for _, att := range after.Attachments {
		expected, ok := want[att.Filename]
		if !ok || att.ID == "" || att.ID != oldIDs[att.Filename] {
			t.Fatalf("unexpected attachment after rescan: %s id=%s", att.Filename, att.ID)
		}
		delete(want, att.Filename)
		req, err := http.NewRequestWithContext(t.Context(), "GET", client.server.URL+"/api/mail/attachments/"+att.ID, nil)
		if err != nil {
			t.Fatal(err)
		}
		req.AddCookie(client.cookie)
		resp, err := client.server.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		data, err := io.ReadAll(resp.Body)
		resp.Body.Close()
		if err != nil || resp.StatusCode != 200 || string(data) != expected {
			t.Fatalf("download %s: status=%d size=%d err=%v", att.Filename, resp.StatusCode, len(data), err)
		}
	}
}
