package app

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
)

// 只提交部分 id 时，未列出的标签必须排在其后且仍保持原相对顺序；
// 旧实现只给请求里的 id 编号，未列出的行保留旧 sort_order 与它们撞号，
// 列表顺序退化成 created_at，脚本调用时不可预测。
func TestReorderLabelsAssignsDistinctOrderForPartialRequests(t *testing.T) {
	a := newTestApp(t)
	ts := httptest.NewServer(a.Router())
	defer ts.Close()
	admin := &testClient{t: t, server: ts}

	var login map[string]any
	if code := admin.do("POST", "/api/auth/login", map[string]string{"email": "admin@blue-mail.local", "password": "ChangeMe123!"}, &login); code != http.StatusOK {
		t.Fatalf("login code=%d body=%v", code, login)
	}
	createLabel := func(name string) MailLabel {
		t.Helper()
		var label MailLabel
		if code := admin.do("POST", "/api/mail/labels", map[string]string{"name": name}, &label); code != http.StatusCreated {
			t.Fatalf("create label %s code=%d label=%+v", name, code, label)
		}
		return label
	}
	alpha := createLabel("Alpha")
	beta := createLabel("Beta")
	gamma := createLabel("Gamma")

	var ok map[string]any
	if code := admin.do("POST", "/api/mail/labels/reorder", map[string]any{"labelIds": []string{gamma.ID}}, &ok); code != http.StatusOK {
		t.Fatalf("reorder code=%d body=%v", code, ok)
	}
	var labels struct {
		Items []MailLabel `json:"items"`
	}
	if code := admin.do("GET", "/api/mail/labels", nil, &labels); code != http.StatusOK {
		t.Fatalf("list labels code=%d items=%+v", code, labels.Items)
	}
	gotNames := make([]string, 0, len(labels.Items))
	gotOrders := make([]int, 0, len(labels.Items))
	seenOrders := map[int]bool{}
	for _, item := range labels.Items {
		gotNames = append(gotNames, item.Name)
		gotOrders = append(gotOrders, item.SortOrder)
		if seenOrders[item.SortOrder] {
			t.Fatalf("duplicate sort_order %d in %v", item.SortOrder, gotOrders)
		}
		seenOrders[item.SortOrder] = true
	}
	want := []string{"Gamma", "Alpha", "Beta"}
	if len(gotNames) != len(want) {
		t.Fatalf("labels=%v want=%v", gotNames, want)
	}
	for index := range want {
		if gotNames[index] != want[index] {
			t.Fatalf("label order=%v want=%v (sort orders %v)", gotNames, want, gotOrders)
		}
	}

	// 全量重排仍然按请求顺序生效。
	if code := admin.do("POST", "/api/mail/labels/reorder", map[string]any{"labelIds": []string{beta.ID, alpha.ID, gamma.ID}}, &ok); code != http.StatusOK {
		t.Fatalf("full reorder code=%d body=%v", code, ok)
	}
	labels.Items = nil
	if code := admin.do("GET", "/api/mail/labels", nil, &labels); code != http.StatusOK {
		t.Fatalf("list labels after full reorder code=%d", code)
	}
	want = []string{"Beta", "Alpha", "Gamma"}
	if len(labels.Items) != len(want) {
		t.Fatalf("labels=%v want=%v", labels.Items, want)
	}
	for index := range want {
		if labels.Items[index].Name != want[index] {
			t.Fatalf("full reorder=%v want=%v", labels.Items, want)
		}
	}
}

// 同名标签不因请求里带了别的颜色而被改写：给邮件加标签时前端会回传缓存里的
// 颜色，缓存稍旧就会把全局标签颜色改掉。
func TestEnsureLabelKeepsExistingColor(t *testing.T) {
	a := newTestApp(t)
	ctx := context.Background()
	mailboxID := adminMailboxIDForTest(t, a)

	first, err := a.ensureLabel(ctx, mailboxID, "账单", "#112233")
	if err != nil {
		t.Fatal(err)
	}
	if first.Color != "#112233" {
		t.Fatalf("created color=%q", first.Color)
	}
	again, err := a.ensureLabel(ctx, mailboxID, "账单", "#445566")
	if err != nil {
		t.Fatal(err)
	}
	if again.ID != first.ID || again.Color != "#112233" {
		t.Fatalf("existing label recolored: %+v", again)
	}
	var stored string
	if err := a.db.QueryRowContext(ctx, `SELECT color FROM mail_labels WHERE id=?`, first.ID).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	if stored != "#112233" {
		t.Fatalf("stored color=%q, want #112233", stored)
	}
}
