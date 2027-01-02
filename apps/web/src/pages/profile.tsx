import { authApi } from "@/lib/auth-api"
import { StartupReady, RouteLoading } from "@/components/route-startup"
import { useCredentialMutation } from "@/hooks/use-credential-mutation"
import { authSessionGeneration } from "@/lib/auth-session"
import { fetchProfileStats } from "@/lib/profile-stats"
import { refreshAfterWrite } from "@/lib/query-cache"
import { uiMessage, uiText, useLanguage as useUiLanguage } from "@/lib/language"
import { ApiError, errorMessage } from "@/lib/ui-errors"
import { SELECTED_MAILBOX_STORAGE_KEY } from "@/lib/mail-storage"
import { copyToClipboard } from "@/lib/clipboard"
import { cn } from "@/lib/utils"
import * as React from "react"
import { useSectionQuery } from "@/hooks/use-section-query"
import { useIsMutating, useMutation, useQueryClient } from "@tanstack/react-query"
import { useLocation, useNavigate, useSearchParams } from "react-router-dom"
import {
  ArrowLeft,
  BarChart3,
  Ban,
  Contact,
  KeyRound,
  Laptop,
  Mail,
  PanelLeftOpen,
  Settings,
  Send,
  Share2,
  Signature,
  Shield,
  SlidersHorizontal,
} from "lucide-react"
import { api, Mailbox, type ListResponse, type MailboxApplyOptions } from "@/lib/api"
import { patchMe, useMe } from "@/hooks/use-me"
import { hasAdminAccess, hasPermission } from "@/lib/permissions"
import { usePageVisible } from "@/hooks/use-page-visible"
import { useIsMobile } from "@/hooks/use-mobile"
import { newPasswordProblem, validatePasswordConfirm } from "@/lib/validation"
import { Button } from "@/components/ui/button"
import {
  SidebarCollapse,
  SidebarAccountActions,
  SidebarAppearance,
} from "@/components/sidebar-account-actions"
import { AccountHeader } from "@/components/account-header"
import { Sheet, SheetTitle, SheetTrigger } from "@/components/ui/sheet"
import { Skeleton } from "@/components/ui/skeleton"
import { ScrollArea } from "@/components/ui/scroll-area"
import { DesktopSidebar } from "@/components/desktop-sidebar"
import {
  Sidebar,
  SidebarContent,
  SidebarFooter,
  SidebarGroup,
  SidebarGroupContent,
  SidebarGroupHeading,
  SidebarGroupLabel,
  SidebarHeader,
  SidebarMenu,
  SidebarMenuButton,
  SidebarMenuItem,
  SidebarProvider,
  SidebarSheetContent,
} from "@/components/ui/sidebar"
import { toast } from "@/hooks/use-toast"
import {
  PASSWORD_WRITE_KEY,
  resetRevokedCredentials,
  invalidateExternalImapAccounts,
  resetMailAfterBulkWrite,
} from "@/lib/profile-cache"

const ContactsSection = React.lazy(() => import("@/components/profile-contacts-tab"))
const SignaturesSection = React.lazy(() => import("@/components/profile-signatures-tab"))
const ApiTokensSection = React.lazy(() => import("@/components/profile-api-tokens-tab"))
const MailboxSharingSection = React.lazy(() =>
  import("@/components/profile-sharing").then((module) => ({
    default: module.MailboxSharingSection,
  }))
)
const TelegramTab = React.lazy(() => import("@/components/profile-telegram-tab"))
const RulesSection = React.lazy(() => import("@/components/profile-rules-tab"))
const MailboxSettings = React.lazy(() => import("@/components/profile-mailbox-settings"))

const StatsSection = React.lazy(() => import("@/components/profile-stats-panel"))

const ProfileOverview = React.lazy(() => import("@/components/profile-overview"))
const ClientSettingsSection = React.lazy(() => import("@/components/profile-clients"))
const BlockedSection = React.lazy(() => import("@/components/profile-blocked"))

type Tab =
  | "profile"
  | "apiTokens"
  | "mailboxes"
  | "sharing"
  | "clients"
  | "signatures"
  | "contacts"
  | "rules"
  | "telegram"
  | "blocked"
  | "stats"
const tabs: Record<Tab, { label: string; icon: React.ReactNode }> = {
  profile: { label: "账户资料", icon: <Settings className="h-4 w-4" /> },
  apiTokens: { label: "API Token", icon: <KeyRound className="h-4 w-4" /> },
  mailboxes: { label: "邮箱管理", icon: <Mail className="h-4 w-4" /> },
  sharing: { label: "邮箱共享", icon: <Share2 className="h-4 w-4" /> },
  clients: { label: "第三方客户端", icon: <Laptop className="h-4 w-4" /> },
  signatures: { label: "签名管理", icon: <Signature className="h-4 w-4" /> },
  contacts: { label: "联系人管理", icon: <Contact className="h-4 w-4" /> },
  rules: { label: "收件规则", icon: <SlidersHorizontal className="h-4 w-4" /> },
  telegram: { label: "Telegram 通知", icon: <Send className="size-4" /> },
  blocked: { label: "邮件拦截", icon: <Ban className="h-4 w-4" /> },
  stats: { label: "数据统计", icon: <BarChart3 className="h-4 w-4" /> },
}
const tabKeys = Object.keys(tabs) as Tab[]
class MailboxApplyOptionsUnavailable extends Error {}

