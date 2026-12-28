package app

import (
	"context"
	"net/http"
	"net/url"
	"testing"
	"time"
)

// 管理端「全部邮件」的文件夹下拉只有系统名（收件箱/已发送/归档/垃圾邮件/回收站），
// 而外部 IMAP 导入件的文件夹是镜像名（「外部 · Gmail · 收件箱」）。旧实现按
// lower(f.name)=lower(?) 过滤，选「收件箱」永远 0 行，管理员看不到任何外部邮件。
func TestAdminMessagesFolderFilterCoversExternalMirrorFolders(t *testing.T) {
	a, client, mailbox := newAdminPaginationTest(t)
	if _, err := a.db.Exec(`DELETE FROM messages`); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	mirrorInbox, err := a.ensureFolder(ctx, mailbox.ID, "外部 · Gmail · 收件箱")
	if err != nil {
		t.Fatal(err)
	}
	mirrorTrash, err := a.ensureFolder(ctx, mailbox.ID, "外部 · Gmail · 已删除邮件")
	if err != nil {
		t.Fatal(err)
	}
	customDeleted, err := a.ensureFolder(ctx, mailbox.ID, "已删除的账单")
	if err != nil {
		t.Fatal(err)
	}
	plainInbox, err := a.ensureFolder(ctx, mailbox.ID, "Inbox")
	if err != nil {
		t.Fatal(err)
	}
	receivedAt := time.Date(2026, time.March, 4, 5, 6, 7, 0, time.UTC)
	insertAdminPaginationMessages(t, a, mailbox.ID, plainInbox, receivedAt, 1, "plain-inbox")
	insertAdminPaginationMessages(t, a, mailbox.ID, mirrorInbox, receivedAt.Add(-time.Minute), 1, "mirror-inbox")
	insertAdminPaginationMessages(t, a, mailbox.ID, mirrorTrash, receivedAt.Add(-2*time.Minute), 1, "mirror-trash")
	insertAdminPaginationMessages(t, a, mailbox.ID, customDeleted, receivedAt.Add(-3*time.Minute), 1, "custom-deleted")

	subjects := func(path string) map[string]bool {
		t.Helper()
		page := getAdminMessagePage(t, client, path)
		got := map[string]bool{}
		for _, item := range page.Items {
			got[item.Subject] = true
		}
		return got
	}

	inbox := subjects("/api/admin/messages?mailboxId=" + url.QueryEscape(mailbox.ID) + "&folder=Inbox")
	if !inbox["plain-inbox"] || !inbox["mirror-inbox"] || len(inbox) != 2 {
		t.Fatalf("folder=Inbox subjects=%v, want plain-inbox + mirror-inbox", inbox)
	}

	trash := subjects("/api/admin/messages?mailboxId=" + url.QueryEscape(mailbox.ID) + "&folder=Trash")
	if !trash["mirror-trash"] || len(trash) != 1 {
		t.Fatalf("folder=Trash subjects=%v, want only mirror-trash (self-made 已删除的账单 must not count)", trash)
	}

	// 精确名字仍然可用（旧行为不回归）。
	exact := subjects("/api/admin/messages?mailboxId=" + url.QueryEscape(mailbox.ID) + "&folder=" + url.QueryEscape("外部 · Gmail · 收件箱"))
	if !exact["mirror-inbox"] || len(exact) != 1 {
		t.Fatalf("exact mirror folder subjects=%v, want only mirror-inbox", exact)
	}

	// 跨邮箱视图（不传 mailboxId）同样要覆盖镜像文件夹。
	allInbox := subjects("/api/admin/messages?folder=Inbox")
	if !allInbox["plain-inbox"] || !allInbox["mirror-inbox"] || len(allInbox) != 2 {
		t.Fatalf("global folder=Inbox subjects=%v, want plain-inbox + mirror-inbox", allInbox)
	}

	if code := client.do("GET", "/api/admin/messages?folder=Inbox&cursor=not-a-cursor", nil, &map[string]any{}); code != http.StatusBadRequest {
		t.Fatalf("invalid cursor code=%d, want %d", code, http.StatusBadRequest)
	}
}

func TestAdminMessageDetailReadFailure(t *testing.T) {
	a, admin, box := newAdminPaginationTest(t)
	folder, err := a.ensureFolder(t.Context(), box.ID, "Detail")
	if err != nil {
		t.Fatal(err)
	}
	id := insertAdminPaginationMessages(t, a, box.ID, folder, a.now(), 1, "detail")[0]
	const base = "/api/admin/messages/"
	if code := admin.do("GET", base+id, nil, nil); code != 200 {
		t.Fatal(code)
	}
	if _, err := a.db.Exec("UPDATE messages SET size_bytes='bad' WHERE id=?", id); err != nil {
		t.Fatal(err)
	}
	for key, want := range map[string]int{id: 500, "missing": 404} {
		if code := admin.do("GET", base+key, nil, nil); code != want {
			t.Errorf("status=%d want=%d", code, want)
		}
	}
}
