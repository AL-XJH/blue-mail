package app

import (
	"os"
	"strings"
	"testing"
)

func TestMailExtendedAttachmentNameWithoutCharsetPersists(t *testing.T) {
	a := benchNewApp(t)
	stopTestWorkers(a)
	_, mailbox := defaultAdminUserAndMailbox(t, a)
	inbox, err := a.ensureFolder(t.Context(), mailbox.ID, "Inbox")
	if err != nil {
		t.Fatal(err)
	}
	raw := strings.Join([]string{
		"From: sender@example.test", "To: " + mailbox.Address, "Subject: attachment name",
		"Message-ID: <empty-filename-charset@example.test>",
		"Content-Type: multipart/mixed; boundary=parts", "", "--parts",
		"Content-Type: text/plain", "", "visible body", "--parts",
		"Content-Type: text/csv", "Content-Disposition: attachment; filename*=''report%20Q1.csv",
		"", "column,value", "--parts--", "",
	}, "\r\n")
	msg, files, err := a.parseMaildirMessage([]byte(raw), mailbox.Address)
	if err != nil {
		t.Fatal(err)
	}
	msg.MailboxID, msg.FolderID, msg.MessageUID = mailbox.ID, inbox, "empty-charset"
	id, err := a.insertMessage(t.Context(), msg, files)
	if err != nil {
		t.Fatal(err)
	}
	stored, err := a.messageByID(t.Context(), id, true)
	if err != nil || len(stored.Attachments) != 1 || stored.Attachments[0].Filename != "report Q1.csv" {
		t.Fatalf("saved attachment filename missing: err=%v", err)
	}
	var path string
	if err := a.db.QueryRow("SELECT storage_path FROM attachments WHERE message_id=?", id).Scan(&path); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil || string(data) != "column,value" {
		t.Errorf("stored attachment bytes changed: err=%v", err)
	}
}

func TestMailExtendedAttachmentNamesWithoutCharset(t *testing.T) {
	for _, tc := range []struct{ name, media, disposition, want string }{
		{"single", "text/plain", "attachment; filename*=''report%20Q1.csv", "report Q1.csv"},
		{"language only", "text/plain", "attachment; filename*='en'report%20Q1.csv", "report Q1.csv"},
		{"continuations", "text/plain", "attachment; filename*2=.csv; filename*0*=''report%20; filename*1*=Q1%2B2", "report Q1+2.csv"},
		{"quoted continuation", "text/plain", `attachment; filename*0*='en'report%20; filename*1="Q1.csv"`, "report Q1.csv"},
		{"content type", "text/plain; name*=''report%20Q1.csv", "attachment", "report Q1.csv"},
		{"prefer extended", "text/plain", "attachment; filename=backup.txt; filename*=''report%20Q1.csv", "report Q1.csv"},
		{"literal encoded word", "text/plain", "attachment; filename*=''%3D%3Futf-8%3FQ%3Fnotes%3F%3D.txt", "=?utf-8?Q?notes?=.txt"},
		{"missing second separator", "text/plain", "attachment; filename=backup.txt; filename*='report%20Q1.csv", "backup.txt"},
		{"invalid percent", "text/plain", "attachment; filename=backup.txt; filename*=''report%Q1.csv", "backup.txt"},
		{"unknown bytes", "text/plain", "attachment; filename=backup.txt; filename*=''caf%E9.csv", "backup.txt"},
		{"unknown bytes in later segment", "text/plain", "attachment; filename=backup.txt; filename*0*=''caf; filename*1*=%E9.csv", "backup.txt"},
		{"plain continuation encoded word", "text/plain", `attachment; filename*0="=?utf-8?Q?notes?="; filename*1=.txt`, "notes.txt"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			raw := strings.Join([]string{
				"Content-Type: multipart/mixed; boundary=parts", "", "--parts",
				"Content-Type: text/plain", "", "visible body", "--parts",
				"Content-Type: " + tc.media, "Content-Disposition: " + tc.disposition,
				"", "file bytes", "--parts--", "",
			}, "\r\n")
			msg, files, err := parseExternalIMAPRawForSnippet([]byte(raw))
			if err != nil || msg.BodyText != "visible body" || len(files) != 1 {
				t.Fatalf("body=%q files=%d err=%v", msg.BodyText, len(files), err)
			}
			data, err := files[0].contentBytes()
			if err != nil || string(data) != "file bytes" || files[0].Filename != tc.want {
				t.Errorf("filename=%q want=%q file content unchanged=%t err=%v", files[0].Filename, tc.want, string(data) == "file bytes", err)
			}
		})
	}
}
