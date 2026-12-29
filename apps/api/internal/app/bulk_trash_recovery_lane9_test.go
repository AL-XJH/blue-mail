package app

import (
	"bytes"
	"encoding/base64"
	"net/http"
	"os"
	"slices"
	"strings"
	"testing"
)

// A stale starred page can contain mail another client already trashed. Replay
// the original move after a partial commit, then restore only the failed row.
func TestLane9BulkTrashRetryThroughMaildirSync(t *testing.T) {
	a, client, box := newAdminPaginationTest(t)
	root := t.TempDir()
	a.updateConfig(func(cfg *Config) { cfg.MaildirRoot = root })
	ctx := t.Context()
	inbox, err := a.ensureFolder(ctx, box.ID, "Inbox")
	if err != nil {
		t.Fatal(err)
	}
	type copyState struct {
		id, part, path, content string
		raw                     []byte
	}
	insert := func(subject string) copyState {
		t.Helper()
		row := copyState{content: "attachment of " + subject}
		files := []AttachmentInput{{Filename: "stock.txt", ContentType: "text/plain", ContentBase64: base64.StdEncoding.EncodeToString([]byte(row.content))}}
		row.id = insertSearchProbeMessage(t, a, box.ID, inbox, "<"+subject+"@example.test>", subject, nil, files)
		if err := a.writeMessageToNewMaildirFolder(ctx, row.id, inbox); err != nil {
			t.Fatal(err)
		}
		if err := a.db.QueryRow("SELECT id,storage_path FROM attachments WHERE message_id=?", row.id).Scan(&row.part, &row.path); err != nil {
			t.Fatal(err)
		}
		raw, err := os.ReadFile(trackedRawPath(t, a, row.id))
		if err != nil || len(raw) == 0 {
			t.Fatalf("read initial MIME: %v", err)
		}
		row.raw = raw
		return row
	}
	blocked, moved, prior := insert("blocked"), insert("moved"), insert("prior")
	bulk := func(action string, ids []string, updated int, missing, failed, codes []string) {
		t.Helper()
		var result struct {
			OK              bool
			Updated         int
			Failed, Missing []string
			FailureDetails  []bulkFailureDetail
			Error           string
		}
		status := client.do("POST", "/api/mail/messages/bulk", map[string]any{"action": action, "ids": ids}, &result)
		if status != http.StatusOK || result.OK != (len(failed) == 0) || result.Updated != updated || result.Missing == nil || result.Failed == nil || !slices.Equal(result.Missing, missing) || !slices.Equal(result.Failed, failed) || len(result.FailureDetails) != len(failed) {
			t.Fatalf("%s status=%d result=%+v", action, status, result)
		}
		for i, detail := range result.FailureDetails {
			if detail.ID != failed[i] || detail.Code != codes[i] || detail.Message == "" || strings.Contains(detail.Message+result.Error, "lane9-db-error") {
				t.Fatalf("%s unexpected failure detail: %+v", action, detail)
			}
		}
	}
	bulk("star", []string{blocked.id, moved.id, prior.id}, 3, nil, nil, nil)
	bulk("read", []string{moved.id}, 1, nil, nil, nil)
	bulk("trash", []string{prior.id}, 1, nil, nil, nil)
	state := func(row copyState) maildirMessageState {
		t.Helper()
		s, err := a.maildirMessageState(ctx, row.id)
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	check := func(want map[string]string) {
		t.Helper()
		if _, err := a.syncMaildirOnceDetailed(ctx); err != nil {
			t.Fatal(err)
		}
		page := getMailMessagePage(t, client, "/api/mail/starred?mailboxId="+box.ID+"&filter=attachments")
		if page.TotalCount != len(want) || len(page.Items) != len(want) {
			t.Fatalf("starred count=%d items=%d want %d", page.TotalCount, len(page.Items), len(want))
		}
		listed := map[string]MailMessage{}
		for _, item := range page.Items {
			listed[item.ID] = item
		}
		for _, row := range []copyState{blocked, moved, prior} {
			folder, keep := want[row.id]
			if !keep {
				continue
			}
			msg := listed[row.id]
			s := state(row)
			if msg.Folder != folder || !msg.IsStarred || msg.IsRead != (row.id == moved.id) || msg.FolderID != s.FolderID || msg.IMAPUID != s.IMAPUID || msg.IMAPModSeq != s.IMAPModSeq {
				t.Fatalf("%s folder=%q read=%v starred=%v uid=%d modseq=%d state=%+v", row.id, msg.Folder, msg.IsRead, msg.IsStarred, msg.IMAPUID, msg.IMAPModSeq, s)
			}
			raw, err := os.ReadFile(s.RawPath)
			if err != nil || !bytes.Equal(raw, row.raw) {
				t.Fatalf("changed raw mail %s: %v", row.id, err)
			}
			data, err := os.ReadFile(row.path)
			if err != nil || string(data) != row.content {
				t.Fatalf("changed attachment %s: %v", row.part, err)
			}
			var detail MailMessage
			status := client.do("GET", "/api/mail/messages/"+row.id+"?markRead=0", nil, &detail)
			if status != 200 || len(detail.Attachments) != 1 || detail.Attachments[0].ID != row.part || detail.Folder != folder {
				t.Fatalf("%s detail status=%d folder=%q attachments=%d", row.id, status, detail.Folder, len(detail.Attachments))
			}
		}
	}
	check(map[string]string{blocked.id: "Inbox", moved.id: "Inbox", prior.id: "Trash"})
	original, archived := state(blocked), state(prior)
	// Fail the SQL commit after the file rename. The next row must still move.
	if _, err := a.db.Exec(`CREATE TRIGGER lane9_fail_move BEFORE UPDATE OF folder_id ON messages
 WHEN OLD.subject='blocked' AND NEW.folder_id<>OLD.folder_id
 BEGIN SELECT RAISE(ABORT,'lane9-db-error'); END`); err != nil {
		t.Fatal(err)
	}
	ids := []string{prior.id, blocked.id, "vanished", moved.id, blocked.id}
	bulk("trash", ids, 1, []string{"vanished"}, []string{prior.id, blocked.id}, []string{"already_in_folder", "local_update_failed"})
	check(map[string]string{blocked.id: "Inbox", moved.id: "Trash", prior.id: "Trash"})
	if state(blocked) != original || state(prior) != archived {
		t.Fatal("failed rows changed after sync")
	}
	committed := state(moved)
	if _, err := a.db.Exec("DROP TRIGGER lane9_fail_move"); err != nil {
		t.Fatal(err)
	}
	bulk("trash", ids, 1, []string{"vanished"}, []string{prior.id, moved.id}, []string{"already_in_folder", "already_in_folder"})
	check(map[string]string{blocked.id: "Trash", moved.id: "Trash", prior.id: "Trash"})
	if state(prior) != archived || state(moved) != committed {
		t.Fatal("replay changed previously moved mail")
	}
	bulk("untrash", []string{blocked.id}, 1, nil, nil, nil)
	bulk("delete", []string{moved.id}, 1, nil, nil, nil)
	check(map[string]string{blocked.id: "Inbox", prior.id: "Trash"})
	if state(blocked).IMAPUID <= original.IMAPUID || state(prior) != archived {
		t.Fatal("restore reused an Inbox UID or changed unrelated mail")
	}
	for _, path := range []string{committed.RawPath, moved.path} {
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Fatalf("deleted file remains: %v", err)
		}
	}
	for _, path := range []string{"messages/" + moved.id, "attachments/" + moved.part} {
		if status := client.do("GET", "/api/mail/"+path, nil, nil); status != http.StatusNotFound {
			t.Fatalf("%s after permanent deletion: %d", path, status)
		}
	}
}
