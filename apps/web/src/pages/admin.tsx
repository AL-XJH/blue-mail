import { AdminLayout } from "@/components/admin-layout"
import { dnsStatusLabel } from "@/lib/diagnostic-messages"
import { uiText, useLanguage as useUiLanguage } from "@/lib/language"
import * as React from "react"
import { useSearchParams } from "react-router-dom"
import { useQuery } from "@tanstack/react-query"
import { ArrowRight, CheckCircle2, Circle } from "lucide-react"
import { api, AdminOverview, Domain, SystemSettings } from "@/lib/api"
import { cn, formatBytes } from "@/lib/utils"
import { Button } from "@/components/ui/button"
import { Card, CardContent, CardHeader, CardTitle } from "@/components/ui/card"
import { ScrollArea } from "@/components/ui/scroll-area"
import {
  dnsTone,
  adminSectionKeys as sectionKeys,
  adminSectionLabels as sectionLabels,
  adminSectionPermissions as sectionPermissions,
  type AdminSection as Section,
} from "@/components/admin-config"
import { StatusBadge } from "@/components/status-badge"
import { useMe } from "@/hooks/use-me"
import { hasAnyPermission, hasPermission } from "@/lib/permissions"
import { ApiError } from "@/lib/ui-errors"
import { Empty, InfoLine } from "@/components/admin-fields"

// 列表查询仍在路由层启动，与当前分区的代码并行加载。
const UsersSection = React.lazy(() => import("@/components/admin-users"))
const DomainsSection = React.lazy(() =>
  import("@/components/admin-addresses").then((module) => ({ default: module.DomainsSection }))
)
const MailboxesSection = React.lazy(() =>
  import("@/components/admin-addresses").then((module) => ({ default: module.MailboxesSection }))
)
const AliasesSection = React.lazy(() =>
  import("@/components/admin-addresses").then((module) => ({ default: module.AliasesSection }))
)
const PermissionGroupsSection = React.lazy(() => import("@/components/admin-permission-groups"))
const AdminMessagesSection = React.lazy(() =>
  import("@/components/admin-mail-activity").then((module) => ({
    default: module.AdminMessagesSection,
  }))
)
const AdminSendAuditSection = React.lazy(() =>
  import("@/components/admin-mail-activity").then((module) => ({
    default: module.AdminSendAuditSection,
  }))
)
const AdminDeliveryQueueSection = React.lazy(() => import("@/components/admin-delivery-queue"))
const SystemSettingsSection = React.lazy(() => import("@/components/admin-system-settings"))
const BackupDestinationsSection = React.lazy(() =>
  import("@/components/backup-destinations-section").then((module) => ({
    default: module.BackupDestinationsSection,
  }))
)
const DomainCertificateSection = React.lazy(() =>
  import("@/components/domain-certificate-section").then((module) => ({
    default: module.DomainCertificateSection,
  }))
)

