package app

import (
	"net/url"
	"os"
	"path/filepath"
	"testing"
)

// A mail client can recreate the old folder and reuse the same relative file
// path. Only the original folder ID should carry the grant across a rename.
func TestLane9SharedFolderRenameAndNameReuse(t *testing.T) {
	a, owner, box := newAdminPaginationTest(t)
	pw := "Fixture-3!" + newID("test")
	other := createTestMailbox(t, owner, box.DomainID, "reviewer", "Reviewer", pw, nil)
	viewer := loginAs(t, owner.server, other.Address, pw)
	api := &testClient{t: t, server: owner.server, bearer: createTestAPITokenWithScopes(t, owner, "folder searches", []string{"messages:read"})}
	ctx := t.Context()
	root := t.TempDir()
	a.updateConfig(func(c *Config) { c.MaildirRoot = root })
	mb, err := a.maildirMailboxByID(ctx, box.ID)
	if err != nil {
		t.Fatal(err)
	}
	const original = "项目 甲"
	const renamed = "交接 乙"
	const folders = "/api/mail/folders"
	const shares = "/api/me/mailbox-shares"
	base := filepath.Join(root, mb.Domain, mb.LocalPart, "Maildir")
	rawPath := func(name string) string { return filepath.Join(base, "."+name, "new", "report") }
	scan := func(want int) {
		t.Helper()
		a.maildirRuns = maildirFullScanEvery - 1
		result, err := a.syncMaildirOnceDetailed(ctx)
		if err != nil || result.Imported != want || result.FileErrors != 0 {
			t.Fatalf("scan imported=%d want=%d errors=%d err=%v", result.Imported, want, result.FileErrors, err)
		}
	}
	openList := func(name string) []MailMessage {
		t.Helper()
		return getMailMessagePage(t, api, "/api/open/v1/mailboxes/"+box.ID+"/messages?q=Review&folder="+url.QueryEscape(name)).Items
	}
	arrive := func(key string) MailMessage {
		t.Helper()
		path := rawPath(original)
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		raw := submissionRawWithBody("team@example.test", box.Address, "<"+key+"@example.test>", "Review "+key, "Notes "+key)
		if err := os.WriteFile(path, []byte(raw), 0600); err != nil {
			t.Fatal(err)
		}
		scan(1)
		page := openList(original)
		if len(page) != 1 || page[0].Subject != "Review "+key || page[0].FolderID == "" || page[0].IMAPUID == 0 {
			t.Fatalf("wrong message for %s, hits=%d", key, len(page))
		}
		return page[0]
	}
	first := arrive("first")
	var share MailboxShare
	if code := owner.do("POST", shares, map[string]any{"mailboxId": box.ID, "sharedWithUserId": other.UserID, "scope": "custom", "folderIds": []string{first.FolderID}}, &share); code != 201 {
		t.Fatalf("share HTTP %d", code)
	}
	webList := func(name string) string {
		return "/api/mail/messages?mailboxId=" + box.ID + "&folder=" + url.QueryEscape(name)
	}
	checkGrant := func(name string, want MailMessage) MailFolder {
		t.Helper()
		var list struct{ Items []MailFolder }
		if code := viewer.do("GET", folders+"?mailboxId="+box.ID, nil, &list); code != 200 || len(list.Items) != 1 {
			t.Fatalf("shared folders HTTP %d count=%d", code, len(list.Items))
		}
		f := list.Items[0]
		if f.ID != want.FolderID || f.Name != name || f.TotalCount != 1 || f.UnreadCount != 1 {
			t.Fatalf("shared folder=%+v want %s with one unread", f, name)
		}
		for _, items := range [][]MailMessage{openList(name), getMailMessagePage(t, viewer, webList(name)).Items, getMailMessagePage(t, viewer, "/api/mail/threads?mailboxId="+box.ID+"&q=Review").Items} {
			assertMailMessageIDs(t, items, []string{want.ID})
			m := items[0]
			if m.Folder != name || m.FolderID != f.ID || m.IMAPUID != want.IMAPUID || m.Subject != want.Subject || m.IsRead {
				t.Fatalf("unexpected folder=%q uid=%d subject=%q read=%t", m.Folder, m.IMAPUID, m.Subject, m.IsRead)
			}
		}
		return f
	}
	before := checkGrant(original, first)
	if code := owner.do("POST", folders+"/"+first.FolderID, map[string]string{"name": "  交接   乙  "}, nil); code != 200 {
		t.Fatalf("rename HTTP %d", code)
	}
	scan(0)
	after := checkGrant(renamed, first)
	if after.UIDValidity != before.UIDValidity || after.UIDNext != before.UIDNext || after.HighestModSeq <= before.HighestModSeq {
		t.Fatalf("rename changed UID allocation or missed metadata update: %+v -> %+v", before, after)
	}
	assertMailMessageIDs(t, openList(original), nil)
	assertMailMessageIDs(t, getMailMessagePage(t, owner, webList(original)).Items, nil)
	if _, err := os.Stat(rawPath(original)); !os.IsNotExist(err) {
		t.Fatalf("original path after rename: %v", err)
	}
	second := arrive("second")
	if second.FolderID == first.FolderID || second.ID == first.ID {
		t.Fatal("new arrival reused the original folder or message identity")
	}
	deny := func(name string, hidden MailMessage) {
		t.Helper()
		for _, path := range []string{webList(name), "/api/mail/messages/" + hidden.ID, "/api/mail/messages/" + hidden.ID + "/thread"} {
			if code := viewer.do("GET", path, nil, nil); code != 404 {
				t.Fatalf("hidden %s HTTP %d", path, code)
			}
		}
	}
	scan(0)
	checkGrant(renamed, first)
	deny(original, second)
	if code := owner.do("POST", shares+"/"+share.ID, map[string]any{"version": share.Version, "scope": "custom", "folderIds": []string{second.FolderID}}, nil); code != 200 {
		t.Fatalf("replace grant HTTP %d", code)
	}
	scan(0)
	checkGrant(original, second)
	deny(renamed, first)
	for name, m := range map[string]MailMessage{renamed: first, original: second} {
		assertMailMessageIDs(t, openList(name), []string{m.ID})
		if trackedRawPath(t, a, m.ID) != rawPath(name) {
			t.Errorf("wrong Maildir path for %s", name)
		}
	}
}
