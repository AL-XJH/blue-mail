import { useCredentialMutation } from "@/hooks/use-credential-mutation"
import { authSessionGeneration, credentialMutationOptions } from "@/lib/auth-session"
import { ruleWriteOptions, ruleWriteUnconfirmed } from "@/lib/rule-write"
import type { SenderRuleInput } from "@/lib/sender-rule-change"
import { refreshAfterWrite } from "@/lib/query-cache"
import { uiMessage, type UiText, uiText, useLanguage as useUiLanguage } from "@/lib/language"
import { ApiError, errorMessage } from "@/lib/ui-errors"
import { safeExternalRedirectUrl } from "@/lib/safe-redirect"
import { SELECTED_MAILBOX_STORAGE_KEY } from "@/lib/mail-storage"
import { copyToClipboard } from "@/lib/clipboard"
import * as React from "react"
import { useIsMutating, useMutation, useQuery, useQueryClient } from "@tanstack/react-query"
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
  Moon,
  PanelLeftClose,
  PanelLeftOpen,
  Settings,
  Share2,
  SlidersHorizontal,
  Sun,
} from "lucide-react"
import {
  api,
  APIToken,
  ExternalImapAccountPayload,
  ExternalImapOAuthProvider,
  ExternalImapStorageMode,
  Mailbox,
  type TelegramSettings,
  type ListResponse,
  type SignaturePayload,
} from "@/lib/api"
import { cn } from "@/lib/utils"
import { applyTheme, getInitialTheme } from "@/lib/theme"
import {
  getSidebarWidth,
  saveSidebarWidth,
  SIDEBAR_MAX_WIDTH,
  SIDEBAR_MIN_WIDTH,
} from "@/lib/sidebar-width"
import { patchMe, useMe } from "@/hooks/use-me"
import { hasPermission } from "@/lib/permissions"
import { useLogout } from "@/hooks/use-logout"
import { usePageVisible } from "@/hooks/use-page-visible"
import { useIsMobile } from "@/hooks/use-mobile"
import { newPasswordProblem, validatePasswordConfirm } from "@/lib/validation"
import { Button } from "@/components/ui/button"
import { UserAvatar } from "@/components/user-avatar"
import { Sheet, SheetContent, SheetTitle, SheetTrigger } from "@/components/ui/sheet"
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
  CREDENTIAL_WRITE_KEY,
  PASSWORD_WRITE_KEY,
  resetRevokedCredentials,
  invalidateExternalImapAccounts,
  refreshExternalImap,
  resetMailAfterBulkWrite,
  writeContact,
  writeSenderRule,
} from "@/lib/profile-cache"

const ContactsSection = React.lazy(() => import("@/components/profile-contacts"))
const SignaturesSection = React.lazy(() => import("@/components/profile-signatures"))
const ApiTokensSection = React.lazy(() => import("@/components/profile-api-tokens"))
const MailboxSharingSection = React.lazy(() =>
  import("@/components/profile-sharing").then((module) => ({
    default: module.MailboxSharingSection,
  }))
)
const RulesSection = React.lazy(() =>
  import("@/components/profile-rules").then((module) => ({ default: module.RulesSection }))
)
const MailboxManagement = React.lazy(() =>
  import("@/components/profile-mailboxes").then((module) => ({ default: module.MailboxManagement }))
)

const StatsSection = React.lazy(() => import("@/components/profile-stats-panel"))

const ProfileOverview = React.lazy(() => import("@/components/profile-overview"))
const ClientSettingsSection = React.lazy(() => import("@/components/profile-clients"))
const BlockedSection = React.lazy(() => import("@/components/profile-blocked"))

const EXTERNAL_IMAP_OAUTH_HOSTS: Record<"gmail" | "outlook", readonly string[]> = {
  gmail: ["accounts.google.com"],
  outlook: ["login.microsoftonline.com"],
}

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
  signatures: { label: "签名管理", icon: <KeyRound className="h-4 w-4" /> },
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

