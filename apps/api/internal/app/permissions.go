package app

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"sort"
	"strings"
	"time"
)

const (
	PermissionMailAccess = "mail.access"

	PermissionMailRead        = "mail.messages.read"
	PermissionMailSend        = "mail.messages.send"
	PermissionMailDrafts      = "mail.messages.drafts"
	PermissionMailSchedule    = "mail.messages.schedule"
	PermissionMailOrganize    = "mail.messages.organize"
	PermissionMailLabels      = "mail.labels.manage"
	PermissionMailAttachments = "mail.attachments.download"

	PermissionMailContacts   = "mail.contacts.manage"
	PermissionMailSignatures = "mail.signatures.manage"
	PermissionMailRules      = "mail.rules.manage"
	PermissionMailBlocked    = "mail.blocked_senders.manage"
	PermissionMailStats      = "mail.stats.view"
	PermissionMailboxApply   = "mail.mailboxes.apply"

	PermissionAdminOverview = "admin.overview.view"

	PermissionUsersView          = "admin.users.view"
	PermissionUsersCreate        = "admin.users.create"
	PermissionUsersUpdate        = "admin.users.update"
	PermissionUsersDelete        = "admin.users.delete"
	PermissionUsersResetPassword = "admin.users.reset_password"

	PermissionGroupsView   = "admin.permission_groups.view"
	PermissionGroupsCreate = "admin.permission_groups.create"
	PermissionGroupsUpdate = "admin.permission_groups.update"
	PermissionGroupsDelete = "admin.permission_groups.delete"

	PermissionDomainsView   = "admin.domains.view"
	PermissionDomainsCreate = "admin.domains.create"
	PermissionDomainsUpdate = "admin.domains.update"
	PermissionDomainsDelete = "admin.domains.delete"

	PermissionDNSView  = "admin.dns.view"
	PermissionDNSCheck = "admin.dns.check"

	PermissionMailboxesView   = "admin.mailboxes.view"
	PermissionMailboxesCreate = "admin.mailboxes.create"
	PermissionMailboxesUpdate = "admin.mailboxes.update"
	PermissionMailboxesDelete = "admin.mailboxes.delete"

	PermissionAliasesView   = "admin.aliases.view"
	PermissionAliasesCreate = "admin.aliases.create"
	PermissionAliasesUpdate = "admin.aliases.update"
	PermissionAliasesDelete = "admin.aliases.delete"

	PermissionMessagesView       = "admin.messages.view"
	PermissionMessagesRead       = "admin.messages.read"
	PermissionMessagesAttachment = "admin.messages.attachments"

	PermissionSettingsView     = "admin.settings.view"
	PermissionSettingsUpdate   = "admin.settings.update"
	PermissionSettingsTestSMTP = "admin.settings.test_smtp"

	PermissionTemplatesView   = "admin.templates.view"
	PermissionTemplatesUpdate = "admin.templates.update"
	PermissionTemplatesReset  = "admin.templates.reset"

	PermissionUsersManage     = PermissionUsersUpdate
	PermissionGroupsManage    = PermissionGroupsUpdate
	PermissionDomainsManage   = PermissionDomainsUpdate
	PermissionDNSManage       = PermissionDNSCheck
	PermissionMailboxesManage = PermissionMailboxesUpdate
	PermissionAliasesManage   = PermissionAliasesUpdate
	PermissionSystemSettings  = PermissionSettingsUpdate
)

const regularUserPermissionMigrationKey = "permission_groups.regular_mail_permissions_v1"

const (
	PermissionGroupSuperAdmin      = "pg_super_admin"
	PermissionGroupRegular         = "pg_regular_user"
	PermissionGroupUserAdmin       = "pg_user_admin"
	PermissionGroupPermissionAdmin = "pg_permission_group_admin"
	PermissionGroupDomainAdmin     = "pg_domain_admin"
	PermissionGroupDNSAdmin        = "pg_dns_admin"
	PermissionGroupMailboxAdmin    = "pg_mailbox_admin"
	PermissionGroupAliasAdmin      = "pg_alias_admin"
	PermissionGroupMessageAudit    = "pg_message_audit"
	PermissionGroupSystemAdmin     = "pg_system_admin"
)

var legacyDefaultPermissionGroupIDs = []string{
	"pg_permission_manager",
	"pg_user_manager",
	"pg_system_operator",
	"pg_mail_operator",
	PermissionGroupUserAdmin,
	PermissionGroupPermissionAdmin,
	PermissionGroupDomainAdmin,
	PermissionGroupDNSAdmin,
	PermissionGroupMailboxAdmin,
	PermissionGroupAliasAdmin,
	PermissionGroupMessageAudit,
	PermissionGroupSystemAdmin,
}

type PermissionInfo struct {
	Key         string `json:"key"`
	Label       string `json:"label"`
	Description string `json:"description"`
	Category    string `json:"category"`
}

type PermissionGroupSummary struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

type PermissionGroup struct {
	ID          string           `json:"id"`
	Name        string           `json:"name"`
	Description string           `json:"description"`
	Permissions []string         `json:"permissions"`
	Limits      PermissionLimits `json:"limits"`
	System      bool             `json:"system"`
	UserCount   int              `json:"userCount"`
	CreatedAt   time.Time        `json:"createdAt"`
	UpdatedAt   time.Time        `json:"updatedAt"`
}

type PermissionLimits struct {
	MaxAttachmentMB int `json:"maxAttachmentMb"`
	SMTPDailyLimit  int `json:"smtpDailyLimit"`
	SMTPMinuteLimit int `json:"smtpMinuteLimit"`
	IMAPMinuteLimit int `json:"imapMinuteLimit"`
	POP3MinuteLimit int `json:"pop3MinuteLimit"`
	// MaxMailboxes limits currently owned mailboxes, including disabled ones.
	// Like every other field here, 0 means unlimited. Deletion or reassignment
	// frees up allowance; the lifetime creation counter is not quota usage.
	MaxMailboxes int `json:"maxMailboxes"`
	// MaxMailboxesPerDay caps creations within a rolling 24 hour window and
	// applies on top of MaxMailboxes, so both must pass. Unused allowance does
	// not accumulate: skipping a day never grants two the next day.
	MaxMailboxesPerDay int `json:"maxMailboxesPerDay"`
}

func defaultPermissionLimits() PermissionLimits {
	return PermissionLimits{
		MaxAttachmentMB:    25,
		SMTPDailyLimit:     200,
		SMTPMinuteLimit:    20,
		IMAPMinuteLimit:    200,
		POP3MinuteLimit:    150,
		MaxMailboxes:       3,
		MaxMailboxesPerDay: 1,
	}
}

// 未知字段/省略字段一律补默认值：零值同时表示 Go 的缺省和「不限」，直接
// json.Unmarshal 进结构体会让「只提交 maxMailboxes」把其余配额静默变成不限。
func (limits *PermissionLimits) UnmarshalJSON(data []byte) error {
	type plainLimits PermissionLimits
	next := defaultPermissionLimits()
	if err := json.Unmarshal(data, (*plainLimits)(&next)); err != nil {
		return err
	}
	*limits = next
	return nil
}

