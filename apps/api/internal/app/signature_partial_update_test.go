package app

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

// 签名更新是部分更新：省略的字段不能被写成零值。
// 旧实现里 isDefault 是普通 bool，只改名字的请求会把默认签名静默清掉；
// 省略 mailboxId 则把邮箱签名变成全局签名。
func TestUpdateSignatureIsPartialUpdate(t *testing.T) {
	a := newTestApp(t)
	ts := httptest.NewServer(a.Router())
	defer ts.Close()
	admin := &testClient{t: t, server: ts}

	var login map[string]any
	if code := admin.do("POST", "/api/auth/login", map[string]string{"email": "admin@blue-mail.local", "password": "ChangeMe123!"}, &login); code != http.StatusOK {
		t.Fatalf("admin login code=%d body=%v", code, login)
	}
	domainID := mustDefaultDomainID(t, a)
	mb := createTestMailbox(t, admin, domainID, "sigpartial", "Sig Partial", "Password123!", nil)

	user := &testClient{t: t, server: ts}
	if code := user.do("POST", "/api/auth/login", map[string]string{"email": mb.Address, "password": "Password123!"}, &login); code != http.StatusOK {
		t.Fatalf("user login code=%d", code)
	}
	var sig MailSignature
	if code := user.do("POST", "/api/me/signatures", map[string]any{
		"mailboxId": mb.ID, "name": "邮箱签名", "content": "原始内容", "isDefault": true,
	}, &sig); code != http.StatusCreated || !sig.IsDefault {
		t.Fatalf("create signature code=%d sig=%+v", code, sig)
	}

	// 只改名字：内容、归属、默认标记都保持不变。
	var updated MailSignature
	if code := user.do("POST", "/api/me/signatures/"+sig.ID, map[string]any{"name": "改名后的签名"}, &updated); code != http.StatusOK {
		t.Fatalf("rename signature code=%d sig=%+v", code, updated)
	}
	if updated.Name != "改名后的签名" || updated.Content != "原始内容" || updated.MailboxID != mb.ID || !updated.IsDefault {
		t.Fatalf("rename dropped existing fields: %+v", updated)
	}
	var defaultResp struct {
		Signature *MailSignature `json:"signature"`
	}
	if code := user.do("GET", "/api/me/signatures/default?mailboxId="+mb.ID, nil, &defaultResp); code != http.StatusOK || defaultResp.Signature == nil || defaultResp.Signature.ID != sig.ID {
		t.Fatalf("rename cleared default: code=%d resp=%+v", code, defaultResp)
	}

	// 只改正文：名字保持不变。
	if code := user.do("POST", "/api/me/signatures/"+sig.ID, map[string]any{"content": "新内容"}, &updated); code != http.StatusOK || updated.Content != "新内容" || updated.Name != "改名后的签名" {
		t.Fatalf("content update code=%d sig=%+v", code, updated)
	}

	// 显式取消默认：允许，并且不再解析为该邮箱的默认签名。
	if code := user.do("POST", "/api/me/signatures/"+sig.ID, map[string]any{"isDefault": false}, &updated); code != http.StatusOK || updated.IsDefault {
		t.Fatalf("explicit non-default update code=%d sig=%+v", code, updated)
	}
	if code := user.do("GET", "/api/me/signatures/default?mailboxId="+mb.ID, nil, &defaultResp); code != http.StatusOK || defaultResp.Signature != nil {
		t.Fatalf("default still resolved after explicit clear: code=%d resp=%+v", code, defaultResp)
	}

	// 显式空 mailboxId 仍然表示改为全局签名。
	if code := user.do("POST", "/api/me/signatures/"+sig.ID, map[string]any{"mailboxId": ""}, &updated); code != http.StatusOK || updated.MailboxID != "" {
		t.Fatalf("move signature to global code=%d sig=%+v", code, updated)
	}

	// 显式空名字仍然拒绝，不能把签名清成无名。
	if code := user.do("POST", "/api/me/signatures/"+sig.ID, map[string]any{"name": ""}, &updated); code != http.StatusBadRequest {
		t.Fatalf("empty name must be rejected, code=%d sig=%+v", code, updated)
	}
}