function readSelectedMailboxId() {
  try {
    return window.localStorage.getItem(SELECTED_MAILBOX_STORAGE_KEY) || ""
  } catch {
    // Safari 无痕模式或站点存储被禁用时访问 localStorage 会抛 SecurityError。
    return ""
  }
}

function saveSelectedMailboxId(id: string) {
  try {
    window.localStorage.setItem(SELECTED_MAILBOX_STORAGE_KEY, id)
  } catch {
    // 存储不可用时只保留内存中的选择，不能让整个页面挂载失败。
  }
}

async function copy(text: string) {
  const ok = await copyToClipboard(text)
  toast({ title: uiText(ok ? "已复制" : "复制失败，请手动选择文本") })
}

export function ProfilePage() {
  useUiLanguage()

  const me = useMe()
  const qc = useQueryClient()
  const navigate = useNavigate()
  const [params, setParams] = useSearchParams()

  const location = useLocation()
  const handledOAuthLocation = React.useRef<typeof location | null>(null)

  React.useEffect(() => {
    function onPageShow(event: PageTransitionEvent) {
      if (event.persisted) invalidateExternalImapAccounts(qc)
    }
    window.addEventListener("pageshow", onPageShow)
    return () => window.removeEventListener("pageshow", onPageShow)
  }, [qc])
  const passwordFormRef = React.useRef<HTMLFormElement>(null)
  const [desktopCollapsed, setDesktopCollapsed] = React.useState(false)
  const [mailboxId, setMailboxId] = React.useState(readSelectedMailboxId)
  const [blockedMailboxId, setBlockedMailboxId] = React.useState("all")
  // 拦截与白名单是两张独立表单，共用一份邮箱选择会让「在一处切换，另一处跟着变」，
  // 多邮箱用户随手提交就写错作用域。
  const [allowedMailboxId, setAllowedMailboxId] = React.useState("all")
  // 统计和第三方客户端只是查看配置，不能共用发信身份 mailboxId，否则看一眼就换了发件账号。
  const [statsMailboxId, setStatsMailboxId] = React.useState("")
  const [clientsMailboxId, setClientsMailboxId] = React.useState("")
  const [mobileSidebarOpen, setMobileSidebarOpen] = React.useState(false)
  const isMobile = useIsMobile()
  const sidebarCollapsed = !isMobile && desktopCollapsed
  React.useEffect(() => {
    // 两套布局切换时会重新挂载，新的桌面面板默认展开。
    if (isMobile) setDesktopCollapsed(false)
    else setMobileSidebarOpen(false)
  }, [isMobile])
  const toggleSidebar = React.useCallback(() => {
    if (!mobileSidebarOpen && document.querySelector('[role="dialog"], [role="alertdialog"]'))
      return
    if (isMobile) {
      setMobileSidebarOpen((value) => !value)
    } else {
      setDesktopCollapsed((value) => !value)
    }
  }, [isMobile, mobileSidebarOpen])

  const rawTab = params.get("tab") as Tab | null
  const user = me.data?.user
  const canAccessMail = hasPermission(user, "mail.access")
  const canReadMail = hasPermission(user, "mail.messages.read")
  const canOrganizeMail = hasPermission(user, "mail.messages.organize")
  const canManageLabels = hasPermission(user, "mail.labels.manage")
  const canManageContacts = hasPermission(user, "mail.contacts.manage")
  const canManageSignatures = hasPermission(user, "mail.signatures.manage")
  const canManageRules = hasPermission(user, "mail.rules.manage")
  const canManageForwardAddresses =
    canManageRules && canAccessMail && hasPermission(user, "mail.messages.send")
  const canListRuleLabels = canAccessMail && (canReadMail || canManageLabels)
  const canManageBlocked = hasPermission(user, "mail.blocked_senders.manage")
  const canViewStats = hasPermission(user, "mail.stats.view")
  const canApplyMailbox = hasPermission(user, "mail.mailboxes.apply")
  const visibleTabKeys = tabKeys.filter((key) => {
    if (key === "profile") return true
    if (key === "apiTokens") return true
    if (key === "mailboxes") return canAccessMail || canApplyMailbox
    if (key === "sharing") return canAccessMail && canReadMail
    if (key === "clients") return canAccessMail
    if (key === "signatures") return canManageSignatures
    if (key === "contacts") return canManageContacts
    if (key === "rules" || key === "telegram") return canManageRules
    if (key === "blocked") return canManageBlocked
    if (key === "stats") return canViewStats
    return false
  })
  const tab: Tab = rawTab && visibleTabKeys.includes(rawTab) ? rawTab : "profile"
  // 联系人和资料页仅在侧栏缺少身份信息时才需要自有邮箱兜底。
  const needsMailboxFallback = !user?.displayName || !user.email
  const needsMailboxes =
    tab !== "apiTokens" &&
    (needsMailboxFallback || (tab !== "contacts" && tab !== "telegram" && tab !== "profile"))
  const mailboxes = useSectionQuery({
    queryKey: ["mailboxes", "owned"],
    queryFn: api.myOwnedMailboxes,
    enabled: canAccessMail && needsMailboxes,
  })
  const mailboxApplyOptions = useSectionQuery({
    queryKey: ["mailbox-apply-options"],
    queryFn: api.mailboxApplyOptions,
    enabled: canApplyMailbox && tab === "mailboxes",
  })
  const publicSettings = useSectionQuery({
    queryKey: ["public-settings"],
    queryFn: authApi.publicSettings,
    enabled: !!user && (tab === "profile" || tab === "mailboxes" || tab === "clients"),
  })
  const apiTokens = useSectionQuery({
    queryKey: ["api-tokens"],
    queryFn: api.apiTokens,
    enabled: tab === "apiTokens",
  })
  const contacts = useSectionQuery({
    queryKey: ["contacts"],
    queryFn: api.contacts,
    enabled: canManageContacts && tab === "contacts",
  })
  const signatures = useSectionQuery({
    queryKey: ["signatures"],
    queryFn: api.signatures,
    enabled: canManageSignatures && tab === "signatures",
  })
  const rules = useSectionQuery({
    queryKey: ["rules"],
    queryFn: api.rules,
    enabled: canManageRules && tab === "rules",
  })
  // 列表与标签页代码并行请求，只有挂载规则页才订阅写入状态。
  const forwardDirectory = useSectionQuery({
    queryKey: ["forward-addresses"],
    queryFn: api.forwardAddresses,
    enabled: canManageForwardAddresses && tab === "rules",
  })
  const telegramSettings = useSectionQuery({
    queryKey: ["telegram-settings"],
    queryFn: api.telegramSettings,
    enabled: canManageRules && (tab === "rules" || tab === "telegram"),
  })
  const allowed = useSectionQuery({
    queryKey: ["allowed-senders"],
    queryFn: api.allowedSenders,
    enabled: canManageBlocked && tab === "blocked",
  })
  const blocked = useSectionQuery({
    queryKey: ["blocked-senders"],
    queryFn: api.blockedSenders,
    enabled: canManageBlocked && tab === "blocked",
  })
  const selectedMailbox = React.useMemo(
    () => mailboxes.data?.items.find((m) => m.id === mailboxId),
    [mailboxes.data?.items, mailboxId]
  )
  // 邮件页可选聚合视图和共享邮箱。个人中心用自有邮箱兜底时，不改写邮件页选择。
  const defaultOwnedMailbox = selectedMailbox ?? mailboxes.data?.items[0]
  const statsMailbox = React.useMemo(
    () =>
      mailboxes.data?.items.find((m) => m.id === (statsMailboxId || mailboxId)) ??
      mailboxes.data?.items[0],
    [mailboxes.data?.items, statsMailboxId, mailboxId]
  )
  const clientsMailbox = React.useMemo(
    () => mailboxes.data?.items.find((m) => m.id === (clientsMailboxId || mailboxId)),
    [mailboxes.data?.items, clientsMailboxId, mailboxId]
  )
  const externalImapEnabled = publicSettings.data?.externalImapEnabled ?? false
  // 服务端只在 OAuth 客户端 ID 与密钥都配好时返回 true；未配置则按钮置灰并说明原因。
  const externalGmailOAuthConfigured = publicSettings.data?.externalImapGmailOAuth ?? false
  const externalOutlookOAuthConfigured = publicSettings.data?.externalImapOutlookOAuth ?? false
  // 外部 IMAP 账号按用户列，不跟「设为当前邮箱」联动：切换当前邮箱只是换发件身份，
  // 不该让已接入的外部邮箱整块消失。
  const watchExternalAccounts = canAccessMail && externalImapEnabled && tab === "mailboxes"
  const pageVisible = usePageVisible(() => {
    void qc.invalidateQueries({ queryKey: ["external-imap-accounts"] }, { cancelRefetch: false })
  }, watchExternalAccounts)
  const externalImapAccounts = useSectionQuery({
    queryKey: ["external-imap-accounts"],
    queryFn: ({ signal }) => api.externalImapAccounts(undefined, signal),
    enabled: watchExternalAccounts,
    refetchInterval: pageVisible && watchExternalAccounts ? 30_000 : false,
  })
  const stats = useSectionQuery({
    queryKey: ["mail-stats-full", statsMailbox?.id || ""],
    queryFn: fetchProfileStats,
    enabled: tab === "stats" && !!statsMailbox?.id && canViewStats,
  })
  // 同一字段跨路由共享写入锁，名称和图片偏好仍可独立保存。
  const profileWrite = {
    networkMode: "always" as const,
    retry: false,
    onMutate: authSessionGeneration,
  }
  const nameWrites = { mutationKey: ["profile-name", user?.id] }
  const imageWrites = { mutationKey: ["profile-remote-images", user?.id] }
  const namePending = useIsMutating(nameWrites) > 0
  const imagesPending = useIsMutating(imageWrites) > 0
  function profileFailure(error: Error, title: string, generation?: number) {
    if (generation !== authSessionGeneration()) return
    toast({ title: uiText(title), description: errorMessage(error), variant: "destructive" })
    if (!(error instanceof ApiError) || [0, 408].includes(error.status) || error.status >= 500)
      return refreshAfterWrite(qc, ["me"])
  }
  const profile = useMutation({
    ...profileWrite,
    ...nameWrites,
    mutationFn: (form: FormData) => {
      const displayName = String(form.get("displayName") || "")
      // 拒绝控制字符、双向格式字符（RLO 等）与零宽字符，防止来源异常显示名；后端仍需权威校验。
      const hasUnsafeChar = Array.from(displayName).some((ch) => {
        const c = ch.codePointAt(0) ?? 0
        return (
          c <= 0x1f ||
          (c >= 0x7f && c <= 0x9f) ||
          (c >= 0x200b && c <= 0x200f) ||
          (c >= 0x202a && c <= 0x202e) ||
          (c >= 0x2066 && c <= 0x2069) ||
          c === 0xfeff
        )
      })
      if (hasUnsafeChar) throw new ApiError(400, "显示名称不能包含控制字符或不可见字符")
      if (!user) throw new ApiError(401, "unauthorized")
      return api.updateProfile(user.id, { displayName })
    },
    onSuccess: (data, _, generation) => {
      if (generation !== authSessionGeneration()) return
      patchMe(qc, data.user.id, { user: { displayName: data.user.displayName } })
      toast({ title: uiText("个人资料已保存") })
    },
    onError: (error, _, generation) => profileFailure(error, "保存失败", generation),
  })
  const updatePreferences = useMutation({
    ...profileWrite,
    ...imageWrites,
    mutationFn: api.updatePreferences,
    onSuccess: (data, _, generation) => {
      if (generation !== authSessionGeneration()) return
      if (user) patchMe(qc, user.id, { preferences: data.preferences })
      toast({
        title: uiText(
          data.preferences.showRemoteImages ? "已默认显示远程图片" : "已关闭默认显示远程图片"
        ),
      })
    },
    onError: (error, _, generation) => profileFailure(error, "设置失败", generation),
  })
  const passwordPending = useIsMutating({ mutationKey: PASSWORD_WRITE_KEY }) > 0
  const password = useCredentialMutation({
    mutationKey: PASSWORD_WRITE_KEY,
    onMutate: authSessionGeneration,
    mutationFn: api.changePassword,
    onSuccess: (_, _input, generation) => {
      if (generation !== authSessionGeneration()) return
      resetRevokedCredentials(qc, generation)
      passwordFormRef.current?.reset()
      toast({ title: uiText("密码已更新") })
    },
    onError: (error, _input, generation) => {
      if (generation !== authSessionGeneration()) return
      // 改密、撤销令牌和解除绑定在同一事务中提交。回执丢失后只回查，不重发密码。
      const status = error instanceof ApiError ? error.status : 0
      const uncertain = status === 0 || status === 408 || status >= 500
      if (uncertain || status === 409) resetRevokedCredentials(qc, generation)
      toast({
        title: uiText(uncertain ? "无法确认密码是否已更新，请核对账号状态" : "修改失败"),
        description: errorMessage(error),
        variant: "destructive",
      })
    },
  })
  function submitPassword(form: FormData) {
    const newPassword = String(form.get("newPassword") || "")
    try {
      validatePasswordConfirm(
        newPassword,
        String(form.get("confirmPassword") || ""),
        uiText("两次输入的新密码不一致")
      )
      const problem = newPasswordProblem(newPassword)
      if (problem) throw new Error(uiText(problem))
    } catch (error) {
      toast({ title: uiText("修改失败"), description: errorMessage(error), variant: "destructive" })
      return
    }
    password.mutate({ currentPassword: String(form.get("currentPassword") || ""), newPassword })
  }
  // 断网后不能把清空操作推迟到重连时执行，届时文件夹可能已有新邮件。
  const cleanupWrites = { mutationKey: ["profile-cleanup"] }
  const cleanupPending = useIsMutating(cleanupWrites) > 0
  const cleanup = useMutation({
    ...cleanupWrites,
    networkMode: "always",
    retry: false,
    onMutate: authSessionGeneration,
    mutationFn: api.cleanupMail,
    onSettled: (res, error, { mailboxId, target }, generation) => {
      if (generation !== authSessionGeneration()) return
      // 逐封清理可能只完成了一部分，回执丢失也要丢弃旧列表与统计。
      if (
        !error ||
        !(error instanceof ApiError) ||
        [0, 408].includes(error.status) ||
        error.status >= 500
      ) {
        resetMailAfterBulkWrite(qc, mailboxId)
        if (target !== "archive-read-inbox") void refreshAfterWrite(qc, ["admin", "overview"])
      }
      if (res) toast({ title: uiMessage("已处理 {0} 封邮件", [res.affected]) })
      else
        toast({
          title: uiText("清理失败"),
          description: errorMessage(error),
          variant: "destructive",
        })
    },
  })
  const applications = { mutationKey: ["mailbox-apply", user?.id] }
  const applying = useIsMutating(applications) > 0
  function refreshAppliedMailboxAdmin() {
    for (const section of ["mailboxes", "users", "overview"])
      void refreshAfterWrite(qc, ["admin", section])
  }
  const applyMailbox = useMutation({
    ...applications,
    // 邮箱申请是有副作用的提交，断网时应立刻报错，不能等重连后迟发。
    networkMode: "always",
    retry: false,
    mutationFn: ({
      payload,
      domainName,
      generation,
    }: {
      payload: Parameters<typeof api.applyMailbox>[0]
      domainName: string
      generation: number
    }) => {
      if (!user || generation !== authSessionGeneration()) throw new ApiError(401, "unauthorized")
      const current = qc.getQueryState<MailboxApplyOptions>(["mailbox-apply-options"])
      if (current?.status !== "success" || current.fetchStatus !== "idle" || current.isInvalidated)
        throw new MailboxApplyOptionsUnavailable("邮箱申请选项尚未完成核对")
      if (
        !canApplyMailbox ||
        !current.data?.enabled ||
        !current.data.domains.some(
          (domain) => domain.id === payload.domainId && domain.name === domainName
        )
      )
        throw new ApiError(409, "可用域名已变化，请重新核对")
      return api.applyMailbox(payload, user.id, domainName)
    },
    onSuccess: (mailbox, { generation }) => {
      if (generation !== authSessionGeneration()) return
      // 只补齐已有的邮箱目录，不能用单条响应冒充全量，也不自动切换邮箱。
      const lists = { queryKey: ["mailboxes"] }
      void qc.cancelQueries(lists)
      if (canAccessMail) {
        qc.setQueriesData<ListResponse<Mailbox>>(lists, (current) => {
          if (!current || current.items.some((item) => item.id === mailbox.id)) return undefined
          return { ...current, items: [...current.items, { ...mailbox, access: "owner" }] }
        })
      }
      void qc.invalidateQueries(lists)
      refreshAfterWrite(qc, ["mailbox-apply-options"])
      qc.invalidateQueries({ queryKey: ["me"] })
      refreshAppliedMailboxAdmin()
      toast({ title: uiText("邮箱已申请") })
    },
    onError: (error, { generation }) => {
      if (generation !== authSessionGeneration()) return
      if (error instanceof MailboxApplyOptionsUnavailable) {
        toast({ title: uiText("邮箱申请选项尚未完成核对，请稍后重试") })
        return
      }
      const status = error instanceof ApiError ? error.status : 0
      const uncertain = status === 0 || status === 408 || status >= 500
      if (uncertain || status === 403 || status === 409)
        void refreshAfterWrite(qc, ["mailbox-apply-options"])
      if (uncertain) {
        void refreshAfterWrite(qc, ["mailboxes"])
        void refreshAfterWrite(qc, ["me"])
        refreshAppliedMailboxAdmin()
      }
      toast({
        title: uiText(
          uncertain
            ? canAccessMail
              ? "无法确认申请结果，请核对邮箱列表"
              : "无法确认申请结果，请联系管理员核对申请的邮箱地址"
            : "申请失败"
        ),
        description: errorMessage(error),
        variant: "destructive",
      })
    },
  })
  function selectMailbox(id: string) {
    saveSelectedMailboxId(id)
    setMailboxId(id)
  }
  React.useEffect(() => {
    const result = params.get("linuxdo")
    const externalImapAuthorized = params.get("externalImapOauth") === "ok"
    if ((!result && !externalImapAuthorized) || handledOAuthLocation.current === location) return
    handledOAuthLocation.current = location

    if (externalImapAuthorized) {
      invalidateExternalImapAccounts(qc)
      toast({ title: uiText("外部邮箱授权成功") })
    }
    const messages: Record<string, { title: string; description?: string }> = {
      linked: { title: "Linux.do 账号已绑定" },
      cancelled: { title: "已取消 Linux.do 授权" },
      state: { title: "Linux.do 绑定失败", description: "授权状态无效或已过期，请重试" },
      code: { title: "Linux.do 绑定失败", description: "Linux.do 未返回授权码" },
      upstream: { title: "Linux.do 绑定失败", description: "无法验证 Linux.do 账号，请稍后重试" },
      configuration: {
        title: uiText("Linux.do 绑定失败"),
        description: uiText("Linux.do SSO 配置已变更或当前不可用"),
      },
      ineligible: { title: "Linux.do 绑定失败", description: "该 Linux.do 账号未激活或已被禁言" },
      conflict: { title: "Linux.do 绑定失败", description: "该身份或当前用户已有其他绑定" },
      session: { title: "Linux.do 绑定失败", description: "登录会话已失效，请重新登录" },
      save: { title: "Linux.do 绑定失败", description: "绑定信息保存失败，请稍后重试" },
    }
    const next = new URLSearchParams(params)
    if (externalImapAuthorized) next.delete("externalImapOauth")
    if (result) {
      toast(
        Object.hasOwn(messages, result)
          ? messages[result]
          : { title: uiText("Linux.do 绑定未完成") }
      )
      if (result === "linked") refreshAfterWrite(qc, ["linuxdo-identity"])
      next.delete("linuxdo")
    }
    // 两种回调共用一次路由替换，保留当前标签页、片段及已有导航状态。
    void navigate(
      { pathname: location.pathname, search: next.toString(), hash: location.hash },
      { replace: true, state: location.state, preventScrollReset: true }
    )
  }, [location, navigate, params, qc])

  function setTab(next: Tab) {
    const visibleNext = visibleTabKeys.includes(next) ? next : "profile"
    setParams(visibleNext === "profile" ? {} : { tab: visibleNext })
    setMobileSidebarOpen(false)
  }
  if (me.isLoading) return <RouteLoading />
  if (me.isError || !user)
    return (
      <div className="grid h-svh place-items-center text-muted-foreground">
        <StartupReady />
        {uiText("登录状态已失效")}
      </div>
    )

  const sidebarContent = (
    <Sidebar collapsible="none" collapsed={sidebarCollapsed} className="w-full">
      <SidebarHeader>
        <AccountHeader
          collapsed={sidebarCollapsed}
          name={user.displayName || defaultOwnedMailbox?.address || "LapisMail"}
          email={user.email || defaultOwnedMailbox?.address}
          avatarUrl={user.avatarUrl}
          onAction={() => navigate("/")}
        />
      </SidebarHeader>
      <SidebarContent>
        <SidebarGroup>
          {!sidebarCollapsed && (
            <SidebarGroupHeading>
              <SidebarGroupLabel>{uiText("个人中心")}</SidebarGroupLabel>
            </SidebarGroupHeading>
          )}
          <SidebarGroupContent>
            <SidebarMenu>
              {visibleTabKeys.map((key) => (
                <SidebarMenuItem key={key}>
                  <SidebarMenuButton
                    type="button"
                    isActive={tab === key}
                    aria-current={tab === key ? "page" : undefined}
                    aria-label={sidebarCollapsed ? uiText(tabs[key].label) : undefined}
                    title={sidebarCollapsed ? uiText(tabs[key].label) : undefined}
                    onClick={() => setTab(key)}
                  >
                    {tabs[key].icon}
                    {!sidebarCollapsed && <span>{uiText(tabs[key].label)}</span>}
                  </SidebarMenuButton>
                </SidebarMenuItem>
              ))}
              {hasAdminAccess(user) && (
                <SidebarMenuItem>
                  <SidebarMenuButton
                    type="button"
                    aria-label={sidebarCollapsed ? uiText("后台管理") : undefined}
                    title={sidebarCollapsed ? uiText("后台管理") : undefined}
                    onClick={() => {
                      setMobileSidebarOpen(false)
                      navigate("/admin")
                    }}
                  >
                    <Shield aria-hidden="true" />
                    {!sidebarCollapsed && <span>{uiText("后台管理")}</span>}
                  </SidebarMenuButton>
                </SidebarMenuItem>
              )}
            </SidebarMenu>
          </SidebarGroupContent>
        </SidebarGroup>
      </SidebarContent>
      <SidebarFooter>
        <SidebarAppearance collapsed={sidebarCollapsed} />
        {!isMobile && (
          <SidebarCollapse shortcut collapsed={sidebarCollapsed} onClick={toggleSidebar} />
        )}
        <SidebarAccountActions collapsed={sidebarCollapsed} />
      </SidebarFooter>
    </Sidebar>
  )

  return (
    <div className="h-svh overflow-hidden bg-background">
      <SidebarProvider className="h-full min-h-0 w-full" onShortcutToggle={toggleSidebar}>
        <div className="flex h-full min-h-0 w-full min-w-0 max-w-full">
          {!isMobile && (
            <DesktopSidebar collapsed={sidebarCollapsed} onCollapseChange={setDesktopCollapsed}>
              {sidebarContent}
            </DesktopSidebar>
          )}
          <section className="flex h-full min-h-0 min-w-0 flex-1 flex-col">
            {isMobile && (
              <header className="flex h-14 shrink-0 items-center gap-2 border-b border-border/70 bg-card px-3">
                <Sheet open={mobileSidebarOpen} onOpenChange={setMobileSidebarOpen}>
                  <SheetTrigger asChild>
                    <Button size="icon" variant="ghost" aria-label={uiText("打开导航")}>
                      <PanelLeftOpen className="h-4 w-4" />
                    </Button>
                  </SheetTrigger>
                  <SidebarSheetContent>
                    <SheetTitle className="sr-only">{uiText("个人中心导航")}</SheetTitle>
                    {sidebarContent}
                  </SidebarSheetContent>
                </Sheet>
                <div className="min-w-0 flex-1 truncate text-lg font-semibold tracking-tight">
                  {uiText(tabs[tab].label)}
                </div>
                <Button
                  type="button"
                  variant="ghost"
                  size="icon"
                  onClick={() => navigate("/")}
                  aria-label={uiText("返回邮箱")}
                >
                  <ArrowLeft className="h-4 w-4" />
                </Button>
              </header>
            )}
            <ScrollArea key={tab} className="min-h-0 min-w-0 flex-1">
              <main
                className={cn(
                  "w-full",
                  isMobile
                    ? "min-w-0 max-w-full overflow-x-hidden p-4 pt-6"
                    : "mx-auto max-w-4xl p-6 pt-8"
                )}
              >
                {renderTab()}
              </main>
            </ScrollArea>
          </section>
        </div>
      </SidebarProvider>
    </div>
  )
  function renderTab() {
    const waiting = [
      mailboxes,
      mailboxApplyOptions,
      publicSettings,
      apiTokens,
      contacts,
      signatures,
      rules,
      forwardDirectory,
      telegramSettings,
      allowed,
      blocked,
      externalImapAccounts,
      stats,
    ].some((query) => query.isEnabled && query.isLoading)
    return (
      <React.Suspense fallback={<ProfileTabSkeleton />}>
        <StartupReady waiting={waiting} />
        {tabContent()}
      </React.Suspense>
    )
  }

  function tabContent() {
    if (tab === "mailboxes")
      return (
        <MailboxSettings
          loading={
            canAccessMail && (mailboxes.isPending || (mailboxes.isError && mailboxes.isFetching))
          }
          failed={canAccessMail && mailboxes.isError}
          onRetry={() => {
            if (canAccessMail) void mailboxes.refetch()
          }}
          mailboxes={canAccessMail ? mailboxes.data?.items || [] : null}
          applyOptions={canApplyMailbox ? mailboxApplyOptions.data : undefined}
          applyOptionsLoading={
            canApplyMailbox &&
            (mailboxApplyOptions.isPending || mailboxApplyOptions.fetchStatus !== "idle")
          }
          applyOptionsFailed={canApplyMailbox && mailboxApplyOptions.isError}
          onRetryApplyOptions={() => {
            if (canApplyMailbox) void mailboxApplyOptions.refetch({ cancelRefetch: false })
          }}
          applyPending={applying}
          mailboxQuota={
            user
              ? {
                  used: user.mailboxCount,
                  limit:
                    user.limits.maxMailboxes > 0
                      ? user.limits.maxMailboxes + user.mailboxQuotaBonus
                      : 0,
                }
              : undefined
          }
          selectedMailboxId={selectedMailbox?.id || ""}
          externalImapEnabled={externalImapEnabled}
          externalGmailOAuthConfigured={externalGmailOAuthConfigured}
          externalOutlookOAuthConfigured={externalOutlookOAuthConfigured}
          externalAccounts={watchExternalAccounts ? externalImapAccounts.data?.items || [] : []}
          externalLoading={
            externalImapAccounts.isPending ||
            (externalImapAccounts.isError && externalImapAccounts.isFetching)
          }
          externalPaused={externalImapAccounts.isPaused}
          externalFailed={externalImapAccounts.isError}
          onRetryExternal={() => {
            if (watchExternalAccounts) void externalImapAccounts.refetch({ cancelRefetch: false })
          }}
          onSelect={selectMailbox}
          onCopy={copy}
          onOpen={(id) => {
            if (!canAccessMail) return
            selectMailbox(id)
            navigate("/", { state: { openMailboxId: id } })
          }}
          onApply={async (payload, domainName) => {
            if (qc.isMutating(applications)) throw new Error("申请中")
            await applyMailbox.mutateAsync({ payload, domainName, generation: me.generation })
          }}
        />
      )
    if (tab === "sharing")
      return (
        <MailboxSharingSection mailboxes={mailboxes.data?.items || []} mailboxStatus={mailboxes} />
      )
    if (tab === "apiTokens")
      return (
        <ApiTokensSection
          key={authSessionGeneration()}
          user={user}
          items={apiTokens.data?.items || []}
          loading={apiTokens.isPending}
          failed={apiTokens.isError}
          retrying={apiTokens.isFetching}
          onRetry={() => void apiTokens.refetch()}
          passwordPending={passwordPending}
          onCopy={copy}
        />
      )
    if (tab === "clients")
      return (
        <ClientSettingsSection
          mailboxes={mailboxes.data?.items || []}
          selectedMailboxId={clientsMailbox?.id || ""}
          hostname={publicSettings.data?.publicHostname}
          canSend={hasPermission(user, "mail.messages.send")}
          loading={mailboxes.isPending || publicSettings.isPending}
          retrying={
            (mailboxes.isError && mailboxes.isFetching) ||
            (publicSettings.isError && publicSettings.isFetching)
          }
          failed={mailboxes.isError || publicSettings.isError}
          onRetry={() => {
            if (mailboxes.isError) void mailboxes.refetch()
            if (publicSettings.isError) void publicSettings.refetch()
          }}
          onSelectMailbox={setClientsMailboxId}
          onCopy={copy}
        />
      )
    if (tab === "signatures")
      return (
        <SignaturesSection
          key={authSessionGeneration()}
          items={signatures.data?.items || []}
          mailboxes={mailboxes.data?.items || []}
          loading={signatures.isPending}
          failed={signatures.isError}
          retrying={signatures.isFetching}
          onRetry={() => void signatures.refetch()}
        />
      )
    if (tab === "contacts")
      return (
        <ContactsSection
          key={authSessionGeneration()}
          items={contacts.data?.items || []}
          loading={contacts.isPending || contacts.isFetching || contacts.isPaused}
          paused={contacts.isPaused}
          failed={contacts.isError}
          onRetry={() => void contacts.refetch()}
          onCopy={copy}
        />
      )
    if (tab === "rules")
      return (
        <RulesSection
          key={authSessionGeneration()}
          items={rules.data?.items || []}
          loading={rules.isPending}
          failed={rules.isError}
          retrying={rules.isFetching}
          onRetry={() => void rules.refetch()}
          mailboxes={mailboxes.data?.items || []}
          defaultMailboxId={defaultOwnedMailbox?.id || ""}
          canListLabels={canListRuleLabels}
          canNotify={canAccessMail && canReadMail}
          canForward={canManageForwardAddresses && canReadMail}
          directory={canManageForwardAddresses ? forwardDirectory : undefined}
          telegram={passwordPending || telegramSettings.isError ? undefined : telegramSettings.data}
          telegramPending={passwordPending || telegramSettings.isFetching}
        />
      )
    if (tab === "telegram")
      return (
        <TelegramTab
          key={authSessionGeneration()}
          telegram={passwordPending || telegramSettings.isError ? undefined : telegramSettings.data}
          pending={passwordPending || telegramSettings.isFetching}
          telegramFailed={telegramSettings.isError}
          onRetryTelegram={() => void telegramSettings.refetch()}
          twoFactorEnabled={Boolean(user?.twoFactorEnabled)}
        />
      )
    if (tab === "blocked")
      return (
        <BlockedSection
          key={authSessionGeneration()}
          items={blocked.data?.items || []}
          allowedItems={allowed.data?.items || []}
          blockedStatus={blocked}
          allowedStatus={allowed}
          mailboxes={mailboxes.data?.items || []}
          mailboxId={blockedMailboxId}
          onMailboxChange={setBlockedMailboxId}
          allowedMailboxId={allowedMailboxId}
          onAllowedMailboxChange={setAllowedMailboxId}
        />
      )
    if (tab === "stats") {
      const directoryFailed = mailboxes.isEnabled && mailboxes.isError
      // 访问被撤销或邮箱已移除时，不再展示该邮箱的缓存报告。
      const status = stats.error instanceof ApiError ? stats.error.status : 0
      const hasTransientError =
        stats.isRefetchError && ([0, 408, 429].includes(status) || status >= 500)
      return (
        <StatsSection
          stats={!stats.isError || hasTransientError ? stats.data : undefined}
          loading={stats.isPending}
          failed={stats.isError}
          mailboxes={mailboxes.data?.items || []}
          directoryLoading={mailboxes.isEnabled && mailboxes.isPending}
          directoryFailed={directoryFailed}
          onMailboxChange={setStatsMailboxId}
          mailbox={statsMailbox}
          onRefresh={() =>
            Promise.all([
              directoryFailed && mailboxes.refetch({ cancelRefetch: false }),
              statsMailbox && stats.refetch(),
            ])
          }
          canCleanup={canOrganizeMail}
          cleanupPending={cleanupPending}
          onCleanup={(payload) => {
            if (
              canOrganizeMail &&
              !stats.isError &&
              payload.mailboxId === statsMailbox?.id &&
              !qc.isMutating(cleanupWrites)
            )
              cleanup.mutate(payload)
          }}
        />
      )
    }
    return (
      <ProfileOverview
        user={user!}
        profile={{
          isPending: namePending,
          mutate: (form, onSuccess) => {
            if (!qc.isMutating(nameWrites))
              profile.mutate(form, { onSuccess: ({ user: saved }) => onSuccess(saved.displayName) })
          },
        }}
        password={{ mutate: submitPassword, isPending: passwordPending }}
        passwordFormRef={passwordFormRef}
        twoFactorAvailable={publicSettings.data?.twoFactorEnabled !== false}
        showRemoteImages={me.data?.preferences?.showRemoteImages === true}
        updatePreferences={{
          isPending: imagesPending,
          mutate: (payload) => {
            if (!qc.isMutating(imageWrites)) updatePreferences.mutate(payload)
          },
        }}
        onCopy={copy}
      />
    )
  }
}

function ProfileTabSkeleton() {
  return (
    <div
      role="status"
      aria-busy="true"
      className="@container rounded-lg border border-border/80 bg-card p-4 shadow-[var(--panel-shadow)] sm:p-5"
    >
      <span className="sr-only">{uiText("加载中...")}</span>
      <div aria-hidden="true" className="space-y-5">
        <Skeleton className="h-5 w-24" />
        <div className="flex items-center gap-3">
          <Skeleton className="size-14 shrink-0 @lg:size-16" />
          <div className="min-w-0 flex-1 space-y-2">
            <Skeleton className="h-7 w-24" />
            <Skeleton className="h-3 w-2/3 max-w-60" />
          </div>
        </div>
        <div className="grid gap-4 @lg:grid-cols-2">
          {[0, 1].map((index) => (
            <div key={index} className="space-y-2">
              <Skeleton className="h-4 w-16" />
              <Skeleton className="h-9 w-full" />
            </div>
          ))}
        </div>
        <Skeleton className="ml-auto h-10 @sm:h-9 @sm:w-24" />
      </div>
    </div>
  )
}