func normalizePermissionLimits(limits PermissionLimits) (PermissionLimits, error) {
	if limits.MaxAttachmentMB < 0 {
		return PermissionLimits{}, errors.New("maxAttachmentMb cannot be negative")
	}
	if limits.SMTPDailyLimit < 0 {
		return PermissionLimits{}, errors.New("smtpDailyLimit cannot be negative")
	}
	if limits.SMTPMinuteLimit < 0 {
		return PermissionLimits{}, errors.New("smtpMinuteLimit cannot be negative")
	}
	if limits.IMAPMinuteLimit < 0 {
		return PermissionLimits{}, errors.New("imapMinuteLimit cannot be negative")
	}
	if limits.POP3MinuteLimit < 0 {
		return PermissionLimits{}, errors.New("pop3MinuteLimit cannot be negative")
	}
	if limits.MaxMailboxes < 0 {
		return PermissionLimits{}, errors.New("maxMailboxes cannot be negative")
	}
	if limits.MaxMailboxesPerDay < 0 {
		return PermissionLimits{}, errors.New("maxMailboxesPerDay cannot be negative")
	}
	return limits, nil
}

func decodeStoredLimits(value string) PermissionLimits {
	limits := defaultPermissionLimits()
	if strings.TrimSpace(value) == "" {
		return limits
	}
	if err := limits.UnmarshalJSON([]byte(value)); err != nil {
		return defaultPermissionLimits()
	}
	normalized, err := normalizePermissionLimits(limits)
	if err != nil {
		return defaultPermissionLimits()
	}
	return normalized
}

func encodePermissionLimits(limits PermissionLimits) string {
	normalized, err := normalizePermissionLimits(limits)
	if err != nil {
		normalized = defaultPermissionLimits()
	}
	data, _ := json.Marshal(normalized)
	return string(data)
}

func mergePermissionLimits(left, right PermissionLimits) PermissionLimits {
	return PermissionLimits{
		MaxAttachmentMB:    mergeLimitValue(left.MaxAttachmentMB, right.MaxAttachmentMB),
		SMTPDailyLimit:     mergeLimitValue(left.SMTPDailyLimit, right.SMTPDailyLimit),
		SMTPMinuteLimit:    mergeLimitValue(left.SMTPMinuteLimit, right.SMTPMinuteLimit),
		IMAPMinuteLimit:    mergeLimitValue(left.IMAPMinuteLimit, right.IMAPMinuteLimit),
		POP3MinuteLimit:    mergeLimitValue(left.POP3MinuteLimit, right.POP3MinuteLimit),
		MaxMailboxes:       mergeLimitValue(left.MaxMailboxes, right.MaxMailboxes),
		MaxMailboxesPerDay: mergeLimitValue(left.MaxMailboxesPerDay, right.MaxMailboxesPerDay),
	}
}

func mergeLimitValue(left, right int) int {
	if left == 0 || right == 0 {
		return 0
	}
	if right > left {
		return right
	}
	return left
}

func minimalLimits() PermissionLimits {
	// minimalLimits sets every field to 1 so that mergePermissionLimits
	// (which takes the max of each field) produces correct aggregation
	// when no group has a limit set for a given field.
	//
	// Every field MUST be non-zero here. mergeLimitValue treats 0 as
	// "unlimited" and lets it absorb any other value, so a field left at its
	// zero value would make the merged limit permanently unlimited without
	// raising an error. TestMinimalLimitsHasNoZeroField guards this.
	return PermissionLimits{
		MaxAttachmentMB:    1,
		SMTPDailyLimit:     1,
		SMTPMinuteLimit:    1,
		IMAPMinuteLimit:    1,
		POP3MinuteLimit:    1,
		MaxMailboxes:       1,
		MaxMailboxesPerDay: 1,
	}
}

func actorCanGrantLimits(actor *User, limits PermissionLimits) bool {
	if actor == nil {
		return false
	}
	if actor.Role == "admin" {
		return true
	}
	return canGrantLimitValue(actor.Limits.MaxAttachmentMB, limits.MaxAttachmentMB) &&
		canGrantLimitValue(actor.Limits.SMTPDailyLimit, limits.SMTPDailyLimit) &&
		canGrantLimitValue(actor.Limits.SMTPMinuteLimit, limits.SMTPMinuteLimit) &&
		canGrantLimitValue(actor.Limits.IMAPMinuteLimit, limits.IMAPMinuteLimit) &&
		canGrantLimitValue(actor.Limits.POP3MinuteLimit, limits.POP3MinuteLimit) &&
		canGrantLimitValue(actor.Limits.MaxMailboxes, limits.MaxMailboxes) &&
		canGrantLimitValue(actor.Limits.MaxMailboxesPerDay, limits.MaxMailboxesPerDay)
}

func canGrantLimitValue(actorLimit, requestedLimit int) bool {
	if actorLimit == 0 {
		return true
	}
	if requestedLimit == 0 {
		return false
	}
	return requestedLimit <= actorLimit
}

func attachmentLimitBytes(limits PermissionLimits) int64 {
	if limits.MaxAttachmentMB <= 0 {
		return 0
	}
	return int64(limits.MaxAttachmentMB) * 1024 * 1024
}

// effectiveMailboxLimit returns how many mailboxes the user may own at once,
// or 0 when unlimited. The per-user bonus earned through quota
// redemption codes is added on top of the group limit, but only when the group
// limit is finite: 0 already means unlimited, so adding a bonus to it would
// turn "unlimited" into a finite number.
func effectiveMailboxLimit(u *User) int {
	if u == nil {
		return 0
	}
	if u.Limits.MaxMailboxes == 0 {
		return 0
	}
	return u.Limits.MaxMailboxes + u.MailboxQuotaBonus
}

var legacyPermissionExpansions = map[string][]string{
	"mail":                    regularUserDefaultPermissions(),
	"mail.messages":           {PermissionMailAccess, PermissionMailRead, PermissionMailSend, PermissionMailDrafts, PermissionMailSchedule, PermissionMailOrganize, PermissionMailAttachments},
	"mail.labels":             {PermissionMailAccess, PermissionMailRead, PermissionMailLabels},
	"mail.contacts":           {PermissionMailContacts},
	"mail.signatures":         {PermissionMailSignatures},
	"mail.rules":              {PermissionMailRules, PermissionMailBlocked},
	"mail.mailboxes":          {PermissionMailboxApply},
	"admin.overview":          {PermissionAdminOverview},
	"admin.users":             {PermissionUsersView, PermissionUsersCreate, PermissionUsersUpdate, PermissionUsersDelete, PermissionUsersResetPassword, PermissionGroupsView},
	"admin.permission_groups": {PermissionGroupsView, PermissionGroupsCreate, PermissionGroupsUpdate, PermissionGroupsDelete},
	"admin.domains":           {PermissionDomainsView, PermissionDomainsCreate, PermissionDomainsUpdate, PermissionDomainsDelete},
	"admin.dns":               {PermissionDomainsView, PermissionDNSView, PermissionDNSCheck},
	"admin.mailboxes":         {PermissionUsersView, PermissionDomainsView, PermissionMailboxesView, PermissionMailboxesCreate, PermissionMailboxesUpdate, PermissionMailboxesDelete},
	"admin.aliases":           {PermissionDomainsView, PermissionAliasesView, PermissionAliasesCreate, PermissionAliasesUpdate, PermissionAliasesDelete},
	"admin.messages":          {PermissionMailboxesView, PermissionMessagesView, PermissionMessagesRead, PermissionMessagesAttachment},
	"admin.settings":          {PermissionDomainsView, PermissionSettingsView, PermissionSettingsUpdate, PermissionSettingsTestSMTP, PermissionTemplatesView, PermissionTemplatesUpdate, PermissionTemplatesReset},
}

