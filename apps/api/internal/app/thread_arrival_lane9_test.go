package app

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

// 会话已读的选取和提交之间，同一用户又收到一封回复。References 中的
// 注释指向另一封真实邮件，不能把回复算入旁边的会话，或把新邮件一并读掉。
func TestLane9ReadThreadDuringMaildirArrival(t *testing.T) {
	a, box, inbox, base, mb := maildirCrashFixture(t)
	stopTestWorkers(a)
	server, owner := testServerClient(t, a)
	api := &testClient{t: t, server: server, bearer: createTestAPITokenWithScopes(t, owner, "arrival", []string{"messages:read"})}
	ctx := t.Context()
	const root = "release-root@example.test"
	parent, _, _ := insertInboxMessage(t, a, ctx, box, "<"+root+">", false)
	unrelated, _, _ := insertInboxMessage(t, a, ctx, box, "<other@example.test>", false)
	scan := func() {
		t.Helper()
		a.maildirRuns = maildirFullScanEvery - 1
		if result, err := a.syncMaildirOnceDetailed(ctx); err != nil || result.FileErrors != 0 || result.Imported != 0 {
			t.Fatalf("rescan imported=%d fileErrors=%d err=%v", result.Imported, result.FileErrors, err)
		}
	}
	scan()
	const endpoint = "/api/mail/read-all"
	payload := map[string]string{"mailboxId": box, "threadId": root}
	type batch struct{ Updated, Remaining int }
	req := httptest.NewRequest("POST", endpoint, strings.NewReader(jsonEncode(payload)))
	req.AddCookie(owner.cookie)
	req.Header.Set("Content-Type", "application/json")
	unlock := sync.OnceFunc(a.lockMaildirMessage(parent))
	done := make(chan struct{})
	rec := httptest.NewRecorder()
	go func() { defer close(done); server.Config.Handler.ServeHTTP(rec, req) }()
	defer func() { unlock(); <-done }()
	waitForMaildirLockWaiters(t, a, parent, 1)
	const replyID = "<release-notes@example.test>"
	raw := strings.Join([]string{
		"From: notes@example.test", "To: " + mb.Address, "Subject: ReleaseArrival", "Message-ID: " + replyID,
		"References: <older@example.test><RELEASE-ROOT@example.test>",
		" (reviewer (escaped \\) here) <other@example.test> )",
		"MIME-Version: 1.0", "Content-Type: multipart/mixed; boundary=parts", "",
		"--parts", "Content-Type: text/html; name*=utf-8''notes%XX.html", "", "<p>filemarkertest</p>",
		"--parts", "Content-Type: text/plain", "", "Release notes", "--parts--", "",
	}, "\r\n")
	path := filepath.Join(base, "new", "arrival")
	if err := os.WriteFile(path, []byte(raw), 0600); err != nil {
		t.Fatal(err)
	}
	if imported, _, err := a.syncMaildirFile(ctx, mb, maildirFolder{ID: inbox, Name: "Inbox", Role: "inbox"}, path); err != nil || !imported {
		t.Fatal("import reply", err)
	}
	unlock()
	<-done
	var result batch
	if err := json.Unmarshal(rec.Body.Bytes(), &result); err != nil || rec.Code != http.StatusOK || result != (batch{1, 1}) {
		t.Fatalf("first batch status=%d counts=%+v err=%v", rec.Code, result, err)
	}
	list := "/api/open/v1/mailboxes/" + box + "/messages?folder=Inbox&q="
	page := getMailMessagePage(t, api, list+"ReleaseArrival")
	if len(page.Items) != 1 {
		t.Fatalf("reply hits=%d", len(page.Items))
	}
	reply := page.Items[0]
	if reply.MessageID != replyID || reply.ThreadID != root || reply.ThreadCount != 2 || reply.IsRead || !reply.HasAttachments || reply.Snippet != "Release notes" {
		t.Fatalf("reply thread=%s count=%d read=%t files=%t snippet=%q", reply.ThreadID, reply.ThreadCount, reply.IsRead, reply.HasAttachments, reply.Snippet)
	}
	assertMailMessageIDs(t, getMailMessagePage(t, api, list+"filemarkertest").Items, nil)
	check := func(unread int, first string) {
		t.Helper()
		scan()
		var thread struct {
			Items                []MailMessage
			UnreadCount          int
			FirstUnreadMessageID string
		}
		if code := owner.do("GET", "/api/mail/messages/"+parent+"/thread", nil, &thread); code != 200 || thread.UnreadCount != unread || thread.FirstUnreadMessageID != first || len(thread.Items) != 2 || !mailPageContains(thread.Items, parent) || !mailPageContains(thread.Items, reply.ID) {
			t.Fatalf("thread HTTP %d unread=%d first=%s members=%d", code, thread.UnreadCount, thread.FirstUnreadMessageID, len(thread.Items))
		}
		for id, want := range map[string]bool{parent: true, reply.ID: unread == 0, unrelated: false} {
			state, err := a.maildirMessageState(ctx, id)
			if err != nil || state.IsRead != want {
				t.Fatalf("id=%s read=%t want=%t err=%v", id, state.IsRead, want, err)
			}
			_, _, flags, _ := splitMaildirName(filepath.Base(state.RawPath))
			if strings.Contains(flags, "S") != want {
				t.Fatalf("id=%s flags=%s want read=%t", id, flags, want)
			}
		}
	}
	check(1, reply.ID)
	for _, want := range []int{1, 0} {
		var again batch
		if code := owner.do("POST", endpoint, payload, &again); code != 200 || again != (batch{Updated: want}) {
			t.Fatalf("next batch HTTP %d counts=%+v", code, again)
		}
		check(0, "")
	}
}
