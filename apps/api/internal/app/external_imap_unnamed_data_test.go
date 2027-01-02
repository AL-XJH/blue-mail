package app

import (
	"encoding/base64"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/emersion/go-imap/v2"
)

func TestExternalIMAPUnnamedDataParts(t *testing.T) {
	a, _, admin := newExternalReadSyncTestApp(t)
	user, mailbox := defaultAdminUserAndMailbox(t, a)
	account, _, _ := seedExternalReadSyncAccount(t, a, mailbox.ID, user.ID, false, nil)
	if _, err := a.db.Exec("UPDATE external_imap_accounts SET storage_mode='remote' WHERE id=?", account); err != nil {
		t.Fatal(err)
	}
	client := newDeliveryIMAPClient(t, imap.CapSet{imap.CapIMAP4rev1: {}, imap.CapUIDPlus: {}})
	a.externalIMAP = remoteAttachmentTestFactory{remoteAttachmentTestClient{&goExternalIMAPClient{client: client}}}
	fixtures := []struct{ kind, filename, content string }{
		{"text/calendar", "invite.ics", "BEGIN:VCALENDAR\r\nVERSION:2.0\r\nEND:VCALENDAR"},
		{"text/vcard", "contact.vcf", "BEGIN:VCARD\r\nVERSION:4.0\r\nFN:Example\r\nEND:VCARD"},
		{"text/x-vcard", "contact.vcf", "BEGIN:VCARD\r\nFN:Other\r\nEND:VCARD"},
		{"text/csv", "report.csv", "name,count\r\n茶,3"},
		{"text/tab-separated-values", "report.tsv", "name\tcount\r\nTea\t4"},
		{"text/rfc822-headers", "original-headers.txt", "From: sender@example.test\r\nSubject: Report"},
	}
	var raw strings.Builder
	raw.WriteString("From: sender@example.test\r\nSubject: Unnamed exports\r\nMIME-Version: 1.0\r\nContent-Type: multipart/mixed; boundary=data\r\n\r\n" +
		"--data\r\nContent-Type: text/plain\r\n\r\nExports attached\r\n")
	for _, fixture := range fixtures {
		fmt.Fprintf(&raw, "--data\r\nContent-Type: %s\r\nContent-Transfer-Encoding: base64\r\n\r\n%s\r\n",
			fixture.kind, base64.StdEncoding.EncodeToString([]byte(fixture.content)))
	}
	raw.WriteString("--data\r\nContent-Type: text/x-other\r\n\r\nnot an export\r\n--data--\r\n")
	parsed, localParts, err := parseExternalIMAPRawForSnippet([]byte(raw.String()))
	if err != nil || parsed.BodyText != "Exports attached" || len(localParts) != len(fixtures) {
		t.Fatalf("local MIME result: text=%q attachments=%d err=%v", parsed.BodyText, len(localParts), err)
	}
	appendCmd := client.Append("INBOX", int64(raw.Len()), nil)
	if _, err := io.WriteString(appendCmd, raw.String()); err != nil {
		t.Fatal(err)
	}
	if err := appendCmd.Close(); err != nil {
		t.Fatal(err)
	}
	appended, err := appendCmd.Wait()
	if err != nil {
		t.Fatal(err)
	}
	id := encodeExternalRemoteID("INBOX", uint32(appended.UID))
	var page struct{ Items []MailMessage }
	if status := admin.do(http.MethodGet, "/api/mail/external-accounts/"+account+"/messages?folder=INBOX", nil, &page); status != http.StatusOK || len(page.Items) != 1 || !page.Items[0].HasAttachments {
		t.Errorf("summary: status=%d items=%+v", status, page.Items)
	}
	var detail MailMessage
	if status := admin.do(http.MethodGet, "/api/mail/external-accounts/"+account+"/messages/"+id, nil, &detail); status != http.StatusOK || !detail.HasAttachments || len(detail.Attachments) != len(fixtures) {
		t.Errorf("detail: status=%d hasAttachments=%t attachments=%+v", status, detail.HasAttachments, detail.Attachments)
	}
	for i, fixture := range fixtures {
		partID := fmt.Sprint(i + 2)
		if i < len(detail.Attachments) {
			att := detail.Attachments[i]
			if att.ID != partID || att.Filename != fixture.filename || att.ContentType != fixture.kind {
				t.Errorf("part %s: name=%q type=%q id=%q", partID, att.Filename, att.ContentType, att.ID)
			}
		}
		path := admin.server.URL + "/api/mail/external-accounts/" + account + "/attachments/" + id + "/" + partID
		req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, path, nil)
		if err != nil {
			t.Fatal(err)
		}
		req.AddCookie(admin.cookie)
		response, err := admin.server.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		content, err := io.ReadAll(response.Body)
		response.Body.Close()
		if err != nil || response.StatusCode != http.StatusOK || string(content) != fixture.content {
			t.Errorf("download %s: status=%d data=%q err=%v", partID, response.StatusCode, content, err)
		}
	}
}

func TestExternalIMAPUnnamedDataStructureEdges(t *testing.T) {
	for _, kind := range []string{"calendar", "vcard", "x-vcard", "csv", "tab-separated-values", "rfc822-headers", "plain", "html", "x-other"} {
		t.Run(kind, func(t *testing.T) {
			part := &imap.BodyStructureSinglePart{Type: "text", Subtype: kind, Encoding: "7bit"}
			if got := externalIMAPAttachmentPartsFromBodyStructure(part); len(got) != 0 {
				t.Fatalf("empty unnamed text became an attachment: %+v", got)
			}
			part.Size = 12
			part.Params = map[string]string{"name": "explicit.data"}
			parts := externalIMAPAttachmentPartsFromBodyStructure(part)
			if len(parts) != 1 || parts[0].Filename != "explicit.data" {
				t.Errorf("explicit name changed: %+v", parts)
			}
			part.Params = nil
			if kind == "plain" || kind == "html" || kind == "x-other" {
				if got := externalIMAPAttachmentPartsFromBodyStructure(part); len(got) != 0 {
					t.Errorf("body/unknown text became an attachment: %+v", got)
				}
			}
		})
	}
}