var permissionCatalogItems = []PermissionInfo{
	{Key: PermissionMailAccess, Label: "访问邮箱前台", Description: "进入邮箱前台并查看本人邮箱列表。", Category: "邮箱前台"},
	{Key: PermissionMailRead, Label: "查看本人邮件", Description: "查看本人文件夹、邮件列表、星标邮件和邮件正文。", Category: "邮箱前台"},
	{Key: PermissionMailSend, Label: "发送邮件", Description: "使用本人邮箱发送、回复和转发邮件。", Category: "邮箱前台"},
	{Key: PermissionMailDrafts, Label: "管理草稿", Description: "保存、编辑和删除本人草稿。", Category: "邮箱前台"},
	{Key: PermissionMailSchedule, Label: "定时发送", Description: "创建、查看和取消本人定时发送任务。", Category: "邮箱前台"},
	{Key: PermissionMailOrganize, Label: "整理邮件", Description: "标记已读、星标、移动、归档、删除和清理本人邮件。", Category: "邮箱前台"},
	{Key: PermissionMailLabels, Label: "管理邮件标签", Description: "创建标签，并为本人邮件添加或移除标签。", Category: "邮箱前台"},
	{Key: PermissionMailAttachments, Label: "下载附件", Description: "下载本人邮件中的附件。", Category: "邮箱前台"},
	{Key: PermissionMailContacts, Label: "管理联系人", Description: "查看、新增和删除本人的联系人。", Category: "个人中心"},
	{Key: PermissionMailSignatures, Label: "管理签名", Description: "查看、新增、修改和删除本人的邮件签名。", Category: "个人中心"},
	{Key: PermissionMailRules, Label: "管理收件规则", Description: "查看、新增和删除本人的收件规则。", Category: "个人中心"},
	{Key: PermissionMailBlocked, Label: "管理拦截名单", Description: "查看、新增和删除本人的发件人拦截规则。", Category: "个人中心"},
	{Key: PermissionMailStats, Label: "查看邮箱统计", Description: "查看本人邮箱统计和清理概览。", Category: "个人中心"},
	{Key: PermissionMailboxApply, Label: "自助申请邮箱", Description: "在开放申请时为本人申请邮箱账号。", Category: "个人中心"},

	{Key: PermissionAdminOverview, Label: "查看概览", Description: "查看后台统计和首次配置检查。", Category: "概览"},

	{Key: PermissionUsersView, Label: "查看用户", Description: "查看用户列表、状态和绑定邮箱。", Category: "用户"},
	{Key: PermissionUsersCreate, Label: "创建用户", Description: "创建普通用户并分配权限组。", Category: "用户"},
	{Key: PermissionUsersUpdate, Label: "编辑用户", Description: "修改用户显示名称、状态和权限组。", Category: "用户"},
	{Key: PermissionUsersDelete, Label: "删除用户", Description: "删除非受保护用户。", Category: "用户"},
	{Key: PermissionUsersResetPassword, Label: "重置用户密码", Description: "为用户重置登录密码。", Category: "用户"},

	{Key: PermissionGroupsView, Label: "查看权限组", Description: "查看权限组、权限目录和使用人数。", Category: "权限组"},
	{Key: PermissionGroupsCreate, Label: "创建权限组", Description: "创建自定义权限组。", Category: "权限组"},
	{Key: PermissionGroupsUpdate, Label: "编辑权限组", Description: "修改自定义权限组名称、说明和权限。", Category: "权限组"},
	{Key: PermissionGroupsDelete, Label: "删除权限组", Description: "删除未被用户使用的自定义权限组。", Category: "权限组"},

	{Key: PermissionDomainsView, Label: "查看域名", Description: "查看邮件域名和 DKIM 配置。", Category: "域名"},
	{Key: PermissionDomainsCreate, Label: "添加域名", Description: "添加新的邮件域名。", Category: "域名"},
	{Key: PermissionDomainsUpdate, Label: "启停域名", Description: "启用或停用邮件域名。", Category: "域名"},
	{Key: PermissionDomainsDelete, Label: "删除域名", Description: "删除未被邮箱使用的域名。", Category: "域名"},

	{Key: PermissionDNSView, Label: "查看 DNS", Description: "查看域名需要配置的 DNS 记录。", Category: "DNS"},
	{Key: PermissionDNSCheck, Label: "执行 DNS 检测", Description: "触发 MX、SPF、DKIM、DMARC 检测。", Category: "DNS"},

	{Key: PermissionMailboxesView, Label: "查看邮箱账号", Description: "查看邮箱账号列表和归属用户。", Category: "邮箱账号"},
	{Key: PermissionMailboxesCreate, Label: "添加邮箱", Description: "为已有用户添加邮箱。", Category: "邮箱账号"},
	{Key: PermissionMailboxesUpdate, Label: "编辑邮箱账号", Description: "修改邮箱归属、显示名、配额和状态。", Category: "邮箱账号"},
	{Key: PermissionMailboxesDelete, Label: "删除邮箱账号", Description: "删除邮箱账号及关联邮件文件。", Category: "邮箱账号"},

	{Key: PermissionAliasesView, Label: "查看别名转发", Description: "查看别名转发规则。", Category: "别名转发"},
	{Key: PermissionAliasesCreate, Label: "创建别名转发", Description: "创建新的别名转发。", Category: "别名转发"},
	{Key: PermissionAliasesUpdate, Label: "编辑别名转发", Description: "修改别名转发来源、目标和启用状态。", Category: "别名转发"},
	{Key: PermissionAliasesDelete, Label: "删除别名转发", Description: "删除别名转发规则。", Category: "别名转发"},

	{Key: PermissionMessagesView, Label: "查看邮件列表", Description: "查看全局邮件列表和搜索结果。", Category: "邮件审计"},
	{Key: PermissionMessagesRead, Label: "查看邮件正文", Description: "查看任意邮箱及未注册收件人的邮件正文。", Category: "邮件审计"},
	{Key: PermissionMessagesAttachment, Label: "下载邮件附件", Description: "下载全局邮件中的附件。", Category: "邮件审计"},

	{Key: PermissionSettingsView, Label: "查看系统设置", Description: "查看系统、SMTP、安全和邮件设置。", Category: "系统设置"},
	{Key: PermissionSettingsUpdate, Label: "修改系统设置", Description: "保存系统、SMTP、安全和邮件设置。", Category: "系统设置"},
	{Key: PermissionSettingsTestSMTP, Label: "测试 SMTP", Description: "发送 SMTP 测试邮件。", Category: "系统设置"},
	{Key: PermissionTemplatesView, Label: "查看邮件模板", Description: "查看系统邮件模板。", Category: "邮件模板"},
	{Key: PermissionTemplatesUpdate, Label: "编辑邮件模板", Description: "修改系统邮件模板内容。", Category: "邮件模板"},
	{Key: PermissionTemplatesReset, Label: "恢复邮件模板", Description: "将系统邮件模板恢复默认。", Category: "邮件模板"},
}

