package app

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

// 深链/已删除文件夹：GET 列表不能顺手建文件夹，但返回形状必须与正常列表一致。
// 旧实现漏了 totalCount，前端拿不到总数，分页退化成「第 N 页」。
func TestMailMessageListUnknownFolderKeepsTotalCount(t *testing.T) {
	a := newTestApp(t)
	ts := httptest.NewServer(a.Router())
	defer ts.Close()
	client := &testClient{t: t, server: ts}
	var login map[string]any
	if code := client.do("POST", "/api/auth/login", map[string]string{"email": "admin@blue-mail.local", "password": "ChangeMe123!"}, &login); code != http.StatusOK {
		t.Fatalf("login code=%d body=%v", code, login)
	}
	var raw map[string]any
	if code := client.do("GET", "/api/mail/messages?folder=MissingFolder", nil, &raw); code != http.StatusOK {
		t.Fatalf("unknown folder list code=%d body=%v", code, raw)
	}
	items, ok := raw["items"].([]any)
	if !ok || len(items) != 0 {
		t.Fatalf("items=%v, want empty array", raw["items"])
	}
	cursor, ok := raw["nextCursor"]
	if !ok || cursor != "" {
		t.Fatalf("nextCursor=%v (present=%v), want empty string", raw["nextCursor"], ok)
	}
	total, ok := raw["totalCount"]
	if !ok {
		t.Fatalf("unknown folder list response is missing totalCount: %v", raw)
	}
	if total != float64(0) {
		t.Fatalf("totalCount=%v, want 0", total)
	}
	// 确认没有顺手创建文件夹。
	var folders int
	if err := a.db.QueryRow(`SELECT COUNT(*) FROM folders WHERE lower(name)=lower('MissingFolder')`).Scan(&folders); err != nil {
		t.Fatal(err)
	}
	if folders != 0 {
		t.Fatalf("GET created %d folder rows, want 0", folders)
	}
}
