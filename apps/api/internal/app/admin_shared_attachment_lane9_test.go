package app

import (
	"bytes"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
)

// The desk user has two independent routes to the same MIME part. Keep the
// original cookie, token, URLs and HTTP validators through every policy edit.
func TestLane9AdminAndSharedAttachmentRevocation(t *testing.T) {
	a, owner, box := newAdminPaginationTest(t)
	const email = "desk@blue-mail.local"
	const groupName = "Mailbox review"
	base := []string{PermissionMailAccess, PermissionMailRead, PermissionMailAttachments, PermissionMessagesView}
	full := append(base, PermissionMessagesRead, PermissionMessagesAttachment)
	group := createPermissionGroupAsAdmin(t, owner, groupName, full)
	uid := createUserWithGroups(t, owner, email, []string{group})
	desk := loginAs(t, owner.server, email, "Password123!")
	api := &testClient{t: t, server: owner.server, bearer: createTestAPITokenWithScopes(t, desk, "shared-reader", []string{"messages:read"})}
	changeGroup := func(permissions []string) {
		t.Helper()
		if code := owner.do("POST", "/api/admin/permission-groups/"+group, map[string]any{"name": groupName, "permissions": permissions}, nil); code != 200 {
			t.Fatalf("edit group status=%d", code)
		}
	}
	msg, files, err := a.parseMaildirMessage([]byte(inlineImageRawMail), box.Address)
	if err != nil || len(files) != 1 {
		t.Fatalf("parse MIME parts=%d err=%v", len(files), err)
	}
	png, err := files[0].contentBytes()
	if err != nil || len(png) < 8 {
		t.Fatalf("PNG size=%d err=%v", len(png), err)
	}
	msg.MailboxID = box.ID
	msg.FolderID, err = a.ensureFolder(t.Context(), box.ID, "Inbox")
	if err != nil {
		t.Fatal(err)
	}
	id, err := a.insertMessage(t.Context(), msg, files)
	if err != nil {
		t.Fatal(err)
	}
	detail := "/api/admin/messages/" + id
	var opened MailMessage
	if code := desk.do("GET", detail, nil, &opened); code != 200 || len(opened.Attachments) != 1 || opened.Attachments[0].ContentID != "logo@example.test" || !strings.Contains(opened.BodyHTML, "cid:logo@example.test") {
		t.Fatalf("admin detail status=%d files=%d", code, len(opened.Attachments))
	}
	file := opened.Attachments[0].ID
	const shares = "/api/me/mailbox-shares"
	var share MailboxShare
	if code := owner.do("POST", shares, map[string]any{"mailboxId": box.ID, "sharedWithUserId": uid, "scope": "all", "allowAttachments": true}, &share); code != 201 {
		t.Fatalf("share status=%d", code)
	}

	type download struct {
		client *testClient
		path   string
	}
	admin := download{desk, "/api/admin/attachments/" + file}
	web := download{desk, "/api/mail/attachments/" + file}
	open := download{api, "/api/open/v1/attachments/" + file}
	request := func(d download, method, suffix string, headers http.Header, want int) (http.Header, []byte) {
		t.Helper()
		req, err := http.NewRequestWithContext(t.Context(), method, d.client.server.URL+d.path+suffix, nil)
		if err != nil {
			t.Fatal(err)
		}
		if headers != nil {
			req.Header = headers.Clone()
		}
		if d.client.bearer != "" {
			req.Header.Set("Authorization", "Bearer "+d.client.bearer)
		} else {
			req.AddCookie(d.client.cookie)
		}
		resp, err := d.client.server.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		body, err := io.ReadAll(resp.Body)
		if err != nil || resp.StatusCode != want || method == "HEAD" && len(body) != 0 {
			t.Fatalf("%s %s status=%d want=%d body bytes=%d err=%v", method, d.path+suffix, resp.StatusCode, want, len(body), err)
		}
		if want >= 400 && (resp.Header.Get("Content-Disposition") != "" || resp.Header.Get("Last-Modified") != "" || resp.Header.Get("Content-Range") != "" || bytes.Contains(body, png[:8])) {
			t.Fatalf("%s leaked file metadata or bytes on denial", d.path)
		}
		return resp.Header, body
	}
	const inline = "?inline=1"
	head, _ := request(admin, "HEAD", inline, nil, 200)
	modified := head.Get("Last-Modified")
	if modified == "" || head.Get("Content-Type") != "image/png" || !strings.HasPrefix(head.Get("Content-Disposition"), "inline") {
		t.Fatal("missing inline image headers")
	}
	conditional := http.Header{"If-Modified-Since": {modified}}
	resume := http.Header{"Range": {"bytes=-8"}, "If-Range": {modified}}
	allowed := func(d download) {
		t.Helper()
		request(d, "GET", inline, conditional, 304)
		for _, mode := range []struct{ suffix, disposition string }{{inline, "inline"}, {"", "attachment"}} {
			h, b := request(d, "GET", mode.suffix, resume, 206)
			if !bytes.Equal(b, png[len(png)-8:]) || h.Get("Content-Range") != fmt.Sprintf("bytes %d-%d/%d", len(png)-8, len(png)-1, len(png)) {
				t.Fatalf("%s invalid resumed image: range=%s bytes=%d", d.path, h.Get("Content-Range"), len(b))
			}
			if !strings.HasPrefix(h.Get("Content-Disposition"), mode.disposition) || h.Get("X-Content-Type-Options") != "nosniff" || h.Get("Content-Security-Policy") == "" || !strings.Contains(h.Get("Cache-Control"), "no-store") {
				t.Fatalf("%s missing %s response protections", d.path, mode.disposition)
			}
		}
	}
	denied := func(d download, want int) {
		t.Helper()
		request(d, "HEAD", inline, nil, want)
		request(d, "GET", inline, conditional, want)
		request(d, "GET", "", resume, want)
	}
	for _, d := range []download{admin, web, open} {
		allowed(d)
	}

	changeGroup(full[:len(full)-1])
	denied(admin, 403)
	if code := desk.do("GET", detail, nil, nil); code != 200 {
		t.Fatalf("admin read permission lost with download: %d", code)
	}
	allowed(web)
	allowed(open)
	changeGroup(base)
	if code := desk.do("GET", detail, nil, nil); code != 403 {
		t.Fatalf("admin detail after read revocation: %d", code)
	}
	list := getAdminMessagePage(t, desk, "/api/admin/messages?mailboxId="+box.ID+"&q=inline")
	assertMailMessageIDs(t, list.Items, []string{id})
	if list.Items[0].BodyHTML != "" || list.Items[0].BodyText != "" || len(list.Items[0].Attachments) != 0 {
		t.Fatal("summary included message detail")
	}

	changeGroup(full)
	if code := owner.do("DELETE", shares+"/"+share.ID, nil, nil); code != 200 {
		t.Fatalf("revoke share status=%d", code)
	}
	denied(web, 404)
	denied(open, 404)
	allowed(admin)
	changeGroup(base)
	denied(admin, 403)
	allowed(download{owner, web.path})
}