var permissionSetIndex = func() map[string]bool {
	out := make(map[string]bool, len(permissionCatalogItems))
	for _, item := range permissionCatalogItems {
		out[item.Key] = true
	}
	return out
}()

func permissionCatalog() []PermissionInfo {
	out := make([]PermissionInfo, len(permissionCatalogItems))
	copy(out, permissionCatalogItems)
	return out
}

func allPermissionKeys() []string {
	out := make([]string, 0, len(permissionCatalogItems))
	for _, item := range permissionCatalogItems {
		out = append(out, item.Key)
	}
	return out
}

func addPermissionToSet(item string, seen map[string]bool) bool {
	item = strings.TrimSpace(item)
	if item == "" {
		return true
	}
	if permissionSetIndex[item] {
		seen[item] = true
		return true
	}
	if expanded, ok := legacyPermissionExpansions[item]; ok {
		for _, permission := range expanded {
			seen[permission] = true
		}
		return true
	}
	return false
}

func normalizePermissionList(items []string) ([]string, error) {
	seen := map[string]bool{}
	for _, item := range items {
		item = strings.TrimSpace(item)
		if !addPermissionToSet(item, seen) {
			return nil, fmt.Errorf("invalid permission: %s", item)
		}
	}
	out := make([]string, 0, len(seen))
	for _, item := range allPermissionKeys() {
		if seen[item] {
			out = append(out, item)
		}
	}
	return out, nil
}

func addStoredPermissions(value string, seen map[string]bool) error {
	var raw []string
	if err := json.Unmarshal([]byte(value), &raw); err != nil {
		return err
	}
	for _, item := range raw {
		addPermissionToSet(item, seen)
	}
	return nil
}

func orderedPermissions(seen map[string]bool) []string {
	out := make([]string, 0, len(seen))
	for _, item := range permissionCatalogItems {
		if seen[item.Key] {
			out = append(out, item.Key)
		}
	}
	return out
}

func decodeStoredPermissions(value string) []string {
	seen := map[string]bool{}
	if err := addStoredPermissions(value, seen); err != nil {
		return nil
	}
	return orderedPermissions(seen)
}

func encodePermissions(items []string) string {
	normalized, err := normalizePermissionList(items)
	if err != nil {
		normalized = nil
	}
	data, _ := json.Marshal(normalized)
	return string(data)
}

func defaultPermissionGroups() []PermissionGroup {
	return []PermissionGroup{
		{
			ID:          PermissionGroupSuperAdmin,
			Name:        "超级管理员",
			Description: "拥有全部后台权限，由用户身份决定，不通过权限组分配。",
			Permissions: allPermissionKeys(),
			Limits:      PermissionLimits{},
			System:      true,
		},
		{
			ID:          PermissionGroupRegular,
			Name:        "普通用户",
			Description: "所有注册用户默认继承此组；可在此统一设置收信、发信等邮箱权限。",
			Permissions: regularUserDefaultPermissions(),
			Limits:      defaultPermissionLimits(),
			System:      true,
		},
	}
}

func regularUserDefaultPermissions() []string {
	return []string{
		PermissionMailAccess,
		PermissionMailRead,
		PermissionMailSend,
		PermissionMailDrafts,
		PermissionMailSchedule,
		PermissionMailOrganize,
		PermissionMailLabels,
		PermissionMailAttachments,
		PermissionMailContacts,
		PermissionMailSignatures,
		PermissionMailRules,
		PermissionMailBlocked,
		PermissionMailStats,
		PermissionMailboxApply,
	}
}

func isAssignablePermissionGroupID(groupID string) bool {
	return groupID != "" && groupID != PermissionGroupSuperAdmin && groupID != PermissionGroupRegular
}

// Only the built-in display order is static. Grants and quotas are read on each request.
var defaultGroupOrder = func() map[string]int {
	out := map[string]int{}
	for index, group := range defaultPermissionGroups() {
		out[group.ID] = index
	}
	return out
}()

func (a *App) ensureDefaultPermissionGroups(ctx context.Context) error {
	now := a.now().UTC().Format(time.RFC3339Nano)
	systemColumn := permissionGroupSystemColumnSQL(a.config().DBDriver)
	for _, item := range defaultPermissionGroups() {
		if _, err := a.db.ExecContext(ctx, permissionGroupRenameSQL(a.config().DBDriver), item.Name, item.ID); err != nil {
			return err
		}
		query := upsertSQL(a.config().DBDriver, `INSERT INTO permission_groups(id,name,description,permissions_json,limits_json,`+systemColumn+`,created_at,updated_at)
			VALUES(?,?,?,?,?,?,?,?)`, `(id)`,
			`name=excluded.name,description=excluded.description,permissions_json=excluded.permissions_json,limits_json=excluded.limits_json,`+systemColumn+`=excluded.`+systemColumn+`,updated_at=excluded.updated_at`,
			`name=VALUES(name),description=VALUES(description),permissions_json=VALUES(permissions_json),limits_json=VALUES(limits_json),`+systemColumn+`=VALUES(`+systemColumn+`),updated_at=VALUES(updated_at)`)
		if item.ID == PermissionGroupRegular {
			query = upsertSQL(a.config().DBDriver, `INSERT INTO permission_groups(id,name,description,permissions_json,limits_json,`+systemColumn+`,created_at,updated_at)
				VALUES(?,?,?,?,?,?,?,?)`, `(id)`,
				`name=excluded.name,description=excluded.description,`+systemColumn+`=excluded.`+systemColumn+`,updated_at=excluded.updated_at`,
				`name=VALUES(name),description=VALUES(description),`+systemColumn+`=VALUES(`+systemColumn+`),updated_at=VALUES(updated_at)`)
		}
		if _, err := a.db.ExecContext(ctx, query, item.ID, item.Name, item.Description, encodePermissions(item.Permissions), encodePermissionLimits(item.Limits), boolInt(item.System), now, now); err != nil {
			return err
		}
	}
	if err := a.cleanupLegacyDefaultPermissionGroups(ctx); err != nil {
		return err
	}
	if err := a.ensureRegularUserMailPermissions(ctx); err != nil {
		return err
	}
	return nil
}

