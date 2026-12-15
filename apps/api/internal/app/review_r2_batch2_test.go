package app

import (
	"context"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// R2-041：只带一个字段的部分 POST 不能把翻译设置写回默认值。
// 以前六个翻译字段没有 req.has() 回退，任何 `{"siteTitle":"x"}` 都会把
// 引擎重置成 builtin、把 AI 基址/模型/提示词清空。
func TestPartialSettingsPostKeepsTranslationSettings(t *testing.T) {
	a, admin, _ := newAdminPaginationTest(t)
	var settings SystemSettings
	if code := admin.do("GET", "/api/admin/settings", nil, &settings); code != http.StatusOK {
		t.Fatalf("get settings=%d", code)
	}
	update := systemSettingsPayload(settings)
	update["mailTranslateEnabled"] = true
	update["telegramTranslateEnabled"] = true
	update["translateProvider"] = "ai"
	update["translateAiBaseUrl"] = "https://api.example.test/v1"
	update["translateAiKey"] = "sk-keep-me"
	update["translateAiModel"] = "keep-model"
	update["translateAiPrompt"] = "keep-prompt"
	if code := admin.do("POST", "/api/admin/settings", update, &settings); code != http.StatusOK {
		t.Fatalf("save translation settings=%d", code)
	}
	// 只提交一个无关字段。
	if code := admin.do("POST", "/api/admin/settings", map[string]any{"siteTitle": "部分更新"}, &settings); code != http.StatusOK {
		t.Fatalf("partial update=%d", code)
	}
	if code := admin.do("GET", "/api/admin/settings", nil, &settings); code != http.StatusOK {
		t.Fatalf("re-read settings=%d", code)
	}
	if !settings.MailTranslateEnabled || !settings.TelegramTranslateEnabled {
		t.Fatalf("partial update disabled translation: %+v", settings)
	}
	if settings.TranslateProvider != "ai" || settings.TranslateAIBaseURL != "https://api.example.test/v1" ||
		settings.TranslateAIModel != "keep-model" || settings.TranslateAIPrompt != "keep-prompt" {
		t.Fatalf("partial update reset translation fields: %+v", settings)
	}
	if !settings.TranslateAIKeySet {
		t.Fatal("partial update dropped the stored AI key")
	}
	if a.config().TranslateProvider != "ai" {
		t.Fatalf("running config provider=%q, want ai", a.config().TranslateProvider)
	}
}

// mailTranslateAuto 默认关闭；打开后部分更新不能把它写回 false，且公共设置要暴露给前端。
func TestMailTranslateAutoDefaultsOffAndPersists(t *testing.T) {
	a, admin, _ := newAdminPaginationTest(t)
	var settings SystemSettings
	if code := admin.do("GET", "/api/admin/settings", nil, &settings); code != http.StatusOK {
		t.Fatalf("get settings=%d", code)
	}
	if settings.MailTranslateAuto {
		t.Fatal("mailTranslateAuto should default to false")
	}
	update := systemSettingsPayload(settings)
	update["mailTranslateAuto"] = true
	if code := admin.do("POST", "/api/admin/settings", update, &settings); code != http.StatusOK {
		t.Fatalf("save mailTranslateAuto=%d", code)
	}
	if !settings.MailTranslateAuto || !a.config().MailTranslateAuto {
		t.Fatalf("mailTranslateAuto not applied: settings=%+v cfg=%v", settings.MailTranslateAuto, a.config().MailTranslateAuto)
	}
	if code := admin.do("POST", "/api/admin/settings", map[string]any{"siteTitle": "部分更新"}, &settings); code != http.StatusOK {
		t.Fatalf("partial update=%d", code)
	}
	if !settings.MailTranslateAuto {
		t.Fatal("partial update dropped mailTranslateAuto")
	}
	var pub PublicSettings
	if code := admin.do("GET", "/api/public/settings", nil, &pub); code != http.StatusOK {
		t.Fatalf("public settings=%d", code)
	}
	if !pub.MailTranslateAuto {
		t.Fatal("public settings missing mailTranslateAuto")
	}
}

// R2-040：同一次请求里把引擎切到 AI 又清掉 key，必须被拒——否则运行时
// aiTranslateConfigured() 为假，翻译会静默退回内置引擎。
func TestSettingsClearingAIKeyWithAIProviderIsRejected(t *testing.T) {
	_, admin, _ := newAdminPaginationTest(t)
	var settings SystemSettings
	if code := admin.do("GET", "/api/admin/settings", nil, &settings); code != http.StatusOK {
		t.Fatalf("get settings=%d", code)
	}
	update := systemSettingsPayload(settings)
	update["mailTranslateEnabled"] = true
	update["translateProvider"] = "ai"
	update["translateAiKey"] = "sk-first"
	update["translateAiModel"] = "first-model"
	if code := admin.do("POST", "/api/admin/settings", update, &settings); code != http.StatusOK {
		t.Fatalf("save AI settings=%d", code)
	}
	update = systemSettingsPayload(settings)
	update["mailTranslateEnabled"] = true
	update["translateProvider"] = "ai"
	update["translateAiModel"] = "first-model"
	update["clearSecrets"] = []string{"translateAiKey"}
	var body map[string]any
	if code := admin.do("POST", "/api/admin/settings", update, &body); code != http.StatusBadRequest {
		t.Fatalf("clearing AI key while provider=ai: code=%d body=%v, want 400", code, body)
	}
	if code := admin.do("GET", "/api/admin/settings", nil, &settings); code != http.StatusOK {
		t.Fatalf("re-read settings=%d", code)
	}
	if !settings.TranslateAIKeySet || settings.TranslateProvider != "ai" {
		t.Fatalf("rejected update changed translation config: %+v", settings)
	}
}

// R2-042/R2-043：外部邮箱私网访问、AI 翻译端点与 Linux.do 应用凭据是
// 实例级边界，委派管理员改不了。
func TestSettingsInstanceLevelBoundsRequireSuperAdmin(t *testing.T) {
	_, admin, _ := newAdminPaginationTest(t)
	group := createAssignableGroup(t, admin, "设置越界操作员", []string{PermissionSettingsView, PermissionSettingsUpdate})
	if code := admin.do("POST", "/api/admin/users", map[string]any{
		"email": "settings-op@example.net", "displayName": "Settings Op", "role": "user",
		"password": "Password123!", "permissionGroupIds": []string{group.ID},
	}, nil); code != http.StatusCreated {
		t.Fatalf("create operator=%d", code)
	}
	ops := &testClient{t: t, server: admin.server}
	if code := ops.do("POST", "/api/auth/login", map[string]string{"email": "settings-op@example.net", "password": "Password123!"}, nil); code != http.StatusOK {
		t.Fatalf("operator login=%d", code)
	}
	var settings SystemSettings
	if code := ops.do("GET", "/api/admin/settings", nil, &settings); code != http.StatusOK {
		t.Fatalf("operator get settings=%d", code)
	}
	var body map[string]any

	update := systemSettingsPayload(settings)
	update["externalImapAllowPrivateHosts"] = !settings.ExternalIMAPAllowPrivateHosts
	if code := ops.do("POST", "/api/admin/settings", update, &body); code != http.StatusForbidden {
		t.Fatalf("delegate toggling private hosts=%d body=%v, want 403", code, body)
	}

	update = systemSettingsPayload(settings)
	update["translateAiBaseUrl"] = "https://attacker.example.test/v1"
	if code := ops.do("POST", "/api/admin/settings", update, &body); code != http.StatusForbidden {
		t.Fatalf("delegate changing AI endpoint=%d body=%v, want 403", code, body)
	}

	update = systemSettingsPayload(settings)
	update["linuxDoClientId"] = "attacker-client"
	if code := ops.do("POST", "/api/admin/settings", update, &body); code != http.StatusForbidden {
		t.Fatalf("delegate changing linux.do client id=%d body=%v, want 403", code, body)
	}

	// 无关字段仍然可保存。
	update = systemSettingsPayload(settings)
	update["catchAllEnabled"] = !settings.CatchAllEnabled
	if code := ops.do("POST", "/api/admin/settings", update, &settings); code != http.StatusOK {
		t.Fatalf("delegate saving unrelated settings=%d", code)
	}
}

// R2-018：读取侧的范围是「账号级（mailbox_id=”）或本邮箱」，删除相反条目
// 必须同范围，否则账号级的对立条目会留下并继续生效。
func TestDropOppositeSenderRuleRemovesAccountLevelEntry(t *testing.T) {
	a, admin, _ := newAdminPaginationTest(t)
	var domains struct {
		Items []Domain `json:"items"`
	}
	if code := admin.do("GET", "/api/admin/domains", nil, &domains); code != http.StatusOK || len(domains.Items) == 0 {
		t.Fatalf("list domains code=%d", code)
	}
	box := createTestMailbox(t, admin, domains.Items[0].ID, "scopetest", "Scope", "Password123!", nil)
	ctx := t.Context()
	now := "2026-12-04T00:00:00Z"
	for _, id := range []string{"bsr_global", "bsr_scoped"} {
		scope := ""
		if id == "bsr_scoped" {
			scope = box.ID
		}
		if _, err := a.db.ExecContext(ctx, `INSERT INTO blocked_senders (id,user_id,mailbox_id,email,reason,created_at,updated_at)
			VALUES (?,?,?,?,?,?,?)`, id, box.UserID, scope, "bad@example.com", "", now, now); err != nil {
			t.Fatalf("insert blocked sender: %v", err)
		}
	}
	removed, err := a.dropOppositeSenderRule(ctx, "blocked_senders", box.UserID, box.ID, "bad@example.com")
	if err != nil || !removed {
		t.Fatalf("dropOppositeSenderRule removed=%v err=%v", removed, err)
	}
	var left int
	if err := a.db.QueryRowContext(ctx, `SELECT COUNT(1) FROM blocked_senders WHERE user_id=? AND email=?`, box.UserID, "bad@example.com").Scan(&left); err != nil {
		t.Fatalf("count blocked senders: %v", err)
	}
	if left != 0 {
		t.Fatalf("account-level opposite entry survived: %d left", left)
	}
}

// R2-078：只有本产品命名的镜像文件夹才能把最后一段当系统名。用户自建的
// 「账单 · 已删除」不能被判成回收站（否则删除会走永久删 + 远端 EXPUNGE）。
func TestTrashFolderNameRequiresMirrorPrefix(t *testing.T) {
	cases := []struct {
		name string
		want bool
	}{
		{"Trash", true},
		{"已删除", false},
		{"账单 · 已删除", false},
		{"Work · Trash", false},
		{"外部 · Gmail · 已删除邮件", true},
		{"外部 · QQ邮箱 · 回收站", true},
		{"外部 · Gmail · 账单 · 已删除", true},
		{"外部 · Gmail · Work", false},
	}
	for _, tc := range cases {
		if got := isTrashFolderName(tc.name); got != tc.want {
			t.Fatalf("isTrashFolderName(%q)=%v want %v", tc.name, got, tc.want)
		}
	}
	if got := isSpamFolderName("账单 · 垃圾邮件"); got {
		t.Fatal("user folder with · must not be treated as mirror spam folder")
	}
	if !isSpamFolderName("外部 · Gmail · 垃圾邮件") {
		t.Fatal("mirror spam folder not recognized")
	}
}

// R2-196：page 由客户端任意给，page*limit 溢出成负数时会绕过扫描上限，
// 变成 LIMIT -1 的整表扫加负容量 make。越界的页必须直接 400。
func TestAdminDeliveryQueueRejectsOverflowingPage(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/api/admin/delivery-queue?page=9223372036854775807&limit=100", nil)
	a.handleAdminDeliveryQueue(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("overflowing page code=%d body=%s", rec.Code, rec.Body.String())
	}
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodGet, "/api/admin/delivery-queue?page=2&limit=50", nil)
	a.handleAdminDeliveryQueue(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("normal page code=%d body=%s", rec.Code, rec.Body.String())
	}
}

