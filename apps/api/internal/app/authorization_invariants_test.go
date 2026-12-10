package app

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

// 邮箱地址不能等于其他账号的登录邮箱。
//
// authorizedSender 对 From==mb.Address 直接放行，所以地址重叠等于把别人的登录
// 身份交给这个邮箱的主人：持有 mailboxes:write 的委派管理员可以把超管的登录邮箱
// 建成自己的邮箱，再用该地址发信。登录用户可以先于邮箱存在（建号与建邮箱是两步），
// 因此必须单独校验，不能只靠 mailboxes.address 的唯一约束。
func TestCreateMailboxRejectsAnotherUsersLoginAddress(t *testing.T) {
	a := newTestApp(t)
	ts := httptest.NewServer(a.Router())
	defer ts.Close()
	admin := &testClient{t: t, server: ts}
	var login map[string]any
	if code := admin.do("POST", "/api/auth/login", map[string]string{"email": "admin@blue-mail.local", "password": "ChangeMe123!"}, &login); code != http.StatusOK {
		t.Fatalf("admin login=%d", code)
	}
	domainID := mustDefaultDomainID(t, a)
	// victim 只有登录账号，还没有邮箱（这正是可从创建接口绕过的窗口）。
	var victim AdminUser
	if code := admin.do("POST", "/api/admin/users", map[string]any{
		"email": "ceo@blue-mail.local", "displayName": "CEO", "role": "user", "password": "Password123!",
	}, &victim); code != http.StatusCreated {
		t.Fatalf("create victim user=%d", code)
	}
	attacker := createTestMailbox(t, admin, domainID, "attacker", "Attacker", "Password123!", nil)

	var body map[string]any
	if code := admin.do("POST", "/api/admin/mailboxes", map[string]any{
		"domainId": domainID, "localPart": "ceo", "displayName": "CEO mailbox", "userId": attacker.UserID,
	}, &body); code != http.StatusBadRequest {
		t.Fatalf("mailbox reusing another user's login address=%d body=%v, want 400", code, body)
	}
	var count int
	if err := a.db.QueryRow(`SELECT COUNT(*) FROM mailboxes WHERE address=?`, "ceo@blue-mail.local").Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 0 {
		t.Fatalf("conflicting mailbox was created: count=%d", count)
	}
	// 阳性对照：地址等于主人自己的登录邮箱仍然允许——绝大多数邮箱都是这种形态。
	var own Mailbox
	if code := admin.do("POST", "/api/admin/mailboxes", map[string]any{
		"domainId": domainID, "localPart": "ceo", "displayName": "CEO mailbox", "userId": victim.ID,
	}, &own); code != http.StatusCreated {
		t.Fatalf("mailbox matching owner's own login=%d body=%v, want 201", code, body)
	}
}

// 别名来源不能与现有邮箱地址重合。
//
// 入站 localRecipientTargets 命中邮箱后仍会展开同名别名，一封信会投两份；
// 出站 authorizedSender 又允许“来源别名 -> 我的邮箱”的主人用该来源作为 From，
// 于是持有 admin.aliases.* 的委派管理员可以冒用任意现有邮箱地址发信。
func TestAliasSourceCannotShadowMailboxAddress(t *testing.T) {
	a := newTestApp(t)
	ts := httptest.NewServer(a.Router())
	defer ts.Close()
	admin := &testClient{t: t, server: ts}
	var login map[string]any
	if code := admin.do("POST", "/api/auth/login", map[string]string{"email": "admin@blue-mail.local", "password": "ChangeMe123!"}, &login); code != http.StatusOK {
		t.Fatalf("admin login=%d", code)
	}
	domainID := mustDefaultDomainID(t, a)
	box := createTestMailbox(t, admin, domainID, "sales", "Sales", "Password123!", nil)
	adminBox, err := a.mailboxByAddress(t.Context(), "admin@blue-mail.local")
	if err != nil {
		t.Fatal(err)
	}

	var body map[string]any
	if code := admin.do("POST", "/api/admin/aliases", map[string]any{
		"domainId": domainID, "source": box.Address, "destination": adminBox.Address,
	}, &body); code != http.StatusConflict {
		t.Fatalf("alias shadowing mailbox address=%d body=%v, want 409", code, body)
	}
	var alias Alias
	if code := admin.do("POST", "/api/admin/aliases", map[string]any{
		"domainId": domainID, "source": "team", "destination": box.Address,
	}, &alias); code != http.StatusCreated {
		t.Fatalf("ordinary alias=%d alias=%+v", code, alias)
	}
	if code := admin.do("POST", "/api/admin/aliases/"+alias.ID, map[string]any{
		"source": box.Address, "destination": adminBox.Address,
	}, &body); code != http.StatusConflict {
		t.Fatalf("alias update to mailbox address=%d body=%v, want 409", code, body)
	}
	var listed struct {
		Items []Alias `json:"items"`
	}
	if code := admin.do("GET", "/api/admin/aliases", nil, &listed); code != http.StatusOK {
		t.Fatalf("list aliases=%d", code)
	}
	for _, item := range listed.Items {
		if item.ID == alias.ID && item.Source != alias.Source {
			t.Fatalf("rejected update changed the alias: %+v", item)
		}
	}
}