func (a *App) ensureRegularUserMailPermissions(ctx context.Context) error {
	var migrated string
	keyColumn := keyColumnSQL(a.config().DBDriver)
	err := a.db.QueryRowContext(ctx, `SELECT value FROM system_settings WHERE `+keyColumn+`=?`, regularUserPermissionMigrationKey).Scan(&migrated)
	if err == nil && migrated == "1" {
		return nil
	}
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	var raw string
	if err := a.db.QueryRowContext(ctx, `SELECT permissions_json FROM permission_groups WHERE id=?`, PermissionGroupRegular).Scan(&raw); err != nil {
		return err
	}
	seen := map[string]bool{}
	for _, permission := range decodeStoredPermissions(raw) {
		seen[permission] = true
	}
	changed := false
	for _, permission := range regularUserDefaultPermissions() {
		if !seen[permission] {
			seen[permission] = true
			changed = true
		}
	}
	now := a.now().UTC().Format(time.RFC3339Nano)
	if changed {
		permissions := make([]string, 0, len(seen))
		for _, permission := range allPermissionKeys() {
			if seen[permission] {
				permissions = append(permissions, permission)
			}
		}
		if _, err := a.db.ExecContext(ctx, `UPDATE permission_groups SET permissions_json=?, updated_at=? WHERE id=?`, encodePermissions(permissions), now, PermissionGroupRegular); err != nil {
			return err
		}
	}
	query := upsertSQL(a.config().DBDriver, `INSERT INTO system_settings(`+keyColumn+`,value,updated_at) VALUES(?,?,?)`, `(`+keyColumn+`)`,
		`value=excluded.value,updated_at=excluded.updated_at`,
		`value=VALUES(value),updated_at=VALUES(updated_at)`)
	_, err = a.db.ExecContext(ctx, query, regularUserPermissionMigrationKey, "1", now)
	return err
}

