package app

import (
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"testing"
)

// 同秒入库，用户在 Webmail 移走游标所在邮件，同时又有新邮件进入收件箱。
func TestLane9OpenSearchCursorAcrossMaildirChanges(t *testing.T) {
	a, box, inbox, base, mb := maildirCrashFixture(t)
	stopTestWorkers(a)
	server, owner := testServerClient(t, a)
	api := &testClient{t: t, server: server, bearer: createTestAPITokenWithScopes(t, owner, "search pages", []string{"messages:read"})}
	ctx := t.Context()
	if err := os.MkdirAll(filepath.Join(base, "new"), 0700); err != nil {
		t.Fatal(err)
	}
	importRaw := func(name, raw string) string {
		t.Helper()
		path := filepath.Join(base, "new", name)
		if err := os.WriteFile(path, []byte(raw), 0600); err != nil {
			t.Fatal(err)
		}
		if ok, _, err := a.syncMaildirFile(ctx, mb, maildirFolder{ID: inbox, Name: "Inbox", Role: "inbox"}, path); err != nil || !ok {
			t.Fatalf("import %s: ok=%v err=%v", name, ok, err)
		}
		var id string
		if err := a.db.QueryRowContext(ctx, "SELECT id FROM messages WHERE mailbox_id=? AND raw_path=?", box, path).Scan(&id); err != nil {
			t.Fatal(err)
		}
		return id
	}
	const sender = "reports@example.test"
	const term = "Budget_50%"
	report := func(name, body, file string) string {
		t.Helper()
		raw := submissionRawWithAttachment(sender, mb.Address, "<"+name+"@example.test>", "Statement", body, file+".pdf", "JVBERi0xLjQ=")
		return importRaw(name, raw)
	}
	ids := []string{
		report("file", "details", term),
		report("body", term, "annual"),
		report("both", term, term),
		importRaw("copy", submissionRawWithBody(sender, mb.Address, "<copy@example.test>", "Statement", "details", "Cc: "+term+"@example.test")),
	}
	report("wildcards", "BudgetX50Y", "BudgetX50Y")
	slices.Sort(ids)
	slices.Reverse(ids)
	list := "/api/open/v1/mailboxes/" + box + "/messages?q="
	// 长词可用全文索引，短词走 LIKE，两个入口都应把通配符当作普通字符。
	cursors := map[string]string{}
	for _, q := range []string{term, "_5"} {
		path := list + url.QueryEscape(q) + "&limit=2"
		first := getMailMessagePage(t, api, path)
		assertMailMessageIDs(t, first.Items, ids[:2])
		assertStableMessageCursor(t, first.NextCursor)
		cursors[path] = first.NextCursor
		legacy := getMailMessagePage(t, api, path+"&cursor=2")
		assertMailMessageIDs(t, legacy.Items, ids[2:])
		if legacy.NextCursor != "" {
			t.Fatal("unexpected extra page for legacy offset")
		}
	}
	if code := owner.do("POST", "/api/mail/messages/"+ids[1]+"/move", map[string]string{"folder": "Archive"}, nil); code != 200 {
		t.Fatalf("archive status=%d", code)
	}
	var recent []string
	for _, name := range []string{"update", "correction"} {
		recent = append(recent, importRaw(name, "From: "+sender+"\r\nTo: "+mb.Address+"\r\nMessage-ID: <"+name+"@example.test>\r\nSubject: "+term+"\r\n\r\nupdated"))
	}
	a.maildirRuns = maildirFullScanEvery - 1
	if result, err := a.syncMaildirOnceDetailed(ctx); err != nil || result.Imported != 0 || result.FileErrors != 0 {
		t.Fatalf("rescan imported=%d errors=%d err=%v", result.Imported, result.FileErrors, err)
	}
	for path, cursor := range cursors {
		page := getMailMessagePage(t, api, path+"&cursor="+url.QueryEscape(cursor))
		assertMailMessageIDs(t, page.Items, ids[2:])
		if page.NextCursor != "" {
			t.Errorf("%s: unexpected extra page after last two hits", path)
		}
	}
	search := list + url.QueryEscape(term)
	refreshed := getMailMessagePage(t, api, search)
	if len(refreshed.Items) != 5 || !mailPageContains(refreshed.Items, recent[0]) || !mailPageContains(refreshed.Items, recent[1]) {
		t.Fatalf("refreshed inbox missing arrivals or contains unexpected hits: count=%d", len(refreshed.Items))
	}
	assertMailMessageIDs(t, refreshed.Items[2:], []string{ids[0], ids[2], ids[3]})
	assertMailMessageIDs(t, getMailMessagePage(t, api, search+"&folder=Archive").Items, ids[1:2])
	assertMailMessageIDs(t, getMailMessagePage(t, api, search+"&folder=all&cursor=2").Items, ids)
}