export function AdminPage() {
  useUiLanguage()

  const me = useMe()
  const user = me.data?.user
  const [params, setParams] = useSearchParams()
  const canOverview = hasPermission(user, "admin.overview.view")
  const canUsersView = hasPermission(user, "admin.users.view")
  const canPermissionGroupsView = hasPermission(user, "admin.permission_groups.view")
  const canDomainsView = hasPermission(user, "admin.domains.view")
  const canDNSView = hasPermission(user, "admin.dns.view")
  const canMailboxesView = hasPermission(user, "admin.mailboxes.view")
  const canAliasesView = hasPermission(user, "admin.aliases.view")
  const canSettingsView = hasPermission(user, "admin.settings.view")
  const canSettingsUpdate = hasPermission(user, "admin.settings.update")
  const canTemplatesView = hasPermission(user, "admin.templates.view")
  const visibleSections = sectionKeys.filter((key) =>
    key === "backups" ? user?.role === "admin" : hasAnyPermission(user, sectionPermissions[key])
  )
  const rawSection = params.get("section") as Section | null
  const section: Section =
    rawSection && visibleSections.includes(rawSection)
      ? rawSection
      : visibleSections[0] || "overview"
  // 新建邮箱和开放域名选择器各自在显示时按需读取同一份缓存。
  const needsDomains = section === "overview" || section === "domains" || section === "aliases"
  const canListDomains =
    canDomainsView ||
    canDNSView ||
    canMailboxesView ||
    canAliasesView ||
    canSettingsView ||
    canTemplatesView
  const overview = useQuery({
    queryKey: ["admin", "overview"],
    queryFn: api.adminOverview,
    enabled: !!user && canOverview && section === "overview",
  })
  const users = useQuery({
    queryKey: ["admin", "users"],
    queryFn: api.users,
    enabled: !!user && section === "users" && canUsersView,
  })
  const permissionGroups = useQuery({
    queryKey: ["admin", "permission-groups"],
    queryFn: api.permissionGroups,
    enabled: !!user && section === "permissionGroups" && canPermissionGroupsView,
  })
  const domains = useQuery({
    queryKey: ["admin", "domains"],
    queryFn: api.domains,
    enabled: !!user && needsDomains && canListDomains,
  })
  const mailboxes = useQuery({
    queryKey: ["admin", "mailboxes"],
    queryFn: api.mailboxes,
    enabled: !!user && section === "mailboxes" && canMailboxesView,
  })
  const aliases = useQuery({
    queryKey: ["admin", "aliases"],
    queryFn: api.aliases,
    enabled: !!user && canAliasesView && section === "aliases",
  })
  const settings = useQuery({
    queryKey: ["admin", "settings"],
    queryFn: api.systemSettings,
    enabled: !!user && canSettingsView && (section === "overview" || section === "settings"),
  })

  // 禁用查询不会隐藏旧缓存，权限和读取结果必须同时满足才能展示。
  const domainItems = canListDomains ? domains.data?.items || [] : []
  // 临时网络错误保留编辑表单，避免后台刷新失败时丢失未提交的字段。
  const forbidden = settings.error instanceof ApiError && [401, 403].includes(settings.error.status)
  const currentSettings = canSettingsView && !forbidden ? settings.data : undefined
  const overviewQueries = [
    ...(canOverview ? [overview] : []),
    ...(canListDomains ? [domains] : []),
    ...(canSettingsView ? [settings] : []),
  ]
  const failed =
    section === "overview" && canOverview
      ? overviewQueries.filter((query) => query.isError)
      : section === "settings" && canSettingsView && settings.isError
        ? [settings]
        : []
  const mailboxItems = mailboxes.data?.items || []
  const aliasItems = aliases.data?.items || []
  if (!user) return null
  return (
    <AdminLayout user={user} section={section} sections={visibleSections}>
      <header className="hidden h-20 shrink-0 items-center border-b border-border/70 md:flex">
        <div className="mx-auto flex w-full max-w-6xl items-center px-6">
          <h1 className="text-2xl font-semibold tracking-tight">
            {uiText(sectionLabels[section])}
          </h1>
        </div>
      </header>
      <ScrollArea className="min-h-0 flex-1">
        <main className="mx-auto w-full max-w-6xl p-4 sm:p-6">
          {failed.length > 0 && (
            <div role="alert" className="mb-4 flex items-center gap-3 text-sm text-destructive">
              {uiText(section === "overview" ? "部分概览数据加载失败" : "系统设置加载失败")}
              <Button
                type="button"
                variant="outline"
                size="sm"
                disabled={failed.some((query) => query.isFetching)}
                onClick={() => failed.forEach((query) => void query.refetch())}
              >
                {uiText("重试")}
              </Button>
            </div>
          )}
          {section === "overview" && !canOverview && <Empty text="暂无可查看的管理分区" />}
          {section === "overview" && canOverview && (
            <>
              {overviewQueries.some((query) => query.isPending) && (
                <p role="status" className="mb-4 text-sm text-muted-foreground">
                  {uiText("正在加载概览…")}
                </p>
              )}
              {overview.isSuccess && <OverviewMetrics overview={overview.data} />}
              <OverviewSection
                overview={overview.isSuccess ? overview.data : undefined}
                domains={canListDomains && domains.isSuccess ? domainItems : undefined}
                settings={settings.isSuccess ? currentSettings : undefined}
                visibleSections={visibleSections}
                onSectionChange={(next) => setParams(next === "overview" ? {} : { section: next })}
              />
            </>
          )}
          <React.Suspense
            fallback={
              <p role="status" className="text-sm text-muted-foreground">
                {uiText("加载中...")}
              </p>
            }
          >
            {section === "users" && canUsersView && (
              <UsersSection
                users={users.data?.items || []}
                loading={users.isPending}
                failed={users.isError}
                refreshing={users.isFetching}
                onRefresh={() => void users.refetch()}
              />
            )}
            {section === "domains" && <DomainsSection domains={domainItems} request={domains} />}
            {section === "mailboxes" && (
              <MailboxesSection mailboxes={mailboxItems} request={mailboxes} />
            )}
            {section === "aliases" && (
              <AliasesSection aliases={aliasItems} domains={domainItems} request={aliases} />
            )}
            {section === "permissionGroups" && (
              <PermissionGroupsSection
                groups={permissionGroups.data?.items || []}
                catalog={permissionGroups.data?.catalog || []}
                loading={permissionGroups.isPending}
                failed={permissionGroups.isError}
                refreshing={permissionGroups.isFetching}
                onRefresh={() => void permissionGroups.refetch()}
              />
            )}
            {section === "messages" && (
              <AdminMessagesSection
                key={user.id}
                userId={user.id}
                canRead={hasPermission(user, "admin.messages.read")}
                canDownload={hasPermission(user, "admin.messages.attachments")}
              />
            )}
            {section === "sendAudit" && <AdminSendAuditSection />}
            {section === "deliveryQueue" && (
              <AdminDeliveryQueueSection canUpdate={canSettingsUpdate} enabled={canSettingsView} />
            )}
            {section === "settings" && <SystemSettingsSection settings={currentSettings} />}
            {section === "domainCertificate" && <DomainCertificateSection />}
            {section === "backups" && user?.role === "admin" && <BackupDestinationsSection />}
          </React.Suspense>
        </main>
      </ScrollArea>
    </AdminLayout>
  )
}
function OverviewSection({
  overview,
  domains,
  settings,
  visibleSections,
  onSectionChange,
}: {
  overview?: AdminOverview
  domains?: Domain[]
  settings?: SystemSettings
  visibleSections: Section[]
  onSectionChange: (section: Section) => void
}) {
  useUiLanguage()

  const checklist = setupChecklist(overview, domains ?? [], settings).filter((item) => {
    if (!visibleSections.includes(item.section)) return false
    if (item.section === "domains") return !!domains
    if (item.section === "settings") return !!settings
    return !!overview
  })
  if (!domains && !settings && !checklist.length) return null
  return (
    <div className="grid items-start gap-6 xl:grid-cols-2">
      {(domains || settings) && (
        <Card>
          <CardHeader>
            <CardTitle>{uiText("系统状态")}</CardTitle>
          </CardHeader>
          <CardContent className="space-y-5">
            {domains && (
              <div className="space-y-2">
                <div className="text-xs font-medium text-muted-foreground">
                  {uiText("DNS 状态")}
                </div>
                {domains.map((domain) => (
                  <DomainBadgeRow key={domain.id} domain={domain} />
                ))}
                {domains.length === 0 && <Empty text={uiText("暂无域名")} />}
              </div>
            )}
            {settings && (
              <div className="space-y-3 border-t border-border/70 pt-4 text-sm text-muted-foreground">
                <div className="text-xs font-medium text-muted-foreground">
                  {uiText("运行提示")}
                </div>
                <InfoLine label={uiText("公网地址")} value={settings?.publicBaseUrl || "-"} />
                <InfoLine
                  label="SMTP"
                  value={settings?.smtpHost ? `${settings.smtpHost}:${settings.smtpPort}` : "-"}
                />
                <InfoLine
                  label={uiText("注册")}
                  value={
                    settings?.openRegistration
                      ? "已开放"
                      : settings?.inviteRegistrationEnabled
                        ? "仅邀请码"
                        : "已关闭"
                  }
                />
                <InfoLine
                  label={uiText("用户自助申请")}
                  value={settings?.userMailboxApplyEnabled ? "已启用" : "已关闭"}
                />
              </div>
            )}
          </CardContent>
        </Card>
      )}
      {checklist.length > 0 && (
        <Card>
          <CardHeader>
            <CardTitle>{uiText("首次配置")}</CardTitle>
          </CardHeader>
          <CardContent className="space-y-2">
            {checklist.map((item) => (
              <Button
                key={item.key}
                type="button"
                variant="ghost"
                className="h-auto w-full justify-start gap-3 bg-muted/40 px-3 py-2 text-left font-normal"
                onClick={() => onSectionChange(item.section)}
              >
                {item.done ? (
                  <CheckCircle2 className="h-4 w-4 shrink-0 text-success-strong dark:text-success" />
                ) : (
                  <Circle className="h-4 w-4 shrink-0 text-muted-foreground" />
                )}
                <span className="min-w-0 flex-1">
                  <span className="block font-medium">{uiText(item.title)}</span>
                  <span className="block truncate text-xs text-muted-foreground">
                    {uiText(item.detail)}
                  </span>
                </span>
                <ArrowRight className="h-4 w-4 shrink-0 text-muted-foreground" />
              </Button>
            ))}
          </CardContent>
        </Card>
      )}
    </div>
  )
}