func (a *App) cleanupLegacyDefaultPermissionGroups(ctx context.Context) error {
	systemColumn := permissionGroupSystemColumnSQL(a.config().DBDriver)
	for _, groupID := range legacyDefaultPermissionGroupIDs {
		var userCount int
		if err := a.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM user_permission_groups WHERE group_id=?`, groupID).Scan(&userCount); err != nil {
			return err
		}
		if userCount == 0 {
			if _, err := a.db.ExecContext(ctx, `DELETE FROM permission_groups WHERE id=? AND `+systemColumn+`=1`, groupID); err != nil {
				return err
			}
			continue
		}
		if _, err := a.db.ExecContext(ctx, `UPDATE permission_groups SET `+systemColumn+`=0, updated_at=? WHERE id=? AND `+systemColumn+`=1`, a.now().UTC().Format(time.RFC3339Nano), groupID); err != nil {
			return err
		}
	}
	return nil
}

type userQueryer interface {
	dbQueryer
	dbRowsQueryer
}

func (a *App) attachUserAuthorization(ctx context.Context, u *User) error {
	return a.attachUserAuthorizationWith(ctx, a.db, u)
}

func (a *App) attachUserAuthorizationWith(ctx context.Context, db userQueryer, u *User) error {
	if u == nil {
		return nil
	}
	if err := a.attachUserGrants(ctx, db, u); err != nil {
		return err
	}
	return attachMailboxQuotaCounters(ctx, db, u)
}

// Callers that already selected mailboxQuotaColumns only need group grants.
func (a *App) attachUserGrants(ctx context.Context, db dbRowsQueryer, u *User) error {
	authorization, err := authorizationForUserWith(ctx, db, u.ID, u.Role)
	if err != nil {
		return err
	}
	u.Permissions = authorization.Permissions
	u.Limits = authorization.Limits
	u.PermissionGroupIDs = authorization.GroupIDs
	u.PermissionGroups = authorization.Groups
	u.Protected = a.isDefaultAdminUser(u)
	return nil
}

type userAuthorization struct {
	Permissions []string
	Limits      PermissionLimits
	GroupIDs    []string
	Groups      []PermissionGroupSummary
}

const mailboxQuotaColumns = `u.mailboxes_created_total,u.mailbox_quota_bonus,
 (SELECT COUNT(*) FROM mailboxes mb WHERE mb.user_id=u.id)`

// attachMailboxQuotaCounters loads the per-user mailbox counters. Missing rows
// are tolerated so that callers holding a user struct for an already-deleted
// account do not fail authorization with a confusing error.
func attachMailboxQuotaCounters(ctx context.Context, db dbQueryer, u *User) error {
	var createdTotal, bonus, count int
	err := db.QueryRowContext(ctx,
		`SELECT `+mailboxQuotaColumns+` FROM users u WHERE u.id=?`, u.ID).
		Scan(&createdTotal, &bonus, &count)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	u.MailboxesCreatedTotal = createdTotal
	u.MailboxCount = count
	u.MailboxQuotaBonus = bonus
	return nil
}

func (a *App) authorizationForUser(ctx context.Context, userID, role string) (userAuthorization, error) {
	return authorizationForUserWith(ctx, a.db, userID, role)
}

func authorizationForUserWith(ctx context.Context, db dbRowsQueryer, userID, role string) (userAuthorization, error) {
	if role == "admin" {
		group := PermissionGroupSummary{ID: PermissionGroupSuperAdmin, Name: "超级管理员"}
		return userAuthorization{
			Permissions: allPermissionKeys(),
			GroupIDs:    []string{group.ID},
			Groups:      []PermissionGroupSummary{group},
		}, nil
	}

	seen := map[string]bool{}
	limits := minimalLimits()
	groups := []PermissionGroupSummary{}
	rows, err := db.QueryContext(ctx, `SELECT pg.id,pg.name,pg.permissions_json,pg.limits_json
		FROM permission_groups pg WHERE pg.id=?
		AND NOT EXISTS (
			SELECT 1 FROM user_permission_groups upg
			JOIN permission_groups assigned ON assigned.id=upg.group_id
			WHERE upg.user_id=? AND assigned.id NOT IN (?,?)
		)
		UNION ALL
		SELECT pg.id,pg.name,pg.permissions_json,pg.limits_json
		FROM permission_groups pg
		JOIN user_permission_groups upg ON upg.group_id=pg.id
		WHERE upg.user_id=? AND pg.id<>?`, PermissionGroupRegular, userID, PermissionGroupSuperAdmin, PermissionGroupRegular, userID, PermissionGroupRegular)
	if err != nil {
		return userAuthorization{}, err
	}
	defer rows.Close()
	// Permission union and limit merging are idempotent. Adjacent groups often
	// share the same default JSON. Reuse only within this result set.
	var previousPermissions, previousLimits string
	for rows.Next() {
		var groupID, name, permissionsJSON, limitsJSON string
		if err := rows.Scan(&groupID, &name, &permissionsJSON, &limitsJSON); err != nil {
			return userAuthorization{}, err
		}
		if groupID == PermissionGroupRegular {
			limits = decodeStoredLimits(limitsJSON)
		} else if isAssignablePermissionGroupID(groupID) {
			if len(groups) == 0 || limitsJSON != previousLimits {
				limits = mergePermissionLimits(limits, decodeStoredLimits(limitsJSON))
			}
		} else {
			continue
		}
		if len(groups) == 0 || permissionsJSON != previousPermissions {
			// Invalid stored JSON contributes no permissions.
			_ = addStoredPermissions(permissionsJSON, seen)
		}
		previousPermissions, previousLimits = permissionsJSON, limitsJSON
		groups = append(groups, PermissionGroupSummary{ID: groupID, Name: name})
	}
	if err := rows.Err(); err != nil {
		return userAuthorization{}, err
	}
	return summarizeAuthorization(groups, seen, limits, defaultGroupOrder), nil
}

func summarizeAuthorization(groups []PermissionGroupSummary, seen map[string]bool, limits PermissionLimits, order map[string]int) userAuthorization {
	if len(groups) == 0 {
		// A missing default group must not manufacture permissions or unlimited quotas.
		groups = append(groups, PermissionGroupSummary{ID: PermissionGroupRegular, Name: "普通用户"})
		limits = defaultPermissionLimits()
	}
	if len(groups) == 1 {
		return userAuthorization{Permissions: orderedPermissions(seen), Limits: limits, GroupIDs: []string{groups[0].ID}, Groups: groups}
	}

	sort.SliceStable(groups, func(i, j int) bool {
		left, leftOK := order[groups[i].ID]
		right, rightOK := order[groups[j].ID]
		if leftOK && rightOK {
			return left < right
		}
		if leftOK != rightOK {
			return leftOK
		}
		return strings.ToLower(groups[i].Name) < strings.ToLower(groups[j].Name)
	})
	groupIDs := make([]string, 0, len(groups))
	for _, group := range groups {
		groupIDs = append(groupIDs, group.ID)
	}
	sort.SliceStable(groupIDs, func(i, j int) bool {
		left, leftOK := order[groupIDs[i]]
		right, rightOK := order[groupIDs[j]]
		if leftOK && rightOK {
			return left < right
		}
		if leftOK != rightOK {
			return leftOK
		}
		return groupIDs[i] < groupIDs[j]
	})

	return userAuthorization{
		Permissions: orderedPermissions(seen),
		Limits:      limits,
		GroupIDs:    groupIDs,
		Groups:      groups,
	}
}

// Stay below the 999-parameter limit even for three-column membership inserts.
const permissionGroupBatchSize = 300

type storedGroupGrant struct {
	permissions, limits string
}

// Read both halves of a grant from the same row, including uncommitted changes
// in the caller's transaction. Missing explicit groups must never trigger fallback.
func (a *App) loadGroupGrants(ctx context.Context, tx *sql.Tx, ids []string) (map[string]storedGroupGrant, error) {
	var db dbRowsQueryer = a.db
	lock := ""
	if tx != nil {
		db = tx
		// Registration and assignment must keep the validated definitions
		// stable until commit. Shared locks allow concurrent assignments.
		switch a.config().DBDriver {
		case databaseDriverPostgres:
			lock = " FOR SHARE"
		case databaseDriverMySQL:
			lock = " LOCK IN SHARE MODE"
		}
	}
	grants := make(map[string]storedGroupGrant, len(ids))
	for batch := range slices.Chunk(ids, permissionGroupBatchSize) {
		args := make([]any, len(batch))
		for i, id := range batch {
			args[i] = id
		}
		params := strings.TrimSuffix(strings.Repeat("?,", len(batch)), ",")
		rows, err := db.QueryContext(ctx, "SELECT id,permissions_json,limits_json FROM permission_groups WHERE id IN ("+params+")"+lock, args...)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var id string
			var grant storedGroupGrant
			if err := rows.Scan(&id, &grant.permissions, &grant.limits); err != nil {
				rows.Close()
				return nil, err
			}
			grants[id] = grant
		}
		if err := rows.Err(); err != nil {
			return nil, err
		}
	}
	return grants, nil
}

// Only validation and grant-policy failures are safe to return to callers.
// A driver error during lookup or replacement is a failed server operation.
type groupAssignmentInputError string

func (e groupAssignmentInputError) Error() string { return string(e) }

func respondGroupAssignmentError(w http.ResponseWriter, err error) {
	var input groupAssignmentInputError
	if errors.As(err, &input) {
		badRequest(w, input)
		return
	}
	respondError(w, http.StatusInternalServerError, "failed to save user permission groups")
}

func (a *App) effectiveGroupGrant(ctx context.Context, tx *sql.Tx, groupIDs []string) ([]string, PermissionLimits, error) {
	ids := cleanIDList(groupIDs)
	for _, id := range ids {
		if !isAssignablePermissionGroupID(id) {
			return nil, PermissionLimits{}, groupAssignmentInputError("permission group not assignable: " + id)
		}
	}
	if len(ids) == 0 {
		ids = []string{PermissionGroupRegular}
	}
	grants, err := a.loadGroupGrants(ctx, tx, ids)
	if err != nil {
		return nil, PermissionLimits{}, err
	}
	limits := minimalLimits()
	seen := map[string]bool{}
	for _, id := range ids {
		grant, ok := grants[id]
		if !ok {
			if id == PermissionGroupRegular {
				return []string{}, defaultPermissionLimits(), nil
			}
			return nil, PermissionLimits{}, groupAssignmentInputError("permission group not found: " + id)
		}
		// Malformed stored permissions contribute no keys, as on login.
		_ = addStoredPermissions(grant.permissions, seen)
		limits = mergePermissionLimits(limits, decodeStoredLimits(grant.limits))
	}
	return orderedPermissions(seen), limits, nil
}

func (a *App) effectivePermissionsForUserGroups(ctx context.Context, tx *sql.Tx, groupIDs []string) ([]string, error) {
	permissions, _, err := a.effectiveGroupGrant(ctx, tx, groupIDs)
	return permissions, err
}

func userHasPermission(user *User, permission string) bool {
	if user == nil {
		return false
	}
	if user.Role == "admin" {
		return true
	}
	for _, item := range user.Permissions {
		if item == permission {
			return true
		}
	}
	return false
}

func userHasAnyPermission(user *User, permissions ...string) bool {
	if user == nil {
		return false
	}
	if user.Role == "admin" {
		return true
	}
	for _, permission := range permissions {
		if userHasPermission(user, permission) {
			return true
		}
	}
	return false
}

func userHasAdminAccess(user *User) bool {
	if user == nil {
		return false
	}
	if user.Role == "admin" {
		return true
	}
	// Require a catalog entry as well as the prefix. A stale or unknown
	// admin.* key must not confer access to management routes.
	for _, key := range user.Permissions {
		if strings.HasPrefix(key, "admin.") && permissionSetIndex[key] {
			return true
		}
	}
	return false
}

func (a *App) requireAdminAccess(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !userHasAdminAccess(currentUser(r)) {
			respondError(w, http.StatusForbidden, "admin permission required")
			return
		}
		next.ServeHTTP(w, r)
	})
}

// requireSuperAdmin restricts a route to actual super administrators.
//
// This is deliberately not expressed as a permission key: a key could be
// granted through a permission group, which is exactly what the callers of
// this middleware must prevent. Note that it is stricter than
// requireAdminAccess, which only means "holds some admin.* permission".
func (a *App) requireSuperAdmin(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		user := currentUser(r)
		if user == nil || user.Role != "admin" {
			respondError(w, http.StatusForbidden, "super administrator required")
			return
		}
		next.ServeHTTP(w, r)
	})
}

func (a *App) requirePermission(permission string) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if !userHasPermission(currentUser(r), permission) {
				respondError(w, http.StatusForbidden, "permission required")
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}

func (a *App) requireAllPermissions(permissions ...string) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			user := currentUser(r)
			for _, permission := range permissions {
				if !userHasPermission(user, permission) {
					respondError(w, http.StatusForbidden, "permission required")
					return
				}
			}
			next.ServeHTTP(w, r)
		})
	}
}

func (a *App) requireAnyPermission(permissions ...string) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if !userHasAnyPermission(currentUser(r), permissions...) {
				respondError(w, http.StatusForbidden, "permission required")
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}

func actorCanGrantPermissions(actor *User, permissions []string) bool {
	if actor == nil {
		return false
	}
	if actor.Role == "admin" {
		return true
	}
	for _, permission := range permissions {
		if !userHasPermission(actor, permission) {
			return false
		}
	}
	return true
}

// permissionsHeldOutsideGroup 返回操作者在 groupID 之外（其它分组）持有的权限集合。
// 组成员资格会让「操作者持有本组全部权限」恒为真，所以判断「能不能从组里删掉某个
// 权限」不能拿组权限和操作者的有效权限（含本组）比，必须拿本组之外的来源来比。
func permissionsHeldOutsideGroup(ctx context.Context, tx *sql.Tx, userID, groupID string) (map[string]bool, error) {
	out := map[string]bool{}
	rows, err := tx.QueryContext(ctx, `SELECT pg.permissions_json FROM permission_groups pg
		JOIN user_permission_groups upg ON upg.group_id=pg.id
		WHERE upg.user_id=? AND pg.id<>?`, userID, groupID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var raw string
		if err := rows.Scan(&raw); err != nil {
			return nil, err
		}
		for _, permission := range decodeStoredPermissions(raw) {
			out[permission] = true
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return out, nil
}

func (a *App) setUserPermissionGroups(ctx context.Context, tx *sql.Tx, userID string, groupIDs []string, actor *User) error {
	groupPermissions, groupLimits, err := a.effectiveGroupGrant(ctx, tx, groupIDs)
	if err != nil {
		return err
	}
	if !actorCanGrantPermissions(actor, groupPermissions) {
		return groupAssignmentInputError("cannot assign permissions you do not hold")
	}
	if !actorCanGrantLimits(actor, groupLimits) {
		return groupAssignmentInputError("cannot assign limits above your own")
	}
	return a.writeUserPermissionGroups(ctx, tx, userID, groupIDs)
}

// permissionLimitsForGroupsTx merges the quota limits of an explicit group set.
//
// Self-registration writes the user's group rows inside the same transaction as the
// user, so attachUserAuthorization cannot be used there: it reads through a.db and
// therefore cannot see uncommitted membership. The group IDs are known at that point,
// so the limits are merged straight from permission_groups, which is committed data.
//
// Precedence mirrors authorizationForUser: explicit groups replace the regular
// group; only users without explicit groups receive regular-user defaults.
func (a *App) permissionLimitsForGroupsTx(ctx context.Context, tx *sql.Tx, groupIDs []string) (PermissionLimits, error) {
	_, limits, err := a.effectiveGroupGrant(ctx, tx, groupIDs)
	return limits, err
}

// writeUserPermissionGroups replaces a user's group membership without checking
// an actor's authority to grant it.
//
// This bypasses actorCanGrantPermissions / actorCanGrantLimits, which is only
// correct because self-registration has no actor at all: actorCanGrantPermissions
// returns false for a nil actor, so setUserPermissionGroups can never be used on
// the registration path. Do not call this from anything an authenticated user
// drives — that is what setUserPermissionGroups is for.
//
// Callers must still validate the group IDs. The invite path does so twice: once
// when the code is created and again when it is consumed, because a group may
// have been deleted in between.
func (a *App) writeUserPermissionGroups(ctx context.Context, tx *sql.Tx, userID string, groupIDs []string) error {
	groupIDs = cleanIDList(groupIDs)
	for _, groupID := range groupIDs {
		if !isAssignablePermissionGroupID(groupID) {
			return groupAssignmentInputError("permission group not assignable: " + groupID)
		}
	}
	// 没有调用方事务时自己开一个：先 DELETE 全部成员关系再分批 INSERT，
	// 中途失败会把用户留在「只剩部分权限组」甚至零权限组的状态。
	if tx == nil {
		ownTx, err := a.db.BeginTx(ctx, nil)
		if err != nil {
			return err
		}
		defer ownTx.Rollback()
		if err := a.writeUserPermissionGroups(ctx, ownTx, userID, groupIDs); err != nil {
			return err
		}
		return ownTx.Commit()
	}
	if _, err := tx.ExecContext(ctx, "DELETE FROM user_permission_groups WHERE user_id=?", userID); err != nil {
		return err
	}
	now := a.now().UTC().Format(time.RFC3339Nano)
	for batch := range slices.Chunk(groupIDs, permissionGroupBatchSize) {
		args := make([]any, 0, len(batch)*3)
		for _, id := range batch {
			args = append(args, userID, id, now)
		}
		values := strings.TrimSuffix(strings.Repeat("(?,?,?),", len(batch)), ",")
		result, err := tx.ExecContext(ctx, "INSERT INTO user_permission_groups(user_id,group_id,created_at) VALUES "+values, args...)
		if err != nil {
			return err
		}
		// Each cleaned ID must create one membership. An ignored row must roll
		// back the previous DELETE and any batches already inserted.
		n, err := result.RowsAffected()
		if err != nil {
			return err
		}
		if n != int64(len(batch)) {
			return fmt.Errorf("inserted %d of %d group memberships", n, len(batch))
		}
	}
	return nil
}

// errPermissionGroupNotAssignable marks validation failures of
// validateAssignableGroupIDsTx so callers can tell them apart from database errors.
var errPermissionGroupNotAssignable = errors.New("permission group is missing or not assignable")

// validateAssignableGroupIDsTx confirms every ID is an existing, assignable
// group. Used when binding groups to an invite code and again when consuming it.
func (a *App) validateAssignableGroupIDsTx(ctx context.Context, tx *sql.Tx, groupIDs []string) error {
	ids := cleanIDList(groupIDs)
	for _, id := range ids {
		if !isAssignablePermissionGroupID(id) {
			return fmt.Errorf("%w: %s", errPermissionGroupNotAssignable, id)
		}
	}
	grants, err := a.loadGroupGrants(ctx, tx, ids)
	if err != nil {
		return err
	}
	for _, id := range ids {
		if _, ok := grants[id]; !ok {
			return fmt.Errorf("%w: %s", errPermissionGroupNotAssignable, id)
		}
	}
	return nil
}

// The user list filter and the single-group response must include implicit
// regular members and ignore legacy system-only assignments.
const regularGroupMemberPredicate = "u.role<>'admin' AND NOT EXISTS (SELECT 1 FROM user_permission_groups g JOIN permission_groups pg ON pg.id=g.group_id WHERE g.user_id=u.id AND g.group_id NOT IN (?,?))"

func (a *App) permissionGroupByID(ctx context.Context, db dbQueryer, id string) (*PermissionGroup, error) {
	systemColumn := "pg." + permissionGroupSystemColumnSQL(a.config().DBDriver)
	// Keep custom group reads on the group membership index.
	count := "SELECT COUNT(*) FROM user_permission_groups WHERE group_id=pg.id"
	var args []any
	switch id {
	case PermissionGroupRegular:
		count = "SELECT COUNT(*) FROM users u WHERE " + regularGroupMemberPredicate
		args = []any{PermissionGroupSuperAdmin, PermissionGroupRegular}
	case PermissionGroupSuperAdmin:
		count = "SELECT COUNT(*) FROM users WHERE role='admin'"
	}
	row := db.QueryRowContext(ctx, "SELECT pg.id,pg.name,pg.description,pg.permissions_json,pg.limits_json,"+systemColumn+",pg.created_at,pg.updated_at,("+count+") FROM permission_groups pg WHERE pg.id=?", append(args, id)...)
	var group PermissionGroup
	var rawPermissions, rawLimits, created, updated string
	var system int
	if err := row.Scan(&group.ID, &group.Name, &group.Description, &rawPermissions, &rawLimits, &system, &created, &updated, &group.UserCount); err != nil {
		return nil, err
	}
	group.Permissions = decodeStoredPermissions(rawPermissions)
	group.Limits = decodeStoredLimits(rawLimits)
	group.System = intBool(system)
	group.CreatedAt = parseTime(created)
	group.UpdatedAt = parseTime(updated)
	return &group, nil
}

func (a *App) isDefaultAdminUser(u *User) bool {
	if u == nil {
		return false
	}
	adminEmail := normalizeEmail(a.config().AdminEmail)
	return adminEmail != "" && strings.EqualFold(normalizeEmail(u.Email), adminEmail)
}

func sortPermissionGroups(items []PermissionGroup) {
	order := defaultGroupOrder
	sort.SliceStable(items, func(i, j int) bool {
		left, leftOK := order[items[i].ID]
		right, rightOK := order[items[j].ID]
		if leftOK && rightOK {
			return left < right
		}
		if leftOK != rightOK {
			return leftOK
		}
		return strings.ToLower(items[i].Name) < strings.ToLower(items[j].Name)
	})
}

// attachUsersAuthorizationBatch 用于用户列表，邮箱计数与配额已由列表 SQL 读取。
// 组定义与成员关系在同一条语句中分别返回，避免按成员重复传输权限 JSON，
// NULL user_id 表示组定义。
func (a *App) attachUsersAuthorizationBatch(ctx context.Context, db dbRowsQueryer, items []AdminUser) error {
	// Administrators get their grants from the role alone. Don't query group
	// membership for them, even when the page contains only administrators.
	memberCount := 0
	for i := range items {
		u := &items[i].User
		if u.Role == "admin" {
			if err := a.attachUserGrants(ctx, db, u); err != nil {
				return err
			}
		} else {
			memberCount++
		}
	}
	if memberCount == 0 {
		return nil
	}
	// Restrict both halves to the requested users for bounded pages. Large
	// legacy full listings avoid expanding an unbounded number of parameters.
	var args []any
	membership := "user_permission_groups"
	query := ""
	if memberCount <= adminListMaxPageSize {
		membership = "selected_members"
		query = "WITH selected_members AS (SELECT user_id,group_id FROM user_permission_groups WHERE user_id IN (" + strings.TrimSuffix(strings.Repeat("?,", memberCount), ",") + ")) "
		args = make([]any, 0, memberCount+3)
		for i := range items {
			if items[i].Role != "admin" {
				args = append(args, items[i].ID)
			}
		}
	}
	query += `SELECT NULL,pg.id,pg.name,pg.permissions_json,pg.limits_json
        FROM permission_groups pg WHERE pg.id=? OR pg.id IN (SELECT group_id FROM ` + membership + `)
        UNION ALL
        SELECT user_id,group_id,'','','' FROM ` + membership + ` WHERE group_id NOT IN (?,?)`
	args = append(args, PermissionGroupRegular, PermissionGroupSuperAdmin, PermissionGroupRegular)
	rows, err := db.QueryContext(ctx, query, args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	type grant struct {
		name        string
		permissions []string
		limits      PermissionLimits
	}
	grants := map[string]grant{}
	assignments := map[string][]string{}
	for rows.Next() {
		var userID sql.NullString
		var id, name, perms, limits string
		if err := rows.Scan(&userID, &id, &name, &perms, &limits); err != nil {
			return err
		}
		if !userID.Valid {
			grants[id] = grant{name, decodeStoredPermissions(perms), decodeStoredLimits(limits)}
		} else if isAssignablePermissionGroupID(id) {
			assignments[userID.String] = append(assignments[userID.String], id)
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	order := defaultGroupOrder
	for i := range items {
		u := &items[i]
		if u.Role == "admin" {
			continue
		}
		u.Protected = a.isDefaultAdminUser(&u.User)
		ids := assignments[u.ID]
		// A single group's permissions are already normalized in catalog order.
		// Copy the slice so edits to one user's response cannot affect a peer.
		if len(ids) <= 1 {
			id := PermissionGroupRegular
			if len(ids) == 1 {
				id = ids[0]
			}
			if g, ok := grants[id]; ok {
				u.Permissions = append([]string{}, g.permissions...)
				u.Limits = g.limits
				u.PermissionGroupIDs = []string{id}
				u.PermissionGroups = []PermissionGroupSummary{{ID: id, Name: g.name}}
				continue
			}
		}
		groups := make([]PermissionGroupSummary, 0, max(1, len(ids)))
		seen := map[string]bool{}
		limits := minimalLimits()
		for _, id := range ids {
			g, ok := grants[id]
			if !ok {
				continue
			}
			groups = append(groups, PermissionGroupSummary{ID: id, Name: g.name})
			limits = mergePermissionLimits(limits, g.limits)
			for _, p := range g.permissions {
				seen[p] = true
			}
		}
		if len(groups) == 0 {
			if g, ok := grants[PermissionGroupRegular]; ok {
				groups = append(groups, PermissionGroupSummary{ID: PermissionGroupRegular, Name: g.name})
				limits = g.limits
				for _, p := range g.permissions {
					seen[p] = true
				}
			}
		}
		auth := summarizeAuthorization(groups, seen, limits, order)
		u.Permissions, u.Limits = auth.Permissions, auth.Limits
		u.PermissionGroupIDs, u.PermissionGroups = auth.GroupIDs, auth.Groups
	}
	return nil
}
