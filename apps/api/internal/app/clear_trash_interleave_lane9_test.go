package app

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
)

func TestLane9ClearTrashWithConcurrentMoves(t *testing.T) {
	a, client, box := newAdminPaginationTest(t)
	ctx := t.Context()
	root := t.TempDir()
	a.updateConfig(func(c *Config) { c.MaildirRoot = root })
	trash, err := a.ensureFolder(ctx, box.ID, "Trash")
	if err != nil {
		t.Fatal(err)
	}
	late, _, _ := insertInboxMessage(t, a, ctx, box.ID, "<arriving@example.test>", false)
	const selected, restored = "clear-first", "clear-second"
	insertBulkTestMessage(t, a, box.ID, trash, restored, 105, false, false)
	restoredPath, err := a.storeAttachmentBytesWithDB(ctx, a.db, restored, AttachmentInput{Filename: "restored.txt"}, []byte("saved"))
	if err != nil {
		t.Fatal(err)
	}
	insertBulkTestMessage(t, a, box.ID, trash, selected, 104, true, true)
	path, err := a.storeAttachmentBytesWithDB(ctx, a.db, selected, AttachmentInput{Filename: "old.txt"}, []byte("old"))
	if err != nil {
		t.Fatal(err)
	}
	const clear = "/api/mail/clear-folder"
	payload := map[string]any{"mailboxId": box.ID, "folderId": trash}
	type receipt struct {
		OK, Preview                           bool
		Cleared, Remaining, Eligible, Skipped int
	}
	preview := func(want int) {
		t.Helper()
		var resp receipt
		code := client.do("POST", clear, map[string]any{"mailboxId": box.ID, "folderId": trash, "preview": true}, &resp)
		if code != 200 || !resp.OK || !resp.Preview || resp.Cleared != 0 || resp.Remaining != want || resp.Eligible != want || resp.Skipped != 0 {
			t.Fatalf("preview code=%d receipt=%+v", code, resp)
		}
	}
	preview(2)
	// Both original rows have no raw file. Stop the batch on its first lock
	// after selection so a second client can restore the other row.
	unlock := sync.OnceFunc(a.lockMaildirMessage(selected))
	defer unlock()
	req := httptest.NewRequest(http.MethodPost, clear, strings.NewReader(jsonEncode(payload)))
	req.Header.Set("Content-Type", "application/json")
	req.AddCookie(client.cookie)
	rec := httptest.NewRecorder()
	done := make(chan struct{})
	go func() { defer close(done); client.server.Config.Handler.ServeHTTP(rec, req) }()
	waitForMaildirLockWaiters(t, a, selected, 1)
	move := func(id, action string) {
		t.Helper()
		var result struct {
			OK      bool
			Updated int
		}
		code := client.do("POST", "/api/mail/messages/bulk", map[string]any{"ids": []string{id}, "action": action}, &result)
		if code != 200 || !result.OK || result.Updated != 1 {
			t.Fatalf("%s status=%d result=%+v", action, code, result)
		}
	}
	move(restored, "untrash")
	move(late, "trash")
	// The folder count is unchanged, but both membership and file paths changed.
	preview(2)
	moved, err := a.maildirMessageState(ctx, late)
	if err != nil || moved.FolderID != trash {
		t.Fatalf("concurrent trash: %+v %v", moved, err)
	}
	unlock()
	<-done
	var got receipt
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil || rec.Code != 200 || !got.OK || got.Cleared != 1 || got.Remaining != 1 {
		t.Fatalf("clear status=%d receipt=%+v err=%v", rec.Code, got, err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("old attachment cleanup: %v", err)
	}
	if after, err := a.maildirMessageState(ctx, late); err != nil || after != moved {
		t.Fatalf("new move altered: %+v %v", after, err)
	}
	// The failed fast path must retry only its original candidates. Verify
	// the remaining message by identity before explicitly restoring it too.
	preview(1)
	page := getMailMessagePage(t, client, "/api/mail/messages?mailboxId="+box.ID+"&folder=Trash")
	if len(page.Items) != 1 || page.Items[0].ID != late {
		t.Fatalf("unexpected Trash after clear: %d rows", len(page.Items))
	}
	move(late, "untrash")
	if _, err := a.syncMaildirOnceDetailed(ctx); err != nil {
		t.Fatal(err)
	}
	preview(0)
	for _, id := range []string{restored, late} {
		var detail MailMessage
		if code := client.do("GET", "/api/mail/messages/"+id+"?markRead=0", nil, &detail); code != 200 || detail.Folder != "Inbox" || detail.IsRead {
			t.Fatalf("restored %s status=%d folder=%s read=%t", id, code, detail.Folder, detail.IsRead)
		}
		if _, err := os.Stat(trackedRawPath(t, a, id)); err != nil {
			t.Fatal(err)
		}
	}
	if b, err := os.ReadFile(restoredPath); err != nil || string(b) != "saved" {
		t.Fatalf("restored attachment changed: %v", err)
	}
	if code := client.do("GET", "/api/mail/messages/"+selected, nil, nil); code != http.StatusNotFound {
		t.Fatalf("deleted row returned after sync: %d", code)
	}
}
