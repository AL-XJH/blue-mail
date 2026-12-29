import { StartupReady } from "@/components/route-startup"
import { AdminLayout } from "@/components/admin-layout"
import { dnsStatusLabel } from "@/lib/diagnostic-messages"
import { uiText, useLanguage as useUiLanguage } from "@/lib/language"
import * as React from "react"
import { useSearchParams } from "react-router-dom"
import { useSectionQuery } from "@/hooks/use-section-query"
import {
  ArrowRight,
  CircleCheck,
  Circle,
  ListChecks,
  Activity,
  LoaderCircle,
  Users,
  Globe2,
  Mailbox,
  HardDrive,
  UserCheck,
  MailCheck,
  Copy,
  Mail,
} from "lucide-react"
import { api, AdminOverview, Domain, SystemSettings } from "@/lib/api"
import { cn, formatBytes } from "@/lib/utils"
import { Button } from "@/components/ui/button"
import { Card, CardContent, CardHeader, CardTitle } from "@/components/ui/card"
import { Skeleton } from "@/components/ui/skeleton"
import { ScrollArea } from "@/components/ui/scroll-area"
import {
  dnsTone,
  paginateSlice,
  adminSectionKeys as sectionKeys,
  adminSectionLabels as sectionLabels,
  adminSectionPermissions as sectionPermissions,
  type AdminSection as Section,
} from "@/components/admin-config"
import { StatusBadge } from "@/components/status-badge"
import { useMe } from "@/hooks/use-me"
import { hasAnyPermission, hasPermission } from "@/lib/permissions"
import { ApiError } from "@/lib/ui-errors"
import { Empty, InfoLine, ListSkeleton, PaginationBar } from "@/components/admin-fields"