// R2-203：冒号在 Unix 文件名里合法，不能因为一封 `Report: 2024.pdf` 让整次备份失败。
func TestBackupDraftAttachmentPathAllowsColon(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "attachments", "msg_1", "Report: 2024.pdf")
	rel, err := backupDraftAttachmentPath(dir, target, "msg_1")
	if err != nil {
		t.Fatalf("colon filename rejected: %v", err)
	}
	if rel != "attachments/msg_1/Report: 2024.pdf" {
		t.Fatalf("rel=%q", rel)
	}
	if _, err := backupDraftAttachmentPath(dir, filepath.Join(dir, "attachments", "msg_1", "a\\b.pdf"), "msg_1"); err == nil {
		t.Fatal("backslash filename must stay rejected")
	}
	if _, err := backupDraftAttachmentPath(dir, filepath.Join(dir, "attachments", "msg_2", "x.pdf"), "msg_1"); err == nil {
		t.Fatal("attachment outside its message directory must stay rejected")
	}
}

// R2-275：所有 OAuth 回调的 query 都要脱敏，不只是 Google Drive 一条。
func TestOAuthCallbackPathsRedacted(t *testing.T) {
	for _, path := range []string{
		"/api/admin/backups/drive/oauth/callback",
		"/api/auth/linuxdo/callback",
		"/api/external-imap-oauth/gmail/callback",
		"/api/external-imap-oauth/outlook/callback",
	} {
		if !isOAuthCallbackPath(path) {
			t.Fatalf("%s not treated as oauth callback", path)
		}
	}
	for _, path := range []string{"/api/auth/login", "/api/admin/settings", "/api/external-imap-oauth/gmail/start"} {
		if isOAuthCallbackPath(path) {
			t.Fatalf("%s wrongly treated as oauth callback", path)
		}
	}
}

