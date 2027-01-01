package app

import (
	"bytes"
	"encoding/base64"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

const calendarCIDInvitation = "\ufeffbegin:vcalendar\r\nVERSION:2.0\r\nBEGIN:VEVENT\r\nSUMMARY:Planning 会议\r\nEND:VEVENT\r\nend:vcalendar"

func calendarCIDAlternativeForTest(headers []string, payload string) []byte {
	lines := []string{
		"MIME-Version: 1.0", "Content-Type: multipart/alternative; boundary=alt", "",
		"--alt", "Content-Type: text/plain; charset=utf-8", "", "Meeting agenda",
		"--alt", "Content-Type: multipart/related; boundary=old", "",
		"--old", "Content-Type: text/html", "", "<p>Earlier body</p><img src=\"cid:old@example.test\">",
		"--old", "Content-Type: image/png; name=old.png", "Content-ID: <old@example.test>", "", "old resource", "--old--",
		"--alt",
	}
	lines = append(lines, headers...)
	lines = append(lines, "", payload,
		"--alt", "Content-Type: text/html; charset=utf-8", "", "<p>Meeting agenda</p>", "--alt--", "")
	return []byte(strings.Join(lines, "\r\n"))
}

func TestMIMEAlternativeKeepsCalendarWithContentID(t *testing.T) {
	for _, mediaType := range []string{"text/calendar", "application/ics", "application/icalendar"} {
		for _, tc := range []struct {
			name, disposition, transfer, filename string
			contentID                             bool
		}{
			{"unnamed", "", "7bit", "invite.ics", true},
			{"inline base64", "inline", "base64", "invite.ics", true},
			{"named inline", "inline; filename=meeting.ics", "base64", "meeting.ics", true},
			{"explicit attachment", "attachment; filename=meeting.ics", "7bit", "meeting.ics", true},
			{"without content ID", "", "7bit", "invite.ics", false},
		} {
			t.Run(mediaType+"/"+tc.name, func(t *testing.T) {
				headers := []string{"Content-Type: " + mediaType + "; charset=utf-8; method=REQUEST", "Content-Transfer-Encoding: " + tc.transfer}
				contentID := ""
				if tc.contentID {
					contentID = "invite@example.test"
					headers = append(headers, "Content-ID: <"+contentID+">")
				}
				if tc.disposition != "" {
					headers = append(headers, "Content-Disposition: "+tc.disposition)
				}
				payload := calendarCIDInvitation
				if tc.transfer == "base64" {
					payload = base64.StdEncoding.EncodeToString([]byte(payload))
				}
				msg, files, err := parseExternalIMAPRawForSnippet(calendarCIDAlternativeForTest(headers, payload))
				if err != nil || msg.BodyText != "Meeting agenda" || msg.BodyHTML != "<p>Meeting agenda</p>" || msg.Snippet != "Meeting agenda" {
					t.Fatalf("text=%q html=%q snippet=%q err=%v", msg.BodyText, msg.BodyHTML, msg.Snippet, err)
				}
				if len(files) != 1 {
					t.Fatalf("attachments=%d, want the calendar only; discarded=%v", len(files), msg.discardedMIMEAlternativeResources)
				}
				data, err := files[0].contentBytes()
				if err != nil || files[0].Filename != tc.filename || files[0].ContentType != mediaType || files[0].ContentID != contentID || string(data) != calendarCIDInvitation {
					t.Errorf("calendar name=%q type=%q contentID=%q bytes=%d err=%v", files[0].Filename, files[0].ContentType, files[0].ContentID, len(data), err)
				}
				if slices.Contains(msg.discardedMIMEAlternativeResources, "3") || !slices.Contains(msg.discardedMIMEAlternativeResources, "2.2") {
					t.Errorf("discarded sections=%v, want the old image and no calendar", msg.discardedMIMEAlternativeResources)
				}
			})
		}
	}
}

func TestMIMEAlternativeCalendarResourceFollowsRelatedBody(t *testing.T) {
	raw := strings.Join([]string{
		"Content-Type: multipart/alternative; boundary=alt", "",
		"--alt", "Content-Type: multipart/related; boundary=related", "",
		"--related", "Content-Type: text/html", "", "<p>Earlier body</p>",
		"--related", "Content-Type: text/calendar", "Content-ID: <related@example.test>", "", calendarCIDInvitation, "--related--",
		"--alt", "Content-Type: text/html", "", "<p>Selected body</p>", "--alt--", "",
	}, "\r\n")
	msg, files, err := parseExternalIMAPRawForSnippet([]byte(raw))
	if err != nil || msg.BodyHTML != "<p>Selected body</p>" || len(files) != 0 || !slices.Contains(msg.discardedMIMEAlternativeResources, "1.2") {
		t.Fatalf("html=%q files=%d discarded=%v err=%v", msg.BodyHTML, len(files), msg.discardedMIMEAlternativeResources, err)
	}
}

func TestMaildirImportCalendarWithContentID(t *testing.T) {
	a, mailbox, dir := prepareIncrementalMaildirTest(t)
	stopTestWorkers(a)
	_, client := testServerClient(t, a)
	const messageID = "<calendar-content-id@example.test>"
	raw := append([]byte("From: planner@example.test\r\nTo: "+mailbox.Address+"\r\nSubject: Meeting invitation\r\nMessage-ID: "+messageID+"\r\n"),
		calendarCIDAlternativeForTest([]string{
			"Content-Type: text/calendar; charset=utf-8; method=REQUEST", "Content-ID: <invite@example.test>",
			"Content-Disposition: inline", "Content-Transfer-Encoding: base64",
		}, base64.StdEncoding.EncodeToString([]byte(calendarCIDInvitation)))...)
	if err := os.WriteFile(filepath.Join(dir, "calendar-content-id.eml"), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	for scan, want := range []int{1, 0} {
		counts, err := a.syncMaildirOnceDetailed(t.Context())
		if err != nil || counts.Imported != want || counts.FileErrors != 0 {
			t.Fatalf("scan %d: counts=%+v err=%v", scan, counts, err)
		}
	}
	var id string
	if err := a.db.QueryRowContext(t.Context(), "SELECT id FROM messages WHERE mailbox_id=? AND message_id=?", mailbox.ID, messageID).Scan(&id); err != nil {
		t.Fatal(err)
	}
	var page mailMessagePage
	code := client.do(http.MethodGet, "/api/mail/messages?mailboxId="+mailbox.ID+"&q="+url.QueryEscape("has:calendar filename:invite.ics"), nil, &page)
	if code != http.StatusOK || page.TotalCount != 1 || len(page.Items) != 1 || page.Items[0].ID != id || !page.Items[0].HasAttachments {
		t.Errorf("calendar search: HTTP %d total=%d items=%d, want one invitation", code, page.TotalCount, len(page.Items))
	}
	var detail MailMessage
	code = client.do(http.MethodGet, "/api/mail/messages/"+id+"?markRead=0", nil, &detail)
	if code != http.StatusOK || detail.BodyText != "Meeting agenda" || detail.BodyHTML != "<p>Meeting agenda</p>" || len(detail.Attachments) != 1 {
		t.Fatalf("detail: HTTP %d text=%q html=%q attachments=%d", code, detail.BodyText, detail.BodyHTML, len(detail.Attachments))
	}
	att := detail.Attachments[0]
	if att.Filename != "invite.ics" || att.ContentID != "invite@example.test" || att.ContentType != "text/calendar" || att.SizeBytes != int64(len(calendarCIDInvitation)) {
		t.Errorf("calendar name=%q contentID=%q type=%q size=%d", att.Filename, att.ContentID, att.ContentType, att.SizeBytes)
	}
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, client.server.URL+"/api/mail/attachments/"+att.ID, nil)
	if err != nil {
		t.Fatal(err)
	}
	req.AddCookie(client.cookie)
	resp, err := client.server.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(resp.Body)
	if err != nil || resp.StatusCode != http.StatusOK || string(data) != calendarCIDInvitation {
		t.Errorf("download: HTTP %d bytes=%d err=%v", resp.StatusCode, len(data), err)
	}
	if storedRaw, err := os.ReadFile(trackedRawPath(t, a, id)); err != nil || !bytes.Equal(storedRaw, raw) {
		t.Errorf("import changed original MIME: %v", err)
	}
}