// 列表查询仍在路由层启动，与当前分区的代码并行加载。
const UsersSection = React.lazy(() => import("@/components/admin-users"))
const DomainsSection = React.lazy(() =>
  import("@/components/admin-domains").then((module) => ({ default: module.DomainsSection }))
)
const MailboxesSection = React.lazy(() =>
  import("@/components/admin-mailboxes").then((module) => ({ default: module.MailboxesSection }))
)
const AliasesSection = React.lazy(() =>
  import("@/components/admin-aliases").then((module) => ({ default: module.AliasesSection }))
)
const PermissionGroupsSection = React.lazy(() => import("@/components/admin-permission-groups"))
const AdminMessagesSection = React.lazy(() =>
  import("@/components/admin-messages").then((module) => ({
    default: module.AdminMessagesSection,
  }))
)
const AdminSendAuditSection = React.lazy(() =>
  import("@/components/admin-send-audit").then((module) => ({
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
  const overview = useSectionQuery({
    queryKey: ["admin", "overview"],
    queryFn: ({ signal }) => api.adminOverview(signal),
    enabled: !!user && canOverview && section === "overview",
  })
  const users = useSectionQuery({
    queryKey: ["admin", "users"],
    queryFn: ({ signal }) => api.users(signal),
    enabled: !!user && section === "users" && canUsersView,
  })
  const permissionGroups = useSectionQuery({
    queryKey: ["admin", "permission-groups"],
    queryFn: ({ signal }) => api.permissionGroups(signal),
    enabled: !!user && section === "permissionGroups" && canPermissionGroupsView,
  })
  const domains = useSectionQuery({
    queryKey: ["admin", "domains"],
    queryFn: ({ signal }) => api.domains(signal),
    enabled: !!user && needsDomains && canListDomains,
  })
  const mailboxes = useSectionQuery({
    queryKey: ["admin", "mailboxes"],
    queryFn: ({ signal }) => api.mailboxes(signal),
    enabled: !!user && section === "mailboxes" && canMailboxesView,
  })
  const aliases = useSectionQuery({
    queryKey: ["admin", "aliases"],
    queryFn: ({ signal }) => api.aliases(signal),
    enabled: !!user && canAliasesView && section === "aliases",
  })
  const settings = useSectionQuery({
    queryKey: ["admin", "settings"],
    queryFn: ({ signal }) => api.systemSettings(signal),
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
      <header className="hidden h-16 shrink-0 items-center border-b border-border/70 bg-card md:flex">
        <div className="mx-auto flex w-full max-w-6xl items-center px-6">
          <h1 className="text-xl font-semibold tracking-tight">{uiText(sectionLabels[section])}</h1>
        </div>
      </header>
      <ScrollArea className="min-h-0 flex-1">
        <main className="mx-auto w-full max-w-6xl p-4 sm:p-6">
          {failed.length > 0 && (
            <div
              role="alert"
              className="mb-4 flex flex-wrap items-center justify-between gap-3 rounded-lg border border-destructive/25 bg-destructive/5 px-4 py-3 text-sm text-destructive dark:text-rose-300"
            >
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
                <div role="status" aria-busy="true">
                  {overview.isPending ? (
                    <>
                      <span className="sr-only">{uiText("正在加载概览…")}</span>
                      <OverviewMetrics />
                    </>
                  ) : (
                    <p className="mb-4 flex items-center gap-2 text-sm text-muted-foreground">
                      <LoaderCircle
                        aria-hidden="true"
                        className="size-4 motion-safe:animate-spin"
                      />
                      {uiText("正在加载概览…")}
                    </p>
                  )}
                </div>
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
          <React.Suspense fallback={<ListSkeleton />}>
            {/* Sections with their own queries release the startup screen themselves. */}
            {!["messages", "sendAudit", "deliveryQueue", "domainCertificate", "backups"].includes(
              section
            ) && (
              <StartupReady
                waiting={
                  (section === "overview" && overviewQueries.some((query) => query.isLoading)) ||
                  (section === "users" && users.isLoading) ||
                  (section === "domains" && domains.isLoading) ||
                  (section === "mailboxes" && mailboxes.isLoading) ||
                  (section === "aliases" && aliases.isLoading) ||
                  (section === "permissionGroups" && permissionGroups.isLoading) ||
                  (section === "settings" && settings.isLoading)
                }
              />
            )}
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
            {section === "sendAudit" && <AdminSendAuditSection canViewQueue={canSettingsView} />}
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
    <div className="grid grid-cols-[repeat(auto-fit,minmax(min(100%,24rem),1fr))] items-start gap-4 sm:gap-5">
      {(domains || settings) && (
        <Card className="min-w-0">
          <CardHeader className="border-b border-border/70 px-4 py-3 sm:px-5">
            <CardTitle className="flex items-center gap-2.5 leading-6">
              <Activity aria-hidden="true" className="size-5 text-brand-strong" />
              {uiText("系统状态")}
            </CardTitle>
          </CardHeader>
          <CardContent className="space-y-4 p-4 sm:p-5">
            {domains && <OverviewDomains domains={domains} />}
            {settings && (
              <div className="space-y-2 border-border/70 text-sm text-muted-foreground [&:not(:first-child)]:border-t [&:not(:first-child)]:pt-4">
                <div className="text-xs font-semibold tracking-wide text-muted-foreground">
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
        <Card className="min-w-0">
          <CardHeader className="border-b border-border/70 px-4 py-3 sm:px-5">
            <CardTitle className="flex items-center gap-2.5 leading-6">
              <ListChecks aria-hidden="true" className="size-5 text-brand-strong" />
              {uiText("首次配置")}
            </CardTitle>
          </CardHeader>
          <CardContent className="space-y-2 p-4 sm:p-5">
            {checklist.map((item) => (
              <Button
                key={item.key}
                type="button"
                variant="ghost"
                className="group h-auto w-full min-w-0 justify-start gap-3 whitespace-normal border-border/80 bg-card px-3 py-2.5 text-left font-normal hover:border-brand/30 hover:bg-brand-soft/50 focus-visible:border-brand/50 focus-visible:bg-brand-soft/50"
                onClick={() => onSectionChange(item.section)}
              >
                {item.done ? (
                  <CircleCheck className="h-4 w-4 shrink-0 text-success-strong" />
                ) : (
                  <Circle className="h-4 w-4 shrink-0 text-muted-foreground" />
                )}
                <span className="min-w-0 flex-1">
                  <span className="block font-medium">{uiText(item.title)}</span>
                  <span className="mt-0.5 block text-xs leading-5 text-muted-foreground [overflow-wrap:anywhere]">
                    {uiText(item.detail)}
                  </span>
                </span>
                <ArrowRight
                  aria-hidden="true"
                  className="text-muted-foreground transition-[color,transform] group-hover:text-brand-strong group-focus-visible:text-brand-strong motion-safe:group-hover:translate-x-0.5"
                />
              </Button>
            ))}
          </CardContent>
        </Card>
      )}
    </div>
  )
}

function OverviewMetrics({ overview }: { overview?: AdminOverview }) {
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
  } = overview ?? {}
  const metrics = [
    { label: "用户", value: users, icon: Users },
    { label: "域名", value: domains, icon: Globe2 },
    { label: "邮箱账号", value: mailboxes, icon: Mailbox },
    { label: "存储", value: formatBytes(storageBytes), icon: HardDrive },
    { label: "活跃用户", value: activeUsers, icon: UserCheck },
    { label: "活跃邮箱", value: activeMailboxes, icon: MailCheck },
    { label: "别名转发", value: aliases, icon: Copy },
    { label: "未读邮件", value: unreadMessages, icon: Mail },
  ]
  return (
    <Card
      className="@container mb-4 overflow-hidden sm:mb-5"
      aria-hidden={!overview}
      data-overview-kpi
    >
      <div className="grid grid-cols-2 @min-[36rem]:grid-cols-4">
        {metrics.map((metric, index) => (
          <div
            key={metric.label}
            data-overview-metric
            className={cn(
              "min-w-0 border-border/80 px-3 py-2.5 @min-[36rem]:p-4 @min-[50rem]:px-5",
              index < 4 && "bg-stats-soft/50",
              index % 2 === 1 && "border-l",
              index % 4 !== 0 && "@min-[36rem]:border-l",
              index >= 2 && "border-t",
              index < 4 && "@min-[36rem]:border-t-0"
            )}
          >
            <div className="flex items-center justify-between gap-2 text-xs font-medium leading-5 text-muted-foreground @min-[50rem]:text-sm">
              {uiText(metric.label)}
              <metric.icon aria-hidden="true" className="size-4 shrink-0 text-stats-strong" />
            </div>
            {overview ? (
              <div className="mt-1 text-xl font-semibold tracking-tight tabular-nums wrap-anywhere @min-[50rem]:text-2xl">
                {typeof metric.value === "string" ? metric.value : uiText("{0}", [metric.value])}
              </div>
            ) : (
              <div className="mt-1 flex h-7 items-center @min-[50rem]:h-8">
                <Skeleton className="h-5 w-1/2 bg-border" />
              </div>
            )}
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

// 只分页展示 DNS。首次配置仍核对完整目录，其他概览请求完成时无需重绘整页域名。
const OverviewDomains = React.memo(function OverviewDomains({ domains }: { domains: Domain[] }) {
  useUiLanguage()
  const [page, setPage] = React.useState(1)
  const slice = paginateSlice(domains, page)
  React.useEffect(() => setPage(slice.page), [slice.page])
  return (
    <div className="space-y-2">
      <div className="text-xs font-semibold tracking-wide text-muted-foreground">
        {uiText("DNS 状态")}
      </div>
      {slice.rows.length > 0 && (
        <div className="divide-y divide-border/70 rounded-lg border border-border/80">
          {slice.rows.map((domain) => (
            <DomainBadgeRow key={domain.id} domain={domain} />
          ))}
        </div>
      )}
      {domains.length === 0 && <Empty text={uiText("暂无域名")} />}
      <PaginationBar
        page={slice.page}
        totalPages={slice.totalPages}
        totalItems={domains.length}
        onPageChange={setPage}
      />
    </div>
  )
})

function DomainBadgeRow({ domain }: { domain: Domain }) {
  return (
    <div className="flex flex-wrap items-center justify-between gap-x-2 gap-y-1.5 px-3 py-2.5 text-sm">
      <span className="min-w-0 max-w-full wrap-anywhere font-medium">{domain.name}</span>
      <StatusBadge tone={dnsTone(domain.dnsStatus)} className="shrink-0">
        {dnsStatusLabel(domain.dnsStatus)}
      </StatusBadge>
    </div>
  )
}
