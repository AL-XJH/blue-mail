import { adminApi } from "@/lib/admin-api"
import { StartupReady } from "@/components/route-startup"
import { AdminLayout } from "@/components/admin-layout"
import { uiText, useLanguage as useUiLanguage } from "@/lib/language"
import * as React from "react"
import { useSearchParams } from "react-router-dom"
import { useSectionQuery } from "@/hooks/use-section-query"
import { Button } from "@/components/ui/button"
import { ScrollArea } from "@/components/ui/scroll-area"
import {
  adminSectionKeys as sectionKeys,
  adminSectionLabels as sectionLabels,
  adminSectionPermissions as sectionPermissions,
  type AdminSection as Section,
} from "@/components/admin-config"
import { useMe } from "@/hooks/use-me"
import { hasAnyPermission, hasPermission } from "@/lib/permissions"
import { ApiError } from "@/lib/ui-errors"
import { Empty, ListSkeleton } from "@/components/admin-fields"

// 列表查询仍在路由层启动，与当前分区的代码并行加载。
const OverviewSection = React.lazy(() => import("@/components/admin-overview"))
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
    queryFn: ({ signal }) => adminApi.adminOverview(signal),
    enabled: !!user && canOverview && section === "overview",
  })
  const users = useSectionQuery({
    queryKey: ["admin", "users"],
    queryFn: ({ signal }) => adminApi.users(signal),
    enabled: !!user && section === "users" && canUsersView,
  })
  const permissionGroups = useSectionQuery({
    queryKey: ["admin", "permission-groups"],
    queryFn: ({ signal }) => adminApi.permissionGroups(signal),
    enabled: !!user && section === "permissionGroups" && canPermissionGroupsView,
  })
  const domains = useSectionQuery({
    queryKey: ["admin", "domains"],
    queryFn: ({ signal }) => adminApi.domains(signal),
    enabled: !!user && needsDomains && canListDomains,
  })
  const mailboxes = useSectionQuery({
    queryKey: ["admin", "mailboxes"],
    queryFn: ({ signal }) => adminApi.mailboxes(signal),
    enabled: !!user && section === "mailboxes" && canMailboxesView,
  })
  const aliases = useSectionQuery({
    queryKey: ["admin", "aliases"],
    queryFn: ({ signal }) => adminApi.aliases(signal),
    enabled: !!user && canAliasesView && section === "aliases",
  })
  const settings = useSectionQuery({
    queryKey: ["admin", "settings"],
    queryFn: ({ signal }) => adminApi.systemSettings(signal),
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
          <React.Suspense fallback={<ListSkeleton />}>
            {section === "overview" && canOverview && (
              <OverviewSection
                pending={overview.isPending}
                loading={overviewQueries.some((query) => query.isPending)}
                overview={overview.isSuccess ? overview.data : undefined}
                domains={canListDomains && domains.isSuccess ? domainItems : undefined}
                settings={settings.isSuccess ? currentSettings : undefined}
                visibleSections={visibleSections}
                onSectionChange={(next) => setParams(next === "overview" ? {} : { section: next })}
              />
            )}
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
