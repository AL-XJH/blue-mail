import {
  uiMessage,
  type UiText,
  getInitialLanguage,
  uiText,
  useLanguage as useUiLanguage,
} from "@/lib/language"
import { ApiError, errorMessage } from "@/lib/ui-errors"
import { safeExternalRedirectUrl } from "@/lib/safe-redirect"

const EXTERNAL_IMAP_OAUTH_HOSTS: Record<"gmail" | "outlook", readonly string[]> = {
  gmail: ["accounts.google.com"],
  outlook: ["login.microsoftonline.com"],
}
const LINUXDO_OAUTH_HOSTS: readonly string[] = ["connect.linux.do"]
import { SELECTED_MAILBOX_STORAGE_KEY } from "@/lib/mail-storage"
import { copyToClipboard } from "@/lib/clipboard"
import { MailStatistics } from "@/components/mail-statistics"

import * as React from "react"
import { useMutation, useQuery, useQueryClient, type QueryClient } from "@tanstack/react-query"
import type { PanelImperativeHandle } from "react-resizable-panels"
import { useNavigate, useSearchParams } from "react-router-dom"
import {
  ArrowLeft,
  BarChart3,
  Ban,
  Bell,
  CalendarClock,
  Clock3,
  Contact,
  Copy,
  Eye,
  ArrowDown,
  ArrowUp,
  GripVertical,
  History,
  Info,
  KeyRound,
  Laptop,
  Link2,
  LogOut,
  Mail,
  MailCheck,
  MailX,
  MoreHorizontal,
  Moon,
  PanelLeftClose,
  PanelLeftOpen,
  PencilLine,
  Plus,
  RefreshCcw,
  Search,
  Settings,
  Share2,
  ShieldCheck,
  SlidersHorizontal,
  Sun,
  Trash2,
  UserPlus,
  Users,
  X,
} from "lucide-react"
import { QRCodeSVG } from "qrcode.react"
import {
  api,
  APIToken,
  BlockedSender,
  AllowedSender,
  ExternalImapAccount,
  ExternalImapAccountPayload,
  ExternalImapFolder,
  ExternalImapOAuthProvider,
  ExternalImapStorageMode,
  ExternalImapTlsMode,
  ForwardAddress,
  MailboxShare,
  MailboxShareAuditEvent,
  MailboxSharePayload,
  MailboxShareUpdatePayload,
  MailFolder,
  MailLabel,
  MailRule,
  MailRuleAction,
  MailRuleCondition,
  Mailbox,
  MailboxApplyOptions,
  MailSignature,
  MailStats,
  PermissionLimits,
  ShareUser,
  TelegramSettings,
  User,
  UserNotification,
  UserPreferences,
} from "@/lib/api"
import { cn } from "@/lib/utils"
import { applyTheme, getInitialTheme } from "@/lib/theme"
import { DisplayMode, useDisplayMode } from "@/lib/display-mode"
import {
  getSidebarWidth,
  saveSidebarWidth,
  SIDEBAR_MAX_WIDTH,
  SIDEBAR_MIN_WIDTH,
} from "@/lib/sidebar-width"
import { useShowSenderAvatars } from "@/lib/sender-avatars"
import { useMe } from "@/hooks/use-me"
import { hasAdminAccess, hasPermission } from "@/lib/permissions"
import { useLogout } from "@/hooks/use-logout"
import { useIsMobile } from "@/hooks/use-mobile"
import { useDebouncedValue } from "@/lib/use-debounced-value"
import { validatePasswordConfirm } from "@/lib/validation"
import { Button } from "@/components/ui/button"
import { PasswordInput } from "@/components/ui/password-input"
import { Input } from "@/components/ui/input"
import { Label } from "@/components/ui/label"
import { Textarea } from "@/components/ui/textarea"
import { Badge } from "@/components/ui/badge"
import { Avatar, AvatarFallback } from "@/components/ui/avatar"
import { UserAvatar } from "@/components/user-avatar"
import { StatusBadge } from "@/components/status-badge"
import { Card, CardContent, CardHeader, CardTitle } from "@/components/ui/card"
import {
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuItem,
  DropdownMenuSeparator,
  DropdownMenuTrigger,
} from "@/components/ui/dropdown-menu"
import { Checkbox } from "@/components/ui/checkbox"
import { Switch } from "@/components/ui/switch"
import {
  Dialog,
  DialogContent,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from "@/components/ui/dialog"
import { Sheet, SheetContent, SheetTitle, SheetTrigger } from "@/components/ui/sheet"
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from "@/components/ui/select"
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
import { ConfirmDialog } from "@/components/confirm-dialog"
import { TelegramSettingsCard } from "@/components/telegram-settings-card"
import {
  actionSummary,
  commonRuleFolders,
  conditionFieldLabels,
  conditionFields,
  conditionOperatorLabels,
  conditionOperatorsForField,
  conditionPlaceholder,
  conditionSummary,
  defaultConditionOperator,
  isForwardEmail,
  normalizeDraftAction,
  ruleActionLabels,
  type RuleConditionField,
  type RuleConditionOperator,
  type RuleCreatePayload,
} from "@/components/mail-rule-utils"
import { useToast } from "@/hooks/use-toast"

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
type PendingConfirm = {
  title: UiText
  description?: UiText
  confirmText: string
  destructive?: boolean
  onConfirm: () => void
}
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

// 外部 IMAP 账号同时被账号页和邮箱页使用，两个缓存键必须一起失效，
// 抽出来避免新增调用点时漏掉其中一个。
function invalidateExternalImapAccounts(qc: QueryClient) {
  qc.invalidateQueries({ queryKey: ["external-imap-accounts"] })
  qc.invalidateQueries({ queryKey: ["mail-external-accounts"] })
}

function usePageVisible() {
  const [visible, setVisible] = React.useState(
    () => typeof document === "undefined" || document.visibilityState !== "hidden"
  )
  React.useEffect(() => {
    function onVisibilityChange() {
      setVisible(document.visibilityState !== "hidden")
    }
    document.addEventListener("visibilitychange", onVisibilityChange)
    onVisibilityChange()
    return () => document.removeEventListener("visibilitychange", onVisibilityChange)
  }, [])
  return visible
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
  const { toast } = useToast()
  const pageVisible = usePageVisible()

  // OAuth 授权回来会带 externalImapOauth=ok：立刻重拉账号列表，别让用户以为没添加上。
  // 另外浏览器可能整页从 bfcache 恢复，pageshow(persisted) 也要补一次。
  React.useEffect(() => {
    function refreshAfterOAuth() {
      const params = new URLSearchParams(window.location.search)
      if (params.get("externalImapOauth") !== "ok") return
      params.delete("externalImapOauth")
      const query = params.toString()
      window.history.replaceState(
        null,
        "",
        `${window.location.pathname}${query ? `?${query}` : ""}`
      )
      invalidateExternalImapAccounts(qc)
      // 新建账号与「重新授权」走同一个回调参数；文案必须两边都对，
      // 不能对重授权说「已添加」——用户会以为多了一条重复账号。
      toast({ title: uiText("外部邮箱授权成功") })
    }
    refreshAfterOAuth()
    function onPageShow(event: PageTransitionEvent) {
      if (event.persisted) {
        invalidateExternalImapAccounts(qc)
      }
    }
    window.addEventListener("pageshow", onPageShow)
    return () => window.removeEventListener("pageshow", onPageShow)
  }, [qc, toast])
  const passwordFormRef = React.useRef<HTMLFormElement>(null)
  const twoFactorFormRef = React.useRef<HTMLFormElement>(null)
  const sidebarPanelRef = React.useRef<PanelImperativeHandle>(null)
  const sidebarWidthRef = React.useRef(0)
  const sidebarSaveTimerRef = React.useRef<number | null>(null)
  const [sidebarDefaultWidth] = React.useState(getSidebarWidth)
  const [sidebarCollapsed, setSidebarCollapsed] = React.useState(false)
  const [mailboxId, setMailboxId] = React.useState(readSelectedMailboxId)
  const [darkMode, setDarkMode] = React.useState(getInitialTheme)
  const [displayMode, setDisplayMode] = useDisplayMode()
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
  // 邮箱列表被多个 tab 使用（侧栏当前身份、邮箱管理、共享、客户端、签名、规则、黑白名单、统计）；
  // 个人资料默认 tab 概览统计也按当前邮箱拉取，同样依赖它；仅 API Token 页不需要。
  const needsMailboxes = tab !== "apiTokens"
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
  const publicSettings = useQuery({ queryKey: ["public-settings"], queryFn: api.publicSettings })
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
    enabled: canManageRules && tab === "rules",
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
  const externalImapAccounts = useQuery({
    queryKey: ["external-imap-accounts"],
    queryFn: () => api.externalImapAccounts(),
    enabled: canAccessMail && externalImapEnabled && tab === "mailboxes",
    refetchInterval: pageVisible && tab === "mailboxes" && externalImapEnabled ? 30_000 : false,
  })
  const ruleLabels = useQuery({
    queryKey: ["labels", "rules", activeMailboxId],
    queryFn: () => api.labels(activeMailboxId),
    enabled:
      tab === "rules" && !!activeMailboxId && canManageRules && (canReadMail || canManageLabels),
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
  // 外部 IMAP 导入/同步可能在后台持续跑；页面隐藏时不做任何轮询，恢复可见时补拉一次状态。
  const wasPageVisibleRef = React.useRef(pageVisible)
  React.useEffect(() => {
    const becameVisible = !wasPageVisibleRef.current && pageVisible
    wasPageVisibleRef.current = pageVisible
    if (becameVisible && tab === "mailboxes" && canAccessMail && externalImapEnabled) {
      void qc.invalidateQueries({ queryKey: ["external-imap-accounts"] })
    }
  }, [pageVisible, tab, canAccessMail, externalImapEnabled, qc])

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
      qc.setQueryData(["me"], data)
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
      qc.setQueryData(
        ["me"],
        (current: { user: User; preferences?: UserPreferences } | undefined) =>
          current ? { ...current, preferences: data.preferences } : current
      )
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
  const password = useMutation({
    mutationFn: (form: FormData) => {
      const newPassword = String(form.get("newPassword") || "")
      validatePasswordConfirm(
        newPassword,
        String(form.get("confirmPassword") || ""),
        uiText("两次输入的新密码不一致")
      )
      // 后端 bcrypt 上限 72 字节（UTF-8），提交前本地校验，避免提交后才报错。
      if (new TextEncoder().encode(newPassword).length > 72)
        throw new Error(uiText("密码过长，最多 72 字节（一个中文字符约占 3 字节）"))
      return api.changePassword({
        currentPassword: String(form.get("currentPassword") || ""),
        newPassword,
      })
    },
    onSuccess: () => {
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
  const setupTwoFactor = useMutation({
    mutationFn: (currentPassword: string) => api.setupTwoFactor(currentPassword),
    onSuccess: () => toast({ title: uiText("双因素密钥已生成") }),
    onError: (error) =>
      toast({
        title: uiText("生成失败"),
        description: errorMessage(error),
        variant: "destructive",
      }),
  })
  const enableTwoFactor = useMutation({
    mutationFn: (form: FormData) =>
      api.enableTwoFactor(
        String(form.get("code") || ""),
        String(form.get("currentPassword") || "")
      ),
    onSuccess: (data) => {
      qc.setQueryData(["me"], data)
      setupTwoFactor.reset()
      twoFactorFormRef.current?.reset()
      toast({ title: uiText("双因素认证已启用") })
    },
    onError: (error) =>
      toast({
        title: uiText("启用失败"),
        description: errorMessage(error),
        variant: "destructive",
      }),
  })
  const disableTwoFactor = useMutation({
    mutationFn: (form: FormData) =>
      api.disableTwoFactor(
        String(form.get("code") || ""),
        String(form.get("currentPassword") || "")
      ),
    onSuccess: (data) => {
      qc.setQueryData(["me"], data)
      twoFactorFormRef.current?.reset()
      toast({ title: uiText("双因素认证已关闭") })
    },
    onError: (error) =>
      toast({
        title: uiText("关闭失败"),
        description: errorMessage(error),
        variant: "destructive",
      }),
  })
  const createApiToken = useMutation({
    mutationFn: (payload: {
      name: string
      expiresAt?: string
      scopes: string[]
      currentPassword: string
    }) => api.createApiToken(payload),
    onSuccess: (res) => {
      qc.invalidateQueries({ queryKey: ["api-tokens"] })
      toast({ title: uiText("API Token 已创建") })
      return res
    },
    onError: (error) =>
      toast({
        title: uiText("创建失败"),
        description: errorMessage(error),
        variant: "destructive",
      }),
  })
  const updateApiToken = useMutation({
    mutationFn: ({
      id,
      payload,
    }: {
      id: string
      payload: {
        name?: string
        expiresAt?: string
        disabled?: boolean
        scopes?: string[]
        currentPassword?: string
      }
    }) => api.updateApiToken(id, payload),
    onSuccess: () => {
      qc.invalidateQueries({ queryKey: ["api-tokens"] })
      toast({ title: uiText("API Token 已更新") })
    },
    onError: (error) =>
      toast({
        title: uiText("更新失败"),
        description: errorMessage(error),
        variant: "destructive",
      }),
  })
  const deleteApiToken = useMutation({
    mutationFn: api.deleteApiToken,
    onSuccess: () => {
      qc.invalidateQueries({ queryKey: ["api-tokens"] })
      toast({ title: uiText("API Token 已撤销") })
    },
    onError: (error) =>
      toast({
        title: uiText("撤销失败"),
        description: errorMessage(error),
        variant: "destructive",
      }),
  })
  const createContact = useMutation({
    mutationFn: (form: FormData) =>
      api.createContact({
        name: String(form.get("name") || ""),
        email: String(form.get("email") || ""),
        note: String(form.get("note") || ""),
      }),
    onSuccess: () => {
      qc.invalidateQueries({ queryKey: ["contacts"] })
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
    mutationFn: api.deleteContact,
    onSuccess: () => {
      qc.invalidateQueries({ queryKey: ["contacts"] })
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
    mutationFn: (form: FormData) =>
      api.createSignature({
        mailboxId: String(form.get("mailboxId") || ""),
        name: String(form.get("name") || ""),
        content: String(form.get("content") || ""),
        isDefault: form.get("isDefault") === "on",
      }),
    onSuccess: () => {
      qc.invalidateQueries({ queryKey: ["signatures"] })
      qc.invalidateQueries({ queryKey: ["signature"] })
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
    mutationFn: ({ id, form }: { id: string; form: FormData }) =>
      api.updateSignature(id, {
        mailboxId: String(form.get("mailboxId") || ""),
        name: String(form.get("name") || ""),
        content: String(form.get("content") || ""),
        isDefault: form.get("isDefault") === "on",
      }),
    onSuccess: () => {
      qc.invalidateQueries({ queryKey: ["signatures"] })
      qc.invalidateQueries({ queryKey: ["signature"] })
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
      qc.invalidateQueries({ queryKey: ["signatures"] })
      qc.invalidateQueries({ queryKey: ["signature"] })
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
      qc.invalidateQueries({ queryKey: ["signatures"] })
      qc.invalidateQueries({ queryKey: ["signature"] })
      toast({ title: uiText("签名已删除") })
    },
    onError: (error) =>
      toast({
        title: uiText("删除失败"),
        description: errorMessage(error),
        variant: "destructive",
      }),
  })
  const createRule = useMutation({
    mutationFn: (payload: {
      mailboxId: string
      name: string
      matchMode: "all" | "any"
      conditions: MailRuleCondition[]
      actions: MailRuleAction[]
      applyToExisting: boolean
      stopProcessing: boolean
      enabled: boolean
    }) => api.createRule(payload),
    onSuccess: (rule) => {
      qc.invalidateQueries({ queryKey: ["rules"] })
      qc.invalidateQueries({ queryKey: ["messages"] })
      qc.invalidateQueries({ queryKey: ["mail-stats"] })
      qc.invalidateQueries({ queryKey: ["mail-stats-full"] })
      qc.invalidateQueries({ queryKey: ["labels"] })
      setRuleDialogOpen(false)
      const applied = rule.appliedExistingCount ?? 0
      const failed = rule.appliedExistingFailed ?? 0
      toast({
        title: ruleSavedTitle(applied, failed),
        ...(failed ? { variant: "destructive" as const } : {}),
      })
    },
    onError: (error) =>
      toast({
        title: uiText("保存失败"),
        description: errorMessage(error),
        variant: "destructive",
      }),
  })
  const deleteRule = useMutation({
    mutationFn: api.deleteRule,
    onSuccess: () => {
      qc.invalidateQueries({ queryKey: ["rules"] })
      toast({ title: uiText("规则已删除") })
    },
    onError: (error) =>
      toast({
        title: uiText("删除失败"),
        description: errorMessage(error),
        variant: "destructive",
      }),
  })
  const saveTelegramSettings = useMutation({
    mutationFn: api.saveTelegramSettings,
    onSuccess: (item) => {
      qc.setQueryData(["telegram-settings"], item)
      toast({ title: uiText("Telegram 通知已保存") })
    },
    onError: (error) =>
      toast({
        title: uiText("保存失败"),
        description: errorMessage(error),
        variant: "destructive",
      }),
  })
  const testTelegramSettings = useMutation({
    mutationFn: api.testTelegramSettings,
    onSuccess: () => {
      qc.invalidateQueries({ queryKey: ["telegram-settings"] })
      toast({ title: uiText("Telegram 测试消息已发送") })
    },
    onError: (error) => {
      qc.invalidateQueries({ queryKey: ["telegram-settings"] })
      toast({ title: uiText("测试失败"), description: errorMessage(error), variant: "destructive" })
    },
  })
  const deleteTelegramSettings = useMutation({
    mutationFn: api.deleteTelegramSettings,
    onSuccess: () => {
      qc.invalidateQueries({ queryKey: ["telegram-settings"] })
      toast({ title: uiText("Telegram 配置已删除") })
    },
    onError: (error) =>
      toast({
        title: uiText("删除失败"),
        description: errorMessage(error),
        variant: "destructive",
      }),
  })
  const requestForwardAddress = useMutation({
    mutationFn: api.requestForwardAddressVerification,
    onSuccess: (item) => {
      qc.invalidateQueries({ queryKey: ["forward-addresses"] })
      toast({ title: uiText(item.verified ? "邮箱已验证" : "验证码已发送") })
    },
    onError: (error) =>
      toast({
        title: uiText("发送失败"),
        description: errorMessage(error),
        variant: "destructive",
      }),
  })
  const verifyForwardAddress = useMutation({
    mutationFn: ({ id, code }: { id: string; code: string }) => api.verifyForwardAddress(id, code),
    onSuccess: () => {
      qc.invalidateQueries({ queryKey: ["forward-addresses"] })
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
      qc.invalidateQueries({ queryKey: ["forward-addresses"] })
      toast({ title: uiText("转发邮箱已移除") })
    },
    onError: (error) =>
      toast({
        title: uiText("移除失败"),
        description: errorMessage(error),
        variant: "destructive",
      }),
  })
  const createBlocked = useMutation({
    mutationFn: (form: FormData) =>
      api.createBlockedSender({
        mailboxId: blockedMailboxId === "all" ? "" : blockedMailboxId,
        email: String(form.get("email") || ""),
        reason: String(form.get("reason") || ""),
      }),
    onSuccess: (item) => {
      qc.invalidateQueries({ queryKey: ["blocked-senders"] })
      // 同一地址在白名单里时后端会顺手清掉，白名单永远优先，不提示的话
      // 用户会以为「加了拦截但没生效」。
      if (item.removedOpposite) qc.invalidateQueries({ queryKey: ["allowed-senders"] })
      toast({
        title: uiText("拦截规则已保存"),
        description: item.removedOpposite ? "该地址原在白名单中，已自动移出白名单" : undefined,
      })
    },
    onError: (error) =>
      toast({
        title: uiText("保存失败"),
        description: errorMessage(error),
        variant: "destructive",
      }),
  })
  const deleteBlocked = useMutation({
    mutationFn: api.deleteBlockedSender,
    onSuccess: () => {
      qc.invalidateQueries({ queryKey: ["blocked-senders"] })
      toast({ title: uiText("拦截规则已删除") })
    },
    onError: (error) =>
      toast({
        title: uiText("删除失败"),
        description: errorMessage(error),
        variant: "destructive",
      }),
  })
  const createAllowed = useMutation({
    mutationFn: (form: FormData) =>
      api.createAllowedSender({
        mailboxId: allowedMailboxId === "all" ? "" : allowedMailboxId,
        email: String(form.get("email") || ""),
        reason: String(form.get("reason") || ""),
      }),
    onSuccess: (item) => {
      qc.invalidateQueries({ queryKey: ["allowed-senders"] })
      if (item.removedOpposite) qc.invalidateQueries({ queryKey: ["blocked-senders"] })
      toast({
        title: uiText("白名单已添加"),
        description: item.removedOpposite ? "该地址原在拦截列表中，已自动移出拦截列表" : undefined,
      })
    },
    onError: (error) =>
      toast({
        title: uiText("保存失败"),
        description: errorMessage(error),
        variant: "destructive",
      }),
  })
  const deleteAllowed = useMutation({
    mutationFn: api.deleteAllowedSender,
    onSuccess: () => {
      qc.invalidateQueries({ queryKey: ["allowed-senders"] })
      toast({ title: uiText("白名单已移除") })
    },
    onError: (error) =>
      toast({
        title: uiText("移除失败"),
        description: errorMessage(error),
        variant: "destructive",
      }),
  })
  const cleanup = useMutation({
    // 清理入口现在挂在「数据统计」页，目标邮箱由该页自己的选择器决定，所以把
    // mailboxId 一并传进来，而不是固定用账户页的当前邮箱。
    mutationFn: ({
      target,
      mailboxId: targetMailboxId,
    }: {
      target: "empty-trash" | "empty-spam" | "archive-read-inbox"
      mailboxId?: string
    }) => api.cleanupMail({ mailboxId: targetMailboxId || mailboxId, target }),
    onSuccess: (res) => {
      qc.invalidateQueries({ queryKey: ["mail-stats"] })
      qc.invalidateQueries({ queryKey: ["mail-stats-full"] })
      qc.invalidateQueries({ queryKey: ["folders"] })
      qc.invalidateQueries({ queryKey: ["messages"] })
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
      qc.invalidateQueries({ queryKey: ["mailboxes", "owned"] })
      qc.invalidateQueries({ queryKey: ["mailbox-apply-options"] })
      qc.invalidateQueries({ queryKey: ["me"] })
      setMailboxId(mailbox.id)
      toast({ title: uiText("邮箱已申请") })
    },
    onError: (error) =>
      toast({
        title: uiText("申请失败"),
        description: errorMessage(error),
        variant: "destructive",
      }),
  })
  const createExternalImap = useMutation({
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
  const updateExternalImap = useMutation({
    mutationFn: ({ id, payload }: { id: string; payload: ExternalImapAccountPayload }) =>
      api.updateExternalImapAccount(id, payload),
    onSuccess: () => {
      invalidateExternalImapAccounts(qc)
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
    onSuccess: () => {
      invalidateExternalImapAccounts(qc)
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
    onSuccess: (run) => {
      qc.invalidateQueries({ queryKey: ["external-imap-accounts"] })
      qc.invalidateQueries({ queryKey: ["folders"] })
      qc.invalidateQueries({ queryKey: ["messages"] })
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
    if (!result) return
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
    toast(messages[result] || { title: uiText("Linux.do 绑定未完成") })
    if (result === "linked") qc.invalidateQueries({ queryKey: ["linuxdo-identity"] })
    const next = new URLSearchParams(params)
    next.delete("linuxdo")
    setParams(next, { replace: true })
  }, [params, qc, setParams, toast])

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
  function toggleSidebar() {
    if (sidebarCollapsed) {
      sidebarPanelRef.current?.expand()
      setSidebarCollapsed(false)
    } else {
      sidebarPanelRef.current?.collapse()
      setSidebarCollapsed(true)
    }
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
      <SidebarProvider className="h-full min-h-0 w-full">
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
                setSidebarCollapsed(inPixels <= 60)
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
    if (tab === "mailboxes")
      return (
        <MailboxManagement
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
          loading={apiTokens.isLoading}
          pending={createApiToken.isPending || updateApiToken.isPending || deleteApiToken.isPending}
          onCreate={(payload) => createApiToken.mutateAsync(payload)}
          onUpdate={(id, payload) => updateApiToken.mutateAsync({ id, payload })}
          onDelete={(id) => deleteApiToken.mutate(id)}
          onCopy={copy}
        />
      )
    if (tab === "clients")
      return (
        <ClientSettingsSection
          mailboxes={mailboxes.data?.items || []}
          selectedMailboxId={clientsMailbox?.id || ""}
          hostname={publicSettings.data?.publicHostname}
          hostnameLoading={publicSettings.isPending}
          onSelectMailbox={setClientsMailboxId}
          onCopy={copy}
        />
      )
    if (tab === "signatures")
      return (
        <SignaturesSection
          items={signatures.data?.items || []}
          mailboxes={mailboxes.data?.items || []}
          loading={signatures.isLoading}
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
          onUpdate={(id, form) => updateSignature.mutateAsync({ id, form })}
          onSetDefault={(id) => setDefaultSignature.mutate(id)}
          onDelete={(id) => deleteSignature.mutate(id)}
        />
      )
    if (tab === "contacts")
      return (
        <ContactsSection
          items={contacts.data?.items || []}
          loading={contacts.isLoading}
          pending={createContact.isPending}
          onCreate={async (form) => {
            try {
              await createContact.mutateAsync(form)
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
          mailboxes={mailboxes.data?.items || []}
          labels={ruleLabels.data?.items || []}
          forwardAddresses={forwardAddresses.data?.items || []}
          telegram={telegramSettings.data}
          twoFactorEnabled={Boolean(user?.twoFactorEnabled)}
          open={ruleDialogOpen}
          onOpenChange={setRuleDialogOpen}
          onCreate={(payload) => {
            if (!createRule.isPending) createRule.mutate(payload)
          }}
          onDelete={deleteRule.mutateAsync}
          deleting={deleteRule.isPending}
          onRequestForwardAddress={(email) => requestForwardAddress.mutateAsync(email)}
          onVerifyForwardAddress={(id, code) => verifyForwardAddress.mutateAsync({ id, code })}
          onDeleteForwardAddress={(id) => deleteForwardAddress.mutate(id)}
          onSaveTelegram={(payload) => saveTelegramSettings.mutateAsync(payload)}
          onTestTelegram={() => testTelegramSettings.mutateAsync().then(() => undefined)}
          onDeleteTelegram={() => deleteTelegramSettings.mutateAsync().then(() => undefined)}
          pending={
            createRule.isPending ||
            requestForwardAddress.isPending ||
            verifyForwardAddress.isPending ||
            deleteForwardAddress.isPending ||
            saveTelegramSettings.isPending ||
            testTelegramSettings.isPending ||
            deleteTelegramSettings.isPending
          }
        />
      )
    if (tab === "blocked")
      return (
        <BlockedSection
          items={blocked.data?.items || []}
          allowedItems={allowed.data?.items || []}
          mailboxes={mailboxes.data?.items || []}
          mailboxId={blockedMailboxId}
          onMailboxChange={setBlockedMailboxId}
          allowedMailboxId={allowedMailboxId}
          onAllowedMailboxChange={setAllowedMailboxId}
          onCreate={(form) => createBlocked.mutateAsync(form)}
          onDelete={deleteBlocked.mutateAsync}
          onCreateAllowed={(form) => createAllowed.mutateAsync(form)}
          onDeleteAllowed={deleteAllowed.mutateAsync}
          allowedPending={createAllowed.isPending}
          pending={createBlocked.isPending || deleteBlocked.isPending}
          allowedDeletePending={deleteAllowed.isPending}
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
          onCleanup={(target) =>
            cleanup.mutate({ target, mailboxId: statsMailbox?.id || mailboxId })
          }
        />
      )
    return (
      <ProfileOverview
        user={user!}
        profile={profile}
        password={password}
        passwordFormRef={passwordFormRef}
        stats={overviewStats.data}
        showStats={canViewStats}
        displayMode={displayMode}
        onDisplayModeChange={setDisplayMode}
        showRemoteImages={me.data?.preferences?.showRemoteImages === true}
        updatePreferences={updatePreferences}
        twoFactorFormRef={twoFactorFormRef}
        setupTwoFactor={setupTwoFactor}
        enableTwoFactor={enableTwoFactor}
        disableTwoFactor={disableTwoFactor}
        onCopy={copy}
      />
    )
  }
}

function ProfileOverview({
  user,
  profile,
  password,
  passwordFormRef,
  stats,
  showStats,
  displayMode,
  onDisplayModeChange,
  showRemoteImages,
  updatePreferences,
  twoFactorFormRef,
  setupTwoFactor,
  enableTwoFactor,
  disableTwoFactor,
  onCopy,
}: {
  user: {
    email: string
    displayName: string
    avatarUrl?: string
    role: string
    disabled: boolean
    twoFactorEnabled: boolean
    createdAt: string
    limits?: PermissionLimits
  }
  profile: { mutate: (form: FormData) => void; isPending: boolean }
  password: { mutate: (form: FormData) => void; isPending: boolean }
  passwordFormRef: React.RefObject<HTMLFormElement | null>
  stats?: Partial<MailStats>
  showStats: boolean
  displayMode: DisplayMode
  onDisplayModeChange: (mode: DisplayMode) => void
  showRemoteImages: boolean
  updatePreferences: {
    mutate: (payload: { showRemoteImages: boolean }) => void
    isPending: boolean
  }
  twoFactorFormRef: React.RefObject<HTMLFormElement | null>
  setupTwoFactor: {
    data?: { secret: string; otpauthUrl: string }
    mutate: (currentPassword: string) => void
    reset: () => void
    isPending: boolean
  }
  enableTwoFactor: { mutate: (form: FormData) => void; isPending: boolean }
  disableTwoFactor: { mutate: (form: FormData) => void; isPending: boolean }
  onCopy: (text: string) => void
}) {
  useUiLanguage()
  const [showSenderAvatars, setShowSenderAvatars] = useShowSenderAvatars()
  const qc = useQueryClient()
  const { toast } = useToast()
  // Same query key as the page-level query, so this reads the shared cache.
  const publicSettings = useQuery({ queryKey: ["public-settings"], queryFn: api.publicSettings })
  // 站点级开关关掉时 /me/2fa/setup 一律 400；旧界面照样给出按钮，点开才报错。
  const twoFactorAvailable = publicSettings.data?.twoFactorEnabled !== false
  const avatarInputRef = React.useRef<HTMLInputElement>(null)
  const uploadAvatar = useMutation({
    mutationFn: api.updateAvatar,
    onSuccess: async () => {
      await qc.invalidateQueries({ queryKey: ["me"] })
      toast({ title: uiText("头像已更新") })
    },
    onError: (error) =>
      toast({
        title: uiText("头像上传失败"),
        description: errorMessage(error),
        variant: "destructive",
      }),
  })
  const [confirmRemoveAvatar, setConfirmRemoveAvatar] = React.useState(false)
  const removeAvatar = useMutation({
    mutationFn: api.deleteAvatar,
    onSuccess: async () => {
      await qc.invalidateQueries({ queryKey: ["me"] })
      toast({ title: uiText("头像已移除") })
    },
    onError: (error) =>
      toast({
        title: uiText("移除头像失败"),
        description: errorMessage(error),
        variant: "destructive",
      }),
  })
  const [setupPassword, setSetupPassword] = React.useState("")

  return (
    <div className="space-y-6">
      <Card>
        <CardHeader>
          <CardTitle>{uiText("账户信息")}</CardTitle>
        </CardHeader>
        <CardContent className="space-y-6">
          <div className="flex flex-wrap items-center gap-4">
            <UserAvatar
              src={user.avatarUrl}
              name={user.displayName}
              className="h-16 w-16"
              fallbackClassName="text-xl font-semibold"
            />
            <div className="space-y-2">
              <div className="flex flex-wrap items-center gap-2">
                <Button
                  type="button"
                  variant="outline"
                  size="sm"
                  onClick={() => avatarInputRef.current?.click()}
                  disabled={uploadAvatar.isPending}
                >
                  {uploadAvatar.isPending ? uiText("上传中...") : uiText("上传头像")}
                </Button>
                {user.avatarUrl && (
                  <>
                    <Button
                      type="button"
                      variant="ghost"
                      size="sm"
                      onClick={() => setConfirmRemoveAvatar(true)}
                      disabled={removeAvatar.isPending}
                    >
                      {removeAvatar.isPending ? uiText("移除中...") : uiText("移除头像")}
                    </Button>
                    <ConfirmDialog
                      open={confirmRemoveAvatar}
                      title="移除头像？"
                      description="移除后将显示默认头像，需要重新上传才能恢复。"
                      confirmText="移除"
                      destructive
                      pending={removeAvatar.isPending}
                      onOpenChange={setConfirmRemoveAvatar}
                      onConfirm={() =>
                        removeAvatar.mutate(undefined, {
                          onSettled: () => setConfirmRemoveAvatar(false),
                        })
                      }
                    />
                  </>
                )}
              </div>
              <p className="text-xs text-muted-foreground">
                {uiText("支持 JPG、PNG、WebP、GIF，最大 2 MB")}
              </p>
            </div>
            <Input
              ref={avatarInputRef}
              type="file"
              accept="image/jpeg,image/png,image/webp,image/gif"
              className="hidden"
              onChange={(event) => {
                const file = event.target.files?.[0]
                if (file) uploadAvatar.mutate(file)
                event.currentTarget.value = ""
              }}
            />
          </div>
          <form
            className="space-y-4"
            onSubmit={(e) => {
              e.preventDefault()
              if (profile.isPending) return
              profile.mutate(new FormData(e.currentTarget))
            }}
          >
            <div className="grid gap-4 md:grid-cols-2">
              <Field label={uiText("用户名")}>
                <Input value={user.email} readOnly />
              </Field>
              <Field label={uiText("显示名称")}>
                <Input name="displayName" defaultValue={user.displayName} maxLength={80} required />
              </Field>
            </div>
            <div className="flex justify-end">
              <Button disabled={profile.isPending}>
                {profile.isPending ? uiText("保存中...") : uiText("保存资料")}
              </Button>
            </div>
          </form>

          <Separator />

          <div className="grid gap-4 sm:grid-cols-3">
            <div className="min-w-0">
              <div className="text-xs text-muted-foreground">{uiText("角色")}</div>
              <div className="mt-1">
                <Badge>{user.role === "admin" ? uiText("超级管理员") : uiText("普通用户")}</Badge>
              </div>
            </div>
            <div className="min-w-0">
              <div className="text-xs text-muted-foreground">{uiText("账号状态")}</div>
              <div className="mt-1">
                <StatusBadge tone={user.disabled ? "muted" : "success"}>
                  {user.disabled ? uiText("已停用") : uiText("正常")}
                </StatusBadge>
              </div>
            </div>
            <div className="min-w-0">
              <div className="text-xs text-muted-foreground">{uiText("创建时间")}</div>
              <div className="mt-1 text-sm tabular-nums text-foreground/90">
                {new Date(user.createdAt).toLocaleString(getInitialLanguage())}
              </div>
            </div>
          </div>
        </CardContent>
      </Card>

      <Card>
        <CardHeader>
          <CardTitle>{uiText("账号配额")}</CardTitle>
        </CardHeader>
        <CardContent>
          <div className="grid grid-cols-2 gap-x-6 gap-y-4 sm:grid-cols-3 lg:grid-cols-5 lg:gap-x-0">
            <LimitBadge label={uiText("附件上限")} value={user.limits?.maxAttachmentMb} unit="MB" />
            <LimitBadge label={uiText("SMTP 每日")} value={user.limits?.smtpDailyLimit} unit="封" />
            <LimitBadge
              label={uiText("SMTP 每分钟")}
              value={user.limits?.smtpMinuteLimit}
              unit="封"
            />
            <LimitBadge
              label={uiText("IMAP 每分钟")}
              value={user.limits?.imapMinuteLimit}
              unit="次"
            />
            <LimitBadge
              label={uiText("POP3 每分钟")}
              value={user.limits?.pop3MinuteLimit}
              unit="次"
            />
          </div>
        </CardContent>
      </Card>

      {showStats && <StatsSummary stats={stats} />}

      <Card>
        <CardHeader>
          <CardTitle>{uiText("界面设置")}</CardTitle>
        </CardHeader>
        <CardContent className="space-y-3">
          <Field label={uiText("显示模式")}>
            <Select
              value={displayMode}
              onValueChange={(value) => onDisplayModeChange(value as DisplayMode)}
            >
              <SelectTrigger>
                <SelectValue />
              </SelectTrigger>
              <SelectContent>
                <SelectItem value="detailed">{uiText("详细")}</SelectItem>
                <SelectItem value="compact">{uiText("简洁")}</SelectItem>
              </SelectContent>
            </Select>
          </Field>
          <div className="flex items-center justify-between gap-4 rounded-lg bg-muted/30 p-3">
            <div className="space-y-1">
              <div className="text-sm font-medium">{uiText("默认显示远程图片")}</div>
              <p className="text-xs text-muted-foreground">
                {uiText(
                  "打开邮件时直接加载发件人的图片；关闭时默认拦截，点「显示远程图片」才加载。"
                )}
              </p>
            </div>
            <Switch
              checked={showRemoteImages}
              onCheckedChange={(checked) => updatePreferences.mutate({ showRemoteImages: checked })}
              disabled={updatePreferences.isPending}
            />
          </div>
          <div className="flex items-center justify-between gap-4 rounded-lg bg-muted/30 p-3">
            <div className="space-y-1">
              <div className="text-sm font-medium">{uiText("显示发件人图标")}</div>
              <p className="text-xs text-muted-foreground">
                {uiText(
                  "用本地品牌图标替换发件人首字母；不加载任何第三方图片，未知品牌仍显示首字母。"
                )}
              </p>
            </div>
            <Switch
              checked={showSenderAvatars}
              onCheckedChange={(checked) => setShowSenderAvatars(checked)}
            />
          </div>
        </CardContent>
      </Card>

      <Card>
        <CardHeader>
          <CardTitle>{uiText("双因素认证")}</CardTitle>
        </CardHeader>
        <CardContent className="space-y-4">
          <div className="flex items-center justify-between rounded-lg bg-muted/30 px-3 py-2.5">
            <div className="flex items-center gap-2 text-sm text-muted-foreground">
              <KeyRound className="h-4 w-4" />
              {uiText("认证状态")}
            </div>
            <StatusBadge tone={user.twoFactorEnabled ? "success" : "muted"}>
              {user.twoFactorEnabled ? uiText("已启用") : uiText("未启用")}
            </StatusBadge>
          </div>

          {!user.twoFactorEnabled && !twoFactorAvailable && (
            <p className="text-sm text-muted-foreground">
              {uiText("站点未启用双因素认证，暂时无法开启。")}
            </p>
          )}

          {!user.twoFactorEnabled && twoFactorAvailable && !setupTwoFactor.data && (
            <form
              className="flex flex-col gap-2 sm:flex-row"
              onSubmit={(event) => {
                event.preventDefault()
                if (setupTwoFactor.isPending || !setupPassword) return
                setupTwoFactor.mutate(setupPassword)
              }}
            >
              <Input
                type="password"
                value={setupPassword}
                onChange={(event) => setSetupPassword(event.target.value)}
                placeholder={uiText("当前登录密码")}
                aria-label={uiText("当前登录密码")}
                autoComplete="current-password"
                required
              />
              <Button type="submit" disabled={setupTwoFactor.isPending || !setupPassword}>
                {setupTwoFactor.isPending ? uiText("生成中...") : uiText("启用双因素认证")}
              </Button>
            </form>
          )}

          {!user.twoFactorEnabled && setupTwoFactor.data && (
            <form
              ref={twoFactorFormRef}
              className="space-y-4"
              onSubmit={(e) => {
                e.preventDefault()
                if (enableTwoFactor.isPending) return
                enableTwoFactor.mutate(new FormData(e.currentTarget))
              }}
            >
              <div className="grid gap-4 lg:grid-cols-[220px_minmax(0,1fr)]">
                <div className="flex justify-center rounded-lg border bg-white p-4">
                  <QRCodeSVG value={setupTwoFactor.data.otpauthUrl} size={184} level="M" />
                </div>
                <div className="space-y-4">
                  <Field label={uiText("密钥")}>
                    <div className="flex gap-2">
                      <Input value={setupTwoFactor.data.secret} readOnly />
                      <Button
                        type="button"
                        variant="outline"
                        onClick={() => onCopy(setupTwoFactor.data!.secret)}
                      >
                        <Copy className="h-4 w-4" />
                        {uiText("复制")}
                      </Button>
                    </div>
                  </Field>
                  <Field label={uiText("绑定地址")}>
                    <div className="flex gap-2">
                      <Input value={setupTwoFactor.data.otpauthUrl} readOnly />
                      <Button
                        type="button"
                        variant="outline"
                        onClick={() => onCopy(setupTwoFactor.data!.otpauthUrl)}
                      >
                        <Copy className="h-4 w-4" />
                        {uiText("复制")}
                      </Button>
                    </div>
                  </Field>
                </div>
              </div>
              <Field label={uiText("当前登录密码")}>
                <Input
                  name="currentPassword"
                  type="password"
                  autoComplete="current-password"
                  required
                />
              </Field>
              <Field label={uiText("验证码")}>
                <Input
                  name="code"
                  inputMode="numeric"
                  autoComplete="one-time-code"
                  minLength={6}
                  maxLength={6}
                  required
                />
              </Field>
              <div className="flex justify-end gap-2">
                <Button type="button" variant="outline" onClick={() => setupTwoFactor.reset()}>
                  {uiText("取消")}
                </Button>
                <Button disabled={enableTwoFactor.isPending}>
                  {enableTwoFactor.isPending ? uiText("启用中...") : uiText("确认启用")}
                </Button>
              </div>
            </form>
          )}

          {user.twoFactorEnabled && (
            <form
              ref={twoFactorFormRef}
              className="space-y-4"
              onSubmit={(e) => {
                e.preventDefault()
                if (disableTwoFactor.isPending) return
                disableTwoFactor.mutate(new FormData(e.currentTarget))
              }}
            >
              <Field label={uiText("当前验证码")}>
                <Input
                  name="code"
                  inputMode="numeric"
                  autoComplete="one-time-code"
                  minLength={6}
                  maxLength={6}
                  required
                />
              </Field>
              <Field label={uiText("当前密码")}>
                <PasswordInput name="currentPassword" autoComplete="current-password" required />
              </Field>
              <div className="flex justify-end">
                <Button variant="destructive" disabled={disableTwoFactor.isPending}>
                  {disableTwoFactor.isPending ? uiText("关闭中...") : uiText("关闭双因素认证")}
                </Button>
              </div>
            </form>
          )}
        </CardContent>
      </Card>

      <Card>
        <CardHeader>
          <CardTitle>{uiText("修改密码")}</CardTitle>
        </CardHeader>
        <CardContent>
          <form
            ref={passwordFormRef}
            className="space-y-4"
            onSubmit={(e) => {
              e.preventDefault()
              if (password.isPending) return
              password.mutate(new FormData(e.currentTarget))
            }}
          >
            <Field label={uiText("当前密码")}>
              <PasswordInput name="currentPassword" autoComplete="current-password" required />
            </Field>
            <div className="grid gap-4 md:grid-cols-2">
              <Field label={uiText("新密码")}>
                <PasswordInput
                  name="newPassword"
                  autoComplete="new-password"
                  minLength={10}
                  maxLength={72}
                  required
                />
              </Field>
              <Field label={uiText("确认新密码")}>
                <PasswordInput
                  name="confirmPassword"
                  autoComplete="new-password"
                  minLength={10}
                  maxLength={72}
                  required
                />
              </Field>
            </div>
            <div className="flex justify-end">
              <Button disabled={password.isPending}>
                {password.isPending ? uiText("更新中...") : uiText("更新密码")}
              </Button>
            </div>
          </form>
        </CardContent>
      </Card>

      <LinuxDoAuthSection twoFactorEnabled={user.twoFactorEnabled} />

      <AdminConsoleCard />
    </div>
  )
}

function LinuxDoAuthSection({ twoFactorEnabled }: { twoFactorEnabled: boolean }) {
  useUiLanguage()

  const qc = useQueryClient()
  const { toast } = useToast()
  const formRef = React.useRef<HTMLFormElement>(null)
  const identity = useQuery({ queryKey: ["linuxdo-identity"], queryFn: api.linuxDoIdentity })
  const link = useMutation({
    mutationFn: (form: FormData) =>
      api.startLinuxDoLink({
        currentPassword: String(form.get("currentPassword") || ""),
        twoFactorCode: String(form.get("twoFactorCode") || ""),
      }),
    onSuccess: (data) => {
      const target = safeExternalRedirectUrl(data.url, LINUXDO_OAUTH_HOSTS)
      if (!target) {
        toast({
          title: uiText("无法开始绑定"),
          description: uiText("授权地址无效，请联系管理员"),
          variant: "destructive",
        })
        return
      }
      window.location.assign(target)
    },
    onError: (error) =>
      toast({
        title: uiText("无法开始绑定"),
        description: errorMessage(error),
        variant: "destructive",
      }),
  })
  const unlink = useMutation({
    mutationFn: (form: FormData) =>
      api.unlinkLinuxDo({
        currentPassword: String(form.get("currentPassword") || ""),
        twoFactorCode: String(form.get("twoFactorCode") || ""),
      }),
    onSuccess: () => {
      formRef.current?.reset()
      qc.invalidateQueries({ queryKey: ["linuxdo-identity"] })
      toast({ title: uiText("Linux.do 账号已解除绑定") })
    },
    onError: (error) =>
      toast({
        title: uiText("解除绑定失败"),
        description: errorMessage(error),
        variant: "destructive",
      }),
  })
  const linked = !!identity.data?.linked
  return (
    <Card>
      <CardHeader>
        <CardTitle>Linux.do SSO</CardTitle>
      </CardHeader>
      <CardContent className="space-y-5">
        <div className="flex flex-col gap-3 rounded-lg bg-muted/30 p-3 sm:flex-row sm:items-center sm:justify-between">
          <div className="min-w-0">
            <div className="flex items-center gap-2 text-sm font-medium">
              <Link2 className="h-4 w-4" />
              {uiText("Linux.do 账号")}
            </div>
            {linked && (
              <div className="mt-1 truncate text-xs text-muted-foreground">
                @{identity.data?.username}
              </div>
            )}
          </div>
          <StatusBadge tone={linked ? "success" : "muted"}>
            {identity.isLoading ? uiText("加载中") : linked ? uiText("已绑定") : uiText("未绑定")}
          </StatusBadge>
        </div>
        <form
          ref={formRef}
          className="space-y-4"
          onSubmit={(event) => {
            event.preventDefault()
            if (link.isPending || unlink.isPending) return
            const form = new FormData(event.currentTarget)
            if (linked) unlink.mutate(form)
            else link.mutate(form)
          }}
        >
          <div className={cn("grid gap-4", twoFactorEnabled && "md:grid-cols-2")}>
            <Field label={uiText("当前密码")}>
              <PasswordInput name="currentPassword" autoComplete="current-password" required />
            </Field>
            {twoFactorEnabled && (
              <Field label={uiText("双因素验证码")}>
                <Input
                  name="twoFactorCode"
                  inputMode="numeric"
                  autoComplete="one-time-code"
                  minLength={6}
                  maxLength={6}
                  required
                />
              </Field>
            )}
          </div>
          <div className="flex justify-end">
            <Button
              type="submit"
              variant={linked ? "destructive" : "default"}
              disabled={identity.isLoading || link.isPending || unlink.isPending}
            >
              <Link2 className="h-4 w-4" />
              {link.isPending
                ? uiText("正在跳转...")
                : unlink.isPending
                  ? uiText("解除中...")
                  : linked
                    ? uiText("解除绑定")
                    : uiText("绑定 Linux.do")}
            </Button>
          </div>
        </form>
      </CardContent>
    </Card>
  )
}

function LimitBadge({ label, value, unit }: { label: string; value?: number; unit: string }) {
  useUiLanguage()

  return (
    <div className="min-w-0 lg:border-l lg:border-border/60 lg:pl-4 lg:first:border-l-0 lg:first:pl-0">
      <div className="text-xs text-muted-foreground">{uiText(label)}</div>
      <div className="mt-1 flex items-baseline gap-1">
        <span className="text-base font-semibold tabular-nums tracking-tight">
          {value !== undefined && value > 0 ? value : uiText("不限")}
        </span>
        {value !== undefined && value > 0 && (
          <span className="text-xs text-muted-foreground/80">{uiText(unit)}</span>
        )}
      </div>
    </div>
  )
}

function MailboxManagement({
  mailboxes,
  applyOptions,
  applyPending,
  mailboxQuota,
  selectedMailboxId,
  externalImapEnabled,
  externalGmailOAuthConfigured,
  externalOutlookOAuthConfigured,
  externalAccounts,
  externalPending,
  externalSyncingId,
  onSelect,
  onCopy,
  onOpen,
  onApply,
  onCreateExternal,
  onStartExternalOAuth,
  onReauthorizeExternal,
  onUpdateExternal,
  onDeleteExternal,
  onTestExternal,
  onSyncExternal,
}: {
  mailboxes: Mailbox[]
  applyOptions?: MailboxApplyOptions
  applyPending: boolean
  mailboxQuota?: { used: number; limit: number }
  selectedMailboxId: string
  externalImapEnabled: boolean
  externalGmailOAuthConfigured: boolean
  externalOutlookOAuthConfigured: boolean
  externalAccounts: ExternalImapAccount[]
  externalPending: boolean
  externalSyncingId: string
  onSelect: (id: string) => void
  onCopy: (text: string) => void
  onOpen: (id: string) => void
  onApply: (payload: { domainId: string; localPart: string; displayName: string }) => Promise<void>
  onCreateExternal: (payload: ExternalImapAccountPayload) => Promise<boolean>
  onStartExternalOAuth: (
    provider: ExternalImapOAuthProvider,
    payload: { mailboxId: string; email: string; storageMode: ExternalImapStorageMode }
  ) => void
  onReauthorizeExternal: (account: ExternalImapAccount) => void
  onUpdateExternal: (id: string, payload: ExternalImapAccountPayload) => Promise<boolean>
  onDeleteExternal: (id: string) => void
  onTestExternal: (id: string) => void
  onSyncExternal: (id: string) => void
}) {
  useUiLanguage()

  const [deleteExternalTarget, setDeleteExternalTarget] =
    React.useState<ExternalImapAccount | null>(null)
  const [folderVisibilityTarget, setFolderVisibilityTarget] =
    React.useState<ExternalImapAccount | null>(null)

  const canApply = !!applyOptions?.enabled && (applyOptions.domains || []).length > 0
  const selectedMailbox = mailboxes.find((item) => item.id === selectedMailboxId)
  // 当前发件身份排最前：列表顺序跟着「设为当前」走，长列表里不用翻找。
  const orderedMailboxes = React.useMemo(() => {
    if (!selectedMailboxId) return mailboxes
    return [...mailboxes].sort(
      (a, b) => Number(b.id === selectedMailboxId) - Number(a.id === selectedMailboxId)
    )
  }, [mailboxes, selectedMailboxId])
  return (
    <div className="space-y-6">
      <section className="space-y-4">
        <div className="flex flex-wrap items-end justify-between gap-3">
          <div className="min-w-0">
            <h2 className="text-base font-semibold tracking-tight">{uiText("邮箱账号")}</h2>
            <p className="text-sm text-muted-foreground">
              {uiText("管理可用于收发信的邮箱地址与当前发件身份。")}
            </p>
          </div>
          <div className="flex flex-wrap items-center gap-2">
            {mailboxQuota && (
              <Badge variant="secondary" className="font-normal">
                {uiText("邮箱额度{0}{1}", [
                  " ",
                  mailboxQuota.limit > 0
                    ? `${mailboxQuota.used} / ${mailboxQuota.limit}`
                    : uiText("{0} / 不限", [mailboxQuota.used]),
                ])}
              </Badge>
            )}
            {canApply && (
              <ApplyMailboxDialog options={applyOptions} pending={applyPending} onApply={onApply} />
            )}
          </div>
        </div>
        <div className="grid gap-2">
          {orderedMailboxes.map((m) => {
            const current = selectedMailboxId === m.id
            return (
              <Card
                key={m.id}
                data-mailbox-id={m.id}
                className={cn("overflow-hidden", current && "border-brand/60")}
              >
                <CardContent className="flex flex-col gap-3 p-4 sm:flex-row sm:items-center sm:justify-between">
                  <div className="flex min-w-0 items-center gap-3">
                    <div className="min-w-0">
                      <div className="truncate text-sm font-medium">{m.address}</div>
                      {m.displayName && (
                        <div className="mt-1 truncate text-xs text-muted-foreground">
                          {m.displayName}
                        </div>
                      )}
                    </div>
                    {current && <Badge className="shrink-0">{uiText("当前")}</Badge>}
                  </div>
                  <div className="flex shrink-0 flex-wrap items-center gap-2 sm:justify-end">
                    {!current && (
                      <Button variant="outline" size="sm" onClick={() => onSelect(m.id)}>
                        {uiText("设为当前")}
                      </Button>
                    )}
                    <Button variant="outline" size="sm" onClick={() => onCopy(m.address)}>
                      <Copy className="h-4 w-4" />
                      {uiText("复制")}
                    </Button>
                    <Button size="sm" onClick={() => onOpen(m.id)}>
                      {uiText("进入邮箱")}
                    </Button>
                  </div>
                </CardContent>
              </Card>
            )
          })}
          {mailboxes.length === 0 && (
            <EmptyState text={canApply ? "暂无邮箱账号，点击申请邮箱创建" : "暂无邮箱账号"} />
          )}
        </div>
      </section>
      {externalImapEnabled && (
        <Card className="overflow-hidden">
          <CardHeader className="gap-3 border-b border-border/70 pb-4">
            <div className="flex flex-col gap-4 sm:flex-row sm:items-start sm:justify-between">
              <div className="min-w-0">
                <CardTitle>{uiText("外部 IMAP 接入")}</CardTitle>
                <p className="text-sm text-muted-foreground">
                  {uiText("接入其他邮箱，可选择同步到本地，或每次打开时直接从远端读取。")}
                </p>
              </div>
              <div className="shrink-0">
                <ExternalImapDialog
                  mailboxId={selectedMailboxId}
                  disabled={!selectedMailbox}
                  pending={externalPending}
                  onSubmit={onCreateExternal}
                />
              </div>
            </div>
            <div className="flex flex-col gap-2 text-xs text-muted-foreground sm:flex-row sm:items-center">
              <span className="shrink-0">{uiText("或使用 OAuth")}</span>
              <div className="flex flex-wrap items-center gap-2">
                <ExternalImapOAuthDialog
                  provider="gmail"
                  selectedMailbox={selectedMailbox}
                  configured={externalGmailOAuthConfigured}
                  disabled={!selectedMailbox}
                  pending={externalPending}
                  onStart={onStartExternalOAuth}
                  compact
                />
                <ExternalImapOAuthDialog
                  provider="outlook"
                  selectedMailbox={selectedMailbox}
                  configured={externalOutlookOAuthConfigured}
                  disabled={!selectedMailbox}
                  pending={externalPending}
                  onStart={onStartExternalOAuth}
                  compact
                />
              </div>
            </div>
          </CardHeader>
          <CardContent className="p-0">
            {externalAccounts.length === 0 && (
              <div className="p-6">
                <EmptyState text={uiText("暂无外部 IMAP 账号")} />
              </div>
            )}
            {externalAccounts.length > 0 && (
              <>
                <div className="border-b border-border/70 px-4 py-2 text-xs font-medium text-muted-foreground sm:px-5">
                  {uiText("已接入账号")} · {externalAccounts.length}
                </div>
                <div className="divide-y divide-border/70">
                  {externalAccounts.map((account) => {
                    const local = account.storageMode === "local"
                    return (
                      <div
                        key={account.id}
                        data-external-account-id={account.id}
                        className="p-4 sm:p-5"
                      >
                        <div className="flex flex-col gap-4 lg:flex-row lg:items-start lg:justify-between">
                          <div className="min-w-0 space-y-1">
                            <div className="flex flex-wrap items-center gap-2">
                              <div className="min-w-0 truncate text-sm font-medium">
                                {account.name}
                              </div>
                              <StatusBadge tone={account.enabled ? "success" : "muted"}>
                                {account.enabled ? uiText("已启用") : uiText("已停用")}
                              </StatusBadge>
                              <Badge variant="secondary">
                                {local ? uiText("本地存储") : uiText("远端直连")}
                              </Badge>
                            </div>
                            <div className="truncate text-sm text-muted-foreground">
                              {account.username}
                            </div>
                            <div className="truncate text-xs text-muted-foreground">
                              {account.host}:{uiText("{0}", [account.port])} ·{" "}
                              {account.tlsMode.toUpperCase()}
                              {account.authMode === "oauth2"
                                ? ` · ${externalOAuthProviderLabel(account.oauthProvider)}`
                                : ""}
                            </div>
                            {mailboxes.length > 1 && (
                              <div className="truncate text-xs text-muted-foreground">
                                {uiText("归属邮箱：{0}", [
                                  mailboxes.find((item) => item.id === account.mailboxId)
                                    ?.address || account.mailboxId,
                                ])}
                              </div>
                            )}
                            <div className="break-words text-xs text-muted-foreground">
                              {uiText("状态：{0}{1}{2}", [
                                uiText(externalStatusLabel(account.lastStatus)),
                                account.lastSyncAt
                                  ? uiText(" · 最近同步 {0}", [formatDateTime(account.lastSyncAt)])
                                  : "",
                                account.lastError
                                  ? ` · ${uiText(errorMessage(account.lastError))}`
                                  : "",
                              ])}
                            </div>
                          </div>
                          <div
                            data-external-account-actions
                            className="flex shrink-0 flex-wrap items-center gap-2"
                          >
                            <Button
                              type="button"
                              variant="outline"
                              size="sm"
                              disabled={externalPending}
                              onClick={() => onTestExternal(account.id)}
                            >
                              <Link2 className="h-4 w-4" />
                              {uiText("测试")}
                            </Button>
                            {local && (
                              <Button
                                type="button"
                                variant="outline"
                                size="sm"
                                disabled={externalPending}
                                onClick={() => onSyncExternal(account.id)}
                              >
                                <RefreshCcw
                                  className={cn(
                                    "h-4 w-4",
                                    externalSyncingId === account.id && "animate-spin"
                                  )}
                                />
                                {externalSyncingId === account.id
                                  ? uiText("同步中...")
                                  : uiText("同步")}
                              </Button>
                            )}
                            <ExternalImapDialog
                              account={account}
                              // 编辑必须提交账号自己的归属邮箱：列表不按当前选中邮箱
                              // 过滤，把 selectedMailboxId 写回去会把账号改绑到另一个
                              // 邮箱并删掉已同步的邮件。
                              mailboxId={account.mailboxId || selectedMailboxId}
                              pending={externalPending}
                              onSubmit={(payload) => onUpdateExternal(account.id, payload)}
                            />
                            <DropdownMenu>
                              <DropdownMenuTrigger asChild>
                                <Button
                                  type="button"
                                  variant="ghost"
                                  size="icon"
                                  aria-label={uiText("更多操作")}
                                  disabled={externalPending}
                                >
                                  <MoreHorizontal className="h-4 w-4" />
                                </Button>
                              </DropdownMenuTrigger>
                              <DropdownMenuContent align="end">
                                <DropdownMenuItem
                                  onSelect={() => setFolderVisibilityTarget(account)}
                                >
                                  <Eye className="h-4 w-4" />
                                  {uiText("文件夹显示")}
                                </DropdownMenuItem>
                                {account.authMode === "oauth2" && (
                                  <DropdownMenuItem onSelect={() => onReauthorizeExternal(account)}>
                                    <KeyRound className="h-4 w-4" />
                                    {uiText("重新授权")}
                                  </DropdownMenuItem>
                                )}
                                <DropdownMenuSeparator />
                                <DropdownMenuItem
                                  onSelect={() =>
                                    onUpdateExternal(account.id, {
                                      ...externalPayloadFromAccount(account),
                                      enabled: !account.enabled,
                                    })
                                  }
                                >
                                  {account.enabled ? uiText("停用") : uiText("启用")}
                                </DropdownMenuItem>
                                <DropdownMenuSeparator />
                                <DropdownMenuItem
                                  className="text-destructive focus:text-destructive"
                                  onSelect={() => setDeleteExternalTarget(account)}
                                >
                                  <Trash2 className="h-4 w-4" />
                                  {uiText("删除")}
                                </DropdownMenuItem>
                              </DropdownMenuContent>
                            </DropdownMenu>
                          </div>
                        </div>
                      </div>
                    )
                  })}
                </div>
              </>
            )}
          </CardContent>
        </Card>
      )}
      <ConfirmDialog
        open={!!deleteExternalTarget}
        title="删除外部邮箱？"
        description="会同时删除已经同步到本地的全部邮件和镜像文件夹，无法恢复。"
        confirmText="删除"
        destructive
        pending={externalPending}
        onOpenChange={(next) => {
          if (!next) setDeleteExternalTarget(null)
        }}
        onConfirm={() => {
          if (!deleteExternalTarget) return
          onDeleteExternal(deleteExternalTarget.id)
          setDeleteExternalTarget(null)
        }}
      />
      <ExternalFolderVisibilityDialog
        account={folderVisibilityTarget}
        onClose={() => setFolderVisibilityTarget(null)}
      />
    </div>
  )
}

function ApplyMailboxDialog({
  options,
  pending,
  onApply,
}: {
  options: MailboxApplyOptions
  pending: boolean
  onApply: (payload: { domainId: string; localPart: string; displayName: string }) => Promise<void>
}) {
  useUiLanguage()

  const [open, setOpen] = React.useState(false)
  const [domainId, setDomainId] = React.useState(options.domains[0]?.id || "")
  React.useEffect(() => {
    if (!open) return
    setDomainId((current) =>
      options.domains.some((domain) => domain.id === current)
        ? current
        : options.domains[0]?.id || ""
    )
  }, [open, options.domains])

  async function submit(event: React.FormEvent<HTMLFormElement>) {
    event.preventDefault()
    if (pending) return
    const formElement = event.currentTarget
    const form = new FormData(formElement)
    try {
      await onApply({
        domainId,
        localPart: String(form.get("localPart") || ""),
        displayName: String(form.get("displayName") || ""),
      })
      formElement.reset()
      setOpen(false)
    } catch {
      // The mutation reports the failure to the user.
    }
  }

  return (
    <Dialog open={open} onOpenChange={setOpen}>
      <Button type="button" onClick={() => setOpen(true)}>
        <Plus className="h-4 w-4" />
        {uiText("申请邮箱")}
      </Button>
      <DialogContent className="max-h-[92dvh] overflow-y-auto sm:max-w-lg">
        <DialogHeader>
          <DialogTitle>{uiText("申请邮箱")}</DialogTitle>
        </DialogHeader>
        <form className="space-y-4" onSubmit={submit}>
          <Field label={uiText("邮箱前缀")}>
            <Input name="localPart" autoFocus required placeholder="your-name" />
          </Field>
          <Field label={uiText("域名后缀")}>
            <Select value={domainId} onValueChange={setDomainId}>
              <SelectTrigger>
                <SelectValue placeholder={uiText("选择域名")} />
              </SelectTrigger>
              <SelectContent>
                {options.domains.map((domain) => (
                  <SelectItem key={domain.id} value={domain.id}>
                    @{domain.name}
                  </SelectItem>
                ))}
              </SelectContent>
            </Select>
          </Field>
          <Field label={uiText("显示名称")}>
            <Input name="displayName" placeholder={uiText("可选")} />
          </Field>
          <DialogFooter className="gap-2 [&>button]:w-full sm:[&>button]:w-auto">
            <Button type="button" variant="outline" onClick={() => setOpen(false)}>
              {uiText("取消")}
            </Button>
            <Button disabled={pending || !domainId}>
              {pending ? uiText("申请中...") : uiText("申请")}
            </Button>
          </DialogFooter>
        </form>
      </DialogContent>
    </Dialog>
  )
}

function ExternalImapOAuthDialog({
  provider,
  selectedMailbox,
  configured,
  disabled,
  pending,
  compact,
  onStart,
}: {
  provider: ExternalImapOAuthProvider
  selectedMailbox?: Mailbox
  configured: boolean
  disabled?: boolean
  pending: boolean
  compact?: boolean
  onStart: (
    provider: ExternalImapOAuthProvider,
    payload: { mailboxId: string; email: string; storageMode: ExternalImapStorageMode }
  ) => void
}) {
  useUiLanguage()

  const [open, setOpen] = React.useState(false)
  const [storageMode, setStorageMode] = React.useState<ExternalImapStorageMode>("local")
  const label = provider === "gmail" ? "Gmail OAuth" : "Microsoft 365 / Outlook OAuth"

  function submit(event: React.FormEvent<HTMLFormElement>) {
    event.preventDefault()
    if (pending || !selectedMailbox) return
    const form = new FormData(event.currentTarget)
    onStart(provider, {
      mailboxId: selectedMailbox.id,
      email: String(form.get("email") || ""),
      storageMode,
    })
  }

  return (
    <Dialog open={open} onOpenChange={setOpen}>
      <Button
        type="button"
        variant={compact ? "ghost" : "outline"}
        size={compact ? "sm" : "default"}
        disabled={disabled || pending || !configured}
        title={
          configured
            ? undefined
            : uiText("管理员尚未在本站配置该服务商的 OAuth 客户端，暂时无法使用")
        }
        onClick={() => setOpen(true)}
      >
        {configured ? uiText(label) : `${uiText(label)} ${uiText("（未配置）")}`}
      </Button>
      <DialogContent className="max-h-[92dvh] overflow-y-auto sm:max-w-lg">
        <DialogHeader>
          <DialogTitle>{uiText(label)}</DialogTitle>
        </DialogHeader>
        <form className="space-y-4" onSubmit={submit}>
          <div className="rounded-lg border bg-muted/30 p-3 text-sm text-muted-foreground">
            {uiText(
              "OAuth 只适用于{0}{1}{2}托管邮箱。自建域名邮箱请使用“添加外部邮箱”的普通 IMAP 方式。",
              [
                " ",
                provider === "gmail" ? "Google Gmail" : "Microsoft 365 / Outlook / Exchange Online",
                " ",
              ]
            )}
          </div>
          <Field label={uiText("外部邮箱地址（可选）")}>
            <Input
              name="email"
              type="email"
              placeholder={selectedMailbox?.address || "name@example.com"}
            />
          </Field>
          <div className="text-xs text-muted-foreground">
            {uiText(
              "留空时用 OAuth 返回的授权身份。Outlook 建议填邮箱主地址（如 al-xjh@outlook.com）——微软返回的常常只是登录别名，别名连不上 IMAP；填了会优先用它登录。"
            )}
          </div>
          <Field label={uiText("存储模式")}>
            <Select
              value={storageMode}
              onValueChange={(value) => setStorageMode(value as ExternalImapStorageMode)}
            >
              <SelectTrigger>
                <SelectValue />
              </SelectTrigger>
              <SelectContent>
                <SelectItem value="local">{uiText("同步到本地")}</SelectItem>
                <SelectItem value="remote">{uiText("远端直连")}</SelectItem>
              </SelectContent>
            </Select>
          </Field>
          <DialogFooter className="gap-2 [&>button]:w-full sm:[&>button]:w-auto">
            <Button type="button" variant="outline" onClick={() => setOpen(false)}>
              {uiText("取消")}
            </Button>
            <Button disabled={pending || !selectedMailbox}>
              {pending ? uiText("跳转中...") : uiText("前往授权")}
            </Button>
          </DialogFooter>
        </form>
      </DialogContent>
    </Dialog>
  )
}

function ExternalImapDialog({
  account,
  mailboxId,
  disabled,
  pending,
  onSubmit,
}: {
  account?: ExternalImapAccount
  mailboxId: string
  disabled?: boolean
  pending: boolean
  onSubmit: (payload: ExternalImapAccountPayload) => Promise<boolean>
}) {
  useUiLanguage()
  const { toast } = useToast()

  const [open, setOpen] = React.useState(false)
  const [tlsMode, setTlsMode] = React.useState<ExternalImapTlsMode>(account?.tlsMode || "tls")
  const [port, setPort] = React.useState(
    String(account?.port || defaultExternalPort(account?.tlsMode || "tls"))
  )
  const [storageMode, setStorageMode] = React.useState<ExternalImapStorageMode>(
    account?.storageMode || "local"
  )
  // OAuth 账号的服务器与用户名由授权流程决定，直接改会让旧 token 配新用户名
  // 而永久登不上；这些字段只读，凭据更新走卡片上的「重新授权」。
  const oauthAccount = account?.authMode === "oauth2"
  const [syncReadState, setSyncReadState] = React.useState(account?.syncReadState ?? true)
  const [enabled, setEnabled] = React.useState(account?.enabled ?? true)
  // 改连接参数需二次确认时暂存待提交的 payload（替代原生 window.confirm）。
  const [pendingPayload, setPendingPayload] = React.useState<ExternalImapAccountPayload | null>(
    null
  )
  React.useEffect(() => {
    if (!open) return
    const nextTlsMode = account?.tlsMode || "tls"
    setTlsMode(nextTlsMode)
    setPort(String(account?.port || defaultExternalPort(nextTlsMode)))
    setStorageMode(account?.storageMode || "local")
    setSyncReadState(account?.syncReadState ?? true)
    setEnabled(account?.enabled ?? true)
  }, [account, open])

  function submit(event: React.FormEvent<HTMLFormElement>) {
    event.preventDefault()
    if (pending) return
    const form = new FormData(event.currentTarget)
    // OAuth 账号的服务器/用户名/端口输入框是 disabled 的（凭据只能走「重新授权」）。
    // FormData 不收集 disabled 控件，直接读表单会拿到空串 → 后端 normalize 先报
    // `host is required`，改名 / 切存储模式 / 改「同步已读状态」全部 400。
    // 这里对这三个字段回退到账号已存值；非 OAuth 账号行为不变。
    const hostValue = form.get("host")
    const usernameValue = form.get("username")
    const portNumber = Number(port.trim())
    if (!Number.isInteger(portNumber) || portNumber < 1 || portNumber > 65535) {
      toast({ title: uiText("端口必须是 1-65535 之间的整数"), variant: "destructive" })
      return
    }
    const payload: ExternalImapAccountPayload = {
      mailboxId,
      name: String(form.get("name") || ""),
      host: String(hostValue ?? account?.host ?? ""),
      port: portNumber,
      tlsMode,
      username: String(usernameValue ?? account?.username ?? ""),
      password: String(form.get("password") || ""),
      storageMode,
      syncReadState,
      enabled,
    }
    // 改连接参数会让服务端清空已同步邮件：提交前明确确认。
    if (
      account &&
      (payload.host !== account.host ||
        payload.port !== account.port ||
        payload.tlsMode !== account.tlsMode ||
        payload.username !== account.username ||
        payload.storageMode !== account.storageMode ||
        payload.mailboxId !== account.mailboxId)
    ) {
      setPendingPayload(payload)
      return
    }
    submitPayload(payload)
  }

  function submitPayload(payload: ExternalImapAccountPayload) {
    if (pending) return
    void (async () => {
      const ok = await onSubmit(payload)
      if (ok) setOpen(false)
    })()
  }

  return (
    <Dialog
      open={open}
      onOpenChange={(next) => {
        if (!next && pending) return
        setOpen(next)
      }}
    >
      <ConfirmDialog
        open={pendingPayload !== null}
        title="修改服务器/账号/绑定邮箱会删除已同步的邮件并重新同步，确定继续？"
        destructive
        pending={pending}
        onOpenChange={(nextOpen) => {
          if (!nextOpen) setPendingPayload(null)
        }}
        onConfirm={() => {
          if (pending) return
          const payload = pendingPayload
          setPendingPayload(null)
          if (payload) submitPayload(payload)
        }}
      />
      <Button
        type="button"
        variant={account ? "outline" : "default"}
        size={account ? "sm" : "default"}
        disabled={disabled || pending}
        onClick={() => setOpen(true)}
      >
        {account ? (
          uiText("编辑")
        ) : (
          <>
            <Plus className="h-4 w-4" />
            {uiText("添加外部邮箱")}
          </>
        )}
      </Button>
      <DialogContent className="max-h-[92dvh] overflow-y-auto sm:max-w-xl">
        <DialogHeader>
          <DialogTitle>{account ? uiText("编辑外部 IMAP") : uiText("添加外部 IMAP")}</DialogTitle>
        </DialogHeader>
        <form className="space-y-4" onSubmit={submit}>
          <div className="grid gap-4 sm:grid-cols-2">
            <Field label={uiText("显示名称")}>
              <Input
                name="name"
                defaultValue={account?.name || ""}
                placeholder={uiText("Gmail / 工作邮箱")}
              />
            </Field>
            <Field label={uiText("用户名")}>
              <Input
                name="username"
                defaultValue={account?.username || ""}
                required
                disabled={oauthAccount}
                placeholder="name@example.com"
              />
            </Field>
            <Field label={uiText("服务器")}>
              <Input
                name="host"
                defaultValue={account?.host || ""}
                required
                disabled={oauthAccount}
                placeholder="imap.example.com"
              />
            </Field>
            <Field label={uiText("端口")}>
              <Input
                name="port"
                type="number"
                min={1}
                max={65535}
                required
                disabled={oauthAccount}
                value={port}
                onChange={(event) => setPort(event.target.value)}
              />
            </Field>
            <Field label={uiText("加密方式")}>
              <Select
                value={tlsMode}
                disabled={oauthAccount}
                onValueChange={(value) => {
                  const next = value as ExternalImapTlsMode
                  setPort((current) =>
                    Number(current) === defaultExternalPort(tlsMode)
                      ? String(defaultExternalPort(next))
                      : current
                  )
                  setTlsMode(next)
                }}
              >
                <SelectTrigger>
                  <SelectValue />
                </SelectTrigger>
                <SelectContent>
                  <SelectItem value="tls">SSL/TLS</SelectItem>
                  <SelectItem value="starttls">STARTTLS</SelectItem>
                  <SelectItem value="plain">{uiText("不加密")}</SelectItem>
                </SelectContent>
              </Select>
            </Field>
            <Field label={uiText("存储模式")}>
              <Select
                value={storageMode}
                onValueChange={(value) => setStorageMode(value as ExternalImapStorageMode)}
              >
                <SelectTrigger>
                  <SelectValue />
                </SelectTrigger>
                <SelectContent>
                  <SelectItem value="local">{uiText("同步到本地")}</SelectItem>
                  <SelectItem value="remote">{uiText("远端直连")}</SelectItem>
                </SelectContent>
              </Select>
            </Field>
          </div>
          {!oauthAccount && (
            <Field label={account ? uiText("密码（留空则不修改）") : uiText("密码")}>
              <PasswordInput
                name="password"
                required={!account}
                placeholder={account ? uiText("不修改请留空") : uiText("外部邮箱密码或授权码")}
              />
            </Field>
          )}
          <div className="grid gap-3 sm:grid-cols-2">
            <label className="flex items-center gap-2 rounded-lg border border-border/70 bg-muted/20 p-3 text-sm transition-colors hover:bg-muted/40">
              <Checkbox
                checked={syncReadState}
                onCheckedChange={(checked) => setSyncReadState(checked === true)}
              />
              {uiText("同步已读状态")}
            </label>
            <label className="flex items-center gap-2 rounded-lg border border-border/70 bg-muted/20 p-3 text-sm transition-colors hover:bg-muted/40">
              <Checkbox
                checked={enabled}
                onCheckedChange={(checked) => setEnabled(checked === true)}
              />
              {uiText("启用此账号")}
            </label>
          </div>
          <DialogFooter className="gap-2 [&>button]:w-full sm:[&>button]:w-auto">
            <Button type="button" variant="outline" onClick={() => setOpen(false)}>
              {uiText("取消")}
            </Button>
            <Button disabled={pending || !mailboxId}>
              {pending ? uiText("保存中...") : uiText("保存")}
            </Button>
          </DialogFooter>
        </form>
      </DialogContent>
    </Dialog>
  )
}

function externalPayloadFromAccount(account: ExternalImapAccount): ExternalImapAccountPayload {
  return {
    mailboxId: account.mailboxId,
    name: account.name,
    host: account.host,
    port: account.port,
    tlsMode: account.tlsMode,
    username: account.username,
    password: "",
    storageMode: account.storageMode,
    syncReadState: account.syncReadState,
    enabled: account.enabled,
  }
}

function defaultExternalPort(tlsMode: ExternalImapTlsMode): number {
  return tlsMode === "tls" ? 993 : 143
}

function externalStatusLabel(status: string) {
  return (
    (
      {
        idle: "未同步",
        ok: "正常",
        partial: "部分成功",
        failed: "同步失败",
        error: "错误",
        reauth: "需要重新授权",
        running: "同步中",
      } as Record<string, string>
    )[status] ||
    status ||
    "未知"
  )
}

function externalOAuthProviderLabel(provider?: ExternalImapOAuthProvider) {
  return provider === "gmail"
    ? "Gmail OAuth"
    : provider === "outlook"
      ? "Microsoft 365 / Outlook OAuth"
      : "OAuth"
}

// 让用户挑哪些远端文件夹要显示：隐藏后侧栏不再出现，本地存储模式也不再同步它
//（Gmail 的 Notes 是苹果备忘录同步进来的，多数人不需要在邮箱里看到）。
function ExternalFolderVisibilityDialog({
  account,
  onClose,
}: {
  account: ExternalImapAccount | null
  onClose: () => void
}) {
  const qc = useQueryClient()
  const { toast } = useToast()
  useUiLanguage()
  const [hidden, setHidden] = React.useState<string[]>([])
  const [order, setOrder] = React.useState<string[]>([])
  const [dragging, setDragging] = React.useState("")
  const [loadedFor, setLoadedFor] = React.useState("")
  const folders = useQuery({
    queryKey: ["external-imap-folder-settings", account?.id || ""],
    queryFn: () => api.externalFolders(account!.id, true),
    enabled: !!account,
    staleTime: 60_000,
  })
  const applyFolderSettings = React.useCallback((items: ExternalImapFolder[]) => {
    setHidden(items.filter((item) => item.hidden).map((item) => item.name))
    setOrder(items.map((item) => item.name))
  }, [])
  React.useEffect(() => {
    if (!account) {
      setLoadedFor("")
      setHidden([])
      setOrder([])
      return
    }
    if (loadedFor === account.id || !folders.data) return
    applyFolderSettings(folders.data.items || [])
    setLoadedFor(account.id)
  }, [account, applyFolderSettings, folders.data, loadedFor])
  const save = useMutation({
    mutationFn: async () => {
      const names = order.length > 0 ? order : (folders.data?.items || []).map((item) => item.name)
      await api.setExternalFolderOrder(account!.id, names)
      await api.setExternalHiddenFolders(account!.id, hidden)
    },
    onSuccess: () => {
      invalidateExternalImapAccounts(qc)
      qc.invalidateQueries({ queryKey: ["mail-external-folders"] })
      qc.invalidateQueries({ queryKey: ["external-imap-run-folders"] })
      qc.invalidateQueries({ queryKey: ["external-imap-folder-settings"] })
      toast({ title: uiText("文件夹显示设置已保存") })
      onClose()
    },
    onError: (err: Error) => {
      // 顺序和隐藏标记分两次请求保存，第二个请求失败时服务端可能只落库了顺序；
      // 重新拉取一次，让弹窗显示服务端实际保存的配置，而不是停留在旧状态。
      void folders.refetch().then((result) => {
        if (!result.data) return
        applyFolderSettings(result.data.items || [])
        setLoadedFor(account?.id || "")
      })
      toast({
        title: uiText("保存失败"),
        description: errorMessage(err, err instanceof ApiError ? err.status : undefined),
        variant: "destructive",
      })
    },
  })
  const allItems = React.useMemo(() => folders.data?.items || [], [folders.data])
  // 顺序以本地 order 为准，没排过的接在后面。
  const items = React.useMemo(() => {
    const byName = new Map(allItems.map((item) => [item.name, item]))
    const ordered = order
      .map((name) => byName.get(name))
      .filter((item): item is ExternalImapFolder => !!item)
    const rest = allItems.filter((item) => !order.includes(item.name))
    return [...ordered, ...rest]
  }, [allItems, order])
  function moveFolder(from: string, to: string) {
    if (!from || from === to) return
    setOrder((prev) => {
      const current = prev.length > 0 ? [...prev] : allItems.map((item) => item.name)
      const fromIndex = current.indexOf(from)
      const toIndex = current.indexOf(to)
      if (fromIndex < 0 || toIndex < 0) return prev
      current.splice(fromIndex, 1)
      current.splice(toIndex, 0, from)
      return current
    })
  }
  // 键盘/触屏可达的排序：与拖拽共用 moveFolder，按当前显示顺序移动一位。
  function moveFolderBy(name: string, delta: number) {
    const target = items[items.findIndex((item) => item.name === name) + delta]
    if (target) moveFolder(name, target.name)
  }
  return (
    <Dialog open={!!account} onOpenChange={(next) => !next && onClose()}>
      <DialogContent className="max-w-lg">
        <DialogHeader>
          <DialogTitle>{uiText("文件夹显示")}</DialogTitle>
        </DialogHeader>
        <div className="text-xs text-muted-foreground">
          {uiText(
            "拖动左侧手柄调整顺序，顺序会同步到侧栏；关掉的开关只是隐藏，不会删邮件，但这些文件夹也不再同步。收件箱不能隐藏。"
          )}
        </div>
        <div className="max-h-[50vh] space-y-2 overflow-y-auto py-1">
          {folders.isLoading && (
            <div className="py-4 text-sm text-muted-foreground">{uiText("加载中...")}</div>
          )}
          {!folders.isLoading && items.length === 0 && (
            <div className="py-4 text-sm text-muted-foreground">{uiText("没有可显示的文件夹")}</div>
          )}
          {items.map((item, index) => {
            const visible = !hidden.includes(item.name)
            const isInbox = (item.role || "").toLowerCase() === "inbox"
            return (
              <div
                key={item.name}
                draggable
                onDragStart={(event) => {
                  setDragging(item.name)
                  event.dataTransfer.effectAllowed = "move"
                }}
                onDragOver={(event) => {
                  event.preventDefault()
                  moveFolder(dragging, item.name)
                }}
                onDragEnd={() => setDragging("")}
                className={`flex items-center justify-between gap-3 rounded-md border border-border/70 bg-muted/20 px-3 py-2 ${
                  dragging === item.name ? "opacity-50" : ""
                }`}
              >
                <GripVertical className="h-4 w-4 shrink-0 cursor-grab text-muted-foreground" />
                <span className="min-w-0 flex-1">
                  <span className="block truncate text-sm">{item.displayName || item.name}</span>
                  {item.displayName && item.displayName !== item.name && (
                    <span className="block truncate text-xs text-muted-foreground">
                      {item.name}
                    </span>
                  )}
                </span>
                <div className="flex shrink-0 items-center">
                  <Button
                    type="button"
                    variant="ghost"
                    size="icon"
                    className="h-7 w-7"
                    disabled={index === 0}
                    aria-label={uiText("上移")}
                    title={uiText("上移")}
                    onClick={() => moveFolderBy(item.name, -1)}
                  >
                    <ArrowUp className="h-4 w-4" />
                  </Button>
                  <Button
                    type="button"
                    variant="ghost"
                    size="icon"
                    className="h-7 w-7"
                    disabled={index === items.length - 1}
                    aria-label={uiText("下移")}
                    title={uiText("下移")}
                    onClick={() => moveFolderBy(item.name, 1)}
                  >
                    <ArrowDown className="h-4 w-4" />
                  </Button>
                </div>
                <Switch
                  checked={visible}
                  disabled={isInbox}
                  title={isInbox ? uiText("收件箱不能隐藏：隐藏后不再同步新邮件") : undefined}
                  onCheckedChange={(next) =>
                    setHidden((prev) =>
                      next ? prev.filter((name) => name !== item.name) : [...prev, item.name]
                    )
                  }
                />
              </div>
            )
          })}
        </div>
        <DialogFooter>
          <Button type="button" variant="outline" onClick={onClose}>
            {uiText("取消")}
          </Button>
          <Button
            type="button"
            // 文件夹列表没加载成功（网络错误/账号停用）时不能保存：此时 order 为空，
            // 保存等于把用户已有的隐藏设置和排序清空。列表为空也不允许保存。
            disabled={
              save.isPending ||
              folders.isLoading ||
              !folders.isSuccess ||
              !account ||
              loadedFor !== account.id ||
              allItems.length === 0
            }
            onClick={() => save.mutate()}
          >
            {save.isPending ? uiText("保存中...") : uiText("保存")}
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  )
}

function formatDateTime(value: string) {
  const date = new Date(value)
  if (Number.isNaN(date.getTime())) return value
  return date.toLocaleString(getInitialLanguage())
}

function dateInputValue(date: Date) {
  const year = date.getFullYear()
  const month = String(date.getMonth() + 1).padStart(2, "0")
  const day = String(date.getDate()).padStart(2, "0")
  return `${year}-${month}-${day}`
}

function dateInputToISOString(value: string) {
  if (!value) return undefined
  const [year, month, day] = value.split("-").map(Number)
  return new Date(year, month - 1, day, 23, 59, 59, 999).toISOString()
}

/** 协议能力标记：与发送状态徽章同一套「柔和色块 + 发丝边 + 圆点」语言，深色不发光。 */
const capabilityBadgeClass =
  "gap-1 border-success-border bg-success-soft text-success-strong dark:text-success"

function ClientSettingsSection({
  mailboxes,
  selectedMailboxId,
  hostname,
  hostnameLoading,
  onSelectMailbox,
  onCopy,
}: {
  mailboxes: Mailbox[]
  selectedMailboxId: string
  hostname?: string
  hostnameLoading: boolean
  onSelectMailbox: (id: string) => void
  onCopy: (text: string) => void
}) {
  useUiLanguage()

  const selected = mailboxes.find((item) => item.id === selectedMailboxId) || mailboxes[0]
  // publicHostname 未配置时不再用 mail.<域名> 猜一个值：猜错的主机名可复制出去，
  // 客户端会直接连不上，比不显示更糟。
  const server = (hostname || "").trim()
  const rows = server
    ? [
        { label: "IMAP 服务器", value: `${server}:993`, security: "SSL" },
        { label: "POP3 服务器", value: `${server}:995`, security: "SSL" },
        { label: "SMTP 服务器", value: `${server}:465`, security: "SSL" },
      ]
    : []
  return (
    <div className="space-y-6">
      <Card>
        <CardHeader>
          <div className="flex items-start justify-between gap-4">
            <div className="min-w-0">
              <CardTitle>{uiText("第三方客户端")}</CardTitle>
              <p className="text-sm text-muted-foreground">
                {uiText("IMAP / POP3 / SMTP 配置用于 Thunderbird、Apple Mail、手机邮件客户端等。")}
              </p>
            </div>
            {!!selected && (
              <Badge
                variant="secondary"
                className="max-w-[200px] shrink-0"
                title={selected.address}
              >
                <span className="truncate">{selected.address}</span>
              </Badge>
            )}
          </div>
        </CardHeader>
        <CardContent className="space-y-5">
          <Field label={uiText("选择邮箱")}>
            <Select value={selected?.id || ""} onValueChange={onSelectMailbox}>
              <SelectTrigger>
                <SelectValue placeholder={uiText("选择邮箱")} />
              </SelectTrigger>
              <SelectContent>
                {mailboxes.map((mailbox) => (
                  <SelectItem key={mailbox.id} value={mailbox.id}>
                    {mailbox.address}
                  </SelectItem>
                ))}
              </SelectContent>
            </Select>
          </Field>

          {selected ? (
            <>
              <div className="rounded-lg border border-border/70 bg-muted/30 p-4">
                <div className="flex flex-wrap items-center justify-between gap-3">
                  <div className="min-w-0">
                    <div className="truncate font-medium">{selected.address}</div>
                    <div className="mt-3 flex flex-wrap gap-2">
                      {["IMAP", "POP3", "SMTP"].map((protocol) => (
                        <Badge key={protocol} variant="outline" className={capabilityBadgeClass}>
                          <span className="h-1.5 w-1.5 rounded-full bg-current" />
                          {protocol}
                        </Badge>
                      ))}
                    </div>
                  </div>
                </div>
              </div>

              <div className="rounded-lg bg-muted p-5">
                {rows.length > 0 ? (
                  <>
                    <div className="mb-4 font-medium">{uiText("客户端配置")}</div>
                    <div className="space-y-3">
                      {rows.map((row) => (
                        <ClientConfigRow
                          key={row.label}
                          label={row.label}
                          value={row.value}
                          security={row.security}
                          onCopy={onCopy}
                        />
                      ))}
                    </div>
                    <Separator className="my-4" />
                    <div className="grid gap-3 text-sm sm:grid-cols-[120px_minmax(0,1fr)]">
                      <div className="text-muted-foreground">{uiText("用户名")}</div>
                      <div className="flex min-w-0 items-center justify-between gap-2">
                        <span className="truncate text-right sm:text-left">{selected.address}</span>
                        <Button
                          type="button"
                          variant="ghost"
                          size="icon"
                          className="size-7"
                          onClick={() => onCopy(selected.address)}
                        >
                          <Copy className="h-4 w-4" />
                        </Button>
                      </div>
                      <div className="text-muted-foreground">{uiText("密码")}</div>
                      <div>{uiText("邮箱登录密码")}</div>
                    </div>
                  </>
                ) : (
                  <div role="status" className="text-sm text-muted-foreground">
                    {hostnameLoading
                      ? uiText("正在加载客户端配置...")
                      : uiText("服务端尚未配置客户端连接域名，暂时无法显示客户端配置。")}
                  </div>
                )}
              </div>
            </>
          ) : (
            <EmptyState text={uiText("暂无邮箱账号，创建邮箱后可查看客户端配置")} />
          )}
        </CardContent>
      </Card>
    </div>
  )
}

function ClientConfigRow({
  label,
  value,
  security,
  onCopy,
}: {
  label: string
  value: string
  security: string
  onCopy: (text: string) => void
}) {
  useUiLanguage()

  return (
    <div className="grid items-center gap-2 text-sm sm:grid-cols-[120px_minmax(0,1fr)]">
      <div className="text-muted-foreground">{uiText(label)}</div>
      <div className="flex min-w-0 items-center justify-between gap-2">
        <code className="truncate rounded border border-border/70 bg-muted/60 px-2 py-1 text-xs">
          {value}
        </code>
        <div className="flex shrink-0 items-center gap-1">
          <span className="text-xs font-medium text-success-strong dark:text-success">
            {security}
          </span>
          <Button
            type="button"
            variant="ghost"
            size="icon"
            className="size-7"
            onClick={() => onCopy(value)}
          >
            <Copy className="h-4 w-4" />
          </Button>
        </div>
      </div>
    </div>
  )
}

const apiTokenScopeOptions = [
  ["*", "全部权限（谨慎）"],
  ["messages:send", "发送邮件"],
  ["messages:read", "读取邮件与投递状态"],
  ["messages:manage", "重试或取消发送"],
  ["domains:read", "查看域名"],
  ["domains:write", "管理域名"],
  ["mailboxes:read", "查看邮箱"],
  ["mailboxes:write", "管理邮箱"],
  ["users:reset-password", "重置用户密码"],
  ["dns:read", "查看 DNS"],
  ["dns:check", "执行 DNS 检测"],
  ["aliases:read", "查看别名"],
  ["aliases:write", "管理别名"],
] as const

// 与 docs/API.md 的 scope 权限表一致：管理类 scope 需要至少一个 admin.* 权限，
// 重置密码还需 admin.users.reset_password。scope 只会收缩权限，不向无权用户展示。
const apiTokenAdminScopes = new Set([
  "domains:read",
  "domains:write",
  "mailboxes:read",
  "mailboxes:write",
  "users:reset-password",
  "dns:read",
  "dns:check",
  "aliases:read",
  "aliases:write",
])

function apiTokenScopeAllowed(user: User | undefined | null, scope: string) {
  if (!apiTokenAdminScopes.has(scope)) return true
  if (!hasAdminAccess(user)) return false
  if (scope === "users:reset-password") return hasPermission(user, "admin.users.reset_password")
  return true
}

function toggleApiTokenScope(current: string[], value: string, checked: boolean) {
  if (checked) {
    if (value === "*") return ["*"]
    const withoutWildcard = current.filter((scope) => scope !== "*")
    return withoutWildcard.includes(value) ? withoutWildcard : [...withoutWildcard, value]
  }
  return current.filter((scope) => scope !== value)
}

function apiTokenScopesEqual(a: string[], b: string[]) {
  if (a.length !== b.length) return false
  const sortedA = [...a].sort()
  const sortedB = [...b].sort()
  return sortedA.every((scope, index) => scope === sortedB[index])
}

function ApiTokensSection({
  user,
  items,
  loading,
  pending,
  onCreate,
  onUpdate,
  onDelete,
  onCopy,
}: {
  user: User | undefined | null
  items: APIToken[]
  loading: boolean
  pending: boolean
  onCreate: (payload: {
    name: string
    expiresAt?: string
    scopes: string[]
    currentPassword: string
    twoFactorCode?: string
  }) => Promise<{ token: string; item: APIToken }>
  onUpdate: (
    id: string,
    payload: {
      name?: string
      expiresAt?: string
      disabled?: boolean
      scopes?: string[]
      currentPassword?: string
      twoFactorCode?: string
    }
  ) => Promise<unknown>
  onDelete: (id: string) => void
  onCopy: (text: string) => void
}) {
  useUiLanguage()

  const [createdToken, setCreatedToken] = React.useState("")
  const [pendingConfirm, setPendingConfirm] = React.useState<PendingConfirm | null>(null)
  const [scopes, setScopes] = React.useState<string[]>(["messages:send", "messages:read"])
  const [editingToken, setEditingToken] = React.useState<APIToken | null>(null)
  const [editingScopes, setEditingScopes] = React.useState<string[]>([])
  const [editingPassword, setEditingPassword] = React.useState("")
  const [editingCode, setEditingCode] = React.useState("")
  const [enablingToken, setEnablingToken] = React.useState<APIToken | null>(null)
  const [enablePassword, setEnablePassword] = React.useState("")
  const [enableCode, setEnableCode] = React.useState("")
  const [togglePendingId, setTogglePendingId] = React.useState("")
  async function toggleTokenDisabled(item: APIToken, disabled: boolean, password?: string) {
    if (togglePendingId) return
    setTogglePendingId(item.id)
    try {
      await onUpdate(
        item.id,
        password !== undefined
          ? { disabled, currentPassword: password, twoFactorCode: enableCode }
          : { disabled }
      )
      return true
    } catch {
      return false
    } finally {
      setTogglePendingId("")
    }
  }
  const editingScopesChanged = React.useMemo(
    () =>
      editingToken
        ? !apiTokenScopesEqual(
            editingScopes,
            editingToken.scopes?.length ? editingToken.scopes : ["*"]
          )
        : false,
    [editingToken, editingScopes]
  )
  const defaultExpiresAt = React.useMemo(
    () => dateInputValue(new Date(Date.now() + 90 * 24 * 60 * 60 * 1000)),
    []
  )

  async function submit(event: React.FormEvent<HTMLFormElement>) {
    event.preventDefault()
    if (pending) return
    const target = event.currentTarget
    const form = new FormData(target)
    const expiresAt = dateInputToISOString(String(form.get("expiresAt") || ""))
    const name = String(form.get("name") || "").trim()
    // 提交前做字段级校验：纯空格名称、过去的到期日期都直接标在对应输入框上。
    const nameInput = target.elements.namedItem("name")
    const expiresInput = target.elements.namedItem("expiresAt")
    if (nameInput instanceof HTMLInputElement) {
      nameInput.setCustomValidity(name ? "" : uiText("请输入名称"))
      if (!name) return void nameInput.reportValidity()
    }
    if (expiresInput instanceof HTMLInputElement) {
      const expired = !!expiresAt && new Date(expiresAt).getTime() <= Date.now()
      expiresInput.setCustomValidity(expired ? uiText("到期日期需要晚于今天") : "")
      if (expired) return void expiresInput.reportValidity()
    }
    try {
      const res = await onCreate({
        name,
        expiresAt,
        scopes,
        currentPassword: String(form.get("currentPassword") || ""),
        twoFactorCode: String(form.get("twoFactorCode") || ""),
      })
      setCreatedToken(res.token)
      target.reset()
      setScopes(["messages:send", "messages:read"])
    } catch {
      // Mutation-level error handling already shows the toast.
    }
  }

  return (
    <div className="space-y-6">
      <Card>
        <CardHeader>
          <CardTitle>{uiText("创建 Token")}</CardTitle>
        </CardHeader>
        <CardContent className="space-y-5">
          {createdToken && (
            <div className="rounded-lg border border-warning-border bg-warning-soft p-4 text-warning-strong dark:text-warning">
              <div className="text-sm font-medium text-warning-strong dark:text-warning">
                {uiText("只显示一次，请立即复制保存")}
              </div>
              <div className="mt-2 flex min-w-0 flex-col gap-2 sm:flex-row">
                <code className="min-w-0 flex-1 overflow-x-auto rounded border border-border/70 bg-background/80 px-3 py-2 text-xs">
                  {createdToken}
                </code>
                <Button type="button" variant="outline" onClick={() => onCopy(createdToken)}>
                  <Copy className="h-4 w-4" />
                  {uiText("复制")}
                </Button>
              </div>
            </div>
          )}

          <form className="space-y-4" onSubmit={submit}>
            <div className="grid gap-4 md:grid-cols-[minmax(0,1fr)_160px_180px_180px] md:items-end">
              <Field label={uiText("名称")}>
                <Input name="name" required maxLength={80} placeholder="billing-system" />
              </Field>
              <Field label={uiText("到期日期")}>
                <Input
                  name="expiresAt"
                  type="date"
                  defaultValue={defaultExpiresAt}
                  min={dateInputValue(new Date())}
                  required
                />
              </Field>
              <Field label={uiText("当前密码")}>
                <Input
                  name="currentPassword"
                  type="password"
                  required
                  autoComplete="current-password"
                />
              </Field>
              <Field label={uiText("动态验证码")}>
                <Input
                  name="twoFactorCode"
                  inputMode="numeric"
                  autoComplete="one-time-code"
                  maxLength={8}
                  placeholder={uiText("未开启两步验证可留空")}
                />
              </Field>
            </div>
            <Field label={uiText("授权范围")}>
              <div className="grid gap-2 sm:grid-cols-2 lg:grid-cols-3">
                {apiTokenScopeOptions
                  .filter(([value]) => apiTokenScopeAllowed(user, value))
                  .map(([value, label]) => (
                    <label
                      key={value}
                      className="flex items-center gap-2 rounded-lg border border-border/70 bg-muted/20 px-3 py-2 text-sm"
                    >
                      <Checkbox
                        checked={scopes.includes(value)}
                        onCheckedChange={(checked) =>
                          setScopes((current) =>
                            toggleApiTokenScope(current, value, checked === true)
                          )
                        }
                      />
                      <span>{uiText(label)}</span>
                    </label>
                  ))}
              </div>
            </Field>
            <div className="flex justify-end">
              <Button disabled={pending || scopes.length === 0}>
                {pending ? uiText("创建中...") : uiText("创建 Token")}
              </Button>
            </div>
          </form>
        </CardContent>
      </Card>

      <Card>
        <CardHeader>
          <div className="flex flex-wrap items-center justify-between gap-3">
            <CardTitle>{uiText("已创建的 Token")}</CardTitle>
            <Badge variant="secondary">{uiText("{0} 个", [items.length])}</Badge>
          </div>
        </CardHeader>
        <CardContent className="space-y-3">
          {items.map((item) => {
            const expired = item.expiresAt
              ? new Date(item.expiresAt).getTime() <= Date.now()
              : false
            return (
              <div
                key={item.id}
                className="grid gap-3 rounded-lg bg-muted/40 p-4 lg:grid-cols-[minmax(0,1fr)_auto] lg:items-center"
              >
                <div className="min-w-0">
                  <div className="flex flex-wrap items-center gap-2">
                    <div className="min-w-0 truncate font-medium" title={item.name}>
                      {item.name}
                    </div>
                    <StatusBadge tone={item.disabled ? "muted" : expired ? "warning" : "success"}>
                      {item.disabled
                        ? uiText("已禁用")
                        : expired
                          ? uiText("已过期")
                          : uiText("可用")}
                    </StatusBadge>
                  </div>
                  <div className="mt-2 grid gap-1 text-xs text-muted-foreground sm:grid-cols-3">
                    <span>{uiText("创建：{0}", [formatDateTime(item.createdAt)])}</span>
                    <span>
                      {uiText("过期：{0}", [
                        item.expiresAt ? formatDateTime(item.expiresAt) : uiText("未设置"),
                      ])}
                    </span>
                    <span>
                      {uiText("最后使用：{0}", [
                        item.lastUsedAt ? formatDateTime(item.lastUsedAt) : uiText("从未使用"),
                      ])}
                    </span>
                  </div>
                  <div className="mt-2 flex flex-wrap gap-1">
                    {(item.scopes || ["*"]).map((scope) => (
                      <Badge key={scope} variant="outline" className="max-w-full" title={scope}>
                        <span className="truncate">{scope}</span>
                      </Badge>
                    ))}
                  </div>
                </div>
                <div className="flex shrink-0 flex-wrap gap-2">
                  <Button
                    type="button"
                    variant="outline"
                    size="sm"
                    disabled={pending}
                    onClick={() => {
                      setEditingToken(item)
                      setEditingScopes(
                        item.scopes?.length
                          ? item.scopes.includes("*")
                            ? ["*"]
                            : item.scopes
                          : ["*"]
                      )
                      setEditingPassword("")
                    }}
                  >
                    {uiText("编辑权限")}
                  </Button>
                  <Button
                    type="button"
                    variant="outline"
                    size="sm"
                    disabled={pending || expired || !!togglePendingId}
                    onClick={() => {
                      if (item.disabled) {
                        setEnablePassword("")
                        setEnablingToken(item)
                      } else {
                        void toggleTokenDisabled(item, true)
                      }
                    }}
                  >
                    {item.disabled ? uiText("启用") : uiText("禁用")}
                  </Button>
                  <Button
                    type="button"
                    variant="outline"
                    size="sm"
                    className="border-destructive/30 text-destructive hover:border-destructive/50 hover:bg-destructive/10 hover:text-destructive"
                    disabled={pending}
                    onClick={() =>
                      setPendingConfirm({
                        title: uiText("撤销 API Token？"),
                        description: uiMessage(
                          "Token “{0}” 撤销后无法恢复，正在使用它的集成会立即失效。",
                          [item.name]
                        ),
                        confirmText: "撤销 Token",
                        destructive: true,
                        onConfirm: () => {
                          onDelete(item.id)
                          setPendingConfirm(null)
                        },
                      })
                    }
                  >
                    {uiText("撤销")}
                  </Button>
                </div>
              </div>
            )
          })}
          {!loading && items.length === 0 && <EmptyState text={uiText("暂无 API Token")} />}
        </CardContent>
      </Card>

      <Dialog
        open={!!editingToken}
        onOpenChange={(open) => {
          if (!open) setEditingToken(null)
        }}
      >
        <DialogContent className="max-h-[92dvh] overflow-y-auto sm:max-w-2xl">
          <DialogHeader>
            <DialogTitle>{uiText("编辑 Token 权限")}</DialogTitle>
          </DialogHeader>
          <div className="grid gap-2 sm:grid-cols-2">
            {apiTokenScopeOptions
              .filter(
                ([value]) =>
                  apiTokenScopeAllowed(user, value) || (editingToken?.scopes || []).includes(value)
              )
              .map(([value, label]) => (
                <label
                  key={value}
                  className="flex items-center gap-2 rounded-lg border border-border/70 bg-muted/20 px-3 py-2 text-sm"
                >
                  <Checkbox
                    checked={editingScopes.includes(value)}
                    onCheckedChange={(checked) =>
                      setEditingScopes((current) =>
                        toggleApiTokenScope(current, value, checked === true)
                      )
                    }
                  />
                  <span>{uiText(label)}</span>
                </label>
              ))}
          </div>
          <Field label={uiText("当前密码")}>
            <Input
              type="password"
              autoComplete="current-password"
              value={editingPassword}
              onChange={(event) => setEditingPassword(event.target.value)}
            />
          </Field>
          <Field label={uiText("动态验证码")}>
            <Input
              inputMode="numeric"
              autoComplete="one-time-code"
              maxLength={8}
              placeholder={uiText("未开启两步验证可留空")}
              value={editingCode}
              onChange={(event) => setEditingCode(event.target.value)}
            />
          </Field>
          <DialogFooter>
            <Button type="button" variant="outline" onClick={() => setEditingToken(null)}>
              {uiText("取消")}
            </Button>
            <Button
              type="button"
              disabled={
                pending || editingScopes.length === 0 || (editingScopesChanged && !editingPassword)
              }
              onClick={async () => {
                if (!editingToken) return
                try {
                  await onUpdate(editingToken.id, {
                    scopes: editingScopes,
                    currentPassword: editingPassword,
                    twoFactorCode: editingCode,
                  })
                  setEditingToken(null)
                  setEditingPassword("")
                  setEditingCode("")
                } catch {
                  // Mutation 层已经提示失败原因，保留对话框和密码让用户重试。
                }
              }}
            >
              {uiText("保存权限")}
            </Button>
          </DialogFooter>
        </DialogContent>
      </Dialog>

      <Dialog
        open={!!enablingToken}
        onOpenChange={(open) => {
          if (!open) {
            setEnablingToken(null)
            setEnablePassword("")
            setEnableCode("")
          }
        }}
      >
        <DialogContent className="sm:max-w-md">
          <DialogHeader>
            <DialogTitle>{uiText("重新启用 Token")}</DialogTitle>
          </DialogHeader>
          <Field label={uiText("当前密码")}>
            <Input
              type="password"
              autoComplete="current-password"
              value={enablePassword}
              onChange={(event) => setEnablePassword(event.target.value)}
            />
          </Field>
          <Field label={uiText("动态验证码")}>
            <Input
              inputMode="numeric"
              autoComplete="one-time-code"
              maxLength={8}
              placeholder={uiText("未开启两步验证可留空")}
              value={enableCode}
              onChange={(event) => setEnableCode(event.target.value)}
            />
          </Field>
          <DialogFooter>
            <Button
              type="button"
              variant="outline"
              onClick={() => {
                setEnablingToken(null)
                setEnablePassword("")
                setEnableCode("")
              }}
            >
              {uiText("取消")}
            </Button>
            <Button
              type="button"
              disabled={pending || !enablePassword || !!togglePendingId}
              onClick={async () => {
                if (!enablingToken) return
                const ok = await toggleTokenDisabled(enablingToken, false, enablePassword)
                if (!ok) return
                setEnablingToken(null)
                setEnablePassword("")
                setEnableCode("")
              }}
            >
              {uiText("启用")}
            </Button>
          </DialogFooter>
        </DialogContent>
      </Dialog>

      <ConfirmDialog
        open={!!pendingConfirm}
        title={pendingConfirm?.title || ""}
        description={pendingConfirm?.description}
        confirmText={pendingConfirm?.confirmText || uiText("撤销")}
        destructive={!!pendingConfirm?.destructive}
        pending={pending}
        onOpenChange={(open) => {
          if (!open) setPendingConfirm(null)
        }}
        onConfirm={() => pendingConfirm?.onConfirm()}
      />
    </div>
  )
}

function SignaturesSection({
  items,
  mailboxes,
  loading,
  pending,
  onCreate,
  onUpdate,
  onSetDefault,
  onDelete,
}: {
  items: MailSignature[]
  mailboxes: Mailbox[]
  loading: boolean
  pending: boolean
  onCreate: (form: FormData) => Promise<boolean>
  onUpdate: (id: string, form: FormData) => Promise<unknown>
  onSetDefault: (id: string) => void
  onDelete: (id: string) => void
}) {
  useUiLanguage()

  const [mailboxId, setMailboxId] = React.useState("all")
  const [isDefault, setIsDefault] = React.useState(false)
  const [editing, setEditing] = React.useState<MailSignature | null>(null)
  const [pendingConfirm, setPendingConfirm] = React.useState<PendingConfirm | null>(null)
  const editingMailboxId = editing?.mailboxId || "all"
  const editingIsDefault = editing?.isDefault || false
  function resetCreateForm(form: HTMLFormElement) {
    form.reset()
    setMailboxId("all")
    setIsDefault(false)
  }
  async function updateEditing(form: FormData) {
    if (!editing) return
    try {
      await onUpdate(editing.id, form)
      setEditing(null)
    } catch {
      // Mutation-level error handling already shows the toast; keep the dialog open for retry.
    }
  }
  return (
    <div className="space-y-6">
      <Card>
        <CardHeader>
          <div className="flex items-start justify-between gap-4">
            <div>
              <CardTitle>{uiText("签名管理")}</CardTitle>
              <p className="text-sm text-muted-foreground">
                {uiText("支持全局签名和按发件邮箱绑定的默认签名。")}
              </p>
            </div>
            <div className="text-sm text-muted-foreground">
              {uiText("共 {0} 个签名", [items.length])}
            </div>
          </div>
        </CardHeader>
        <CardContent>
          <form
            className="space-y-4 rounded-lg border border-border/70 bg-muted/20 p-4"
            onSubmit={(e) => {
              e.preventDefault()
              if (pending) return
              const formElement = e.currentTarget
              const form = new FormData(formElement)
              form.set("mailboxId", mailboxId === "all" ? "" : mailboxId)
              form.set("isDefault", isDefault ? "on" : "")
              void onCreate(form).then((ok) => {
                if (ok) resetCreateForm(formElement)
              })
            }}
          >
            <div className="grid gap-4 md:grid-cols-2">
              <Field label={uiText("签名名称")}>
                <Input name="name" required placeholder={uiText("例如：默认签名")} />
              </Field>
              <Field label={uiText("绑定邮箱")}>
                <MailboxSelect value={mailboxId} mailboxes={mailboxes} onChange={setMailboxId} />
              </Field>
            </div>
            <Field label={uiText("签名内容")}>
              <Textarea
                name="content"
                required
                className="min-h-40"
                placeholder={uiText("支持多行文本，写信时会自动转为 HTML")}
              />
            </Field>
            <label className="flex items-center gap-3 text-sm font-medium">
              <Checkbox
                checked={isDefault}
                onCheckedChange={(value) => setIsDefault(value === true)}
              />
              <span>{uiText("设为当前范围默认签名")}</span>
            </label>
            <Button disabled={pending}>{pending ? uiText("保存中...") : uiText("创建签名")}</Button>
          </form>
        </CardContent>
      </Card>

      <Card>
        <CardHeader>
          <CardTitle>{uiText("签名列表")}</CardTitle>
        </CardHeader>
        <CardContent className="space-y-3">
          {items.map((item) => {
            const mailbox = item.mailboxId
              ? mailboxes.find((m) => m.id === item.mailboxId)?.address || uiText("未知邮箱")
              : uiText("全局签名")
            return (
              <div key={item.id} className="rounded-lg bg-muted/40 p-4">
                <div className="flex flex-wrap items-start justify-between gap-3">
                  <div className="min-w-0">
                    <div className="flex flex-wrap items-center gap-2">
                      <div className="break-all font-medium">{item.name}</div>
                      {item.isDefault && <Badge>{uiText("默认")}</Badge>}
                      <Badge variant="outline" className="max-w-full" title={mailbox}>
                        <span className="truncate">{mailbox}</span>
                      </Badge>
                    </div>
                    <div className="mt-2 break-words whitespace-pre-wrap text-sm text-muted-foreground [overflow-wrap:anywhere]">
                      {item.content}
                    </div>
                  </div>
                  <div className="flex shrink-0 gap-1">
                    {!item.isDefault && (
                      <Button
                        variant="outline"
                        size="sm"
                        disabled={pending}
                        onClick={() => onSetDefault(item.id)}
                      >
                        {uiText("设为默认")}
                      </Button>
                    )}
                    <Button
                      variant="ghost"
                      size="icon"
                      className="size-8"
                      disabled={pending}
                      onClick={() => setEditing(item)}
                    >
                      <PencilLine className="h-4 w-4" />
                    </Button>
                    <Button
                      variant="ghost"
                      size="icon"
                      className="size-8 text-destructive"
                      disabled={pending}
                      onClick={() =>
                        setPendingConfirm({
                          title: uiText("删除签名？"),
                          description: uiMessage("签名“{0}”将被删除。", [item.name]),
                          confirmText: "删除签名",
                          onConfirm: () => {
                            onDelete(item.id)
                            setPendingConfirm(null)
                          },
                        })
                      }
                    >
                      <Trash2 className="h-4 w-4" />
                    </Button>
                  </div>
                </div>
              </div>
            )
          })}
          {!loading && items.length === 0 && <EmptyState text={uiText("暂无签名")} />}
        </CardContent>
      </Card>
      <Dialog
        open={!!editing}
        onOpenChange={(open) => {
          if (!open) setEditing(null)
        }}
      >
        <DialogContent className="max-h-[92dvh] overflow-y-auto sm:max-w-2xl">
          <DialogHeader>
            <DialogTitle>{uiText("编辑签名")}</DialogTitle>
          </DialogHeader>
          {editing && (
            <form
              key={editing.id}
              className="space-y-4"
              onSubmit={(e) => {
                e.preventDefault()
                const form = new FormData(e.currentTarget)
                form.set("mailboxId", editingMailboxId === "all" ? "" : editingMailboxId)
                form.set("isDefault", editingIsDefault ? "on" : "")
                void updateEditing(form)
              }}
            >
              <div className="grid gap-4 md:grid-cols-2">
                <Field label={uiText("签名名称")}>
                  <Input name="name" defaultValue={editing.name} required />
                </Field>
                <Field label={uiText("绑定邮箱")}>
                  <MailboxSelect
                    value={editingMailboxId}
                    mailboxes={mailboxes}
                    onChange={(value) =>
                      setEditing((current) =>
                        current ? { ...current, mailboxId: value === "all" ? "" : value } : current
                      )
                    }
                  />
                </Field>
              </div>
              <Field label={uiText("签名内容")}>
                <Textarea
                  name="content"
                  required
                  className="min-h-44"
                  defaultValue={editing.content}
                />
              </Field>
              <label className="flex items-center gap-3 text-sm font-medium">
                <Checkbox
                  checked={editingIsDefault}
                  onCheckedChange={(value) =>
                    setEditing((current) =>
                      current ? { ...current, isDefault: value === true } : current
                    )
                  }
                />
                <span>{uiText("设为当前范围默认签名")}</span>
              </label>
              <DialogFooter className="gap-2 [&>button]:w-full sm:[&>button]:w-auto">
                <Button type="button" variant="outline" onClick={() => setEditing(null)}>
                  {uiText("取消")}
                </Button>
                <Button disabled={pending}>
                  {pending ? uiText("保存中...") : uiText("保存修改")}
                </Button>
              </DialogFooter>
            </form>
          )}
        </DialogContent>
      </Dialog>
      <ConfirmDialog
        open={!!pendingConfirm}
        title={pendingConfirm?.title || ""}
        description={pendingConfirm?.description}
        confirmText={pendingConfirm?.confirmText || uiText("删除")}
        destructive
        pending={pending}
        onOpenChange={(open) => {
          if (!open) setPendingConfirm(null)
        }}
        onConfirm={() => pendingConfirm?.onConfirm()}
      />
    </div>
  )
}

function ContactsSection({
  items,
  loading,
  onCreate,
  onDelete,
  onCopy,
  pending,
}: {
  items: { id: string; name: string; email: string; note: string }[]
  loading: boolean
  onCreate: (form: FormData) => Promise<boolean>
  onDelete: (id: string) => Promise<unknown>
  onCopy: (text: string) => void
  pending: boolean
}) {
  useUiLanguage()

  const [deleteTargetId, setDeleteTargetId] = React.useState("")
  const [pendingConfirm, setPendingConfirm] = React.useState<PendingConfirm | null>(null)
  async function removeContact(id: string) {
    if (deleteTargetId) return
    setDeleteTargetId(id)
    try {
      await onDelete(id)
      setPendingConfirm(null)
    } catch {
      // 错误 toast 由 mutation 层处理，保留弹窗方便重试。
    } finally {
      setDeleteTargetId("")
    }
  }
  return (
    <div className="grid gap-6 lg:grid-cols-[380px_minmax(0,1fr)]">
      <Card>
        <CardHeader>
          <CardTitle>{uiText("新增联系人")}</CardTitle>
        </CardHeader>
        <CardContent>
          <form
            className="space-y-4"
            onSubmit={(e) => {
              e.preventDefault()
              if (pending) return
              const formElement = e.currentTarget
              void onCreate(new FormData(formElement)).then((ok) => {
                if (ok) formElement.reset()
              })
            }}
          >
            <Field label={uiText("姓名")}>
              <Input name="name" placeholder={uiText("张三")} maxLength={80} />
            </Field>
            <Field label={uiText("邮箱")}>
              <Input name="email" type="email" maxLength={254} required />
            </Field>
            <Field label={uiText("备注")}>
              <Input name="note" />
            </Field>
            <Button className="w-full" disabled={pending}>
              {pending ? uiText("保存中...") : uiText("保存联系人")}
            </Button>
          </form>
        </CardContent>
      </Card>
      <Card>
        <CardHeader>
          <CardTitle>{uiText("联系人列表")}</CardTitle>
        </CardHeader>
        <CardContent className="space-y-2">
          {items.map((item) => (
            <div
              key={item.id}
              className="flex items-center justify-between gap-3 rounded-lg bg-muted/40 p-3"
            >
              <div className="min-w-0">
                <div className="truncate text-sm font-medium">{item.name}</div>
                <div className="truncate text-xs text-muted-foreground">
                  {item.email}
                  {item.note ? ` · ${item.note}` : ""}
                </div>
              </div>
              <div className="flex shrink-0 gap-1">
                <Button
                  variant="ghost"
                  size="icon"
                  className="size-8"
                  onClick={() => onCopy(item.email)}
                >
                  <Copy className="h-4 w-4" />
                </Button>
                <Button
                  variant="ghost"
                  size="icon"
                  className="size-8 text-destructive"
                  disabled={!!deleteTargetId}
                  onClick={() =>
                    setPendingConfirm({
                      title: uiText("删除联系人？"),
                      description: uiMessage("{0} 将从联系人列表中移除。", [item.email]),
                      confirmText: "删除联系人",
                      onConfirm: () => void removeContact(item.id),
                    })
                  }
                >
                  <Trash2 className="h-4 w-4" />
                </Button>
              </div>
            </div>
          ))}
          {!loading && items.length === 0 && <EmptyState text={uiText("暂无联系人")} />}
        </CardContent>
      </Card>
      <ConfirmDialog
        open={!!pendingConfirm}
        title={pendingConfirm?.title || ""}
        description={pendingConfirm?.description}
        confirmText={pendingConfirm?.confirmText || uiText("删除")}
        destructive
        pending={!!deleteTargetId}
        onOpenChange={(open) => {
          if (!open) setPendingConfirm(null)
        }}
        onConfirm={() => pendingConfirm?.onConfirm()}
      />
    </div>
  )
}

function CleanupSection({
  mailbox,
  stats,
  showStats,
  pending,
  onCleanup,
}: {
  mailbox?: Mailbox
  stats?: MailStats
  showStats: boolean
  pending: boolean
  onCleanup: (target: "empty-trash" | "empty-spam" | "archive-read-inbox") => void
}) {
  useUiLanguage()

  const folderStats = (role: string) => stats?.byFolder?.find((item) => item.role === role)
  const inboxStats = folderStats("inbox")
  const readInboxCount =
    inboxStats && inboxStats.count > inboxStats.unread
      ? inboxStats.count - inboxStats.unread
      : undefined
  const spamCount = folderStats("spam")?.count
  const trashCount = folderStats("trash")?.count
  const [pendingConfirm, setPendingConfirm] = React.useState<PendingConfirm | null>(null)
  function confirmCleanup(
    target: "empty-trash" | "empty-spam" | "archive-read-inbox",
    title: string,
    destructive = false,
    note?: string
  ) {
    if (pending) return
    setPendingConfirm({
      title,
      description: mailbox
        ? [uiMessage("将对 {0} 执行此清理操作。", [mailbox.address]), note]
            .filter(Boolean)
            .join(" ")
        : "请先选择邮箱。",
      confirmText: destructive ? "确认清空" : "确认处理",
      destructive,
      onConfirm: () => {
        if (pending) return
        onCleanup(target)
        setPendingConfirm(null)
      },
    })
  }
  return (
    <div className="space-y-6">
      {showStats && <StatsSummary stats={stats} />}
      <Card>
        <CardHeader>
          <CardTitle>{uiText("清理当前邮箱")}</CardTitle>
        </CardHeader>
        <CardContent className="grid gap-3 md:grid-cols-3">
          <CleanupButton
            icon={<MailCheck className="h-4 w-4" />}
            title={uiText("归档已读收件箱")}
            detail={
              readInboxCount !== undefined ? uiText("{0} 封已读", [readInboxCount]) : undefined
            }
            disabled={!mailbox || pending}
            onClick={() => confirmCleanup("archive-read-inbox", "归档已读收件箱？")}
          />
          <CleanupButton
            icon={<MailX className="h-4 w-4" />}
            title={uiText("清空垃圾邮件")}
            detail={spamCount !== undefined ? uiText("{0} 封邮件", [spamCount]) : undefined}
            danger
            disabled={!mailbox || pending}
            onClick={() => confirmCleanup("empty-spam", "清空垃圾邮件？", true)}
          />
          <CleanupButton
            icon={<Trash2 className="h-4 w-4" />}
            title={uiText("清空回收站")}
            detail={trashCount !== undefined ? uiText("{0} 封邮件", [trashCount]) : undefined}
            danger
            disabled={!mailbox || pending}
            onClick={() =>
              confirmCleanup(
                "empty-trash",
                "清空回收站？",
                true,
                uiText("外部导入的邮件只删除本地副本，原邮箱中的邮件不会被删除。")
              )
            }
          />
        </CardContent>
      </Card>
      <ConfirmDialog
        open={!!pendingConfirm}
        title={pendingConfirm?.title || ""}
        description={pendingConfirm?.description}
        confirmText={pendingConfirm?.confirmText || uiText("确认")}
        destructive={!!pendingConfirm?.destructive}
        pending={pending}
        onOpenChange={(open) => {
          if (!open) setPendingConfirm(null)
        }}
        onConfirm={() => pendingConfirm?.onConfirm()}
      />
    </div>
  )
}

function RulesSection({
  items,
  mailboxes,
  labels,
  forwardAddresses,
  telegram,
  twoFactorEnabled,
  open,
  onOpenChange,
  onCreate,
  onDelete,
  deleting,
  onRequestForwardAddress,
  onVerifyForwardAddress,
  onDeleteForwardAddress,
  onSaveTelegram,
  onTestTelegram,
  onDeleteTelegram,
  pending,
}: {
  items: MailRule[]
  mailboxes: Mailbox[]
  labels: MailLabel[]
  forwardAddresses: ForwardAddress[]
  telegram?: TelegramSettings
  twoFactorEnabled?: boolean
  open: boolean
  onOpenChange: (open: boolean) => void
  onCreate: (payload: RuleCreatePayload) => void
  onDelete: (id: string) => Promise<unknown>
  deleting: boolean
  onRequestForwardAddress: (email: string) => Promise<ForwardAddress>
  onVerifyForwardAddress: (id: string, code: string) => Promise<ForwardAddress>
  onDeleteForwardAddress: (id: string) => void
  onSaveTelegram: (payload: {
    botToken?: string
    chatId: string
    enabled: boolean
    currentPassword?: string
    twoFactorCode?: string
  }) => Promise<TelegramSettings>
  onTestTelegram: () => Promise<void>
  onDeleteTelegram: () => Promise<void>
  pending: boolean
}) {
  useUiLanguage()

  const telegramReady = Boolean(telegram?.available && telegram.configured && telegram.enabled)
  return (
    <div className="space-y-6">
      <Card>
        <CardHeader>
          <div className="flex flex-wrap items-center justify-between gap-2">
            <CardTitle className="flex items-center gap-2">
              {uiText("规则列表")}
              <Badge variant="secondary">{items.length}</Badge>
            </CardTitle>
            <Button onClick={() => onOpenChange(true)}>
              <Plus className="h-4 w-4" />
              {uiText("新建规则")}
            </Button>
          </div>
        </CardHeader>
        <CardContent className="space-y-2">
          {items.map((item) => (
            <RuleListItem
              key={item.id}
              item={item}
              mailboxes={mailboxes}
              onDelete={onDelete}
              deleting={deleting}
            />
          ))}
          {items.length === 0 && <EmptyState text={uiText("暂无收件规则")} />}
        </CardContent>
      </Card>
      <ForwardAddressesCard
        items={forwardAddresses}
        pending={pending}
        onRequest={onRequestForwardAddress}
        onVerify={onVerifyForwardAddress}
        onDelete={onDeleteForwardAddress}
      />
      <TelegramSettingsCard
        item={telegram}
        twoFactorEnabled={twoFactorEnabled}
        pending={pending}
        onSave={onSaveTelegram}
        onTest={onTestTelegram}
        onDelete={onDeleteTelegram}
      />
      <RuleDialog
        open={open}
        onOpenChange={onOpenChange}
        mailboxes={mailboxes}
        labels={labels}
        forwardAddresses={forwardAddresses.filter((item) => item.verified)}
        telegramReady={telegramReady}
        pending={pending}
        onCreate={onCreate}
      />
    </div>
  )
}

function ForwardAddressesCard({
  items,
  pending,
  onRequest,
  onVerify,
  onDelete,
}: {
  items: ForwardAddress[]
  pending: boolean
  onRequest: (email: string) => Promise<ForwardAddress>
  onVerify: (id: string, code: string) => Promise<ForwardAddress>
  onDelete: (id: string) => void
}) {
  useUiLanguage()

  const [email, setEmail] = React.useState("")
  async function requestVerification(event: React.FormEvent<HTMLFormElement>) {
    event.preventDefault()
    const value = email.trim()
    if (!value) return
    try {
      await onRequest(value)
      setEmail("")
    } catch {
      // Mutation-level error handling shows the failure and the input remains available for retry.
    }
  }
  return (
    <Card>
      <CardHeader>
        <CardTitle>{uiText("转发邮箱验证")}</CardTitle>
      </CardHeader>
      <CardContent className="space-y-3">
        <form className="flex flex-col gap-2 sm:flex-row" onSubmit={requestVerification}>
          <Input
            type="email"
            value={email}
            onChange={(event) => setEmail(event.target.value)}
            placeholder={uiText("目标邮箱")}
            aria-label={uiText("目标邮箱")}
            required
          />
          <Button type="submit" variant="outline" disabled={pending || !isForwardEmail(email)}>
            <ShieldCheck className="h-4 w-4" />
            {uiText("发送验证码")}
          </Button>
        </form>
        {items.map((item) => (
          <ForwardAddressRow
            key={item.id}
            item={item}
            pending={pending}
            onVerify={onVerify}
            onDelete={onDelete}
          />
        ))}
        {items.length === 0 && <EmptyState text={uiText("暂无已验证的转发邮箱")} />}
      </CardContent>
    </Card>
  )
}

function ForwardAddressRow({
  item,
  pending,
  onVerify,
  onDelete,
}: {
  item: ForwardAddress
  pending: boolean
  onVerify: (id: string, code: string) => Promise<ForwardAddress>
  onDelete: (id: string) => void
}) {
  useUiLanguage()

  const [code, setCode] = React.useState("")
  const [confirmOpen, setConfirmOpen] = React.useState(false)
  async function verify(event: React.FormEvent<HTMLFormElement>) {
    event.preventDefault()
    if (code.length !== 6) return
    try {
      await onVerify(item.id, code)
      setCode("")
    } catch {
      // Mutation-level error handling shows the failure and the code remains available for correction.
    }
  }
  return (
    <div className="flex flex-col gap-2 border-t pt-3 sm:flex-row sm:items-center">
      <div className="flex min-w-0 flex-1 items-center gap-2">
        <div className="truncate text-sm font-medium">{item.email}</div>
        <StatusBadge tone={item.verified ? "success" : "warning"}>
          {item.verified ? uiText("已验证") : uiText("等待验证")}
        </StatusBadge>
      </div>
      {!item.verified && (
        <form className="flex min-w-0 gap-2" onSubmit={verify}>
          <Input
            className="w-32"
            inputMode="numeric"
            autoComplete="one-time-code"
            maxLength={6}
            value={code}
            onChange={(event) => setCode(event.target.value.replace(/\D/g, "").slice(0, 6))}
            placeholder={uiText("6 位验证码")}
          />
          <Button size="sm" disabled={pending || code.length !== 6}>
            {uiText("验证")}
          </Button>
        </form>
      )}
      <Button
        variant="ghost"
        size="icon"
        className="size-8 shrink-0 text-muted-foreground hover:bg-destructive/10 hover:text-destructive"
        disabled={pending}
        onClick={() => setConfirmOpen(true)}
        aria-label={uiText("移除转发邮箱")}
        title={uiText("移除转发邮箱")}
      >
        <Trash2 className="h-4 w-4" />
      </Button>
      <ConfirmDialog
        open={confirmOpen}
        title={uiText("移除转发邮箱？")}
        description={uiText("移除后，使用该地址的转发规则将失效，重新添加需要再次验证。")}
        confirmText={uiText("移除")}
        destructive
        pending={pending}
        onOpenChange={setConfirmOpen}
        onConfirm={() => {
          setConfirmOpen(false)
          onDelete(item.id)
        }}
      />
    </div>
  )
}

function RuleDialog({
  open,
  onOpenChange,
  mailboxes,
  labels,
  forwardAddresses,
  telegramReady,
  pending,
  onCreate,
}: {
  open: boolean
  onOpenChange: (open: boolean) => void
  mailboxes: Mailbox[]
  labels: MailLabel[]
  forwardAddresses: ForwardAddress[]
  telegramReady: boolean
  pending: boolean
  onCreate: (payload: RuleCreatePayload) => void
}) {
  useUiLanguage()

  const [name, setName] = React.useState("我的规则")
  const [mailboxId, setMailboxId] = React.useState("all")
  const [matchMode, setMatchMode] = React.useState<"all" | "any">("all")
  const [conditions, setConditions] = React.useState<MailRuleCondition[]>([
    { field: "from", operator: "contains", value: "" },
  ])
  const [actions, setActions] = React.useState<MailRuleAction[]>([
    { type: "label", value: labels[0]?.name || "" },
  ])
  const [enabled, setEnabled] = React.useState(true)
  const [applyToExisting, setApplyToExisting] = React.useState(false)
  const [stopProcessing, setStopProcessing] = React.useState(false)
  const selectedMailboxId = mailboxId === "all" ? "" : mailboxId
  const labelQuery = useQuery({
    queryKey: ["labels", "rule-dialog", selectedMailboxId],
    queryFn: () => api.labels(selectedMailboxId),
    enabled: !!selectedMailboxId,
  })
  const availableLabels = selectedMailboxId ? labelQuery.data?.items || [] : labels

  // 只在对话框打开时重置。调用方传的是 `labelQuery.data?.items || []`，
  // 标签查询加载中/失败/重新拉取都会给出新数组；放进依赖数组会把用户正在填的
  // 规则名、条件、动作全部重置回默认。
  const labelsRef = React.useRef(labels)
  React.useEffect(() => {
    labelsRef.current = labels
  }, [labels])
  React.useEffect(() => {
    if (!open) return
    setName("我的规则")
    setMailboxId("all")
    setMatchMode("all")
    setConditions([{ field: "from", operator: "contains", value: "" }])
    setActions([{ type: "label", value: labelsRef.current[0]?.name || "" }])
    setEnabled(true)
    setApplyToExisting(false)
    setStopProcessing(false)
  }, [open])

  function updateCondition(index: number, patch: Partial<MailRuleCondition>) {
    setConditions((items) =>
      items.map((item, i) => {
        if (i !== index) return item
        const next = { ...item, ...patch }
        if (patch.field === "all") {
          next.operator = "equals"
          next.value = "true"
        }
        if (
          patch.field &&
          !conditionOperatorsForField(patch.field).includes(next.operator || "contains")
        ) {
          next.operator = defaultConditionOperator(patch.field)
        }
        return next
      })
    )
  }
  function updateAction(index: number, patch: Partial<MailRuleAction>) {
    setActions((items) =>
      items.map((item, i) =>
        i === index ? normalizeDraftAction({ ...item, ...patch }, availableLabels) : item
      )
    )
  }
  function addCondition() {
    setConditions((items) => [...items, { field: "subject", operator: "contains", value: "" }])
  }
  function addAction() {
    setActions((items) => [...items, { type: "star" }])
  }
  function removeCondition(index: number) {
    setConditions((items) => (items.length > 1 ? items.filter((_, i) => i !== index) : items))
  }
  function removeAction(index: number) {
    setActions((items) => (items.length > 1 ? items.filter((_, i) => i !== index) : items))
  }

  const validConditions = conditions
    .map((item) =>
      item.field === "all"
        ? { field: "all" as const, operator: "equals" as const, value: "true" }
        : { ...item, value: (item.value || "").trim() }
    )
    .filter((item) => item.field && item.operator && item.value)
  const validActions = actions
    .map((item) => normalizeDraftAction(item, availableLabels))
    .map((item) => (item.type === "label" && mailboxId === "all" ? { ...item, labelId: "" } : item))
    .filter((item) => item.type !== "label" || item.value || item.labelId)
    .filter((item) => item.type !== "move" || item.value)
    .filter((item) => item.type !== "forward" || isForwardEmail(item.value))
  const incompleteConditions = validConditions.length !== conditions.length
  const incompleteActions = validActions.length !== actions.length
  const canCreate =
    validConditions.length > 0 &&
    validActions.length > 0 &&
    !incompleteConditions &&
    !incompleteActions &&
    !pending &&
    (telegramReady || !validActions.some((item) => item.type === "telegram"))

  function submit(event: React.FormEvent<HTMLFormElement>) {
    event.preventDefault()
    if (!canCreate) return
    onCreate({
      mailboxId: selectedMailboxId,
      name: name.trim() || "我的规则",
      matchMode,
      conditions: validConditions,
      actions: validActions,
      applyToExisting,
      stopProcessing,
      enabled,
    })
  }

  return (
    <Dialog open={open} onOpenChange={onOpenChange}>
      <DialogContent className="flex h-dvh max-h-none w-screen max-w-none gap-0 overflow-hidden p-0 sm:h-auto sm:max-h-[92vh] sm:w-[min(94vw,84rem)]">
        <DialogHeader className="border-b px-4 py-4 pr-12 text-left sm:px-8 sm:pr-16 sm:py-6">
          <DialogTitle className="text-xl sm:text-2xl">{uiText("新建规则")}</DialogTitle>
        </DialogHeader>
        <form className="flex min-h-0 flex-1 flex-col" onSubmit={submit}>
          <div className="min-h-0 flex-1 space-y-6 overflow-y-auto px-4 py-5 sm:space-y-7 sm:px-8 sm:py-7">
            <Field label={uiText("名称")}>
              <Input
                value={name}
                onChange={(event) => setName(event.target.value)}
                placeholder={uiText("我的规则")}
              />
            </Field>
            <Field label={uiText("适用邮箱")}>
              <MailboxSelect value={mailboxId} mailboxes={mailboxes} onChange={setMailboxId} />
            </Field>

            <div className="space-y-4">
              <div className="flex flex-wrap items-center gap-3 text-sm">
                <span>{uiText("当新邮件到达时，满足以下")}</span>
                <Select
                  value={matchMode}
                  onValueChange={(value) => setMatchMode(value as "all" | "any")}
                >
                  <SelectTrigger className="h-9 w-[132px]">
                    <SelectValue />
                  </SelectTrigger>
                  <SelectContent>
                    <SelectItem value="all">{uiText("所有条件")}</SelectItem>
                    <SelectItem value="any">{uiText("任一条件")}</SelectItem>
                  </SelectContent>
                </Select>
              </div>
              <div className="space-y-3">
                {conditions.map((condition, index) => (
                  <div
                    key={index}
                    className="grid gap-3 md:grid-cols-[220px_150px_minmax(0,1fr)_auto_auto]"
                  >
                    <Select
                      value={condition.field || "from"}
                      onValueChange={(value) =>
                        updateCondition(index, { field: value as RuleConditionField })
                      }
                    >
                      <SelectTrigger>
                        <SelectValue />
                      </SelectTrigger>
                      <SelectContent>
                        {conditionFields.map((value) => (
                          <SelectItem key={value} value={value}>
                            {uiText(conditionFieldLabels[value])}
                          </SelectItem>
                        ))}
                      </SelectContent>
                    </Select>
                    {condition.field === "all" ? (
                      <Input className="md:col-span-2" value={uiText("全部收到的邮件")} readOnly />
                    ) : (
                      <>
                        <Select
                          value={condition.operator || defaultConditionOperator(condition.field)}
                          onValueChange={(value) =>
                            updateCondition(index, { operator: value as RuleConditionOperator })
                          }
                        >
                          <SelectTrigger>
                            <SelectValue />
                          </SelectTrigger>
                          <SelectContent>
                            {conditionOperatorsForField(condition.field).map((value) => (
                              <SelectItem key={value} value={value}>
                                {uiText(conditionOperatorLabels[value])}
                              </SelectItem>
                            ))}
                          </SelectContent>
                        </Select>
                        <Input
                          type={condition.field === "date" ? "date" : "text"}
                          value={condition.value || ""}
                          onChange={(event) =>
                            updateCondition(index, { value: event.target.value })
                          }
                          placeholder={uiText(conditionPlaceholder(condition.field))}
                        />
                      </>
                    )}
                    <Button
                      type="button"
                      variant="ghost"
                      size="icon"
                      className="w-9 justify-self-end text-muted-foreground md:justify-self-auto"
                      onClick={() => removeCondition(index)}
                      disabled={conditions.length === 1}
                    >
                      <X className="h-4 w-4" />
                    </Button>
                    <Button
                      type="button"
                      variant="ghost"
                      size="icon"
                      className="w-9 justify-self-end md:justify-self-auto"
                      onClick={addCondition}
                    >
                      <Plus className="h-4 w-4" />
                    </Button>
                  </div>
                ))}
              </div>
            </div>

            <div className="space-y-4">
              <div className="text-sm">{uiText("执行以下动作")}</div>
              <div className="space-y-3">
                {actions.map((action, index) => (
                  <div
                    key={index}
                    className="grid gap-3 md:grid-cols-[220px_minmax(0,1fr)_auto_auto]"
                  >
                    <Select
                      value={action.type}
                      onValueChange={(value) =>
                        updateAction(index, {
                          type: value as MailRuleAction["type"],
                          value: value === "move" ? "Archive" : "",
                          labelId: "",
                        })
                      }
                    >
                      <SelectTrigger>
                        <SelectValue />
                      </SelectTrigger>
                      <SelectContent>
                        {(Object.keys(ruleActionLabels) as MailRuleAction["type"][]).map(
                          (value) => (
                            <SelectItem
                              key={value}
                              value={value}
                              disabled={value === "telegram" && !telegramReady}
                            >
                              {uiText(ruleActionLabels[value])}
                            </SelectItem>
                          )
                        )}
                      </SelectContent>
                    </Select>
                    <RuleActionValue
                      action={action}
                      labels={availableLabels}
                      forwardAddresses={forwardAddresses}
                      onChange={(patch) => updateAction(index, patch)}
                    />
                    <Button
                      type="button"
                      variant="ghost"
                      size="icon"
                      className="w-9 justify-self-end text-muted-foreground md:justify-self-auto"
                      onClick={() => removeAction(index)}
                      disabled={actions.length === 1}
                    >
                      <X className="h-4 w-4" />
                    </Button>
                    <Button
                      type="button"
                      variant="ghost"
                      size="icon"
                      className="w-9 justify-self-end md:justify-self-auto"
                      onClick={addAction}
                    >
                      <Plus className="h-4 w-4" />
                    </Button>
                  </div>
                ))}
              </div>
            </div>

            <Separator />

            <div className="space-y-4">
              <RuleCheckbox
                checked={enabled}
                onCheckedChange={setEnabled}
                label={uiText("立即启用")}
              />
              <RuleCheckbox
                checked={applyToExisting}
                onCheckedChange={setApplyToExisting}
                label={uiText("应用于现有邮件（不执行自动转发或 Telegram 通知）")}
              />
              <div className="flex items-center gap-2">
                <RuleCheckbox
                  checked={stopProcessing}
                  onCheckedChange={setStopProcessing}
                  label={uiText("终止规则：命中此规则后不再应用其他规则")}
                />
                <Info className="h-4 w-4 text-muted-foreground" />
              </div>
            </div>
          </div>
          {(incompleteConditions || incompleteActions) && (
            <div role="alert" className="px-4 pt-2 text-sm text-destructive sm:px-8">
              {incompleteConditions
                ? uiText("存在未填完整的条件，请补全或删除该行后再创建。")
                : uiText("存在未填完整的动作，请补全或删除该行后再创建。")}
            </div>
          )}
          <DialogFooter className="gap-2 border-t px-4 py-4 sm:px-8 sm:py-5 [&>button]:w-full sm:[&>button]:w-auto">
            <Button type="button" variant="outline" onClick={() => onOpenChange(false)}>
              {uiText("取消")}
            </Button>
            <Button disabled={!canCreate}>{pending ? uiText("创建中...") : uiText("创建")}</Button>
          </DialogFooter>
        </form>
      </DialogContent>
    </Dialog>
  )
}

function RuleActionValue({
  action,
  labels,
  forwardAddresses,
  onChange,
}: {
  action: MailRuleAction
  labels: MailLabel[]
  forwardAddresses: ForwardAddress[]
  onChange: (patch: Partial<MailRuleAction>) => void
}) {
  useUiLanguage()

  if (action.type === "label") {
    if (labels.length > 0) {
      return (
        <Select
          value={action.value || labels[0].name}
          onValueChange={(value) =>
            onChange({ value, labelId: labels.find((item) => item.name === value)?.id || "" })
          }
        >
          <SelectTrigger>
            <SelectValue placeholder={uiText("选择标签")} />
          </SelectTrigger>
          <SelectContent>
            {labels.map((label) => (
              <SelectItem key={label.id} value={label.name}>
                {label.name}
              </SelectItem>
            ))}
          </SelectContent>
        </Select>
      )
    }
    return (
      <Input
        value={action.value || ""}
        onChange={(event) => onChange({ value: event.target.value, labelId: "" })}
        placeholder={uiText("标签名称")}
      />
    )
  }
  if (action.type === "move") {
    const value = action.value || ""
    return (
      <div className="grid gap-2 md:grid-cols-[180px_minmax(0,1fr)]">
        <Select
          value={value === "" ? "__custom" : commonRuleFolders.includes(value) ? value : "__custom"}
          onValueChange={(next) => onChange({ value: next === "__custom" ? "" : next })}
        >
          <SelectTrigger>
            <SelectValue />
          </SelectTrigger>
          <SelectContent>
            <SelectItem value="Inbox">{uiText("收件箱")}</SelectItem>
            <SelectItem value="Archive">{uiText("归档")}</SelectItem>
            <SelectItem value="Spam">{uiText("垃圾邮件")}</SelectItem>
            <SelectItem value="Trash">{uiText("回收站")}</SelectItem>
            <SelectItem value="__custom">{uiText("自定义文件夹")}</SelectItem>
          </SelectContent>
        </Select>
        <Input
          value={value}
          onChange={(event) => onChange({ value: event.target.value })}
          placeholder={uiText("输入或选择文件夹名")}
        />
      </div>
    )
  }
  if (action.type === "forward") {
    return (
      <Select
        value={action.value || ""}
        onValueChange={(value) => onChange({ value })}
        disabled={forwardAddresses.length === 0}
      >
        <SelectTrigger>
          <SelectValue
            placeholder={
              forwardAddresses.length > 0 ? uiText("选择已验证邮箱") : uiText("请先验证转发邮箱")
            }
          />
        </SelectTrigger>
        <SelectContent>
          {forwardAddresses.map((item) => (
            <SelectItem key={item.id} value={item.email}>
              {item.email}
            </SelectItem>
          ))}
        </SelectContent>
      </Select>
    )
  }
  return <Input value={uiText("无需填写")} readOnly />
}

function RuleCheckbox({
  checked,
  onCheckedChange,
  label,
}: {
  checked: boolean
  onCheckedChange: (checked: boolean) => void
  label: string
}) {
  useUiLanguage()

  const id = React.useId()
  return (
    <div className="flex items-center gap-3">
      <Checkbox
        id={id}
        checked={checked}
        onCheckedChange={(value) => onCheckedChange(value === true)}
      />
      <Label htmlFor={id} className="text-sm font-medium">
        {uiText(label)}
      </Label>
    </div>
  )
}

function RuleListItem({
  item,
  mailboxes,
  onDelete,
  deleting,
}: {
  item: MailRule
  mailboxes: Mailbox[]
  onDelete: (id: string) => Promise<unknown>
  deleting: boolean
}) {
  useUiLanguage()

  const mailbox = item.mailboxId
    ? mailboxes.find((m) => m.id === item.mailboxId)?.address
    : "全部邮箱"
  const [confirmOpen, setConfirmOpen] = React.useState(false)
  const conditions = [
    mailbox,
    item.matchMode === "any" ? uiText("任一条件") : uiText("所有条件"),
    conditionSummary(item.conditions, item.fromContains, item.subjectContains),
  ].join(" · ")
  const actions =
    item.actions.map((action) => actionSummary(action)).join(uiText("、")) || uiText("无动作")
  const summary = `${uiText("条件")} ${conditions} · ${uiText("动作")} ${actions}`
  return (
    <div className="grid grid-cols-[minmax(0,1fr)_auto_auto] items-center gap-3 rounded-lg bg-muted/40 px-3 py-2.5">
      <div className="min-w-0 space-y-0.5">
        <div className="truncate text-sm font-medium">{item.name}</div>
        <div className="flex min-w-0 items-baseline gap-1.5 text-xs leading-5" title={conditions}>
          <span className="shrink-0 text-muted-foreground/80">{uiText("条件")}</span>
          <span className="truncate text-foreground/80">{conditions}</span>
        </div>
        <div className="flex min-w-0 items-baseline gap-1.5 text-xs leading-5" title={summary}>
          <span className="shrink-0 text-muted-foreground/80">{uiText("动作")}</span>
          <span className="truncate text-foreground/80">{actions}</span>
        </div>
      </div>
      <StatusBadge tone={item.enabled ? "success" : "muted"}>
        {item.enabled ? uiText("启用") : uiText("停用")}
      </StatusBadge>
      <Button
        variant="ghost"
        size="icon"
        className="size-8 shrink-0 text-muted-foreground hover:bg-destructive/10 hover:text-destructive"
        aria-label={uiText("删除规则：{0}", [item.name])}
        title={uiText("删除规则")}
        disabled={deleting}
        onClick={() => setConfirmOpen(true)}
      >
        <Trash2 className="h-4 w-4" />
      </Button>
      <ConfirmDialog
        open={confirmOpen}
        title={uiText("删除收件规则？")}
        description={uiText("规则“{0}”将不再处理后续邮件。", [item.name])}
        confirmText={uiText("删除规则")}
        destructive
        pending={deleting}
        onOpenChange={setConfirmOpen}
        onConfirm={() => {
          if (deleting) return
          onDelete(item.id)
            .then(() => setConfirmOpen(false))
            .catch(() => undefined)
        }}
      />
    </div>
  )
}

function BlockedSection({
  items,
  allowedItems,
  mailboxes,
  mailboxId,
  onMailboxChange,
  allowedMailboxId,
  onAllowedMailboxChange,
  onCreate,
  onDelete,
  onCreateAllowed,
  onDeleteAllowed,
  allowedPending,
  pending,
  allowedDeletePending,
}: {
  items: BlockedSender[]
  allowedItems: AllowedSender[]
  mailboxes: Mailbox[]
  mailboxId: string
  onMailboxChange: (value: string) => void
  allowedMailboxId: string
  onAllowedMailboxChange: (value: string) => void
  onCreate: (form: FormData) => Promise<unknown>
  onDelete: (id: string) => Promise<unknown>
  onCreateAllowed: (form: FormData) => Promise<unknown>
  onDeleteAllowed: (id: string) => Promise<unknown>
  allowedPending: boolean
  pending: boolean
  allowedDeletePending: boolean
}) {
  useUiLanguage()

  const [pendingConfirm, setPendingConfirm] = React.useState<PendingConfirm | null>(null)
  async function confirmRemove(action: () => Promise<unknown>) {
    try {
      await action()
      setPendingConfirm(null)
    } catch {
      // mutation 层已提示失败，保留弹窗允许重试。
    }
  }
  return (
    <div className="grid items-start gap-6 lg:grid-cols-2">
      <div className="min-w-0 space-y-6">
        <Card>
          <CardHeader>
            <CardTitle>{uiText("新增拦截发件人")}</CardTitle>
          </CardHeader>
          <CardContent>
            <form
              className="space-y-4"
              onSubmit={async (e) => {
                e.preventDefault()
                if (pending) return
                const target = e.currentTarget
                try {
                  await onCreate(new FormData(target))
                  target.reset()
                } catch {
                  // Mutation 层已经提示失败原因，输入保留给用户修改后重试。
                }
              }}
            >
              <Field label={uiText("适用邮箱")}>
                <MailboxSelect value={mailboxId} mailboxes={mailboxes} onChange={onMailboxChange} />
              </Field>
              <Field label={uiText("发件人邮箱")}>
                <Input name="email" type="email" maxLength={254} required />
              </Field>
              <Field label={uiText("原因")}>
                <Input name="reason" maxLength={200} />
              </Field>
              <Button className="w-full" disabled={pending}>
                {pending ? uiText("保存中...") : uiText("加入拦截")}
              </Button>
            </form>
          </CardContent>
        </Card>
        <Card>
          <CardHeader>
            <CardTitle>{uiText("被拦截邮件")}</CardTitle>
          </CardHeader>
          <CardContent className="space-y-2">
            {items.map((item) => (
              <div
                key={item.id}
                className="flex items-center justify-between gap-3 rounded-lg bg-muted/40 p-3"
              >
                <div className="min-w-0">
                  <div className="truncate text-sm font-medium">{item.email}</div>
                  <div className="truncate text-xs text-muted-foreground">
                    {item.mailboxId
                      ? mailboxes.find((m) => m.id === item.mailboxId)?.address
                      : uiText("全部邮箱")}
                    {item.reason ? ` · ${item.reason}` : ""}
                  </div>
                </div>
                <Button
                  variant="ghost"
                  size="icon"
                  className="size-8 text-destructive"
                  disabled={pending}
                  onClick={() =>
                    setPendingConfirm({
                      title: uiText("移除拦截规则？"),
                      description: uiMessage("{0} 之后将不再被此规则拦截。", [item.email]),
                      confirmText: "移除规则",
                      onConfirm: () => void confirmRemove(() => onDelete(item.id)),
                    })
                  }
                >
                  <Trash2 className="h-4 w-4" />
                </Button>
              </div>
            ))}
            {items.length === 0 && <EmptyState text={uiText("暂无拦截发件人")} />}
          </CardContent>
        </Card>
      </div>
      <div className="min-w-0 space-y-6">
        <Card>
          <CardHeader>
            <CardTitle>{uiText("新增白名单发件人")}</CardTitle>
          </CardHeader>
          <CardContent>
            <form
              className="space-y-4"
              onSubmit={async (e) => {
                e.preventDefault()
                if (allowedPending) return
                const target = e.currentTarget
                try {
                  await onCreateAllowed(new FormData(target))
                  target.reset()
                } catch {
                  // Mutation 层已经提示失败原因，输入保留给用户修改后重试。
                }
              }}
            >
              <Field label={uiText("适用邮箱")}>
                <MailboxSelect
                  value={allowedMailboxId}
                  mailboxes={mailboxes}
                  onChange={onAllowedMailboxChange}
                />
              </Field>
              <Field label={uiText("发件人邮箱")}>
                <Input name="email" type="email" maxLength={254} required />
              </Field>
              <Field label={uiText("备注")}>
                <Input name="reason" maxLength={200} />
              </Field>
              <Button className="w-full" disabled={allowedPending}>
                {allowedPending ? uiText("保存中...") : uiText("加入白名单")}
              </Button>
            </form>
          </CardContent>
        </Card>
        <Card>
          <CardHeader>
            <CardTitle>{uiText("白名单")}</CardTitle>
          </CardHeader>
          <CardContent className="space-y-2">
            {allowedItems.map((item) => (
              <div
                key={item.id}
                className="flex items-center justify-between gap-3 rounded-lg bg-muted/40 p-3"
              >
                <div className="min-w-0">
                  <div className="truncate text-sm font-medium">{item.email}</div>
                  <div className="truncate text-xs text-muted-foreground">
                    {item.mailboxId
                      ? mailboxes.find((m) => m.id === item.mailboxId)?.address
                      : uiText("全部邮箱")}
                    {item.reason ? ` · ${item.reason}` : ""}
                  </div>
                </div>
                <Button
                  variant="ghost"
                  size="icon"
                  className="size-8 text-destructive"
                  disabled={allowedDeletePending}
                  onClick={() =>
                    setPendingConfirm({
                      title: uiText("移出白名单？"),
                      description: uiMessage("{0} 之后将不再自动进入收件箱。", [item.email]),
                      confirmText: "移出白名单",
                      onConfirm: () => void confirmRemove(() => onDeleteAllowed(item.id)),
                    })
                  }
                >
                  <Trash2 className="h-4 w-4" />
                </Button>
              </div>
            ))}
            {allowedItems.length === 0 && <EmptyState text={uiText("暂无白名单发件人")} />}
          </CardContent>
        </Card>
      </div>
      <ConfirmDialog
        open={!!pendingConfirm}
        title={pendingConfirm?.title || ""}
        description={pendingConfirm?.description}
        confirmText={pendingConfirm?.confirmText || uiText("移除")}
        destructive
        pending={pending || allowedDeletePending}
        onOpenChange={(open) => {
          if (!open) setPendingConfirm(null)
        }}
        onConfirm={() => pendingConfirm?.onConfirm()}
      />
    </div>
  )
}

type ShareScope = "all" | "custom"

type ShareScopeSelection = {
  scope: ShareScope
  folderIds: string[]
  labelIds: string[]
  includeStarred: boolean
}

function toggleShareScopeId(current: string[], id: string, selected: boolean) {
  return selected ? Array.from(new Set([...current, id])) : current.filter((item) => item !== id)
}

function shareScopeSelectedCount(folderIds: string[], labelIds: string[], includeStarred: boolean) {
  return folderIds.length + labelIds.length + (includeStarred ? 1 : 0)
}

function shareScopeValid(scope: ShareScope, selectedCount: number) {
  return scope === "all" || selectedCount > 0
}

function shareExpirationValid(expiration: string, customExpiresAt: string) {
  return (
    expiration !== "custom" ||
    (!!customExpiresAt && new Date(customExpiresAt).getTime() > Date.now())
  )
}

function useShareScopeSelection() {
  const [scope, setScope] = React.useState<ShareScope>("all")
  const [folderIds, setFolderIds] = React.useState<string[]>([])
  const [labelIds, setLabelIds] = React.useState<string[]>([])
  const [includeStarred, setIncludeStarred] = React.useState(false)
  const selectedCount = shareScopeSelectedCount(folderIds, labelIds, includeStarred)
  const resetSelection = React.useCallback(() => {
    setScope("all")
    setFolderIds([])
    setLabelIds([])
    setIncludeStarred(false)
  }, [])
  const setSelection = React.useCallback((selection: ShareScopeSelection) => {
    setScope(selection.scope)
    setFolderIds(selection.folderIds)
    setLabelIds(selection.labelIds)
    setIncludeStarred(selection.includeStarred)
  }, [])
  const toggleFolder = React.useCallback((id: string, selected: boolean) => {
    setFolderIds((current) => toggleShareScopeId(current, id, selected))
  }, [])
  const toggleLabel = React.useCallback((id: string, selected: boolean) => {
    setLabelIds((current) => toggleShareScopeId(current, id, selected))
  }, [])
  return {
    scope,
    setScope,
    folderIds,
    labelIds,
    includeStarred,
    setIncludeStarred,
    selectedCount,
    resetSelection,
    setSelection,
    toggleFolder,
    toggleLabel,
  }
}

function ShareScopePicker({
  scope,
  onScopeChange,
  folders,
  labels,
  folderIds,
  labelIds,
  includeStarred,
  onFolderToggle,
  onLabelToggle,
  onIncludeStarredChange,
}: {
  scope: ShareScope
  onScopeChange: (scope: ShareScope) => void
  folders: MailFolder[]
  labels: MailLabel[]
  folderIds: string[]
  labelIds: string[]
  includeStarred: boolean
  onFolderToggle: (id: string, selected: boolean) => void
  onLabelToggle: (id: string, selected: boolean) => void
  onIncludeStarredChange: (selected: boolean) => void
}) {
  useUiLanguage()

  const selectedCount = shareScopeSelectedCount(folderIds, labelIds, includeStarred)
  return (
    <div className="space-y-4">
      <div className="flex flex-col items-stretch gap-3 sm:flex-row sm:items-center sm:justify-between">
        <div className="text-sm font-medium">{uiText("共享范围")}</div>
        <div className="grid w-full grid-cols-2 rounded-xl border bg-muted/40 p-1 sm:w-auto">
          <Button
            type="button"
            size="sm"
            variant={scope === "all" ? "default" : "ghost"}
            className="h-8"
            onClick={() => onScopeChange("all")}
          >
            {uiText("全部内容")}
          </Button>
          <Button
            type="button"
            size="sm"
            variant={scope === "custom" ? "default" : "ghost"}
            className="h-8"
            onClick={() => onScopeChange("custom")}
          >
            {uiText("自定义范围")}
          </Button>
        </div>
      </div>
      {scope === "custom" && (
        <div className="grid gap-5 border-l-2 border-brand/25 pl-4 lg:grid-cols-2">
          <div className="space-y-2">
            <div className="text-xs font-medium text-muted-foreground">{uiText("文件夹")}</div>
            <div className="grid gap-2 sm:grid-cols-2">
              {folders.map((folder) => (
                <ScopeCheckbox
                  key={folder.id}
                  label={folderLabel(folder.name)}
                  checked={folderIds.includes(folder.id)}
                  onCheckedChange={(checked) => onFolderToggle(folder.id, checked)}
                />
              ))}
              <ScopeCheckbox
                label={uiText("星标邮件")}
                checked={includeStarred}
                onCheckedChange={onIncludeStarredChange}
              />
            </div>
          </div>
          <div className="space-y-2">
            <div className="text-xs font-medium text-muted-foreground">{uiText("标签")}</div>
            {labels.length === 0 ? (
              <div className="text-sm text-muted-foreground">{uiText("暂无自定义标签")}</div>
            ) : (
              <div className="grid gap-2 sm:grid-cols-2">
                {labels.map((label) => (
                  <ScopeCheckbox
                    key={label.id}
                    label={label.name}
                    checked={labelIds.includes(label.id)}
                    onCheckedChange={(checked) => onLabelToggle(label.id, checked)}
                  />
                ))}
              </div>
            )}
          </div>
        </div>
      )}
      {scope === "custom" && selectedCount === 0 && (
        <div className="text-sm text-destructive">
          {uiText("请至少选择一个文件夹、标签或星标邮件")}
        </div>
      )}
    </div>
  )
}

function MailboxSharingSection({ mailboxes }: { mailboxes: Mailbox[] }) {
  useUiLanguage()

  const qc = useQueryClient()
  const { toast } = useToast()
  const [mailboxId, setMailboxId] = React.useState("")
  const [userQuery, setUserQuery] = React.useState("")
  const debouncedQuery = useDebouncedValue(userQuery.trim(), 300)
  const [selectedUser, setSelectedUser] = React.useState<ShareUser | null>(null)
  const {
    scope,
    setScope,
    folderIds,
    labelIds,
    includeStarred,
    setIncludeStarred,
    selectedCount,
    resetSelection,
    toggleFolder,
    toggleLabel,
  } = useShareScopeSelection()
  const [allowAttachments, setAllowAttachments] = React.useState(true)
  const [expiration, setExpiration] = React.useState<"0" | "7" | "30" | "90" | "custom">("0")
  const [customExpiresAt, setCustomExpiresAt] = React.useState("")
  const [view, setView] = React.useState<"sent" | "received">("sent")
  const [editing, setEditing] = React.useState<MailboxShare | null>(null)
  const [revoking, setRevoking] = React.useState<MailboxShare | null>(null)
  const [leaving, setLeaving] = React.useState<MailboxShare | null>(null)
  const [auditShare, setAuditShare] = React.useState<MailboxShare | null>(null)

  React.useEffect(() => {
    if (!mailboxId || !mailboxes.some((mailbox) => mailbox.id === mailboxId))
      setMailboxId(mailboxes[0]?.id || "")
  }, [mailboxId, mailboxes])
  React.useEffect(() => {
    resetSelection()
  }, [mailboxId, resetSelection])

  const shares = useQuery({ queryKey: ["mailbox-shares"], queryFn: () => api.mailboxShares() })
  const receivedShares = useQuery({
    queryKey: ["mailbox-shares", "received"],
    queryFn: api.receivedMailboxShares,
  })
  const notifications = useQuery({ queryKey: ["notifications"], queryFn: api.notifications })
  const folders = useQuery({
    queryKey: ["share-folders", mailboxId],
    queryFn: () => api.folders(mailboxId),
    enabled: !!mailboxId,
  })
  const labels = useQuery({
    queryKey: ["share-labels", mailboxId],
    queryFn: () => api.labels(mailboxId),
    enabled: !!mailboxId,
  })
  const users = useQuery({
    queryKey: ["share-users", debouncedQuery],
    queryFn: () => api.shareUsers(debouncedQuery),
    enabled: debouncedQuery.length >= 2 && !selectedUser,
  })
  const customExpirationValid = shareExpirationValid(expiration, customExpiresAt)
  const canSubmit =
    !!mailboxId && !!selectedUser && shareScopeValid(scope, selectedCount) && customExpirationValid
  const create = useMutation({
    mutationFn: (payload: MailboxSharePayload) => api.createMailboxShare(payload),
    onSuccess: () => {
      qc.invalidateQueries({ queryKey: ["mailbox-shares"] })
      setSelectedUser(null)
      setUserQuery("")
      resetSelection()
      setAllowAttachments(true)
      setExpiration("0")
      setCustomExpiresAt("")
      toast({ title: uiText("邮箱已共享") })
    },
    onError: (error) =>
      toast({
        title: uiText("共享失败"),
        description: errorMessage(error),
        variant: "destructive",
      }),
  })
  const remove = useMutation({
    mutationFn: api.deleteMailboxShare,
    onSuccess: () => {
      qc.invalidateQueries({ queryKey: ["mailbox-shares"] })
      qc.invalidateQueries({ queryKey: ["mailboxes"] })
      setRevoking(null)
      toast({ title: uiText("共享已撤销") })
    },
    onError: (error) =>
      toast({
        title: uiText("撤销失败"),
        description: errorMessage(error),
        variant: "destructive",
      }),
  })
  const update = useMutation({
    mutationFn: ({ id, payload }: { id: string; payload: MailboxShareUpdatePayload }) =>
      api.updateMailboxShare(id, payload),
    onSuccess: () => {
      qc.invalidateQueries({ queryKey: ["mailbox-shares"] })
      qc.invalidateQueries({ queryKey: ["mailboxes"] })
      setEditing(null)
      toast({ title: uiText("共享设置已更新") })
    },
    onError: (error) =>
      toast({
        title: uiText("更新失败"),
        description: errorMessage(error),
        variant: "destructive",
      }),
  })
  const leave = useMutation({
    mutationFn: api.leaveMailboxShare,
    onSuccess: () => {
      qc.invalidateQueries({ queryKey: ["mailbox-shares"] })
      qc.invalidateQueries({ queryKey: ["mailboxes"] })
      qc.invalidateQueries({ queryKey: ["notifications"] })
      setLeaving(null)
      toast({ title: uiText("已退出邮箱共享") })
    },
    onError: (error) =>
      toast({
        title: uiText("退出失败"),
        description: errorMessage(error),
        variant: "destructive",
      }),
  })
  const readNotification = useMutation({
    mutationFn: api.readNotification,
    onSuccess: () => qc.invalidateQueries({ queryKey: ["notifications"] }),
    onError: (error) =>
      toast({
        title: uiText("操作失败"),
        description: errorMessage(error),
        variant: "destructive",
      }),
  })
  function submit() {
    if (!canSubmit || !selectedUser) return
    const expiry =
      expiration === "custom"
        ? { expiresAt: new Date(customExpiresAt).toISOString() }
        : { expiresInDays: Number(expiration) as 0 | 7 | 30 | 90 }
    create.mutate({
      mailboxId,
      sharedWithUserId: selectedUser.id,
      scope,
      folderIds,
      labelIds,
      includeStarred,
      allowAttachments,
      ...expiry,
    })
  }
  const displayedShares =
    view === "sent" ? shares.data?.items || [] : receivedShares.data?.items || []
  const unreadNotifications = (notifications.data?.items || []).filter((item) => !item.readAt)

  return (
    <div className="space-y-6">
      <Card className="overflow-hidden">
        <CardHeader>
          <div className="flex items-center gap-3">
            <div className="grid h-9 w-9 shrink-0 place-items-center rounded-lg bg-brand-soft text-brand-strong">
              <UserPlus className="h-4 w-4" />
            </div>
            <div className="min-w-0">
              <CardTitle>{uiText("创建只读共享")}</CardTitle>
              <p className="text-sm text-muted-foreground">{uiText("只读访问")}</p>
            </div>
          </div>
        </CardHeader>
        <CardContent className="space-y-5">
          <div className="grid gap-4 lg:grid-cols-[minmax(0,1fr)_minmax(0,1.2fr)_12rem]">
            <Field label={uiText("共享邮箱")}>
              <Select value={mailboxId} onValueChange={setMailboxId}>
                <SelectTrigger>
                  <SelectValue placeholder={uiText("选择邮箱")} />
                </SelectTrigger>
                <SelectContent>
                  {mailboxes.map((mailbox) => (
                    <SelectItem key={mailbox.id} value={mailbox.id}>
                      {mailbox.address}
                    </SelectItem>
                  ))}
                </SelectContent>
              </Select>
            </Field>
            <Field label={uiText("站内用户")}>
              <div className="relative">
                <Search className="pointer-events-none absolute left-3 top-2.5 h-4 w-4 text-muted-foreground" />
                <Input
                  value={userQuery}
                  onChange={(event) => {
                    setUserQuery(event.target.value)
                    setSelectedUser(null)
                  }}
                  placeholder={uiText("搜索用户名或邮箱")}
                  className="pl-9"
                />
                {!selectedUser && debouncedQuery.length >= 2 && (
                  <div className="ui-popover-enter absolute z-20 mt-1 max-h-56 w-full overflow-auto rounded-xl border border-border/70 bg-popover p-1 shadow-[var(--overlay-shadow)]">
                    {users.isFetching && (
                      <div className="px-3 py-2 text-sm text-muted-foreground">
                        {uiText("搜索中...")}
                      </div>
                    )}
                    {!users.isFetching && (users.data?.items || []).length === 0 && (
                      <div className="px-3 py-2 text-sm text-muted-foreground">
                        {uiText("未找到可共享用户")}
                      </div>
                    )}
                    {(users.data?.items || []).map((item) => (
                      <Button
                        key={item.id}
                        type="button"
                        variant="ghost"
                        className="h-auto w-full justify-start gap-3 rounded-lg px-3 py-2 text-left"
                        onClick={() => {
                          setSelectedUser(item)
                          setUserQuery(item.email)
                        }}
                      >
                        <Avatar className="h-8 w-8">
                          <AvatarFallback>
                            {Array.from(item.displayName || item.email)[0]?.toUpperCase()}
                          </AvatarFallback>
                        </Avatar>
                        <span className="min-w-0">
                          <span className="block truncate text-sm font-medium">
                            {item.displayName || item.email}
                          </span>
                          <span className="block truncate text-xs text-muted-foreground">
                            {item.email}
                          </span>
                        </span>
                      </Button>
                    ))}
                  </div>
                )}
              </div>
            </Field>
            <Field label={uiText("有效期")}>
              <Select
                value={expiration}
                onValueChange={(value) =>
                  setExpiration(value as "0" | "7" | "30" | "90" | "custom")
                }
              >
                <SelectTrigger>
                  <SelectValue />
                </SelectTrigger>
                <SelectContent>
                  <SelectItem value="0">{uiText("永不过期")}</SelectItem>
                  <SelectItem value="7">{uiText("7 天")}</SelectItem>
                  <SelectItem value="30">{uiText("30 天")}</SelectItem>
                  <SelectItem value="90">{uiText("90 天")}</SelectItem>
                  <SelectItem value="custom">{uiText("自定义时间")}</SelectItem>
                </SelectContent>
              </Select>
            </Field>
          </div>

          {expiration === "custom" && (
            <Field label={uiText("自定义到期时间")}>
              <Input
                type="datetime-local"
                value={customExpiresAt}
                min={dateTimeLocalValue(new Date(Date.now() + 60_000))}
                onChange={(event) => setCustomExpiresAt(event.target.value)}
              />
              {!customExpirationValid && (
                <div className="text-xs text-destructive">{uiText("到期时间必须晚于当前时间")}</div>
              )}
            </Field>
          )}

          <Separator />
          <ShareScopePicker
            scope={scope}
            onScopeChange={setScope}
            folders={folders.data?.items || []}
            labels={labels.data?.items || []}
            folderIds={folderIds}
            labelIds={labelIds}
            includeStarred={includeStarred}
            onFolderToggle={toggleFolder}
            onLabelToggle={toggleLabel}
            onIncludeStarredChange={setIncludeStarred}
          />
          <div className="flex items-center justify-between gap-4 border-t pt-4">
            <div>
              <div className="text-sm font-medium">{uiText("允许下载附件")}</div>
              <div className="text-xs text-muted-foreground">
                {uiText("关闭后仍可阅读邮件正文，但附件下载入口不可用")}
              </div>
            </div>
            <Switch checked={allowAttachments} onCheckedChange={setAllowAttachments} />
          </div>
          <div className="flex justify-end">
            <Button type="button" onClick={submit} disabled={!canSubmit || create.isPending}>
              <Share2 className="h-4 w-4" />
              {create.isPending ? uiText("共享中...") : uiText("创建共享")}
            </Button>
          </div>
        </CardContent>
      </Card>

      {unreadNotifications.length > 0 && (
        <section className="space-y-2 border-y py-4">
          <div className="flex items-center gap-2 text-sm font-semibold">
            <Bell className="h-4 w-4" />
            {uiText("共享通知")}
            <Badge variant="secondary">{uiText("{0}", [unreadNotifications.length])}</Badge>
          </div>
          {unreadNotifications.slice(0, 3).map((item: UserNotification) => (
            <Button
              key={item.id}
              type="button"
              variant="ghost"
              className="h-auto w-full items-start justify-between gap-4 px-3 py-2 text-left font-normal"
              onClick={() => readNotification.mutate(item.id)}
            >
              <span className="min-w-0">
                <span className="block text-sm font-medium">{item.title}</span>
                <span className="block truncate text-xs text-muted-foreground">{item.body}</span>
              </span>
              <span className="shrink-0 text-xs text-muted-foreground">
                {new Date(item.createdAt).toLocaleString(getInitialLanguage())}
              </span>
            </Button>
          ))}
        </section>
      )}

      <section className="space-y-3">
        <div className="flex flex-wrap items-center justify-between gap-3">
          <div className="flex items-center gap-2 font-semibold">
            <Users className="h-4 w-4" />
            {uiText("共享记录")}
          </div>
          <div className="grid grid-cols-2 rounded-xl border bg-muted/40 p-1">
            <Button
              type="button"
              size="sm"
              variant={view === "sent" ? "default" : "ghost"}
              className="h-8"
              onClick={() => setView("sent")}
            >
              {uiText("我发起的")}
            </Button>
            <Button
              type="button"
              size="sm"
              variant={view === "received" ? "default" : "ghost"}
              className="h-8"
              onClick={() => setView("received")}
            >
              {uiText("共享给我")}
            </Button>
          </div>
        </div>
        {(view === "sent" ? shares.isLoading : receivedShares.isLoading) ? (
          <div className="py-12 text-center text-sm text-muted-foreground">
            {uiText("加载中...")}
          </div>
        ) : displayedShares.length === 0 ? (
          <div className="grid min-h-56 place-items-center border-y py-10 text-center">
            <div>
              <Share2 className="mx-auto h-9 w-9 text-muted-foreground" />
              <div className="mt-3 text-sm font-medium">{uiText("暂无共享记录")}</div>
            </div>
          </div>
        ) : (
          <div className="grid gap-3 lg:grid-cols-2">
            {displayedShares.map((share) => (
              <div
                key={share.id}
                className="flex min-w-0 items-start gap-3 rounded-lg bg-muted/40 p-4"
              >
                <Avatar className="h-10 w-10 shrink-0">
                  <AvatarFallback>
                    {Array.from(
                      view === "sent"
                        ? share.sharedWithName || share.sharedWithEmail
                        : share.ownerName || share.ownerEmail
                    )[0]?.toUpperCase()}
                  </AvatarFallback>
                </Avatar>
                <div className="min-w-0 flex-1 space-y-2">
                  <div>
                    <div className="truncate text-sm font-medium">
                      {view === "sent"
                        ? share.sharedWithName || share.sharedWithEmail
                        : share.ownerName || share.ownerEmail}
                    </div>
                    <div className="truncate text-xs text-muted-foreground">
                      {view === "sent" ? share.sharedWithEmail : share.ownerEmail}
                    </div>
                  </div>
                  <div className="flex flex-wrap gap-1.5">
                    <Badge variant="outline" className="max-w-full" title={share.mailboxAddress}>
                      <span className="truncate">{share.mailboxAddress}</span>
                    </Badge>
                    <span className="shrink-0">
                      <ShareStatusBadge status={share.status} />
                    </span>
                    <Badge variant="secondary" className="max-w-full break-all">
                      {share.scope === "all" ? uiText("全部内容") : shareScopeText(share)}
                    </Badge>
                    <Badge variant="outline" className="shrink-0">
                      {share.allowAttachments ? uiText("可下载附件") : uiText("仅正文")}
                    </Badge>
                  </div>
                  {share.scope === "custom" && (
                    <div className="min-w-0 break-words text-xs text-muted-foreground">
                      {shareScopeNames(share)}
                    </div>
                  )}
                  <div className="flex flex-wrap gap-x-4 gap-y-1 text-xs text-muted-foreground">
                    <span className="flex items-center gap-1.5">
                      <Clock3 className="h-3.5 w-3.5" />
                      {share.expiresAt
                        ? uiText("{0} 到期", [
                            new Date(share.expiresAt).toLocaleString(getInitialLanguage()),
                          ])
                        : uiText("永不过期")}
                    </span>
                    {share.lastAccessedAt && (
                      <span>
                        {uiText("最后访问 {0}", [
                          new Date(share.lastAccessedAt).toLocaleString(getInitialLanguage()),
                        ])}
                      </span>
                    )}
                  </div>
                </div>
                <div className="flex shrink-0 items-center gap-1">
                  {view === "sent" ? (
                    <>
                      <Button
                        type="button"
                        variant="ghost"
                        size="icon"
                        className="h-8 w-8 text-muted-foreground"
                        title={uiText("查看审计")}
                        onClick={() => setAuditShare(share)}
                      >
                        <History className="h-4 w-4" />
                      </Button>
                      <Button
                        type="button"
                        variant="ghost"
                        size="icon"
                        className="h-8 w-8 text-muted-foreground"
                        title={
                          share.status === "active" || share.status === "expiring"
                            ? uiText("编辑共享")
                            : uiText("续期或恢复")
                        }
                        onClick={() => setEditing(share)}
                      >
                        {share.status === "active" || share.status === "expiring" ? (
                          <PencilLine className="h-4 w-4" />
                        ) : (
                          <CalendarClock className="h-4 w-4" />
                        )}
                      </Button>
                      {share.status !== "revoked" && share.status !== "left" && (
                        <Button
                          type="button"
                          variant="ghost"
                          size="icon"
                          className="h-8 w-8 text-muted-foreground hover:text-destructive"
                          title={uiText("撤销共享")}
                          onClick={() => setRevoking(share)}
                        >
                          <Trash2 className="h-4 w-4" />
                        </Button>
                      )}
                    </>
                  ) : (
                    (share.status === "active" || share.status === "expiring") && (
                      <Button
                        type="button"
                        variant="ghost"
                        size="icon"
                        className="h-8 w-8 text-muted-foreground hover:text-destructive"
                        title={uiText("退出共享")}
                        onClick={() => setLeaving(share)}
                      >
                        <LogOut className="h-4 w-4" />
                      </Button>
                    )
                  )}
                </div>
              </div>
            ))}
          </div>
        )}
      </section>
      <MailboxShareEditDialog
        share={editing}
        open={!!editing}
        pending={update.isPending}
        onOpenChange={(open) => {
          if (!open) setEditing(null)
        }}
        onSave={(payload) => {
          if (editing) update.mutate({ id: editing.id, payload })
        }}
      />
      <MailboxShareAuditDialog
        share={auditShare}
        open={!!auditShare}
        onOpenChange={(open) => {
          if (!open) setAuditShare(null)
        }}
      />
      <ConfirmDialog
        open={!!revoking}
        title={uiText("撤销邮箱共享？")}
        description={
          revoking
            ? uiText("{0} 将立即失去 {1} 的只读访问权限。", [
                revoking.sharedWithEmail,
                revoking.mailboxAddress,
              ])
            : undefined
        }
        confirmText={uiText("撤销共享")}
        destructive
        pending={remove.isPending}
        onOpenChange={(open) => {
          if (!open) setRevoking(null)
        }}
        onConfirm={() => {
          if (revoking) remove.mutate(revoking.id)
        }}
      />
      <ConfirmDialog
        open={!!leaving}
        title={uiText("退出邮箱共享？")}
        description={
          leaving ? uiText("退出后，你将无法继续读取 {0}。", [leaving.mailboxAddress]) : undefined
        }
        confirmText={uiText("退出共享")}
        destructive
        pending={leave.isPending}
        onOpenChange={(open) => {
          if (!open) setLeaving(null)
        }}
        onConfirm={() => {
          if (leaving) leave.mutate(leaving.id)
        }}
      />
    </div>
  )
}

function MailboxShareEditDialog({
  share,
  open,
  pending,
  onOpenChange,
  onSave,
}: {
  share: MailboxShare | null
  open: boolean
  pending: boolean
  onOpenChange: (open: boolean) => void
  onSave: (payload: MailboxShareUpdatePayload) => void
}) {
  useUiLanguage()

  const {
    scope,
    setScope,
    folderIds,
    labelIds,
    includeStarred,
    setIncludeStarred,
    selectedCount,
    setSelection,
    toggleFolder,
    toggleLabel,
  } = useShareScopeSelection()
  const [allowAttachments, setAllowAttachments] = React.useState(true)
  const [expiration, setExpiration] = React.useState<"keep" | "0" | "7" | "30" | "90" | "custom">(
    "0"
  )
  const [customExpiresAt, setCustomExpiresAt] = React.useState("")
  const folders = useQuery({
    queryKey: ["share-edit-folders", share?.mailboxId],
    queryFn: () => api.folders(share?.mailboxId || ""),
    enabled: open && !!share?.mailboxId,
  })
  const labels = useQuery({
    queryKey: ["share-edit-labels", share?.mailboxId],
    queryFn: () => api.labels(share?.mailboxId || ""),
    enabled: open && !!share?.mailboxId,
  })

  React.useEffect(() => {
    if (!share) return
    setSelection(share)
    setAllowAttachments(share.allowAttachments)
    // 已过期 / 已撤销 / 已退出的共享不能默认「保持当前」：后端会拒绝这个组合，
    // 默认给一个明确的重新有效期，避免用户点了保存才发现没续上。
    const expired = !!share.expiresAt && new Date(share.expiresAt).getTime() <= Date.now()
    setExpiration(
      expired || share.status === "revoked" || share.status === "left"
        ? "7"
        : share.expiresAt
          ? "keep"
          : "0"
    )
    setCustomExpiresAt(share.expiresAt ? dateTimeLocalValue(new Date(share.expiresAt)) : "")
  }, [share, setSelection])

  const customExpirationValid = shareExpirationValid(expiration, customExpiresAt)
  const canSave = !!share && shareScopeValid(scope, selectedCount) && customExpirationValid
  function save() {
    if (!canSave) return
    const payload: MailboxShareUpdatePayload = {
      scope,
      folderIds,
      labelIds,
      includeStarred,
      allowAttachments,
      version: share.version,
    }
    if (expiration === "custom") payload.expiresAt = new Date(customExpiresAt).toISOString()
    else if (expiration !== "keep") payload.expiresInDays = Number(expiration) as 0 | 7 | 30 | 90
    onSave(payload)
  }

  const shareNeedsRenewal =
    !!share &&
    ((!!share.expiresAt && new Date(share.expiresAt).getTime() <= Date.now()) ||
      share.status === "revoked" ||
      share.status === "left")

  return (
    <Dialog open={open} onOpenChange={onOpenChange}>
      <DialogContent className="max-h-[90vh] overflow-y-auto sm:max-w-2xl">
        <DialogHeader>
          <DialogTitle>{uiText("编辑邮箱共享")}</DialogTitle>
        </DialogHeader>
        {share && (
          <>
            <div className="grid gap-3 border-y py-4 sm:grid-cols-2">
              <div className="min-w-0">
                <div className="text-xs text-muted-foreground">{uiText("共享邮箱")}</div>
                <div className="truncate text-sm font-medium">{share.mailboxAddress}</div>
              </div>
              <div className="min-w-0">
                <div className="text-xs text-muted-foreground">{uiText("共享给")}</div>
                <div className="truncate text-sm font-medium">
                  {share.sharedWithName || share.sharedWithEmail}
                </div>
                <div className="truncate text-xs text-muted-foreground">
                  {share.sharedWithEmail}
                </div>
              </div>
            </div>
            <Field label={uiText("有效期")}>
              <Select
                value={expiration}
                onValueChange={(value) =>
                  setExpiration(value as "keep" | "0" | "7" | "30" | "90" | "custom")
                }
              >
                <SelectTrigger>
                  <SelectValue />
                </SelectTrigger>
                <SelectContent>
                  {share.expiresAt && !shareNeedsRenewal && (
                    <SelectItem value="keep">
                      {uiText("保持当前（{0} 到期）", [
                        new Date(share.expiresAt).toLocaleDateString(getInitialLanguage()),
                      ])}
                    </SelectItem>
                  )}
                  <SelectItem value="0">{uiText("永不过期")}</SelectItem>
                  <SelectItem value="7">{uiText("重新设置为 7 天")}</SelectItem>
                  <SelectItem value="30">{uiText("重新设置为 30 天")}</SelectItem>
                  <SelectItem value="90">{uiText("重新设置为 90 天")}</SelectItem>
                  <SelectItem value="custom">{uiText("自定义时间")}</SelectItem>
                </SelectContent>
              </Select>
              {shareNeedsRenewal && (
                <div className="text-xs text-muted-foreground">
                  {uiText("该共享已过期或被撤销，需要选择新的有效期才能恢复。")}
                </div>
              )}
            </Field>
            {expiration === "custom" && (
              <Field label={uiText("自定义到期时间")}>
                <Input
                  type="datetime-local"
                  value={customExpiresAt}
                  min={dateTimeLocalValue(new Date(Date.now() + 60_000))}
                  onChange={(event) => setCustomExpiresAt(event.target.value)}
                />
                {!customExpirationValid && (
                  <div className="text-xs text-destructive">
                    {uiText("到期时间必须晚于当前时间")}
                  </div>
                )}
              </Field>
            )}
            <ShareScopePicker
              scope={scope}
              onScopeChange={setScope}
              folders={folders.data?.items || []}
              labels={labels.data?.items || []}
              folderIds={folderIds}
              labelIds={labelIds}
              includeStarred={includeStarred}
              onFolderToggle={toggleFolder}
              onLabelToggle={toggleLabel}
              onIncludeStarredChange={setIncludeStarred}
            />
            <div className="flex items-center justify-between gap-4 border-t pt-4">
              <div>
                <div className="text-sm font-medium">{uiText("允许下载附件")}</div>
                <div className="text-xs text-muted-foreground">
                  {uiText("关闭后接收人只能阅读正文")}
                </div>
              </div>
              <Switch checked={allowAttachments} onCheckedChange={setAllowAttachments} />
            </div>
          </>
        )}
        <DialogFooter>
          <Button
            type="button"
            variant="outline"
            onClick={() => onOpenChange(false)}
            disabled={pending}
          >
            {uiText("取消")}
          </Button>
          <Button type="button" onClick={save} disabled={!canSave || pending}>
            {pending ? uiText("保存中...") : uiText("保存更改")}
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  )
}

function MailboxShareAuditDialog({
  share,
  open,
  onOpenChange,
}: {
  share: MailboxShare | null
  open: boolean
  onOpenChange: (open: boolean) => void
}) {
  useUiLanguage()

  const audit = useQuery({
    queryKey: ["mailbox-share-audit", share?.id],
    queryFn: () => api.mailboxShareAudit(share?.id || ""),
    enabled: open && !!share,
  })
  const labels: Record<MailboxShareAuditEvent["event"], string> = {
    created: "创建共享",
    updated: "更新权限",
    renewed: "续期或恢复",
    revoked: "撤销共享",
    left: "接收人退出",
    accessed: "访问邮箱",
  }
  return (
    <Dialog open={open} onOpenChange={onOpenChange}>
      <DialogContent className="sm:max-w-lg">
        <DialogHeader>
          <DialogTitle>{uiText("共享审计")}</DialogTitle>
        </DialogHeader>
        {share && (
          <div className="min-w-0 break-all text-sm text-muted-foreground">
            {share.mailboxAddress} · {share.sharedWithEmail}
          </div>
        )}
        <div className="max-h-[55vh] space-y-1 overflow-y-auto border-y py-3">
          {audit.isLoading ? (
            <div className="py-8 text-center text-sm text-muted-foreground">
              {uiText("加载中...")}
            </div>
          ) : (audit.data?.items || []).length === 0 ? (
            <div className="py-8 text-center text-sm text-muted-foreground">
              {uiText("暂无审计记录")}
            </div>
          ) : (
            (audit.data?.items || []).map((item) => (
              <div
                key={item.id}
                className="grid grid-cols-[0.5rem_minmax(0,1fr)_auto] items-start gap-3 px-2 py-2"
              >
                <span className="mt-1.5 h-2 w-2 rounded-full bg-brand" />
                <span className="min-w-0">
                  <span className="block break-words text-sm font-medium">
                    {uiText(labels[item.event])}
                  </span>
                  <span
                    className="block truncate text-xs text-muted-foreground"
                    title={item.actorEmail}
                  >
                    {item.actorEmail}
                  </span>
                </span>
                <span className="shrink-0 text-xs text-muted-foreground">
                  {new Date(item.createdAt).toLocaleString(getInitialLanguage())}
                </span>
              </div>
            ))
          )}
        </div>
        <DialogFooter>
          <Button type="button" variant="outline" onClick={() => onOpenChange(false)}>
            {uiText("关闭")}
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  )
}

function ShareStatusBadge({ status }: { status: MailboxShare["status"] }) {
  useUiLanguage()

  const labels: Record<MailboxShare["status"], string> = {
    active: "生效中",
    expiring: "即将到期",
    expired: "已过期",
    revoked: "已撤销",
    left: "对方已退出",
  }
  return (
    <StatusBadge
      tone={
        status === "expired" || status === "revoked"
          ? "danger"
          : status === "active"
            ? "success"
            : status === "expiring"
              ? "warning"
              : "muted"
      }
    >
      {uiText(labels[status])}
    </StatusBadge>
  )
}

function shareScopeText(share: MailboxShare) {
  return uiText("{0} 项", [
    share.folderIds.length + share.labelIds.length + (share.includeStarred ? 1 : 0),
  ])
}

function shareScopeNames(share: MailboxShare) {
  const names = [
    ...share.folderNames.map(folderLabel),
    ...share.labelNames,
    ...(share.includeStarred ? [uiText("星标邮件")] : []),
  ]
  return names.length > 0 ? names.join(uiText("、")) : uiText("未选择范围")
}

function dateTimeLocalValue(date: Date) {
  const offset = date.getTimezoneOffset() * 60_000
  return new Date(date.getTime() - offset).toISOString().slice(0, 16)
}

function ScopeCheckbox({
  label,
  checked,
  onCheckedChange,
}: {
  label: string
  checked: boolean
  onCheckedChange: (checked: boolean) => void
}) {
  useUiLanguage()

  return (
    <label className="flex min-w-0 cursor-pointer items-center gap-2 rounded-lg border border-border/70 px-3 py-2 text-sm hover:bg-accent">
      <Checkbox checked={checked} onCheckedChange={(value) => onCheckedChange(value === true)} />
      <span className="truncate">{label}</span>
    </label>
  )
}

function StatsSection({
  stats,
  mailbox,
  mailboxes,
  onMailboxChange,
  loading,
  failed,
  onRefresh,
  canCleanup,
  cleanupPending,
  onCleanup,
}: {
  stats?: MailStats
  mailbox?: Mailbox
  mailboxes: Mailbox[]
  onMailboxChange: (id: string) => void
  loading: boolean
  failed: boolean
  onRefresh: () => Promise<unknown>
  canCleanup: boolean
  cleanupPending: boolean
  onCleanup: (target: "empty-trash" | "empty-spam" | "archive-read-inbox") => void
}) {
  useUiLanguage()

  const [refreshing, setRefreshing] = React.useState(false)
  async function refresh() {
    if (refreshing) return
    setRefreshing(true)
    try {
      await Promise.all([onRefresh(), new Promise((resolve) => window.setTimeout(resolve, 500))])
    } finally {
      setRefreshing(false)
    }
  }
  return (
    <div className="space-y-6" data-blue-mail-i18n-ignore>
      <div className="flex items-center gap-2">
        <Select
          value={mailbox?.id || ""}
          onValueChange={onMailboxChange}
          disabled={mailboxes.length === 0}
        >
          <SelectTrigger
            className="min-w-0 flex-1 sm:w-72 sm:flex-none"
            aria-label={uiText("选择邮箱")}
          >
            <SelectValue placeholder={uiText("未选择邮箱")} />
          </SelectTrigger>
          <SelectContent data-blue-mail-i18n-ignore>
            {mailboxes.map((item) => (
              <SelectItem key={item.id} value={item.id}>
                {item.address}
              </SelectItem>
            ))}
          </SelectContent>
        </Select>
        <Button
          variant="outline"
          className="ml-auto shrink-0"
          onClick={() => void refresh()}
          disabled={refreshing || !mailbox}
        >
          <RefreshCcw className={cn("h-4 w-4", refreshing && "animate-spin")} />
          {refreshing ? uiText("刷新中...") : uiText("刷新")}
        </Button>
      </div>
      {!mailbox ? (
        <EmptyState text={uiText("请先选择一个本地邮箱")} />
      ) : failed ? (
        <div
          role="alert"
          className="rounded-lg border border-destructive/30 p-6 text-sm text-destructive"
        >
          {uiText("统计加载失败，请刷新重试")}
        </div>
      ) : loading || !stats ? (
        <div
          role="status"
          className="rounded-lg bg-muted/30 p-12 text-center text-sm text-muted-foreground"
        >
          {uiText("正在加载统计数据...")}
        </div>
      ) : (
        <>
          {stats.totalMessages > 0 && <StatsSummary stats={stats} />}
          <MailStatistics stats={stats} folderLabel={folderLabel} />
          {canCleanup && (
            <CleanupSection
              mailbox={mailbox}
              stats={stats}
              showStats={false}
              pending={cleanupPending}
              onCleanup={onCleanup}
            />
          )}
        </>
      )}
    </div>
  )
}

// 后台管理入口：放在「数据统计」下面，只有拿得到 /admin 权限的人才显示。
function AdminConsoleCard() {
  const me = useMe()
  const navigate = useNavigate()
  useUiLanguage()

  if (!me.data?.user || !hasAdminAccess(me.data.user)) return null
  return (
    <Card>
      <CardHeader className="flex flex-row items-center justify-between gap-3 space-y-0">
        <div>
          <CardTitle className="flex items-center gap-2">
            <Settings className="h-4 w-4" />
            {uiText("后台管理")}
          </CardTitle>
          <p className="mt-1 text-sm text-muted-foreground">
            {uiText("域名、邮箱账号、权限组、黑白名单、投递与系统设置都在这里。")}
          </p>
        </div>
        <Button variant="outline" onClick={() => navigate("/admin")}>
          {uiText("进入后台")}
        </Button>
      </CardHeader>
    </Card>
  )
}

function StatsSummary({ stats }: { stats?: Partial<MailStats> }) {
  useUiLanguage()

  // 只放「别处没有」的指标：未读在「阅读状态」卡、附件与容量在「存储用量」卡，
  // 这里再列一遍就是同一屏里同一数字出现两次。概览页轻量 summary 不含 autoSpamCount 时展示未读。
  const hasSpamCount = typeof stats?.autoSpamCount === "number"
  const cards: { id: string; label: string; value: number }[] = [
    { id: "total", label: "总邮件", value: stats?.totalMessages || 0 },
    { id: "starred", label: "星标", value: stats?.starredMessages || 0 },
    hasSpamCount
      ? { id: "spam", label: "垃圾判定", value: stats?.autoSpamCount || 0 }
      : { id: "unread", label: "未读邮件", value: stats?.unreadMessages || 0 },
  ]
  return (
    <Card>
      <CardContent className="grid grid-cols-3 gap-4 p-4">
        {cards.map((c) => (
          <div
            key={c.id}
            className="min-w-0 border-l border-border/60 pl-4 first:border-l-0 first:pl-0"
          >
            <div className="text-xs text-muted-foreground">{uiText(c.label)}</div>
            <div className="mt-1 break-all text-lg font-semibold tabular-nums tracking-tight">
              {new Intl.NumberFormat("zh-CN").format(c.value)}
            </div>
          </div>
        ))}
      </CardContent>
    </Card>
  )
}

function CleanupButton({
  icon,
  title,
  detail,
  danger,
  disabled,
  onClick,
}: {
  icon: React.ReactNode
  title: string
  detail?: string
  danger?: boolean
  disabled: boolean
  onClick: () => void
}) {
  useUiLanguage()

  return (
    <Button
      variant="outline"
      className={cn(
        "h-auto items-start justify-start gap-3 p-4 text-left font-normal shadow-none",
        danger
          ? "border-destructive/25 bg-destructive/5 hover:border-destructive/40 hover:bg-destructive/10"
          : "border-border/70 bg-muted/20 hover:border-border hover:bg-muted/40"
      )}
      disabled={disabled}
      onClick={onClick}
    >
      <div
        className={cn(
          "mt-0.5 rounded-lg p-2",
          danger ? "bg-destructive/10 text-destructive" : "bg-muted text-muted-foreground"
        )}
      >
        {icon}
      </div>
      <div className="min-w-0">
        <div className={cn("text-sm font-medium", danger && "text-destructive")}>
          {uiText(title)}
        </div>
        {detail && <div className="mt-0.5 text-xs font-normal text-muted-foreground">{detail}</div>}
      </div>
    </Button>
  )
}
function MailboxSelect({
  value,
  mailboxes,
  onChange,
}: {
  value: string
  mailboxes: Mailbox[]
  onChange: (value: string) => void
}) {
  useUiLanguage()

  return (
    <Select value={value} onValueChange={onChange}>
      <SelectTrigger>
        <SelectValue />
      </SelectTrigger>
      <SelectContent>
        <SelectItem value="all">{uiText("全部邮箱")}</SelectItem>
        {mailboxes.map((m) => (
          <SelectItem key={m.id} value={m.id}>
            {m.address}
          </SelectItem>
        ))}
      </SelectContent>
    </Select>
  )
}
function Field({ label, children }: { label: string; children: React.ReactNode }) {
  useUiLanguage()
  const generatedId = React.useId()
  // 把 id 注入唯一的子输入框，让 <Label htmlFor> 建立可访问名称；子元素自带 id 时沿用。
  const child = React.isValidElement<{ id?: string }>(children) ? children : null
  const id = child?.props.id || generatedId

  return (
    <div className="space-y-2">
      <Label htmlFor={child ? id : undefined}>{uiText(label)}</Label>
      {child ? React.cloneElement(child, { id }) : children}
    </div>
  )
}
function EmptyState({ text }: { text: string }) {
  useUiLanguage()

  return (
    <div className="rounded-xl border border-dashed border-border/80 bg-muted/20 p-8 text-center text-sm text-muted-foreground">
      {uiText(text)}
    </div>
  )
}
function folderLabel(folder: string) {
  const labels: Record<string, string> = {
    Inbox: "收件箱",
    Sent: "已发送",
    Drafts: "草稿箱",
    Archive: "归档",
    Spam: "垃圾邮件",
    Trash: "回收站",
  }
  return labels[folder] ? uiText(labels[folder]) : folder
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
