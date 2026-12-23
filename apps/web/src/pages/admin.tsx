import { DomainCollectionDialog } from "@/components/domain-collection-dialog"
import { BackupDestinationsSection } from "@/components/backup-destinations-section"
import { DomainCertificateSection } from "@/components/domain-certificate-section"
import { localizePermissionInfo, permissionMessages } from "@/lib/permission-translations"
import { dnsCheckMessage, dnsStatusLabel } from "@/lib/diagnostic-messages"
import { uiMessage, type UiText, uiText, useLanguage as useUiLanguage } from "@/lib/language"
import { deliveryErrorMessage, errorMessage } from "@/lib/ui-errors"
import { safeExternalRedirectUrl } from "@/lib/safe-redirect"
import { formHasUnsavedChanges } from "@/lib/form-dirty"
import { copyToClipboard } from "@/lib/clipboard"
import { inlineImageSources } from "@/lib/mail-format"
import { useDebouncedValue } from "@/lib/use-debounced-value"
import { DEFAULT_SITE_TITLE } from "@/lib/constants"

import * as React from "react"
import { useSearchParams } from "react-router-dom"
import { useInfiniteQuery, useMutation, useQuery, useQueryClient } from "@tanstack/react-query"
import {
  ArrowRight,
  BookOpen,
  CheckCircle2,
  Circle,
  Bug,
  Copy,
  Download,
  ExternalLink,
  GitBranch,
  MoreHorizontal,
  Plus,
  RefreshCcw,
  Scale,
  Search,
  ShieldCheck,
  Star,
  Trash2,
  Upload,
  Users,
} from "lucide-react"
import {
  api,
  AdminDeliveryQueueItem,
  AdminOverview,
  AdminUser,
  Alias,
  DNSRecord,
  Domain,
  Mailbox as MailboxType,
  MailMessage,
  MailTemplate,
  MaildirSyncHealth,
  PermissionGroup,
  PermissionInfo,
  PermissionLimits,
  RegistrationInvite,
  SmtpTestOverrides,
  TranslateTestOverrides,
  SystemSettings,
} from "@/lib/api"
import { cn, decodeMimeHeader, formatBytes, formatDate, formatDateTime } from "@/lib/utils"
import { useMinSpin } from "@/lib/use-min-spin"
import { Button } from "@/components/ui/button"
import { Skeleton } from "@/components/ui/skeleton"
import { Input } from "@/components/ui/input"
import { Label } from "@/components/ui/label"
import { Badge } from "@/components/ui/badge"
import { Card, CardContent, CardHeader, CardTitle } from "@/components/ui/card"
import { Checkbox } from "@/components/ui/checkbox"
import {
  Dialog,
  DialogContent,
  DialogFooter,
  DialogHeader,
  DialogTitle,
  DialogTrigger,
} from "@/components/ui/dialog"
import {
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuItem,
  DropdownMenuSeparator,
  DropdownMenuTrigger,
} from "@/components/ui/dropdown-menu"
import { ScrollArea } from "@/components/ui/scroll-area"
import { Separator } from "@/components/ui/separator"
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from "@/components/ui/select"
import { Switch } from "@/components/ui/switch"
import {
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from "@/components/ui/table"
import { Textarea } from "@/components/ui/textarea"
import { ConfirmDialog } from "@/components/confirm-dialog"
import {
  adminSectionKeys as sectionKeys,
  adminSectionLabels as sectionLabels,
  adminSectionPermissions as sectionPermissions,
  defaultPermissionLimits,
  groupPermissionCatalog,
  permissionLimitText as limitText,
  type AdminSection as Section,
} from "@/components/admin-config"
import { MailHtmlFrame } from "@/components/mail-html-frame"
import { StatusBadge, type StatusTone } from "@/components/status-badge"
import { useMe } from "@/hooks/use-me"
import { useToast } from "@/hooks/use-toast"
import { hasAnyPermission, hasPermission } from "@/lib/permissions"
import type { PermissionKey } from "@/lib/api-types"

type PendingConfirm = {
  title: UiText
  description?: UiText
  confirmText: string
  requirePassword?: boolean
  action?: "update" | "remove"
  onConfirm: (password?: string) => void
}
const projectRepositoryUrl = "https://github.com/AL-XJH/blue-mail"
const projectTag = import.meta.env.VITE_APP_VERSION || ""
const projectReleaseUrl = import.meta.env.VITE_RELEASE_URL || `${projectRepositoryUrl}/releases`
const projectRepositorySlug = new URL(projectRepositoryUrl).pathname.replace(/^\/+/, "")
const destructiveOutlineClass =
  "border-destructive/30 text-destructive hover:bg-destructive/10 hover:text-destructive"
const clientPageSize = 50

// 后台标签页切到后台（document.hidden）时暂停定时轮询；切回前台立即恢复并补拉一次，
// 避免后台挂着系统设置/队列时仍然每 2s / 15s 打 API。
function usePageVisible(onVisible?: () => void) {
  const onVisibleRef = React.useRef(onVisible)
  onVisibleRef.current = onVisible
  const [isVisible, setIsVisible] = React.useState(
    () => typeof document === "undefined" || document.visibilityState !== "hidden"
  )
  React.useEffect(() => {
    const onVisibilityChange = () => {
      const visible = document.visibilityState !== "hidden" && !document.hidden
      setIsVisible(visible)
      if (visible) onVisibleRef.current?.()
    }
    document.addEventListener("visibilitychange", onVisibilityChange)
    return () => document.removeEventListener("visibilitychange", onVisibilityChange)
  }, [])
  return isVisible
}

function paginateSlice<T>(items: T[], page: number) {
  const totalPages = Math.max(1, Math.ceil(items.length / clientPageSize))
  const safePage = Math.min(Math.max(1, page), totalPages)
  return {
    page: safePage,
    totalPages,
    rows: items.slice((safePage - 1) * clientPageSize, safePage * clientPageSize),
  }
}

function PaginationBar({
  page,
  totalPages,
  totalItems,
  onPageChange,
}: {
  page: number
  totalPages: number
  totalItems: number
  onPageChange: (page: number) => void
}) {
  useUiLanguage()
  if (totalItems <= clientPageSize) return null
  return (
    <div className="flex flex-wrap items-center justify-between gap-3 pt-1 text-xs text-muted-foreground">
      <span className="tabular-nums">
        {uiText("共 {0} 条，第 {1}/{2} 页", [totalItems, page, totalPages])}
      </span>
      <div className="flex items-center gap-2">
        <Button
          type="button"
          variant="outline"
          size="sm"
          disabled={page <= 1}
          onClick={() => onPageChange(page - 1)}
        >
          {uiText("上一页")}
        </Button>
        <Button
          type="button"
          variant="outline"
          size="sm"
          disabled={page >= totalPages}
          onClick={() => onPageChange(page + 1)}
        >
          {uiText("下一页")}
        </Button>
      </div>
    </div>
  )
}

// 队列操作直接跟后端的取消/重试守卫保持一致，桌面端与移动端共用同一条件，
// 避免视图自己推导 status 后渲染出必然被服务端拒绝的按钮。
const cancellable = (item: AdminDeliveryQueueItem) => item.cancelable === true
const retryable = (item: AdminDeliveryQueueItem) => item.retryable === true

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
  const canMessagesView = hasPermission(user, "admin.messages.view")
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
  // 邮箱列表本身不展示域名列，域名只在新弹窗用到（弹窗内按需拉取）；
  // overview/domains/aliases/settings 页面内直接消费 domains，保持预取。
  const needsDomains =
    section === "overview" ||
    section === "domains" ||
    section === "aliases" ||
    section === "settings"
  const overview = useQuery({
    queryKey: ["admin", "overview"],
    queryFn: api.adminOverview,
    enabled: !!user && canOverview && section === "overview",
  })
  const users = useQuery({
    queryKey: ["admin", "users"],
    queryFn: api.users,
    enabled:
      !!user &&
      ((section === "users" && canUsersView) || (section === "mailboxes" && canMailboxesView)),
  })
  const permissionGroups = useQuery({
    queryKey: ["admin", "permission-groups"],
    queryFn: api.permissionGroups,
    enabled:
      !!user &&
      ((section === "permissionGroups" && canPermissionGroupsView) ||
        (section === "users" && canUsersView)),
  })
  const domains = useQuery({
    queryKey: ["admin", "domains"],
    queryFn: api.domains,
    enabled:
      !!user &&
      needsDomains &&
      (canDomainsView ||
        canDNSView ||
        canMailboxesView ||
        canAliasesView ||
        canSettingsView ||
        canTemplatesView),
  })
  const mailboxes = useQuery({
    queryKey: ["admin", "mailboxes"],
    queryFn: api.mailboxes,
    enabled:
      !!user &&
      ((section === "mailboxes" && canMailboxesView) ||
        (section === "messages" && canMessagesView) ||
        (section === "sendAudit" && canMessagesView)),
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

  const domainItems = domains.data?.items || []
  const mailboxItems = mailboxes.data?.items || []
  const aliasItems = aliases.data?.items || []
  const userItems = users.data?.items || []
  const assignablePermissionGroups = (permissionGroups.data?.items || []).filter(
    (group) => group.id !== "pg_super_admin" && group.id !== "pg_regular_user"
  )
  return (
    <div className="flex h-[calc(100svh-3rem)] flex-col md:h-svh">
      <header className="hidden h-20 shrink-0 items-center border-b border-border/70 md:flex">
        <div className="mx-auto flex w-full max-w-6xl items-center px-6">
          <h1 className="text-2xl font-semibold tracking-tight">
            {uiText(sectionLabels[section])}
          </h1>
        </div>
      </header>
      <ScrollArea className="min-h-0 flex-1">
        <main className="mx-auto w-full max-w-6xl p-4 sm:p-6">
          {section === "overview" && canOverview && <OverviewMetrics overview={overview.data} />}

          {section === "overview" && (
            <OverviewSection
              overview={overview.data}
              domains={domainItems}
              settings={settings.data}
              visibleSections={visibleSections}
              onSectionChange={(next) => setParams(next === "overview" ? {} : { section: next })}
            />
          )}
          {section === "users" && canUsersView && (
            <UsersSection
              users={userItems}
              permissionGroups={assignablePermissionGroups}
              loading={users.isPending}
              failed={users.isError}
              refreshing={users.isFetching}
              onRefresh={() => void users.refetch()}
            />
          )}
          {section === "permissionGroups" && (
            <PermissionGroupsSection
              groups={permissionGroups.data?.items || []}
              catalog={(permissionGroups.data?.catalog || []).map(localizePermissionInfo)}
              loading={permissionGroups.isPending}
            />
          )}
          {section === "domains" && (
            <DomainsSection domains={domainItems} loading={domains.isPending} />
          )}
          {section === "domainCertificate" && <DomainCertificateSection />}
          {section === "mailboxes" && (
            <MailboxesSection
              mailboxes={mailboxItems}
              users={userItems}
              domains={domainItems}
              loading={mailboxes.isPending}
            />
          )}
          {section === "aliases" && (
            <AliasesSection
              aliases={aliasItems}
              domains={domainItems}
              loading={aliases.isPending}
            />
          )}
          {section === "messages" && <AdminMessagesSection mailboxes={mailboxItems} />}
          {section === "sendAudit" && <AdminSendAuditSection mailboxes={mailboxItems} />}
          {section === "deliveryQueue" && (
            <AdminDeliveryQueueSection canUpdate={canSettingsUpdate} enabled={canSettingsView} />
          )}
          {section === "settings" && (
            <SystemSettingsSection settings={settings.data} domains={domainItems} />
          )}
          {section === "backups" && user?.role === "admin" && <BackupDestinationsSection />}
        </main>
      </ScrollArea>
    </div>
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
  domains: Domain[]
  settings?: SystemSettings
  visibleSections: Section[]
  onSectionChange: (section: Section) => void
}) {
  useUiLanguage()

  const checklist = setupChecklist(overview, domains, settings).filter((item) =>
    visibleSections.includes(item.section)
  )
  return (
    <div className="grid items-start gap-6 xl:grid-cols-2">
      <Card>
        <CardHeader>
          <CardTitle>{uiText("系统状态")}</CardTitle>
        </CardHeader>
        <CardContent className="space-y-5">
          <div className="space-y-2">
            <div className="text-xs font-medium text-muted-foreground">{uiText("DNS 状态")}</div>
            {domains.map((domain) => (
              <DomainBadgeRow key={domain.id} domain={domain} />
            ))}
            {!loading && domains.length === 0 && <Empty text={uiText("暂无域名")} />}
          </div>
          <div className="space-y-3 border-t border-border/70 pt-4 text-sm text-muted-foreground">
            <div className="text-xs font-medium text-muted-foreground">{uiText("运行提示")}</div>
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
        </CardContent>
      </Card>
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
    </div>
  )
}

function OverviewMetrics({ overview }: { overview?: AdminOverview }) {
  useUiLanguage()

  const values: Partial<AdminOverview> = overview ?? {}
  const {
    users = 0,
    domains = 0,
    mailboxes = 0,
    storageBytes = 0,
    activeUsers = 0,
    activeMailboxes = 0,
    aliases = 0,
    unreadMessages = 0,
  } = values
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

function InfoLine({ label, value }: { label: string; value: React.ReactNode }) {
  useUiLanguage()

  return (
    <div className="flex items-center justify-between gap-3 rounded-lg bg-muted/30 px-3 py-2">
      <span className="text-muted-foreground">{uiText(label)}</span>
      <span
        className="min-w-0 truncate font-medium tabular-nums text-foreground"
        title={typeof value === "string" ? uiText(value) : undefined}
      >
        {typeof value === "string" ? uiText(value) : value}
      </span>
    </div>
  )
}

function UsersSection({
  users,
  permissionGroups,
  loading,
  failed,
  refreshing,
  onRefresh,
}: {
  users: AdminUser[]
  permissionGroups: PermissionGroup[]
  loading: boolean
  failed: boolean
  refreshing: boolean
  onRefresh: () => void
}) {
  useUiLanguage()
  const refreshSpin = useMinSpin(refreshing)

  const me = useMe()
  const user = me.data?.user
  const qc = useQueryClient()
  const { toast } = useToast()
  const [query, setQuery] = React.useState("")
  const debouncedQuery = useDebouncedValue(query, 300)
  const [userPage, setUserPage] = React.useState(1)
  const [roleFilter, setRoleFilter] = React.useState("all")
  const [statusFilter, setStatusFilter] = React.useState("all")
  const [securityFilter, setSecurityFilter] = React.useState("all")
  const [detailUserId, setDetailUserId] = React.useState<string | null>(null)
  const detailTrigger = React.useRef<HTMLButtonElement | null>(null)
  const detailUser = users.find((item) => item.id === detailUserId)
  const [pendingConfirm, setPendingConfirm] = React.useState<PendingConfirm | null>(null)
  const canCreate = hasPermission(user, "admin.users.create")
  const canDelete = hasPermission(user, "admin.users.delete")
  const filteredUsers = users.filter((item) => {
    const keyword = debouncedQuery.trim().toLowerCase()
    const matchesKeyword =
      !keyword ||
      [item.id, item.email, item.displayName, ...(item.mailboxes || [])].some((value) =>
        value.toLowerCase().includes(keyword)
      )
    const matchesRole = roleFilter === "all" || item.role === roleFilter
    const matchesStatus =
      statusFilter === "all" || (statusFilter === "active" ? !item.disabled : item.disabled)
    const matchesSecurity =
      securityFilter === "all" ||
      (securityFilter === "enabled" ? item.twoFactorEnabled : !item.twoFactorEnabled)
    return matchesKeyword && matchesRole && matchesStatus && matchesSecurity
  })
  React.useEffect(() => {
    setUserPage(1)
  }, [debouncedQuery, roleFilter, statusFilter, securityFilter])
  const userSlice = paginateSlice(filteredUsers, userPage)
  const remove = useMutation({
    mutationFn: (input: { id: string; password?: string }) =>
      api.deleteUser(input.id, input.password),
    onSuccess: () => {
      setPendingConfirm(null)
      invalidateAdmin(qc)
      toast({ title: uiText("用户已删除") })
    },
    onError: (e) => toast({ title: uiText("删除失败"), description: errorMessage(e) }),
  })
  return (
    <div className="space-y-4" data-blue-mail-i18n-ignore>
      {!loading && !failed && (
        <div className="grid auto-rows-fr grid-cols-2 gap-3 xl:grid-cols-4">
          <Stat icon={<Users />} label={uiText("用户总数")} value={uiText("{0}", [users.length])} />
          <Stat
            icon={<CheckCircle2 />}
            label={uiText("正常用户")}
            value={uiText("{0}", [users.filter((item) => !item.disabled).length])}
          />
          <Stat
            icon={<Circle />}
            label={uiText("已停用用户")}
            value={uiText("{0}", [users.filter((item) => item.disabled).length])}
          />
          <Stat
            icon={<ShieldCheck />}
            label={uiText("双因素已启用")}
            value={uiText("{0}", [users.filter((item) => item.twoFactorEnabled).length])}
          />
        </div>
      )}
      <Card>
        <CardHeader>
          <div className="flex flex-col gap-3 md:flex-row md:items-center md:justify-between">
            <CardTitle>{uiText("用户管理")}</CardTitle>
            <div className="flex flex-wrap gap-2">
              <Button variant="outline" size="sm" onClick={onRefresh} disabled={refreshing}>
                <RefreshCcw className={cn("h-4 w-4", refreshSpin && "animate-spin")} />
                {refreshing ? uiText("刷新中...") : uiText("刷新")}
              </Button>
              {canCreate && <CreateUserDialog permissionGroups={permissionGroups} />}
            </div>
          </div>
        </CardHeader>
        <CardContent className="space-y-4" aria-busy={refreshing}>
          {loading ? (
            <div role="status">
              <Empty text={uiText("正在加载用户...")} />
            </div>
          ) : failed ? (
            <div role="alert">
              <Empty text={uiText("无法加载用户列表，请刷新重试")} />
            </div>
          ) : (
            <>
              <div className="grid grid-cols-2 gap-2 xl:flex xl:items-center">
                <div className="col-span-2 flex min-w-0 items-center gap-2 xl:contents">
                  <div className="relative min-w-0 flex-1 xl:max-w-md">
                    <Search className="absolute left-3 top-2.5 h-4 w-4 text-muted-foreground" />
                    <Input
                      value={query}
                      onChange={(event) => setQuery(event.target.value)}
                      placeholder={uiText("搜索用户或邮箱")}
                      aria-label={uiText("搜索用户、邮箱、显示名称或 ID")}
                      className="pl-9"
                    />
                  </div>
                  <div
                    className="shrink-0 text-xs tabular-nums text-muted-foreground xl:order-last xl:ml-auto xl:text-sm"
                    role="status"
                  >
                    {uiText("显示 {0} / {1} 位用户", [filteredUsers.length, users.length])}
                  </div>
                </div>
                <Select value={roleFilter} onValueChange={setRoleFilter}>
                  <SelectTrigger className="w-full xl:w-36" aria-label={uiText("身份")}>
                    <SelectValue />
                  </SelectTrigger>
                  <SelectContent>
                    <SelectItem value="all">{uiText("全部角色")}</SelectItem>
                    <SelectItem value="admin">{uiText("超级管理员")}</SelectItem>
                    <SelectItem value="user">{uiText("普通用户")}</SelectItem>
                  </SelectContent>
                </Select>
                <Select value={statusFilter} onValueChange={setStatusFilter}>
                  <SelectTrigger className="w-full xl:w-36" aria-label={uiText("状态")}>
                    <SelectValue />
                  </SelectTrigger>
                  <SelectContent>
                    <SelectItem value="all">{uiText("全部状态")}</SelectItem>
                    <SelectItem value="active">{uiText("正常")}</SelectItem>
                    <SelectItem value="disabled">{uiText("停用")}</SelectItem>
                  </SelectContent>
                </Select>
                <Select value={securityFilter} onValueChange={setSecurityFilter}>
                  <SelectTrigger
                    className="col-span-2 w-full xl:w-48"
                    aria-label={uiText("双因素认证")}
                  >
                    <SelectValue />
                  </SelectTrigger>
                  <SelectContent>
                    <SelectItem value="all">{uiText("全部双因素认证状态")}</SelectItem>
                    <SelectItem value="enabled">{uiText("已启用")}</SelectItem>
                    <SelectItem value="disabled">{uiText("未启用")}</SelectItem>
                  </SelectContent>
                </Select>
              </div>
              <div className="space-y-3 md:hidden">
                {userSlice.rows.map((user) => (
                  <div key={user.id} className="rounded-lg bg-muted/40 p-4">
                    <div className="flex items-start justify-between gap-3">
                      <div className="min-w-0">
                        <Button
                          variant="link"
                          className="h-auto max-w-full justify-start p-0 text-left"
                          onClick={(event) => {
                            detailTrigger.current = event.currentTarget
                            setDetailUserId(user.id)
                          }}
                          aria-label={uiText("查看用户详情：{0}", [user.displayName || user.email])}
                        >
                          <span className="truncate">{user.displayName || user.email}</span>
                        </Button>
                        {user.displayName && (
                          <div className="truncate text-xs text-muted-foreground">{user.email}</div>
                        )}
                      </div>
                      <UserActions
                        user={user}
                        permissionGroups={permissionGroups}
                        onDelete={
                          canDelete
                            ? () =>
                                setPendingConfirm({
                                  title: uiText("删除用户？"),
                                  description: uiMessage("将删除 {0} 及其关联数据。", [user.email]),
                                  confirmText: "删除用户",
                                  requirePassword: true,
                                  onConfirm: (password) => remove.mutate({ id: user.id, password }),
                                })
                            : undefined
                        }
                      />
                    </div>
                    <div className="mt-3 flex flex-wrap gap-2">
                      <RoleBadge user={user} />
                      <StatusBadge tone={user.disabled ? "muted" : "success"}>
                        {user.disabled ? uiText("停用") : uiText("正常")}
                      </StatusBadge>
                      <UserSecurityBadge user={user} />
                    </div>
                    <div className="mt-3 flex flex-wrap items-center gap-2 text-xs text-muted-foreground">
                      <span className="shrink-0">{uiText("权限组")}</span>
                      <UserPermissionGroupsCell user={user} />
                    </div>
                    <div className="mt-3">
                      <UserMailboxCell user={user} />
                    </div>
                    <div className="mt-3 text-xs text-muted-foreground">
                      {uiText("创建时间：{0}", [formatDateTime(user.createdAt)])}
                    </div>
                  </div>
                ))}
              </div>
              <div className="hidden w-0 min-w-full md:block">
                <Table className="[&_td]:whitespace-nowrap [&_th]:whitespace-nowrap">
                  <TableHeader>
                    <TableRow>
                      <TableHead>{uiText("用户")}</TableHead>
                      <TableHead>{uiText("身份")}</TableHead>
                      <TableHead>{uiText("权限组")}</TableHead>
                      <TableHead>{uiText("邮箱")}</TableHead>
                      <TableHead>{uiText("状态")}</TableHead>
                      <TableHead>{uiText("双因素认证")}</TableHead>
                      <TableHead>{uiText("创建时间")}</TableHead>
                      <TableHead className="sticky right-0 z-10 w-40 bg-muted text-right">
                        {uiText("操作")}
                      </TableHead>
                    </TableRow>
                  </TableHeader>
                  <TableBody>
                    {userSlice.rows.map((user) => (
                      <TableRow key={user.id}>
                        <TableCell>
                          <div className="min-h-9">
                            <Button
                              variant="link"
                              className="h-auto max-w-64 justify-start p-0 text-left"
                              onClick={(event) => {
                                detailTrigger.current = event.currentTarget
                                setDetailUserId(user.id)
                              }}
                              aria-label={uiText("查看用户详情：{0}", [
                                user.displayName || user.email,
                              ])}
                            >
                              <span className="truncate">{user.displayName || user.email}</span>
                            </Button>
                            {user.displayName && (
                              <div className="truncate text-xs text-muted-foreground">
                                {user.email}
                              </div>
                            )}
                          </div>
                        </TableCell>
                        <TableCell>
                          <RoleBadge user={user} />
                        </TableCell>
                        <TableCell>
                          <UserPermissionGroupsCell user={user} />
                        </TableCell>
                        <TableCell>
                          <UserMailboxCell user={user} />
                        </TableCell>
                        <TableCell>
                          <StatusBadge tone={user.disabled ? "muted" : "success"}>
                            {user.disabled ? uiText("停用") : uiText("正常")}
                          </StatusBadge>
                        </TableCell>
                        <TableCell>
                          <UserSecurityBadge user={user} />
                        </TableCell>
                        <TableCell className="whitespace-nowrap text-muted-foreground">
                          {formatDateTime(user.createdAt)}
                        </TableCell>
                        <TableCell className="sticky right-0" data-sticky-column>
                          <UserActions
                            user={user}
                            permissionGroups={permissionGroups}
                            onDelete={
                              canDelete
                                ? () =>
                                    setPendingConfirm({
                                      title: uiText("删除用户？"),
                                      description: uiMessage("将删除 {0} 及其关联数据。", [
                                        user.email,
                                      ]),
                                      confirmText: "删除用户",
                                      requirePassword: true,
                                      onConfirm: (password) =>
                                        remove.mutate({ id: user.id, password }),
                                    })
                                : undefined
                            }
                          />
                        </TableCell>
                      </TableRow>
                    ))}
                  </TableBody>
                </Table>
              </div>
              {filteredUsers.length === 0 && (
                <Empty text={uiText(users.length === 0 ? "暂无用户" : "没有匹配的用户")} />
              )}
              <PaginationBar
                page={userSlice.page}
                totalPages={userSlice.totalPages}
                totalItems={filteredUsers.length}
                onPageChange={setUserPage}
              />
            </>
          )}
        </CardContent>
        <ConfirmDialog
          open={!!pendingConfirm}
          title={pendingConfirm?.title || ""}
          description={pendingConfirm?.description}
          confirmText={pendingConfirm?.confirmText || uiText("删除")}
          destructive
          pending={remove.isPending}
          onOpenChange={(open) => {
            if (!open) setPendingConfirm(null)
          }}
          onConfirm={(password) => pendingConfirm?.onConfirm(password)}
          requirePassword={pendingConfirm?.requirePassword ?? false}
        />
      </Card>
      {detailUser && !loading && !failed && (
        <UserDetailsDialog
          user={detailUser}
          onClose={() => setDetailUserId(null)}
          onRestoreFocus={() => detailTrigger.current?.focus()}
        />
      )}
    </div>
  )
}

function PermissionGroupsSection({
  groups,
  catalog,
  loading = false,
}: {
  groups: PermissionGroup[]
  catalog: PermissionInfo[]
  loading?: boolean
}) {
  useUiLanguage()

  const me = useMe()
  const user = me.data?.user
  const qc = useQueryClient()
  const { toast } = useToast()
  const [query, setQuery] = React.useState("")
  const debouncedQuery = useDebouncedValue(query, 300)
  const [groupPage, setGroupPage] = React.useState(1)
  const [editing, setEditing] = React.useState<PermissionGroup | null>(null)
  const [pendingConfirm, setPendingConfirm] = React.useState<PendingConfirm | null>(null)
  const canCreate = hasPermission(user, "admin.permission_groups.create")
  const canUpdate = hasPermission(user, "admin.permission_groups.update")
  const canDelete = hasPermission(user, "admin.permission_groups.delete")
  const remove = useMutation({
    mutationFn: api.deletePermissionGroup,
    onSuccess: () => {
      setPendingConfirm(null)
      invalidateAdmin(qc)
      toast({ title: uiText("权限组已删除") })
    },
    onError: (e) => toast({ title: uiText("删除失败"), description: errorMessage(e) }),
  })
  const filtered = groups.filter((group) => {
    const keyword = debouncedQuery.trim().toLowerCase()
    if (!keyword) return true
    return [group.name, group.description, ...group.permissions].some((value) =>
      value.toLowerCase().includes(keyword)
    )
  })
  React.useEffect(() => {
    setGroupPage(1)
  }, [debouncedQuery])
  const groupSlice = paginateSlice(filtered, groupPage)
  const isEditable = (group: PermissionGroup) => group.id !== "pg_super_admin"
  const isDeletable = (group: PermissionGroup) => !group.system && group.userCount === 0
  return (
    <Card>
      <CardHeader>
        <div className="flex flex-col gap-3 md:flex-row md:items-center md:justify-between">
          <div>
            <CardTitle>{uiText("权限组管理")}</CardTitle>
          </div>
          {canCreate && <PermissionGroupDialog catalog={catalog} />}
        </div>
      </CardHeader>
      <CardContent className="space-y-4">
        <div className="relative">
          <Search className="absolute left-3 top-2.5 h-4 w-4 text-muted-foreground" />
          <Input
            value={query}
            onChange={(event) => setQuery(event.target.value)}
            placeholder={uiText("搜索权限组、说明或权限键")}
            aria-label={uiText("搜索权限组、说明或权限键")}
            className="pl-9"
          />
        </div>
        <div className="grid gap-3 lg:grid-cols-2">
          {loading && <ListSkeleton />}
          {!loading &&
            groupSlice.rows.map((group) => (
              <div key={group.id} className="rounded-lg bg-muted/40 p-4">
                <div className="flex items-start justify-between gap-3">
                  <div className="min-w-0">
                    <div className="flex flex-wrap items-center gap-2">
                      <div className="font-medium">
                        {group.id === "pg_super_admin" || group.id === "pg_regular_user"
                          ? uiText(group.name)
                          : group.name}
                      </div>
                      {group.system && <Badge variant="outline">{uiText("系统组")}</Badge>}
                      {!group.system && <Badge variant="secondary">{uiText("自定义")}</Badge>}
                      <Badge variant="outline">{uiText("{0} 人", [group.userCount])}</Badge>
                    </div>
                    <div className="mt-1 line-clamp-2 text-sm text-muted-foreground">
                      {group.system
                        ? uiText(group.description)
                        : group.description || uiText("未填写说明")}
                    </div>
                  </div>
                  {(canUpdate || canDelete) && (
                    <DropdownMenu>
                      <DropdownMenuTrigger asChild>
                        <Button variant="ghost" size="icon" aria-label={uiText("更多操作")}>
                          <MoreHorizontal className="h-4 w-4" />
                        </Button>
                      </DropdownMenuTrigger>
                      <DropdownMenuContent align="end">
                        <DropdownMenuItem
                          disabled={!isEditable(group) || !canUpdate}
                          onSelect={() => setEditing(group)}
                        >
                          {uiText("编辑权限组")}
                        </DropdownMenuItem>
                        <DropdownMenuSeparator />
                        <DropdownMenuItem
                          className="text-destructive"
                          disabled={!isDeletable(group) || !canDelete}
                          onSelect={() =>
                            setPendingConfirm({
                              title: uiText("删除权限组？"),
                              description: uiMessage("{0} 删除后不能再分配给用户。", [group.name]),
                              confirmText: "删除权限组",
                              onConfirm: () => remove.mutate(group.id),
                            })
                          }
                        >
                          {uiText("删除权限组")}
                        </DropdownMenuItem>
                      </DropdownMenuContent>
                    </DropdownMenu>
                  )}
                </div>
                <PermissionBadges permissions={group.permissions} catalog={catalog} />
                <PermissionLimitBadges limits={group.limits} />
              </div>
            ))}
        </div>
        {!loading && filtered.length === 0 && <Empty text={uiText("暂无匹配的权限组")} />}
        <PaginationBar
          page={groupSlice.page}
          totalPages={groupSlice.totalPages}
          totalItems={filtered.length}
          onPageChange={setGroupPage}
        />
      </CardContent>
      {editing && (
        <PermissionGroupDialog
          group={editing}
          catalog={catalog}
          open={!!editing}
          onOpenChange={(open) => {
            if (!open) setEditing(null)
          }}
        />
      )}
      <ConfirmDialog
        open={!!pendingConfirm}
        title={pendingConfirm?.title || ""}
        description={pendingConfirm?.description}
        confirmText={pendingConfirm?.confirmText || uiText("删除")}
        destructive
        pending={remove.isPending}
        onOpenChange={(open) => {
          if (!open) setPendingConfirm(null)
        }}
        onConfirm={(password) => pendingConfirm?.onConfirm(password)}
        requirePassword={pendingConfirm?.requirePassword ?? false}
      />
    </Card>
  )
}

function PermissionGroupDialog({
  group,
  catalog,
  open,
  onOpenChange,
}: {
  group?: PermissionGroup
  catalog: PermissionInfo[]
  open?: boolean
  onOpenChange?: (open: boolean) => void
}) {
  useUiLanguage()

  const qc = useQueryClient()
  const { toast } = useToast()
  const [internalOpen, setInternalOpen] = React.useState(false)
  const dialogOpen = open ?? internalOpen
  const setDialogOpen = onOpenChange ?? setInternalOpen
  const defaultLimitsQuery = useQuery({
    queryKey: ["admin", "permission-limits", "defaults"],
    queryFn: api.defaultPermissionLimits,
    enabled: dialogOpen,
  })
  const defaultLimits = defaultLimitsQuery.data || defaultPermissionLimits
  const limitsDirty = React.useRef(false)
  const [permissions, setPermissions] = React.useState<PermissionKey[]>(group?.permissions || [])
  const [limits, setLimits] = React.useState<PermissionLimits>(
    group?.limits || defaultPermissionLimits
  )
  React.useEffect(() => {
    if (dialogOpen) {
      setPermissions(group?.permissions || [])
      setLimits(group?.limits || defaultLimits)
      limitsDirty.current = false
    }
    // 异步默认值只用于首次打开时初始化；依赖它会让查询返回时覆盖正在编辑的内容。
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [dialogOpen, group?.id])
  React.useEffect(() => {
    if (!dialogOpen || group || !defaultLimitsQuery.data || limitsDirty.current) return
    setLimits(defaultLimitsQuery.data)
  }, [defaultLimitsQuery.data, dialogOpen, group])
  const waitingForDefaultLimits = !group && defaultLimitsQuery.isPending
  const mutation = useMutation({
    mutationFn: (form: FormData) => {
      const payload = {
        name: String(form.get("name") || ""),
        description: String(form.get("description") || ""),
        permissions,
        limits,
      }
      return group
        ? api.updatePermissionGroup(group.id, payload)
        : api.createPermissionGroup(payload)
    },
    onSuccess: () => {
      invalidateAdmin(qc)
      setDialogOpen(false)
      toast({ title: uiText(group ? "权限组已更新" : "权限组已创建") })
    },
    onError: (e) =>
      toast({ title: uiText(group ? "更新失败" : "创建失败"), description: errorMessage(e) }),
  })
  const trigger = group ? null : (
    <DialogTrigger asChild>
      <Button size="sm">
        <Plus className="h-4 w-4" />
        {uiText("权限组")}
      </Button>
    </DialogTrigger>
  )
  return (
    <Dialog
      open={dialogOpen}
      onOpenChange={(nextOpen) => {
        if (!nextOpen && mutation.isPending) return
        setDialogOpen(nextOpen)
      }}
    >
      {trigger}
      <DialogContent className="max-h-[86vh] overflow-y-auto sm:max-w-3xl">
        <DialogHeader>
          <DialogTitle>{group ? uiText("编辑权限组") : uiText("创建权限组")}</DialogTitle>
        </DialogHeader>
        <form
          className="space-y-4"
          onSubmit={(event) => {
            event.preventDefault()
            if (waitingForDefaultLimits || mutation.isPending) return
            mutation.mutate(new FormData(event.currentTarget))
          }}
        >
          <div className="grid gap-4 md:grid-cols-2">
            <Field
              name="name"
              label={uiText("名称")}
              defaultValue={group?.name || ""}
              placeholder={uiText("例如：客服主管")}
            />
            <Field
              name="description"
              label={uiText("说明")}
              defaultValue={group?.description || ""}
              required={false}
            />
          </div>
          <PermissionLimitEditor
            value={limits}
            onChange={(value) => {
              limitsDirty.current = true
              setLimits(value)
            }}
          />
          <PermissionPicker catalog={catalog} value={permissions} onChange={setPermissions} />
          <DialogFooter>
            <Button disabled={mutation.isPending || waitingForDefaultLimits}>
              {mutation.isPending
                ? uiText("保存中...")
                : waitingForDefaultLimits
                  ? uiText("加载中...")
                  : uiText("保存")}
            </Button>
          </DialogFooter>
        </form>
      </DialogContent>
    </Dialog>
  )
}

function PermissionPicker({
  catalog,
  value,
  onChange,
}: {
  catalog: PermissionInfo[]
  value: PermissionKey[]
  onChange: (value: PermissionKey[]) => void
}) {
  useUiLanguage()

  const grouped = groupPermissionCatalog(catalog)
  function toggle(permission: PermissionKey, checked: boolean) {
    onChange(
      checked
        ? Array.from(new Set([...value, permission]))
        : value.filter((item) => item !== permission)
    )
  }
  function toggleCategory(items: PermissionInfo[], checked: boolean) {
    const keys = items.map((item) => item.key)
    onChange(
      checked
        ? Array.from(new Set([...value, ...keys]))
        : value.filter((item) => !keys.includes(item))
    )
  }
  return (
    <div className="space-y-3">
      <div className="flex items-center justify-between gap-3">
        <Label>{uiText("菜单与操作权限")}</Label>
        <Badge variant="outline">{uiText("{0} 项", [value.length])}</Badge>
      </div>
      <div className="space-y-3">
        {grouped.map(({ category, items }) => {
          const allChecked = items.every((item) => value.includes(item.key))
          return (
            <div
              key={items[0]?.key || category}
              className="rounded-lg border border-border/70 bg-muted/20"
            >
              <div className="flex items-center justify-between gap-3 border-b border-border/70 px-3 py-2">
                <label className="flex items-center gap-2 font-medium">
                  <Checkbox
                    checked={allChecked}
                    onCheckedChange={(next) => toggleCategory(items, next === true)}
                  />
                  {uiText(category)}
                </label>
                <span className="text-xs text-muted-foreground">
                  {uiText("{0}", [items.filter((item) => value.includes(item.key)).length])}/
                  {uiText("{0}", [items.length])}
                </span>
              </div>
              <div className="grid gap-2 p-3 md:grid-cols-2">
                {items.map((item) => (
                  <label
                    key={item.key}
                    className="flex min-h-16 items-start gap-3 rounded-lg border border-border/70 bg-muted/20 px-3 py-2 transition-colors hover:bg-muted/40"
                  >
                    <Checkbox
                      checked={value.includes(item.key)}
                      onCheckedChange={(next) => toggle(item.key, next === true)}
                    />
                    <span className="min-w-0">
                      <span className="block text-sm font-medium">{uiText(item.label)}</span>
                      <span className="line-clamp-2 text-xs text-muted-foreground">
                        {uiText(item.description)}
                      </span>
                    </span>
                  </label>
                ))}
              </div>
            </div>
          )
        })}
      </div>
    </div>
  )
}

function PermissionLimitEditor({
  value,
  onChange,
}: {
  value: PermissionLimits
  onChange: (value: PermissionLimits) => void
}) {
  useUiLanguage()
  const idPrefix = React.useId()

  function update(key: keyof PermissionLimits, raw: string) {
    // 输入框清空的中间态不能当成 0（0 = 不限），否则改一个数字会顺手把上限删掉。
    if (raw.trim() === "") return
    const next = Number(raw)
    onChange({
      ...value,
      [key]: Number.isFinite(next) && next >= 0 ? Math.floor(next) : value[key],
    })
  }
  return (
    <div className="space-y-3 rounded-lg border border-border/70 bg-muted/20 p-3">
      <div className="flex flex-col gap-1 sm:flex-row sm:items-center sm:justify-between">
        <Label>{uiText("账号配额")}</Label>
        <span className="text-xs text-muted-foreground">{uiText("填 0 表示不限制")}</span>
      </div>
      <div className="grid gap-3 md:grid-cols-3">
        <div className="space-y-2">
          <Label htmlFor={`${idPrefix}-maxAttachmentMb`}>{uiText("附件上限 MB")}</Label>
          <Input
            id={`${idPrefix}-maxAttachmentMb`}
            type="number"
            min={0}
            value={value.maxAttachmentMb}
            onChange={(event) => update("maxAttachmentMb", event.target.value)}
          />
        </div>
        <div className="space-y-2">
          <Label htmlFor={`${idPrefix}-smtpDailyLimit`}>{uiText("SMTP 每日收件人数")}</Label>
          <Input
            id={`${idPrefix}-smtpDailyLimit`}
            type="number"
            min={0}
            value={value.smtpDailyLimit}
            onChange={(event) => update("smtpDailyLimit", event.target.value)}
          />
        </div>
        <div className="space-y-2">
          <Label htmlFor={`${idPrefix}-smtpMinuteLimit`}>{uiText("SMTP 每分钟封数")}</Label>
          <Input
            id={`${idPrefix}-smtpMinuteLimit`}
            type="number"
            min={0}
            value={value.smtpMinuteLimit}
            onChange={(event) => update("smtpMinuteLimit", event.target.value)}
          />
        </div>
        <div className="space-y-2">
          <Label htmlFor={`${idPrefix}-imapMinuteLimit`}>{uiText("IMAP 每分钟命令数")}</Label>
          <Input
            id={`${idPrefix}-imapMinuteLimit`}
            type="number"
            min={0}
            value={value.imapMinuteLimit}
            onChange={(event) => update("imapMinuteLimit", event.target.value)}
          />
        </div>
        <div className="space-y-2">
          <Label htmlFor={`${idPrefix}-pop3MinuteLimit`}>{uiText("POP3 每分钟命令数")}</Label>
          <Input
            id={`${idPrefix}-pop3MinuteLimit`}
            type="number"
            min={0}
            value={value.pop3MinuteLimit}
            onChange={(event) => update("pop3MinuteLimit", event.target.value)}
          />
        </div>
        <div className="space-y-2">
          <div className="flex flex-col gap-1 sm:flex-row sm:items-center sm:justify-between">
            <Label htmlFor={`${idPrefix}-maxMailboxes`}>{uiText("邮箱数量上限")}</Label>
            <Badge variant="outline">{uiText("按当前拥有邮箱数计算")}</Badge>
          </div>
          <Input
            id={`${idPrefix}-maxMailboxes`}
            type="number"
            min={0}
            value={value.maxMailboxes}
            onChange={(event) => update("maxMailboxes", event.target.value)}
          />
          <Badge variant="outline">{uiText("删除邮箱会释放总额度")}</Badge>
        </div>
        <div className="space-y-2">
          <div className="flex flex-col gap-1 sm:flex-row sm:items-center sm:justify-between">
            <Label htmlFor={`${idPrefix}-maxMailboxesPerDay`}>{uiText("每日新建邮箱上限")}</Label>
            <span className="text-xs text-muted-foreground">{uiText("滚动 24 小时")}</span>
          </div>
          <Input
            id={`${idPrefix}-maxMailboxesPerDay`}
            type="number"
            min={0}
            value={value.maxMailboxesPerDay}
            onChange={(event) => update("maxMailboxesPerDay", event.target.value)}
          />
          <span className="block text-xs text-muted-foreground">
            {uiText("额度不累积，与数量上限同时生效")}
          </span>
        </div>
      </div>
    </div>
  )
}

function PermissionBadges({
  permissions,
  catalog,
}: {
  permissions: PermissionKey[]
  catalog: PermissionInfo[]
}) {
  useUiLanguage()

  const labelByKey = new Map(catalog.map((item) => [item.key, item.label]))
  if (permissions.length === 0)
    return <div className="mt-3 text-sm text-muted-foreground">{uiText("无后台权限")}</div>
  return (
    <div className="mt-3 flex flex-wrap gap-1.5">
      {permissions.slice(0, 10).map((permission) => (
        <Badge key={permission} variant="outline" className="font-normal">
          {uiText(labelByKey.get(permission) || permission)}
        </Badge>
      ))}
      {permissions.length > 10 && (
        <Badge variant="secondary">+{uiText("{0}", [permissions.length - 10])}</Badge>
      )}
    </div>
  )
}

function PermissionLimitBadges({ limits }: { limits?: PermissionLimits }) {
  useUiLanguage()

  const defaultLimitsQuery = useQuery({
    queryKey: ["admin", "permission-limits", "defaults"],
    queryFn: api.defaultPermissionLimits,
  })
  const value = limits || defaultLimitsQuery.data || defaultPermissionLimits
  return (
    <div className="mt-3 flex flex-wrap gap-1.5">
      <Badge variant="secondary" className="font-normal">
        {uiText("附件 {0}", [limitText(value.maxAttachmentMb, "MB")])}
      </Badge>
      <Badge variant="secondary" className="font-normal">
        {uiText("SMTP 每日 {0}", [limitText(value.smtpDailyLimit, uiText("人"))])}
      </Badge>
      <Badge variant="secondary" className="font-normal">
        {uiText("SMTP 每分钟 {0}", [limitText(value.smtpMinuteLimit, uiText("封"))])}
      </Badge>
      <Badge variant="secondary" className="font-normal">
        {uiText("IMAP 每分钟 {0}", [limitText(value.imapMinuteLimit, uiText("次"))])}
      </Badge>
      <Badge variant="secondary" className="font-normal">
        {uiText("POP3 每分钟 {0}", [limitText(value.pop3MinuteLimit, uiText("次"))])}
      </Badge>
      <Badge variant="secondary" className="font-normal">
        {uiText("邮箱数量 {0}", [limitText(value.maxMailboxes, uiText("个"))])}
      </Badge>
      <Badge variant="secondary" className="font-normal">
        {uiText("每日新建 {0}", [limitText(value.maxMailboxesPerDay, uiText("个"))])}
      </Badge>
    </div>
  )
}

function DomainsSection({ domains, loading = false }: { domains: Domain[]; loading?: boolean }) {
  useUiLanguage()

  const [domainPage, setDomainPage] = React.useState(1)
  const domainSlice = paginateSlice(domains, domainPage)
  const me = useMe()
  const user = me.data?.user
  const qc = useQueryClient()
  const { toast } = useToast()
  const [pendingConfirm, setPendingConfirm] = React.useState<PendingConfirm | null>(null)
  const canCreate = hasPermission(user, "admin.domains.create")
  const canUpdate = hasPermission(user, "admin.domains.update")
  const canDelete = hasPermission(user, "admin.domains.delete")
  const canViewDNS = hasPermission(user, "admin.dns.view")
  const update = useMutation({
    mutationFn: ({ id, status }: { id: string; status: string }) =>
      api.updateDomain(id, { status }),
    onSuccess: () => {
      setPendingConfirm(null)
      invalidateAdmin(qc)
      toast({ title: uiText("域名已更新") })
    },
    onError: (e) => toast({ title: uiText("更新失败"), description: errorMessage(e) }),
  })
  const remove = useMutation({
    mutationFn: api.deleteDomain,
    onSuccess: () => {
      setPendingConfirm(null)
      invalidateAdmin(qc)
      toast({ title: uiText("域名已删除") })
    },
    onError: (e) => toast({ title: uiText("删除失败"), description: errorMessage(e) }),
  })
  return (
    <Card>
      <CardHeader>
        <div className="flex flex-col gap-3 md:flex-row md:items-center md:justify-between">
          <CardTitle>{uiText("域名管理")}</CardTitle>
          {canCreate && <CreateDomainDialog />}
        </div>
      </CardHeader>
      <CardContent className="space-y-3">
        {loading && <ListSkeleton />}
        {!loading &&
          domainSlice.rows.map((domain) => (
            <div
              key={domain.id}
              className="flex flex-col gap-3 rounded-lg bg-muted/40 p-4 md:flex-row md:items-center md:justify-between"
            >
              <div className="min-w-0 flex-1">
                <div className="break-all font-medium">{domain.name}</div>
                <div className="break-all text-xs text-muted-foreground">
                  {uiText("选择器：")}
                  {domain.dkimSelector}
                </div>
              </div>
              <div className="flex shrink-0 flex-wrap items-center gap-2">
                <StatusBadge tone={domain.status === "active" ? "success" : "muted"}>
                  {domain.status === "active" ? uiText("启用") : uiText("停用")}
                </StatusBadge>
                <StatusBadge tone={dnsTone(domain.dnsStatus)}>
                  {dnsStatusLabel(domain.dnsStatus)}
                </StatusBadge>
                {canViewDNS && <DomainDNSDialog domain={domain} />}
                {user?.role === "admin" && canUpdate && (
                  <DomainCollectionDialog domainId={domain.id} domainName={domain.name} />
                )}
                {canUpdate && (
                  <Button
                    variant="outline"
                    size="sm"
                    disabled={update.isPending}
                    onClick={() => {
                      if (domain.status !== "active") {
                        update.mutate({ id: domain.id, status: "active" })
                        return
                      }
                      setPendingConfirm({
                        title: uiText("停用域名？"),
                        description: uiMessage(
                          "停用后 {0} 下的所有邮箱将立即停止收信，已存在的邮件仍保留。重新启用后恢复收信。",
                          [domain.name]
                        ),
                        confirmText: "停用域名",
                        action: "update",
                        onConfirm: () => update.mutate({ id: domain.id, status: "disabled" }),
                      })
                    }}
                  >
                    {domain.status === "active" ? uiText("停用") : uiText("启用")}
                  </Button>
                )}
                {canDelete && (
                  <Button
                    variant="outline"
                    size="sm"
                    className={destructiveOutlineClass}
                    disabled={remove.isPending}
                    onClick={() =>
                      setPendingConfirm({
                        title: uiText("删除域名？"),
                        description: uiMessage(
                          "将从服务器移除域名 {0}。域名下仍有邮箱时无法删除，请先删除或迁移这些邮箱。",
                          [domain.name]
                        ),
                        confirmText: "删除域名",
                        action: "remove",
                        onConfirm: () => remove.mutate(domain.id),
                      })
                    }
                  >
                    <Trash2 className="h-4 w-4" />
                    {uiText("删除")}
                  </Button>
                )}
              </div>
            </div>
          ))}
        {domains.length === 0 && <Empty text={uiText("暂无域名")} />}
        <PaginationBar
          page={domainSlice.page}
          totalPages={domainSlice.totalPages}
          totalItems={domains.length}
          onPageChange={setDomainPage}
        />
      </CardContent>
      <ConfirmDialog
        open={!!pendingConfirm}
        title={pendingConfirm?.title || ""}
        description={pendingConfirm?.description}
        confirmText={pendingConfirm?.confirmText || uiText("删除")}
        destructive={pendingConfirm?.action !== "update"}
        pending={pendingConfirm?.action === "update" ? update.isPending : remove.isPending}
        onOpenChange={(open) => {
          if (!open) setPendingConfirm(null)
        }}
        onConfirm={(password) => pendingConfirm?.onConfirm(password)}
        requirePassword={pendingConfirm?.requirePassword ?? false}
      />
    </Card>
  )
}

function DomainDNSDialog({ domain }: { domain: Domain }) {
  useUiLanguage()

  return (
    <Dialog>
      <DialogTrigger asChild>
        <Button variant="outline" size="sm">
          DNS
        </Button>
      </DialogTrigger>
      <DialogContent className="max-h-[86vh] overflow-y-auto sm:max-w-3xl">
        <DialogHeader>
          <DialogTitle className="pr-10 break-all">{domain.name} DNS</DialogTitle>
        </DialogHeader>
        <DNSPanel domain={domain} embedded />
      </DialogContent>
    </Dialog>
  )
}

function MailboxesSection({
  mailboxes,
  users,
  domains,
  loading = false,
}: {
  mailboxes: MailboxType[]
  users: AdminUser[]
  domains: Domain[]
  loading?: boolean
}) {
  useUiLanguage()

  const [mailboxPage, setMailboxPage] = React.useState(1)
  const mailboxSlice = paginateSlice(mailboxes, mailboxPage)
  const me = useMe()
  const user = me.data?.user
  const qc = useQueryClient()
  const { toast } = useToast()
  const [pendingConfirm, setPendingConfirm] = React.useState<PendingConfirm | null>(null)
  const canCreate = hasPermission(user, "admin.mailboxes.create")
  const canUpdate = hasPermission(user, "admin.mailboxes.update")
  const canDelete = hasPermission(user, "admin.mailboxes.delete")
  const remove = useMutation({
    mutationFn: (input: { id: string; password?: string }) =>
      api.deleteMailbox(input.id, input.password),
    onSuccess: () => {
      setPendingConfirm(null)
      invalidateAdmin(qc)
      toast({ title: uiText("邮箱已删除") })
    },
    onError: (e) => toast({ title: uiText("删除失败"), description: errorMessage(e) }),
  })
  return (
    <Card>
      <CardHeader>
        <div className="flex flex-col gap-3 md:flex-row md:items-center md:justify-between">
          <CardTitle>{uiText("邮箱列表")}</CardTitle>
          {canCreate && <CreateMailboxDialog domains={domains} users={users} />}
        </div>
      </CardHeader>
      <CardContent className="space-y-4">
        <div className="space-y-3 md:hidden">
          {loading && <ListSkeleton />}
          {!loading &&
            mailboxSlice.rows.map((mailbox) => (
              <div key={mailbox.id} className="rounded-lg bg-muted/40 p-4">
                <div className="flex items-start justify-between gap-3">
                  <div className="min-w-0">
                    <div className="truncate font-medium">{mailbox.address}</div>
                    <div className="truncate text-xs text-muted-foreground">
                      {uiText("归属")} · {mailbox.userEmail || mailbox.userId}
                    </div>
                  </div>
                  <MailboxActions
                    mailbox={mailbox}
                    users={users}
                    canUpdate={canUpdate}
                    onDelete={
                      canDelete
                        ? () =>
                            setPendingConfirm({
                              title: uiText("删除邮箱？"),
                              description: uiMessage("将删除 {0} 和其中邮件。", [mailbox.address]),
                              confirmText: "删除邮箱",
                              requirePassword: true,
                              onConfirm: (password) => remove.mutate({ id: mailbox.id, password }),
                            })
                        : undefined
                    }
                  />
                </div>
                <div className="mt-3 flex flex-wrap items-center gap-x-2 gap-y-1">
                  <StatusBadge tone={mailbox.status === "active" ? "success" : "muted"}>
                    {mailbox.status === "active" ? uiText("启用") : uiText("停用")}
                  </StatusBadge>
                  <span className="text-xs text-muted-foreground">
                    {mailbox.displayName || uiText("未命名")}
                    {" · "}
                    {mailbox.quotaMb > 0
                      ? uiText("{0} MB 配额", [mailbox.quotaMb])
                      : uiText("不限配额")}
                  </span>
                </div>
              </div>
            ))}
        </div>
        <div className="hidden md:block">
          <Table>
            <TableHeader>
              <TableRow>
                <TableHead>{uiText("地址")}</TableHead>
                <TableHead>{uiText("归属用户")}</TableHead>
                <TableHead>{uiText("名称")}</TableHead>
                <TableHead>{uiText("配额")}</TableHead>
                <TableHead>{uiText("状态")}</TableHead>
                <TableHead className="w-16 text-right">
                  <span className="sr-only">{uiText("操作")}</span>
                </TableHead>
              </TableRow>
            </TableHeader>
            <TableBody>
              {mailboxSlice.rows.map((mailbox) => (
                <TableRow key={mailbox.id}>
                  <TableCell className="font-medium">{mailbox.address}</TableCell>
                  <TableCell className="text-muted-foreground">
                    {mailbox.userEmail || mailbox.userId}
                  </TableCell>
                  <TableCell>{mailbox.displayName}</TableCell>
                  <TableCell>
                    {mailbox.quotaMb > 0
                      ? `${uiText("{0}", [mailbox.quotaMb])} MB`
                      : uiText("不限")}
                  </TableCell>
                  <TableCell>
                    <StatusBadge tone={mailbox.status === "active" ? "success" : "muted"}>
                      {mailbox.status === "active" ? uiText("启用") : uiText("停用")}
                    </StatusBadge>
                  </TableCell>
                  <TableCell>
                    <MailboxActions
                      mailbox={mailbox}
                      users={users}
                      canUpdate={canUpdate}
                      onDelete={
                        canDelete
                          ? () =>
                              setPendingConfirm({
                                title: uiText("删除邮箱？"),
                                description: uiMessage("将删除 {0} 和其中邮件。", [
                                  mailbox.address,
                                ]),
                                confirmText: "删除邮箱",
                                requirePassword: true,
                                onConfirm: (password) =>
                                  remove.mutate({ id: mailbox.id, password }),
                              })
                          : undefined
                      }
                    />
                  </TableCell>
                </TableRow>
              ))}
            </TableBody>
          </Table>
        </div>
        {!loading && mailboxes.length === 0 && <Empty text={uiText("暂无邮箱账号")} />}
        <PaginationBar
          page={mailboxSlice.page}
          totalPages={mailboxSlice.totalPages}
          totalItems={mailboxes.length}
          onPageChange={setMailboxPage}
        />
      </CardContent>
      <ConfirmDialog
        open={!!pendingConfirm}
        title={pendingConfirm?.title || ""}
        description={pendingConfirm?.description}
        confirmText={pendingConfirm?.confirmText || uiText("删除")}
        destructive
        pending={remove.isPending}
        onOpenChange={(open) => {
          if (!open) setPendingConfirm(null)
        }}
        onConfirm={(password) => pendingConfirm?.onConfirm(password)}
        requirePassword={pendingConfirm?.requirePassword ?? false}
      />
    </Card>
  )
}

function AliasesSection({
  aliases,
  domains,
  loading = false,
}: {
  aliases: Alias[]
  domains: Domain[]
  loading?: boolean
}) {
  useUiLanguage()

  const me = useMe()
  const user = me.data?.user
  const qc = useQueryClient()
  const { toast } = useToast()
  const [pendingConfirm, setPendingConfirm] = React.useState<PendingConfirm | null>(null)
  const canCreate = hasPermission(user, "admin.aliases.create")
  const canUpdate = hasPermission(user, "admin.aliases.update")
  const canDelete = hasPermission(user, "admin.aliases.delete")
  const [aliasPage, setAliasPage] = React.useState(1)
  const aliasSlice = paginateSlice(aliases, aliasPage)
  const domainNames = React.useMemo(
    () => new Map(domains.map((domain) => [domain.id, domain.name])),
    [domains]
  )
  const update = useMutation({
    mutationFn: ({
      id,
      payload,
    }: {
      id: string
      payload: { source: string; destination: string; enabled: boolean }
    }) => api.updateAlias(id, payload),
    onSuccess: () => {
      invalidateAdmin(qc)
      toast({ title: uiText("别名已更新") })
    },
    onError: (e) => toast({ title: uiText("更新失败"), description: errorMessage(e) }),
  })
  const remove = useMutation({
    mutationFn: api.deleteAlias,
    onSuccess: () => {
      setPendingConfirm(null)
      invalidateAdmin(qc)
      toast({ title: uiText("别名已删除") })
    },
    onError: (e) => toast({ title: uiText("删除失败"), description: errorMessage(e) }),
  })
  return (
    <Card>
      <CardHeader>
        <div className="flex flex-col gap-3 md:flex-row md:items-center md:justify-between">
          <div>
            <CardTitle>{uiText("地址别名投递")}</CardTitle>
            <p className="mt-1 text-sm text-muted-foreground">
              {uiText(
                "将某个收件地址投递到目标邮箱；用户收件后的自动转发请在“个人设置 → 收件规则”中配置。"
              )}
            </p>
          </div>
          {canCreate && <CreateAliasDialog domains={domains} />}
        </div>
      </CardHeader>
      <CardContent className="space-y-4">
        <div className="space-y-3 md:hidden">
          {loading && <ListSkeleton />}
          {!loading &&
            aliasSlice.rows.map((alias) => (
              <div key={alias.id} className="rounded-lg bg-muted/40 p-4">
                <div className="flex items-start justify-between gap-3">
                  <div className="min-w-0">
                    <div className="truncate font-medium">{alias.source}</div>
                    <div className="truncate text-xs text-muted-foreground">
                      {alias.destination}
                    </div>
                  </div>
                  <AliasActions
                    alias={alias}
                    onToggle={
                      canUpdate
                        ? () =>
                            update.mutate({
                              id: alias.id,
                              payload: {
                                source: alias.source,
                                destination: alias.destination,
                                enabled: !alias.enabled,
                              },
                            })
                        : undefined
                    }
                    onDelete={
                      canDelete
                        ? () =>
                            setPendingConfirm({
                              title: uiText("删除别名？"),
                              description: uiMessage("{0} 将不再转发到 {1}。", [
                                alias.source,
                                alias.destination,
                              ]),
                              confirmText: "删除别名",
                              onConfirm: () => remove.mutate(alias.id),
                            })
                        : undefined
                    }
                  />
                </div>
                <div className="mt-3 flex flex-wrap gap-2">
                  <StatusBadge tone={alias.enabled ? "success" : "muted"}>
                    {alias.enabled ? uiText("启用") : uiText("停用")}
                  </StatusBadge>
                  <Badge variant="outline">
                    {domainNames.get(alias.domainId) || alias.domainId}
                  </Badge>
                </div>
              </div>
            ))}
        </div>
        <div className="hidden md:block">
          <Table>
            <TableHeader>
              <TableRow>
                <TableHead>{uiText("来源")}</TableHead>
                <TableHead>{uiText("目标")}</TableHead>
                <TableHead>{uiText("域名")}</TableHead>
                <TableHead>{uiText("状态")}</TableHead>
                <TableHead className="w-16 text-right">
                  <span className="sr-only">{uiText("操作")}</span>
                </TableHead>
              </TableRow>
            </TableHeader>
            <TableBody>
              {aliasSlice.rows.map((alias) => (
                <TableRow key={alias.id}>
                  <TableCell className="font-medium">{alias.source}</TableCell>
                  <TableCell>{alias.destination}</TableCell>
                  <TableCell className="text-muted-foreground">
                    {domainNames.get(alias.domainId) || alias.domainId}
                  </TableCell>
                  <TableCell>
                    <StatusBadge tone={alias.enabled ? "success" : "muted"}>
                      {alias.enabled ? uiText("启用") : uiText("停用")}
                    </StatusBadge>
                  </TableCell>
                  <TableCell>
                    <AliasActions
                      alias={alias}
                      onToggle={
                        canUpdate
                          ? () =>
                              update.mutate({
                                id: alias.id,
                                payload: {
                                  source: alias.source,
                                  destination: alias.destination,
                                  enabled: !alias.enabled,
                                },
                              })
                          : undefined
                      }
                      onDelete={
                        canDelete
                          ? () =>
                              setPendingConfirm({
                                title: uiText("删除别名？"),
                                description: uiMessage("{0} 将不再转发到 {1}。", [
                                  alias.source,
                                  alias.destination,
                                ]),
                                confirmText: "删除别名",
                                onConfirm: () => remove.mutate(alias.id),
                              })
                          : undefined
                      }
                    />
                  </TableCell>
                </TableRow>
              ))}
            </TableBody>
          </Table>
        </div>
        {!loading && aliases.length === 0 && <Empty text={uiText("暂无别名转发")} />}
        <PaginationBar
          page={aliasSlice.page}
          totalPages={aliasSlice.totalPages}
          totalItems={aliases.length}
          onPageChange={setAliasPage}
        />
      </CardContent>
      <ConfirmDialog
        open={!!pendingConfirm}
        title={pendingConfirm?.title || ""}
        description={pendingConfirm?.description}
        confirmText={pendingConfirm?.confirmText || uiText("删除")}
        destructive
        pending={remove.isPending}
        onOpenChange={(open) => {
          if (!open) setPendingConfirm(null)
        }}
        onConfirm={(password) => pendingConfirm?.onConfirm(password)}
        requirePassword={pendingConfirm?.requirePassword ?? false}
      />
    </Card>
  )
}

function AdminMessagesSection({ mailboxes }: { mailboxes: MailboxType[] }) {
  useUiLanguage()

  const qc = useQueryClient()
  const [refreshing, setRefreshing] = React.useState(false)
  const refreshSpin = useMinSpin(refreshing)
  const [query, setQuery] = React.useState("")
  const debouncedQuery = useDebouncedValue(query, 300)
  const [mailboxId, setMailboxId] = React.useState("all")
  const [folder, setFolder] = React.useState("all")
  const [selectedId, setSelectedId] = React.useState<string | null>(null)
  const messages = useInfiniteQuery({
    queryKey: ["admin", "messages", mailboxId, folder, debouncedQuery],
    queryFn: ({ pageParam, signal }) =>
      api.adminMessages(
        {
          mailboxId: mailboxId === "all" ? "" : mailboxId,
          folder: folder === "all" ? "" : folder,
          q: debouncedQuery,
          cursor: typeof pageParam === "string" ? pageParam : "",
        },
        signal
      ),
    initialPageParam: "",
    getNextPageParam: (lastPage) => lastPage.nextCursor || undefined,
  })
  const detail = useQuery({
    queryKey: ["admin", "message", selectedId],
    queryFn: ({ signal }) => api.adminMessage(selectedId as string, signal),
    enabled: !!selectedId,
  })
  const items = messages.data?.pages.flatMap((page) => page.items || []) || []
  async function refresh() {
    if (refreshing) return
    setRefreshing(true)
    try {
      await Promise.all([
        qc.invalidateQueries({ queryKey: ["admin", "messages"] }),
        new Promise((resolve) => window.setTimeout(resolve, 500)),
      ])
    } finally {
      setRefreshing(false)
    }
  }
  return (
    <Card>
      <CardContent className="space-y-4 p-6">
        <div className="flex flex-col gap-3 xl:flex-row xl:items-center">
          <div className="flex items-center gap-2 xl:flex-1">
            <div className="relative flex-1">
              <Search className="absolute left-3 top-2.5 h-4 w-4 text-muted-foreground" />
              <Input
                value={query}
                onChange={(event) => setQuery(event.target.value)}
                placeholder={uiText("搜索主题、发件人或邮箱")}
                aria-label={uiText("搜索主题、发件人或邮箱")}
                className="pl-9"
              />
            </div>
            <Button
              variant="outline"
              size="icon"
              className="shrink-0"
              aria-label={refreshing ? uiText("刷新中...") : uiText("刷新")}
              title={refreshing ? uiText("刷新中...") : uiText("刷新")}
              onClick={() => void refresh()}
              disabled={refreshing}
            >
              <RefreshCcw className={cn("h-4 w-4", refreshSpin && "animate-spin")} />
            </Button>
          </div>
          <div className="grid grid-cols-2 gap-3 xl:flex xl:items-center">
            <Select value={mailboxId} onValueChange={setMailboxId}>
              <SelectTrigger className="xl:w-64" aria-label={uiText("筛选邮箱")}>
                <SelectValue />
              </SelectTrigger>
              <SelectContent>
                <SelectItem value="all">{uiText("全部邮箱")}</SelectItem>
                <SelectItem value="unregistered">{uiText("未注册收件")}</SelectItem>
                {mailboxes.map((mailbox) => (
                  <SelectItem key={mailbox.id} value={mailbox.id}>
                    {mailbox.address}
                  </SelectItem>
                ))}
              </SelectContent>
            </Select>
            <Select value={folder} onValueChange={setFolder}>
              <SelectTrigger className="xl:w-40" aria-label={uiText("筛选文件夹")}>
                <SelectValue />
              </SelectTrigger>
              <SelectContent>
                <SelectItem value="all">{uiText("全部文件夹")}</SelectItem>
                <SelectItem value="Inbox">{uiText("收件箱")}</SelectItem>
                <SelectItem value="Sent">{uiText("已发送")}</SelectItem>
                <SelectItem value="Archive">{uiText("归档")}</SelectItem>
                <SelectItem value="Spam">{uiText("垃圾邮件")}</SelectItem>
                <SelectItem value="Trash">{uiText("回收站")}</SelectItem>
                <SelectItem value="Unregistered">{uiText("未注册收件")}</SelectItem>
              </SelectContent>
            </Select>
          </div>
        </div>
        <div className="space-y-3 md:hidden">
          {items.map((message) => {
            const recipientSummary = adminMessageRecipientSummary(message)
            return (
              <div key={message.id} className="rounded-lg bg-muted/40 p-4">
                <div className="flex items-start justify-between gap-3">
                  <div className="min-w-0">
                    <div className="truncate font-medium">{message.subject}</div>
                    <div className="mt-1 line-clamp-2 text-xs text-muted-foreground">
                      {message.snippet}
                    </div>
                  </div>
                  <Button variant="ghost" size="sm" onClick={() => setSelectedId(message.id)}>
                    {uiText("查看")}
                  </Button>
                </div>
                <div className="mt-3 space-y-1.5 text-xs text-muted-foreground">
                  <div className="truncate">
                    {uiText("发件人：{0}", [adminSenderDisplayName(message)])}
                  </div>
                  <div className="truncate">
                    {uiText("邮箱：{0}", [
                      message.mailboxAddress || message.recipientAddress || "-",
                    ])}
                  </div>
                  {message.ownerEmail && message.ownerEmail !== message.mailboxAddress && (
                    <div className="truncate">{uiText("归属：{0}", [message.ownerEmail])}</div>
                  )}
                  {message.mailboxAddress &&
                    !recipientSummary.sameAsMailbox &&
                    recipientSummary.text && (
                      <div className="truncate" title={recipientSummary.text}>
                        {uiText("收件人：{0}", [recipientSummary.text])}
                      </div>
                    )}
                </div>
                <div className="mt-3 flex items-center gap-2">
                  <Badge variant="secondary">{folderName(message.folder)}</Badge>
                  <span className="text-xs tabular-nums text-muted-foreground">
                    {formatDate(message.receivedAt)}
                  </span>
                </div>
              </div>
            )
          })}
        </div>
        <div className="hidden md:block">
          <Table className="min-w-[860px] table-fixed">
            <TableHeader>
              <TableRow>
                <TableHead className="w-[23%]">{uiText("邮件")}</TableHead>
                <TableHead className="w-[19%]">{uiText("邮箱")}</TableHead>
                <TableHead className="hidden w-[12%] lg:table-cell">{uiText("发件人")}</TableHead>
                <TableHead className="w-[18%]">{uiText("文件夹")}</TableHead>
                <TableHead className="w-[15%]">{uiText("时间")}</TableHead>
                <TableHead className="w-[13%] text-right">{uiText("操作")}</TableHead>
              </TableRow>
            </TableHeader>
            <TableBody>
              {items.map((message) => {
                const recipientSummary = adminMessageRecipientSummary(message)
                return (
                  <TableRow key={message.id}>
                    <TableCell>
                      <div className="truncate font-medium">{message.subject}</div>
                      <div className="truncate text-xs text-muted-foreground">
                        {message.snippet}
                      </div>
                    </TableCell>
                    <TableCell>
                      <div className="truncate font-medium">
                        {message.mailboxAddress || message.recipientAddress || "-"}
                      </div>
                      {message.ownerEmail && message.ownerEmail !== message.mailboxAddress && (
                        <div className="truncate text-xs text-muted-foreground">
                          {uiText("归属：{0}", [message.ownerEmail])}
                        </div>
                      )}
                      {message.mailboxAddress &&
                        !recipientSummary.sameAsMailbox &&
                        recipientSummary.text && (
                          <div
                            className="truncate text-xs text-muted-foreground"
                            title={recipientSummary.text}
                          >
                            {uiText("收件人：{0}", [recipientSummary.text])}
                          </div>
                        )}
                    </TableCell>
                    <TableCell
                      className="hidden truncate lg:table-cell"
                      title={adminSenderTitle(message)}
                    >
                      {adminSenderDisplayName(message)}
                    </TableCell>
                    <TableCell>
                      <Badge variant="secondary" className="max-w-full">
                        <span className="min-w-0 truncate">{folderName(message.folder)}</span>
                      </Badge>
                    </TableCell>
                    <TableCell className="tabular-nums text-muted-foreground">
                      {formatDate(message.receivedAt)}
                    </TableCell>
                    <TableCell className="text-right">
                      <Button variant="ghost" size="sm" onClick={() => setSelectedId(message.id)}>
                        {uiText("查看")}
                      </Button>
                    </TableCell>
                  </TableRow>
                )
              })}
            </TableBody>
          </Table>
        </div>
        {messages.isLoading && <Empty text={uiText("加载中...")} />}
        {!messages.isLoading && messages.isError && items.length === 0 && (
          <div role="alert">
            <Empty text={uiText("无法加载邮件，请刷新重试")} />
          </div>
        )}
        {!messages.isLoading && !messages.isError && items.length === 0 && (
          <Empty text={uiText("暂无邮件")} />
        )}
        {!messages.isLoading && messages.hasNextPage && (
          <div className="flex justify-center">
            <Button
              variant="outline"
              size="sm"
              disabled={messages.isFetchingNextPage}
              onClick={() => messages.fetchNextPage()}
            >
              {messages.isFetchingNextPage ? uiText("加载中...") : uiText("加载更多")}
            </Button>
          </div>
        )}
      </CardContent>
      <AdminMessageDialog
        message={detail.data}
        loading={detail.isLoading}
        open={!!selectedId}
        onOpenChange={(open) => {
          if (!open) setSelectedId(null)
        }}
      />
    </Card>
  )
}

function AdminSendAuditSection({ mailboxes }: { mailboxes: MailboxType[] }) {
  useUiLanguage()

  const qc = useQueryClient()
  const [refreshing, setRefreshing] = React.useState(false)
  const refreshSpin = useMinSpin(refreshing)
  const [mailboxId, setMailboxId] = React.useState("all")
  const [event, setEvent] = React.useState("all")
  const [messageId, setMessageId] = React.useState("")
  const [from, setFrom] = React.useState("")
  const [to, setTo] = React.useState("")
  const debouncedMessageId = useDebouncedValue(messageId, 300)
  const debouncedFrom = useDebouncedValue(from, 300)
  const debouncedTo = useDebouncedValue(to, 300)
  const audit = useInfiniteQuery({
    queryKey: [
      "admin",
      "send-audit",
      mailboxId,
      event,
      debouncedMessageId,
      debouncedFrom,
      debouncedTo,
    ],
    queryFn: ({ pageParam, signal }) =>
      api.adminSendAudit(
        {
          mailboxId: mailboxId === "all" ? "" : mailboxId,
          event: event === "all" ? "" : event,
          messageId: debouncedMessageId.trim(),
          from: debouncedFrom,
          to: debouncedTo,
          cursor: typeof pageParam === "string" ? pageParam : "",
        },
        signal
      ),
    initialPageParam: "",
    getNextPageParam: (lastPage) => lastPage.nextCursor || undefined,
  })
  const items = audit.data?.pages.flatMap((page) => page.items || []) || []
  async function refresh() {
    if (refreshing) return
    setRefreshing(true)
    try {
      await Promise.all([
        qc.invalidateQueries({ queryKey: ["admin", "send-audit"] }),
        new Promise((resolve) => window.setTimeout(resolve, 500)),
      ])
    } finally {
      setRefreshing(false)
    }
  }
  return (
    <Card>
      <CardContent className="space-y-4 p-6">
        <div className="flex flex-col gap-3 xl:flex-row xl:items-center">
          <div className="flex items-center gap-2 xl:flex-1">
            <div className="relative flex-1">
              <Search className="absolute left-3 top-2.5 h-4 w-4 text-muted-foreground" />
              <Input
                value={messageId}
                onChange={(event) => setMessageId(event.target.value)}
                placeholder={uiText("Message-ID 或已发送邮件 ID")}
                aria-label={uiText("按 Message-ID 或已发送邮件 ID 搜索")}
                className="pl-9"
              />
            </div>
            <Button
              variant="outline"
              size="icon"
              className="shrink-0"
              aria-label={refreshing ? uiText("刷新中...") : uiText("刷新")}
              title={refreshing ? uiText("刷新中...") : uiText("刷新")}
              onClick={() => void refresh()}
              disabled={refreshing}
            >
              <RefreshCcw className={cn("h-4 w-4", refreshSpin && "animate-spin")} />
            </Button>
          </div>
          <div className="grid grid-cols-2 gap-3 xl:flex xl:items-center">
            <Select value={mailboxId} onValueChange={setMailboxId}>
              <SelectTrigger className="xl:w-[170px]" aria-label={uiText("筛选邮箱")}>
                <SelectValue />
              </SelectTrigger>
              <SelectContent>
                <SelectItem value="all">{uiText("全部邮箱")}</SelectItem>
                {mailboxes.map((mailbox) => (
                  <SelectItem key={mailbox.id} value={mailbox.id}>
                    {mailbox.address}
                  </SelectItem>
                ))}
              </SelectContent>
            </Select>
            <Select value={event} onValueChange={setEvent}>
              <SelectTrigger className="xl:w-[150px]" aria-label={uiText("筛选事件")}>
                <SelectValue />
              </SelectTrigger>
              <SelectContent>
                <SelectItem value="all">{uiText("全部事件")}</SelectItem>
                {sendAuditEvents.map((item) => (
                  <SelectItem key={item} value={item}>
                    {uiText(sendAuditEventLabel(item))}
                  </SelectItem>
                ))}
              </SelectContent>
            </Select>
          </div>
          <div className="grid grid-cols-2 gap-3 xl:flex xl:items-center">
            <div className="relative xl:w-[150px]">
              <span className="pointer-events-none absolute left-3 top-1/2 -translate-y-1/2 text-xs text-muted-foreground">
                {uiText("起")}
              </span>
              <Input
                type="date"
                value={from}
                onChange={(event) => setFrom(event.target.value)}
                aria-label={uiText("开始日期")}
                title={uiText("开始日期")}
                className="pl-8"
              />
            </div>
            <div className="relative xl:w-[150px]">
              <span className="pointer-events-none absolute left-3 top-1/2 -translate-y-1/2 text-xs text-muted-foreground">
                {uiText("止")}
              </span>
              <Input
                type="date"
                value={to}
                onChange={(event) => setTo(event.target.value)}
                aria-label={uiText("结束日期")}
                title={uiText("结束日期")}
                className="pl-8"
              />
            </div>
          </div>
        </div>
        <div className="space-y-3 md:hidden">
          {items.map((item) => (
            <div key={item.id} className="rounded-lg bg-muted/40 p-4">
              <div className="flex items-start justify-between gap-3">
                <div className="min-w-0">
                  <div className="truncate font-medium" title={(item.recipients || []).join(", ")}>
                    {(item.recipients || [])[0] || "-"}
                  </div>
                  <div className="mt-1 truncate text-xs text-muted-foreground">
                    {uiText("发件邮箱：{0}", [item.mailboxAddress || item.mailboxId || "-"])}
                  </div>
                </div>
                <StatusBadge tone={sendAuditTone(item.event)}>
                  {uiText(sendAuditEventLabel(item.event || ""))}
                </StatusBadge>
              </div>
              <div className="mt-2 space-y-1 text-xs text-muted-foreground">
                <div className="truncate" title={item.messageId || item.sentMessageId || ""}>
                  Message-ID：{item.messageId || item.sentMessageId || "-"}
                </div>
                {item.error && (
                  <div className="line-clamp-2 text-destructive">
                    {uiText("错误：{0}", [uiText(errorMessage(item.error))])}
                  </div>
                )}
              </div>
              <div className="mt-2 flex items-center gap-1.5 text-xs tabular-nums text-muted-foreground">
                <span>{formatDate(item.createdAt)}</span>
                {(item.recipients || []).length > 1 && (
                  <>
                    <span aria-hidden="true">·</span>
                    <span>{uiText("{0} 个收件人", [(item.recipients || []).length])}</span>
                  </>
                )}
              </div>
            </div>
          ))}
        </div>
        <div className="hidden md:block">
          <Table className="min-w-[860px] table-fixed">
            <TableHeader>
              <TableRow>
                <TableHead className="w-[9%]">{uiText("事件")}</TableHead>
                <TableHead className="w-[17%]">{uiText("发件邮箱")}</TableHead>
                <TableHead className="w-[21%]">{uiText("收件人")}</TableHead>
                <TableHead className="hidden w-[22%] lg:table-cell">Message-ID</TableHead>
                <TableHead className="w-[18%]">{uiText("错误")}</TableHead>
                <TableHead className="w-[13%]">{uiText("时间")}</TableHead>
              </TableRow>
            </TableHeader>
            <TableBody>
              {items.map((item) => (
                <TableRow key={item.id}>
                  <TableCell>
                    <StatusBadge tone={sendAuditTone(item.event)} className="max-w-full">
                      <span className="min-w-0 truncate">
                        {uiText(sendAuditEventLabel(item.event || ""))}
                      </span>
                    </StatusBadge>
                  </TableCell>
                  <TableCell className="truncate">
                    {item.mailboxAddress || item.mailboxId || "-"}
                  </TableCell>
                  <TableCell className="truncate" title={(item.recipients || []).join(", ")}>
                    {(item.recipients || []).join(", ") || "-"}
                  </TableCell>
                  <TableCell
                    className="hidden truncate lg:table-cell"
                    title={item.messageId || item.sentMessageId || ""}
                  >
                    {item.messageId || item.sentMessageId || "-"}
                  </TableCell>
                  <TableCell
                    className="truncate text-destructive"
                    title={item.error ? uiText(errorMessage(item.error)) : ""}
                  >
                    {item.error ? uiText(errorMessage(item.error)) : "-"}
                  </TableCell>
                  <TableCell className="tabular-nums text-muted-foreground">
                    {formatDate(item.createdAt)}
                  </TableCell>
                </TableRow>
              ))}
            </TableBody>
          </Table>
        </div>
        {audit.isLoading && <Empty text={uiText("加载中...")} />}
        {!audit.isLoading && audit.isError && items.length === 0 && (
          <div role="alert">
            <Empty text={uiText("无法加载发送审计，请刷新重试")} />
          </div>
        )}
        {!audit.isLoading && !audit.isError && items.length === 0 && (
          <Empty text={uiText("暂无发送审计")} />
        )}
        {!audit.isLoading && audit.hasNextPage && (
          <div className="flex justify-center">
            <Button
              variant="outline"
              size="sm"
              disabled={audit.isFetchingNextPage}
              onClick={() => audit.fetchNextPage()}
            >
              {audit.isFetchingNextPage ? uiText("加载中...") : uiText("加载更多")}
            </Button>
          </div>
        )}
      </CardContent>
    </Card>
  )
}

function AdminDeliveryQueueSection({
  canUpdate,
  enabled,
}: {
  canUpdate: boolean
  enabled: boolean
}) {
  useUiLanguage()

  const qc = useQueryClient()
  const { toast } = useToast()
  const [type, setType] = React.useState("all")
  const [status, setStatus] = React.useState("failed")
  const isVisible = usePageVisible(() => {
    void qc.refetchQueries({
      queryKey: ["admin", "delivery-queue", type, status],
      type: "active",
    })
  })
  // 服务端已支持 queueType/status/page/limit 与 totalCount；以前固定取 100 行再
  // 在浏览器里过滤，队列超过 100 行后更早的失败行在界面上永远看不到。
  const queue = useInfiniteQuery({
    queryKey: ["admin", "delivery-queue", type, status],
    queryFn: ({ pageParam, signal }) =>
      api.adminDeliveryQueue({ queueType: type, status, page: pageParam, limit: 50 }, signal),
    initialPageParam: 1,
    getNextPageParam: (last) =>
      (last.items || []).length >= (last.limit || 50) ? (last.page || 1) + 1 : undefined,
    enabled,
    refetchInterval: enabled && isVisible ? 15000 : false,
  })
  // 页码分页 + 定时刷新时，各页不是同一份快照：条目状态变化后会整体前移，
  // 同一条可能同时出现在相邻两页。合并时按 queueType+id 去重，避免重复行和重复 key。
  const items = React.useMemo(() => {
    const seen = new Set<string>()
    const merged: AdminDeliveryQueueItem[] = []
    for (const page of queue.data?.pages || []) {
      for (const item of page.items || []) {
        const key = `${item.queueType}:${item.id}`
        if (seen.has(key)) continue
        seen.add(key)
        merged.push(item)
      }
    }
    return merged
  }, [queue.data?.pages])
  const total = queue.data?.pages[0]?.totalCount ?? items.length
  const [confirmCancel, setConfirmCancel] = React.useState<AdminDeliveryQueueItem | null>(null)
  const retry = useMutation({
    mutationFn: (item: AdminDeliveryQueueItem) =>
      api.retryAdminDeliveryQueue(item.queueType, item.id),
    onSuccess: () => {
      qc.invalidateQueries({ queryKey: ["admin", "delivery-queue"] })
      toast({ title: uiText("已重新加入队列") })
    },
    onError: (e) => toast({ title: uiText("重试失败"), description: errorMessage(e) }),
  })
  const cancel = useMutation({
    mutationFn: (item: AdminDeliveryQueueItem) =>
      api.cancelAdminDeliveryQueue(item.queueType, item.id),
    onSuccess: () => {
      qc.invalidateQueries({ queryKey: ["admin", "delivery-queue"] })
      setConfirmCancel(null)
      toast({ title: uiText("任务已取消") })
    },
    onError: (e) => toast({ title: uiText("取消失败"), description: errorMessage(e) }),
  })
  const label = (value: string) =>
    (
      ({
        send: "发信",
        webhook: "状态 Webhook",
        telegram: "Telegram",
        pending: "待处理",
        failed: "失败",
        delivered: "已投递",
        canceled: "已取消",
      }) as Record<string, string>
    )[value] || value
  return (
    <Card>
      <CardContent className="space-y-4 p-6">
        <div className="flex flex-wrap items-center justify-between gap-3">
          <div className="grid flex-1 grid-cols-2 gap-3 sm:flex sm:items-center">
            <Select value={type} onValueChange={setType}>
              <SelectTrigger className="h-8 sm:w-[140px]" aria-label={uiText("类型筛选")}>
                <SelectValue />
              </SelectTrigger>
              <SelectContent>
                <SelectItem value="all">{uiText("全部类型")}</SelectItem>
                <SelectItem value="send">{uiText("发信")}</SelectItem>
                <SelectItem value="webhook">{uiText("状态 Webhook")}</SelectItem>
                <SelectItem value="telegram">Telegram</SelectItem>
              </SelectContent>
            </Select>
            <Select value={status} onValueChange={setStatus}>
              <SelectTrigger className="h-8 sm:w-[120px]" aria-label={uiText("状态筛选")}>
                <SelectValue />
              </SelectTrigger>
              <SelectContent>
                <SelectItem value="all">{uiText("全部状态")}</SelectItem>
                <SelectItem value="pending">{uiText("待处理")}</SelectItem>
                <SelectItem value="failed">{uiText("失败")}</SelectItem>
                <SelectItem value="delivered">{uiText("已投递")}</SelectItem>
                <SelectItem value="canceled">{uiText("已取消")}</SelectItem>
              </SelectContent>
            </Select>
          </div>
          <Button
            type="button"
            variant="outline"
            size="sm"
            onClick={() => void queue.refetch()}
            disabled={queue.isFetching}
          >
            <RefreshCcw className={cn("h-4 w-4", queue.isFetching && "animate-spin")} />
            {queue.isFetching ? uiText("刷新中...") : uiText("刷新")}
          </Button>
        </div>
        <div className="space-y-3 md:hidden">
          {items.map((item) => (
            <div key={`${item.queueType}:${item.id}`} className="rounded-lg bg-muted/40 p-4">
              <div className="flex items-start justify-between gap-3">
                <div className="min-w-0">
                  <div className="font-medium">{uiText(label(item.queueType))}</div>
                  <div className="truncate text-xs text-muted-foreground">{item.id}</div>
                </div>
                <StatusBadge tone={queueTone(item.status)}>
                  {uiText(label(item.status))}
                </StatusBadge>
              </div>
              <div className="mt-3 space-y-1 text-xs text-muted-foreground">
                <div>{uiText("尝试：{0}/{1}", [item.attemptCount, item.maxAttempts])}</div>
                <div>
                  {item.status === "failed" && item.retryState === "terminal"
                    ? uiText("已终止，不再自动重试")
                    : uiText("下次重试：{0}", [
                        item.nextAttemptAt ? formatDate(item.nextAttemptAt) : "-",
                      ])}
                </div>
                <div>{uiText("更新时间：{0}", [formatDate(item.updatedAt)])}</div>
                {item.lastError && (
                  <div className="line-clamp-2 text-destructive">
                    {uiText(
                      item.queueType === "send"
                        ? deliveryErrorMessage(item.lastError)
                        : errorMessage(item.lastError)
                    )}
                  </div>
                )}
              </div>
              <div className="mt-3 flex gap-2">
                {canUpdate && retryable(item) && (
                  <Button
                    size="sm"
                    variant="outline"
                    onClick={() => retry.mutate(item)}
                    disabled={retry.isPending}
                  >
                    {uiText("重试")}
                  </Button>
                )}
                {canUpdate && cancellable(item) && (
                  <Button
                    size="sm"
                    variant="outline"
                    className={destructiveOutlineClass}
                    onClick={() => setConfirmCancel(item)}
                    disabled={cancel.isPending}
                  >
                    {uiText("取消")}
                  </Button>
                )}
              </div>
            </div>
          ))}
        </div>
        <div className="hidden md:block">
          <Table className="min-w-[860px] table-fixed">
            <TableHeader>
              <TableRow>
                <TableHead className="w-[8%]">{uiText("类型")}</TableHead>
                <TableHead className="w-[15%]">{uiText("任务 ID")}</TableHead>
                <TableHead className="w-[8%]">{uiText("状态")}</TableHead>
                <TableHead className="hidden w-[6%] lg:table-cell">{uiText("尝试")}</TableHead>
                <TableHead className="hidden w-[13%] lg:table-cell">{uiText("下次重试")}</TableHead>
                <TableHead className="w-[20%]">{uiText("错误")}</TableHead>
                <TableHead className="w-[14%]">{uiText("更新时间")}</TableHead>
                <TableHead className="w-[16%] text-right">{uiText("操作")}</TableHead>
              </TableRow>
            </TableHeader>
            <TableBody>
              {items.map((item) => (
                <TableRow key={`${item.queueType}:${item.id}`}>
                  <TableCell className="truncate">{uiText(label(item.queueType))}</TableCell>
                  <TableCell className="truncate" title={item.id}>
                    {item.id}
                  </TableCell>
                  <TableCell>
                    <StatusBadge tone={queueTone(item.status)} className="max-w-full">
                      <span className="min-w-0 truncate">{uiText(label(item.status))}</span>
                    </StatusBadge>
                  </TableCell>
                  <TableCell className="hidden lg:table-cell">
                    {uiText("{0}", [item.attemptCount])}/{uiText("{0}", [item.maxAttempts])}
                  </TableCell>
                  <TableCell className="hidden lg:table-cell">
                    {item.status === "failed" && item.retryState === "terminal"
                      ? uiText("已终止")
                      : item.nextAttemptAt
                        ? formatDate(item.nextAttemptAt)
                        : "-"}
                  </TableCell>
                  <TableCell
                    className="truncate text-destructive"
                    title={
                      item.lastError
                        ? uiText(
                            item.queueType === "send"
                              ? deliveryErrorMessage(item.lastError)
                              : errorMessage(item.lastError)
                          )
                        : ""
                    }
                  >
                    {item.lastError
                      ? uiText(
                          item.queueType === "send"
                            ? deliveryErrorMessage(item.lastError)
                            : errorMessage(item.lastError)
                        )
                      : "-"}
                  </TableCell>
                  <TableCell className="text-muted-foreground">
                    {formatDate(item.updatedAt)}
                  </TableCell>
                  <TableCell>
                    <div className="flex justify-end gap-1">
                      {canUpdate && retryable(item) && (
                        <Button
                          size="sm"
                          variant="outline"
                          onClick={() => retry.mutate(item)}
                          disabled={retry.isPending}
                        >
                          {uiText("重试")}
                        </Button>
                      )}
                      {canUpdate && cancellable(item) && (
                        <Button
                          size="sm"
                          variant="outline"
                          className={destructiveOutlineClass}
                          onClick={() => setConfirmCancel(item)}
                          disabled={cancel.isPending}
                        >
                          {uiText("取消")}
                        </Button>
                      )}
                    </div>
                  </TableCell>
                </TableRow>
              ))}
            </TableBody>
          </Table>
        </div>
        {queue.isLoading && <Empty text={uiText("加载中...")} />}
        {!queue.isLoading && queue.isError && items.length === 0 && (
          <div role="alert">
            <Empty text={uiText("无法加载队列任务，请刷新重试")} />
          </div>
        )}
        {!queue.isLoading && !queue.isError && items.length === 0 && (
          <Empty text={uiText("暂无队列任务")} />
        )}
        <div className="mt-4 flex flex-col items-center gap-2">
          {queue.hasNextPage && (
            <Button
              type="button"
              variant="outline"
              size="sm"
              disabled={queue.isFetchingNextPage}
              onClick={() => queue.fetchNextPage()}
            >
              {queue.isFetchingNextPage ? uiText("加载中...") : uiText("加载更多")}
            </Button>
          )}
          <div className="text-xs text-muted-foreground">
            {total > items.length
              ? uiText("已显示最近 {0} 条，共 {1} 条", [items.length, total])
              : uiText("共 {0} 条", [total])}
          </div>
        </div>
      </CardContent>
      <ConfirmDialog
        open={!!confirmCancel}
        title={uiText("取消这个任务？")}
        description={uiMessage(
          confirmCancel?.queueType === "send"
            ? "取消后这条排队中的邮件会被丢弃，无法再重试；已投递或正在投递的任务不受影响。"
            : "取消后这条通知会被删除，不会再发送。"
        )}
        confirmText="取消任务"
        destructive
        pending={cancel.isPending}
        onOpenChange={(open) => {
          if (!open) setConfirmCancel(null)
        }}
        onConfirm={() => {
          if (confirmCancel) cancel.mutate(confirmCancel)
        }}
      />
    </Card>
  )
}

function SystemSettingsSection({
  settings,
  domains,
}: {
  settings?: SystemSettings
  domains: Domain[]
}) {
  useUiLanguage()

  const me = useMe()
  const user = me.data?.user
  const qc = useQueryClient()
  const { toast } = useToast()
  const canSettingsView = hasPermission(user, "admin.settings.view")
  const canUpdateSettings = hasPermission(user, "admin.settings.update")
  // Invite codes and the Linux.do registration group are restricted to real super
  // administrators server-side, because both can grant permission groups. Gating on
  // identity rather than a permission keeps the UI from offering actions that always
  // return 403.
  const isSuperAdmin = user?.role === "admin"
  const canTestSMTP = hasPermission(user, "admin.settings.test_smtp")
  const canViewTemplates = hasPermission(user, "admin.templates.view")
  const canUpdateTemplates = hasPermission(user, "admin.templates.update")
  const canResetTemplates = hasPermission(user, "admin.templates.reset")
  const [settingsTab, setSettingsTab] = React.useState<
    | "base"
    | "smtp"
    | "storage"
    | "mail"
    | "telegram"
    | "externalImap"
    | "templates"
    | "security"
    | "about"
  >("base")
  // 模板查询只在「模板」标签激活时启用；切走后 TanStack 缓存仍保留数据，
  // 隐藏挂载的 MailTemplatesPanel 继续拿到原 props，不会丢未保存编辑。
  const templates = useQuery({
    queryKey: ["admin", "mail-templates"],
    queryFn: api.mailTemplates,
    enabled: canViewTemplates && settingsTab === "templates",
  })
  // 有未保存修改时待确认切换的目标标签（替代原生 window.confirm）。
  const [pendingSettingsTab, setPendingSettingsTab] = React.useState<typeof settingsTab | null>(
    null
  )
  const isPageVisible = usePageVisible(() => {
    if (settingsTab !== "storage") return
    void qc.refetchQueries({ queryKey: ["admin", "maildir-sync", "health"], type: "active" })
  })
  const maildirHealth = useQuery({
    queryKey: ["admin", "maildir-sync", "health"],
    queryFn: api.maildirSyncHealth,
    enabled: canSettingsView && settingsTab === "storage",
    refetchInterval: (query) => (isPageVisible && query.state.data?.running ? 2000 : false),
  })
  const [smtpRequireTls, setSmtpRequireTls] = React.useState(false)
  const [allowInsecureHttp, setAllowInsecureHttp] = React.useState(true)
  const [openRegistration, setOpenRegistration] = React.useState(false)
  const [inviteRegistrationEnabled, setInviteRegistrationEnabled] = React.useState(false)
  const [twoFactorEnabled, setTwoFactorEnabled] = React.useState(false)
  const [turnstileEnabled, setTurnstileEnabled] = React.useState(false)
  const [linuxDoSSOEnabled, setLinuxDoSSOEnabled] = React.useState(false)
  const [linuxDoRegistrationEnabled, setLinuxDoRegistrationEnabled] = React.useState(false)
  const [linuxDoRegistrationGroupIds, setLinuxDoRegistrationGroupIds] = React.useState<string[]>([])
  // 后端允许 admin.permission_groups.view 或 admin.users.view 读分组列表；
  // 以前拿「Linux.do 注册开关」当权限门，只有 admin.settings.view 的委派账号
  // 一进设置页就会打出一条必然 403 的请求。
  const settingsPermissionGroups = useQuery({
    queryKey: ["admin", "permission-groups"],
    queryFn: api.permissionGroups,
    enabled:
      settingsTab === "security" &&
      isSuperAdmin &&
      linuxDoRegistrationEnabled &&
      (isSuperAdmin ||
        hasPermission(user, "admin.permission_groups.view") ||
        hasPermission(user, "admin.users.view")),
  })
  const [catchAllEnabled, setCatchAllEnabled] = React.useState(false)
  const [mailAutoRefresh, setMailAutoRefresh] = React.useState(true)
  const [userMailboxApplyEnabled, setUserMailboxApplyEnabled] = React.useState(false)
  const [userMailboxDomainIds, setUserMailboxDomainIds] = React.useState<string[]>([])
  const [externalImapEnabled, setExternalImapEnabled] = React.useState(false)
  const [externalImapAllowPrivateHosts, setExternalImapAllowPrivateHosts] = React.useState(false)
  const [mailTranslateEnabled, setMailTranslateEnabled] = React.useState(true)
  const [mailTranslateAuto, setMailTranslateAuto] = React.useState(false)
  const [telegramTranslateEnabled, setTelegramTranslateEnabled] = React.useState(true)
  const [translateProvider, setTranslateProvider] = React.useState("builtin")
  const [translateAiThinking, setTranslateAiThinking] =
    React.useState<SystemSettings["translateAiThinking"]>("default")
  const [telegramMiniAppEnabled, setTelegramMiniAppEnabled] = React.useState(true)
  const [telegramSummaryEnabled, setTelegramSummaryEnabled] = React.useState(false)
  const [summaryAiThinking, setSummaryAiThinking] =
    React.useState<SystemSettings["summaryAiThinking"]>("off")
  const faviconInput = React.useRef<HTMLInputElement>(null)
  const refreshFavicon = React.useCallback(() => {
    const icon = document.querySelector<HTMLLinkElement>('link[rel="icon"]')
    if (icon) icon.href = `/api/favicon.ico?v=${Date.now()}`
  }, [])
  const faviconUpload = useMutation({
    mutationFn: api.uploadFavicon,
    onSuccess: () => {
      refreshFavicon()
      toast({ title: uiText("网站图标已更新") })
    },
    onError: (error) => toast({ title: uiText("图标上传失败"), description: errorMessage(error) }),
  })
  const faviconDelete = useMutation({
    mutationFn: api.deleteFavicon,
    onSuccess: () => {
      refreshFavicon()
      toast({ title: uiText("网站图标已移除") })
    },
    onError: (error) => toast({ title: uiText("移除图标失败"), description: errorMessage(error) }),
  })
  const logoPack = useQuery({
    queryKey: ["admin", "sender-logo-pack"],
    queryFn: api.senderLogoPack,
    enabled: canSettingsView && settingsTab === "base",
  })
  const [logoPackConfirmOpen, setLogoPackConfirmOpen] = React.useState(false)
  const [faviconDeleteConfirmOpen, setFaviconDeleteConfirmOpen] = React.useState(false)
  const logoPackUpdate = useMutation({
    mutationFn: api.updateSenderLogoPack,
    onSuccess: (result) => {
      qc.invalidateQueries({ queryKey: ["admin", "sender-logo-pack"] })
      toast({
        title: uiText("品牌图标库已更新"),
        description: uiText("{0} · {1} 个文件 · {2} · {3}s", [
          result.version,
          result.files,
          formatBytes(result.bytes),
          (result.durationMs / 1000).toFixed(1),
        ]),
      })
    },
    onError: (error) =>
      toast({ title: uiText("图标库更新失败"), description: errorMessage(error) }),
  })
  const applySettingsState = React.useCallback((value?: SystemSettings) => {
    if (!value) return
    setSmtpRequireTls(value.smtpRequireTls)
    setAllowInsecureHttp(value.allowInsecureHttp)
    setOpenRegistration(value.openRegistration)
    setInviteRegistrationEnabled(value.inviteRegistrationEnabled)
    setTwoFactorEnabled(value.twoFactorEnabled)
    setTurnstileEnabled(value.turnstileEnabled)
    setLinuxDoSSOEnabled(value.linuxDoSSOEnabled)
    setLinuxDoRegistrationEnabled(value.linuxDoRegistrationEnabled)
    setLinuxDoRegistrationGroupIds(value.linuxDoRegistrationGroupIds || [])
    setCatchAllEnabled(value.catchAllEnabled)
    setMailAutoRefresh(value.mailAutoRefresh)
    setUserMailboxApplyEnabled(value.userMailboxApplyEnabled)
    setUserMailboxDomainIds(value.userMailboxDomainIds || [])
    setExternalImapEnabled(value.externalImapEnabled)
    setExternalImapAllowPrivateHosts(value.externalImapAllowPrivateHosts)
    setMailTranslateEnabled(value.mailTranslateEnabled)
    setMailTranslateAuto(value.mailTranslateAuto ?? false)
    setTelegramTranslateEnabled(value.telegramTranslateEnabled)
    setTranslateProvider(value.translateProvider || "builtin")
    setTranslateAiThinking(value.translateAiThinking || "default")
    setTelegramMiniAppEnabled(value.telegramMiniAppEnabled ?? true)
    setTelegramSummaryEnabled(value.telegramSummaryEnabled ?? false)
    setSummaryAiThinking(value.summaryAiThinking || "off")
  }, [])
  React.useEffect(() => {
    applySettingsState(settings)
  }, [applySettingsState, settings])
  // 测试发送要读「屏幕上这份未保存的 SMTP 配置」，字段是非受控的，只能从表单里取。
  const settingsFormRef = React.useRef<HTMLFormElement>(null)
  const save = useMutation({
    // 整份 payload 会带上未挂载标签页的字段（用 settings 回退）。保存前重新读
    // 一次服务端快照，用最新值回填这些字段；否则页面打开时的旧配置会把另一个
    // 管理员刚保存的 SMTP/注册开关静默改回去，而响应仍是「系统设置已保存」。
    mutationFn: async (form: FormData) => {
      let base = settings
      try {
        base = await qc.fetchQuery({
          queryKey: ["admin", "settings"],
          queryFn: api.systemSettings,
          staleTime: 0,
        })
      } catch {
        // 读不到就沿用当前快照；保存请求自己会报错，不要在这里吞掉编辑内容。
      }
      return api.updateSystemSettings({
        publicHostname: fieldValue(form, "publicHostname", base?.publicHostname || ""),
        publicBaseUrl: fieldValue(form, "publicBaseUrl", base?.publicBaseUrl || ""),
        siteTitle: fieldValue(form, "siteTitle", base?.siteTitle || DEFAULT_SITE_TITLE),
        smtpHost: fieldValue(form, "smtpHost", base?.smtpHost || ""),
        smtpPort: fieldValue(form, "smtpPort", base?.smtpPort || "25"),
        smtpUsername: fieldValue(form, "smtpUsername", base?.smtpUsername || ""),
        smtpPassword: fieldValue(form, "smtpPassword", ""),
        smtpRequireTls,
        maildirRoot: fieldValue(form, "maildirRoot", base?.maildirRoot || ""),
        maildirScanSeconds: fieldNumber(form, "maildirScanSeconds", base?.maildirScanSeconds || 5),
        sessionTtlHours: fieldNumber(form, "sessionTtlHours", base?.sessionTtlHours || 168),
        allowInsecureHttp,
        openRegistration,
        inviteRegistrationEnabled,
        twoFactorEnabled,
        turnstileEnabled,
        turnstileSiteKey: fieldValue(form, "turnstileSiteKey", base?.turnstileSiteKey || ""),
        turnstileSecretKey: fieldValue(form, "turnstileSecretKey", ""),
        linuxDoSSOEnabled,
        linuxDoRegistrationEnabled,
        linuxDoRegistrationGroupIds,
        linuxDoClientId: fieldValue(form, "linuxDoClientId", base?.linuxDoClientId || ""),
        linuxDoClientSecret: fieldValue(form, "linuxDoClientSecret", ""),
        catchAllEnabled,
        mailAutoRefresh,
        mailRefreshSeconds: fieldNumber(form, "mailRefreshSeconds", base?.mailRefreshSeconds || 30),
        userMailboxApplyEnabled,
        userMailboxDomainIds,
        reservedMailboxPrefixes: fieldValue(
          form,
          "reservedMailboxPrefixes",
          base?.reservedMailboxPrefixes || ""
        ),
        externalImapEnabled,
        externalImapSecretKey: fieldValue(form, "externalImapSecretKey", ""),
        externalImapSyncSeconds: fieldNumber(
          form,
          "externalImapSyncSeconds",
          base?.externalImapSyncSeconds || 300
        ),
        externalImapAllowPrivateHosts,
        externalImapGmailClientId: fieldValue(
          form,
          "externalImapGmailClientId",
          base?.externalImapGmailClientId || ""
        ),
        externalImapGmailClientSecret: fieldValue(form, "externalImapGmailClientSecret", ""),
        externalImapOutlookClientId: fieldValue(
          form,
          "externalImapOutlookClientId",
          base?.externalImapOutlookClientId || ""
        ),
        externalImapOutlookClientSecret: fieldValue(form, "externalImapOutlookClientSecret", ""),
        mailTranslateEnabled,
        mailTranslateAuto,
        telegramTranslateEnabled,
        translateProvider,
        translateAiBaseUrl: fieldValue(form, "translateAiBaseUrl", base?.translateAiBaseUrl || ""),
        translateAiKey: fieldValue(form, "translateAiKey", ""),
        translateAiModel: fieldValue(form, "translateAiModel", base?.translateAiModel || ""),
        translateAiPrompt: fieldValue(form, "translateAiPrompt", base?.translateAiPrompt || ""),
        translateAiThinking,
        telegramMiniAppEnabled,
        telegramSummaryEnabled,
        summaryAiBaseUrl: fieldValue(form, "summaryAiBaseUrl", base?.summaryAiBaseUrl || ""),
        summaryAiKey: fieldValue(form, "summaryAiKey", ""),
        summaryAiModel: fieldValue(form, "summaryAiModel", base?.summaryAiModel || ""),
        summaryAiThinking,
        clearSecrets: form.getAll("clearSecrets").map(String),
      })
    },
    onSuccess: () => {
      qc.invalidateQueries({ queryKey: ["admin", "settings"] })
      qc.invalidateQueries({ queryKey: ["admin", "maildir-sync", "health"] })
      qc.invalidateQueries({ queryKey: ["dns-records"] })
      qc.invalidateQueries({ queryKey: ["public-settings"] })
      toast({ title: uiText("系统设置已保存") })
    },
    onError: (e) => {
      // 保存失败时开关停留在未持久化的位置会被当成「已生效」。回滚到当前
      // 服务端快照（不用 invalidate：那会重挂表单、丢掉其它标签的未保存编辑）。
      applySettingsState(settings)
      toast({ title: uiText("保存失败"), description: errorMessage(e) })
    },
  })
  const formKey = settings
    ? [
        settings.publicHostname,
        settings.publicBaseUrl,
        settings.siteTitle,
        settings.smtpHost,
        settings.smtpPort,
        settings.smtpUsername,
        settings.smtpPasswordSet,
        settings.smtpRequireTls,
        settings.maildirRoot,
        settings.maildirScanSeconds,
        settings.sessionTtlHours,
        settings.allowInsecureHttp,
        settings.openRegistration,
        settings.inviteRegistrationEnabled,
        settings.twoFactorEnabled,
        settings.turnstileEnabled,
        settings.turnstileSiteKey,
        settings.turnstileSecretSet,
        settings.linuxDoSSOEnabled,
        settings.linuxDoRegistrationEnabled,
        settings.linuxDoRegistrationGroupIds,
        settings.linuxDoClientId,
        settings.linuxDoClientSecretSet,
        settings.linuxDoCallbackUrl,
        settings.catchAllEnabled,
        settings.mailAutoRefresh,
        settings.mailRefreshSeconds,
        settings.userMailboxApplyEnabled,
        (settings.userMailboxDomainIds || []).join(","),
        settings.reservedMailboxPrefixes,
        settings.externalImapEnabled,
        settings.externalImapSecretSet,
        settings.externalImapSyncSeconds,
        settings.externalImapAllowPrivateHosts,
        settings.externalImapGmailClientId,
        settings.externalImapGmailClientSecretSet,
        settings.externalImapOutlookClientId,
        settings.externalImapOutlookClientSecretSet,
        settings.mailTranslateEnabled,
        settings.mailTranslateAuto,
        settings.telegramTranslateEnabled,
        settings.translateProvider,
        settings.translateAiBaseUrl,
        settings.translateAiKeySet,
        settings.translateAiModel,
        settings.translateAiPrompt,
        settings.translateAiThinking,
        settings.telegramMiniAppEnabled,
        settings.telegramSummaryEnabled,
        settings.summaryAiBaseUrl,
        settings.summaryAiKeySet,
        settings.summaryAiModel,
        settings.summaryAiThinking,
      ].join("|")
    : "loading"
  const tabs = React.useMemo<{ key: typeof settingsTab; label: string }[]>(
    () => [
      ...(canSettingsView
        ? [
            { key: "base" as const, label: "基础" },
            { key: "smtp" as const, label: "SMTP" },
            { key: "storage" as const, label: "存储" },
            { key: "mail" as const, label: "邮件" },
            { key: "telegram" as const, label: "Telegram" },
            { key: "externalImap" as const, label: "外部 IMAP" },
          ]
        : []),
      ...(canViewTemplates ? [{ key: "templates" as const, label: "模板" }] : []),
      ...(canSettingsView ? [{ key: "security" as const, label: "安全" }] : []),
      { key: "about", label: "关于" },
    ],
    [canSettingsView, canViewTemplates]
  )
  React.useEffect(() => {
    if (tabs.some((tab) => tab.key === settingsTab)) return
    setSettingsTab(tabs[0]?.key || "about")
  }, [settingsTab, tabs])
  return (
    <form
      ref={settingsFormRef}
      onSubmit={(event) => {
        event.preventDefault()
        if (!canUpdateSettings || save.isPending) return
        const form = new FormData(event.currentTarget)
        const problem = numericSettingProblem(form)
        if (problem) {
          toast({ title: uiText("设置未保存"), description: problem })
          return
        }
        save.mutate(form)
      }}
      className="space-y-6"
    >
      <div className="flex flex-nowrap items-center gap-1 overflow-x-auto rounded-lg border border-border/70 bg-muted/40 p-1">
        {tabs.map((tab) => (
          <Button
            key={tab.key}
            type="button"
            variant={settingsTab === tab.key ? "default" : "ghost"}
            className={cn(
              "shrink-0 whitespace-nowrap",
              settingsTab !== tab.key && "text-muted-foreground hover:text-foreground"
            )}
            aria-pressed={settingsTab === tab.key}
            size="sm"
            onClick={(event) => {
              // 每个标签是独立挂载的：切走会卸载输入框，保存时回退成旧值。
              // 有未保存修改时先明确确认，避免「保存成功」却写回旧设置。
              // 只比较当前可见控件与首次渲染值的差异，Radix 隐藏 input 在
              // 挂载/同步时触发的 change 不算用户编辑。
              const form = event.currentTarget.form
              if (form && formHasUnsavedChanges(form)) {
                setPendingSettingsTab(tab.key)
                return
              }
              setSettingsTab(tab.key)
            }}
          >
            {uiText(tab.label)}
          </Button>
        ))}
        <ConfirmDialog
          open={pendingSettingsTab !== null}
          title={uiText("当前标签有未保存的修改，切换会丢弃这些修改，继续？")}
          confirmText="丢弃并切换"
          destructive
          onOpenChange={(nextOpen) => {
            if (!nextOpen) setPendingSettingsTab(null)
          }}
          onConfirm={() => {
            if (pendingSettingsTab) setSettingsTab(pendingSettingsTab)
            setPendingSettingsTab(null)
          }}
        />
      </div>

      {/* 设置字段仍随快照重挂载，避免未控输入框停在上一次的值；模板面板放到这个
          容器外面，否则保存设置触发的重挂载会把未保存的模板正文静默丢掉。 */}
      <div key={formKey} className="space-y-6">
        {settingsTab === "base" && (
          <div className="space-y-6">
            <Card>
              <CardHeader>
                <CardTitle>{uiText("站点信息")}</CardTitle>
              </CardHeader>
              <CardContent className="grid gap-4 md:grid-cols-2">
                <Field
                  name="siteTitle"
                  label={uiText("网站标题")}
                  defaultValue={settings?.siteTitle || DEFAULT_SITE_TITLE}
                  maxLength={80}
                />
                <Field
                  name="publicHostname"
                  label={uiText("公网主机名")}
                  defaultValue={settings?.publicHostname || ""}
                  placeholder="mail.example.com"
                />
                <Field
                  name="publicBaseUrl"
                  label={uiText("访问地址")}
                  defaultValue={settings?.publicBaseUrl || ""}
                  placeholder="https://mail.example.com"
                  required={false}
                />
              </CardContent>
            </Card>
            <Card>
              <CardHeader>
                <CardTitle>{uiText("运行参数")}</CardTitle>
              </CardHeader>
              <CardContent className="grid gap-4 md:grid-cols-2">
                <Field
                  name="sessionTtlHours"
                  label={uiText("登录有效期小时")}
                  type="number"
                  min={1}
                  max={8760}
                  step={1}
                  defaultValue={String(settings?.sessionTtlHours || 168)}
                />
                <Field
                  name="maildirScanSeconds"
                  label={uiText("Maildir 扫描秒数")}
                  type="number"
                  min={1}
                  max={86400}
                  defaultValue={String(settings?.maildirScanSeconds || 5)}
                />
                <SwitchRow
                  label={uiText("允许 HTTP 调试")}
                  description={uiText("允许通过 HTTP 访问站点，仅用于本地调试。")}
                  checked={allowInsecureHttp}
                  onCheckedChange={setAllowInsecureHttp}
                  className="md:col-span-2"
                />
              </CardContent>
            </Card>
            <Card>
              <CardHeader>
                <CardTitle>{uiText("品牌图标库")}</CardTitle>
              </CardHeader>
              <CardContent className="space-y-3">
                <p className="text-sm text-muted-foreground">
                  {logoPack.data?.installed
                    ? uiText("当前 {0}，{1} 个文件，{2}，更新于 {3}", [
                        logoPack.data.installed.version,
                        logoPack.data.installed.files,
                        formatBytes(logoPack.data.installed.bytes),
                        formatDateTime(logoPack.data.installed.appliedAt),
                      ])
                    : logoPack.data
                      ? uiText("目录内 {0} 个文件，尚未记录版本", [logoPack.data.files])
                      : uiText("正在读取图标库状态...")}
                </p>
                {logoPack.error ? (
                  <p className="text-sm text-destructive">{errorMessage(logoPack.error)}</p>
                ) : null}
                {canUpdateSettings && (
                  <div className="flex flex-wrap items-center gap-2">
                    <Button
                      type="button"
                      variant="outline"
                      disabled={logoPackUpdate.isPending}
                      onClick={() => setLogoPackConfirmOpen(true)}
                    >
                      <Download
                        className={cn("h-4 w-4", logoPackUpdate.isPending && "animate-pulse")}
                      />
                      {logoPackUpdate.isPending
                        ? uiText("正在下载并解压...")
                        : uiText("从 GitHub 下载并应用")}
                    </Button>
                    <ConfirmDialog
                      open={logoPackConfirmOpen}
                      title={uiText("下载并应用图标包？")}
                      description={uiText(
                        "将覆盖同名图标，并删除新包中不存在的旧图标，此操作无法撤销。"
                      )}
                      confirmText={uiText("下载并应用")}
                      destructive
                      pending={logoPackUpdate.isPending}
                      onOpenChange={setLogoPackConfirmOpen}
                      onConfirm={() => {
                        setLogoPackConfirmOpen(false)
                        logoPackUpdate.mutate()
                      }}
                    />
                  </div>
                )}
              </CardContent>
            </Card>
            {canUpdateSettings && (
              <Card>
                <CardHeader>
                  <CardTitle>{uiText("网站图标")}</CardTitle>
                </CardHeader>
                <CardContent>
                  <div className="flex flex-wrap items-center gap-2">
                    <Input
                      ref={faviconInput}
                      type="file"
                      accept=".ico,image/x-icon,image/vnd.microsoft.icon"
                      className="hidden"
                      aria-label={uiText("选择 ICO 文件")}
                      onChange={(event) => {
                        const file = event.currentTarget.files?.[0]
                        if (file) faviconUpload.mutate(file)
                        event.currentTarget.value = ""
                      }}
                    />
                    <Button
                      type="button"
                      variant="outline"
                      disabled={faviconUpload.isPending || faviconDelete.isPending}
                      onClick={() => faviconInput.current?.click()}
                    >
                      <Upload className="h-4 w-4" />
                      {uiText(faviconUpload.isPending ? "正在上传..." : "上传 ICO")}
                    </Button>
                    <Button
                      type="button"
                      variant="outline"
                      size="icon"
                      className={cn("h-9 w-9", destructiveOutlineClass)}
                      aria-label={uiText("移除网站图标")}
                      title={uiText("移除网站图标")}
                      disabled={faviconUpload.isPending || faviconDelete.isPending}
                      onClick={() => setFaviconDeleteConfirmOpen(true)}
                    >
                      <Trash2 className="h-4 w-4" />
                    </Button>
                    <ConfirmDialog
                      open={faviconDeleteConfirmOpen}
                      title={uiText("移除网站图标？")}
                      description={uiText("移除后将恢复为默认图标。")}
                      confirmText={uiText("移除")}
                      destructive
                      pending={faviconDelete.isPending}
                      onOpenChange={setFaviconDeleteConfirmOpen}
                      onConfirm={() => {
                        setFaviconDeleteConfirmOpen(false)
                        faviconDelete.mutate()
                      }}
                    />
                  </div>
                </CardContent>
              </Card>
            )}
          </div>
        )}

        {settingsTab === "smtp" && (
          <div className="space-y-6">
            <Card>
              <CardHeader>
                <div className="flex items-center justify-between gap-3">
                  <CardTitle>{uiText("发信服务器")}</CardTitle>
                  {canTestSMTP && (
                    <TestSMTPDialog
                      disabled={!settings}
                      overrides={() =>
                        smtpTestOverrides(settingsFormRef.current, settings, smtpRequireTls)
                      }
                    />
                  )}
                </div>
              </CardHeader>
              <CardContent className="space-y-4">
                <div className="rounded-lg border border-border/70 bg-muted/30 p-4 text-sm text-muted-foreground">
                  <div className="font-medium text-foreground">
                    {uiText("当前默认：内置 Postfix")}
                  </div>
                  <div>
                    {uiText(
                      "Host 填 127.0.0.1、端口 25、用户名/密码留空、强制 TLS 关闭。这里的“强制 TLS”仅用于外部 SMTP 中继（587 STARTTLS 或 465 TLS）。"
                    )}
                  </div>
                </div>
                <div className="grid gap-4 md:grid-cols-2">
                  <Field
                    name="smtpHost"
                    label={uiText("发信主机")}
                    defaultValue={settings?.smtpHost || ""}
                    placeholder="127.0.0.1"
                    maxLength={253}
                    required={false}
                  />
                  <Field
                    name="smtpPort"
                    label={uiText("发信端口")}
                    type="number"
                    min={1}
                    max={65535}
                    step={1}
                    defaultValue={settings?.smtpPort || "25"}
                  />
                </div>
              </CardContent>
            </Card>
            <Card>
              <CardHeader>
                <CardTitle>{uiText("中继认证")}</CardTitle>
              </CardHeader>
              <CardContent className="space-y-4">
                <div className="grid gap-4 md:grid-cols-2">
                  <Field
                    name="smtpUsername"
                    label={uiText("中继用户名（内置 Postfix 留空）")}
                    defaultValue={settings?.smtpUsername || ""}
                    autoComplete="off"
                    required={false}
                  />
                  <SecretField
                    name="smtpPassword"
                    autoComplete="new-password"
                    isSet={settings?.smtpPasswordSet}
                    hint={settings?.smtpPasswordHint}
                    label={
                      settings?.smtpPasswordSet
                        ? uiText("中继密码")
                        : uiText("中继密码（内置 Postfix 留空）")
                    }
                    type="password"
                    required={false}
                  />
                  <SwitchRow
                    label={uiText("外部中继强制 TLS")}
                    description={uiText("外部中继使用 STARTTLS（587）或 TLS（465）。")}
                    checked={smtpRequireTls}
                    onCheckedChange={setSmtpRequireTls}
                    className="md:col-span-2"
                  />
                </div>
              </CardContent>
            </Card>
          </div>
        )}

        {settingsTab === "storage" && (
          <div className="space-y-6">
            <Card>
              <CardHeader>
                <CardTitle>{uiText("存储设置")}</CardTitle>
              </CardHeader>
              <CardContent>
                <div className="rounded-lg bg-muted/30 p-4">
                  <Field
                    name="maildirRoot"
                    label={uiText("Maildir 根目录")}
                    defaultValue={settings?.maildirRoot || ""}
                    required={false}
                  />
                </div>
              </CardContent>
            </Card>
            <MaildirSyncHealthCard
              health={maildirHealth.data}
              loading={maildirHealth.isLoading}
              error={maildirHealth.error}
              onRefresh={() => maildirHealth.refetch()}
              refreshing={maildirHealth.isFetching}
              fallbackRoot={settings?.maildirRoot || ""}
            />
          </div>
        )}

        {settingsTab === "mail" && (
          <div className="space-y-6">
            <Card>
              <CardHeader>
                <CardTitle>{uiText("收件设置")}</CardTitle>
              </CardHeader>
              <CardContent className="space-y-3">
                <SwitchRow
                  label={uiText("无人收件")}
                  description={uiText("发往本域不存在地址的邮件仍会收下，不直接退信。")}
                  checked={catchAllEnabled}
                  onCheckedChange={setCatchAllEnabled}
                />
                <Separator className="my-2" />
                <SwitchRow
                  label={uiText("用户自助申请邮箱")}
                  description={uiText("允许用户在自己可用的域名下创建邮箱。")}
                  checked={userMailboxApplyEnabled}
                  onCheckedChange={setUserMailboxApplyEnabled}
                />
                {userMailboxApplyEnabled && (
                  <div className="space-y-5 rounded-lg bg-muted/30 p-4">
                    <div className="space-y-3">
                      <Label>{uiText("开放域名")}</Label>
                      <div className="grid gap-2 md:grid-cols-2">
                        {domains.map((domain) => {
                          const checked = userMailboxDomainIds.includes(domain.id)
                          const disabled = domain.status !== "active"
                          return (
                            <label
                              key={domain.id}
                              className={cn(
                                "flex min-h-11 items-center gap-3 rounded-lg border border-border/70 bg-muted/20 px-3 py-2 transition-colors",
                                disabled ? "cursor-not-allowed opacity-50" : "hover:bg-muted/40"
                              )}
                            >
                              <Checkbox
                                checked={checked}
                                disabled={disabled}
                                onCheckedChange={(value) =>
                                  setUserMailboxDomainIds((items) =>
                                    value === true
                                      ? Array.from(new Set([...items, domain.id]))
                                      : items.filter((id) => id !== domain.id)
                                  )
                                }
                              />
                              <span className="text-sm font-medium">{domain.name}</span>
                            </label>
                          )
                        })}
                      </div>
                      {domains.length === 0 && <Empty text={uiText("暂无域名")} />}
                    </div>
                    <div className="space-y-2">
                      <Label>{uiText("禁止前缀")}</Label>
                      <Textarea
                        name="reservedMailboxPrefixes"
                        defaultValue={settings?.reservedMailboxPrefixes || ""}
                        className="min-h-28 font-mono text-sm"
                      />
                    </div>
                  </div>
                )}
              </CardContent>
            </Card>
            <Card>
              <CardHeader>
                <CardTitle>{uiText("列表刷新")}</CardTitle>
              </CardHeader>
              <CardContent className="space-y-3">
                <SwitchRow
                  label={uiText("自动刷新")}
                  description={uiText("邮件列表按设定间隔自动刷新。")}
                  checked={mailAutoRefresh}
                  onCheckedChange={setMailAutoRefresh}
                />
                {mailAutoRefresh && (
                  <div className="rounded-lg bg-muted/30 p-4">
                    <Field
                      name="mailRefreshSeconds"
                      label={uiText("刷新间隔秒数")}
                      type="number"
                      min={5}
                      max={3600}
                      defaultValue={String(settings?.mailRefreshSeconds || 30)}
                    />
                  </div>
                )}
              </CardContent>
            </Card>
            <Card>
              <CardHeader>
                <CardTitle>{uiText("邮件翻译")}</CardTitle>
              </CardHeader>
              <CardContent className="space-y-3">
                <SwitchRow
                  label={uiText("启用邮件翻译")}
                  description={uiText("在邮件详情中提供翻译入口。")}
                  checked={mailTranslateEnabled}
                  onCheckedChange={setMailTranslateEnabled}
                />
                {mailTranslateEnabled && (
                  <div className="space-y-5 rounded-lg bg-muted/30 p-4">
                    <SwitchRow
                      bare
                      label={uiText("外文邮件自动翻译")}
                      description={uiText("打开邮件详情时自动翻译为界面语言；默认关闭。")}
                      checked={mailTranslateAuto}
                      onCheckedChange={setMailTranslateAuto}
                    />
                    <SelectField
                      label="翻译引擎"
                      value={translateProvider}
                      onValueChange={setTranslateProvider}
                      items={[
                        ["builtin", "内置免费接口（无需配置）"],
                        ["ai", "AI 翻译（OpenAI 兼容接口）"],
                      ]}
                    />
                    {translateProvider === "ai" && (
                      <div className="space-y-5">
                        <Field
                          name="translateAiBaseUrl"
                          label="AI 接口地址"
                          placeholder="https://api.openai.com/v1"
                          defaultValue={settings?.translateAiBaseUrl || ""}
                          required={false}
                        />
                        <SecretField
                          name="translateAiKey"
                          label="AI API Key"
                          isSet={settings?.translateAiKeySet}
                          hint={settings?.translateAiKeyHint}
                          type="password"
                        />
                        <Field
                          name="translateAiModel"
                          label="模型名"
                          placeholder="gpt-4o-mini"
                          defaultValue={settings?.translateAiModel || ""}
                          required={false}
                        />
                        <SelectField
                          label="思考模式"
                          value={translateAiThinking}
                          onValueChange={(value) =>
                            setTranslateAiThinking(value as SystemSettings["translateAiThinking"])
                          }
                          items={[
                            ["default", "接口默认"],
                            ["on", "开启思考"],
                            ["off", "关闭思考"],
                          ]}
                        />
                        <div className="space-y-2">
                          <Label>{uiText("翻译提示词")}</Label>
                          <Textarea
                            name="translateAiPrompt"
                            defaultValue={settings?.translateAiPrompt || ""}
                            placeholder={uiText("留空使用默认提示词")}
                            className="min-h-28 font-mono text-sm"
                          />
                        </div>
                      </div>
                    )}
                    <div className="flex flex-wrap items-center justify-between gap-2">
                      <p className="text-sm text-muted-foreground">
                        {uiText(
                          "内置引擎走公共免费接口，可能限流；AI 引擎用自己的模型，质量与速度更稳。AI 未配置好时会自动退回内置引擎。"
                        )}
                      </p>
                      <TestTranslateButton
                        disabled={!settings}
                        overrides={() =>
                          translateTestOverrides(
                            settingsFormRef.current,
                            settings,
                            translateProvider,
                            translateAiThinking
                          )
                        }
                      />
                    </div>
                  </div>
                )}
              </CardContent>
            </Card>
          </div>
        )}

        {settingsTab === "telegram" && (
          <div className="space-y-6">
            <Card>
              <CardHeader>
                <CardTitle>{uiText("Telegram Mini App")}</CardTitle>
              </CardHeader>
              <CardContent className="space-y-3">
                <SwitchRow
                  label={uiText("启用 Mini App")}
                  description={uiText(
                    "关闭后 /tg 不再接受 initData 换会话，机器人菜单按钮也退回默认；已登录的普通网页会话不受影响。"
                  )}
                  checked={telegramMiniAppEnabled}
                  onCheckedChange={setTelegramMiniAppEnabled}
                />
                <p className="text-sm leading-relaxed text-muted-foreground">
                  {uiText(
                    "启用前需要在 BotFather 里为机器人配置 Mini App 域名（例如 mail.example.com），否则 Telegram 会拒绝打开 /tg。"
                  )}
                </p>
              </CardContent>
            </Card>

            <Card>
              <CardHeader>
                <CardTitle>{uiText("推送翻译")}</CardTitle>
              </CardHeader>
              <CardContent className="space-y-3">
                <SwitchRow
                  label={uiText("Telegram 推送自动翻译")}
                  description={uiText(
                    "推送到 Telegram 的通知自动翻译。需先在「邮件」页开启「启用邮件翻译」。"
                  )}
                  checked={telegramTranslateEnabled}
                  onCheckedChange={setTelegramTranslateEnabled}
                />
              </CardContent>
            </Card>

            <Card>
              <CardHeader>
                <CardTitle>{uiText("AI 摘要")}</CardTitle>
              </CardHeader>
              <CardContent className="space-y-4">
                <SwitchRow
                  label={uiText("启用推送摘要")}
                  description={uiText(
                    "在 Telegram 推送卡片上显示「摘要」按钮。摘要使用下面这套独立的 AI 配置，与邮件翻译互不影响。"
                  )}
                  checked={telegramSummaryEnabled}
                  onCheckedChange={setTelegramSummaryEnabled}
                />
                {telegramSummaryEnabled && (
                  <div className="space-y-5 rounded-lg bg-muted/30 p-4">
                    <Field
                      name="summaryAiBaseUrl"
                      label="摘要 AI 接口地址"
                      placeholder="https://api.openai.com/v1"
                      defaultValue={settings?.summaryAiBaseUrl || ""}
                      required={false}
                    />
                    <SecretField
                      name="summaryAiKey"
                      label="摘要 API Key"
                      isSet={settings?.summaryAiKeySet}
                      hint={settings?.summaryAiKeyHint}
                      type="password"
                    />
                    <Field
                      name="summaryAiModel"
                      label="摘要模型名"
                      placeholder="gpt-4o-mini"
                      defaultValue={settings?.summaryAiModel || ""}
                      required={false}
                    />
                    <SelectField
                      label="思考模式"
                      value={summaryAiThinking}
                      onValueChange={(value) =>
                        setSummaryAiThinking(value as SystemSettings["summaryAiThinking"])
                      }
                      items={[
                        ["default", "接口默认"],
                        ["on", "开启思考"],
                        ["off", "关闭思考"],
                      ]}
                    />
                    <p className="text-sm text-muted-foreground">
                      {uiText(
                        "接口地址留空时使用默认 OpenAI 兼容端点；摘要只取正文前 6000 字，输出 2-4 行中文要点。"
                      )}
                    </p>
                  </div>
                )}
              </CardContent>
            </Card>
          </div>
        )}

        {settingsTab === "externalImap" && (
          <div className="space-y-6">
            <Card>
              <CardHeader>
                <CardTitle>{uiText("接入开关")}</CardTitle>
              </CardHeader>
              <CardContent className="space-y-3">
                <SwitchRow
                  label={uiText("启用外部 IMAP")}
                  description={uiText(
                    "允许用户接入外部邮箱；关闭后用户端隐藏入口，相关后端接口也会返回禁用。"
                  )}
                  checked={externalImapEnabled}
                  onCheckedChange={setExternalImapEnabled}
                />
              </CardContent>
            </Card>
            {externalImapEnabled && (
              <>
                <Card>
                  <CardHeader>
                    <CardTitle>{uiText("同步与加密")}</CardTitle>
                  </CardHeader>
                  <CardContent className="space-y-4">
                    <div className="grid gap-4 md:grid-cols-2">
                      <SecretField
                        name="externalImapSecretKey"
                        isSet={settings?.externalImapSecretSet}
                        hint={settings?.externalImapSecretHint}
                        label={uiText("密码加密密钥")}
                        type="password"
                        required={!settings?.externalImapSecretSet}
                      />
                      <Field
                        name="externalImapSyncSeconds"
                        label={uiText("后台同步间隔秒数")}
                        type="number"
                        min={30}
                        max={86400}
                        defaultValue={String(settings?.externalImapSyncSeconds || 300)}
                      />
                    </div>
                    <SwitchRow
                      bare
                      label={uiText("允许 localhost / 内网 / link-local IMAP 主机")}
                      description={uiText("仅用于调试；开启后可能访问内网地址。")}
                      checked={externalImapAllowPrivateHosts}
                      onCheckedChange={setExternalImapAllowPrivateHosts}
                    />
                  </CardContent>
                </Card>
                <Card>
                  <CardHeader>
                    <CardTitle>Gmail OAuth2</CardTitle>
                  </CardHeader>
                  <CardContent className="space-y-4">
                    <p className="text-xs text-muted-foreground">
                      {uiText("回调地址：{0}/api/external-imap-oauth/gmail/callback", [
                        (settings?.publicBaseUrl || "${BLUE_MAIL_PUBLIC_BASE_URL}").replace(
                          /\/$/,
                          ""
                        ),
                      ])}
                    </p>
                    <div className="grid gap-4 md:grid-cols-2">
                      <Field
                        name="externalImapGmailClientId"
                        label={uiText("Gmail 客户端 ID")}
                        defaultValue={settings?.externalImapGmailClientId || ""}
                        required={false}
                      />
                      <SecretField
                        name="externalImapGmailClientSecret"
                        isSet={settings?.externalImapGmailClientSecretSet}
                        hint={settings?.externalImapGmailClientSecretHint}
                        label="Gmail Client Secret"
                        type="password"
                        required={false}
                      />
                    </div>
                  </CardContent>
                </Card>
                <Card>
                  <CardHeader>
                    <CardTitle>Microsoft 365 / Outlook OAuth2</CardTitle>
                  </CardHeader>
                  <CardContent className="space-y-4">
                    <p className="text-xs text-muted-foreground">
                      {uiText("回调地址：{0}/api/external-imap-oauth/outlook/callback", [
                        (settings?.publicBaseUrl || "${BLUE_MAIL_PUBLIC_BASE_URL}").replace(
                          /\/$/,
                          ""
                        ),
                      ])}
                    </p>
                    <div className="grid gap-4 md:grid-cols-2">
                      <Field
                        name="externalImapOutlookClientId"
                        label={uiText("Outlook 客户端 ID")}
                        defaultValue={settings?.externalImapOutlookClientId || ""}
                        required={false}
                      />
                      <SecretField
                        name="externalImapOutlookClientSecret"
                        isSet={settings?.externalImapOutlookClientSecretSet}
                        hint={settings?.externalImapOutlookClientSecretHint}
                        label="Outlook Client Secret"
                        type="password"
                        required={false}
                      />
                    </div>
                  </CardContent>
                </Card>
              </>
            )}
          </div>
        )}

        {settingsTab === "security" && (
          <div className="space-y-6">
            <Card>
              <CardHeader>
                <CardTitle>{uiText("注册设置")}</CardTitle>
              </CardHeader>
              <CardContent className="space-y-3">
                <SwitchRow
                  label={uiText("开放注册")}
                  description={uiText("允许访客自行注册普通账号。")}
                  checked={openRegistration}
                  onCheckedChange={setOpenRegistration}
                />
                <SwitchRow
                  label={uiText("邀请码注册")}
                  description={uiText(
                    "普通注册关闭时，用户可凭有效邀请码注册；两者都关闭时不允许普通账号注册。"
                  )}
                  checked={inviteRegistrationEnabled}
                  onCheckedChange={setInviteRegistrationEnabled}
                />
              </CardContent>
            </Card>
            {isSuperAdmin && (
              <Card>
                <CardContent className="pt-6">
                  <RegistrationInvitesPanel />
                </CardContent>
              </Card>
            )}
            <Card>
              <CardHeader>
                <CardTitle>{uiText("登录保护")}</CardTitle>
              </CardHeader>
              <CardContent className="space-y-3">
                <SwitchRow
                  label={uiText("双因素认证 (2FA)")}
                  description={uiText("登录时要求输入动态验证码，作为密码之外的第二重验证。")}
                  checked={twoFactorEnabled}
                  onCheckedChange={setTwoFactorEnabled}
                />
                <SwitchRow
                  label="Cloudflare Turnstile"
                  description={uiText("注册与登录前进行 Cloudflare 人机验证。")}
                  checked={turnstileEnabled}
                  onCheckedChange={setTurnstileEnabled}
                />
                {turnstileEnabled && (
                  <div className="grid gap-4 rounded-lg bg-muted/30 p-4 md:grid-cols-2">
                    <Field
                      name="turnstileSiteKey"
                      label={uiText("站点密钥")}
                      defaultValue={settings?.turnstileSiteKey || ""}
                      required
                    />
                    <SecretField
                      name="turnstileSecretKey"
                      isSet={settings?.turnstileSecretSet}
                      hint={settings?.turnstileSecretHint}
                      label="Secret Key"
                      type="password"
                      required={!settings?.turnstileSecretSet}
                    />
                  </div>
                )}
              </CardContent>
            </Card>
            <Card>
              <CardHeader>
                <CardTitle>{uiText("第三方登录")}</CardTitle>
              </CardHeader>
              <CardContent className="space-y-3">
                <p className="px-1 text-xs text-muted-foreground">
                  {uiText("关闭 SSO 不会删除用户已有的 Linux.do 绑定。")}
                </p>
                <div className="space-y-3">
                  <SwitchRow
                    label={uiText("启用 Linux.do 登录")}
                    description={uiText("允许使用 Linux.do 账号登录本站。")}
                    checked={linuxDoSSOEnabled}
                    onCheckedChange={setLinuxDoSSOEnabled}
                  />
                  <SwitchRow
                    label={uiText("允许 Linux.do 用户注册本站账号")}
                    description={uiText("首次 Linux.do 登录时自动创建本站账号。")}
                    checked={linuxDoRegistrationEnabled}
                    onCheckedChange={setLinuxDoRegistrationEnabled}
                  />
                  {linuxDoRegistrationEnabled && isSuperAdmin && (
                    <div className="space-y-2 rounded-lg bg-muted/30 p-4">
                      <div className="flex flex-col gap-1 sm:flex-row sm:items-center sm:justify-between">
                        <Label>{uiText("Linux.do 注册后加入的用户组")}</Label>
                        <span className="text-xs text-muted-foreground">
                          {uiText("留空则仅普通用户")}
                        </span>
                      </div>
                      <Select
                        value={linuxDoRegistrationGroupIds[0] || "none"}
                        onValueChange={(value) =>
                          setLinuxDoRegistrationGroupIds(value === "none" ? [] : [value])
                        }
                      >
                        <SelectTrigger aria-label={uiText("Linux.do 注册后加入的用户组")}>
                          <SelectValue />
                        </SelectTrigger>
                        <SelectContent>
                          <SelectItem value="none">{uiText("默认用户组")}</SelectItem>
                          {(settingsPermissionGroups.data?.items || [])
                            .filter(
                              (item) =>
                                item.id !== "pg_super_admin" && item.id !== "pg_regular_user"
                            )
                            .map((item) => (
                              <SelectItem key={item.id} value={item.id}>
                                {item.name}
                              </SelectItem>
                            ))}
                        </SelectContent>
                      </Select>
                    </div>
                  )}
                  <div className="space-y-4 rounded-lg bg-muted/30 p-4">
                    <div className="grid gap-4 md:grid-cols-2">
                      <Field
                        name="linuxDoClientId"
                        label={uiText("客户端 ID")}
                        defaultValue={settings?.linuxDoClientId || ""}
                        required={linuxDoSSOEnabled}
                      />
                      <SecretField
                        name="linuxDoClientSecret"
                        autoComplete="new-password"
                        isSet={settings?.linuxDoClientSecretSet}
                        label="Client Secret"
                        hint={settings?.linuxDoClientSecretHint}
                        type="password"
                        required={linuxDoSSOEnabled && !settings?.linuxDoClientSecretSet}
                      />
                    </div>
                    <Field
                      name="linuxDoCallbackUrl"
                      label={uiText("回调地址")}
                      value={settings?.linuxDoCallbackUrl || ""}
                      readOnly
                      required={false}
                    />
                  </div>
                </div>
              </CardContent>
            </Card>
          </div>
        )}
      </div>

      {canViewTemplates && (
        // 保持挂载：模板正文是长 HTML，切到别的标签就卸载会把未保存内容静默丢掉。
        <div className={settingsTab === "templates" ? "" : "hidden"}>
          <MailTemplatesPanel
            templates={templates.data?.items || []}
            loading={templates.isLoading}
            error={templates.isError}
            canUpdate={canUpdateTemplates}
            canReset={canResetTemplates}
          />
        </div>
      )}

      {settingsTab === "about" && <AboutProjectCard />}

      {settingsTab !== "about" && settingsTab !== "templates" && canUpdateSettings && (
        <div className="flex justify-end">
          <Button type="submit" disabled={save.isPending || !settings}>
            {save.isPending ? uiText("保存中...") : uiText("保存设置")}
          </Button>
        </div>
      )}
    </form>
  )
}

function RegistrationInvitesPanel() {
  useUiLanguage()

  const qc = useQueryClient()
  const { toast } = useToast()
  const invites = useQuery({
    queryKey: ["admin", "registration-invites"],
    queryFn: api.registrationInvites,
  })
  const [createOpen, setCreateOpen] = React.useState(false)
  const [code, setCode] = React.useState("")
  // 存字符串：受控 number 输入框清空时 Number("") 会回填为 0。
  const [maxUses, setMaxUses] = React.useState("1")
  const [groupId, setGroupId] = React.useState("")
  const [removeItem, setRemoveItem] = React.useState<RegistrationInvite | null>(null)
  const [invitePage, setInvitePage] = React.useState(1)
  const groups = useQuery({
    queryKey: ["admin", "permission-groups"],
    queryFn: api.permissionGroups,
    enabled: createOpen,
  })
  // pg_super_admin and pg_regular_user are not assignable: the former would let a
  // code hand out super administrator rights, the latter is inherited by everyone.
  const assignableGroups = (groups.data?.items || []).filter(
    (item) => item.id !== "pg_super_admin" && item.id !== "pg_regular_user"
  )
  const create = useMutation({
    mutationFn: () =>
      api.createRegistrationInvite({
        code: code.trim() || undefined,
        maxUses: Number(maxUses),
        permissionGroupIds: groupId ? [groupId] : [],
      }),
    onSuccess: (item) => {
      qc.invalidateQueries({ queryKey: ["admin", "registration-invites"] })
      setCreateOpen(false)
      setCode("")
      setMaxUses("1")
      setGroupId("")
      toast({ title: uiText("邀请码已创建"), description: item.code })
    },
    onError: (error) => toast({ title: uiText("创建失败"), description: errorMessage(error) }),
  })
  const remove = useMutation({
    mutationFn: (id: string) => api.deleteRegistrationInvite(id),
    onSuccess: () => {
      qc.invalidateQueries({ queryKey: ["admin", "registration-invites"] })
      setRemoveItem(null)
      toast({ title: uiText("邀请码已删除") })
    },
    onError: (error) => toast({ title: uiText("删除失败"), description: errorMessage(error) }),
  })
  const items = invites.data?.items || []
  const inviteSlice = paginateSlice(items, invitePage)
  const submitCreate = () => {
    const parsedMaxUses = maxUses.trim() === "" ? Number.NaN : Number(maxUses)
    if (!Number.isInteger(parsedMaxUses) || parsedMaxUses < 1 || parsedMaxUses > 1_000_000) {
      toast({ title: uiText("可用次数必须在 1 到 1000000 之间") })
      return
    }
    create.mutate()
  }
  return (
    <div className="space-y-3">
      <div className="flex flex-wrap items-center justify-between gap-3">
        <div>
          <div className="font-medium">{uiText("邀请码")}</div>
        </div>
        <Dialog open={createOpen} onOpenChange={setCreateOpen}>
          <DialogTrigger asChild>
            <Button type="button" size="sm">
              <Plus className="h-4 w-4" />
              {uiText("创建邀请码")}
            </Button>
          </DialogTrigger>
          <DialogContent>
            <DialogHeader>
              <DialogTitle>{uiText("创建邀请码")}</DialogTitle>
            </DialogHeader>
            <div className="space-y-4">
              <div className="space-y-2">
                <Label htmlFor="registrationInviteCode">{uiText("邀请码")}</Label>
                <Input
                  id="registrationInviteCode"
                  value={code}
                  onChange={(event) => setCode(event.target.value)}
                  maxLength={64}
                  autoComplete="off"
                  className="font-mono uppercase"
                  placeholder={uiText("留空自动生成")}
                />
              </div>
              <div className="space-y-2">
                <Label htmlFor="registrationInviteMaxUses">{uiText("可用次数")}</Label>
                <Input
                  id="registrationInviteMaxUses"
                  type="number"
                  min={1}
                  max={1_000_000}
                  value={maxUses}
                  onChange={(event) => setMaxUses(event.target.value)}
                />
              </div>
              <div className="space-y-2">
                <div className="flex flex-col gap-1 sm:flex-row sm:items-center sm:justify-between">
                  <Label>{uiText("注册后加入的用户组")}</Label>
                  <span className="text-xs text-muted-foreground">
                    {uiText("留空则仅普通用户")}
                  </span>
                </div>
                <Select
                  value={groupId || "none"}
                  onValueChange={(value) => setGroupId(value === "none" ? "" : value)}
                >
                  <SelectTrigger>
                    <SelectValue />
                  </SelectTrigger>
                  <SelectContent>
                    <SelectItem value="none">{uiText("默认用户组")}</SelectItem>
                    {assignableGroups.map((item) => (
                      <SelectItem key={item.id} value={item.id}>
                        {item.name}
                      </SelectItem>
                    ))}
                  </SelectContent>
                </Select>
              </div>
            </div>
            <DialogFooter>
              <Button
                type="button"
                variant="outline"
                onClick={() => setCreateOpen(false)}
                disabled={create.isPending}
              >
                {uiText("取消")}
              </Button>
              <Button type="button" onClick={submitCreate} disabled={create.isPending}>
                {create.isPending ? uiText("创建中...") : uiText("创建")}
              </Button>
            </DialogFooter>
          </DialogContent>
        </Dialog>
      </div>
      <div className="overflow-x-auto rounded-lg border border-border/70">
        <Table>
          <TableHeader>
            <TableRow>
              <TableHead>{uiText("邀请码")}</TableHead>
              <TableHead>{uiText("用户组")}</TableHead>
              <TableHead>{uiText("使用情况")}</TableHead>
              <TableHead>{uiText("创建人")}</TableHead>
              <TableHead>{uiText("创建时间")}</TableHead>
              <TableHead className="w-14" />
            </TableRow>
          </TableHeader>
          <TableBody>
            {inviteSlice.rows.map((item) => (
              <TableRow key={item.id}>
                <TableCell>
                  <div className="flex min-w-48 items-center gap-2">
                    <span className="font-mono text-sm">{item.code}</span>
                    <Button
                      type="button"
                      variant="ghost"
                      size="icon"
                      className="h-8 w-8"
                      title={uiText("复制邀请码")}
                      aria-label={uiText("复制邀请码")}
                      onClick={() =>
                        void copyToClipboard(item.code).then((ok) =>
                          toast({ title: uiText(ok ? "邀请码已复制" : "复制失败，请手动选择") })
                        )
                      }
                    >
                      <Copy className="h-4 w-4" />
                    </Button>
                  </div>
                </TableCell>
                <TableCell className="whitespace-nowrap">
                  {(item.permissionGroups || []).length === 0 ? (
                    <span className="text-sm text-muted-foreground">{uiText("默认用户组")}</span>
                  ) : (
                    <div className="flex flex-wrap gap-1">
                      {item.permissionGroups.map((group) => (
                        <Badge key={group.id} variant="secondary" className="font-normal">
                          {group.id === "pg_super_admin" || group.id === "pg_regular_user"
                            ? uiText(group.name)
                            : group.name}
                        </Badge>
                      ))}
                    </div>
                  )}
                </TableCell>
                <TableCell className="whitespace-nowrap">
                  {uiText("{0}", [item.usedCount])} / {uiText("{0}", [item.maxUses])}{" "}
                  <span className="text-muted-foreground">
                    {uiText("（剩余 {0}）", [item.remainingUses])}
                  </span>
                </TableCell>
                <TableCell className="whitespace-nowrap text-muted-foreground">
                  {item.createdByEmail || "-"}
                </TableCell>
                <TableCell className="whitespace-nowrap text-muted-foreground">
                  {formatDate(item.createdAt)}
                </TableCell>
                <TableCell>
                  <Button
                    type="button"
                    variant="ghost"
                    size="icon"
                    className="text-destructive hover:bg-destructive/10 hover:text-destructive"
                    disabled={remove.isPending}
                    title={uiText("删除邀请码")}
                    aria-label={uiText("删除邀请码")}
                    onClick={() => setRemoveItem(item)}
                  >
                    <Trash2 className="h-4 w-4" />
                  </Button>
                </TableCell>
              </TableRow>
            ))}
          </TableBody>
        </Table>
      </div>
      {invites.isLoading && <Empty text={uiText("正在加载邀请码...")} />}
      {invites.isError && !invites.isLoading && (
        <div role="alert">
          <Empty text={uiText("无法加载邀请码，请切换标签后重试")} />
        </div>
      )}
      {!invites.isLoading && !invites.isError && items.length === 0 && (
        <Empty text={uiText("暂无邀请码")} />
      )}
      {!invites.isLoading && !invites.isError && (
        <PaginationBar
          page={inviteSlice.page}
          totalPages={inviteSlice.totalPages}
          totalItems={items.length}
          onPageChange={setInvitePage}
        />
      )}
      <ConfirmDialog
        open={!!removeItem}
        title={uiText("删除邀请码")}
        description={removeItem ? uiText("邀请码 {0} 删除后将立即失效。", [removeItem.code]) : ""}
        confirmText={uiText("删除")}
        destructive
        pending={remove.isPending}
        onOpenChange={(open) => {
          if (!open) setRemoveItem(null)
        }}
        onConfirm={() => removeItem && remove.mutate(removeItem.id)}
      />
    </div>
  )
}

function MaildirSyncHealthCard({
  health,
  loading,
  error,
  onRefresh,
  refreshing,
  fallbackRoot,
}: {
  health?: MaildirSyncHealth
  loading: boolean
  error: Error | null
  onRefresh: () => void
  refreshing: boolean
  fallbackRoot: string
}) {
  useUiLanguage()
  const refreshSpin = useMinSpin(refreshing)

  const root = health?.root || fallbackRoot
  const configured = health?.configured ?? !!root
  const currentRun = health?.currentRun
  const lastRun = health?.lastRun
  const counters = lastRun?.counts || health?.summary
  const recentErrors = health?.recentErrors || []
  const status = health?.running ? "running" : lastRun?.status || (configured ? "idle" : "disabled")
  return (
    <Card>
      <CardHeader>
        <div className="flex flex-col gap-3 sm:flex-row sm:items-center sm:justify-between">
          <div className="space-y-1">
            <CardTitle>{uiText("Maildir 同步健康")}</CardTitle>
            <div className="break-all text-xs text-muted-foreground">
              {root || uiText("未配置 Maildir 根目录")}
            </div>
          </div>
          <div className="flex items-center gap-2">
            <StatusBadge tone={configured ? "success" : "muted"}>
              {configured ? uiText("已配置") : uiText("未配置")}
            </StatusBadge>
            <StatusBadge
              tone={health?.running ? "success" : health?.workerStarted ? "warning" : "muted"}
            >
              {health?.running
                ? uiText("运行中")
                : health?.workerStarted
                  ? uiText("worker 已启动")
                  : uiText("worker 未启动")}
            </StatusBadge>
            <Button
              type="button"
              variant="outline"
              size="sm"
              onClick={onRefresh}
              disabled={loading || refreshing}
            >
              <RefreshCcw className={cn("h-4 w-4", refreshSpin && "animate-spin")} />
              {uiText("刷新")}
            </Button>
          </div>
        </div>
      </CardHeader>
      <CardContent className="space-y-4">
        {error && (
          <div className="rounded-lg border border-destructive/30 bg-destructive/10 px-3 py-2 text-sm text-destructive">
            {queryErrorMessage(error)}
          </div>
        )}
        <div className="grid gap-3 md:grid-cols-2 xl:grid-cols-4">
          <InfoLine label={uiText("当前状态")} value={<MaildirStatusBadge status={status} />} />
          <InfoLine
            label={uiText("最近开始")}
            value={formatOptionalDate(currentRun?.startedAt || lastRun?.startedAt)}
          />
          <InfoLine
            label={uiText("最近结束")}
            value={
              lastRun?.finishedAt
                ? formatOptionalDate(lastRun.finishedAt)
                : currentRun
                  ? "进行中"
                  : "-"
            }
          />
          <InfoLine label={uiText("最近耗时")} value={formatRunDuration(currentRun, lastRun)} />
          <InfoLine
            label={uiText("扫描间隔")}
            value={health?.scanSeconds ? uiText("{0} 秒", [health.scanSeconds]) : "-"}
          />
          <InfoLine label={uiText("下次运行")} value={formatOptionalDate(health?.nextRunAt)} />
          <InfoLine
            label={uiText("最后错误")}
            value={
              lastRun?.error || health?.lastError
                ? uiText(errorMessage(lastRun?.error || health?.lastError))
                : "-"
            }
          />
          <InfoLine label={uiText("错误数")} value={counterValue(counters, "fileErrors")} />
        </div>
        <div className="grid gap-3 sm:grid-cols-2 lg:grid-cols-4">
          {maildirCounterRows(counters).map((item) => (
            <InfoBox key={item.key} label={uiText(item.label)} value={item.value} />
          ))}
        </div>
        <div className="space-y-2">
          <div className="text-sm font-medium">{uiText("最近错误")}</div>
          {recentErrors.length === 0 && (
            <Empty text={loading ? "正在读取同步状态..." : "暂无同步错误"} />
          )}
          {recentErrors.length > 0 && (
            <div className="space-y-2">
              {recentErrors.slice(0, 5).map((item, index) => (
                <div
                  key={`${item}-${index}`}
                  className="rounded-lg bg-destructive/5 px-3 py-2 text-sm"
                >
                  <div className="break-words text-destructive">{uiText(errorMessage(item))}</div>
                </div>
              ))}
            </div>
          )}
        </div>
      </CardContent>
    </Card>
  )
}

function MaildirStatusBadge({ status }: { status: string }) {
  useUiLanguage()

  const normalized = status.toLowerCase()
  if (normalized === "running") return <StatusBadge tone="info">{uiText("运行中")}</StatusBadge>
  if (["ok", "success", "succeeded"].includes(normalized))
    return <StatusBadge tone="success">{uiText("正常")}</StatusBadge>
  if (normalized === "idle") return <StatusBadge tone="muted">{uiText("等待下次扫描")}</StatusBadge>
  if (normalized === "partial")
    return <StatusBadge tone="warning">{uiText("部分成功")}</StatusBadge>
  if (["error", "failed", "failure"].includes(normalized))
    return <StatusBadge tone="danger">{uiText("失败")}</StatusBadge>
  if (["disabled", "not_configured"].includes(normalized))
    return <StatusBadge tone="muted">{uiText("未启用")}</StatusBadge>
  return <StatusBadge tone="muted">{status || "-"}</StatusBadge>
}

function maildirCounterRows(counters?: Record<string, number | undefined>) {
  return [
    {
      key: "directoriesChecked",
      label: "检查目录",
      value: counterValue(counters, "directoriesChecked"),
    },
    {
      key: "directoriesScanned",
      label: "扫描目录",
      value: counterValue(counters, "directoriesScanned"),
    },
    { key: "filesScanned", label: "扫描文件", value: counterValue(counters, "filesScanned") },
    { key: "imported", label: "导入", value: counterValue(counters, "imported") },
    { key: "backfilled", label: "回填", value: counterValue(counters, "backfilled") },
    { key: "cleaned", label: "清理", value: counterValue(counters, "cleaned") },
    { key: "fileErrors", label: "文件错误", value: counterValue(counters, "fileErrors") },
  ]
}

function counterValue(counters: Record<string, number | undefined> | undefined, key: string) {
  return Number(counters?.[key] || 0)
}

function formatOptionalDate(value?: string) {
  return value ? formatDate(value) || "-" : "-"
}

function formatDuration(value?: number) {
  if (value == null || !Number.isFinite(value)) return "-"
  if (value < 1000) return `${value} ms`
  return uiText("{0} 秒", [(value / 1000).toFixed(value < 10_000 ? 1 : 0)])
}

function formatRunDuration(
  currentRun?: MaildirSyncHealth["currentRun"],
  lastRun?: MaildirSyncHealth["lastRun"]
) {
  if (currentRun) {
    const startedAt = Date.parse(currentRun.startedAt)
    if (Number.isFinite(startedAt)) {
      return uiText("进行中 {0}", [formatDuration(Math.max(0, Date.now() - startedAt))])
    }
  }
  return formatDuration(lastRun?.durationMs)
}

// 渲染时翻译；不透传原始异常信息，未知错误交给 errorMessage 降级为通用提示。
function queryErrorMessage(error: unknown) {
  return error instanceof Error ? errorMessage(error) : uiText("读取 Maildir 同步健康失败")
}

function parseSemver(tag: string): number[] {
  const core = (tag.startsWith("v") ? tag.slice(1) : tag).split(/[-+]/, 1)[0]
  return core
    .split(".")
    .map((part) => Number.parseInt(part, 10))
    .filter((part) => Number.isFinite(part))
}

function AboutProjectCard() {
  useUiLanguage()

  const { toast } = useToast()
  const latestRelease = useQuery({
    queryKey: ["github", "latest-release"],
    queryFn: async () => {
      const res = await fetch(
        `https://api.github.com/repos/${projectRepositorySlug}/releases/latest`
      )
      if (!res.ok) throw new Error("rate limited or unavailable")
      return res.json() as Promise<{ tag_name: string; html_url: string }>
    },
    enabled: !!projectTag,
    staleTime: 1000 * 60 * 60, // 1 hour
    retry: 1,
  })
  const updateAvailable = React.useMemo(() => {
    if (!projectTag || !latestRelease.data) return false
    const current = parseSemver(projectTag)
    const latest = parseSemver(latestRelease.data.tag_name)
    for (let i = 0; i < Math.max(current.length, latest.length); i++) {
      const a = current[i] ?? 0
      const b = latest[i] ?? 0
      if (b > a) return true
      if (a > b) return false
    }
    return false
  }, [latestRelease.data])

  React.useEffect(() => {
    if (updateAvailable && latestRelease.data) {
      toast({
        title: uiText("发现新版本"),
        description: uiMessage("{0} 已可用，点击版本号查看详情。", [latestRelease.data.tag_name]),
      })
    }
    // Only toast once on mount
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [updateAvailable])

  return (
    <Card>
      <CardHeader>
        <CardTitle>{uiText("我们的项目")}</CardTitle>
      </CardHeader>
      <CardContent className="space-y-4 text-sm">
        <AboutRow label={uiText("版本")}>
          {projectTag ? (
            <div className="flex flex-wrap items-center gap-2">
              <Button type="button" variant="outline" className="justify-start font-normal" asChild>
                <a href={projectReleaseUrl} target="_blank" rel="noreferrer">
                  <GitBranch className="h-4 w-4 text-primary" />
                  {projectTag}
                </a>
              </Button>
              {updateAvailable && latestRelease.data && (
                <Button type="button" variant="default" className="font-normal" asChild>
                  <a
                    href={
                      safeExternalRedirectUrl(latestRelease.data.html_url, ["github.com"]) ??
                      projectReleaseUrl
                    }
                    target="_blank"
                    rel="noreferrer"
                  >
                    <ExternalLink className="h-4 w-4" />
                    {uiText("新版本 {0}", [latestRelease.data.tag_name])}
                  </a>
                </Button>
              )}
              {latestRelease.isLoading && (
                <span className="text-xs text-muted-foreground">{uiText("检查更新中...")}</span>
              )}
            </div>
          ) : (
            <Button type="button" variant="outline" className="justify-start font-normal" disabled>
              <GitBranch className="h-4 w-4 text-muted-foreground" />
              {uiText("未发布版本")}
            </Button>
          )}
        </AboutRow>
        <AboutRow label={uiText("交流")}>
          <div className="flex flex-wrap gap-3">
            <Button type="button" variant="outline" className="justify-start font-normal" asChild>
              <a href={projectRepositoryUrl} target="_blank" rel="noreferrer">
                <GitBranch className="h-4 w-4" />
                GitHub
              </a>
            </Button>
            <Button type="button" variant="outline" className="justify-start font-normal" asChild>
              <a href={`${projectRepositoryUrl}/issues`} target="_blank" rel="noreferrer">
                <Bug className="h-4 w-4 text-muted-foreground" />
                {uiText("问题反馈")}
              </a>
            </Button>
          </div>
        </AboutRow>
        <AboutRow label={uiText("支持")}>
          <Button type="button" variant="outline" className="justify-start font-normal" asChild>
            <a href={projectRepositoryUrl} target="_blank" rel="noreferrer">
              <Star className="h-4 w-4 mail-star-color" />
              {uiText("给项目点 Star")}
            </a>
          </Button>
        </AboutRow>
        <AboutRow label={uiText("帮助")}>
          <div className="flex flex-wrap gap-3">
            <Button type="button" variant="outline" className="justify-start font-normal" asChild>
              <a href={`${projectRepositoryUrl}#readme`} target="_blank" rel="noreferrer">
                <BookOpen className="h-4 w-4 text-primary" />
                {uiText("项目文档")}
              </a>
            </Button>
            <Button type="button" variant="outline" className="justify-start font-normal" asChild>
              <a
                href={`${projectRepositoryUrl}/blob/main/LICENSE`}
                target="_blank"
                rel="noreferrer"
              >
                <Scale className="h-4 w-4 text-success-strong dark:text-success" />
                {uiText("开源协议")}
              </a>
            </Button>
          </div>
        </AboutRow>
      </CardContent>
    </Card>
  )
}

function AboutRow({ label, children }: { label: string; children: React.ReactNode }) {
  useUiLanguage()

  return (
    <div className="grid gap-2 sm:grid-cols-[4.5rem_minmax(0,1fr)] sm:items-center">
      <div className="font-medium text-muted-foreground">{uiText(label)}：</div>
      <div className="min-w-0">{children}</div>
    </div>
  )
}

// 把设置页里尚未保存的 SMTP 改动摘出来：只有真的和已保存值不同的字段才传，
// 否则普通管理员（无覆盖权限）连「没改任何东西的测试发送」都会被拒。
function smtpTestOverrides(
  form: HTMLFormElement | null,
  settings: SystemSettings | null | undefined,
  requireTls: boolean
): SmtpTestOverrides {
  if (!form || !settings) return {}
  const data = new FormData(form)
  const overrides: SmtpTestOverrides = {}
  const read = (name: string) => String(data.get(name) ?? "").trim()
  const host = read("smtpHost")
  if (host !== (settings.smtpHost || "")) overrides.smtpHost = host
  const port = read("smtpPort")
  if (port !== (settings.smtpPort || "")) overrides.smtpPort = port
  const username = read("smtpUsername")
  if (username !== (settings.smtpUsername || "")) overrides.smtpUsername = username
  // 密码框永远不回填，非空即视为「这次改成了新密码」。
  const password = String(data.get("smtpPassword") ?? "")
  if (password !== "") overrides.smtpPassword = password
  if (requireTls !== settings.smtpRequireTls) overrides.smtpRequireTls = requireTls
  return overrides
}

// 把设置页里尚未保存的翻译改动摘出来：只有真的和已保存值不同的字段才传，
// 普通管理员（无覆盖权限）连「没改任何东西的测试翻译」都不会被拒。
function translateTestOverrides(
  form: HTMLFormElement | null,
  settings: SystemSettings | null | undefined,
  provider: string,
  thinking: SystemSettings["translateAiThinking"]
): TranslateTestOverrides {
  if (!form || !settings) return {}
  const data = new FormData(form)
  const read = (name: string) => String(data.get(name) ?? "").trim()
  const overrides: TranslateTestOverrides = {}
  if (provider !== (settings.translateProvider || "builtin")) overrides.provider = provider
  const baseUrl = read("translateAiBaseUrl")
  if (baseUrl !== (settings.translateAiBaseUrl || "")) overrides.translateAiBaseUrl = baseUrl
  const key = String(data.get("translateAiKey") ?? "")
  if (key.trim() !== "") overrides.translateAiKey = key.trim()
  const model = read("translateAiModel")
  if (model !== (settings.translateAiModel || "")) overrides.translateAiModel = model
  const prompt = String(data.get("translateAiPrompt") ?? "")
  if (prompt !== (settings.translateAiPrompt || "")) overrides.translateAiPrompt = prompt
  if (thinking !== (settings.translateAiThinking || "default"))
    overrides.translateAiThinking = thinking
  return overrides
}

function TestTranslateButton({
  disabled,
  overrides,
}: {
  disabled?: boolean
  overrides: () => TranslateTestOverrides
}) {
  useUiLanguage()

  const { toast } = useToast()
  const test = useMutation({
    mutationFn: () => api.testTranslate(overrides()),
    onSuccess: (result) => {
      toast({
        title: uiText("翻译测试成功"),
        description: `${result.provider === "ai" ? uiText("AI翻译") : uiText("谷歌翻译")}：${result.translatedText}`,
      })
    },
    onError: (e) => toast({ title: uiText("翻译测试失败"), description: errorMessage(e) }),
  })
  return (
    <Button
      type="button"
      variant="outline"
      size="sm"
      disabled={disabled || test.isPending}
      onClick={() => test.mutate()}
    >
      {test.isPending ? uiText("测试中...") : uiText("测试翻译")}
    </Button>
  )
}

function TestSMTPDialog({
  disabled,
  overrides,
}: {
  disabled?: boolean
  overrides?: () => SmtpTestOverrides
}) {
  useUiLanguage()

  const { toast } = useToast()
  const [open, setOpen] = React.useState(false)
  const test = useMutation({
    mutationFn: (form: FormData) =>
      api.testSmtp(String(form.get("to") || ""), overrides ? overrides() : undefined),
    onSuccess: () => {
      setOpen(false)
      toast({ title: uiText("测试邮件已发送") })
    },
    onError: (e) => toast({ title: uiText("发送失败"), description: errorMessage(e) }),
  })
  return (
    <Dialog
      open={open}
      onOpenChange={(nextOpen) => {
        if (!nextOpen && test.isPending) return
        setOpen(nextOpen)
      }}
    >
      <DialogTrigger asChild>
        <Button type="button" variant="outline" size="sm" disabled={disabled}>
          {uiText("测试发送")}
        </Button>
      </DialogTrigger>
      <DialogContent>
        <DialogHeader>
          <DialogTitle>{uiText("SMTP 测试发送")}</DialogTitle>
        </DialogHeader>
        <form
          className="space-y-4"
          onSubmit={(event) => {
            event.preventDefault()
            if (test.isPending) return
            test.mutate(new FormData(event.currentTarget))
          }}
        >
          <Field name="to" label={uiText("收件邮箱")} type="email" placeholder="test@example.com" />
          <DialogFooter>
            <Button disabled={test.isPending}>
              {test.isPending ? uiText("发送中...") : uiText("发送")}
            </Button>
          </DialogFooter>
        </form>
      </DialogContent>
    </Dialog>
  )
}

function MailTemplatesPanel({
  templates,
  loading,
  error,
  canUpdate,
  canReset,
}: {
  templates: MailTemplate[]
  loading: boolean
  error?: boolean
  canUpdate: boolean
  canReset: boolean
}) {
  useUiLanguage()

  const qc = useQueryClient()
  const { toast } = useToast()
  const [selectedKey, setSelectedKey] = React.useState("")
  const [confirmReset, setConfirmReset] = React.useState(false)
  const [pendingTemplateKey, setPendingTemplateKey] = React.useState<string | null>(null)
  const selected = templates.find((template) => template.key === selectedKey) || templates[0]
  const [subject, setSubject] = React.useState("")
  const [bodyText, setBodyText] = React.useState("")
  const [bodyHtml, setBodyHtml] = React.useState("")
  React.useEffect(() => {
    if (!selectedKey && templates[0]) setSelectedKey(templates[0].key)
  }, [selectedKey, templates])
  React.useEffect(() => {
    if (!selected) return
    setSubject(selected.subject)
    setBodyText(selected.bodyText)
    setBodyHtml(selected.bodyHtml)
    // 只在该模板首次选中时填充编辑器；后台刷新返回的新数组不应覆盖未保存修改。
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [selected?.key])
  const save = useMutation({
    mutationFn: () => api.updateMailTemplate(selected!.key, { subject, bodyText, bodyHtml }),
    onSuccess: () => {
      qc.invalidateQueries({ queryKey: ["admin", "mail-templates"] })
      toast({ title: uiText("模板已保存") })
    },
    onError: (e) => toast({ title: uiText("保存失败"), description: errorMessage(e) }),
  })
  const reset = useMutation({
    mutationFn: () => api.resetMailTemplate(selected!.key),
    onSuccess: (template) => {
      // 恢复默认后 key 不变，上面的 key 依赖 effect 不会重跑，需要显式刷新编辑器。
      if (selected?.key === template.key) {
        setSubject(template.subject)
        setBodyText(template.bodyText)
        setBodyHtml(template.bodyHtml)
      }
      qc.invalidateQueries({ queryKey: ["admin", "mail-templates"] })
      toast({ title: uiText("模板已恢复") })
    },
    onError: (e) => toast({ title: uiText("恢复失败"), description: errorMessage(e) }),
  })
  if (error && templates.length === 0)
    return (
      <Card>
        <CardContent className="p-6" role="alert">
          <Empty text={uiText("无法加载模板，请刷新重试")} />
        </CardContent>
      </Card>
    )
  if (loading)
    return (
      <Card>
        <CardContent className="p-6">
          <Empty text={uiText("加载中...")} />
        </CardContent>
      </Card>
    )
  if (!selected)
    return (
      <Card>
        <CardContent className="p-6">
          <Empty text={uiText("暂无模板")} />
        </CardContent>
      </Card>
    )
  return (
    <Card>
      <CardHeader>
        <CardTitle>{uiText("邮件模板")}</CardTitle>
      </CardHeader>
      <CardContent className="space-y-4">
        <SelectField
          label={uiText("模板")}
          value={selected.key}
          onValueChange={(key) => {
            // #24：有未保存修改时先确认，避免静默丢弃编辑内容。
            const dirty =
              subject !== selected.subject ||
              bodyText !== selected.bodyText ||
              bodyHtml !== selected.bodyHtml
            if (dirty && key !== selected.key) setPendingTemplateKey(key)
            else setSelectedKey(key)
          }}
          items={templates.map((template) => [template.key, template.name])}
        />
        <ConfirmDialog
          open={pendingTemplateKey !== null}
          title={uiText("放弃未保存的修改？")}
          description={uiText("切换模板会丢弃当前未保存的编辑内容。")}
          confirmText="放弃修改"
          destructive
          pending={false}
          onOpenChange={(next) => {
            if (!next) setPendingTemplateKey(null)
          }}
          onConfirm={() => {
            if (pendingTemplateKey) setSelectedKey(pendingTemplateKey)
            setPendingTemplateKey(null)
          }}
        />
        <div className="space-y-2">
          <Label>{uiText("主题")}</Label>
          <Input
            value={subject}
            onChange={(event) => setSubject(event.target.value)}
            onKeyDown={(event) => {
              if (event.key === "Enter") event.preventDefault()
            }}
          />
        </div>
        <div className="grid gap-4 lg:grid-cols-2">
          <div className="space-y-2">
            <Label>{uiText("纯文本")}</Label>
            <Textarea
              value={bodyText}
              onChange={(event) => setBodyText(event.target.value)}
              className="min-h-64 font-mono text-sm"
            />
          </div>
          <div className="space-y-2">
            <Label>HTML</Label>
            <Textarea
              value={bodyHtml}
              onChange={(event) => setBodyHtml(event.target.value)}
              className="min-h-64 font-mono text-sm"
            />
          </div>
        </div>
        {(canUpdate || canReset) && (
          <div className="flex justify-end gap-2">
            {canReset && (
              <Button
                type="button"
                variant="outline"
                disabled={reset.isPending || save.isPending}
                onClick={() => setConfirmReset(true)}
              >
                {reset.isPending ? uiText("恢复中...") : uiText("恢复默认")}
              </Button>
            )}
            {canUpdate && (
              <Button
                type="button"
                disabled={save.isPending || reset.isPending}
                onClick={() => save.mutate()}
              >
                {save.isPending ? uiText("保存中...") : uiText("保存模板")}
              </Button>
            )}
          </div>
        )}
        <ConfirmDialog
          open={confirmReset}
          title={uiText("恢复默认模板？")}
          description={uiMessage("将覆盖「{0}」当前的主题与正文，恢复为内置内容，且无法撤销。", [
            selected.name,
          ])}
          confirmText={uiText("恢复默认")}
          destructive
          pending={reset.isPending}
          onOpenChange={setConfirmReset}
          onConfirm={() => {
            setConfirmReset(false)
            reset.mutate()
          }}
        />
      </CardContent>
    </Card>
  )
}

function AdminMessageDialog({
  message,
  loading,
  open,
  onOpenChange,
}: {
  message?: MailMessage
  loading: boolean
  open: boolean
  onOpenChange: (open: boolean) => void
}) {
  useUiLanguage()
  const cidImages = React.useMemo(
    () =>
      message
        ? inlineImageSources(
            message,
            (attachment) => `/api/admin/attachments/${encodeURIComponent(attachment.id)}?inline=1`
          )
        : {},
    [message]
  )

  return (
    <Dialog open={open} onOpenChange={onOpenChange}>
      <DialogContent className="max-h-[86vh] overflow-y-auto sm:max-w-4xl">
        <DialogHeader>
          <DialogTitle>
            {loading ? uiText("加载中...") : message?.subject || uiText("邮件详情")}
          </DialogTitle>
        </DialogHeader>
        {message && (
          <div className="space-y-5">
            <div className="grid gap-3 rounded-lg bg-muted/30 p-4 text-sm md:grid-cols-2">
              <MessageMeta
                label={uiText("所属邮箱")}
                value={message.mailboxAddress || message.recipientAddress || ""}
              />
              <MessageMeta label={uiText("所属用户")} value={message.ownerEmail || ""} />
              <MessageMeta label={uiText("发件人")} value={adminSenderTitle(message)} />
              <MessageMeta
                label={uiText("收件人")}
                value={message.recipientAddress || message.to?.join(", ") || ""}
              />
              <MessageMeta label={uiText("文件夹")} value={folderName(message.folder)} />
              <MessageMeta label={uiText("时间")} value={formatDate(message.receivedAt)} />
            </div>
            <div className="overflow-hidden rounded-lg border">
              <MailHtmlFrame
                bodyHtml={message.bodyHtml}
                bodyText={message.bodyText || message.snippet}
                cidImages={cidImages}
              />
            </div>
            {message.attachments && message.attachments.length > 0 && (
              <div className="rounded-lg bg-muted/30 p-4">
                <div className="mb-3 font-medium">{uiText("附件")}</div>
                <div className="space-y-2">
                  {message.attachments.map((attachment) => (
                    <Button
                      asChild
                      variant="ghost"
                      className="h-auto w-full justify-between bg-card p-3 text-sm font-normal"
                      key={attachment.id}
                    >
                      <a
                        href={`/api/admin/attachments/${encodeURIComponent(attachment.id)}`}
                        download={attachment.filename}
                      >
                        <span className="truncate">{attachment.filename}</span>
                        <span className="text-muted-foreground">
                          {formatBytes(attachment.sizeBytes)}
                        </span>
                      </a>
                    </Button>
                  ))}
                </div>
              </div>
            )}
          </div>
        )}
      </DialogContent>
    </Dialog>
  )
}

function MessageMeta({ label, value }: { label: string; value: string }) {
  useUiLanguage()

  return (
    <div className="min-w-0">
      <div className="text-xs text-muted-foreground">{uiText(label)}</div>
      <div className="truncate font-medium">{value || "-"}</div>
    </div>
  )
}

function folderName(folder: string) {
  const labels: Record<string, string> = {
    Inbox: "收件箱",
    Sent: "已发送",
    Drafts: "草稿箱",
    Archive: "归档",
    Spam: "垃圾邮件",
    Trash: "回收站",
    Unregistered: "未注册收件",
  }
  return labels[folder] ? uiText(labels[folder]) : folder
}

function adminSenderDisplayName(message: MailMessage) {
  const fromName = decodeMimeHeader(message.fromName?.trim() || "")
  if (fromName) return fromName
  const text = decodeMimeHeader(message.from.trim())
  const namedAddress = text.match(/^"?([^"<]+?)"?\s*<[^>]+>$/)
  const name = namedAddress?.[1]?.trim()
  if (name) return name
  const address = text.match(/<([^>]+)>/)?.[1]?.trim() || text
  return address.split("@")[0]?.trim() || text || uiText("未知发件人")
}

// 收件人与邮箱地址一致时不再重复展示（投递到本地邮箱的常态）；别名/未注册收件等
// 两者不同的场景仍保留两处信息。
function adminMessageRecipientSummary(message: MailMessage): {
  text: string
  sameAsMailbox: boolean
} {
  const text = message.recipientAddress || message.to?.join(", ") || ""
  const mailbox = message.mailboxAddress || ""
  return {
    text,
    sameAsMailbox: !!text && !!mailbox && text.toLowerCase() === mailbox.toLowerCase(),
  }
}

function adminSenderTitle(message: MailMessage) {
  const name = decodeMimeHeader(message.fromName?.trim() || "")
  const from = decodeMimeHeader(message.from)
  return name ? `${name} <${from}>` : from
}

const sendAuditEvents = ["accepted", "queued", "retry", "delivered", "failed", "canceled"]

function sendAuditEventLabel(event: string) {
  switch (event) {
    case "accepted":
      return "已接受"
    case "queued":
      return "已入队"
    case "retry":
      return "重试"
    case "delivered":
      return "已投递"
    case "failed":
      return "失败"
    case "canceled":
      return "已取消"
    default:
      return event || "-"
  }
}

function sendAuditTone(event?: string): StatusTone {
  if (event === "failed") return "danger"
  if (event === "retry" || event === "queued") return "warning"
  if (event === "delivered") return "success"
  if (event === "accepted") return "info"
  return "muted"
}

function dnsTone(status: string): StatusTone {
  if (status === "ok") return "success"
  if (status === "unknown") return "warning"
  if (status === "error") return "danger"
  return "muted"
}

function queueTone(status: string): StatusTone {
  if (status === "failed") return "danger"
  if (status === "delivered") return "success"
  if (status === "pending" || status === "queued") return "info"
  if (status === "sending" || status === "retrying") return "warning"
  return "muted"
}

function Stat({
  icon,
  label,
  value,
}: {
  icon: React.ReactNode
  label: string
  value: React.ReactNode
}) {
  useUiLanguage()

  return (
    <Card className="h-full">
      <CardContent className="flex h-full items-center gap-3 p-4 sm:gap-4 sm:p-5">
        <div className="grid h-9 w-9 shrink-0 place-items-center rounded-lg bg-muted/60 text-muted-foreground ring-1 ring-inset ring-border/50 sm:h-10 sm:w-10">
          {icon}
        </div>
        <div className="min-w-0">
          <div className="truncate text-xl font-semibold tracking-tight tabular-nums sm:text-2xl">
            {value}
          </div>
          <div className="text-xs leading-4 text-muted-foreground">{uiText(label)}</div>
        </div>
      </CardContent>
    </Card>
  )
}
function InfoBox({ label, value }: { label: string; value: React.ReactNode }) {
  useUiLanguage()

  return (
    <div className="rounded-lg bg-muted/30 p-4">
      <div className="text-xl font-semibold tracking-tight tabular-nums sm:text-2xl">{value}</div>
      <div className="mt-1 text-xs text-muted-foreground">{uiText(label)}</div>
    </div>
  )
}
function Empty({ text }: { text: string }) {
  useUiLanguage()

  return (
    <div className="rounded-lg border border-dashed border-border/80 bg-muted/20 p-8 text-center text-sm text-muted-foreground">
      {uiText(text)}
    </div>
  )
}
function ListSkeleton() {
  return (
    <div className="space-y-3">
      {Array.from({ length: 3 }).map((_, idx) => (
        <Skeleton key={idx} className="h-14 w-full" />
      ))}
    </div>
  )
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
function invalidateAdmin(qc: ReturnType<typeof useQueryClient>) {
  qc.invalidateQueries({ queryKey: ["admin"] })
  qc.invalidateQueries({ queryKey: ["mailboxes"] })
  qc.invalidateQueries({ queryKey: ["me"] })
}

function UserMailboxCell({ user }: { user: AdminUser }) {
  useUiLanguage()

  const mailboxes = user.mailboxes || []
  if (mailboxes.length === 0)
    return <span className="text-muted-foreground">{uiText("未绑定")}</span>
  if (mailboxes.length === 1 && mailboxes[0].toLowerCase() === user.email.toLowerCase()) {
    return (
      <span className="text-sm text-muted-foreground" data-user-mailboxes>
        {uiText("同登录邮箱")}
      </span>
    )
  }
  return (
    <div
      className="flex max-w-md min-w-0 items-center gap-1.5"
      title={mailboxes.join("、")}
      data-user-mailboxes
    >
      <Badge variant="outline" className="max-w-44 truncate font-normal">
        {mailboxes[0]}
      </Badge>
      {mailboxes.length > 1 && (
        <Badge variant="secondary" className="shrink-0">
          +{mailboxes.length - 1}
        </Badge>
      )}
    </div>
  )
}

function UserSecurityBadge({ user }: { user: AdminUser }) {
  useUiLanguage()
  return (
    <StatusBadge
      tone={user.twoFactorEnabled ? "success" : "muted"}
      dot={false}
      className="whitespace-nowrap"
    >
      <ShieldCheck className="h-3 w-3" aria-hidden="true" />
      {uiText(user.twoFactorEnabled ? "双因素认证已启用" : "双因素认证未启用")}
    </StatusBadge>
  )
}

function UserDetailsDialog({
  user,
  onClose,
  onRestoreFocus,
}: {
  user: AdminUser
  onClose: () => void
  onRestoreFocus: () => void
}) {
  useUiLanguage()
  const limits = user.limits
  const mailboxLimit = limits.maxMailboxes > 0 ? limits.maxMailboxes + user.mailboxQuotaBonus : 0
  const permissions = groupPermissionCatalog(
    (user.permissions || [])
      .filter((key) => Object.prototype.hasOwnProperty.call(permissionMessages, key))
      .map((key) => localizePermissionInfo({ key, ...permissionMessages[key] }))
  )
  const fields: { label: string; value: React.ReactNode }[] = [
    { label: "用户 ID", value: user.id },
    { label: "显示名称", value: user.displayName || "—" },
    { label: "登录邮箱", value: user.email },
    { label: "创建时间", value: formatDateTime(user.createdAt) },
    { label: "身份", value: <RoleBadge user={user} /> },
    { label: "状态", value: uiText(user.disabled ? "停用" : "正常") },
    { label: "双因素认证", value: uiText(user.twoFactorEnabled ? "已启用" : "未启用") },
    { label: "权限组", value: <UserPermissionGroupsCell user={user} /> },
  ]
  const quotaFields = [
    { label: "已用邮箱额度", value: uiText("{0}", [user.mailboxCount]) },
    { label: "累计创建邮箱", value: uiText("{0}", [user.mailboxesCreatedTotal]) },
    { label: "额外邮箱额度", value: uiText("{0}", [user.mailboxQuotaBonus]) },
    { label: "邮箱数量上限", value: limitText(mailboxLimit, "").trim() },
    { label: "每日新建邮箱上限", value: limitText(limits.maxMailboxesPerDay, "").trim() },
    { label: "附件上限 MB", value: limitText(limits.maxAttachmentMb, "").trim() },
    { label: "SMTP 每日收件人数", value: limitText(limits.smtpDailyLimit, "").trim() },
    { label: "SMTP 每分钟封数", value: limitText(limits.smtpMinuteLimit, "").trim() },
    { label: "IMAP 每分钟命令数", value: limitText(limits.imapMinuteLimit, "").trim() },
    { label: "POP3 每分钟命令数", value: limitText(limits.pop3MinuteLimit, "").trim() },
  ]
  return (
    <Dialog
      open
      onOpenChange={(open) => {
        if (!open) onClose()
      }}
    >
      <DialogContent
        className="max-h-[90svh] overflow-y-auto sm:max-w-2xl"
        aria-describedby={undefined}
        data-blue-mail-i18n-ignore
        onCloseAutoFocus={(event) => {
          event.preventDefault()
          onRestoreFocus()
        }}
      >
        <DialogHeader>
          <DialogTitle>{uiText("用户详情")}</DialogTitle>
        </DialogHeader>
        <dl className="grid gap-4 sm:grid-cols-2">
          {fields.map(({ label, value }) => (
            <div key={label} className="min-w-0 space-y-1">
              <dt className="text-sm text-muted-foreground">{uiText(label)}</dt>
              <dd className="break-all text-sm font-medium">{value}</dd>
            </div>
          ))}
        </dl>
        <Separator />
        <section className="space-y-3">
          <h3 className="font-medium">{uiText("绑定邮箱（{0}）", [user.mailboxCount])}</h3>
          {user.mailboxes?.length ? (
            <div className="flex flex-wrap gap-2">
              {user.mailboxes.map((mailbox) => (
                <Badge key={mailbox} variant="outline" className="break-all font-normal">
                  {mailbox}
                </Badge>
              ))}
            </div>
          ) : (
            <div className="text-sm text-muted-foreground">{uiText("未绑定")}</div>
          )}
        </section>
        <Separator />
        <section className="space-y-3">
          <h3 className="font-medium">{uiText("配额与限制")}</h3>
          <div className="flex flex-wrap gap-2">
            <Badge variant="outline">{uiText("按当前拥有邮箱数计算")}</Badge>
            <Badge variant="outline">{uiText("删除邮箱会释放总额度")}</Badge>
          </div>
          <dl className="grid gap-3 sm:grid-cols-2">
            {quotaFields.map(({ label, value }) => (
              <div
                key={label}
                className="flex items-center justify-between gap-3 rounded-lg bg-muted/30 p-3 text-sm"
              >
                <dt className="text-muted-foreground">{uiText(label)}</dt>
                <dd className="shrink-0 font-medium">{value}</dd>
              </div>
            ))}
          </dl>
        </section>
        <Separator />
        <section className="space-y-3">
          <h3 className="font-medium">{uiText("已授予权限")}</h3>
          {user.disabled && (
            <StatusBadge tone="warning">{uiText("账号已停用，权限暂不可用")}</StatusBadge>
          )}
          {permissions.length ? (
            permissions.map(({ category, items }) => (
              <div key={category} className="space-y-2">
                <h4 className="text-sm text-muted-foreground">{category}</h4>
                <div className="flex flex-wrap gap-1">
                  {items.map((item) => (
                    <Badge key={item.key} variant="secondary" className="font-normal">
                      {item.label}
                    </Badge>
                  ))}
                </div>
              </div>
            ))
          ) : (
            <div className="text-sm text-muted-foreground">{uiText("未授予权限")}</div>
          )}
        </section>
        <DialogFooter>
          <Button variant="outline" onClick={onClose}>
            {uiText("关闭")}
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  )
}

function UserPermissionGroupsCell({ user }: { user: AdminUser }) {
  useUiLanguage()

  const groups = user.permissionGroups || []
  if (groups.length === 0)
    return <span className="text-muted-foreground">{uiText("普通用户")}</span>
  return (
    <div className="flex max-w-md flex-wrap gap-1">
      {groups.map((group) => (
        <Badge
          key={group.id}
          variant={group.id === "pg_super_admin" ? "default" : "secondary"}
          className="font-normal"
        >
          {group.id === "pg_super_admin" || group.id === "pg_regular_user"
            ? uiText(group.name)
            : group.name}
        </Badge>
      ))}
    </div>
  )
}

function assignableUserGroupIDs(user: AdminUser) {
  return (user.permissionGroupIds || []).filter(
    (id) => id !== "pg_super_admin" && id !== "pg_regular_user"
  )
}

function PermissionGroupPicker({
  groups,
  value,
  onChange,
}: {
  groups: PermissionGroup[]
  value: string[]
  onChange: (value: string[]) => void
}) {
  useUiLanguage()

  function toggle(groupID: string, checked: boolean) {
    onChange(
      checked ? Array.from(new Set([...value, groupID])) : value.filter((id) => id !== groupID)
    )
  }
  return (
    <div className="space-y-2">
      <Label>{uiText("权限组")}</Label>
      <div className="grid gap-2 md:grid-cols-2">
        {groups.map((group) => {
          const checked = value.includes(group.id)
          return (
            <label
              key={group.id}
              className="flex min-h-16 items-start gap-3 rounded-lg border border-border/70 bg-muted/20 px-3 py-2 transition-colors hover:bg-muted/40"
            >
              <Checkbox
                checked={checked}
                onCheckedChange={(next) => toggle(group.id, next === true)}
              />
              <span className="min-w-0">
                <span className="block text-sm font-medium">
                  {group.id === "pg_super_admin" || group.id === "pg_regular_user"
                    ? uiText(group.name)
                    : group.name}
                </span>
                <span className="line-clamp-2 text-xs text-muted-foreground">
                  {group.system ? uiText(group.description) : group.description}
                </span>
              </span>
            </label>
          )
        })}
      </div>
      {groups.length === 0 && <Empty text={uiText("暂无可分配权限组")} />}
    </div>
  )
}

function RoleBadge({ user }: { user: AdminUser }) {
  useUiLanguage()

  return (
    <div className="flex flex-wrap items-center gap-1">
      <Badge
        variant={user.role === "admin" ? "default" : "secondary"}
        className="whitespace-nowrap"
      >
        {user.role === "admin" ? uiText("超级管理员") : uiText("普通用户")}
      </Badge>
      {user.protected && (
        <span
          className="whitespace-nowrap text-xs text-muted-foreground"
          title={uiText("默认账号")}
        >
          · {uiText("默认")}
        </span>
      )}
    </div>
  )
}

function UserActions({
  user,
  permissionGroups,
  onDelete,
}: {
  user: AdminUser
  permissionGroups: PermissionGroup[]
  onDelete?: () => void
}) {
  useUiLanguage()

  const me = useMe()
  const currentUser = me.data?.user
  const qc = useQueryClient()
  const { toast } = useToast()
  const [editOpen, setEditOpen] = React.useState(false)
  const [passwordOpen, setPasswordOpen] = React.useState(false)
  const [pendingStatus, setPendingStatus] = React.useState<boolean | null>(null)
  const [pendingRoleChange, setPendingRoleChange] = React.useState<"admin" | "user" | null>(null)
  const [resetTwoFactorOpen, setResetTwoFactorOpen] = React.useState(false)
  const canUpdate = hasPermission(currentUser, "admin.users.update")
  // 目标是超级管理员时，只有超级管理员才能对其做敏感操作（停用/重置密码/重置 2FA）。
  // 后端必须有同等校验，这里只是不暴露入口。
  const canManageTarget = user.role !== "admin" || currentUser?.role === "admin"
  const canChangeStatus = canUpdate && canManageTarget
  // 角色变更（提权/降权）仅限超级管理员。
  const canChangeRole = canUpdate && currentUser?.role === "admin"
  const canResetPassword = hasPermission(currentUser, "admin.users.reset_password")
  const resetTwoFactor = useMutation({
    mutationFn: (currentPassword: string) => api.resetUserTwoFactor(user.id, currentPassword),
    onSuccess: () => {
      setResetTwoFactorOpen(false)
      invalidateAdmin(qc)
      toast({
        title: uiText("已重置双因素认证"),
        description: uiText("该用户的会话与 API Token 已同时失效"),
      })
    },
    onError: (e) => toast({ title: uiText("重置失败"), description: errorMessage(e) }),
  })
  const update = useMutation({
    mutationFn: (payload: {
      // 省略 displayName / permissionGroupIds 表示保持原值。
      displayName?: string
      role: "admin" | "user"
      disabled: boolean
      permissionGroupIds?: string[]
      currentPassword?: string
    }) => api.updateUser(user.id, payload),
    onSuccess: () => {
      setPendingStatus(null)
      setPendingRoleChange(null)
      invalidateAdmin(qc)
      toast({ title: uiText("用户已更新") })
    },
    onError: (e) => toast({ title: uiText("更新失败"), description: errorMessage(e) }),
  })
  // 只提交这次真的要改的字段。整份行快照会把并发管理员改过的显示名、
  // 权限组按旧值写回去，而且不会有任何提示。
  function quickPatch(
    patch: Partial<{ role: "admin" | "user"; disabled: boolean }>,
    currentPassword?: string
  ) {
    update.mutate({
      role: patch.role || user.role,
      disabled: patch.disabled ?? user.disabled,
      currentPassword: patch.role ? currentPassword || "" : undefined,
    })
  }
  if (!canUpdate && !canResetPassword && !onDelete) return null
  return (
    <div className="flex shrink-0 items-center justify-end gap-1" data-row-actions="user">
      {canChangeStatus && (
        <Button
          variant="outline"
          size="sm"
          className="w-[4.75rem] px-0"
          disabled={user.protected || update.isPending}
          title={user.protected ? uiText("默认管理员不可停用") : undefined}
          aria-label={uiText(user.disabled ? "启用用户：{0}" : "停用用户：{0}", [user.email])}
          onClick={() => setPendingStatus(!user.disabled)}
        >
          {user.protected ? uiText("不可停用") : user.disabled ? uiText("启用") : uiText("停用")}
        </Button>
      )}
      <DropdownMenu>
        <DropdownMenuTrigger asChild>
          <Button
            variant="ghost"
            size="icon"
            className="h-8 w-8 text-muted-foreground hover:text-foreground"
            disabled={update.isPending}
            aria-label={uiText("用户操作：{0}", [user.email])}
          >
            <MoreHorizontal className="h-4 w-4" />
          </Button>
        </DropdownMenuTrigger>
        <DropdownMenuContent align="end">
          {canUpdate && (
            <DropdownMenuItem onSelect={() => setEditOpen(true)}>
              {uiText("编辑用户")}
            </DropdownMenuItem>
          )}
          {canResetPassword && canManageTarget && (
            <DropdownMenuItem onSelect={() => setPasswordOpen(true)}>
              {uiText("重置密码")}
            </DropdownMenuItem>
          )}
          {canResetPassword && canManageTarget && user.twoFactorEnabled && (
            <DropdownMenuItem
              disabled={resetTwoFactor.isPending}
              onSelect={() => setResetTwoFactorOpen(true)}
            >
              {uiText("重置双因素认证")}
            </DropdownMenuItem>
          )}
          {!user.protected && canChangeRole && (
            <>
              <DropdownMenuSeparator />
              <DropdownMenuItem
                onSelect={() => setPendingRoleChange(user.role === "admin" ? "user" : "admin")}
              >
                {user.role === "admin" ? uiText("设为普通用户") : uiText("设为超级管理员")}
              </DropdownMenuItem>
            </>
          )}
          {!user.protected && onDelete && (
            <>
              <DropdownMenuSeparator />
              <DropdownMenuItem className="text-destructive" onSelect={onDelete}>
                {uiText("删除用户")}
              </DropdownMenuItem>
            </>
          )}
        </DropdownMenuContent>
      </DropdownMenu>
      <ConfirmDialog
        open={pendingStatus !== null}
        title={uiMessage(pendingStatus ? "确认停用用户 {0}？" : "确认启用用户 {0}？", [user.email])}
        confirmText={pendingStatus ? "停用用户" : "启用用户"}
        destructive={pendingStatus === true}
        pending={update.isPending}
        onOpenChange={(open) => {
          if (!open && !update.isPending) setPendingStatus(null)
        }}
        onConfirm={() => {
          if (pendingStatus !== null && canChangeStatus && !user.protected && !update.isPending)
            quickPatch({ disabled: pendingStatus })
        }}
      />
      <ConfirmDialog
        open={resetTwoFactorOpen}
        title={uiMessage("重置 {0} 的双因素认证？", [user.email])}
        description="该用户的所有会话与 API Token 会立即失效，需要重新绑定验证器才能再次登录。"
        confirmText="重置双因素"
        destructive
        pending={resetTwoFactor.isPending}
        requirePassword
        onOpenChange={(open) => {
          if (!open && !resetTwoFactor.isPending) setResetTwoFactorOpen(false)
        }}
        onConfirm={(password) => {
          if (!resetTwoFactor.isPending) resetTwoFactor.mutate(password || "")
        }}
      />
      <ConfirmDialog
        open={pendingRoleChange !== null}
        title={uiMessage(
          pendingRoleChange === "admin" ? "将 {0} 设为超级管理员？" : "将 {0} 设为普通用户？",
          [user.email]
        )}
        description={
          pendingRoleChange === "admin"
            ? "超级管理员拥有全部管理权限，可管理所有用户、邮箱和系统设置。"
            : "该用户将失去全部管理权限，只能使用自己的邮箱。"
        }
        confirmText={pendingRoleChange === "admin" ? "设为超级管理员" : "设为普通用户"}
        destructive={pendingRoleChange === "user"}
        requirePassword
        pending={update.isPending}
        onOpenChange={(open) => {
          if (!open && !update.isPending) setPendingRoleChange(null)
        }}
        onConfirm={(password) => {
          if (pendingRoleChange !== null && !user.protected && !update.isPending)
            quickPatch({ role: pendingRoleChange }, password || "")
        }}
      />
      {canUpdate && (
        <EditUserDialog
          user={user}
          permissionGroups={permissionGroups}
          open={editOpen}
          onOpenChange={setEditOpen}
        />
      )}
      {canResetPassword && (
        <ResetPasswordDialog user={user} open={passwordOpen} onOpenChange={setPasswordOpen} />
      )}
    </div>
  )
}

function CreateUserDialog({ permissionGroups }: { permissionGroups: PermissionGroup[] }) {
  useUiLanguage()

  const qc = useQueryClient()
  const { toast } = useToast()
  const [open, setOpen] = React.useState(false)
  const [role, setRole] = React.useState<"admin" | "user">("user")
  const [status, setStatus] = React.useState("active")
  const [permissionGroupIds, setPermissionGroupIds] = React.useState<string[]>([])
  const create = useMutation({
    mutationFn: (form: FormData) =>
      api.createUser({
        email: String(form.get("email") || ""),
        displayName: String(form.get("displayName") || ""),
        password: String(form.get("password") || ""),
        currentPassword: String(form.get("currentPassword") || ""),
        role,
        disabled: status === "disabled",
        permissionGroupIds: role === "user" ? permissionGroupIds : [],
      }),
    onSuccess: () => {
      invalidateAdmin(qc)
      setOpen(false)
      setPermissionGroupIds([])
      setRole("user")
      setStatus("active")
      toast({ title: uiText("用户已创建") })
    },
    onError: (e) => toast({ title: uiText("创建失败"), description: errorMessage(e) }),
  })
  return (
    <Dialog
      open={open}
      onOpenChange={(nextOpen) => {
        if (!nextOpen && create.isPending) return
        setOpen(nextOpen)
      }}
    >
      <DialogTrigger asChild>
        <Button size="sm">
          <Plus className="h-4 w-4" />
          {uiText("用户")}
        </Button>
      </DialogTrigger>
      <DialogContent>
        <DialogHeader>
          <DialogTitle>{uiText("创建用户")}</DialogTitle>
        </DialogHeader>
        <form
          className="space-y-4"
          onSubmit={(event) => {
            event.preventDefault()
            if (create.isPending) return
            create.mutate(new FormData(event.currentTarget))
          }}
        >
          <Field
            name="email"
            label={uiText("登录邮箱")}
            type="email"
            placeholder="user@example.com"
          />
          <Field
            name="displayName"
            label={uiText("显示名称")}
            placeholder={uiText("用户名称")}
            maxLength={80}
          />
          <Field name="password" label={uiText("初始密码")} type="password" minLength={8} />
          <Field
            name="currentPassword"
            label={uiText("你的当前密码（确认操作）")}
            type="password"
          />
          <div className="grid grid-cols-2 gap-3">
            <SelectField
              label={uiText("身份")}
              value={role}
              onValueChange={(value) => setRole(value as "admin" | "user")}
              items={[
                ["user", "普通用户"],
                ["admin", "超级管理员"],
              ]}
            />
            <SelectField
              label={uiText("状态")}
              value={status}
              onValueChange={setStatus}
              items={[
                ["active", "正常"],
                ["disabled", "停用"],
              ]}
            />
          </div>
          {role === "user" && (
            <PermissionGroupPicker
              groups={permissionGroups}
              value={permissionGroupIds}
              onChange={setPermissionGroupIds}
            />
          )}
          <DialogFooter>
            <Button disabled={create.isPending}>
              {create.isPending ? uiText("创建中...") : uiText("创建")}
            </Button>
          </DialogFooter>
        </form>
      </DialogContent>
    </Dialog>
  )
}

function MailboxActions({
  mailbox,
  users,
  canUpdate,
  onDelete,
}: {
  mailbox: MailboxType
  users: AdminUser[]
  canUpdate: boolean
  onDelete?: () => void
}) {
  useUiLanguage()

  const [open, setOpen] = React.useState(false)
  if (!canUpdate && !onDelete) return null
  return (
    <>
      <div className="flex justify-end" data-row-actions="mailbox">
        <DropdownMenu>
          <DropdownMenuTrigger asChild>
            <Button
              variant="ghost"
              size="icon"
              className="h-8 w-8 text-muted-foreground hover:text-foreground"
              aria-label={uiText("邮箱操作：{0}", [mailbox.address])}
              title={uiText("邮箱操作")}
            >
              <MoreHorizontal className="h-4 w-4" />
            </Button>
          </DropdownMenuTrigger>
          <DropdownMenuContent align="end">
            {canUpdate && (
              <DropdownMenuItem onSelect={() => setOpen(true)}>
                {uiText("编辑邮箱")}
              </DropdownMenuItem>
            )}
            {canUpdate && onDelete && <DropdownMenuSeparator />}
            {onDelete && (
              <DropdownMenuItem className="text-destructive" onSelect={onDelete}>
                {uiText("删除邮箱")}
              </DropdownMenuItem>
            )}
          </DropdownMenuContent>
        </DropdownMenu>
      </div>
      {canUpdate && (
        <EditMailboxDialog mailbox={mailbox} users={users} open={open} onOpenChange={setOpen} />
      )}
    </>
  )
}

function AliasActions({
  alias,
  onToggle,
  onDelete,
}: {
  alias: Alias
  onToggle?: () => void
  onDelete?: () => void
}) {
  useUiLanguage()

  if (!onToggle && !onDelete) return null
  return (
    <div className="flex justify-end" data-row-actions="alias">
      <DropdownMenu>
        <DropdownMenuTrigger asChild>
          <Button
            variant="ghost"
            size="icon"
            className="h-8 w-8 text-muted-foreground hover:text-foreground"
            aria-label={uiText("别名操作：{0}", [alias.source])}
            title={uiText("别名操作")}
          >
            <MoreHorizontal className="h-4 w-4" />
          </Button>
        </DropdownMenuTrigger>
        <DropdownMenuContent align="end">
          {onToggle && (
            <DropdownMenuItem onSelect={onToggle}>
              {alias.enabled ? uiText("停用") : uiText("启用")}
            </DropdownMenuItem>
          )}
          {onToggle && onDelete && <DropdownMenuSeparator />}
          {onDelete && (
            <DropdownMenuItem className="text-destructive" onSelect={onDelete}>
              {uiText("删除别名")}
            </DropdownMenuItem>
          )}
        </DropdownMenuContent>
      </DropdownMenu>
    </div>
  )
}

function EditUserDialog({
  user,
  permissionGroups,
  open,
  onOpenChange,
}: {
  user: AdminUser
  permissionGroups: PermissionGroup[]
  open: boolean
  onOpenChange: (open: boolean) => void
}) {
  useUiLanguage()

  const qc = useQueryClient()
  const { toast } = useToast()
  const [role, setRole] = React.useState(user.role)
  const [disabled, setDisabled] = React.useState(user.disabled ? "disabled" : "active")
  const [permissionGroupIds, setPermissionGroupIds] = React.useState<string[]>(
    assignableUserGroupIDs(user)
  )
  React.useEffect(() => {
    setRole(user.role)
    setDisabled(user.disabled ? "disabled" : "active")
    setPermissionGroupIds(assignableUserGroupIDs(user))
  }, [user, open])
  const roleChanged = role !== user.role
  const mut = useMutation({
    mutationFn: (form: FormData) =>
      api.updateUser(user.id, {
        displayName: String(form.get("displayName") || ""),
        role,
        disabled: disabled === "disabled",
        permissionGroupIds: role === "user" ? permissionGroupIds : [],
        currentPassword: roleChanged ? String(form.get("currentPassword") || "") : undefined,
      }),
    onSuccess: () => {
      invalidateAdmin(qc)
      onOpenChange(false)
      toast({ title: uiText("用户已更新") })
    },
    onError: (e) => toast({ title: uiText("更新失败"), description: errorMessage(e) }),
  })
  return (
    <Dialog
      open={open}
      onOpenChange={(nextOpen) => {
        if (!nextOpen && mut.isPending) return
        onOpenChange(nextOpen)
      }}
    >
      <DialogContent>
        <DialogHeader>
          <DialogTitle>{uiText("编辑用户")}</DialogTitle>
        </DialogHeader>
        <form
          className="space-y-4"
          onSubmit={(e) => {
            e.preventDefault()
            if (mut.isPending) return
            mut.mutate(new FormData(e.currentTarget))
          }}
        >
          <Field name="email" label={uiText("登录邮箱")} value={user.email} readOnly />
          <Field
            name="displayName"
            label={uiText("显示名称")}
            defaultValue={user.displayName}
            maxLength={80}
          />
          <div className="grid grid-cols-2 gap-3">
            <SelectField
              label={uiText("身份")}
              value={role}
              onValueChange={(value) => setRole(value as "admin" | "user")}
              items={[
                ["user", "普通用户"],
                ["admin", "超级管理员"],
              ]}
              disabled={user.protected}
            />
            <SelectField
              label={uiText("状态")}
              value={disabled}
              onValueChange={setDisabled}
              items={[
                ["active", "正常"],
                ["disabled", "停用"],
              ]}
              disabled={user.protected}
            />
          </div>
          {roleChanged && (
            <Field
              name="currentPassword"
              label={uiText("你的当前密码（确认身份变更）")}
              type="password"
              required
            />
          )}
          {role === "user" && !user.protected && (
            <PermissionGroupPicker
              groups={permissionGroups}
              value={permissionGroupIds}
              onChange={setPermissionGroupIds}
            />
          )}
          <DialogFooter>
            <Button disabled={mut.isPending}>
              {mut.isPending ? uiText("保存中...") : uiText("保存")}
            </Button>
          </DialogFooter>
        </form>
      </DialogContent>
    </Dialog>
  )
}

function ResetPasswordDialog({
  user,
  open,
  onOpenChange,
}: {
  user: AdminUser
  open: boolean
  onOpenChange: (open: boolean) => void
}) {
  useUiLanguage()

  const { toast } = useToast()
  const mut = useMutation({
    mutationFn: (form: FormData) =>
      api.resetUserPassword(
        user.id,
        String(form.get("password") || ""),
        String(form.get("currentPassword") || "")
      ),
    onSuccess: () => {
      onOpenChange(false)
      formRef.current?.reset()
      toast({ title: uiText("密码已重置") })
    },
    onError: (e) => toast({ title: uiText("重置失败"), description: errorMessage(e) }),
  })
  const formRef = React.useRef<HTMLFormElement>(null)
  return (
    <Dialog
      open={open}
      onOpenChange={(nextOpen) => {
        if (!nextOpen && mut.isPending) return
        onOpenChange(nextOpen)
      }}
    >
      <DialogContent>
        <DialogHeader>
          <DialogTitle>{uiText("重置密码")}</DialogTitle>
        </DialogHeader>
        <form
          ref={formRef}
          className="space-y-4"
          onSubmit={(e) => {
            e.preventDefault()
            if (mut.isPending) return
            mut.mutate(new FormData(e.currentTarget))
          }}
        >
          <Field name="email" label={uiText("用户")} value={user.email} readOnly />
          <Field name="password" label={uiText("新密码")} type="password" minLength={8} />
          <Field
            name="currentPassword"
            label={uiText("你的当前密码（确认操作）")}
            type="password"
          />
          <DialogFooter>
            <Button disabled={mut.isPending}>
              {mut.isPending ? uiText("重置中...") : uiText("重置")}
            </Button>
          </DialogFooter>
        </form>
      </DialogContent>
    </Dialog>
  )
}

function EditMailboxDialog({
  mailbox,
  users,
  open,
  onOpenChange,
}: {
  mailbox: MailboxType
  users: AdminUser[]
  open: boolean
  onOpenChange: (open: boolean) => void
}) {
  useUiLanguage()

  const qc = useQueryClient()
  const { toast } = useToast()
  const [userId, setUserId] = React.useState(mailbox.userId)
  const [status, setStatus] = React.useState(mailbox.status)
  // 待确认的保存：改归属会不可逆地清掉旧主人那侧的数据，先算清再问一次。
  const [pendingSave, setPendingSave] = React.useState<{ form: FormData; quotaMb: number } | null>(
    null
  )
  React.useEffect(() => {
    setUserId(mailbox.userId)
    setStatus(mailbox.status)
    setPendingSave(null)
  }, [mailbox, open])
  const ownerChanged = userId !== mailbox.userId
  const transferImpact = useQuery({
    queryKey: ["admin", "mailbox-transfer-impact", mailbox.id],
    queryFn: () => api.mailboxTransferImpact(mailbox.id),
    enabled: open && ownerChanged,
  })
  const mut = useMutation({
    mutationFn: ({ form, quotaMb }: { form: FormData; quotaMb: number }) =>
      api.updateMailbox(mailbox.id, {
        userId,
        displayName: String(form.get("displayName") || ""),
        quotaMb,
        status,
      }),
    onSuccess: () => {
      invalidateAdmin(qc)
      setPendingSave(null)
      onOpenChange(false)
      toast({ title: uiText("邮箱已更新") })
    },
    onError: (e) => toast({ title: uiText("更新失败"), description: errorMessage(e) }),
  })
  return (
    <Dialog
      open={open}
      onOpenChange={(nextOpen) => {
        if (!nextOpen && mut.isPending) return
        onOpenChange(nextOpen)
      }}
    >
      <DialogContent>
        <DialogHeader>
          <DialogTitle>{uiText("编辑邮箱")}</DialogTitle>
        </DialogHeader>
        <form
          className="space-y-4"
          onSubmit={(e) => {
            e.preventDefault()
            if (mut.isPending) return
            const form = new FormData(e.currentTarget)
            const quotaMb = parseQuotaMb(form)
            if (quotaMb === null) {
              toast({
                title: uiText("配额无效"),
                description: uiText("配额请填 0 或正整数（0 为不限）"),
              })
              return
            }
            if (ownerChanged) {
              setPendingSave({ form, quotaMb })
              return
            }
            mut.mutate({ form, quotaMb })
          }}
        >
          <Field name="address" label={uiText("邮箱地址")} value={mailbox.address} readOnly />
          <SelectField
            label={uiText("归属用户")}
            value={userId}
            onValueChange={setUserId}
            items={users
              // 主人被停用后仍要显示当前主人（后端允许继续改显示名/配额/状态），
              // 只是不能再把邮箱改归属给停用用户。
              .filter((u) => !u.disabled || u.id === mailbox.userId)
              .map((u) => [u.id, u.disabled ? `${u.email}${uiText("（已停用）")}` : u.email])}
          />
          <div className="grid grid-cols-2 gap-3">
            <Field
              name="displayName"
              label={uiText("显示名称")}
              defaultValue={mailbox.displayName}
              maxLength={80}
            />
            <Field
              name="quotaMb"
              label={uiText("配额 MB（0 为不限）")}
              type="number"
              defaultValue={String(mailbox.quotaMb)}
            />
          </div>
          <SelectField
            label={uiText("状态")}
            value={status}
            onValueChange={(value) => setStatus(value as MailboxType["status"])}
            items={[
              ["active", "启用"],
              ["disabled", "停用"],
            ]}
          />
          <DialogFooter>
            <Button disabled={mut.isPending}>
              {mut.isPending ? uiText("保存中...") : uiText("保存")}
            </Button>
          </DialogFooter>
        </form>
      </DialogContent>
      <ConfirmDialog
        open={pendingSave !== null}
        title={uiMessage("把 {0} 转移给另一个用户？", [mailbox.address])}
        description={
          transferImpact.data
            ? [
                uiMessage("这次保存会立刻、不可逆地清掉旧主人这侧的数据：", []),
                uiMessage("· 删除 {0} 封从外部账号导入的本地邮件（远端原信不受影响）", [
                  transferImpact.data.importedMessages,
                ]),
                uiMessage("· 删除 {0} 个外部账号配置", [transferImpact.data.externalAccounts]),
                uiMessage("· 取消 {0} 封待发送邮件", [transferImpact.data.scheduledSends]),
                uiMessage("· 撤销 {0} 条共享", [transferImpact.data.activeShares]),
                uiMessage("取消后可以重新选择归属，不会改动任何数据。", []),
              ].join("\n")
            : transferImpact.isError
              ? uiMessage("无法读取影响范围，请关闭后重试。", [])
              : uiMessage("正在统计这次转移会清掉的数据…", [])
        }
        confirmText="确认转移"
        destructive
        pending={mut.isPending}
        onOpenChange={(next) => {
          if (!next && !mut.isPending) setPendingSave(null)
        }}
        onConfirm={() => {
          // #23：看不到影响范围（加载中/失败）时不允许执行不可逆转移。
          if (!transferImpact.data || transferImpact.isError) return
          if (pendingSave && !mut.isPending) mut.mutate(pendingSave)
        }}
      />
    </Dialog>
  )
}

function CreateDomainDialog() {
  useUiLanguage()

  const qc = useQueryClient()
  const { toast } = useToast()
  const [open, setOpen] = React.useState(false)
  const mut = useMutation({
    mutationFn: (form: FormData) => {
      const name = String(form.get("name") || "")
        .trim()
        .replace(/\.$/, "")
      // RFC 1035：总长 ≤253，单个标签 1-63；后端仍需权威校验。
      if (
        !name ||
        name.length > 253 ||
        name.split(".").some((label) => !label || label.length > 63)
      )
        return Promise.reject(
          new Error(uiText("域名过长或格式无效（总长不超过 253，每段不超过 63 个字符）"))
        )
      return api.createDomain(name)
    },
    onSuccess: () => {
      invalidateAdmin(qc)
      setOpen(false)
      toast({ title: uiText("域名已创建") })
    },
    onError: (e) => toast({ title: uiText("创建失败"), description: errorMessage(e) }),
  })
  return (
    <Dialog
      open={open}
      onOpenChange={(nextOpen) => {
        if (!nextOpen && mut.isPending) return
        setOpen(nextOpen)
      }}
    >
      <DialogTrigger asChild>
        <Button variant="outline">
          <Plus className="h-4 w-4" />
          {uiText("域名")}
        </Button>
      </DialogTrigger>
      <DialogContent>
        <DialogHeader>
          <DialogTitle>{uiText("添加域名")}</DialogTitle>
        </DialogHeader>
        <form
          className="space-y-4"
          onSubmit={(e) => {
            e.preventDefault()
            if (mut.isPending) return
            mut.mutate(new FormData(e.currentTarget))
          }}
        >
          <Field name="name" label={uiText("域名")} placeholder="example.com" maxLength={253} />
          <DialogFooter>
            <Button disabled={mut.isPending}>
              {mut.isPending ? uiText("创建中...") : uiText("创建")}
            </Button>
          </DialogFooter>
        </form>
      </DialogContent>
    </Dialog>
  )
}

function CreateMailboxDialog({ domains, users }: { domains: Domain[]; users: AdminUser[] }) {
  useUiLanguage()

  const qc = useQueryClient()
  const { toast } = useToast()
  const [open, setOpen] = React.useState(false)
  // 邮箱列表页不预先拉全量域名，打开「添加邮箱」弹窗时再拉（带缓存，重复打开不重复请求）。
  const dialogDomains = useQuery({
    queryKey: ["admin", "domains"],
    queryFn: api.domains,
    enabled: open,
    staleTime: 60_000,
  })
  const resolvedDomains = dialogDomains.data?.items ?? domains
  const [domainId, setDomainId] = React.useState("")
  const [userId, setUserId] = React.useState("")
  const activeUsers = users.filter((user) => !user.disabled)
  const selectedUserId = activeUsers.some((user) => user.id === userId) ? userId : ""
  React.useEffect(() => {
    if (!domainId && resolvedDomains[0]) setDomainId(resolvedDomains[0].id)
    const activeUser = users.find((user) => !user.disabled)
    if (!users.some((user) => user.id === userId && !user.disabled)) {
      setUserId(activeUser?.id || "")
    }
  }, [resolvedDomains, domainId, users, userId])
  const mut = useMutation({
    mutationFn: ({ form, quotaMb }: { form: FormData; quotaMb: number }) =>
      api.createMailbox({
        domainId,
        localPart: String(form.get("localPart")),
        displayName: String(form.get("displayName")),
        quotaMb,
        userId: selectedUserId,
      }),
    onSuccess: () => {
      invalidateAdmin(qc)
      setOpen(false)
      toast({ title: uiText("邮箱已创建") })
    },
    onError: (e) => toast({ title: uiText("创建失败"), description: errorMessage(e) }),
  })
  return (
    <Dialog
      open={open}
      onOpenChange={(nextOpen) => {
        if (!nextOpen && mut.isPending) return
        setOpen(nextOpen)
      }}
    >
      <DialogTrigger asChild>
        <Button>
          <Plus className="h-4 w-4" />
          {uiText("添加邮箱")}
        </Button>
      </DialogTrigger>
      <DialogContent aria-describedby={undefined} data-blue-mail-i18n-ignore>
        <DialogHeader>
          <DialogTitle>{uiText("添加邮箱")}</DialogTitle>
        </DialogHeader>
        <form
          className="space-y-4"
          onSubmit={(e) => {
            e.preventDefault()
            if (mut.isPending || !selectedUserId) return
            const form = new FormData(e.currentTarget)
            const quotaMb = parseQuotaMb(form)
            if (quotaMb === null) {
              toast({
                title: uiText("配额无效"),
                description: uiText("配额请填 0 或正整数（0 为不限）"),
              })
              return
            }
            mut.mutate({ form, quotaMb })
          }}
        >
          <DomainSelect domains={resolvedDomains} value={domainId} onChange={setDomainId} />
          <div className="grid grid-cols-2 gap-3">
            <Field name="localPart" label={uiText("账号")} placeholder="alice" />
            <Field name="displayName" label={uiText("显示名")} placeholder="Alice" maxLength={80} />
          </div>
          <SelectField
            label={uiText("所属用户")}
            value={selectedUserId}
            onValueChange={setUserId}
            items={activeUsers.map((user) => [user.id, user.email])}
            disabled={activeUsers.length === 0}
          />
          {activeUsers.length === 0 && <Empty text={uiText("请先在用户管理中创建并启用用户")} />}
          <Field
            name="quotaMb"
            label={uiText("配额 MB（0 为不限）")}
            type="number"
            defaultValue="1024"
          />
          <DialogFooter>
            <Button disabled={mut.isPending || !domainId || !selectedUserId}>
              {mut.isPending ? uiText("创建中...") : uiText("添加邮箱")}
            </Button>
          </DialogFooter>
        </form>
      </DialogContent>
    </Dialog>
  )
}

function CreateAliasDialog({ domains }: { domains: Domain[] }) {
  useUiLanguage()

  const qc = useQueryClient()
  const { toast } = useToast()
  const [open, setOpen] = React.useState(false)
  const [domainId, setDomainId] = React.useState("")
  React.useEffect(() => {
    if (!domainId && domains[0]) setDomainId(domains[0].id)
  }, [domains, domainId])
  const mut = useMutation({
    mutationFn: (form: FormData) =>
      api.createAlias({
        domainId,
        source: String(form.get("source")),
        destination: String(form.get("destination")),
        enabled: true,
      }),
    onSuccess: () => {
      invalidateAdmin(qc)
      setOpen(false)
      toast({ title: uiText("别名已创建") })
    },
    onError: (e) => toast({ title: uiText("创建失败"), description: errorMessage(e) }),
  })
  return (
    <Dialog
      open={open}
      onOpenChange={(nextOpen) => {
        if (!nextOpen && mut.isPending) return
        setOpen(nextOpen)
      }}
    >
      <DialogTrigger asChild>
        <Button size="sm">
          <Plus className="h-4 w-4" />
          {uiText("添加别名")}
        </Button>
      </DialogTrigger>
      <DialogContent>
        <DialogHeader>
          <DialogTitle>{uiText("创建别名/转发")}</DialogTitle>
        </DialogHeader>
        <form
          className="space-y-4"
          onSubmit={(e) => {
            e.preventDefault()
            if (mut.isPending) return
            mut.mutate(new FormData(e.currentTarget))
          }}
        >
          <DomainSelect domains={domains} value={domainId} onChange={setDomainId} />
          <Field
            name="source"
            label={uiText("来源")}
            placeholder={uiText("sales 或 sales@example.com")}
          />
          <Field name="destination" label={uiText("目标邮箱")} placeholder="alice@example.com" />
          <DialogFooter>
            <Button disabled={mut.isPending || !domainId}>
              {mut.isPending ? uiText("创建中...") : uiText("创建")}
            </Button>
          </DialogFooter>
        </form>
      </DialogContent>
    </Dialog>
  )
}

function DNSPanel({ domain, embedded = false }: { domain?: Domain; embedded?: boolean }) {
  useUiLanguage()

  const me = useMe()
  const user = me.data?.user
  const canCheckDNS = hasPermission(user, "admin.dns.check")
  const { toast } = useToast()
  const qc = useQueryClient()
  const records = useQuery({
    queryKey: ["dns-records", domain?.id],
    queryFn: () => api.dnsRecords(domain!.id),
    enabled: !!domain,
  })
  const check = useMutation({
    mutationFn: () => api.checkDns(domain!.id),
    onSuccess: (res) => {
      qc.invalidateQueries({ queryKey: ["admin", "domains"] })
      toast({
        title:
          res.status === "ok"
            ? "DNS 检测通过"
            : res.status === "unknown"
              ? "DNS 检测未能判定"
              : "DNS 检测未通过",
        description: Object.values(res.checks)
          .map((c) => c.message)
          .join("；"),
      })
    },
    onError: (e) => toast({ title: uiText("DNS 检测失败"), description: errorMessage(e) }),
  })
  if (!domain)
    return (
      <Card>
        <CardContent className="p-6 text-muted-foreground">{uiText("请选择域名")}</CardContent>
      </Card>
    )
  const content = (
    <>
      <p className="mb-3 text-sm text-muted-foreground">
        {uiText("以下为需要在域名 DNS 管理中添加的记录：")}
      </p>
      <div className="space-y-3">
        {records.isLoading && <Empty text={uiText("正在读取 DNS 记录...")} />}
        {records.isError && (
          <div role="alert">
            <Empty text={uiText("无法加载 DNS 记录，请关闭后重试")} />
          </div>
        )}
        {records.data?.items.map((r) => (
          <DNSRecordRow key={`${r.type}-${r.name}`} record={r} />
        ))}
      </div>
      {check.data && (
        <>
          <Separator className="my-4" />
          <div className="flex items-center gap-2 text-sm font-medium text-muted-foreground">
            <CheckCircle2 className="h-4 w-4" />
            {uiText("检测结果")}
          </div>
          <div className="mt-2 space-y-2">
            {Object.entries(check.data.checks).map(([k, v]) => (
              <div key={k} className="flex items-center gap-2 text-sm">
                <CheckCircle2
                  className={`h-4 w-4 shrink-0 ${v.ok ? "text-success-strong dark:text-success" : "text-destructive"}`}
                />
                <span className="font-medium">{uiText(dnsCheckLabel(k))}:</span>{" "}
                {dnsCheckMessage(v.message, v.ok)}
              </div>
            ))}
          </div>
        </>
      )}
    </>
  )
  const checkButton = canCheckDNS ? (
    <Button variant="outline" size="sm" onClick={() => check.mutate()} disabled={check.isPending}>
      <RefreshCcw className={cn("h-4 w-4", check.isPending && "animate-spin")} />
      {check.isPending ? uiText("检测中...") : uiText("检测")}
    </Button>
  ) : null
  const header = (
    <div className="flex items-center justify-between">
      <CardTitle>{uiText("DNS 记录")}</CardTitle>
      {checkButton}
    </div>
  )
  if (embedded)
    return (
      <div className="space-y-4">
        <div className="flex items-center justify-between">
          <div className="font-medium">{uiText("DNS 记录")}</div>
          {checkButton}
        </div>
        {content}
      </div>
    )
  return (
    <Card>
      <CardHeader>{header}</CardHeader>
      <CardContent>{content}</CardContent>
    </Card>
  )
}

function dnsCheckLabel(key: string): string {
  if (key === "helo_spf") return "HELO SPF"
  return key.toUpperCase()
}

function dnsDescription(record: DNSRecord): string {
  if (record.type === "TXT" && record.name.startsWith("_dmarc"))
    return "声明域名的 DMARC 策略（如何处理未通过 SPF/DKIM 验证的邮件）。"
  if (record.type === "TXT" && record.value.includes("DKIM1"))
    return "DKIM 公钥。收件服务器用此密钥验证邮件是否由你发出。"
  if (record.type === "TXT" && record.value === "v=spf1 a -all")
    return "授权邮件服务器主机名用于 SMTP HELO，避免对方报告 HELO 未发布 SPF。"
  if (record.type === "TXT" && record.value.includes("spf1"))
    return "声明哪些服务器有权使用你的域名发件，防止伪造。"
  if (record.type === "MX")
    return uiText("确保 {0} 的 A 记录已指向你的服务器 IP，邮件才能到达。", [record.name])
  return ""
}

function DNSRecordRow({ record }: { record: DNSRecord }) {
  useUiLanguage()

  const { toast } = useToast()
  const text = `${record.type} ${record.name} ${record.value}`
  const desc = dnsDescription(record)
  return (
    <div className="rounded-xl border border-border/70 bg-card p-3">
      <div className="mb-2 flex items-center justify-between">
        <Badge variant="outline" className="font-mono">
          {record.type}
        </Badge>
        <Button
          size="sm"
          variant="ghost"
          className="h-7 gap-1 text-xs"
          onClick={() => {
            void copyToClipboard(text).then((ok) =>
              toast({ title: uiText(ok ? "已复制" : "复制失败，请手动选择") })
            )
          }}
        >
          <Copy className="h-3.5 w-3.5" />
          {uiText("复制")}
        </Button>
      </div>
      {desc && <p className="mb-2 text-xs text-muted-foreground">{uiText(desc)}</p>}
      <div className="break-all font-mono text-xs text-muted-foreground">
        <div>
          <span className="text-foreground">{uiText("名称：")}</span> {record.name}
        </div>
        <div>
          <span className="text-foreground">{uiText("值：")}</span> {record.value}
        </div>
        <div>
          <span className="text-foreground">TTL:</span> {uiText("{0}", [record.ttl])}s
        </div>
      </div>
    </div>
  )
}

function fieldValue(form: FormData, name: string, fallback: string) {
  const value = form.get(name)
  return value === null ? fallback : String(value)
}
function fieldNumber(form: FormData, name: string, fallback: number) {
  const value = form.get(name)
  if (value === null) return fallback
  const n = Number(value)
  return Number.isFinite(n) && n > 0 ? n : fallback
}
// 配额 0 表示不限，必须原样提交；空值/小数/负数不能被静默改成默认 1024，
// 否则用户清空输入框保存会得到「邮箱已更新」而配额其实变了。
function parseQuotaMb(form: FormData): number | null {
  const raw = String(form.get("quotaMb") ?? "").trim()
  if (raw === "") return null
  const n = Number(raw)
  return Number.isInteger(n) && n >= 0 ? n : null
}
// 设置页的数字字段在请求层被 fieldNumber 静默回退成旧值，接口却回「已保存」。
// 保存前先校验当前标签页里实际提交的字段，非法值直接拦住并说明是哪个字段。
function numericSettingProblem(form: FormData): string | null {
  const fields: [string, string][] = [
    ["sessionTtlHours", "登录有效期小时"],
    ["maildirScanSeconds", "Maildir 扫描秒数"],
    ["mailRefreshSeconds", "邮件刷新秒数"],
    ["externalImapSyncSeconds", "外部 IMAP 同步秒数"],
  ]
  for (const [name, label] of fields) {
    const raw = form.get(name)
    if (raw === null) continue
    const text = String(raw).trim()
    const n = text === "" ? NaN : Number(text)
    if (!Number.isInteger(n) || n <= 0) return `${label}必须是正整数`
  }
  return null
}
// 开关行与 /profile「界面设置」同一版型：浅灰圆角块 + 左侧标题/说明 + 右侧开关。
// bare 只用于开关与其依赖配置需要同处一个灰框时，避免灰框套灰框。
function SwitchRow({
  label,
  description,
  checked,
  onCheckedChange,
  className = "",
  bare = false,
}: {
  label: string
  description?: string
  checked: boolean
  onCheckedChange: (checked: boolean) => void
  className?: string
  bare?: boolean
}) {
  useUiLanguage()

  return (
    <div
      className={cn(
        "flex items-center justify-between gap-4",
        bare ? "py-1" : "rounded-lg bg-muted/30 p-3",
        className
      )}
    >
      <div className="min-w-0 space-y-1">
        <div className="text-sm font-medium">{uiText(label)}</div>
        {description && (
          <p className="text-xs leading-relaxed text-muted-foreground">{uiText(description)}</p>
        )}
      </div>
      <Switch aria-label={uiText(label)} checked={checked} onCheckedChange={onCheckedChange} />
    </div>
  )
}
// SecretField 与 Field 的唯一区别：已设置时多一个显式「清除」动作。空串仍表示
// 「不修改」，清除只能通过 clearSecrets 提交，免得同时改别的字段时把口令清掉。
function SecretField({
  label,
  isSet,
  hint,
  required = false,
  ...props
}: React.InputHTMLAttributes<HTMLInputElement> & {
  label: string
  isSet?: boolean
  hint?: string
}) {
  useUiLanguage()
  const [pendingClear, setPendingClear] = React.useState(false)

  return (
    <div className="space-y-2">
      <div className="flex min-h-6 items-center justify-between gap-2">
        <Label>{uiText(label)}</Label>
        {isSet && !pendingClear && (
          <Button
            type="button"
            variant="ghost"
            size="sm"
            className="h-6 px-2 text-xs text-muted-foreground"
            onClick={() => setPendingClear(true)}
          >
            {uiText("清除")}
          </Button>
        )}
      </div>
      {pendingClear ? (
        <div className="flex min-h-9 items-center justify-between gap-2 rounded-md border border-dashed border-border px-3 text-sm text-muted-foreground">
          <span>{uiText("保存后删除已存密钥")}</span>
          <Button
            type="button"
            variant="ghost"
            size="sm"
            className="h-6 px-2 text-xs"
            onClick={() => setPendingClear(false)}
          >
            {uiText("撤销")}
          </Button>
          <Input type="hidden" name="clearSecrets" value={String(props.name || "")} readOnly />
        </div>
      ) : (
        <Input
          required={required}
          {...props}
          placeholder={props.placeholder ?? (isSet ? hint : undefined)}
        />
      )}
    </div>
  )
}
function Field({
  label,
  required = true,
  ...props
}: React.InputHTMLAttributes<HTMLInputElement> & { label: string }) {
  useUiLanguage()

  return (
    <div className="space-y-2">
      <div className="flex min-h-6 items-center">
        <Label>{uiText(label)}</Label>
      </div>
      <Input required={required} {...props} />
    </div>
  )
}
function SelectField({
  label,
  value,
  onValueChange,
  items,
  disabled = false,
}: {
  label: string
  value: string
  onValueChange: (value: string) => void
  items: string[][]
  disabled?: boolean
}) {
  useUiLanguage()

  return (
    <div className="space-y-2">
      <div className="flex min-h-6 items-center">
        <Label>{uiText(label)}</Label>
      </div>
      <Select value={value} onValueChange={onValueChange} disabled={disabled}>
        <SelectTrigger>
          <SelectValue />
        </SelectTrigger>
        <SelectContent>
          {items.map(([value, label]) => (
            <SelectItem key={value} value={value}>
              {uiText(label)}
            </SelectItem>
          ))}
        </SelectContent>
      </Select>
    </div>
  )
}
function DomainSelect({
  domains,
  value,
  onChange,
}: {
  domains: Domain[]
  value: string
  onChange: (value: string) => void
}) {
  useUiLanguage()

  return (
    <div className="space-y-2">
      <Label>{uiText("域名")}</Label>
      <Select value={value} onValueChange={onChange}>
        <SelectTrigger>
          <SelectValue placeholder={uiText("选择域名")} />
        </SelectTrigger>
        <SelectContent>
          {domains.map((d) => (
            <SelectItem key={d.id} value={d.id}>
              {d.name}
            </SelectItem>
          ))}
        </SelectContent>
      </Select>
    </div>
  )
}
