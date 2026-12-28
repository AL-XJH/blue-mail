package app

import (
	"encoding/base64"
	"io"
	"net/http"
	"slices"
	"testing"
	"time"
)

// Keep both clients alive throughout the owner's edits. A viewer can have a
// thread open and a resumable download in progress when the scope changes.
func TestLane9SharedThreadFollowsOwnerEdits(t *testing.T) {
	a, viewer, viewerBox := newAdminPaginationTest(t)
	box := createTestMailbox(t, viewer, viewerBox.DomainID, "project", "Project", "Password123!", nil)
	owner := loginAs(t, viewer.server, box.Address, "Password123!")
	api := &testClient{t: t, server: viewer.server, bearer: createTestAPITokenWithScopes(t, viewer, "shared-download", []string{"messages:read"})}
	inbox, err := a.ensureFolder(t.Context(), box.ID, "Inbox")
	if err != nil {
		t.Fatal(err)
	}
	archive, err := a.ensureFolder(t.Context(), box.ID, "Archive")
	if err != nil {
		t.Fatal(err)
	}
	var label MailLabel
	if code := owner.do("POST", "/api/mail/labels?mailboxId="+box.ID, map[string]string{"name": "Project", "color": "#123456"}, &label); code != 201 {
		t.Fatalf("label status=%d", code)
	}

	const file = "blueprint.txt"
	const content = "0123456789"
	var ids []string
	stamp := a.now().UTC().Add(-time.Hour)
	for i, folder := range []string{inbox, archive, archive, archive} {
		var files []AttachmentInput
		if i == 1 {
			files = []AttachmentInput{{Filename: file, ContentType: "text/plain", ContentBase64: base64.StdEncoding.EncodeToString([]byte(content))}}
		}
		when := stamp.Add(time.Duration(i) * time.Minute)
		id, err := a.insertMessage(t.Context(), storedMessage{
			MailboxID: box.ID, FolderID: folder, MessageUID: newID("uid"), MessageID: "<" + newID("part") + "@example.test>", ThreadID: "project-review",
			From: "reviewer@example.test", To: []string{box.Address}, Subject: "Review", BodyText: "Notes", SentAt: when, ReceivedAt: when, IsStarred: i == 2, IsRead: i == 0,
		}, files)
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, id)
	}
	first, middle, latest, private := ids[0], ids[1], ids[2], ids[3]
	bulk := func(action, id string) {
		t.Helper()
		req := map[string]any{"action": action, "ids": []string{id}}
		if action == "label" || action == "unlabel" {
			req["labelId"] = label.ID
		}
		var result struct {
			OK      bool
			Updated int
		}
		if code := owner.do("POST", "/api/mail/messages/bulk", req, &result); code != 200 || !result.OK || result.Updated != 1 {
			t.Fatalf("%s status=%d result=%+v", action, code, result)
		}
	}
	bulk("label", middle)
	const shares = "/api/me/mailbox-shares"
	var share MailboxShare
	if code := owner.do("POST", shares, map[string]any{
		"mailboxId": box.ID, "sharedWithUserId": viewerBox.UserID, "scope": "custom", "folderIds": []string{inbox}, "labelIds": []string{label.ID}, "includeStarred": true, "allowAttachments": true,
	}, &share); code != 201 {
		t.Fatalf("share status=%d", code)
	}
	const messages = "/api/mail/messages/"
	var detail MailMessage
	if code := viewer.do("GET", messages+middle, nil, &detail); code != 200 || len(detail.Attachments) != 1 || detail.Attachments[0].Filename != file {
		t.Fatalf("shared detail status=%d files=%d", code, len(detail.Attachments))
	}
	att := detail.Attachments[0].ID
	download := func(allowed bool) {
		t.Helper()
		for _, surface := range []struct {
			client *testClient
			path   string
		}{{viewer, "/api/mail/attachments/" + att}, {api, "/api/open/v1/attachments/" + att}} {
			checkLane9SharedDownload(t, surface.client, surface.path, allowed)
		}
	}
	threads := "/api/mail/threads?mailboxId=" + box.ID
	const query = "q=filename%3Ablueprint"
	byLabel := "/api/mail/messages?mailboxId=" + box.ID + "&labelId=" + label.ID
	byStar := "/api/mail/starred?mailboxId=" + box.ID
	byInbox := "/api/mail/messages?mailboxId=" + box.ID + "&folder=Inbox"
	check := func(path string, visible []string, match bool) {
		t.Helper()
		anchor := visible[len(visible)-1]
		list := getMailMessagePage(t, viewer, threads)
		assertMailMessageIDs(t, list.Items, []string{anchor})
		if list.Items[0].ThreadCount != len(visible) {
			t.Fatalf("representative count=%d want=%d", list.Items[0].ThreadCount, len(visible))
		}
		var matches, anchors []string
		if match {
			matches = []string{middle}
			anchors = []string{anchor}
		}
		assertMailMessageIDs(t, getMailMessagePage(t, viewer, threads+"&"+query).Items, anchors)
		assertMailMessageIDs(t, getMailMessagePage(t, viewer, path+"&"+query).Items, matches)
		var thread struct {
			Items                []MailMessage
			MatchedMessageIDs    []string
			UnreadCount          int
			FirstUnreadMessageID string
		}
		if code := viewer.do("GET", messages+first+"/thread?"+query, nil, &thread); code != 200 {
			t.Fatalf("thread status=%d", code)
		}
		assertMailMessageIDs(t, thread.Items, visible)
		firstUnread := ""
		if len(visible) > 1 {
			firstUnread = visible[1]
		}
		if thread.MatchedMessageIDs == nil || !slices.Equal(thread.MatchedMessageIDs, matches) || thread.UnreadCount != len(visible)-1 || thread.FirstUnreadMessageID != firstUnread {
			t.Fatalf("matches=%v unread=%d first=%s", thread.MatchedMessageIDs, thread.UnreadCount, thread.FirstUnreadMessageID)
		}
		download(match)
	}
	// A filename match in an older reply selects the latest *visible* reply.
	check(byLabel, ids[:3], true)
	if code := viewer.do("GET", messages+private+"/thread", nil, nil); code != 404 {
		t.Fatalf("private anchor status=%d", code)
	}
	bulk("unstar", latest)
	check(byLabel, ids[:2], true)
	// The same message is now visible by both label and star. Removing one
	// path must preserve it exactly once, removing the last must hide it.
	bulk("star", middle)
	check(byStar, ids[:2], true)
	bulk("unlabel", middle)
	check(byStar, ids[:2], true)
	bulk("unstar", middle)
	check(byStar, ids[:1], false)
	if code := viewer.do("GET", messages+middle, nil, nil); code != 404 {
		t.Fatalf("out-of-scope detail status=%d", code)
	}
	bulk("unarchive", middle)
	check(byInbox, ids[:2], true)

	// Keep the message visible but withdraw permission to see the attachment.
	path := shares + "/" + share.ID
	if code := owner.do("POST", path, map[string]any{"version": share.Version, "scope": "custom", "folderIds": []string{inbox}, "allowAttachments": false}, nil); code != 200 {
		t.Fatalf("restrict files status=%d", code)
	}
	check(byInbox, ids[:2], false)
	var restricted MailMessage
	if code := viewer.do("GET", messages+middle, nil, &restricted); code != 200 || restricted.BodyText != "Notes" || len(restricted.Attachments) != 0 {
		t.Fatalf("restricted detail status=%d files=%d", code, len(restricted.Attachments))
	}
	if code := owner.do("DELETE", path, nil, nil); code != 200 {
		t.Fatalf("revoke status=%d", code)
	}
	for _, url := range []string{threads, messages + first + "/thread", messages + middle} {
		if code := viewer.do("GET", url, nil, nil); code != 404 {
			t.Fatalf("after revocation %s status=%d", url, code)
		}
	}
	download(false)
	// The owner still sees the full thread and can use the same download URL.
	assertMailMessageIDs(t, getMailMessagePage(t, owner, threads+"&"+query).Items, []string{private})
	checkLane9SharedDownload(t, owner, "/api/mail/attachments/"+att, true)
}