// R2-170：<style> 的内容走 CharData，属性过滤管不到，必须整块丢掉。
func TestSanitizeSenderLogoSVGDropsStyleBlock(t *testing.T) {
	raw := []byte(`<svg xmlns="http://www.w3.org/2000/svg"><style>@import url(https://evil.test/x.css);</style><rect width="1" height="1"/></svg>`)
	out, err := sanitizeSenderLogoSVG(raw)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(out), "@import") || strings.Contains(strings.ToLower(string(out)), "<style") {
		t.Fatalf("style block survived sanitizer: %s", out)
	}
	if !strings.Contains(string(out), "rect") {
		t.Fatalf("shape dropped along with style: %s", out)
	}
}

// R2-289：带引号的查询退回整串短语时，引号会让 trigram 分词器永远 0 命中。
func TestMessageFTSQuotedQueryProducesMatchablePhrase(t *testing.T) {
	for _, query := range []string{`"foo bar"`, `"foo`, `foo "bar baz`} {
		got := messageFTSLiteralQuery(query, "subject")
		if strings.Contains(got, `"""`) {
			t.Fatalf("query %q produced %q", query, got)
		}
		// `foo "bar baz`：未闭合引号里的两个词仍按短语处理，`{subject} : "bar baz"`
		// 是合法的 trigram 短语查询。
		if got != `{subject} : "foo bar"` && got != `{subject} : "foo"` && got != `{subject} : "foo bar baz"` && got != `{subject} : "foo" AND {subject} : "bar baz"` {
			t.Fatalf("query %q produced %q", query, got)
		}
	}
	if got := messageFTSLiteralQuery("alpha beta", "subject"); got != `{subject} : "alpha" AND {subject} : "beta"` {
		t.Fatalf("multi term=%q", got)
	}
}