function ruleSavedTitle(applied: number, failed: number): UiText {
  if (failed) {
    return uiMessage("收件规则已保存，已应用 {0} 封邮件，{1} 封处理失败", [applied, failed])
  }
  if (applied) return uiMessage("收件规则已保存，已应用 {0} 封邮件", [applied])
  return "收件规则已保存"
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
  const [darkMode, setDarkMode] = React.useState(getInitialTheme)
  const [blockedMailboxId, setBlockedMailboxId] = React.useState("all")
  // 拦截与白名单是两张独立表单，共用一份邮箱选择会让「在一处切换，另一处跟着变」，
  // 多邮箱用户随手提交就写错作用域。
  const [allowedMailboxId, setAllowedMailboxId] = React.useState("all")
  // 统计和第三方客户端只是查看配置，不能共用发信身份 mailboxId，否则看一眼就换了发件账号。
  const [statsMailboxId, setStatsMailboxId] = React.useState("")
  const [clientsMailboxId, setClientsMailboxId] = React.useState("")
  const [ruleDialogOpen, setRuleDialogOpen] = React.useState(false)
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
  const themeMountedRef = React.useRef(false)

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
  const mailboxes = useQuery({
    queryKey: ["mailboxes", "owned"],
    queryFn: api.myOwnedMailboxes,
    enabled: canAccessMail && needsMailboxes,
  })
  const mailboxApplyOptions = useQuery({
    queryKey: ["mailbox-apply-options"],
    queryFn: api.mailboxApplyOptions,
    enabled: canApplyMailbox && tab === "mailboxes",
  })
  const publicSettings = useQuery({
    queryKey: ["public-settings"],
    queryFn: api.publicSettings,
    enabled: tab === "profile" || tab === "mailboxes" || tab === "clients",
  })
  const apiTokens = useQuery({
    queryKey: ["api-tokens"],
    queryFn: api.apiTokens,
    enabled: tab === "apiTokens",
  })
  const contacts = useQuery({
    queryKey: ["contacts"],
    queryFn: api.contacts,
    enabled: canManageContacts && tab === "contacts",
  })
  const signatures = useQuery({
    queryKey: ["signatures"],
    queryFn: api.signatures,
    enabled: canManageSignatures && tab === "signatures",
  })
  const rules = useQuery({
    queryKey: ["rules"],
    queryFn: api.rules,
    enabled: canManageRules && tab === "rules",
  })
  const telegramSettings = useQuery({
    queryKey: ["telegram-settings"],
    queryFn: api.telegramSettings,
    enabled: canManageRules && tab === "rules",
  })
  const forwardAddresses = useQuery({
    queryKey: ["forward-addresses"],
    queryFn: api.forwardAddresses,
    enabled: canManageForwardAddresses && tab === "rules",
  })
  const allowed = useQuery({
    queryKey: ["allowed-senders"],
    queryFn: api.allowedSenders,
    enabled: canManageBlocked && tab === "blocked",
  })
  const blocked = useQuery({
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
    if (watchExternalAccounts)
      void qc.invalidateQueries({ queryKey: ["external-imap-accounts"] }, { cancelRefetch: false })
  })
  const externalImapAccounts = useQuery({
    queryKey: ["external-imap-accounts"],
    queryFn: () => api.externalImapAccounts(),
    enabled: watchExternalAccounts,
    refetchInterval: pageVisible && watchExternalAccounts ? 30_000 : false,
  })
  const stats = useQuery({
    // 完整统计（含按文件夹明细）只在「数据统计」页展示；个人中心概览改用轻量 summary，
    // 避免一进个人中心就拉全量按文件夹聚合。
    queryKey: ["mail-stats-full", statsMailbox?.id || ""],
    queryFn: () => api.mailStats(statsMailbox?.id || ""),
    enabled: tab === "stats" && !!statsMailbox?.id && canViewStats,
  })
  const overviewStats = useQuery({
    // 与邮件页共用 summary 缓存键（mail.tsx 也是 ["mail-stats", mailboxId] + mailStatsSummary），
    // 只取总数/星标等计数，不拉按文件夹聚合。
    queryKey: ["mail-stats", selectedMailbox?.id || ""],
    queryFn: () => api.mailStatsSummary(selectedMailbox?.id || ""),
    enabled: tab === "profile" && !!selectedMailbox?.id && canViewStats,
  })
  const profile = useMutation({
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
      if (hasUnsafeChar)
        return Promise.reject(new Error(uiText("显示名称不能包含控制字符或不可见字符")))
      return api.updateProfile({ displayName })
    },
    onSuccess: (data) => {
      patchMe(qc, data.user.id, { user: { displayName: data.user.displayName } })
      toast({ title: uiText("个人资料已保存") })
    },
    onError: (error) =>
      toast({
        title: uiText("保存失败"),
        description: errorMessage(error),
        variant: "destructive",
      }),
  })
  const updatePreferences = useMutation({
    mutationFn: api.updatePreferences,
    onSuccess: (data) => {
      if (user) patchMe(qc, user.id, { preferences: data.preferences })
      toast({
        title: uiText(
          data.preferences.showRemoteImages ? "已默认显示远程图片" : "已关闭默认显示远程图片"
        ),
      })
    },
    onError: (error) =>
      toast({
        title: uiText("设置失败"),
        description: errorMessage(error),
        variant: "destructive",
      }),
  })
  const passwordPending = useIsMutating({ mutationKey: PASSWORD_WRITE_KEY }) > 0
  const password = useMutation({
    mutationKey: PASSWORD_WRITE_KEY,
    ...credentialMutationOptions,
    onMutate: authSessionGeneration,
    onSettled: (): void => password.reset(),
    mutationFn: (form: FormData) => {
      const newPassword = String(form.get("newPassword") || "")
      validatePasswordConfirm(
        newPassword,
        String(form.get("confirmPassword") || ""),
        uiText("两次输入的新密码不一致")
      )
      const problem = newPasswordProblem(newPassword)
      if (problem) throw new Error(uiText(problem))
      return api.changePassword({
        currentPassword: String(form.get("currentPassword") || ""),
        newPassword,
      })
    },
    onSuccess: (_, _form, generation) => {
      resetRevokedCredentials(qc, generation)
      passwordFormRef.current?.reset()
      toast({ title: uiText("密码已更新") })
    },
    onError: (error) =>
      toast({
        title: uiText("修改失败"),
        description: errorMessage(error),
        variant: "destructive",
      }),
  })
  // 写入结果先合并到已有列表。回查失败也不能把已禁用或撤销的 Token 显示为可用。
  // 只接收元数据，创建响应中的一次性明文不得进入查询快照。
  function reconcileToken(id: string, item?: APIToken) {
    const key = ["api-tokens"]
    void qc.cancelQueries({ queryKey: key })
    qc.setQueryData<ListResponse<APIToken>>(key, (current) => {
      if (!current) return undefined
      const items = current.items.filter((token) => token.id !== id)
      if (!item) return { ...current, items }
      if (items.length === current.items.length) return { ...current, items: [item, ...items] }
      return { ...current, items: current.items.map((token) => (token.id === id ? item : token)) }
    })
    void qc.invalidateQueries({ queryKey: key })
  }
  // 写请求可能已经落库。回执不明时只回查列表，不重发写入，也不清空用户输入。
  function handleTokenError(error: Error, title: string, generation?: number) {
    if (generation !== authSessionGeneration()) return
    const status = error instanceof ApiError ? error.status : 0
    const uncertain = status === 0 || status >= 500
    toast({
      title: uiText(uncertain ? "无法确认 Token 操作结果" : title),
      description: uncertain
        ? uiText("请核对最新列表。若新建的 Token 未显示明文，请先撤销再重新创建。")
        : errorMessage(error),
      variant: "destructive",
    })
    if (uncertain || status === 404 || status === 409) return refreshAfterWrite(qc, ["api-tokens"])
  }
  const tokenWriteKey = [...CREDENTIAL_WRITE_KEY, "api-tokens"]
  const tokenPending = useIsMutating({ mutationKey: tokenWriteKey }) > 0
  const createApiToken = useMutation({
    mutationKey: tokenWriteKey,
    onMutate: authSessionGeneration,
    ...credentialMutationOptions,
    mutationFn: api.createApiToken,
    onSuccess: ({ item }) => {
      reconcileToken(item.id, item)
      toast({ title: uiText("API Token 已创建") })
    },
    onError: (error, _, generation) => handleTokenError(error, "创建失败", generation),
  })
  const updateApiToken = useMutation({
    mutationKey: tokenWriteKey,
    onMutate: authSessionGeneration,
    ...credentialMutationOptions,
    mutationFn: ({
      id,
      payload,
    }: {
      id: string
      payload: Parameters<typeof api.updateApiToken>[1]
    }) => api.updateApiToken(id, payload),
    onSuccess: (item) => {
      reconcileToken(item.id, item)
      toast({ title: uiText("API Token 已更新") })
    },
    onError: (error, _, generation) => handleTokenError(error, "更新失败", generation),
  })
  const deleteApiToken = useMutation({
    ...credentialMutationOptions,
    mutationKey: tokenWriteKey,
    onMutate: authSessionGeneration,
    mutationFn: api.deleteApiToken,
    onSuccess: (_, id) => {
      reconcileToken(id)
      toast({ title: uiText("API Token 已撤销") })
    },
    onError: (error, _, generation) => handleTokenError(error, "撤销失败", generation),
  })
  const saveContact = useMutation({
    mutationFn: (form: FormData) =>
      writeContact(qc, () =>
        api.createContact({
          name: String(form.get("name") || ""),
          email: String(form.get("email") || ""),
          note: String(form.get("note") || ""),
        })
      ),
    onSuccess: () => {
      toast({ title: uiText("联系人已保存") })
    },
    onError: (error) =>
      toast({
        title: uiText("保存失败"),
        description: errorMessage(error),
        variant: "destructive",
      }),
  })
  const deleteContact = useMutation({
    mutationFn: (id: string) =>
      writeContact(qc, async () => {
        const result = await api.deleteContact(id)
        if (result?.ok !== true) throw new ApiError(0, "响应内容格式错误")
        return { deletedId: id }
      }),
    onSuccess: () => {
      toast({ title: uiText("联系人已删除") })
    },
    onError: (error) =>
      toast({
        title: uiText("删除失败"),
        description: errorMessage(error),
        variant: "destructive",
      }),
  })
  const createSignature = useMutation({
    mutationFn: api.createSignature,
    onSuccess: () => {
      refreshAfterWrite(qc, ["signatures"])
      refreshAfterWrite(qc, ["signature"])
      toast({ title: uiText("签名已保存") })
    },
    onError: (error) =>
      toast({
        title: uiText("保存失败"),
        description: errorMessage(error),
        variant: "destructive",
      }),
  })
  const updateSignature = useMutation({
    mutationFn: ({ id, changes }: { id: string; changes: Partial<SignaturePayload> }) =>
      api.updateSignature(id, changes),
    onSuccess: () => {
      refreshAfterWrite(qc, ["signatures"])
      refreshAfterWrite(qc, ["signature"])
      toast({ title: uiText("签名已更新") })
    },
    onError: (error) =>
      toast({
        title: uiText("保存失败"),
        description: errorMessage(error),
        variant: "destructive",
      }),
  })
  const setDefaultSignature = useMutation({
    mutationFn: api.setDefaultSignature,
    onSuccess: () => {
      refreshAfterWrite(qc, ["signatures"])
      refreshAfterWrite(qc, ["signature"])
      toast({ title: uiText("默认签名已更新") })
    },
    onError: (error) =>
      toast({
        title: uiText("设置失败"),
        description: errorMessage(error),
        variant: "destructive",
      }),
  })
  const deleteSignature = useMutation({
    mutationFn: api.deleteSignature,
    onSuccess: () => {
      refreshAfterWrite(qc, ["signatures"])
      refreshAfterWrite(qc, ["signature"])
      toast({ title: uiText("签名已删除") })
    },
    onError: (error) =>
      toast({
        title: uiText("删除失败"),
        description: errorMessage(error),
        variant: "destructive",
      }),
  })
  function ruleFailure(error: Error, input: unknown, generation?: number) {
    if (generation !== authSessionGeneration()) return
    const uncertain = ruleWriteUnconfirmed(error)
    toast({
      title: uiText(
        uncertain
          ? "无法确认操作结果，请核对最新收件规则"
          : typeof input === "string"
            ? "删除失败"
            : "保存失败"
      ),
      description: uncertain ? uiText("请先核对规则列表，避免重复提交。") : errorMessage(error),
      variant: "destructive",
    })
  }
  const createOptions = ruleWriteOptions(qc, api.createRule)
  const rulePending = useIsMutating({ mutationKey: createOptions.mutationKey }) > 0
  const createRule = useMutation({
    ...createOptions,
    onError: ruleFailure,
    onSuccess: (rule, _, generation) => {
      if (generation !== authSessionGeneration()) return
      setRuleDialogOpen(false)
      const applied = rule.appliedExistingCount ?? 0
      const failed = rule.appliedExistingFailed ?? 0
      toast({
        title: ruleSavedTitle(applied, failed),
        ...(failed ? { variant: "destructive" as const } : {}),
      })
    },
  })
  const deleteRule = useMutation({
    ...ruleWriteOptions(qc, api.deleteRule),
    onError: ruleFailure,
    onSuccess: (_, __, generation) => {
      if (generation !== authSessionGeneration()) return
      toast({ title: uiText("规则已删除") })
    },
  })
  const telegramWrite = {
    ...credentialMutationOptions,
    mutationKey: [...CREDENTIAL_WRITE_KEY, "telegram"],
    onMutate: authSessionGeneration,
  }
  const telegramPending = useIsMutating({ mutationKey: telegramWrite.mutationKey }) > 0
  function telegramFailure(error: Error, title: string, generation?: number) {
    if (generation !== authSessionGeneration()) return
    // 服务端可能已经提交，之后的 webhook 注册或快照读取才超时。只重新读取配置。
    const uncertain = !(error instanceof ApiError) || error.status === 0 || error.status >= 500
    if (uncertain || error.status === 404) void refreshAfterWrite(qc, ["telegram-settings"])
    toast({
      title: uiText(uncertain ? "无法确认 Telegram 配置，请核对最新设置" : title),
      description: errorMessage(error),
      variant: "destructive",
    })
  }
  const saveTelegramSettings = useMutation({
    ...telegramWrite,
    mutationFn: api.saveTelegramSettings,
    onSuccess: (item, _, generation) => {
      if (generation !== authSessionGeneration()) return
      // 首次加载和测试后的回查都可能晚于保存返回，不能让旧目标覆盖已保存的设置。
      void qc.cancelQueries({ queryKey: ["telegram-settings"] })
      qc.setQueryData(["telegram-settings"], item)
      toast({ title: uiText("Telegram 通知已保存") })
    },
    onError: (error, _, generation) => telegramFailure(error, "保存失败", generation),
  })
  const testTelegramSettings = useMutation({
    ...telegramWrite,
    mutationFn: api.testTelegramSettings,
    onSuccess: (_, _input, generation) => {
      if (generation !== authSessionGeneration()) return
      void refreshAfterWrite(qc, ["telegram-settings"])
      toast({ title: uiText("Telegram 测试消息已发送") })
    },
    onError: (error, _, generation) => {
      if (generation !== authSessionGeneration()) return
      void refreshAfterWrite(qc, ["telegram-settings"])
      toast({ title: uiText("测试失败"), description: errorMessage(error), variant: "destructive" })
    },
  })
  const deleteTelegramSettings = useMutation({
    ...telegramWrite,
    mutationFn: api.deleteTelegramSettings,
    onSuccess: (_, _input, generation) => {
      if (generation !== authSessionGeneration()) return
      // DELETE 只返回 ok，回查失败时也不能继续显示已删除的机器人和启用状态。
      const key = ["telegram-settings"]
      void qc.cancelQueries({ queryKey: key })
      qc.setQueryData<TelegramSettings>(
        key,
        (previous) =>
          previous && {
            available: previous.available,
            configured: false,
            tokenSet: false,
            botUsername: "",
            chatId: "",
            enabled: false,
          }
      )
      void qc.invalidateQueries({ queryKey: key })
      toast({ title: uiText("Telegram 配置已删除") })
    },
    onError: (error, _, generation) => telegramFailure(error, "删除失败", generation),
  })
  const requestForwardAddress = useMutation({
    mutationFn: api.requestForwardAddressVerification,
    onSuccess: (item) => {
      refreshAfterWrite(qc, ["forward-addresses"])
      toast({ title: uiText(item.verified ? "邮箱已验证" : "验证码已发送") })
    },
    onError: (error) =>
      toast({
        title: uiText("发送失败"),
        description: errorMessage(error),
        variant: "destructive",
      }),
  })
  const verifyForwardAddress = useCredentialMutation({
    mutationFn: ({ id, code }: { id: string; code: string }) => api.verifyForwardAddress(id, code),
    onSuccess: () => {
      refreshAfterWrite(qc, ["forward-addresses"])
      toast({ title: uiText("转发邮箱验证成功") })
    },
    onError: (error) =>
      toast({
        title: uiText("验证失败"),
        description: errorMessage(error),
        variant: "destructive",
      }),
  })
  const deleteForwardAddress = useMutation({
    mutationFn: api.deleteForwardAddress,
    onSuccess: () => {
      refreshAfterWrite(qc, ["forward-addresses"])
      toast({ title: uiText("转发邮箱已移除") })
    },
    onError: (error) =>
      toast({
        title: uiText("移除失败"),
        description: errorMessage(error),
        variant: "destructive",
      }),
  })
  // 两份名单互相影响。离开再回来时仍需等待之前的写入，离线时也不能排队重放旧确认。
  const senderWrite = {
    mutationKey: ["sender-rules"],
    onMutate: authSessionGeneration,
    networkMode: "always",
    retry: false,
  } as const
  const senderPending = useIsMutating({ mutationKey: senderWrite.mutationKey }) > 0
  function senderFailure(
    error: Error,
    generation?: number,
    deletedFrom?: "blocked-senders" | "allowed-senders"
  ) {
    if (generation !== authSessionGeneration()) return
    const status = error instanceof ApiError ? error.status : 0
    const uncertain = status === 0 || status >= 500
    toast({
      title: uiText(
        uncertain ? "无法确认操作结果，请核对最新名单" : deletedFrom ? "删除失败" : "保存失败"
      ),
      description: errorMessage(error),
      variant: "destructive",
    })
    // 新增可能已写入且删除了反向规则，之后的回读才失败。删除只影响一份名单。
    if (uncertain || status === 404 || status === 409) {
      if (deletedFrom) return refreshAfterWrite(qc, [deletedFrom])
      return Promise.all([
        refreshAfterWrite(qc, ["blocked-senders"]),
        refreshAfterWrite(qc, ["allowed-senders"]),
      ])
    }
  }
  const createBlocked = useMutation({
    ...senderWrite,
    mutationFn: (input: SenderRuleInput) =>
      writeSenderRule(qc, "blocked-senders", () => api.createBlockedSender(input)),
    onSuccess: (item, _, generation) => {
      if (generation !== authSessionGeneration()) return
      if (item.removedOpposite) void refreshAfterWrite(qc, ["allowed-senders"])
      toast({
        title: uiText("拦截规则已保存"),
        description: item.removedOpposite ? "该地址原在白名单中，已自动移出白名单" : undefined,
      })
    },
    onError: (error, _, generation) => senderFailure(error, generation),
  })
  const deleteBlocked = useMutation({
    ...senderWrite,
    mutationFn: (id: string) =>
      writeSenderRule(qc, "blocked-senders", async () => {
        await api.deleteBlockedSender(id)
        return id
      }),
    onSuccess: (_, __, generation) => {
      if (generation !== authSessionGeneration()) return
      toast({ title: uiText("拦截规则已删除") })
    },
    onError: (error, _, generation) => senderFailure(error, generation, "blocked-senders"),
  })
  const createAllowed = useMutation({
    ...senderWrite,
    mutationFn: (input: SenderRuleInput) =>
      writeSenderRule(qc, "allowed-senders", () => api.createAllowedSender(input)),
    onSuccess: (item, _, generation) => {
      if (generation !== authSessionGeneration()) return
      if (item.removedOpposite) void refreshAfterWrite(qc, ["blocked-senders"])
      toast({
        title: uiText("白名单规则已保存"),
        description: item.removedOpposite ? "该地址原在拦截列表中，已自动移出拦截列表" : undefined,
      })
    },
    onError: (error, _, generation) => senderFailure(error, generation),
  })
  const deleteAllowed = useMutation({
    ...senderWrite,
    mutationFn: (id: string) =>
      writeSenderRule(qc, "allowed-senders", async () => {
        await api.deleteAllowedSender(id)
        return id
      }),
    onSuccess: (_, __, generation) => {
      if (generation !== authSessionGeneration()) return
      toast({ title: uiText("白名单已移除") })
    },
    onError: (error, _, generation) => senderFailure(error, generation, "allowed-senders"),
  })
  const cleanup = useMutation({
    // 清理入口现在挂在「数据统计」页，目标邮箱由该页自己的选择器决定，所以把
    // mailboxId 一并传进来，而不是固定用账户页的当前邮箱。
    mutationFn: api.cleanupMail,
    onSuccess: (res, { mailboxId }) => {
      resetMailAfterBulkWrite(qc, mailboxId)
      toast({ title: uiMessage("已处理 {0} 封邮件", [res.affected]) })
    },
    onError: (error) =>
      toast({
        title: uiText("清理失败"),
        description: errorMessage(error),
        variant: "destructive",
      }),
  })
  const applyMailbox = useMutation({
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
  const createExternalImap = useCredentialMutation({
    mutationFn: api.createExternalImapAccount,
    onSuccess: () => {
      invalidateExternalImapAccounts(qc)
      toast({ title: uiText("外部 IMAP 已保存") })
    },
    onError: (error) =>
      toast({
        title: uiText("保存失败"),
        description: errorMessage(error),
        variant: "destructive",
      }),
  })
  const updateExternalImap = useCredentialMutation({
    mutationFn: ({ id, payload }: { id: string; payload: ExternalImapAccountPayload }) =>
      api.updateExternalImapAccount(id, payload),
    onSuccess: (_, { id }) => {
      refreshExternalImap(qc, id, "replace")
      toast({ title: uiText("外部 IMAP 已更新") })
    },
    onError: (error) =>
      toast({
        title: uiText("更新失败"),
        description: errorMessage(error),
        variant: "destructive",
      }),
  })
  const deleteExternalImap = useMutation({
    mutationFn: api.deleteExternalImapAccount,
    onSuccess: (_, id) => {
      refreshExternalImap(qc, id, "replace")
      toast({ title: uiText("外部 IMAP 已删除") })
    },
    onError: (error) =>
      toast({
        title: uiText("删除失败"),
        description: errorMessage(error),
        variant: "destructive",
      }),
  })
  const testExternalImap = useMutation({
    mutationFn: api.testExternalImapAccount,
    // 测试会写入连接状态，成功时还会更新远端文件夹快照。
    onSettled: (_, _error, id) => refreshExternalImap(qc, id, "test"),
    onSuccess: (res) => toast({ title: uiMessage("连接成功，发现 {0} 个文件夹", [res.folders]) }),
    onError: (error) =>
      toast({
        title: uiText("连接失败"),
        description: errorMessage(error),
        variant: "destructive",
      }),
  })
  const syncExternalImap = useMutation({
    mutationFn: api.syncExternalImapAccount,
    // 部分文件夹导入后仍可能收到 400，失败也要更新状态和已导入的邮件。
    onSettled: (_, _error, id) => refreshExternalImap(qc, id, "sync"),
    onSuccess: (run) => {
      toast({ title: uiMessage("同步完成：导入 {0}，跳过 {1}", [run.imported, run.skipped]) })
    },
    onError: (error) =>
      toast({
        title: uiText("同步失败"),
        description: errorMessage(error),
        variant: "destructive",
      }),
  })
  const startExternalOAuth = useMutation({
    mutationFn: ({
      provider,
      accountId,
      mailboxId,
      email,
      storageMode,
    }: {
      provider: ExternalImapOAuthProvider
      accountId?: string
      mailboxId: string
      email: string
      storageMode: ExternalImapStorageMode
    }) =>
      api.startExternalImapOAuth(provider, {
        accountId,
        mailboxId,
        email,
        storageMode,
        syncReadState: true,
        enabled: true,
      }),
    onSuccess: (res, variables) => {
      // 只放行后端实际使用的授权主机（external_imap.go 中的 AuthURL）。
      const target = safeExternalRedirectUrl(res.url, EXTERNAL_IMAP_OAUTH_HOSTS[variables.provider])
      if (!target) {
        toast({
          title: uiText("授权失败"),
          description: uiText("授权地址无效，请联系管理员"),
          variant: "destructive",
        })
        return
      }
      window.location.assign(target)
    },
    onError: (error) =>
      toast({
        title: uiText("授权失败"),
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
    applyTheme(darkMode, themeMountedRef.current)
    themeMountedRef.current = true
  }, [darkMode])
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
        className={cn("border-b border-border/70 py-3", sidebarCollapsed ? "px-2" : "px-3")}
      >
        <AccountHeader
          collapsed={sidebarCollapsed}
          name={user.displayName || selectedMailbox?.address || "BlueMail"}
          email={user.email || selectedMailbox?.address}
          avatarUrl={user.avatarUrl}
          darkMode={darkMode}
          onToggleTheme={() => setDarkMode((v) => !v)}
          onBack={() => navigate("/")}
        />
      </SidebarHeader>
      <SidebarContent>
        <SidebarGroup className="p-0">
          {!sidebarCollapsed && (
            <div className="flex items-center justify-between px-2 pb-1 pt-3">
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
                    className={cn("h-9 px-3 text-sm", sidebarCollapsed && "justify-center px-0")}
                    onClick={() => setTab(key)}
                  >
                    {tabs[key].icon}
                    {!sidebarCollapsed && <span>{uiText(tabs[key].label)}</span>}
                  </SidebarMenuButton>
                </SidebarMenuItem>
              ))}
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
          className={cn("text-muted-foreground", !sidebarCollapsed && "w-full justify-start")}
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
              className={cn(!sidebarCollapsed && "w-full justify-start")}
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
            <header className="flex h-14 shrink-0 items-center gap-2 border-b border-border/70 px-3">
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
              <div className="min-w-0 flex-1 text-lg font-semibold tracking-tight">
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
                <header className="flex h-20 shrink-0 items-center border-b border-border/70">
                  <div className="mx-auto flex w-full max-w-4xl items-center px-6">
                    <div className="text-2xl font-semibold tracking-tight">
                      {uiText(tabs[tab].label)}
                    </div>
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
    return (
      <React.Suspense
        fallback={
          <p role="status" className="text-sm text-muted-foreground">
            {uiText("加载中...")}
          </p>
        }
      >
        {tabContent()}
      </React.Suspense>
    )
  }

  function tabContent() {
    if (tab === "mailboxes")
      return (
        <MailboxManagement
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
          externalPending={
            createExternalImap.isPending ||
            updateExternalImap.isPending ||
            deleteExternalImap.isPending ||
            testExternalImap.isPending ||
            syncExternalImap.isPending ||
            startExternalOAuth.isPending
          }
          externalSyncingId={syncExternalImap.isPending ? syncExternalImap.variables || "" : ""}
          onSelect={setMailboxId}
          onCopy={copy}
          onOpen={(id) => {
            if (!canAccessMail) return
            setMailboxId(id)
            navigate("/")
          }}
          onApply={(payload) => applyMailbox.mutateAsync(payload).then(() => undefined)}
          onCreateExternal={async (payload) => {
            try {
              await createExternalImap.mutateAsync(payload)
              return true
            } catch {
              return false
            }
          }}
          onStartExternalOAuth={(provider, payload) =>
            startExternalOAuth.mutate({ provider, ...payload })
          }
          onReauthorizeExternal={(account) => {
            if (!account.oauthProvider) return
            startExternalOAuth.mutate({
              provider: account.oauthProvider,
              accountId: account.id,
              mailboxId: account.mailboxId,
              email: account.username,
              storageMode: account.storageMode,
            })
          }}
          onUpdateExternal={async (id, payload) => {
            try {
              await updateExternalImap.mutateAsync({ id, payload })
              return true
            } catch {
              return false
            }
          }}
          onDeleteExternal={(id) => deleteExternalImap.mutate(id)}
          onTestExternal={(id) => testExternalImap.mutate(id)}
          onSyncExternal={(id) => syncExternalImap.mutate(id)}
        />
      )
    if (tab === "sharing") return <MailboxSharingSection mailboxes={mailboxes.data?.items || []} />
    if (tab === "apiTokens")
      return (
        <ApiTokensSection
          user={user}
          items={apiTokens.data?.items || []}
          loading={apiTokens.isPending}
          failed={apiTokens.isError}
          retrying={apiTokens.isFetching}
          onRetry={() => void apiTokens.refetch()}
          pending={passwordPending || tokenPending}
          // 明文仅留在本次展示组件中。解除 mutation 订阅后 gcTime: 0 才能回收凭据和响应。
          onCreate={(payload) => createApiToken.mutateAsync(payload).finally(createApiToken.reset)}
          onUpdate={(id, payload) =>
            updateApiToken.mutateAsync({ id, payload }).finally(updateApiToken.reset)
          }
          onDelete={deleteApiToken.mutateAsync}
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
          items={signatures.data?.items || []}
          mailboxes={mailboxes.data?.items || []}
          loading={signatures.isPending}
          failed={signatures.isError}
          retrying={signatures.isFetching}
          onRetry={() => void signatures.refetch()}
          pending={
            createSignature.isPending ||
            updateSignature.isPending ||
            setDefaultSignature.isPending ||
            deleteSignature.isPending
          }
          onCreate={async (form) => {
            try {
              await createSignature.mutateAsync(form)
              return true
            } catch {
              return false
            }
          }}
          onUpdate={(id, changes) => updateSignature.mutateAsync({ id, changes })}
          onSetDefault={(id) => setDefaultSignature.mutate(id)}
          onDelete={deleteSignature.mutateAsync}
        />
      )
    if (tab === "contacts")
      return (
        <ContactsSection
          items={contacts.data?.items || []}
          loading={contacts.isFetching}
          failed={contacts.isError}
          onRetry={() => void contacts.refetch()}
          pending={saveContact.isPending || deleteContact.isPending}
          onSave={async (form) => {
            try {
              await saveContact.mutateAsync(form)
              return true
            } catch {
              return false
            }
          }}
          onDelete={deleteContact.mutateAsync}
          onCopy={copy}
        />
      )
    if (tab === "rules")
      return (
        <RulesSection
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
          forwardAddresses={
            canManageForwardAddresses ? forwardAddresses.data?.items || [] : undefined
          }
          telegram={passwordPending || telegramSettings.isError ? undefined : telegramSettings.data}
          telegramPending={passwordPending || telegramPending || telegramSettings.isFetching}
          telegramFailed={telegramSettings.isError}
          onRetryTelegram={() => void telegramSettings.refetch()}
          twoFactorEnabled={Boolean(user?.twoFactorEnabled)}
          open={ruleDialogOpen}
          creating={createRule.isPending}
          onOpenChange={setRuleDialogOpen}
          onCreate={(payload) => {
            if (!qc.isMutating({ mutationKey: createOptions.mutationKey }))
              createRule.mutate(payload)
          }}
          onDelete={deleteRule.mutateAsync}
          deleting={rulePending}
          onRequestForwardAddress={(email) => requestForwardAddress.mutateAsync(email)}
          onVerifyForwardAddress={(id, code) => verifyForwardAddress.mutateAsync({ id, code })}
          onDeleteForwardAddress={(id) => deleteForwardAddress.mutate(id)}
          onSaveTelegram={(payload) =>
            saveTelegramSettings.mutateAsync(payload).finally(saveTelegramSettings.reset)
          }
          onTestTelegram={() => testTelegramSettings.mutateAsync().then(() => undefined)}
          onDeleteTelegram={() => deleteTelegramSettings.mutateAsync().then(() => undefined)}
          pending={
            rulePending ||
            requestForwardAddress.isPending ||
            verifyForwardAddress.isPending ||
            deleteForwardAddress.isPending
          }
        />
      )
    if (tab === "blocked")
      return (
        <BlockedSection
          items={blocked.data?.items || []}
          allowedItems={allowed.data?.items || []}
          blockedStatus={blocked}
          allowedStatus={allowed}
          mailboxes={mailboxes.data?.items || []}
          mailboxId={blockedMailboxId}
          onMailboxChange={setBlockedMailboxId}
          allowedMailboxId={allowedMailboxId}
          onAllowedMailboxChange={setAllowedMailboxId}
          onCreate={createBlocked.mutateAsync}
          onDelete={deleteBlocked.mutateAsync}
          onCreateAllowed={createAllowed.mutateAsync}
          onDeleteAllowed={deleteAllowed.mutateAsync}
          pending={senderPending}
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
          cleanupPending={cleanup.isPending}
          onCleanup={cleanup.mutate}
        />
      )
    return (
      <ProfileOverview
        user={user!}
        profile={profile}
        password={{ mutate: password.mutate, isPending: passwordPending }}
        passwordFormRef={passwordFormRef}
        stats={overviewStats.data}
        showStats={canViewStats}
        twoFactorAvailable={publicSettings.data?.twoFactorEnabled !== false}
        showRemoteImages={me.data?.preferences?.showRemoteImages === true}
        updatePreferences={updatePreferences}
        onCopy={copy}
      />
    )
  }
}

function AccountHeader({
  collapsed,
  name,
  email,
  avatarUrl,
  darkMode,
  onToggleTheme,
  onBack,
}: {
  collapsed: boolean
  name: string
  email?: string
  avatarUrl?: string
  darkMode: boolean
  onToggleTheme: () => void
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
          fallbackClassName="text-sm font-semibold"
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
          fallbackClassName="text-xs font-semibold"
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
          onClick={onToggleTheme}
        >
          {darkMode ? <Sun className="h-4 w-4" /> : <Moon className="h-4 w-4" />}
        </Button>
        <Button
          type="button"
          variant="ghost"
          size="icon"
          className="size-8 rounded-lg text-muted-foreground"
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
