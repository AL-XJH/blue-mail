package app

import (
	"net/http"
	"testing"
)

// 管理端建邮箱表单标注「配额 MB（0 为不限）」，但创建漏斗把 <=0 一律写成
// 1024：管理员按提示填 0，界面提示创建成功、库里却是 1GB。OpenAPI 更新
// 同样把 0 当「没传」，无法把邮箱改回不限。
func TestMailboxCreateAndOpenAPIQuotaZeroMeansUnlimited(t *testing.T) {
	_, admin, _, owner, domain := setupQuotaTest(t)

	var zeroQuota Mailbox
	if code := admin.do("POST", "/api/admin/mailboxes", map[string]any{
		"domainId":    domain.ID,
		"localPart":   "unlimited",
		"userId":      owner.ID,
		"displayName": "Unlimited",
		"quotaMb":     0,
	}, &zeroQuota); code != http.StatusCreated {
		t.Fatalf("admin create quota 0 code=%d", code)
	}
	if zeroQuota.QuotaMB != 0 {
		t.Fatalf("admin create quota 0 stored %d, want 0 (unlimited)", zeroQuota.QuotaMB)
	}

	var defaulted Mailbox
	if code := admin.do("POST", "/api/admin/mailboxes", map[string]any{
		"domainId":    domain.ID,
		"localPart":   "defaulted",
		"userId":      owner.ID,
		"displayName": "Defaulted",
	}, &defaulted); code != http.StatusCreated {
		t.Fatalf("admin create without quota code=%d", code)
	}
	if defaulted.QuotaMB != 1024 {
		t.Fatalf("admin create without quota stored %d, want default 1024", defaulted.QuotaMB)
	}

	if code := admin.do("POST", "/api/admin/mailboxes", map[string]any{
		"domainId":    domain.ID,
		"localPart":   "negative",
		"userId":      owner.ID,
		"displayName": "Negative",
		"quotaMb":     -1,
	}, nil); code != http.StatusBadRequest {
		t.Fatalf("admin create negative quota code=%d, want 400", code)
	}

	openAdmin := &testClient{t: t, server: admin.server, bearer: createTestAPIToken(t, admin, "quota-open-api")}
	var apiCreated Mailbox
	if code := openAdmin.do("POST", "/api/open/mailboxes", map[string]any{
		"domainId":  domain.ID,
		"localPart": "api-unlimited",
		"password":  "Password123!",
		"quotaMb":   0,
	}, &apiCreated); code != http.StatusCreated {
		t.Fatalf("openapi create quota 0 code=%d", code)
	}
	if apiCreated.QuotaMB != 0 {
		t.Fatalf("openapi create quota 0 stored %d, want 0", apiCreated.QuotaMB)
	}

	var apiUpdated Mailbox
	if code := openAdmin.do("POST", "/api/open/mailboxes/"+apiCreated.ID, map[string]any{"quotaMb": 0}, &apiUpdated); code != http.StatusOK {
		t.Fatalf("openapi update quota 0 code=%d", code)
	}
	if apiUpdated.QuotaMB != 0 {
		t.Fatalf("openapi update quota 0 stored %d, want 0", apiUpdated.QuotaMB)
	}
	if code := openAdmin.do("POST", "/api/open/mailboxes/"+apiCreated.ID, map[string]any{"quotaMb": -1}, nil); code != http.StatusBadRequest {
		t.Fatalf("openapi update negative quota code=%d, want 400", code)
	}
}