// R2-270：窗口过期不能把仍生效的锁定清掉。5 次失败落在窗口末尾时，锁会延续
// 到窗口之后；旧 SQL 在窗口过期的那次尝试里顺手清锁并重置计数，等于给枚举者
// 一把随时可用的「解锁键」。
func TestLoginRateLimitLockSurvivesWindowExpiry(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	ctx := context.Background()
	const account, ip = "lock-test@example.test", "203.0.113.77"
	if _, err := a.recordLoginFailure(ctx, account, ip); err != nil {
		t.Fatal(err)
	}
	subject := loginRateLimitSubjects(account, ip)[0]
	now := a.now().UTC()
	blockedUntil := now.Add(10 * time.Minute).Format(time.RFC3339Nano)
	windowStarted := now.Add(-30 * time.Minute).Format(time.RFC3339Nano)
	if _, err := a.db.ExecContext(ctx, `UPDATE login_rate_limits SET failure_count=4,window_started_at=?,blocked_until=? WHERE scope=? AND subject_hash=?`,
		windowStarted, blockedUntil, subject.scope, subject.hash); err != nil {
		t.Fatal(err)
	}
	if _, err := a.recordLoginFailure(ctx, account, ip); err != nil {
		t.Fatal(err)
	}
	var got string
	if err := a.db.QueryRowContext(ctx, `SELECT blocked_until FROM login_rate_limits WHERE scope=? AND subject_hash=?`, subject.scope, subject.hash).Scan(&got); err != nil {
		t.Fatal(err)
	}
	if got != blockedUntil {
		t.Fatalf("active lock cleared by window expiry: got %q want %q", got, blockedUntil)
	}
	if retryAfter, err := a.checkLoginRateLimit(ctx, account, ip); err != nil || retryAfter <= 0 {
		t.Fatalf("checkLoginRateLimit retry=%v err=%v", retryAfter, err)
	}
}