function OverviewMetrics({ overview }: { overview: AdminOverview }) {
  useUiLanguage()

  const {
    users = 0,
    domains = 0,
    mailboxes = 0,
    storageBytes = 0,
    activeUsers = 0,
    activeMailboxes = 0,
    aliases = 0,
    unreadMessages = 0,
  } = overview
  const metrics = [
    { label: "用户", value: users },
    { label: "域名", value: domains },
    { label: "邮箱账号", value: mailboxes },
    { label: "存储", value: formatBytes(storageBytes) },
    { label: "活跃用户", value: activeUsers },
    { label: "活跃邮箱", value: activeMailboxes },
    { label: "别名转发", value: aliases },
    { label: "未读邮件", value: unreadMessages },
  ]
  return (
    <Card className="mb-6 overflow-hidden" data-overview-kpi>
      <div className="grid grid-cols-2 sm:grid-cols-4">
        {metrics.map((metric, index) => (
          <div
            key={metric.label}
            data-overview-metric
            className={cn(
              "border-border/70 px-4 py-3",
              index % 2 === 1 && "border-l",
              index % 4 !== 0 && "sm:border-l",
              index >= 2 && "border-t",
              index < 4 && "sm:border-t-0"
            )}
          >
            <div className="text-xs leading-4 text-muted-foreground">{uiText(metric.label)}</div>
            <div className="mt-1 truncate text-lg font-semibold tracking-tight tabular-nums sm:text-xl xl:text-2xl">
              {typeof metric.value === "string" ? metric.value : uiText("{0}", [metric.value])}
            </div>
          </div>
        ))}
      </div>
    </Card>
  )
}

