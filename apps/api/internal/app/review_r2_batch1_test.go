package app

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

// R2-145：附件 Content-Type 来自请求体，带 CR/LF 就能在 MIME 部件里插出额外
// 头部。只允许合法的 type/subtype，参数与控制字符一律丢弃。
func TestSafeOutboundAttachmentContentTypeRejectsHeaderInjection(t *testing.T) {
	cases := []struct {
		raw  string
		want string
	}{
		{"image/png", "image/png"},
		{"  text/plain; charset=utf-8  ", "text/plain"},
		{"text/plain\r\nBcc: victim@example.test", "application/octet-stream"},
		{"text/plain\nBcc: victim@example.test", "application/octet-stream"},
		{"not-a-media-type", "application/octet-stream"},
		{"", "application/octet-stream"},
		{"text/plain\x00", "application/octet-stream"},
	}
	for _, tc := range cases {
		if got := safeOutboundAttachmentContentType(tc.raw); got != tc.want {
			t.Fatalf("safeOutboundAttachmentContentType(%q) = %q, want %q", tc.raw, got, tc.want)
		}
	}
}

// R2-163：SPF 限定符必须参与判定。`-ip4:` 命中是 Fail，不是授权；
// `-include:` 同理（子记录通过反而说明本机不该发）。
func TestSpfAuthorizesHonorsQualifier(t *testing.T) {
	ctx := context.Background()
	local := []net.IP{net.ParseIP("203.0.113.7")}
	newLookups := func(records map[string][]string) *spfLookup {
		return &spfLookup{
			txt: func(_ context.Context, name string) ([]string, error) {
				return records[name], nil
			},
			mx: func(_ context.Context, _ string) ([]*net.MX, error) {
				return nil, nil
			},
			ips: func(_ context.Context, _ string) ([]net.IP, error) {
				return nil, nil
			},
		}
	}

	if ok, _ := spfAuthorizes(ctx, newLookups(nil), "v=spf1 -ip4:203.0.113.7 ~all", "example.test", local); ok {
		t.Fatal("negated ip4 mechanism must not authorize the local host")
	}
	if ok, _ := spfAuthorizes(ctx, newLookups(nil), "v=spf1 ip4:203.0.113.7 -all", "example.test", local); !ok {
		t.Fatal("plain ip4 mechanism must authorize the local host")
	}
	records := map[string][]string{"relay.test": {"v=spf1 ip4:203.0.113.7 -all"}}
	if ok, _ := spfAuthorizes(ctx, newLookups(records), "v=spf1 -include:relay.test -all", "example.test", local); ok {
		t.Fatal("negated include must not authorize the local host")
	}
	if ok, _ := spfAuthorizes(ctx, newLookups(records), "v=spf1 include:relay.test -all", "example.test", local); !ok {
		t.Fatal("plain include must authorize the local host")
	}
	if ok, _ := spfAuthorizes(ctx, newLookups(nil), "v=spf1 +all", "example.test", local); !ok {
		t.Fatal("+all authorizes every sender per RFC 7208")
	}
}

