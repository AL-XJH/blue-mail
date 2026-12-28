import { useCredentialMutation } from "@/hooks/use-credential-mutation"
import { authSessionGeneration } from "@/lib/auth-session"
import { fetchProfileStats } from "@/lib/profile-stats"
import { refreshAfterWrite } from "@/lib/query-cache"
import { uiMessage, uiText, useLanguage as useUiLanguage } from "@/lib/language"
import { ApiError, errorMessage } from "@/lib/ui-errors"
import { SELECTED_MAILBOX_STORAGE_KEY } from "@/lib/mail-storage"
import { copyToClipboard } from "@/lib/clipboard"
import * as React from "react"
import { useSectionQuery } from "@/hooks/use-section-query"
import { useIsMutating, useMutation, useQueryClient } from "@tanstack/react-query"
import type { PanelImperativeHandle } from "react-resizable-panels"
import { useLocation, useNavigate, useSearchParams } from "react-router-dom"
import {
  ArrowLeft,
  BarChart3,
  Ban,
  Contact,
  KeyRound,
  Laptop,
  LogOut,
  Mail,
  PanelLeftClose,
  PanelLeftOpen,
  Settings,
  Share2,
  Signature,
  Shield,
  SlidersHorizontal,
} from "lucide-react"
import { api, Mailbox, type ListResponse } from "@/lib/api"
import { cn } from "@/lib/utils"
import {
  getSidebarWidth,
  saveSidebarWidth,
  SIDEBAR_MAX_WIDTH,
  SIDEBAR_MIN_WIDTH,
} from "@/lib/sidebar-width"
import { patchMe, useMe } from "@/hooks/use-me"
import { hasAdminAccess, hasPermission } from "@/lib/permissions"
import { useLogout } from "@/hooks/use-logout"
import { usePageVisible } from "@/hooks/use-page-visible"
import { useIsMobile } from "@/hooks/use-mobile"
import { newPasswordProblem, validatePasswordConfirm } from "@/lib/validation"
import { Button } from "@/components/ui/button"
import { AppearancePicker } from "@/components/ui/appearance-picker"
import { UserAvatar } from "@/components/user-avatar"
import { Sheet, SheetContent, SheetTitle, SheetTrigger } from "@/components/ui/sheet"
import { Skeleton } from "@/components/ui/skeleton"
import { Separator } from "@/components/ui/separator"
import { ScrollArea } from "@/components/ui/scroll-area"
import { ResizableHandle, ResizablePanel, ResizablePanelGroup } from "@/components/ui/resizable"
import {
  Sidebar,
  SidebarContent,
  SidebarGroup,
  SidebarGroupContent,
  SidebarGroupLabel,
  SidebarHeader,
  SidebarMenu,
  SidebarMenuButton,
  SidebarMenuItem,
  SidebarProvider,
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
  blocked: { label: "被拦截邮件", icon: <Ban className="h-4 w-4" /> },
  stats: { label: "数据统计", icon: <BarChart3 className="h-4 w-4" /> },
}
const tabKeys = Object.keys(tabs) as Tab[]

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
    if (id) window.localStorage.setItem(SELECTED_MAILBOX_STORAGE_KEY, id)
    else window.localStorage.removeItem(SELECTED_MAILBOX_STORAGE_KEY)
  } catch {
    // 存储不可用时只保留内存中的选择，不能让整个页面挂载失败。
  }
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
  const sidebarPanelRef = React.useRef<PanelImperativeHandle>(null)
  const sidebarWidthRef = React.useRef(0)
  const sidebarSaveTimerRef = React.useRef<number | null>(null)
  const [sidebarDefaultWidth] = React.useState(getSidebarWidth)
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
    } else if (desktopCollapsed) {
      sidebarPanelRef.current?.expand()
      setDesktopCollapsed(false)
    } else {
      sidebarPanelRef.current?.collapse()
      setDesktopCollapsed(true)
    }
  }, [isMobile, desktopCollapsed, mobileSidebarOpen])
  // 与邮箱页同一口径：优先恢复浏览器缓存的像素宽度，没有缓存时用 255px。
  React.useEffect(() => {
    if (isMobile) return
    const frame = window.requestAnimationFrame(() => {
      const panel = sidebarPanelRef.current
      if (!panel || panel.isCollapsed()) return
      const width = sidebarDefaultWidth
      if (Math.abs(panel.getSize().inPixels - width) > 1) panel.resize(width)
    })
    return () => window.cancelAnimationFrame(frame)
  }, [isMobile, sidebarDefaultWidth])
  // 拖动时 onResize 每帧都会触发，localStorage 同步写入不适合逐帧执行；
  // 拖完再落盘，卸载时把待写入的宽度补上。
  React.useEffect(() => {
    return () => {
      if (sidebarSaveTimerRef.current === null) return
      window.clearTimeout(sidebarSaveTimerRef.current)
      sidebarSaveTimerRef.current = null
      if (sidebarWidthRef.current) saveSidebarWidth(sidebarWidthRef.current)
    }
  }, [])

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
    if (key === "rules") return canManageRules
    if (key === "blocked") return canManageBlocked
    if (key === "stats") return canViewStats
    return false
  })
  const tab: Tab = rawTab && visibleTabKeys.includes(rawTab) ? rawTab : "profile"
  // 联系人和无统计权限的资料页仅在侧栏缺少身份信息时才需要自有邮箱兜底。
  const needsMailboxFallback = !user?.displayName || !user.email
  const needsMailboxes =
    tab !== "apiTokens" &&
    (needsMailboxFallback || (tab !== "contacts" && (tab !== "profile" || canViewStats)))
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
    queryFn: api.publicSettings,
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
    enabled: canManageRules && tab === "rules",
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
  const statsMailbox = React.useMemo(
    () => mailboxes.data?.items.find((m) => m.id === (statsMailboxId || mailboxId)),
    [mailboxes.data?.items, statsMailboxId, mailboxId]
  )
  const clientsMailbox = React.useMemo(
    () => mailboxes.data?.items.find((m) => m.id === (clientsMailboxId || mailboxId)),
    [mailboxes.data?.items, clientsMailboxId, mailboxId]
  )
  const activeMailboxId = selectedMailbox?.id || ""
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
    // 完整统计（含按文件夹明细）只在「数据统计」页展示；个人中心概览改用轻量 summary，
    // 避免一进个人中心就拉全量按文件夹聚合。
    queryKey: ["mail-stats-full", statsMailbox?.id || ""],
    queryFn: fetchProfileStats,
    enabled: tab === "stats" && !!statsMailbox?.id && canViewStats,
  })
  const overviewStats = useSectionQuery({
    // 与邮件页共用 summary 缓存键（mail.tsx 也是 ["mail-stats", mailboxId] + mailStatsSummary），
    // 只取总数/星标等计数，不拉按文件夹聚合。
    queryKey: ["mail-stats", selectedMailbox?.id || ""],
    queryFn: ({ signal }) => api.mailStatsSummary(selectedMailbox?.id || "", signal),
    enabled: tab === "profile" && !!selectedMailbox?.id && canViewStats,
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
      // 拒绝控制字符、双向格式字符（RLO 等）与零宽字符，防止伪造显示名；后端仍需权威校验。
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
    onSettled: (res, error, { mailboxId }, generation) => {
      if (generation !== authSessionGeneration()) return
      // 逐封清理可能只完成了一部分，回执丢失也要丢弃旧列表与统计。
      if (
        !error ||
        !(error instanceof ApiError) ||
        [0, 408].includes(error.status) ||
        error.status >= 500
      )
        resetMailAfterBulkWrite(qc, mailboxId)
      if (res) toast({ title: uiMessage("已处理 {0} 封邮件", [res.affected]) })
      else
        toast({
          title: uiText("清理失败"),
          description: errorMessage(error),
          variant: "destructive",
        })
    },
  })
  const applyMailbox = useMutation({
    // 邮箱申请是有副作用的提交，断网时应立刻报错，不能等重连后迟发。
    networkMode: "always",
    retry: false,
    mutationFn: api.applyMailbox,
    onSuccess: (mailbox) => {
      // 新 ID 必须和列表一起生效，否则下方的身份校验会在回刷完成前选回旧邮箱。
      // 邮件页也会校验同一个本地选择，只补齐已有的两份列表，不能用单条响应冒充全量。
      const lists = { queryKey: ["mailboxes"] }
      void qc.cancelQueries(lists)
      if (canAccessMail) {
        qc.setQueriesData<ListResponse<Mailbox>>(lists, (current) => {
          if (!current || current.items.some((item) => item.id === mailbox.id)) return undefined
          return { ...current, items: [...current.items, { ...mailbox, access: "owner" }] }
        })
        setMailboxId(mailbox.id)
      }
      void qc.invalidateQueries(lists)
      refreshAfterWrite(qc, ["mailbox-apply-options"])
      qc.invalidateQueries({ queryKey: ["me"] })
      toast({ title: uiText("邮箱已申请") })
    },
    onError: (error) =>
      toast({
        title: uiText("申请失败"),
        description: errorMessage(error),
        variant: "destructive",
      }),
  })
  React.useEffect(() => {
    if (!mailboxes.isSuccess) return
    const items = mailboxes.data?.items || []
    if (items.length === 0) {
      if (mailboxId) setMailboxId("")
      saveSelectedMailboxId("")
      return
    }
    if (!mailboxId || !items.some((m) => m.id === mailboxId)) setMailboxId(items[0].id)
  }, [mailboxId, mailboxes.isSuccess, mailboxes.data?.items])
  React.useEffect(() => {
    saveSelectedMailboxId(mailboxId)
  }, [mailboxId])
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

  const logout = useLogout()
  async function copy(text: string) {
    const ok = await copyToClipboard(text)
    toast({ title: uiText(ok ? "已复制" : "复制失败，请手动选择文本") })
  }
  function setTab(next: Tab) {
    const visibleNext = visibleTabKeys.includes(next) ? next : "profile"
    setParams(visibleNext === "profile" ? {} : { tab: visibleNext })
    setMobileSidebarOpen(false)
  }
  if (me.isLoading)
    return (
      <div className="grid h-svh place-items-center text-muted-foreground">
        {uiText("加载中...")}
      </div>
    )
  if (me.isError || !user)
    return (
      <div className="grid h-svh place-items-center text-muted-foreground">
        {uiText("登录状态已失效")}
      </div>
    )

  const sidebarContent = (
    <Sidebar collapsible="none" className="h-full w-full border-r bg-sidebar">
      <SidebarHeader
        className={cn(
          "flex h-14 justify-center border-b border-border/70 md:h-16",
          sidebarCollapsed ? "px-2" : "px-3"
        )}
      >
        <AccountHeader
          collapsed={sidebarCollapsed}
          name={user.displayName || selectedMailbox?.address || "BlueMail"}
          email={user.email || selectedMailbox?.address}
          avatarUrl={user.avatarUrl}
          onBack={() => navigate("/")}
        />
      </SidebarHeader>
      <SidebarContent>
        <SidebarGroup className="px-2 py-3">
          {!sidebarCollapsed && (
            <div className="flex items-center justify-between px-3 pb-2">
              <SidebarGroupLabel className="m-0 h-5 p-0 text-xs font-semibold uppercase text-muted-foreground">
                {uiText("个人中心")}
              </SidebarGroupLabel>
            </div>
          )}
          <SidebarGroupContent>
            <SidebarMenu>
              {visibleTabKeys.map((key) => (
                <SidebarMenuItem key={key}>
                  <SidebarMenuButton
                    isActive={tab === key}
                    aria-current={tab === key ? "page" : undefined}
                    aria-label={sidebarCollapsed ? uiText(tabs[key].label) : undefined}
                    title={sidebarCollapsed ? uiText(tabs[key].label) : undefined}
                    className={cn(
                      "h-10 gap-3 px-3 text-sm data-[active=true]:text-brand-strong md:h-9",
                      sidebarCollapsed && "justify-center px-0"
                    )}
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
                    aria-label={sidebarCollapsed ? uiText("后台管理") : undefined}
                    title={sidebarCollapsed ? uiText("后台管理") : undefined}
                    className={cn("h-9 px-3 text-sm", sidebarCollapsed && "justify-center px-0")}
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
      <div
        className={cn("mt-auto border-t p-2", sidebarCollapsed ? "flex flex-col items-center" : "")}
      >
        <Button
          type="button"
          variant="ghost"
          size={sidebarCollapsed ? "icon" : "sm"}
          className={cn(
            "h-9 gap-3 text-sm text-muted-foreground hover:bg-destructive/10 hover:text-destructive dark:hover:text-rose-300",
            !sidebarCollapsed && "w-full justify-start"
          )}
          aria-label={sidebarCollapsed ? uiText("退出登录") : undefined}
          title={sidebarCollapsed ? uiText("退出登录") : undefined}
          onClick={logout}
        >
          <LogOut className="h-4 w-4" />
          {!sidebarCollapsed && <span>{uiText("退出登录")}</span>}
        </Button>
        {!isMobile && (
          <>
            <Separator className="my-2" />
            <Button
              type="button"
              variant="ghost"
              size={sidebarCollapsed ? "icon" : "sm"}
              className={cn("h-9 gap-3 text-sm", !sidebarCollapsed && "w-full justify-start")}
              aria-label={sidebarCollapsed ? uiText("展开侧栏") : undefined}
              aria-expanded={!sidebarCollapsed}
              aria-keyshortcuts="Control+b Meta+b"
              onClick={toggleSidebar}
            >
              {sidebarCollapsed ? (
                <PanelLeftOpen className="h-4 w-4" />
              ) : (
                <PanelLeftClose className="h-4 w-4" />
              )}
              {!sidebarCollapsed && <span>{uiText("收起侧栏")}</span>}
            </Button>
          </>
        )}
      </div>
    </Sidebar>
  )

  return (
    <div className="h-svh overflow-hidden bg-background">
      <SidebarProvider className="h-full min-h-0 w-full" onShortcutToggle={toggleSidebar}>
        {isMobile ? (
          <div className="flex h-full w-full min-w-0 max-w-full flex-col">
            <header className="flex h-14 shrink-0 items-center gap-2 border-b border-border/70 bg-card px-3">
              <Sheet open={mobileSidebarOpen} onOpenChange={setMobileSidebarOpen}>
                <SheetTrigger asChild>
                  <Button size="icon" variant="ghost" aria-label={uiText("打开导航")}>
                    <PanelLeftOpen className="h-4 w-4" />
                  </Button>
                </SheetTrigger>
                <SheetContent
                  side="left"
                  className="w-[86vw] max-w-80 p-0 [&>button]:hidden"
                  aria-describedby={undefined}
                >
                  <SheetTitle className="sr-only">{uiText("个人中心导航")}</SheetTitle>
                  <div className="h-svh pb-[env(safe-area-inset-bottom)]">{sidebarContent}</div>
                </SheetContent>
              </Sheet>
              <div className="min-w-0 flex-1 truncate text-lg font-semibold tracking-tight">
                {uiText(tabs[tab].label)}
              </div>
              <AppearancePicker />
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
            <ScrollArea className="min-h-0 min-w-0 flex-1">
              <main className="w-full min-w-0 max-w-full overflow-x-hidden p-4">{renderTab()}</main>
            </ScrollArea>
          </div>
        ) : (
          <ResizablePanelGroup direction="horizontal" className="h-full min-h-0 w-full">
            <ResizablePanel
              panelRef={sidebarPanelRef}
              collapsible
              collapsedSize={56}
              defaultSize={sidebarDefaultWidth}
              minSize={SIDEBAR_MIN_WIDTH}
              maxSize={SIDEBAR_MAX_WIDTH}
              groupResizeBehavior="preserve-pixel-size"
              onResize={({ inPixels }) => {
                setDesktopCollapsed(inPixels <= 60)
                const width = inPixels || sidebarPanelRef.current?.getSize().inPixels
                if (!width || width <= 60) return
                sidebarWidthRef.current = width
                if (sidebarSaveTimerRef.current !== null) {
                  window.clearTimeout(sidebarSaveTimerRef.current)
                }
                sidebarSaveTimerRef.current = window.setTimeout(() => {
                  sidebarSaveTimerRef.current = null
                  saveSidebarWidth(width)
                }, 250)
              }}
            >
              {sidebarContent}
            </ResizablePanel>
            <ResizableHandle />
            <ResizablePanel defaultSize="85%" minSize="60%">
              <section className="flex h-full min-h-0 flex-col">
                <header className="flex h-16 shrink-0 items-center border-b border-border/70 bg-card">
                  <div className="mx-auto flex w-full max-w-4xl items-center justify-between gap-3 px-6">
                    <div className="text-xl font-semibold tracking-tight">
                      {uiText(tabs[tab].label)}
                    </div>
                    <AppearancePicker />
                  </div>
                </header>
                <ScrollArea className="min-h-0 flex-1">
                  <main className="mx-auto w-full max-w-4xl p-6">{renderTab()}</main>
                </ScrollArea>
              </section>
            </ResizablePanel>
          </ResizablePanelGroup>
        )}
      </SidebarProvider>
    </div>
  )
  function renderTab() {
    return <React.Suspense fallback={<ProfileTabSkeleton />}>{tabContent()}</React.Suspense>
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
          mailboxes={canAccessMail ? mailboxes.data?.items || [] : []}
          applyOptions={mailboxApplyOptions.data}
          applyPending={applyMailbox.isPending}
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
          selectedMailboxId={mailboxId}
          externalImapEnabled={externalImapEnabled}
          externalGmailOAuthConfigured={externalGmailOAuthConfigured}
          externalOutlookOAuthConfigured={externalOutlookOAuthConfigured}
          externalAccounts={externalImapAccounts.data?.items || []}
          externalFailed={externalImapAccounts.isError}
          onSelect={setMailboxId}
          onCopy={copy}
          onOpen={(id) => {
            if (!canAccessMail) return
            setMailboxId(id)
            navigate("/")
          }}
          onApply={(payload) => applyMailbox.mutateAsync(payload).then(() => undefined)}
        />
      )
    if (tab === "sharing") return <MailboxSharingSection mailboxes={mailboxes.data?.items || []} />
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
          loading={contacts.isFetching}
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
          defaultMailboxId={activeMailboxId}
          canListLabels={canListRuleLabels}
          canNotify={canAccessMail && canReadMail}
          canForward={canManageForwardAddresses && canReadMail}
          directory={canManageForwardAddresses ? forwardDirectory : undefined}
          telegram={passwordPending || telegramSettings.isError ? undefined : telegramSettings.data}
          telegramPending={passwordPending || telegramSettings.isFetching}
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
    if (tab === "stats")
      return (
        <StatsSection
          stats={stats.data}
          loading={stats.isPending}
          failed={stats.isError}
          mailboxes={mailboxes.data?.items || []}
          onMailboxChange={setStatsMailboxId}
          mailbox={statsMailbox}
          onRefresh={() => stats.refetch()}
          canCleanup={canOrganizeMail}
          cleanupPending={cleanupPending}
          onCleanup={(payload) => {
            if (
              canOrganizeMail &&
              payload.mailboxId === statsMailbox?.id &&
              !qc.isMutating(cleanupWrites)
            )
              cleanup.mutate(payload)
          }}
        />
      )
    return (
      <ProfileOverview
        user={user!}
        profile={{
          isPending: namePending,
          mutate: (form) => {
            if (!qc.isMutating(nameWrites)) profile.mutate(form)
          },
        }}
        password={{ mutate: submitPassword, isPending: passwordPending }}
        passwordFormRef={passwordFormRef}
        stats={overviewStats.data}
        statsLoading={mailboxes.isLoading || overviewStats.isLoading}
        showStats={canViewStats}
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

function AccountHeader({
  collapsed,
  name,
  email,
  avatarUrl,
  onBack,
}: {
  collapsed: boolean
  name: string
  email?: string
  avatarUrl?: string
  onBack: () => void
}) {
  useUiLanguage()

  const displayName = cleanAccountName(name, email)
  if (collapsed)
    return (
      <div className="flex justify-center">
        <UserAvatar
          src={avatarUrl}
          name={displayName}
          className="size-8 rounded-full"
          fallbackClassName="bg-brand-soft text-sm font-semibold text-brand-strong"
          imageClassName="object-cover"
        />
      </div>
    )
  return (
    <div className="flex h-8 items-center justify-between gap-2">
      <div className="flex min-w-0 items-center gap-2">
        <UserAvatar
          src={avatarUrl}
          name={displayName}
          className="size-8 shrink-0 rounded-full"
          fallbackClassName="bg-brand-soft text-xs font-semibold text-brand-strong"
          imageClassName="object-cover"
        />
        <div className="min-w-0 text-sm">
          <div className="truncate text-sm font-semibold leading-5">{displayName}</div>
        </div>
      </div>
      <div className="flex shrink-0 items-center gap-1">
        <Button
          type="button"
          variant="ghost"
          size="icon"
          className="size-8 rounded-lg text-muted-foreground"
          aria-label={uiText("返回邮箱")}
          onClick={onBack}
        >
          <ArrowLeft className="h-4 w-4" />
        </Button>
      </div>
    </div>
  )
}
function cleanAccountName(name: string, email?: string) {
  const value = name.trim()
  if (!value || (email && value.toLowerCase() === email.toLowerCase()))
    return email?.split("@")[0] || "用户"
  return value
}