function setupChecklist(
  overview: AdminOverview | undefined,
  domains: Domain[],
  settings?: SystemSettings
) {
  const hasDomain = domains.length > 0
  const dnsReady = domains.some((domain) => domain.dnsStatus === "ok")
  const hasMailbox = (overview?.activeMailboxes || 0) > 0
  const hasMail = (overview?.messages || 0) > 0
  return [
    {
      key: "domain",
      title: uiText("添加邮件域名"),
      detail: hasDomain
        ? uiText("{0} 个域名已添加", [domains.length])
        : "先添加 example.com 这样的邮件域名",
      done: hasDomain,
      section: "domains" as Section,
    },
    {
      key: "dns",
      title: uiText("完成 DNS 检测"),
      detail: dnsReady ? "至少一个域名 DNS 正常" : "配置 MX、SPF、DKIM、DMARC 后执行检测",
      done: dnsReady,
      section: "domains" as Section,
    },
    {
      key: "mailbox",
      title: uiText("添加邮箱"),
      detail: hasMailbox
        ? uiText("{0} 个活跃邮箱", [overview?.activeMailboxes || 0])
        : "给超级管理员或普通用户创建第一个邮箱",
      done: hasMailbox,
      section: "mailboxes" as Section,
    },
    {
      key: "smtp",
      title: uiText("确认发信链路"),
      detail: settings?.smtpHost
        ? uiText("内置 Postfix：{0}:{1}", [settings.smtpHost, settings.smtpPort])
        : "默认使用内置 Postfix",
      done: true,
      section: "settings" as Section,
    },
    {
      key: "mail",
      title: uiText("完成收发测试"),
      detail: hasMail
        ? uiText("{0} 封邮件已入库", [overview?.messages || 0])
        : "发送或接收一封测试邮件",
      done: hasMail,
      section: "messages" as Section,
    },
  ]
}

function DomainBadgeRow({ domain }: { domain: Domain }) {
  useUiLanguage()

  return (
    <div className="flex items-center justify-between gap-2 rounded-lg bg-muted/30 p-3">
      <span className="min-w-0 flex-1 break-all font-medium">{domain.name}</span>
      <StatusBadge tone={dnsTone(domain.dnsStatus)} className="shrink-0">
        {dnsStatusLabel(domain.dnsStatus)}
      </StatusBadge>
    </div>
  )
}