// R2-006：batch_id 由客户端提供，不同用户可能撞名。删自己的草稿只能取消
// 自己名下的排期。
func TestCancelScheduledSendsScopedToDraftOwner(t *testing.T) {
	a := newTestApp(t)
	ctx := context.Background()
	var ownerID, mailboxID, folderID string
	if err := a.db.QueryRowContext(ctx, `SELECT id FROM users WHERE email=?`, a.config().AdminEmail).Scan(&ownerID); err != nil {
		t.Fatal(err)
	}
	if err := a.db.QueryRowContext(ctx, `SELECT id FROM mailboxes WHERE user_id=?`, ownerID).Scan(&mailboxID); err != nil {
		t.Fatal(err)
	}
	if err := a.db.QueryRowContext(ctx, `SELECT id FROM folders WHERE mailbox_id=? LIMIT 1`, mailboxID).Scan(&folderID); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	if _, err := a.db.ExecContext(ctx, `INSERT INTO users(id,email,display_name,role,password_hash,disabled,created_at,updated_at) VALUES(?,?,?,?,?,?,?,?)`,
		"usr_other", "other@blue-mail.local", "Other", "user", "x", 0, now, now); err != nil {
		t.Fatal(err)
	}
	if _, err := a.db.ExecContext(ctx, `INSERT INTO messages(id,mailbox_id,folder_id,recipient_addr,message_uid,message_id,subject,from_addr,from_name,to_addrs,cc_addrs,bcc_addrs,sent_at,received_at,snippet,body_text,body_html,is_read,is_starred,has_attachments,size_bytes,created_at,updated_at)
		VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		"msg_draft", mailboxID, folderID, "", "uid-draft", "<draft@example.test>", "draft", "admin@blue-mail.local", "", "[]", "[]", "[]", now, now, "", "", "", 0, 0, 0, 0, now, now); err != nil {
		t.Fatal(err)
	}
	insertScheduled := func(id, userID, draft any) {
		if _, err := a.db.ExecContext(ctx, `INSERT INTO scheduled_sends(id,user_id,mailbox_id,draft_id,batch_id,payload_json,send_at,status,created_at,updated_at) VALUES(?,?,?,?,?,?,?,?,?,?)`,
			id, userID, mailboxID, draft, "shared-batch", "{}", now, "pending", now, now); err != nil {
			t.Fatal(err)
		}
	}
	insertScheduled("sched_owner", ownerID, "msg_draft")
	insertScheduled("sched_other", "usr_other", nil)

	a.cancelScheduledSendsForDeletedDraft(ctx, "msg_draft")

	statusOf := func(id string) string {
		var status string
		if err := a.db.QueryRowContext(ctx, `SELECT status FROM scheduled_sends WHERE id=?`, id).Scan(&status); err != nil {
			t.Fatal(err)
		}
		return status
	}
	if got := statusOf("sched_owner"); got != "canceled" {
		t.Fatalf("owner row status = %q, want canceled", got)
	}
	if got := statusOf("sched_other"); got != "pending" {
		t.Fatalf("another user's row sharing the batch id was canceled: %q", got)
	}
}

// R2-031：更新用户时省略 role 表示「不动角色」，不能按默认值把管理员降级
// 并清空权限组。
func TestUpdateUserWithoutRoleKeepsAdministrator(t *testing.T) {
	a := newTestApp(t)
	ts := httptest.NewServer(a.Router())
	defer ts.Close()
	admin := &testClient{t: t, server: ts}
	var login map[string]any
	if code := admin.do("POST", "/api/auth/login", map[string]string{"email": a.config().AdminEmail, "password": a.config().AdminPassword}, &login); code != http.StatusOK {
		t.Fatalf("admin login=%d", code)
	}
	var created struct {
		ID string `json:"id"`
	}
	if code := admin.do("POST", "/api/admin/users", map[string]any{
		"email": "second-admin@blue-mail.local", "displayName": "Second Admin", "password": "Password123!", "role": "admin",
	}, &created); code != http.StatusCreated && code != http.StatusOK {
		t.Fatalf("create second admin=%d", code)
	}
	var body map[string]any
	if code := admin.do("POST", "/api/admin/users/"+created.ID, map[string]any{"displayName": "Renamed Admin"}, &body); code != http.StatusOK {
		t.Fatalf("rename without role=%d body=%v", code, body)
	}
	var role, displayName string
	if err := a.db.QueryRow(`SELECT role, display_name FROM users WHERE id=?`, created.ID).Scan(&role, &displayName); err != nil {
		t.Fatal(err)
	}
	if role != "admin" {
		t.Fatalf("role was rewritten to %q when the request omitted it", role)
	}
	if displayName != "Renamed Admin" {
		t.Fatalf("display name = %q, want Renamed Admin", displayName)
	}
}