func checkLane9SharedDownload(t *testing.T, client *testClient, path string, allowed bool) {
	t.Helper()
	for _, method := range []string{"HEAD", "GET"} {
		req, err := http.NewRequestWithContext(t.Context(), method, client.server.URL+path, nil)
		if err != nil {
			t.Fatal(err)
		}
		if client.bearer != "" {
			req.Header.Set("Authorization", "Bearer "+client.bearer)
		} else {
			req.AddCookie(client.cookie)
		}
		if method == "GET" {
			req.Header.Set("Range", "bytes=3-6")
		}
		resp, err := client.server.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		body, err := io.ReadAll(resp.Body)
		resp.Body.Close()
		if err != nil {
			t.Fatal(err)
		}
		switch {
		case !allowed:
			if resp.StatusCode != 404 || resp.Header.Get("Content-Disposition") != "" || resp.Header.Get("Content-Range") != "" {
				t.Fatalf("restricted %s %s status=%d", method, path, resp.StatusCode)
			}
		case method == "HEAD":
			if resp.StatusCode != 200 || resp.ContentLength != 10 || len(body) != 0 {
				t.Fatalf("HEAD %s status=%d length=%d body=%d", path, resp.StatusCode, resp.ContentLength, len(body))
			}
		default:
			if resp.StatusCode != 206 || resp.Header.Get("Content-Range") != "bytes 3-6/10" || string(body) != "3456" {
				t.Fatalf("GET %s status=%d range=%s bytes=%d", path, resp.StatusCode, resp.Header.Get("Content-Range"), len(body))
			}
		}
	}
}
