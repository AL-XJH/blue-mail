package app

import (
	"errors"
	"strings"
	"testing"
)

func TestInsertMessageChargesStoredUTF8BodyBytes(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	_, mb := defaultAdminUserAndMailbox(t, a)
	folder := reconcileTestFolder(t, a, mb.ID, "Inbox", "inbox")
	ctx := t.Context()
	msg := storedMessage{MailboxID: mb.ID, FolderID: folder, MessageUID: newID("uid"), MessageID: "<bytes@example.test>", ReceivedAt: a.now(), SentAt: a.now(), From: "sender@example.test", BodyText: "a\xffb", BodyHTML: "<p>\xff</p>"}
	attachments := []AttachmentInput{{Filename: "hello.txt", ContentBase64: "aGk="}}
	id, err := a.insertMessage(ctx, msg, attachments)
	if err != nil {
		t.Fatal(err)
	}
	var body, html string
	var size, used int
	if err := a.db.QueryRow("SELECT body_text,body_html,size_bytes FROM messages WHERE id=?", id).Scan(&body, &html, &size); err != nil {
		t.Fatal(err)
	}
	if body != "a�b" || html != "<p>�</p>" || size != len(body)+len(html)+2 {
		t.Errorf("stored %q and %q plus two bytes, charged %d", body, html, size)
	}
	if _, err := a.db.Exec("UPDATE mailboxes SET quota_mb=1 WHERE id=?", mb.ID); err != nil {
		t.Fatal(err)
	}
	if err := a.db.QueryRow("SELECT SUM(size_bytes) FROM messages WHERE mailbox_id=?", mb.ID).Scan(&used); err != nil {
		t.Fatal(err)
	}
	msg.MessageUID = newID("uid")
	msg.MessageID = "<quota@example.test>"
	msg.BodyText = strings.Repeat("a", (1<<20)-used-1) + "\xff"
	msg.BodyHTML = ""
	if _, err := a.insertMessage(ctx, msg, nil); !errors.Is(err, errMailboxQuotaExceeded) {
		t.Fatalf("expected quota error after UTF-8 repair, got %v", err)
	}
}

func TestInsertMessageRejectsForeignFolder(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	_, mb := defaultAdminUserAndMailbox(t, a)
	ctx := t.Context()
	if _, err := a.db.Exec(`INSERT INTO mailboxes(id,user_id,domain_id,local_part,address,display_name,password_hash,created_at,updated_at)
 SELECT 'other',user_id,domain_id,'other','other@example.test',display_name,password_hash,created_at,updated_at FROM mailboxes WHERE id=?`, mb.ID); err != nil {
		t.Fatal(err)
	}
	folder, err := a.ensureFolder(ctx, "other", "Elsewhere")
	if err != nil {
		t.Fatal(err)
	}
	snapshot := func() imapMetadata {
		t.Helper()
		var meta imapMetadata
		if err := a.db.QueryRow("SELECT uid_next,highest_modseq FROM folders WHERE id=?", folder).Scan(&meta.UID, &meta.ModSeq); err != nil {
			t.Fatal(err)
		}
		return meta
	}
	before := snapshot()
	for _, box := range []string{mb.ID, ""} {
		msg := storedMessage{MailboxID: box, FolderID: folder, MessageUID: newID("uid"), MessageID: "<misfiled@example.test>", ReceivedAt: a.now(), SentAt: a.now(), From: "sender@example.test"}
		if id, err := a.insertMessage(ctx, msg, nil); err == nil || id != "" {
			t.Fatalf("accepted mailbox %q in foreign folder: id=%q err=%v", box, id, err)
		}
	}
	var count int
	if err := a.db.QueryRow("SELECT COUNT(*) FROM messages WHERE folder_id=?", folder).Scan(&count); err != nil || count != 0 || snapshot() != before {
		t.Fatalf("foreign folder changed: messages=%d err=%v", count, err)
	}
}