// 注册入口与 Turnstile 是实例级安全边界：admin.settings.update 不能成为
// “替整个站点打开开放注册 / 关掉人机验证”的权限。与 Linux.do 注册组的
// 既有约束同一口径。
func TestRegistrationTogglesRequireSuperAdmin(t *testing.T) {
	a, admin, _ := newAdminPaginationTest(t)
	group := createAssignableGroup(t, admin, "注册开关操作员", []string{PermissionSettingsView, PermissionSettingsUpdate})
	var operator AdminUser
	if code := admin.do("POST", "/api/admin/users", map[string]any{
		"email": "registration-op@example.net", "displayName": "Registration Op", "role": "user",
		"password": "Password123!", "permissionGroupIds": []string{group.ID},
	}, &operator); code != http.StatusCreated {
		t.Fatalf("create operator=%d", code)
	}
	ops := &testClient{t: t, server: admin.server}
	var login map[string]any
	if code := ops.do("POST", "/api/auth/login", map[string]string{"email": "registration-op@example.net", "password": "Password123!"}, &login); code != http.StatusOK {
		t.Fatalf("operator login=%d", code)
	}
	var settings SystemSettings
	if code := ops.do("GET", "/api/admin/settings", nil, &settings); code != http.StatusOK {
		t.Fatalf("operator get settings=%d", code)
	}
	var body map[string]any
	update := systemSettingsPayload(settings)
	update["openRegistration"] = !settings.OpenRegistration
	if code := ops.do("POST", "/api/admin/settings", update, &body); code != http.StatusForbidden {
		t.Fatalf("delegated admin opening registration=%d body=%v, want 403", code, body)
	}
	update = systemSettingsPayload(settings)
	update["turnstileEnabled"] = !settings.TurnstileEnabled
	if code := ops.do("POST", "/api/admin/settings", update, &body); code != http.StatusForbidden {
		t.Fatalf("delegated admin toggling turnstile=%d body=%v, want 403", code, body)
	}
	if a.config().OpenRegistration != settings.OpenRegistration || a.config().TurnstileEnabled != settings.TurnstileEnabled {
		t.Fatal("rejected settings update was partially applied")
	}
	// 无关字段仍可保存。
	update = systemSettingsPayload(settings)
	update["catchAllEnabled"] = !settings.CatchAllEnabled
	if code := ops.do("POST", "/api/admin/settings", update, &settings); code != http.StatusOK {
		t.Fatalf("operator saving unrelated settings=%d", code)
	}
	// 超管仍可改。
	if code := admin.do("GET", "/api/admin/settings", nil, &settings); code != http.StatusOK {
		t.Fatalf("admin get settings=%d", code)
	}
	beforeToggle := settings.OpenRegistration
	update = systemSettingsPayload(settings)
	update["openRegistration"] = !beforeToggle
	if code := admin.do("POST", "/api/admin/settings", update, &settings); code != http.StatusOK {
		t.Fatalf("super admin toggling registration=%d", code)
	}
	if settings.OpenRegistration != !beforeToggle {
		t.Fatalf("super admin toggle did not persist: got %v want %v", settings.OpenRegistration, !beforeToggle)
	}
}
