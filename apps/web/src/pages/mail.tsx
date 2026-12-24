import {
  uiMessage,
  type UiText,
  uiText,
  useLanguage as useUiLanguage,
  Language,
  useLanguage,
} from "@/lib/language"
import { deliveryErrorMessage, errorMessage } from "@/lib/ui-errors"
import { copyToClipboard } from "@/lib/clipboard"

import * as React from "react"
import {
  type InfiniteData,
  useInfiniteQuery,
  useMutation,
  useQuery,
  useQueryClient,
} from "@tanstack/react-query"
import { useNavigate, useSearchParams } from "react-router-dom"
import type { PanelImperativeHandle } from "react-resizable-panels"
import {
  Archive,
  ArchiveRestore,
  Ban,
  Check,
  ChevronDown,
  ChevronLeft,
  ChevronRight,
  ChevronsUpDown,
  Clock3,
  Copy,
  Forward,
  History,
  Inbox,
  Mail,
  MailCheck,
  MailOpen,
  Moon,
  PanelLeftClose,
  PanelLeftOpen,
  Pencil,
  PencilLine,
  Plus,
  RefreshCcw,
  Reply,
  ReplyAll,
  RotateCcw,
  Search,
  Send,
  Settings,
  ShieldCheck,
  SlidersHorizontal,
  Star,
  Sun,
  Tag,
  Trash2,
  TriangleAlert,
  X,
} from "lucide-react"
import {
  api,
  ExternalImapAccount,
  ListResponse,
  Mailbox,
  MailFolder,
  MailLabel,
  MailMessage,
  ScheduledSend,
  SendQueueItem,
  SendQueueAuditEvent,
  SendQueueStatus,
} from "@/lib/api"
import { cn, formatBytes, formatDateTime, labelColorForIndex } from "@/lib/utils"
import { useMinSpin } from "@/lib/use-min-spin"
import { applyTheme, getInitialTheme } from "@/lib/theme"
import { useDisplayMode } from "@/lib/display-mode"
import { SELECTED_MAILBOX_STORAGE_KEY } from "@/lib/mail-storage"
import {
  getSidebarWidth,
  saveSidebarWidth,
  SIDEBAR_MAX_WIDTH,
  SIDEBAR_MIN_WIDTH,
} from "@/lib/sidebar-width"

import { Button } from "@/components/ui/button"
import { Input } from "@/components/ui/input"
import { Badge } from "@/components/ui/badge"
import { Checkbox } from "@/components/ui/checkbox"
import {
  Dialog,
  DialogContent,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from "@/components/ui/dialog"
import { Sheet, SheetContent, SheetTitle, SheetTrigger } from "@/components/ui/sheet"
import { Label } from "@/components/ui/label"
import {
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuItem,
  DropdownMenuLabel,
  DropdownMenuSeparator,
  DropdownMenuTrigger,
} from "@/components/ui/dropdown-menu"
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from "@/components/ui/select"
import { ScrollArea } from "@/components/ui/scroll-area"
import { Skeleton } from "@/components/ui/skeleton"
import { UserAvatar } from "@/components/user-avatar"
import { ResizableHandle, ResizablePanel, ResizablePanelGroup } from "@/components/ui/resizable"
import { ConfirmDialog } from "@/components/confirm-dialog"
import { quotedComposerValue, quotedHtmlComposerValue, withPrefix } from "@/components/mail-content"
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
import { MailAttachment } from "@/components/mail-attachment"
import { useMe } from "@/hooks/use-me"
import { useIsMobile } from "@/hooks/use-mobile"
import { useDebouncedValue } from "@/lib/use-debounced-value"

const MAX_SEARCH_QUERY_LENGTH = 256
import { MESSAGE_DETAIL_QUERY_KEY, MESSAGE_THREAD_QUERY_KEY } from "@/lib/query-cache"
import {
  attachmentHref,
  cleanAccountName,
  extractAddress,
  firstRecipientOutsideSelf,
  isArchiveFolder,
  isSpamFolder,
  isTrashFolder,
  labelDotColor,
  replySelfAddresses,
  senderAddress,
  senderDisplayName,
  senderTitle,
} from "@/lib/mail-format"
import {
  externalActionAllowed,
  externalBulkFolderName,
  externalMirrorRole,
  externalMoveTargetAllowed,
  externalRoleSet,
} from "@/lib/external-organize"
import { clampPageIndex } from "@/lib/mail-pagination"
import { CompactMessageRow, MessageRow } from "@/components/mail-message-row"

import type { ComposeDraft } from "@/lib/compose-types"

const ComposeDialog = React.lazy(() =>
  import("@/components/mail-compose-dialog").then((mod) => ({ default: mod.ComposeDialog }))
)
import {
  CompactMessageDetail,
  MessageMetaPanel,
  NewLabelButton,
  TranslatableMailBody,
} from "@/components/mail-detail"
import { useToast } from "@/hooks/use-toast"
import { hasPermission } from "@/lib/permissions"

// 标签颜色优先用服务端存的值（seek.li 就是这么做的），缺失时才按名字哈希兜底。
const folderIcons: Record<string, React.ReactNode> = {
  inbox: <Inbox className="h-4 w-4" />,
  收件箱: <Inbox className="h-4 w-4" />,
  sent: <Send className="h-4 w-4" />,
  已发送: <Send className="h-4 w-4" />,
  已发邮件: <Send className="h-4 w-4" />,
  drafts: <Pencil className="h-4 w-4" />,
  草稿: <Pencil className="h-4 w-4" />,
  草稿箱: <Pencil className="h-4 w-4" />,
  archive: <Archive className="h-4 w-4" />,
  存档: <Archive className="h-4 w-4" />,
  归档: <Archive className="h-4 w-4" />,
  spam: <Ban className="h-4 w-4" />,
  垃圾邮件: <Ban className="h-4 w-4" />,
  trash: <Trash2 className="h-4 w-4" />,
  已删除: <Trash2 className="h-4 w-4" />,
  已删除邮件: <Trash2 className="h-4 w-4" />,
}
const folderLabels: Record<string, string> = {
  Inbox: "收件箱",
  Sent: "已发送",
  Drafts: "草稿箱",
  Archive: "已归档",
  Spam: "垃圾邮件",
  Trash: "已删除",
  // Outlook/QQ 的回收站 SPECIAL-USE role 不一定是标准 Trash：QQ 是
  // "Deleted Messages"，Outlook 还有个 "Deleted" 别名。不补这几个键，
  // 同一个回收站在 Gmail/Outlook 显示「已删除」、QQ 却显示「已删除邮件」。
  Deleted: "已删除",
  "Deleted Messages": "已删除",
  "Deleted Items": "已删除",
  Bin: "已删除",
}

// 外部账号的垃圾邮件文件夹名是「外部 · Gmail · 垃圾邮件」这种镜像名，
// 判断统一放在 lib/mail-format（isSpamFolder / isTrashFolder），这里不再重复实现。

type MailFilter = "all" | "unread" | "starred" | "attachments"
type MailView = "folder" | "starred" | "label" | "scheduled" | "sendQueue" | "external"
// 邮箱切换器里的「全部邮件」虚拟选项：聚合当前用户名下所有自有邮箱的收件箱。
const ALL_MAILBOXES_ID = "__all_mailboxes__"
type MailListResponse = { items?: MailMessage[]; nextCursor?: string; totalCount?: number }
type MailPageSize = 20 | 30 | 50
type PendingConfirm = {
  title: UiText
  description?: UiText
  confirmText: string
  destructive?: boolean
  onConfirm: () => void
}
function showSystemNotification(title: string, options: NotificationOptions): Notification | null {
  if (typeof Notification === "undefined" || Notification.permission !== "granted") return null
  try {
    return new Notification(title, options)
  } catch {
    // 移动端 Chrome 只允许 ServiceWorkerRegistration.showNotification，
    // 直接 new Notification 会抛 TypeError 并让整页进入错误边界。
    // 应用内 toast 已经提示，系统通知失败不能影响页面。
    return null
  }
}

type MailNotificationState = { latestId: string; latestReceivedAt: string }
type MessageContextMenuState = { message: MailMessage; x: number; y: number }
type SidebarContextMenuState = { item: MailMenuItem; x: number; y: number }
type FolderDropTarget = { key: string; edge: "before" | "after" | "end" }
type LabelDropTarget = { id: string; edge: "before" | "after" }
type DragEdge = "before" | "after"

function dragEdgeAt(event: React.DragEvent): DragEdge {
  const rect = event.currentTarget.getBoundingClientRect()
  return event.clientY < rect.top + rect.height / 2 ? "before" : "after"
}

function reorderByDrop<T extends { id: string }>(
  items: readonly T[],
  draggedId: string,
  target: { id: string; edge: DragEdge }
): T[] | null {
  const dragged = items.find((item) => item.id === draggedId)
  if (!dragged || draggedId === target.id) return null
  const withoutDragged = items.filter((item) => item.id !== draggedId)
  const targetIndex = withoutDragged.findIndex((item) => item.id === target.id)
  if (targetIndex < 0) return null
  const next = [...withoutDragged]
  next.splice(target.edge === "before" ? targetIndex : targetIndex + 1, 0, dragged)
  return next
}

type ReorderableDragConfig<TItem, TTarget extends { edge: string }> = {
  draggingId: string
  setDraggingId: (id: string) => void
  setDropTarget: React.Dispatch<React.SetStateAction<TTarget | null>>
  canStart: (item: TItem) => boolean
  getItemId: (item: TItem) => string
  getTargetId: (item: TItem) => string
  makeTarget: (id: string, edge: DragEdge) => TTarget
  isSameTarget: (current: TTarget, id: string, edge: DragEdge) => boolean
  onDrop: (draggedId: string, target: TTarget) => void
}

function useReorderableDrag<TItem, TTarget extends { edge: string }>(
  config: ReorderableDragConfig<TItem, TTarget>
) {
  const {
    draggingId,
    setDraggingId,
    setDropTarget,
    canStart,
    getItemId,
    getTargetId,
    makeTarget,
    isSameTarget,
    onDrop,
  } = config
  const start = (event: React.DragEvent, item: TItem) => {
    if (!canStart(item)) return
    const id = getItemId(item)
    if (!id) return
    event.dataTransfer.effectAllowed = "move"
    event.dataTransfer.setData("text/plain", id)
    setDraggingId(id)
  }
  const over = (event: React.DragEvent, item: TItem) => {
    const targetId = getTargetId(item)
    if (!draggingId || targetId === draggingId) return
    event.preventDefault()
    event.dataTransfer.dropEffect = "move"
    const edge = dragEdgeAt(event)
    setDropTarget((current) =>
      current && isSameTarget(current, targetId, edge) ? current : makeTarget(targetId, edge)
    )
  }
  const drop = (event: React.DragEvent, item: TItem) => {
    if (!draggingId) return
    event.preventDefault()
    const draggedId = event.dataTransfer.getData("text/plain") || draggingId
    const edge = dragEdgeAt(event)
    setDraggingId("")
    setDropTarget(null)
    onDrop(draggedId, makeTarget(getTargetId(item), edge))
  }
  return { start, over, drop }
}

const MAIL_PAGE_SIZE_KEY = "blue-mail:mail-page-size"

function readMailStorage(key: string): string {
  try {
    return localStorage.getItem(key) || ""
  } catch {
    return ""
  }
}

function writeMailStorage(key: string, value: string) {
  try {
    localStorage.setItem(key, value)
  } catch {
    /* Storage may be unavailable. */
  }
}

function removeMailStorage(key: string) {
  try {
    localStorage.removeItem(key)
  } catch {
    /* Storage may be unavailable. */
  }
}

function getInitialMailPageSize(): MailPageSize {
  const stored = Number(readMailStorage(MAIL_PAGE_SIZE_KEY))
  return stored === 20 || stored === 50 ? stored : 30
}

const MAIL_NAVIGATION_STORAGE_KEY = "blue-mail:mail-navigation"
const mailViewValues: readonly MailView[] = [
  "folder",
  "starred",
  "label",
  "scheduled",
  "sendQueue",
  "external",
]
const mailFilterValues: readonly MailFilter[] = ["all", "unread", "starred", "attachments"]

type MailNavigationState = {
  mailboxId: string
  mailView: MailView
  folder: string
  selectedLabelId: string
  selectedExternalAccountId: string
  externalFolder: string
  mailFilter: MailFilter
  query: string
}

// 刷新页面后恢复所在视图（文件夹/星标/标签/定时/发送队列/外部邮箱），
// 否则 React 状态重置为默认 folder+Inbox，用户每次 F5 都被弹回收件箱。
function readMailNavigation(): MailNavigationState | null {
  const raw = readMailStorage(MAIL_NAVIGATION_STORAGE_KEY)
  if (!raw) return null
  try {
    const parsed = JSON.parse(raw) as Partial<MailNavigationState> | null
    if (!parsed || typeof parsed !== "object") return null
    const mailView = mailViewValues.includes(parsed.mailView as MailView)
      ? (parsed.mailView as MailView)
      : "folder"
    const mailFilter = mailFilterValues.includes(parsed.mailFilter as MailFilter)
      ? (parsed.mailFilter as MailFilter)
      : "all"
    const str = (value: unknown) => (typeof value === "string" ? value : "")
    return {
      mailboxId: str(parsed.mailboxId),
      mailView,
      folder: str(parsed.folder) || "Inbox",
      selectedLabelId: str(parsed.selectedLabelId),
      selectedExternalAccountId: str(parsed.selectedExternalAccountId),
      externalFolder: str(parsed.externalFolder) || "INBOX",
      mailFilter,
      query: str(parsed.query),
    }
  } catch {
    return null
  }
}

async function runWithConcurrency<T>(
  items: readonly T[],
  limit: number,
  task: (item: T, index: number) => Promise<unknown>
) {
  let nextIndex = 0
  let hasError = false
  let firstError: unknown
  const workerCount = Math.min(Math.max(1, limit), items.length)
  const workers = Array.from({ length: workerCount }, async () => {
    while (!hasError) {
      const index = nextIndex++
      if (index >= items.length) return
      try {
        await task(items[index], index)
      } catch (error) {
        hasError = true
        firstError = error
      }
    }
  })
  await Promise.all(workers)
  if (hasError) throw firstError
}

type MailMenuItem =
  | {
      type: "starred"
      key: string
      label: string
      icon: React.ReactNode
      count: number
      order: number
    }
  | {
      type: "scheduled"
      key: string
      label: string
      icon: React.ReactNode
      count: number
      order: number
    }
  | {
      type: "sendQueue"
      key: string
      label: string
      icon: React.ReactNode
      count: number
      order: number
    }
  | {
      type: "folder"
      key: string
      folderId: string
      folderName: string
      label: string
      icon: React.ReactNode
      count: number
      custom: boolean
      order: number
    }

const filterLabels: Record<MailFilter, string> = {
  all: "全部邮件",
  unread: "未读邮件",
  starred: "星标邮件",
  attachments: "有附件",
}

export function MailPage() {
  const qc = useQueryClient()
  const { toast } = useToast()
  const navigate = useNavigate()
  const [urlParams, setURLParams] = useSearchParams()
  const deepLinkMailboxId = urlParams.get("mailboxId") || ""
  const deepLinkMessageId = urlParams.get("messageId") || ""
  // 外部邮箱导入的邮件后端只让走 external 视图读，深链要带上 accountId。
  const deepLinkExternalAccountId = urlParams.get("externalAccountId") || ""
  const me = useMe()
  // 首次渲染从 localStorage 恢复导航状态；只有和上次选中的邮箱一致才恢复，
  // 避免切换过邮箱后把另一个邮箱的文件夹/标签套过来。
  const initialMailboxId = React.useMemo(() => readMailStorage(SELECTED_MAILBOX_STORAGE_KEY), [])
  const savedNavigation = React.useMemo(() => {
    const saved = readMailNavigation()
    if (!saved) return null
    if (saved.mailboxId && initialMailboxId && saved.mailboxId !== initialMailboxId) return null
    return saved
  }, [initialMailboxId])
  const [folder, setFolder] = React.useState(() => savedNavigation?.folder || "Inbox")
  const [mailView, setMailView] = React.useState<MailView>(
    () => savedNavigation?.mailView || "folder"
  )
  // 通知闭包（toast 是模块级稳定函数）读不到最新 mailView，用 ref 同步一份。
  const mailViewRef = React.useRef<MailView>(mailView)
  mailViewRef.current = mailView
  const previousMailViewRef = React.useRef<MailView | null>(null)
  const [selectedLabelId, setSelectedLabelId] = React.useState(
    () => savedNavigation?.selectedLabelId || ""
  )
  const [query, setQuery] = React.useState(() => savedNavigation?.query || "")
  // 搜索框输入即时回显，但只有停顿 300ms 才真的去请求，避免每敲一个字符打一次接口。
  // 截断兜底：超长查询串会被反向代理以 431/414 拒绝（r03 BUG-007）。
  const debouncedQuery = useDebouncedValue(query, 300).slice(0, MAX_SEARCH_QUERY_LENGTH)
  const [messagePageIndex, setMessagePageIndex] = React.useState(0)
  const [messagePageSize, setMessagePageSize] = React.useState<MailPageSize>(getInitialMailPageSize)
  const [selectedId, setSelectedId] = React.useState<string | null>(null)
  const [compactSelectedIds, setCompactSelectedIds] = React.useState<string[]>([])
  const [composeOpen, setComposeOpen] = React.useState(false)
  const [composeDraft, setComposeDraft] = React.useState<ComposeDraft | undefined>()
  const composeGenerationRef = React.useRef(0)
  const composeOpenIntentRef = React.useRef(0)
  const composeGeneration = composeGenerationRef.current
  const [sidebarCollapsed, setSidebarCollapsed] = React.useState(false)
  const [mailFilter, setMailFilter] = React.useState<MailFilter>(
    () => savedNavigation?.mailFilter || "all"
  )
  const [selectedMailboxId, setSelectedMailboxId] = React.useState(() => initialMailboxId)
  const [selectedExternalAccountId, setSelectedExternalAccountId] = React.useState(
    () => savedNavigation?.selectedExternalAccountId || ""
  )
  const [expandedExternalAccountIds, setExpandedExternalAccountIds] = React.useState<string[]>([])
  const [externalFolder, setExternalFolder] = React.useState(
    () => savedNavigation?.externalFolder || "INBOX"
  )
  const [darkMode, setDarkMode] = React.useState(getInitialTheme)
  const [language] = useLanguage()
  const [displayMode] = useDisplayMode()
  const isMobile = useIsMobile()

  // 手机端读邮件时往 history 里压一条记录：
  // 从屏幕两侧滑一下触发的是浏览器「返回」，没有这条记录就会直接退出网页。
  const readerHistoryPushed = React.useRef(false)
  React.useEffect(() => {
    if (!isMobile || !selectedId) return
    if (
      readerHistoryPushed.current ||
      (window.history.state as { blueMailReader?: boolean } | null)?.blueMailReader
    )
      return
    window.history.pushState({ ...(window.history.state || {}), blueMailReader: true }, "")
    readerHistoryPushed.current = true
  }, [isMobile, selectedId])

  React.useEffect(() => {
    if (!isMobile) return
    function handleReaderPopState() {
      if ((window.history.state as { blueMailReader?: boolean } | null)?.blueMailReader) return
      // 我们压的那条被弹掉了 —— 回到列表，页面不离开。
      readerHistoryPushed.current = false
      setSelectedId(null)
    }
    window.addEventListener("popstate", handleReaderPopState)
    return () => window.removeEventListener("popstate", handleReaderPopState)
  }, [isMobile])

  // 点左上角返回也走 history，避免留下一条「幽灵」记录让下次返回卡住。
  function closeReader() {
    if (isMobile && (window.history.state as { blueMailReader?: boolean } | null)?.blueMailReader) {
      window.history.back()
      return
    }
    setSelectedId(null)
  }
  const [refreshing, setRefreshing] = React.useState(false)
  const [listAutoRefreshing, setListAutoRefreshing] = React.useState(false)
  const [bulkPending, setBulkPending] = React.useState(false)
  const [pendingConfirm, setPendingConfirm] = React.useState<PendingConfirm | null>(null)
  const [cancelingScheduledId, setCancelingScheduledId] = React.useState("")
  const [sendQueueStatus, setSendQueueStatus] = React.useState<SendQueueStatus | "all">("all")
  const [sendQueueMessageId, setSendQueueMessageId] = React.useState("")
  const [sendQueueRecipient, setSendQueueRecipient] = React.useState("")
  const [sendQueueFrom, setSendQueueFrom] = React.useState("")
  const [sendQueueTo, setSendQueueTo] = React.useState("")
  const [scheduledStatusFilter, setScheduledStatusFilter] = React.useState<
    "all" | ScheduledSend["status"]
  >("all")
  const [scheduledPageIndex, setScheduledPageIndex] = React.useState(0)
  const [scheduledPageSize, setScheduledPageSize] = React.useState<MailPageSize>(20)
  const [sendQueuePageSize, setSendQueuePageSize] = React.useState<MailPageSize>(20)
  const [sendQueuePageIndex, setSendQueuePageIndex] = React.useState(0)
  const [sendQueueCursors, setSendQueueCursors] = React.useState<string[]>([""])
  const [sendQueueAuditId, setSendQueueAuditId] = React.useState("")
  const [sendQueuePendingId, setSendQueuePendingId] = React.useState("")
  const [mobileSidebarOpen, setMobileSidebarOpen] = React.useState(false)
  const [labelsCollapsed, setLabelsCollapsed] = React.useState(false)
  const [labelContextMenu, setLabelContextMenu] = React.useState<{
    label: MailLabel | null
    x: number
    y: number
  } | null>(null)
  const [labelRename, setLabelRename] = React.useState<{ label: MailLabel; name: string } | null>(
    null
  )
  const [externalCollapsed, setExternalCollapsed] = React.useState(false)
  const [foldersCollapsed, setFoldersCollapsed] = React.useState(false)
  const [newLabelEditing, setNewLabelEditing] = React.useState(false)
  const [messageContextMenu, setMessageContextMenu] =
    React.useState<MessageContextMenuState | null>(null)
  const [sidebarContextMenu, setSidebarContextMenu] =
    React.useState<SidebarContextMenuState | null>(null)
  const [folderDialogOpen, setFolderDialogOpen] = React.useState(false)
  const [folderRename, setFolderRename] = React.useState<{
    item: Extract<MailMenuItem, { type: "folder" }>
    name: string
  } | null>(null)
  const [draggingFolderId, setDraggingFolderId] = React.useState("")
  const [folderDropTarget, setFolderDropTarget] = React.useState<FolderDropTarget | null>(null)
  const [draggingLabelId, setDraggingLabelId] = React.useState("")
  const [labelDropTarget, setLabelDropTarget] = React.useState<LabelDropTarget | null>(null)
  const [draggingExternalAccountId, setDraggingExternalAccountId] = React.useState("")
  const [externalAccountDropTarget, setExternalAccountDropTarget] = React.useState<{
    id: string
    edge: "before" | "after"
  } | null>(null)
  const [externalAccountContextMenu, setExternalAccountContextMenu] = React.useState<{
    account: ExternalImapAccount
    x: number
    y: number
  } | null>(null)
  const touchGestureRef = React.useRef<{
    kind: "folder" | "label" | "label-group" | "external"
    id: string
    startX: number
    startY: number
    active: boolean
    moved: boolean
    canDrag: boolean
    timer: number
    distance: number
    drop?: { id: string; edge: "before" | "after" }
    nativeElement?: HTMLElement
    nativeMove?: (event: TouchEvent) => void
  } | null>(null)
  const suppressTouchClickUntilRef = React.useRef(0)
  // 详情自动补标的「已读」只应发生一次；用户手动标未读后要把 id 记下来，
  // 否则详情重拉看到未读会立刻自动标回已读（右键标未读要点两次的根因）。
  const autoReadMessageRef = React.useRef("")
  const sidebarPanelRef = React.useRef<PanelImperativeHandle>(null)
  // 像素宽度优先读浏览器缓存；没有缓存时用 255px。ResizablePanel 的百分比
  // 宽度在不同视口会漂移，挂载后按像素校正一次。
  React.useEffect(() => {
    if (isMobile) return
    const frame = window.requestAnimationFrame(() => {
      const panel = sidebarPanelRef.current
      if (!panel || panel.isCollapsed()) return
      const width = getSidebarWidth()
      if (Math.abs(panel.getSize().inPixels - width) > 1) panel.resize(width)
    })
    return () => window.cancelAnimationFrame(frame)
  }, [isMobile])
  const themeMountedRef = React.useRef(false)
  const mailNotifyStateRef = React.useRef<Record<string, MailNotificationState>>({})
  const mailAudioContextRef = React.useRef<AudioContext | null>(null)
  const user = me.data?.user
  const canAccessMail = hasPermission(user, "mail.access")
  const canReadMail = hasPermission(user, "mail.messages.read")
  const canSendMail = hasPermission(user, "mail.messages.send")
  const canManageDrafts = hasPermission(user, "mail.messages.drafts")
  const canScheduleMail = hasPermission(user, "mail.messages.schedule")
  const canOrganizeMail = hasPermission(user, "mail.messages.organize")
  const canManageBlocked = hasPermission(user, "mail.blocked_senders.manage")
  const canManageLabels = hasPermission(user, "mail.labels.manage")
  const hasAttachmentPermission = hasPermission(user, "mail.attachments.download")
  const canManageSignatures = hasPermission(user, "mail.signatures.manage")
  const publicSettings = useQuery({ queryKey: ["public-settings"], queryFn: api.publicSettings })
  const externalImapEnabled = publicSettings.data?.externalImapEnabled ?? false

  const mailboxList = useQuery({
    queryKey: ["mailboxes", "mine"],
    queryFn: api.myMailboxes,
    enabled: canAccessMail,
  })
  const externalMailAccounts = useQuery({
    queryKey: ["mail-external-accounts"],
    queryFn: api.externalMailAccounts,
    enabled: canAccessMail && canReadMail && externalImapEnabled,
    staleTime: 60_000,
  })
  const selectedExternalAccount = React.useMemo(
    () =>
      externalImapEnabled
        ? externalMailAccounts.data?.items.find((item) => item.id === selectedExternalAccountId)
        : undefined,
    [externalImapEnabled, externalMailAccounts.data?.items, selectedExternalAccountId]
  )
  const externalFolders = useQuery({
    queryKey: ["mail-external-folders", selectedExternalAccountId],
    queryFn: () => api.externalFolders(selectedExternalAccountId),
    enabled: !!selectedExternalAccountId && canReadMail && externalImapEnabled,
    // 下拉菜单反复展开/切换时别每次都重新拉：服务端有快照，客户端也留一分钟。
    staleTime: 60_000,
  })
  const externalMessagesStoredLocally = selectedExternalAccount?.storageMode === "local"
  // 外部导入件的整理动作只能落到该账号的镜像文件夹；后端按角色解析，账号没有
  // Archive 角色时（Gmail / QQ）「归档」必然 400。按远端文件夹快照里真实存在的
  // 角色决定菜单项，避免摆一排点了就报错的动作。
  const externalMirrorRoles = React.useMemo(
    () => externalRoleSet(externalFolders.data?.items),
    [externalFolders.data?.items]
  )
  const externalArchiveAvailable = mailView !== "external" || externalMirrorRoles.has("archive")
  // 「全部已读」走 POST /mail/read-all，服务端只按文件夹处理，不知道当前筛选。
  // 星标/附件筛选下点它会把筛选之外的未读也一起清掉；搜索词的同类问题已在 .186
  // 处理过，筛选维度当时漏了。unread 筛选与整文件夹操作同义，保持可用。
  const readAllFilterBlocked =
    mailView === "folder" && (mailFilter === "starred" || mailFilter === "attachments")
  const allMailboxesView = selectedMailboxId === ALL_MAILBOXES_ID
  const selectedMailbox = React.useMemo(() => {
    if (allMailboxesView) return undefined
    const items = mailboxList.data?.items || []
    return items.find((item) => item.id === selectedMailboxId) || items[0]
  }, [mailboxList.data?.items, selectedMailboxId, allMailboxesView])
  const activeMailboxId = selectedMailbox?.id || ""
  const selectedMailboxOwned =
    allMailboxesView || (!!selectedMailbox && selectedMailbox.access !== "read")
  const hasConcreteMailbox = !!selectedMailbox
  const sendableMailboxes = React.useMemo(
    () => (mailboxList.data?.items || []).filter((item) => item.access !== "read"),
    [mailboxList.data?.items]
  )
  const canDownloadAttachments =
    hasAttachmentPermission &&
    (selectedMailboxOwned || selectedMailbox?.shareAllowsAttachments !== false)
  const canSendSelectedMailbox = canSendMail && hasConcreteMailbox && selectedMailboxOwned
  // 「全部邮件」下也能写邮件：发件邮箱在编辑器里从自有邮箱下拉选择。
  const canComposeMail =
    canSendSelectedMailbox || (canSendMail && allMailboxesView && sendableMailboxes.length > 0)
  const canManageSelectedDrafts =
    canManageDrafts &&
    selectedMailboxOwned &&
    (hasConcreteMailbox || (allMailboxesView && sendableMailboxes.length > 0))
  const canScheduleSelectedMailbox =
    canScheduleMail &&
    selectedMailboxOwned &&
    (hasConcreteMailbox || (allMailboxesView && sendableMailboxes.length > 0))
  const canOrganizeSelectedMailbox = canOrganizeMail && selectedMailboxOwned
  // 「全部邮件」里的文件夹是聚合出来的虚拟条目，改名/删除/拖拽排序必须回到具体邮箱再做。
  const canEditFolders = canOrganizeSelectedMailbox && !allMailboxesView
  // 远端直连模式的邮件 id 是远端 UID，本地整理接口（移动/删除/星标/批量/全部已读）
  // 在这里一律 handle 不了：要么 404，要么批量接口把 id 记进 missing 后仍回 200。
  // 所以整理类入口必须按「当前视图可整理」统一判断，不能只看权限。
  const canOrganizeCurrentView =
    canOrganizeSelectedMailbox && (mailView !== "external" || externalMessagesStoredLocally)
  // 远端直连 + 关闭「同步已读状态」时，服务端 mark-read 直接 400；打开邮件时不要
  // 再去撞一次，否则每点开一封未读信都弹「操作失败」。
  const externalReadStateWritable =
    mailView !== "external" ||
    externalMessagesStoredLocally ||
    selectedExternalAccount?.syncReadState !== false
  const canManageSelectedLabels =
    canManageLabels &&
    !allMailboxesView &&
    selectedMailboxOwned &&
    (mailView !== "external" || externalMessagesStoredLocally)
  const restrictedSharedMailbox =
    selectedMailbox?.access === "read" && selectedMailbox.shareScope === "custom"
  const hasMailboxes = (mailboxList.data?.items.length || 0) > 0
  const folders = useQuery({
    queryKey: ["folders", activeMailboxId],
    queryFn: () => api.folders(activeMailboxId),
    enabled: !!activeMailboxId && canReadMail,
  })
  const labels = useQuery({
    queryKey: ["labels", activeMailboxId],
    queryFn: () => api.labels(activeMailboxId),
    enabled: !!activeMailboxId && (canReadMail || canManageLabels),
  })
  const allFolders = useQuery({
    queryKey: ["folders-all"],
    queryFn: api.allFolders,
    enabled: allMailboxesView && canReadMail,
  })
  const allLabels = useQuery({
    queryKey: ["labels-all"],
    queryFn: api.allLabels,
    enabled: allMailboxesView && (canReadMail || canManageLabels),
  })
  const effectiveFolders = allMailboxesView
    ? allFolders.data?.items || []
    : folders.data?.items || []
  const navigationFoldersReady = allMailboxesView ? allFolders.isSuccess : folders.isSuccess
  const navigationLabelsReady = allMailboxesView ? allLabels.isSuccess : labels.isSuccess
  const navigationFolders = React.useMemo(
    () => (allMailboxesView ? allFolders.data?.items || [] : folders.data?.items || []),
    [allMailboxesView, allFolders.data?.items, folders.data?.items]
  )
  const navigationLabels = React.useMemo(
    () => (allMailboxesView ? allLabels.data?.items || [] : labels.data?.items || []),
    [allMailboxesView, allLabels.data?.items, labels.data?.items]
  )
  React.useEffect(() => {
    // 恢复的文件夹/标签在新邮箱或刷新后可能已被删除：失效时退回收件箱，
    // 但不要因为查询还没返回就提前重置。
    if (
      mailView === "folder" &&
      navigationFoldersReady &&
      navigationFolders.length > 0 &&
      !navigationFolders.some((item) => item.name === folder)
    ) {
      setFolder(
        navigationFolders.find((item) => item.name === "Inbox")?.name || navigationFolders[0].name
      )
    }
    if (
      mailView === "label" &&
      navigationLabelsReady &&
      !navigationLabels.some((item) => item.id === selectedLabelId)
    ) {
      setSelectedLabelId("")
      setMailView("folder")
      setFolder(
        navigationFolders.some((item) => item.name === "Inbox")
          ? "Inbox"
          : navigationFolders[0]?.name || "Inbox"
      )
    }
  }, [
    folder,
    mailView,
    navigationFolders,
    navigationFoldersReady,
    navigationLabels,
    navigationLabelsReady,
    selectedLabelId,
  ])
  React.useEffect(() => {
    if (
      !publicSettings.isSuccess ||
      !externalImapEnabled ||
      mailView !== "external" ||
      !externalMailAccounts.isSuccess
    )
      return
    const accounts = externalMailAccounts.data?.items || []
    if (selectedExternalAccountId && accounts.some((item) => item.id === selectedExternalAccountId))
      return
    setSelectedExternalAccountId("")
    setExternalFolder("INBOX")
    setMailView("folder")
    setFolder("Inbox")
  }, [
    externalImapEnabled,
    externalMailAccounts.data?.items,
    externalMailAccounts.isSuccess,
    mailView,
    publicSettings.isSuccess,
    selectedExternalAccountId,
  ])
  const sharedSelectionReady =
    allMailboxesView ||
    !restrictedSharedMailbox ||
    mailView === "external" ||
    (mailView === "folder" && !!folders.data?.items.some((item) => item.name === folder)) ||
    (mailView === "label" && !!labels.data?.items.some((item) => item.id === selectedLabelId)) ||
    (mailView === "starred" && !!selectedMailbox?.shareIncludesStarred)
  const mailStats = useQuery({
    queryKey: ["mail-stats", activeMailboxId],
    queryFn: () => api.mailStatsSummary(activeMailboxId),
    enabled: !!activeMailboxId && selectedMailboxOwned && hasPermission(user, "mail.stats.view"),
  })
  const scheduledSends = useQuery({
    queryKey: ["scheduled-sends", activeMailboxId],
    queryFn: () => api.scheduledSends(activeMailboxId),
    enabled: !!activeMailboxId && canScheduleSelectedMailbox,
    refetchInterval: () => (mailView === "scheduled" && !document.hidden ? 30000 : false),
  })
  const canViewSendQueue = canReadMail && selectedMailboxOwned && !allMailboxesView
  // 高级筛选的文本框输入防抖，顶部搜索框复用全局 query（同样防抖 300ms）。
  const sendQueueMessageIdFilter = useDebouncedValue(sendQueueMessageId, 300)
  const sendQueueRecipientFilter = useDebouncedValue(sendQueueRecipient, 300)
  const sendQueueQueryFilter = useDebouncedValue(query, 300)
  const sendQueueFilterKey = [
    activeMailboxId,
    sendQueueStatus,
    sendQueueQueryFilter.trim(),
    sendQueueMessageIdFilter.trim(),
    sendQueueRecipientFilter.trim(),
    sendQueueFrom,
    sendQueueTo,
    sendQueuePageSize,
  ].join("|")
  React.useEffect(() => {
    setSendQueueCursors([""])
    setSendQueuePageIndex(0)
  }, [sendQueueFilterKey])
  const sendQueue = useQuery({
    queryKey: ["send-queue", sendQueueFilterKey, sendQueueCursors[sendQueuePageIndex] || ""],
    queryFn: ({ signal }) =>
      api.sendQueue(
        {
          mailboxId: activeMailboxId,
          status: sendQueueStatus,
          cursor: sendQueueCursors[sendQueuePageIndex] || "",
          messageId: "",
          recipient: "",
          from: datetimeLocalToISO(sendQueueFrom),
          to: datetimeLocalToISO(sendQueueTo),
          q: sendQueueQueryFilter.trim(),
          limit: sendQueuePageSize,
        },
        { signal }
      ),
    enabled: !!activeMailboxId && canViewSendQueue,
    refetchInterval: () => (mailView === "sendQueue" && !document.hidden ? 15000 : false),
  })
  // 全局关掉了 refetchOnWindowFocus，切回前台时给停掉的轮询补刷一次。
  const refetchScheduledSends = scheduledSends.refetch
  const refetchSendQueue = sendQueue.refetch
  React.useEffect(() => {
    if (mailView !== "scheduled" && mailView !== "sendQueue") return
    const onVisible = () => {
      if (!document.hidden) {
        if (mailView === "scheduled") void refetchScheduledSends()
        else void refetchSendQueue()
      }
    }
    document.addEventListener("visibilitychange", onVisible)
    return () => document.removeEventListener("visibilitychange", onVisible)
  }, [mailView, refetchScheduledSends, refetchSendQueue])

  const advanceSendQueueCursor = (nextCursor: string) => {
    const nextIndex = sendQueuePageIndex + 1
    setSendQueueCursors((prev) => {
      const copy = prev.slice(0, nextIndex)
      copy[nextIndex] = nextCursor
      return copy
    })
    setSendQueuePageIndex(nextIndex)
  }
  const sendQueueAudit = useQuery({
    queryKey: ["send-queue-audit", sendQueueAuditId],
    queryFn: () => api.sendQueueAudit(sendQueueAuditId),
    enabled: !!sendQueueAuditId && canViewSendQueue,
  })
  const mailRefreshInterval = publicSettings.data?.mailAutoRefresh
    ? // 下限 5 秒；上限 1 小时，防止超过定时器上限（2^31-1ms）后退化成约 1ms 的轮询风暴。
      Math.min(Math.max(publicSettings.data.mailRefreshMs || 30000, 5000), 3_600_000)
    : false
  // 只有「未筛选的纯收件箱」才能直接拿列表首屏做新邮件通知源。
  // 带筛选（星标/有附件）时列表里没有新到邮件，必须回退到不带筛选的探针，
  // 否则筛选期间的新邮件不会触发声音/toast/系统通知。
  const isPlainInboxView =
    mailView === "folder" && folder === "Inbox" && query.trim() === "" && mailFilter === "all"
  React.useEffect(() => {
    // 首屏 publicSettings 还没回来时 externalImapEnabled 默认 false，不能借此
    // 把刚从 localStorage 恢复的外部邮箱视图清掉。
    if (!publicSettings.isSuccess || externalImapEnabled) return
    setSelectedExternalAccountId("")
    setExpandedExternalAccountIds([])
    setExternalFolder("INBOX")
    if (mailView === "external") {
      setMailView("folder")
      setFolder("Inbox")
    }
  }, [externalImapEnabled, mailView, publicSettings.isSuccess])
  React.useEffect(() => {
    const ids = new Set((externalMailAccounts.data?.items || []).map((item) => item.id))
    setExpandedExternalAccountIds((current) => {
      const next = current.filter((id) => ids.has(id))
      return next.length === current.length ? current : next
    })
  }, [externalMailAccounts.data?.items])
  React.useEffect(() => {
    if (!restrictedSharedMailbox || !folders.isSuccess || !labels.isSuccess) return
    if (mailView === "folder" && folders.data.items.some((item) => item.name === folder)) return
    if (mailView === "label" && labels.data.items.some((item) => item.id === selectedLabelId))
      return
    if (mailView === "starred" && selectedMailbox?.shareIncludesStarred) return
    // 只读共享邮箱也能切到外部 IMAP 视图；这里重置会把用户选择立刻弹回
    // 第一个文件夹，导致外部账号永远打不开。
    if (mailView === "external") return
    const firstFolder = folders.data.items[0]
    if (firstFolder) {
      setMailView("folder")
      setFolder(firstFolder.name)
      setSelectedLabelId("")
    } else if (labels.data.items[0]) {
      setMailView("label")
      setSelectedLabelId(labels.data.items[0].id)
    } else if (selectedMailbox?.shareIncludesStarred) {
      setMailView("starred")
      setSelectedLabelId("")
    }
    setSelectedId(null)
  }, [
    folder,
    folders.data?.items,
    folders.isSuccess,
    labels.data?.items,
    labels.isSuccess,
    mailView,
    restrictedSharedMailbox,
    selectedLabelId,
    selectedMailbox?.shareIncludesStarred,
  ])
  const inboxProbe = useQuery({
    queryKey: ["mail-notifications", activeMailboxId],
    queryFn: () => api.messages("Inbox", "", "", activeMailboxId),
    enabled:
      !!activeMailboxId &&
      canReadMail &&
      !isPlainInboxView &&
      (!restrictedSharedMailbox || !!folders.data?.items.some((item) => item.name === "Inbox")),
    refetchInterval: mailRefreshInterval,
    refetchIntervalInBackground: true,
  })
  const messageScopeMailboxId = allMailboxesView ? ALL_MAILBOXES_ID : activeMailboxId
  const messages = useInfiniteQuery({
    queryKey: [
      "messages",
      messageScopeMailboxId,
      mailView,
      folder,
      selectedLabelId,
      debouncedQuery,
      messagePageSize,
      mailFilter,
    ],
    queryFn: ({ pageParam, signal }) => {
      const cursor = typeof pageParam === "string" ? pageParam : ""
      if (allMailboxesView) {
        if (mailView === "starred")
          return api.allStarredMessages(debouncedQuery, cursor, messagePageSize, mailFilter, signal)
        if (mailView === "label") {
          const labelName = selectedLabelId.startsWith("all:") ? selectedLabelId.slice(4) : ""
          return api.allLabelMessages(
            labelName,
            debouncedQuery,
            cursor,
            messagePageSize,
            mailFilter,
            signal
          )
        }
        return api.allMessages(folder, debouncedQuery, cursor, messagePageSize, mailFilter, signal)
      }
      if (mailView === "starred")
        return api.starredMessages(
          debouncedQuery,
          cursor,
          activeMailboxId,
          messagePageSize,
          mailFilter,
          signal
        )
      if (mailView === "label")
        return api.labelMessages(
          selectedLabelId,
          debouncedQuery,
          cursor,
          activeMailboxId,
          messagePageSize,
          mailFilter,
          signal
        )
      return api.messages(
        folder,
        debouncedQuery,
        cursor,
        activeMailboxId,
        messagePageSize,
        mailFilter,
        signal
      )
    },
    initialPageParam: "",
    // 换关键词时先把上一份结果留着，避免整张列表塌成骨架屏；
    // 但换邮箱/文件夹/标签时必须丢掉旧数据，否则新标题下面挂着旧文件夹的邮件。
    placeholderData: (previous, previousQuery) => {
      if (!previous || !previousQuery) return previous
      const key = previousQuery.queryKey
      return key[1] === messageScopeMailboxId &&
        key[2] === mailView &&
        key[3] === folder &&
        key[4] === selectedLabelId
        ? previous
        : undefined
    },
    getNextPageParam: (lastPage) => lastPage.nextCursor || undefined,
    refetchInterval: allMailboxesView ? mailRefreshInterval : false,
    enabled:
      (allMailboxesView || !!activeMailboxId) &&
      canReadMail &&
      sharedSelectionReady &&
      mailView !== "scheduled" &&
      mailView !== "sendQueue" &&
      mailView !== "external" &&
      (mailView !== "label" || !!selectedLabelId),
  })
  const externalMessages = useInfiniteQuery({
    queryKey: [
      "external-messages",
      selectedExternalAccountId,
      externalFolder,
      debouncedQuery,
      messagePageSize,
      mailFilter,
    ],
    queryFn: ({ pageParam, signal }) =>
      api.externalMessages(
        selectedExternalAccountId,
        externalFolder,
        typeof pageParam === "string" ? pageParam : "",
        debouncedQuery,
        messagePageSize,
        mailFilter,
        signal
      ),
    initialPageParam: "",
    placeholderData: (previous, previousQuery) => {
      if (!previous || !previousQuery) return previous
      const key = previousQuery.queryKey
      return key[1] === selectedExternalAccountId &&
        key[2] === externalFolder &&
        key[3] === debouncedQuery &&
        key[4] === messagePageSize &&
        key[5] === mailFilter
        ? previous
        : undefined
    },
    getNextPageParam: (lastPage) => lastPage.nextCursor || undefined,
    enabled:
      !!selectedExternalAccountId && canReadMail && mailView === "external" && externalImapEnabled,
  })
  React.useEffect(() => {
    setMessagePageIndex(0)
    setCompactSelectedIds([])
  }, [
    activeMailboxId,
    displayMode,
    externalFolder,
    folder,
    mailFilter,
    mailView,
    messagePageSize,
    query,
    selectedMailboxId,
    selectedExternalAccountId,
    selectedLabelId,
  ])
  const detail = useQuery({
    queryKey: [MESSAGE_DETAIL_QUERY_KEY, selectedId, mailView, selectedExternalAccountId],
    // 透传 signal：markRead.onMutate 的 cancelQueries 才能真正中止旧的详情请求，
    // 避免 isRead=false 的旧响应晚到覆盖乐观更新。
    queryFn: ({ signal }) =>
      mailView === "external"
        ? api.externalMessage(selectedExternalAccountId, selectedId!)
        : api.message(selectedId!, { markRead: false, signal }),
    enabled:
      !!selectedId &&
      canReadMail &&
      (mailView !== "external" || (!!selectedExternalAccountId && externalImapEnabled)),
  })
  const thread = useQuery({
    queryKey: [MESSAGE_THREAD_QUERY_KEY, selectedId],
    queryFn: () => api.messageThread(selectedId!),
    enabled: !!selectedId && mailView !== "external" && !!detail.data?.threadId,
  })
  const notificationItems = isPlainInboxView
    ? messages.data?.pages[0]?.items
    : inboxProbe.data?.items
  const autoRefreshing = Boolean(
    publicSettings.data?.mailAutoRefresh && (listAutoRefreshing || inboxProbe.isRefetching)
  )
  const mailRefreshSpin = useMinSpin(refreshing || autoRefreshing)
  // 失败回滚只回滚这一封。整体还原快照会把同一时间别的邮件的乐观更新一起抹掉：
  // 弱网下连着点几个星标/已读，只要有一个请求失败，已经成功的几个会从界面上跳回去。
  // cachedMessage 按详情→列表顺序取当前缓存行，用于字段级乐观回滚。
  function cachedMessage(id: string): MailMessage | undefined {
    const detail = qc.getQueriesData<MailMessage>({ queryKey: ["message", id] })
    for (const [, data] of detail) {
      if (data?.id === id) return data
    }
    for (const [, data] of [
      ...qc.getQueriesData<InfiniteData<MailListResponse>>({ queryKey: ["messages"] }),
      ...qc.getQueriesData<InfiniteData<MailListResponse>>({ queryKey: ["external-messages"] }),
    ]) {
      const found = data?.pages
        ?.flatMap((page) => page.items || [])
        .find((message) => message.id === id)
      if (found) return found
    }
    return undefined
  }
  type MessageFieldSnapshot = { id: string; fields: Partial<MailMessage> }
  // 回滚只还原这次真正改过的字段。整行快照会把同一时间别的乐观更新一起抹掉：
  // 连着点星标和已读，只要星标请求失败，已经成功的已读也会跳回未读。
  function snapshotMessageFields(
    id: string,
    keys: (keyof MailMessage)[]
  ): MessageFieldSnapshot | undefined {
    const message = cachedMessage(id)
    if (!message) return undefined
    const fields: Partial<MailMessage> = {}
    for (const key of keys) {
      ;(fields as Record<string, unknown>)[String(key)] = message[key]
    }
    return { id, fields }
  }
  function restoreMessageFields(snapshot?: MessageFieldSnapshot) {
    if (!snapshot) return
    updateCachedMessage(snapshot.id, snapshot.fields)
  }
  function updateCachedMessage(id: string, patch: Partial<MailMessage>) {
    patchCachedMessage(id, (message) => ({ ...message, ...patch }))
  }
  function patchCachedMessage(id: string, updater: (message: MailMessage) => MailMessage) {
    // 详情缓存是 ["message", id, view, externalAccountId]，setQueryData 只认精确 key，
    // 写 ["message", id] 只会造出一个没人订阅的幽灵条目（乐观更新全部失效、失败回滚也回滚不到）。
    // 这里用前缀匹配的 setQueriesData。
    qc.setQueriesData({ queryKey: ["message", id] }, (current: MailMessage | undefined) =>
      current ? updater(current) : current
    )
    qc.setQueriesData(
      { queryKey: ["messages"] },
      (current: InfiniteData<MailListResponse> | undefined) => {
        if (!current?.pages) return current
        return {
          ...current,
          pages: current.pages.map((page) => ({
            ...page,
            items: (page.items || []).map((message) =>
              message.id === id ? updater(message) : message
            ),
          })),
        }
      }
    )
    qc.setQueriesData(
      { queryKey: ["external-messages"] },
      (current: InfiniteData<MailListResponse> | undefined) => {
        if (!current?.pages) return current
        return {
          ...current,
          pages: current.pages.map((page) => ({
            ...page,
            items: (page.items || []).map((message) =>
              message.id === id ? updater(message) : message
            ),
          })),
        }
      }
    )
  }
  const star = useMutation({
    mutationFn: ({ id, starred }: { id: string; starred: boolean }) => api.star(id, starred),
    onMutate: async ({ id, starred }) => {
      // 列表/详情里可能还有在途请求，晚到的响应会把刚点出来的星标覆盖回去。
      await Promise.all([
        qc.cancelQueries({ queryKey: ["messages"] }),
        qc.cancelQueries({ queryKey: ["external-messages"] }),
        qc.cancelQueries({ queryKey: ["message"] }),
      ])
      const snapshot = snapshotMessageFields(id, ["isStarred"])
      updateCachedMessage(id, { isStarred: starred })
      return snapshot
    },
    onSuccess: async (_, variables) => {
      await qc.invalidateQueries({ queryKey: ["messages"] })
      // 外部本地视图用的是 ["external-messages"]，不失效它就只能等后台轮询。
      await qc.invalidateQueries({ queryKey: ["external-messages"] })
      await qc.invalidateQueries({ queryKey: ["mail-external-folders"] })
      await qc.invalidateQueries({ queryKey: ["message", variables.id] })
      await qc.invalidateQueries({ queryKey: ["mail-stats"] })
      await qc.invalidateQueries({ queryKey: ["labels"] })
    },
    onError: (error, variables, snapshot) => {
      restoreMessageFields(snapshot)
      toast({ title: uiText("操作失败"), description: errorMessage(error) })
    },
  })
  // 远端直连视图的星标：没有本地导入行，只能直接对远端 UID 写 \Flagged。
  const starExternal = useMutation({
    mutationFn: ({ id, remoteId, starred }: { id: string; remoteId: string; starred: boolean }) =>
      externalMessagesStoredLocally
        ? api.star(remoteId, starred)
        : api.externalStar(id, remoteId, starred),
    onMutate: async ({ remoteId, starred }) => {
      // 同上：远端直连视图也会读 ["messages"]/详情缓存，需要一并取消在途请求。
      await Promise.all([
        qc.cancelQueries({ queryKey: ["messages"] }),
        qc.cancelQueries({ queryKey: ["external-messages"] }),
        qc.cancelQueries({ queryKey: ["message"] }),
      ])
      const snapshot = snapshotMessageFields(remoteId, ["isStarred"])
      updateCachedMessage(remoteId, { isStarred: starred })
      return snapshot
    },
    onSuccess: async () => {
      await qc.invalidateQueries({ queryKey: ["external-messages"] })
      await qc.invalidateQueries({ queryKey: ["mail-external-folders"] })
      await qc.invalidateQueries({ queryKey: ["message"] })
      await qc.invalidateQueries({ queryKey: ["folders"] })
      await qc.invalidateQueries({ queryKey: ["mail-stats"] })
    },
    onError: (error, _variables, snapshot) => {
      restoreMessageFields(snapshot)
      toast({ title: uiText("操作失败"), description: errorMessage(error) })
    },
  })
  const toggleStar = (message: MailMessage) => {
    if (mailView === "external" && selectedExternalAccountId && !externalMessagesStoredLocally) {
      starExternal.mutate({
        id: selectedExternalAccountId,
        remoteId: message.id,
        starred: !message.isStarred,
      })
      return
    }
    star.mutate({ id: message.id, starred: !message.isStarred })
  }
  const deleteExternalAccount = useMutation({
    mutationFn: (id: string) => api.deleteExternalImapAccount(id),
    onSuccess: async (_data, id) => {
      setPendingConfirm(null)
      if (selectedExternalAccountId === id) {
        setSelectedExternalAccountId("")
        setMailView("folder")
        setFolder("Inbox")
        setSelectedId(null)
      }
      await qc.invalidateQueries({ queryKey: ["mail-external-accounts"] })
      await qc.invalidateQueries({ queryKey: ["mail-external-folders"] })
      await qc.invalidateQueries({ queryKey: ["external-messages"] })
      await qc.invalidateQueries({ queryKey: ["folders"] })
      toast({ title: uiText("外部邮箱已删除") })
    },
    onError: (error) =>
      toast({ title: uiText("删除外部邮箱失败"), description: errorMessage(error) }),
  })
  const markRead = useMutation({
    mutationFn: ({ id, read }: { id: string; read: boolean }) => api.markRead(id, read),
    onMutate: async ({ id, read }) => {
      await Promise.all([
        qc.cancelQueries({ queryKey: ["messages"] }),
        qc.cancelQueries({ queryKey: ["external-messages"] }),
        qc.cancelQueries({ queryKey: ["message"] }),
      ])
      if (!read) autoReadMessageRef.current = id
      const snapshot = snapshotMessageFields(id, ["isRead"])
      updateCachedMessage(id, { isRead: read })
      return snapshot
    },
    onSuccess: async (_, variables) => {
      // 乐观点已经把这封信的 isRead 写进列表缓存。这里不要再立刻重拉列表：
      // 详情自动补标的 effect 会把刚标出来的未读又打回已读；onMutate 已把 id
      // 记进 autoReadMessageRef 抑制那次补标。计数仍即时失效。
      // 服务端已确认：再写一次 isRead，防止在途的旧详情响应把乐观值覆盖回去。
      updateCachedMessage(variables.id, { isRead: variables.read })
      await qc.invalidateQueries({ queryKey: ["message", variables.id] })
      await qc.invalidateQueries({ queryKey: ["folders"] })
      await qc.invalidateQueries({ queryKey: ["mail-stats"] })
    },
    onError: (error, _variables, snapshot) => {
      restoreMessageFields(snapshot)
      toast({ title: uiText("操作失败"), description: errorMessage(error) })
    },
  })
  // useMutation 的 mutate 引用稳定，可安全放进通知 effect 依赖。
  const markReadMutate = markRead.mutate
  const markExternalRead = useMutation({
    mutationFn: ({ id, remoteId, read }: { id: string; remoteId: string; read: boolean }) =>
      externalMessagesStoredLocally
        ? api.markRead(remoteId, read)
        : api.markExternalRead(id, remoteId, read),
    onMutate: async ({ remoteId, read }) => {
      await Promise.all([
        qc.cancelQueries({ queryKey: ["messages"] }),
        qc.cancelQueries({ queryKey: ["external-messages"] }),
        qc.cancelQueries({ queryKey: ["message"] }),
      ])
      if (!read) autoReadMessageRef.current = remoteId
      const snapshot = snapshotMessageFields(remoteId, ["isRead"])
      updateCachedMessage(remoteId, { isRead: read })
      return snapshot
    },
    onSuccess: async () => {
      // 同上：列表靠 onMutate 乐观更新；远端刚 SetRead 完，立即重拉可能拿到
      // 旧的 \Seen 快照，把用户刚点的「未读」又覆盖回已读。
      await qc.invalidateQueries({ queryKey: ["message"] })
      await qc.invalidateQueries({ queryKey: ["mail-external-folders"] })
      await qc.invalidateQueries({ queryKey: ["folders"] })
      await qc.invalidateQueries({ queryKey: ["mail-stats"] })
    },
    onError: (error, _variables, snapshot) => {
      restoreMessageFields(snapshot)
      toast({ title: uiText("操作失败"), description: errorMessage(error) })
    },
  })
  const addLabel = useMutation({
    mutationFn: ({ id, label }: { id: string; label: MailLabel }) =>
      api.addLabel(id, { name: label.name, color: label.color }),
    onMutate: async ({ id, label }) => {
      // 与 star 一致：patchCachedMessage 会改写这三处缓存，在途响应必须一并取消。
      await Promise.all([
        qc.cancelQueries({ queryKey: ["messages"] }),
        qc.cancelQueries({ queryKey: ["external-messages"] }),
        qc.cancelQueries({ queryKey: ["message"] }),
      ])
      const snapshot = snapshotMessageFields(id, ["labels"])
      patchCachedMessage(id, (message) =>
        (message.labels || []).some(
          (item) =>
            item.id === label.id ||
            item.name.trim().toLowerCase() === label.name.trim().toLowerCase()
        )
          ? message
          : { ...message, labels: [...(message.labels || []), label] }
      )
      return snapshot
    },
    onError: (error, _vars, snapshot) => {
      restoreMessageFields(snapshot)
      toast({ title: uiText("添加标签失败"), description: errorMessage(error) })
    },
    onSettled: () => {
      qc.invalidateQueries({ queryKey: ["messages"] })
      qc.invalidateQueries({ queryKey: ["external-messages"] })
      qc.invalidateQueries({ queryKey: ["message"] })
      qc.invalidateQueries({ queryKey: ["labels"] })
    },
  })
  const removeLabel = useMutation({
    mutationFn: ({ id, labelId, labelName }: { id: string; labelId: string; labelName?: string }) =>
      api.removeLabel(id, labelId, labelName),
    onMutate: async ({ id, labelId, labelName }) => {
      await Promise.all([
        qc.cancelQueries({ queryKey: ["messages"] }),
        qc.cancelQueries({ queryKey: ["external-messages"] }),
        qc.cancelQueries({ queryKey: ["message"] }),
      ])
      const snapshot = snapshotMessageFields(id, ["labels"])
      const lowerName = (labelName || "").trim().toLowerCase()
      patchCachedMessage(id, (message) => ({
        ...message,
        labels: (message.labels || []).filter((item) =>
          lowerName ? item.name.trim().toLowerCase() !== lowerName : item.id !== labelId
        ),
      }))
      return snapshot
    },
    onError: (error, _vars, snapshot) => {
      restoreMessageFields(snapshot)
      toast({ title: uiText("移除标签失败"), description: errorMessage(error) })
    },
    onSettled: () => {
      qc.invalidateQueries({ queryKey: ["messages"] })
      qc.invalidateQueries({ queryKey: ["external-messages"] })
      qc.invalidateQueries({ queryKey: ["message"] })
      qc.invalidateQueries({ queryKey: ["labels"] })
    },
  })
  const createLabel = useMutation({
    mutationFn: (name: string) => api.createLabel({ mailboxId: activeMailboxId, name }),
    onMutate: async (name) => {
      await qc.cancelQueries({ queryKey: ["labels"] })
      const prevLabels = qc.getQueryData<ListResponse<MailLabel>>(["labels", activeMailboxId])
      const usedColors = new Set(
        (prevLabels?.items || []).map((item) => item.color).filter(Boolean)
      )
      let color = labelColorForIndex(0)
      for (let index = 0; index < 360; index++) {
        const candidate = labelColorForIndex(index)
        if (!usedColors.has(candidate)) {
          color = candidate
          break
        }
      }
      const tempLabel: MailLabel = { id: `temp-${Date.now()}`, name, color }
      qc.setQueryData<ListResponse<MailLabel>>(["labels", activeMailboxId], (current) =>
        current
          ? { ...current, items: [...(current.items || []), tempLabel] }
          : { items: [tempLabel] }
      )
      return { prevLabels }
    },
    onError: (error, _name, context) => {
      if (context?.prevLabels) qc.setQueryData(["labels", activeMailboxId], context.prevLabels)
      toast({ title: uiText("创建标签失败"), description: errorMessage(error) })
    },
    onSettled: () => qc.invalidateQueries({ queryKey: ["labels"] }),
  })
  const reorderLabels = useMutation({
    mutationFn: (labelIds: string[]) => api.reorderLabels({ mailboxId: activeMailboxId, labelIds }),
    onMutate: async (labelIds) => {
      await qc.cancelQueries({ queryKey: ["labels", activeMailboxId] })
      const previous = qc.getQueryData<ListResponse<MailLabel>>(["labels", activeMailboxId])
      qc.setQueryData<ListResponse<MailLabel>>(["labels", activeMailboxId], (current) => {
        if (!current?.items) return current
        const byID = new Map(current.items.map((item) => [item.id, item]))
        const ordered = labelIds.flatMap((id, index) => {
          const item = byID.get(id)
          return item ? [{ ...item, sortOrder: index + 1 }] : []
        })
        const remaining = current.items.filter((item) => !labelIds.includes(item.id))
        return { ...current, items: [...ordered, ...remaining] }
      })
      return { previous }
    },
    onError: (error, _labelIds, context) => {
      if (context?.previous) qc.setQueryData(["labels", activeMailboxId], context.previous)
      toast({ title: uiText("标签排序失败"), description: errorMessage(error) })
    },
    onSettled: () => qc.invalidateQueries({ queryKey: ["labels", activeMailboxId] }),
  })
  const updateLabel = useMutation({
    mutationFn: ({ id, name }: { id: string; name: string }) =>
      api.updateLabel(id, { mailboxId: activeMailboxId, name }),
    onSuccess: (label) => {
      qc.setQueryData<ListResponse<MailLabel>>(["labels", activeMailboxId], (current) =>
        current
          ? {
              ...current,
              items: (current.items || []).map((item) => (item.id === label.id ? label : item)),
            }
          : current
      )
      setLabelRename(null)
      toast({ title: uiText("标签已重命名") })
    },
    onError: (error) =>
      toast({ title: uiText("重命名标签失败"), description: errorMessage(error) }),
    onSettled: () => {
      qc.invalidateQueries({ queryKey: ["labels"] })
      qc.invalidateQueries({ queryKey: ["messages"] })
      qc.invalidateQueries({ queryKey: ["message"] })
    },
  })
  const deleteLabel = useMutation({
    mutationFn: (id: string) => api.deleteLabel(id, activeMailboxId),
    onMutate: async (id) => {
      await qc.cancelQueries({ queryKey: ["labels"] })
      await qc.cancelQueries({ queryKey: ["messages"] })
      await qc.cancelQueries({ queryKey: ["message"] })
      const prevLabelList = qc.getQueryData<ListResponse<MailLabel>>(["labels", activeMailboxId])
      // 详情缓存 key 是 ["message", id, view, externalAccountId]，setQueryData 只认精确
      // key：以前写 ["message", selectedId] 只会落进没人订阅的幽灵条目，已打开邮件上的
      // 标签要等 onSettled 的整体失效才消失。这里先记下每封受影响邮件原来的 labels，
      // 再逐封改缓存；回滚也只写回 labels 这一个字段，不会把同期成功的星标/已读一起打回。
      const touchedLabels = new Map<string, MailMessage["labels"]>()
      const noteMessage = (message?: MailMessage) => {
        if (!message?.labels?.some((label) => label.id === id)) return
        if (!touchedLabels.has(message.id)) touchedLabels.set(message.id, message.labels)
      }
      for (const [, message] of qc.getQueriesData<MailMessage>({ queryKey: ["message"] })) {
        noteMessage(message)
      }
      for (const [, list] of [
        ...qc.getQueriesData<InfiniteData<MailListResponse>>({ queryKey: ["messages"] }),
        ...qc.getQueriesData<InfiniteData<MailListResponse>>({ queryKey: ["external-messages"] }),
      ]) {
        for (const message of list?.pages?.flatMap((page) => page.items || []) || []) {
          noteMessage(message)
        }
      }
      const touchedMessageIDs = [...touchedLabels.keys()]
      qc.setQueryData<ListResponse<MailLabel>>(["labels", activeMailboxId], (current) =>
        current ? { ...current, items: (current.items || []).filter((l) => l.id !== id) } : current
      )
      for (const messageID of touchedMessageIDs) {
        patchCachedMessage(messageID, (message) => ({
          ...message,
          labels: (message.labels || []).filter((label) => label.id !== id),
        }))
      }
      return { prevLabelList, touchedLabels }
    },
    onSuccess: (_data, id) => {
      setPendingConfirm(null)
      if (mailView === "label" && selectedLabelId === id) {
        setMailView("folder")
        setFolder("Inbox")
        setSelectedLabelId("")
        setSelectedId(null)
      }
    },
    onError: (error, _id, context) => {
      setPendingConfirm(null)
      if (context?.prevLabelList)
        qc.setQueryData(["labels", activeMailboxId], context.prevLabelList)
      // 只写回 labels 字段：整行还原会把同期已经成功的星标/已读乐观更新一起打回。
      for (const [messageID, labels] of context?.touchedLabels || []) {
        updateCachedMessage(messageID, { labels })
      }
      void qc.invalidateQueries({ queryKey: ["messages"] })
      toast({ title: uiText("删除标签失败"), description: errorMessage(error) })
    },
    onSettled: () => {
      qc.invalidateQueries({ queryKey: ["labels"] })
      qc.invalidateQueries({ queryKey: ["messages"] })
      // 详情缓存键带 mailView/externalAccountId，精确键匹配不到；
      // 用前缀失效，否则删掉的标签会一直挂在已打开邮件上。
      qc.invalidateQueries({ queryKey: ["message"] })
    },
  })
  const del = useMutation({
    mutationFn: (id: string) => api.delete(id),
    onSuccess: async () => {
      setSelectedId(null)
      setPendingConfirm(null)
      await qc.invalidateQueries({ queryKey: ["messages"] })
      await qc.invalidateQueries({ queryKey: ["external-messages"] })
      await qc.invalidateQueries({ queryKey: ["mail-external-folders"] })
      await qc.invalidateQueries({ queryKey: ["folders"] })
      await qc.invalidateQueries({ queryKey: ["mail-stats"] })
      await qc.invalidateQueries({ queryKey: ["labels"] })
      toast({ title: uiText("已删除") })
    },
    onError: (error) => toast({ title: uiText("删除失败"), description: errorMessage(error) }),
  })
  const move = useMutation({
    mutationFn: ({
      id,
      folder,
      externalAccountId,
    }: {
      id: string
      folder: string
      externalAccountId?: string
    }) => api.move(id, folder, externalAccountId),
    onSuccess: async () => {
      setSelectedId(null)
      await qc.invalidateQueries({ queryKey: ["messages"] })
      await qc.invalidateQueries({ queryKey: ["external-messages"] })
      await qc.invalidateQueries({ queryKey: ["mail-external-folders"] })
      await qc.invalidateQueries({ queryKey: ["folders"] })
      await qc.invalidateQueries({ queryKey: ["mail-stats"] })
      await qc.invalidateQueries({ queryKey: ["labels"] })
      toast({ title: uiText("已移动") })
    },
    onError: (error) => toast({ title: uiText("移动失败"), description: errorMessage(error) }),
  })
  const cancelScheduledSend = useMutation({
    mutationFn: (item: ScheduledSend) => api.cancelScheduledSend(item.id),
    onMutate: (item) => setCancelingScheduledId(item.id),
    onSuccess: async (_, item) => {
      await qc.invalidateQueries({ queryKey: ["scheduled-sends"] })
      toast({ title: item.status === "failed" ? "已移除失败记录" : "已取消定时发送" })
    },
    onError: (error) =>
      toast({
        title: uiText("操作失败"),
        description: errorMessage(error),
      }),
    onSettled: () => setCancelingScheduledId(""),
  })
  const createFolder = useMutation({
    mutationFn: (name: string) => api.createFolder({ mailboxId: activeMailboxId, name }),
    onSuccess: (created) => {
      qc.invalidateQueries({ queryKey: ["folders"] })
      setFolderDialogOpen(false)
      openFolder(created.name)
      toast({ title: uiText("文件夹已创建") })
    },
    onError: (error) =>
      toast({
        title: uiText("创建文件夹失败"),
        description: errorMessage(error),
      }),
  })
  const renameFolder = useMutation({
    mutationFn: (input: { item: Extract<MailMenuItem, { type: "folder" }>; name: string }) =>
      api.renameFolder(input.item.folderId, input.name, activeMailboxId),
    onSuccess: async (renamed, input) => {
      setFolderRename(null)
      await qc.invalidateQueries({ queryKey: ["folders"] })
      await qc.invalidateQueries({ queryKey: ["mail-stats"] })
      if (mailView === "folder" && folder === input.item.folderName) {
        setFolder(renamed.name)
      } else {
        await qc.invalidateQueries({ queryKey: ["messages"] })
      }
      toast({ title: uiText("文件夹已重命名") })
    },
    onError: (error) =>
      toast({
        title: uiText("重命名文件夹失败"),
        description: errorMessage(error),
      }),
  })
  const reorderFolders = useMutation({
    mutationFn: (items: { id: string; sortOrder: number }[]) =>
      api.reorderFolders({
        mailboxId: activeMailboxId,
        folderIds: items.map((item) => item.id),
        folders: items,
      }),
    onMutate: async (items) => {
      await qc.cancelQueries({ queryKey: ["folders", activeMailboxId] })
      const previous = qc.getQueryData<ListResponse<MailFolder>>(["folders", activeMailboxId])
      qc.setQueryData<ListResponse<MailFolder>>(["folders", activeMailboxId], (current) => {
        if (!current?.items) return current
        const order = new Map(items.map((item) => [item.id, item.sortOrder]))
        return {
          ...current,
          items: current.items
            .map((item) =>
              order.has(item.id)
                ? { ...item, sortOrder: order.get(item.id) || item.sortOrder }
                : item
            )
            .sort(compareMailFolders),
        }
      })
      return { previous }
    },
    onError: (error, _items, context) => {
      if (context?.previous) qc.setQueryData(["folders", activeMailboxId], context.previous)
      toast({
        title: uiText("文件夹排序失败"),
        description: errorMessage(error),
      })
    },
    onSettled: () => qc.invalidateQueries({ queryKey: ["folders", activeMailboxId] }),
  })
  const reorderExternalAccounts = useMutation({
    mutationFn: (accountIds: string[]) => api.setExternalAccountOrder(accountIds),
    onMutate: async (accountIds) => {
      await qc.cancelQueries({ queryKey: ["mail-external-accounts"] })
      const previous = qc.getQueryData<ListResponse<ExternalImapAccount>>([
        "mail-external-accounts",
      ])
      qc.setQueryData<ListResponse<ExternalImapAccount>>(["mail-external-accounts"], (current) => {
        if (!current?.items) return current
        const byID = new Map(current.items.map((item) => [item.id, item]))
        const ordered = accountIds.flatMap((id) => {
          const item = byID.get(id)
          return item ? [item] : []
        })
        const remaining = current.items.filter((item) => !accountIds.includes(item.id))
        return { ...current, items: [...ordered, ...remaining] }
      })
      return { previous }
    },
    onError: (error, _ids, context) => {
      if (context?.previous) qc.setQueryData(["mail-external-accounts"], context.previous)
      toast({ title: uiText("外部邮箱排序失败"), description: errorMessage(error) })
    },
    onSettled: () => qc.invalidateQueries({ queryKey: ["mail-external-accounts"] }),
  })
  const deleteFolder = useMutation({
    mutationFn: (item: Extract<MailMenuItem, { type: "folder" }>) =>
      api.deleteFolder(item.folderId, activeMailboxId),
    onSuccess: async (result, item) => {
      setPendingConfirm(null)
      if (mailView === "folder" && folder === item.folderName) {
        setFolder("Inbox")
        setSelectedId(null)
      }
      await refreshMailData()
      const details: UiText[] = []
      if (result.moved > 0) details.push(uiMessage("已将 {0} 封邮件移回收件箱", [result.moved]))
      if (result.rules && result.rules.length > 0) {
        // 规则还会把新邮件搬进这个文件夹，ensureFolder 会把它重新建出来。
        details.push(
          uiMessage("仍有 {0} 条收件规则指向该文件夹（{1}），新邮件到达时会重新创建它", [
            result.rules.length,
            result.rules.join("、"),
          ])
        )
      }
      toast({
        title: uiText("文件夹已删除"),
        description: details.length > 0 ? { key: "", lines: details } : undefined,
      })
    },
    onError: (error) =>
      toast({
        title: uiText("删除文件夹失败"),
        description: errorMessage(error),
      }),
  })
  const retrySendQueue = useMutation({
    mutationFn: (item: SendQueueItem) => api.retrySendQueue(item.id),
    onMutate: (item) => setSendQueuePendingId(item.id),
    onSuccess: async () => {
      await qc.invalidateQueries({ queryKey: ["send-queue"] })
      await qc.invalidateQueries({ queryKey: ["send-queue-audit"] })
      toast({ title: uiText("已重新加入发送队列") })
    },
    onError: (error) =>
      toast({
        title: uiText("重试失败"),
        description: errorMessage(error),
      }),
    onSettled: () => setSendQueuePendingId(""),
  })
  const cancelSendQueue = useMutation({
    mutationFn: (item: SendQueueItem) => api.cancelSendQueue(item.id),
    onMutate: (item) => setSendQueuePendingId(item.id),
    onSuccess: async () => {
      await qc.invalidateQueries({ queryKey: ["send-queue"] })
      await qc.invalidateQueries({ queryKey: ["send-queue-audit"] })
      toast({ title: uiText("已取消发送任务") })
    },
    onError: (error) =>
      toast({
        title: uiText("取消失败"),
        description: errorMessage(error),
      }),
    onSettled: () => setSendQueuePendingId(""),
  })
  const clearSendQueue = useMutation({
    mutationFn: () => api.clearSendQueue(),
    onSuccess: async (result) => {
      await qc.invalidateQueries({ queryKey: ["send-queue"] })
      await qc.invalidateQueries({ queryKey: ["send-queue-audit"] })
      if (result.cleared === 0) {
        toast({
          title: uiText("没有可清理的发送任务"),
          description:
            result.sending > 0
              ? uiMessage("另有 {0} 条正在发送，无法清空", [result.sending])
              : undefined,
        })
        return
      }
      toast({
        title: uiText("已清空发送队列"),
        description:
          result.canceled > 0
            ? uiMessage("已取消 {0} 条待发送任务，共清理 {1} 条记录", [
                result.canceled,
                result.cleared,
              ])
            : uiMessage("已清理 {0} 条已完成的发送记录", [result.cleared]),
      })
    },
    onError: (error) =>
      toast({
        title: uiText("清空发送队列失败"),
        description: errorMessage(error),
      }),
  })
  const confirmClearSendQueue = () => {
    setPendingConfirm({
      destructive: true,
      title: uiText("清空发送队列？"),
      description: uiText(
        "将取消当前邮箱所有排队中和发送失败的任务，并清除队列内的已发送/已取消历史记录；正在发送的任务不受影响。"
      ),
      confirmText: "清空发送队列",
      onConfirm: () => {
        setPendingConfirm(null)
        clearSendQueue.mutate()
      },
    })
  }
  const batchCancelSendQueue = useMutation({
    mutationFn: async (items: SendQueueItem[]) => {
      let failed = 0
      await runWithConcurrency(items, 4, async (item) => {
        try {
          await api.cancelSendQueue(item.id)
        } catch {
          failed++
        }
      })
      return { count: items.length - failed, failed, total: items.length }
    },
    onSuccess: async ({ count, failed }) => {
      await qc.invalidateQueries({ queryKey: ["send-queue"] })
      await qc.invalidateQueries({ queryKey: ["send-queue-audit"] })
      toast({
        title: failed > 0 ? uiText("部分任务取消失败") : uiText("已批量取消任务"),
        description:
          failed > 0 ? uiMessage("成功 {0} 条，失败 {1} 条", [count, failed]) : undefined,
      })
    },
  })
  const batchCancelScheduled = useMutation({
    mutationFn: async (items: ScheduledSend[]) => {
      let failed = 0
      await runWithConcurrency(items, 4, async (item) => {
        try {
          await api.cancelScheduledSend(item.id)
        } catch {
          failed++
        }
      })
      return { count: items.length - failed, failed }
    },
    onSuccess: async ({ count, failed }) => {
      await qc.invalidateQueries({ queryKey: ["scheduled-sends"] })
      toast({
        title: failed > 0 ? uiText("部分任务取消失败") : uiText("已批量取消定时邮件"),
        description:
          failed > 0 ? uiMessage("成功 {0} 条，失败 {1} 条", [count, failed]) : undefined,
      })
    },
  })

  const clearFolder = useMutation({
    mutationFn: async (payload: Parameters<typeof api.clearFolder>[0]) => {
      let total = 0
      let remaining = 1
      // 服务端每批最多 200 封（要删 maildir 文件和远端 IMAP），按 remaining 续调；
      // 某轮一封都没清掉就停下，避免失败邮件把循环打满。
      for (let attempt = 0; attempt < 200 && remaining > 0; attempt++) {
        const result = await api.clearFolder(payload)
        total += result.cleared
        remaining = result.remaining
        if (result.cleared === 0) break
      }
      return { count: total, remaining }
    },
    onSuccess: async ({ count, remaining }) => {
      setCompactSelectedIds([])
      if (selectedId) setSelectedId(null)
      await refreshMailData()
      toast({
        title: remaining > 0 ? uiText("部分邮件未能清空") : uiText("已清空文件夹"),
        description:
          remaining > 0
            ? uiMessage("已永久删除 {0} 封，剩余 {1} 封删除失败，请稍后重试", [count, remaining])
            : uiMessage("已永久删除 {0} 封邮件，无法恢复", [count]),
      })
    },
    onError: (error) =>
      toast({
        title: uiText("清空文件夹失败"),
        description: errorMessage(error),
      }),
  })
  function confirmBatchCancelScheduled(items: ScheduledSend[]) {
    if (batchCancelScheduled.isPending || items.length === 0) return
    setPendingConfirm({
      destructive: true,
      title: uiText("取消选中的定时邮件？"),
      description: uiMessage(
        "将取消选中的 {0} 封定时邮件（仅取消等待中/失败的任务，其余自动跳过）。",
        [items.length]
      ),
      confirmText: "取消任务",
      onConfirm: () => {
        setPendingConfirm(null)
        batchCancelScheduled.mutate(items)
      },
    })
  }
  function confirmBatchCancelSendQueue(items: SendQueueItem[]) {
    if (batchCancelSendQueue.isPending || items.length === 0) return
    setPendingConfirm({
      destructive: true,
      title: uiText("取消选中的发送任务？"),
      description: uiMessage("将取消选中的 {0} 条排队中/失败任务（其余状态自动跳过）。", [
        items.length,
      ]),
      confirmText: "取消任务",
      onConfirm: () => {
        setPendingConfirm(null)
        batchCancelSendQueue.mutate(items)
      },
    })
  }

  const markAllRead = useMutation({
    mutationFn: async (items: MailMessage[]) => {
      // 文件夹视图下点「全部已读」要真的把整个文件夹标掉，而不是只标当前页；
      // 星标/标签视图没有单一文件夹语义，仍回退为逐封标记当前列表。
      if (mailView === "folder" && folder && activeMailboxId) {
        let total = 0
        let remaining = 1
        // 服务端一次最多 500 封（逐封重命名 maildir 文件），这里续调到清空；
        // 上限 100 轮 = 5 万封，兜住异常情况下无限循环。
        for (let attempt = 0; attempt < 100 && remaining > 0; attempt++) {
          const result = await api.readAllFolder(activeMailboxId, folder)
          total += result.updated
          remaining = result.remaining
          // 有邮件的 raw_path 失效或不在 Maildir 根目录时，服务端会拒绝
          // 只改库；这批一个字都没更新就停下，别连续打 100 次。
          if (result.updated === 0) break
        }
        return { count: total, remaining, folder: true }
      }
      const unread = items.filter((message) => !message.isRead)
      // 非文件夹视图没有整箱接口，只能逐封标。以前任何一封失败都会让整个
      // mutation reject：前面已经标成功的部分不刷新、不提示，用户再点一次
      // 又会把剩下的重打一遍。这里逐封吞错并计数，最后按「成功 N / 失败 M」
      // 汇报，部分成功也刷新列表。
      let failed = 0
      await runWithConcurrency(unread, 4, async (message) => {
        try {
          await api.markRead(message.id, true)
        } catch {
          failed++
        }
      })
      return { count: unread.length - failed, remaining: failed, folder: false }
    },
    onSuccess: async ({ count, remaining, folder: wholeFolder }) => {
      await qc.invalidateQueries({ queryKey: ["messages"] })
      await qc.invalidateQueries({ queryKey: ["folders"] })
      await qc.invalidateQueries({ queryKey: ["mail-stats"] })
      await qc.invalidateQueries({ queryKey: ["labels"] })
      // 外部视图的「当前页标为已读」走的是同一段逐封标记；它的列表与账号
      // 文件夹徽标用另外两套 queryKey，不失效就只剩行仍是未读、徽标不变，
      // 要等自动探针（或关掉自动刷新后永远不动）。
      await qc.invalidateQueries({ queryKey: ["external-messages"] })
      await qc.invalidateQueries({ queryKey: ["mail-external-folders"] })
      toast({
        title:
          remaining > 0
            ? wholeFolder
              ? uiMessage("已标记 {0} 封，{1} 封文件状态异常未处理", [count, remaining])
              : uiMessage("已标记 {0} 封，{1} 封标记失败，请稍后重试", [count, remaining])
            : count > 0
              ? uiMessage("已标记 {0} 封邮件为已读", [count])
              : "当前没有未读邮件",
      })
    },
    onError: (error) => toast({ title: uiText("操作失败"), description: errorMessage(error) }),
  })

  React.useEffect(() => {
    if (!mailboxList.isSuccess) return
    const items = mailboxList.data?.items || []
    if (items.length === 0) {
      if (selectedMailboxId) {
        setSelectedMailboxId("")
        setSelectedId(null)
      }
      removeMailStorage(SELECTED_MAILBOX_STORAGE_KEY)
      return
    }
    if (
      !selectedMailboxId ||
      (selectedMailboxId === ALL_MAILBOXES_ID
        ? !items.some((item) => item.access !== "read")
        : !items.some((item) => item.id === selectedMailboxId))
    ) {
      setSelectedMailboxId(items[0].id)
    }
  }, [mailboxList.isSuccess, mailboxList.data?.items, selectedMailboxId])

  const pendingOpenIdRef = React.useRef<string | null>(null)

  React.useEffect(() => {
    if (selectedMailboxId) writeMailStorage(SELECTED_MAILBOX_STORAGE_KEY, selectedMailboxId)
    else removeMailStorage(SELECTED_MAILBOX_STORAGE_KEY)
  }, [selectedMailboxId])

  React.useEffect(() => {
    if (!selectedMailboxId) return
    const navigation: MailNavigationState = {
      mailboxId: selectedMailboxId,
      mailView,
      folder,
      selectedLabelId,
      selectedExternalAccountId,
      externalFolder,
      mailFilter,
      query,
    }
    writeMailStorage(MAIL_NAVIGATION_STORAGE_KEY, JSON.stringify(navigation))
  }, [
    selectedMailboxId,
    mailView,
    folder,
    selectedLabelId,
    selectedExternalAccountId,
    externalFolder,
    mailFilter,
    query,
  ])

  React.useEffect(() => {
    // 从星标/标签/定时视图点「新邮件」通知时，openFirstMessage 会先把
    // mailView 切回 folder，这个 effect 又会把刚选中的邮件清掉，
    // 结果只切了视图、详情没打开。用一个一次性 pending 值把它带过去。
    const pending = pendingOpenIdRef.current
    pendingOpenIdRef.current = null
    const previousMailView = previousMailViewRef.current
    previousMailViewRef.current = mailView
    if (pending) {
      setSelectedId(pending)
      return
    }
    setSelectedId(null)
    // 首次挂载是从 localStorage 恢复的状态，不能把保存的筛选也重置掉。
    if (previousMailView !== null && previousMailView !== mailView) setMailFilter("all")
  }, [mailView])

  React.useEffect(() => {
    if (!deepLinkMailboxId || !deepLinkMessageId || !mailboxList.isSuccess) return
    const target = mailboxList.data?.items.find((item) => item.id === deepLinkMailboxId)
    if (!target) {
      toast({
        title: uiText("无法打开邮件"),
        description: uiText("邮件链接无效或当前账号无权访问"),
      })
      const next = new URLSearchParams(urlParams)
      next.delete("mailboxId")
      next.delete("messageId")
      next.delete("externalAccountId")
      setURLParams(next, { replace: true })
      return
    }
    if (selectedMailboxId !== target.id) {
      setSelectedMailboxId(target.id)
      return
    }
    if (deepLinkExternalAccountId) {
      // 外部邮箱导入的邮件必须走 external 视图，否则详情接口按普通邮件读会 404。
      if (mailView !== "external" || selectedExternalAccountId !== deepLinkExternalAccountId) {
        // 切 mailView 会触发清空 selectedId 的 effect，用 pending 把要打开的邮件带过去。
        pendingOpenIdRef.current = deepLinkMessageId
        setSelectedLabelId("")
        setSelectedExternalAccountId(deepLinkExternalAccountId)
        setMailView("external")
        return
      }
      setSelectedId(deepLinkMessageId)
      const next = new URLSearchParams(urlParams)
      next.delete("mailboxId")
      next.delete("messageId")
      next.delete("externalAccountId")
      setURLParams(next, { replace: true })
      return
    }
    if (mailView !== "folder" || folder !== "Inbox") {
      setSelectedExternalAccountId("")
      setSelectedLabelId("")
      setMailView("folder")
      setFolder("Inbox")
      setMailFilter("all")
      return
    }
    setSelectedId(deepLinkMessageId)
    const next = new URLSearchParams(urlParams)
    next.delete("mailboxId")
    next.delete("messageId")
    setURLParams(next, { replace: true })
  }, [
    deepLinkExternalAccountId,
    deepLinkMailboxId,
    deepLinkMessageId,
    folder,
    mailView,
    mailboxList.data?.items,
    mailboxList.isSuccess,
    selectedExternalAccountId,
    selectedMailboxId,
    setURLParams,
    toast,
    urlParams,
  ])

  React.useEffect(() => {
    applyTheme(darkMode, themeMountedRef.current)
    themeMountedRef.current = true
  }, [darkMode])

  React.useEffect(() => {
    const unlock = () => {
      const AudioContextCtor =
        window.AudioContext ||
        (window as unknown as { webkitAudioContext?: typeof AudioContext }).webkitAudioContext
      if (AudioContextCtor && !mailAudioContextRef.current) {
        const ctx = new AudioContextCtor()
        mailAudioContextRef.current = ctx
        if (ctx.state === "suspended") void ctx.resume()
      }
      if ("Notification" in window && Notification.permission === "default") {
        void Notification.requestPermission().catch(() => undefined)
      }
    }
    window.addEventListener("pointerdown", unlock, { once: true })
    window.addEventListener("keydown", unlock, { once: true })
    return () => {
      window.removeEventListener("pointerdown", unlock)
      window.removeEventListener("keydown", unlock)
    }
  }, [])

  React.useEffect(() => {
    if (!activeMailboxId || !notificationItems) return
    const items = notificationItems
    const latest = items[0]
    const nextState = { latestId: latest?.id || "", latestReceivedAt: latest?.receivedAt || "" }
    const prevState = mailNotifyStateRef.current[activeMailboxId]
    if (!prevState) {
      mailNotifyStateRef.current[activeMailboxId] = nextState
      return
    }
    if (nextState.latestReceivedAt < prevState.latestReceivedAt) return
    const newMessages = items.filter(
      (item) => item.receivedAt > prevState.latestReceivedAt && item.id !== prevState.latestId
    )
    mailNotifyStateRef.current[activeMailboxId] = nextState
    if (newMessages.length === 0) return

    void qc.invalidateQueries({ queryKey: ["folders"] })
    void qc.invalidateQueries({ queryKey: ["mail-stats"] })
    void qc.invalidateQueries({ queryKey: ["labels"] })

    const first = newMessages[0]
    const firstSender = senderDisplayName(first)
    const title =
      newMessages.length > 1
        ? uiMessage("收到 {0} 封新邮件", [newMessages.length])
        : uiMessage("新邮件：{0}", [first.subject || uiMessage("(无主题)")])
    const description =
      newMessages.length > 1
        ? uiMessage("{0} 等发来新邮件", [firstSender])
        : uiMessage("{0}", [`${firstSender}${first.snippet ? ` · ${first.snippet}` : ""}`])
    const openFirstMessage = () => {
      // 已经在 folder 视图时 setMailView("folder") 是 no-op，消费 pending 的
      // effect 不会重跑 —— 这个 id 会留到下一次切视图，把上一封通知的邮件重开，
      // 还会因提前 return 跳过 setMailFilter("all") 留下旧筛选。
      if (mailViewRef.current !== "folder") pendingOpenIdRef.current = first.id
      setMailView("folder")
      setFolder("Inbox")
      // 无条件选中：toast 是模块级稳定函数，闭包里的 mailView 可能还是通知创建时的值，
      // 之前用 mailView === "folder" 做守卫，切过视图后点通知就什么都不发生。
      setSelectedId(first.id)
      markReadMutate({ id: first.id, read: true })
    }
    toast({
      title,
      description,
      onClick: openFirstMessage,
      onKeyDown: (event) => {
        if (event.key === "Enter" || event.key === " ") {
          event.preventDefault()
          openFirstMessage()
        }
      },
      role: "button",
      tabIndex: 0,
    })
    playIncomingMailSound(mailAudioContextRef)
    const notification = showSystemNotification(uiText(title), {
      body: uiText(description),
      tag: `blue-mail-mail-${activeMailboxId}`,
    })
    if (notification) {
      notification.onclick = () => {
        window.focus()
        openFirstMessage()
        notification.close()
      }
    }
  }, [activeMailboxId, markReadMutate, notificationItems, qc, toast])

  React.useEffect(() => {
    let source: EventSource | null = null
    let closed = false
    let attempts = 0
    let timer: number | undefined
    const connect = () => {
      source = new EventSource("/api/events", { withCredentials: true })
      source.addEventListener("sync", () => {
        qc.invalidateQueries({ queryKey: ["folders"] })
        qc.invalidateQueries({ queryKey: ["mail-stats"] })
        qc.invalidateQueries({ queryKey: ["labels"] })
        qc.invalidateQueries({ queryKey: ["mail-notifications"] })
        // 新邮件/已读状态变化必须让列表和详情失效；只刷侧栏角标会造成
        // 「角标变了但收件箱不动」的假死。
        qc.invalidateQueries({ queryKey: ["messages"] })
        qc.invalidateQueries({ queryKey: ["message"] })
        // 会话面板单独一条 query（["message-thread", id]），前缀加不上 ["message"]；
        // 不失效的话同会话邮件数与列表项要等重新打开才会更新。
        qc.invalidateQueries({ queryKey: ["message-thread"] })
        // 外部镜像后台同步导入新邮件时，服务端广播的就是这条 sync；外部列表与
        // 账号文件夹徽标用的是独立 query key，不失效的话正在看的外部文件夹
        // 只能等自动刷新（关闭自动刷新时永远不动）。
        qc.invalidateQueries({ queryKey: ["external-messages"] })
        qc.invalidateQueries({ queryKey: ["mail-external-folders"] })
      })
      source.onopen = () => {
        attempts = 0
      }
      source.onerror = () => {
        // 浏览器默认每 3 秒无限重连；登录过期或网关挂掉时会一直打点。
        // 这里主动关掉，按 3s→6s→12s→24s→60s 退避重建。
        source?.close()
        if (closed) return
        attempts += 1
        const delay = Math.min(60000, 3000 * 2 ** Math.min(attempts - 1, 4))
        timer = window.setTimeout(connect, delay)
      }
    }
    connect()
    return () => {
      closed = true
      window.clearTimeout(timer)
      source?.close()
    }
  }, [qc])

  React.useEffect(() => {
    if (
      !mailRefreshInterval ||
      !activeMailboxId ||
      !canReadMail ||
      mailView === "scheduled" ||
      mailView === "sendQueue"
    )
      return
    if (mailView === "label" && !selectedLabelId) return
    if (mailView === "external" && (!externalImapEnabled || !selectedExternalAccountId)) return

    let stopped = false
    let inFlight = false
    const probeFirstPage = async () => {
      // 后台标签页不轮询：没人看得见列表变化，白白每 30~60 秒打一次 API
      // （常驻标签页一天就是上千次请求）。切回前台时下面会立刻补一次。
      if (document.hidden) return
      if (inFlight) return
      inFlight = true
      setListAutoRefreshing(true)
      try {
        const queryKey =
          mailView === "external"
            ? [
                "external-messages",
                selectedExternalAccountId,
                externalFolder,
                debouncedQuery,
                messagePageSize,
                mailFilter,
              ]
            : [
                "messages",
                activeMailboxId,
                mailView,
                folder,
                selectedLabelId,
                debouncedQuery,
                messagePageSize,
                mailFilter,
              ]
        const nextPage =
          mailView === "external"
            ? await api.externalMessages(
                selectedExternalAccountId,
                externalFolder,
                "",
                debouncedQuery,
                messagePageSize,
                mailFilter
              )
            : mailView === "starred"
              ? await api.starredMessages(
                  debouncedQuery,
                  "",
                  activeMailboxId,
                  messagePageSize,
                  mailFilter
                )
              : mailView === "label"
                ? await api.labelMessages(
                    selectedLabelId,
                    debouncedQuery,
                    "",
                    activeMailboxId,
                    messagePageSize,
                    mailFilter
                  )
                : await api.messages(
                    folder,
                    debouncedQuery,
                    "",
                    activeMailboxId,
                    messagePageSize,
                    mailFilter
                  )
        const current = qc.getQueryData<InfiniteData<MailListResponse>>(queryKey)
        if (current?.pages[0] && JSON.stringify(current.pages[0]) !== JSON.stringify(nextPage)) {
          await qc.invalidateQueries({ queryKey, exact: true })
        }
      } catch {
        // A transient probe failure should not replace the currently displayed mailbox data.
      } finally {
        inFlight = false
        if (!stopped) {
          window.setTimeout(() => {
            if (!stopped) setListAutoRefreshing(false)
          }, 600)
        }
      }
    }
    const timer = window.setInterval(() => void probeFirstPage(), mailRefreshInterval)
    const onVisibilityChange = () => {
      if (!document.hidden) void probeFirstPage()
    }
    document.addEventListener("visibilitychange", onVisibilityChange)
    return () => {
      stopped = true
      window.clearInterval(timer)
      document.removeEventListener("visibilitychange", onVisibilityChange)
      setListAutoRefreshing(false)
    }
  }, [
    activeMailboxId,
    canReadMail,
    externalFolder,
    externalImapEnabled,
    folder,
    mailFilter,
    mailRefreshInterval,
    mailView,
    messagePageSize,
    qc,
    debouncedQuery,
    selectedExternalAccountId,
    selectedLabelId,
  ])

  const selected = detail.data
  const messagePages =
    (mailView === "external" ? externalMessages.data?.pages : messages.data?.pages) || []
  const currentMessagePage = messagePages[messagePageIndex] || messagePages[0]
  // 查询出错时不能继续展示上一份结果（placeholderData 留下的旧列表），否则
  // 无效搜索看起来像「返回了全部邮件」；出错只显示下方的错误状态。
  const messageListError = mailView === "external" ? externalMessages.isError : messages.isError
  const allMessages = React.useMemo(
    () => (messageListError ? [] : currentMessagePage?.items || []),
    [messageListError, currentMessagePage?.items]
  )
  const messageTotalCount = currentMessagePage?.totalCount
  // 搜索条件变化后，旧的选中邮件若不在新结果中就清空，避免详情区像是命中了搜索。
  const selectionQueryRef = React.useRef(debouncedQuery)
  const messagesSettled =
    !!currentMessagePage && !messages.isFetching && !externalMessages.isFetching
  React.useEffect(() => {
    if (selectionQueryRef.current === debouncedQuery || !messagesSettled) return
    selectionQueryRef.current = debouncedQuery
    if (selectedId && !allMessages.some((message) => message.id === selectedId)) {
      setSelectedId(null)
    }
  }, [allMessages, debouncedQuery, messagesSettled, selectedId])
  React.useEffect(() => {
    if (
      messagePageIndex > 0 &&
      currentMessagePage &&
      (currentMessagePage.items?.length || 0) === 0
    ) {
      setMessagePageIndex((page) => Math.max(0, page - 1))
    }
  }, [currentMessagePage, messagePageIndex])
  // 页数收缩（末页批量删除、另一端删信后刷新）时索引要跟着回退：留在旧值会让
  // currentMessagePage 回退去渲染第 1 页，页脚却按旧索引显示「31–30 / 30」。
  React.useEffect(() => {
    if (messagePages.length === 0) return
    setMessagePageIndex((page) => clampPageIndex(page, messagePages.length))
  }, [messagePages.length])
  // 深链（Telegram 推送里的「打开邮件」）与会话面板会直接 setSelectedId，绕过
  // openMessage 的「列表行未读 → 标已读」分支；那条路拿不到行对象，正文读完
  // 角标却不减、刷新后仍是未读。详情回来看服务端状态补一次；同一个 id 只补一次，
  // 失败不自动重试（避免每轮渲染都打接口，切走再回来会重试）。
  React.useEffect(() => {
    // 切换邮件时清掉上一封的守卫：上一封标记失败后，即使中间打开的是已读邮件，
    // 切回来也能重新尝试；同一封失败期间则不会因缓存回滚而立即重试。
    if (autoReadMessageRef.current && autoReadMessageRef.current !== selectedId) {
      autoReadMessageRef.current = ""
    }
  }, [selectedId])
  React.useEffect(() => {
    const message = detail.data
    if (!message || message.isRead) return
    if (!canOrganizeSelectedMailbox || !externalReadStateWritable) return
    if (autoReadMessageRef.current === message.id) return
    autoReadMessageRef.current = message.id
    if (mailView === "external" && selectedExternalAccountId)
      markExternalRead.mutate({ id: selectedExternalAccountId, remoteId: message.id, read: true })
    else if (mailView !== "external") markRead.mutate({ id: message.id, read: true })
  }, [
    detail.data,
    mailView,
    selectedExternalAccountId,
    canOrganizeSelectedMailbox,
    externalReadStateWritable,
    markExternalRead,
    markRead,
  ])
  const visibleMessages = allMessages.filter((message) => {
    if (mailFilter === "unread") return !message.isRead
    if (mailFilter === "starred") return message.isStarred
    if (mailFilter === "attachments") return message.hasAttachments
    return true
  })
  // 「全部邮件」里不同邮箱可能撞同一发件人/主题，给每行补上所属邮箱地址便于区分。
  const mailboxAddressById = React.useMemo(
    () => new Map((mailboxList.data?.items || []).map((item) => [item.id, item.address])),
    [mailboxList.data?.items]
  )
  const displayedMessages = allMailboxesView
    ? visibleMessages.map((message) => ({
        ...message,
        mailboxAddress: message.mailboxAddress || mailboxAddressById.get(message.mailboxId || ""),
      }))
    : visibleMessages
  const unreadCount = allMessages.filter((message) => !message.isRead).length
  const starredCount =
    mailStats.data?.starredMessages ?? (mailView === "starred" ? allMessages.length : 0)
  const scheduledItems = React.useMemo(
    () => scheduledSends.data?.items || [],
    [scheduledSends.data?.items]
  )
  const scheduledDraftIds = new Set(
    scheduledItems
      .map((item) => item.draftId)
      .filter((draftId): draftId is string => Boolean(draftId))
  )
  const scheduledCount = scheduledItems.length
  const scheduledQuery = query.trim().toLowerCase()
  React.useEffect(() => {
    setScheduledPageIndex(0)
  }, [scheduledStatusFilter, query, activeMailboxId])
  const filteredScheduledItems = React.useMemo(
    () =>
      scheduledItems.filter((item) => {
        if (scheduledStatusFilter !== "all" && item.status !== scheduledStatusFilter) {
          return false
        }
        if (!scheduledQuery) return true
        return [item.subject, item.snippet, ...(item.to || [])]
          .join(" ")
          .toLowerCase()
          .includes(scheduledQuery)
      }),
    [scheduledItems, scheduledQuery, scheduledStatusFilter]
  )
  const visibleScheduledItems = filteredScheduledItems.slice(
    scheduledPageIndex * scheduledPageSize,
    scheduledPageIndex * scheduledPageSize + scheduledPageSize
  )
  const sendQueueItems = sendQueue.data?.items || []
  const sendQueueTotal = sendQueue.data?.total ?? sendQueueItems.length
  const sendQueuePageCount = Math.max(1, Math.ceil(sendQueueTotal / sendQueuePageSize))
  React.useEffect(() => {
    if (sendQueuePageIndex > 0 && sendQueuePageIndex >= sendQueuePageCount) {
      setSendQueuePageIndex(Math.max(0, sendQueuePageCount - 1))
    }
  }, [sendQueuePageCount, sendQueuePageIndex])
  const sendQueueCount =
    sendQueue.data?.activeCount ??
    sendQueueItems.filter(
      (item) => item.status === "failed" || item.status === "queued" || item.status === "sending"
    ).length
  const visibleSendQueueItems = sendQueueItems
  const includeStarredView =
    selectedMailboxOwned ||
    selectedMailbox?.shareScope === "all" ||
    !!selectedMailbox?.shareIncludesStarred
  const mailMenuItems = buildMailMenuItems(
    effectiveFolders,
    allMailboxesView ? 0 : starredCount,
    allMailboxesView || includeStarredView,
    allMailboxesView
      ? false
      : selectedMailbox?.access === "read" && selectedMailbox.shareScope === "custom",
    allMailboxesView || !canScheduleSelectedMailbox ? 0 : scheduledCount,
    !allMailboxesView && canScheduleSelectedMailbox,
    allMailboxesView || !canViewSendQueue ? 0 : sendQueueCount,
    !allMailboxesView && canViewSendQueue
  )
  const externalAccountItems = externalImapEnabled ? externalMailAccounts.data?.items || [] : []
  const externalFolderItems = externalImapEnabled ? externalFolders.data?.items || [] : []
  // 标题要跟侧栏一致：远端原名（[Gmail]/垃圾邮件）只用于接口参数，展示走 displayName。
  const selectedExternalFolderItem = externalFolderItems.find(
    (item) => item.name === externalFolder
  )
  // 批量菜单按当前文件夹切换「移入/移出」语义。外部视图的 externalFolder 是远端
  // 原名，isTrashFolder 等只认镜像名；合成等价镜像名后，回收站里的批量删除才会
  // 显示「彻底删除」而不是「移入回收站」，菜单方向也才对。
  const currentBulkFolder =
    mailView === "external"
      ? externalBulkFolderName(selectedExternalAccount?.name || "", selectedExternalFolderItem)
      : folder
  const externalFolderTitle = (() => {
    if (selectedExternalFolderItem) {
      const label =
        folderLabels[selectedExternalFolderItem.role] ||
        folderLabels[selectedExternalFolderItem.name]
      return label
        ? uiText(label)
        : selectedExternalFolderItem.displayName || selectedExternalFolderItem.name
    }
    return folderLabels[externalFolder] ? uiText(folderLabels[externalFolder]) : externalFolder
  })()
  const labelItems = allMailboxesView ? allLabels.data?.items || [] : labels.data?.items || []
  const selectedLabel = labelItems.find((item) => item.id === selectedLabelId)
  const viewTitle = allMailboxesView
    ? mailView === "starred"
      ? uiText("星标邮件")
      : mailView === "label"
        ? selectedLabel?.name || uiText("标签")
        : folderLabels[folder]
          ? uiText(folderLabels[folder])
          : folder
    : mailView === "external"
      ? `${selectedExternalAccount?.name || uiText("外部邮箱")} · ${externalFolderTitle}`
      : mailView === "sendQueue"
        ? uiText("发送队列")
        : mailView === "scheduled"
          ? uiText("定时发送")
          : mailView === "starred"
            ? uiText("星标邮件")
            : mailView === "label"
              ? selectedLabel?.name || uiText("标签")
              : folderLabels[folder]
                ? uiText(folderLabels[folder])
                : folder
  const emptyMessage = getEmptyMessage(
    mailView,
    mailView === "external" ? externalFolder : folder,
    allMessages.length,
    debouncedQuery.trim() !== "",
    mailFilter !== "all"
  )
  // 当前是否处于可清空的回收站/垃圾邮件视图；搜索或星标/附件筛选下不提供整箱清空。
  const clearableFolderTarget = (() => {
    if (!canOrganizeCurrentView || !activeMailboxId || query.trim() !== "") return null
    if (mailFilter !== "all") return null
    if (mailView === "folder" && (isTrashFolder(folder) || isSpamFolder(folder))) {
      const currentFolderItem = (folders.data?.items || []).find((item) => item.name === folder)
      if (!currentFolderItem) return null
      const isTrash = isTrashFolder(folder)
      return {
        isTrash,
        label: isTrash ? uiText("清空已删除邮件") : uiText("清空垃圾邮件"),
        title: isTrash ? uiText("清空已删除邮件？") : uiText("清空垃圾邮件？"),
        payload: { folderId: currentFolderItem.id, mailboxId: activeMailboxId },
      }
    }
    if (mailView === "external" && selectedExternalAccountId && selectedExternalFolderItem) {
      const role = (selectedExternalFolderItem.role || "").trim().toLowerCase()
      const lowerRemote = (externalFolder || "").trim().toLowerCase()
      const isTrashView =
        role === "trash" ||
        (!role && isTrashFolder(currentBulkFolder)) ||
        (!role && lowerRemote === "trash")
      const isSpamView =
        role === "spam" ||
        role === "junk" ||
        (!isTrashView &&
          (isSpamFolder(currentBulkFolder) || ["spam", "junk", "junk email"].includes(lowerRemote)))
      if (!isTrashView && !isSpamView) return null
      return {
        isTrash: isTrashView,
        label: isTrashView ? uiText("清空已删除邮件") : uiText("清空垃圾邮件"),
        title: isTrashView ? uiText("清空已删除邮件？") : uiText("清空垃圾邮件？"),
        payload: {
          mailboxId: activeMailboxId,
          externalAccountId: selectedExternalAccountId,
          remoteFolder: externalFolder,
        },
      }
    }
    return null
  })()
  function confirmClearCurrentFolder() {
    const target = clearableFolderTarget
    if (!target || clearFolder.isPending) return
    setPendingConfirm({
      destructive: true,
      title: target.title,
      description: uiMessage(
        "将永久删除“{0}”中的全部 {1} 封邮件（含不在当前页的邮件），无法恢复。",
        [viewTitle, messageTotalCount ?? visibleMessages.length]
      ),
      confirmText: target.label,
      onConfirm: () => {
        setPendingConfirm(null)
        clearFolder.mutate(target.payload)
      },
    })
  }
  const visibleMessageIds = visibleMessages.map((message) => message.id)
  const selectedCountOnPage = compactSelectedIds.filter((id) =>
    visibleMessageIds.includes(id)
  ).length
  const compactAllSelected =
    visibleMessageIds.length > 0 && selectedCountOnPage === visibleMessageIds.length
  const compactSomeSelected = selectedCountOnPage > 0 && !compactAllSelected
  const hasPreviousMessagePage = messagePageIndex > 0
  const hasNextMessagePage =
    !!messagePages[messagePageIndex + 1] || !!currentMessagePage?.nextCursor
  // 翻页请求是异步的：await 期间用户可能切了文件夹，新列表已经被重置成第 0 页。
  // 用一个作用域指纹确认回来时还是同一份列表，否则晚到的响应会把页码写成 N+1，
  // 而新列表只有 1 页 —— 之后「下一页」永远点不动，列表还显示错页。
  const mailListScope = [
    mailView,
    activeMailboxId,
    selectedExternalAccountId,
    folder,
    externalFolder,
    mailFilter,
    selectedLabelId,
    debouncedQuery,
    messagePageSize,
  ].join("|")
  const mailListScopeRef = React.useRef(mailListScope)
  mailListScopeRef.current = mailListScope
  const messagePageLoading =
    mailView === "external" ? externalMessages.isFetchingNextPage : messages.isFetchingNextPage
  function toggleCompactSelectAll(checked: boolean) {
    setCompactSelectedIds(checked ? visibleMessageIds : [])
  }
  function toggleCompactSelect(messageId: string, checked: boolean) {
    setCompactSelectedIds((ids) =>
      checked ? Array.from(new Set([...ids, messageId])) : ids.filter((id) => id !== messageId)
    )
  }
  function setMailPageSize(size: MailPageSize) {
    writeMailStorage(MAIL_PAGE_SIZE_KEY, String(size))
    setMessagePageSize(size)
    setMessagePageIndex(0)
    setCompactSelectedIds([])
  }
  function previousMessagePage() {
    if (!hasPreviousMessagePage) return
    setMessagePageIndex((page) => Math.max(0, page - 1))
    setCompactSelectedIds([])
  }
  async function nextMessagePage() {
    if (!hasNextMessagePage || messagePageLoading) return
    const scopeAtStart = mailListScope
    const nextIndex = messagePageIndex + 1
    if (messagePages[nextIndex]) {
      setMessagePageIndex(nextIndex)
      setCompactSelectedIds([])
      return
    }
    try {
      const result =
        mailView === "external"
          ? await externalMessages.fetchNextPage()
          : await messages.fetchNextPage()
      if (mailListScopeRef.current !== scopeAtStart) return
      // 必须用 result 里最新的 pages，不能用这次渲染闭包里的 messages/externalMessages：
      // 那是 await 之前的快照，页数永远差一页，导致第一次点「下一页」只拉数据不翻页，
      // 需要再点一次才生效。
      const totalPages = result.data?.pages.length || 0
      if (totalPages > nextIndex && result.data?.pages[nextIndex]) {
        setMessagePageIndex((page) => Math.min(page + 1, totalPages - 1))
        setCompactSelectedIds([])
      }
    } catch (error) {
      if (mailListScopeRef.current !== scopeAtStart) return
      toast({ title: uiText("加载下一页失败"), description: errorMessage(error) })
    }
  }
  async function refreshMailData() {
    await Promise.all([
      qc.invalidateQueries({ queryKey: ["messages"] }),
      qc.invalidateQueries({ queryKey: ["external-messages"] }),
      qc.invalidateQueries({ queryKey: ["mail-external-folders"] }),
      qc.invalidateQueries({ queryKey: ["mail-external-accounts"] }),
      qc.invalidateQueries({ queryKey: ["folders"] }),
      qc.invalidateQueries({ queryKey: ["mail-stats"] }),
      qc.invalidateQueries({ queryKey: ["labels"] }),
      qc.invalidateQueries({ queryKey: ["scheduled-sends"] }),
      qc.invalidateQueries({ queryKey: ["send-queue"] }),
    ])
  }
  async function runBulkAction(action: BulkAction) {
    if (!canOrganizeCurrentView) return
    const ids = compactSelectedIds.filter((id) => visibleMessageIds.includes(id))
    if (ids.length === 0) return
    if (action === "delete") {
      // 回收站里批量删除是永久删除；其它文件夹只是移入回收站。
      const permanent = isTrashFolder(currentBulkFolder)
      setPendingConfirm({
        destructive: true,
        title: permanent ? "彻底删除所选邮件？" : "删除所选邮件？",
        description: permanent
          ? uiMessage("将彻底删除当前选中的 {0} 封邮件，无法恢复。", [ids.length])
          : uiMessage("将把当前选中的 {0} 封邮件移入回收站。", [ids.length]),
        confirmText: permanent ? "彻底删除" : "删除邮件",
        onConfirm: () => runConfirmedBulkAction("delete", ids),
      })
      return
    }
    await runConfirmedBulkAction(action, ids)
  }
  async function runConfirmedBulkAction(action: BulkAction, ids: string[]) {
    setBulkPending(true)
    try {
      // 一次请求处理整批：以前是每封一个 HTTP，勾 30 封就是 30 个请求排队。
      const result = await api.bulkMessageAction(
        ids,
        action,
        mailView === "external" ? selectedExternalAccountId || "" : undefined
      )
      if (selectedId && ids.includes(selectedId)) setSelectedId(null)
      setCompactSelectedIds([])
      setPendingConfirm(null)
      await refreshMailData()
      if (result.failed?.length) {
        toast({
          title: uiMessage("已处理 {0} 封，{1} 封失败，可再试一次", [
            result.updated,
            result.failed.length,
          ]),
          description: result.error || undefined,
        })
      } else if (result.missing?.length) {
        // missing = 提交时这些 id 已不在库里（另一端删了信、同步把它移走）。
        // 以前按 ids.length 报「已处理 N 封」，用户以为全部成功。
        toast({
          title: uiMessage("已处理 {0} 封邮件", [result.updated]),
          description: uiMessage("另有 {0} 封已不存在，可能已在其它客户端删除", [
            result.missing.length,
          ]),
        })
      } else {
        toast({ title: uiMessage("已处理 {0} 封邮件", [result.updated]) })
      }
    } catch (error) {
      toast({
        title: uiText("批量操作失败"),
        description: errorMessage(error),
      })
    } finally {
      setBulkPending(false)
    }
  }
  function confirmDeleteMessage(message: MailMessage) {
    // 回收站里的「删除」是永久删除（行 + maildir 文件 + 附件），其它文件夹只是
    // 移入回收站。两者用同一句「将被删除」会让用户在不可恢复的操作前没有警觉。
    const permanent = isTrashFolder(message.folder)
    setPendingConfirm({
      destructive: true,
      title: permanent ? "彻底删除这封邮件？" : "删除这封邮件？",
      description: permanent
        ? uiMessage("邮件“{0}”将从服务器永久删除，无法恢复。", [
            message.subject || uiMessage("无主题"),
          ])
        : uiMessage("邮件“{0}”将移入回收站。", [message.subject || uiMessage("无主题")]),
      confirmText: permanent ? "彻底删除" : "删除邮件",
      onConfirm: () => del.mutate(message.id),
    })
  }
  // 文件夹视图的「全部已读」作用于整个文件夹（含未显示的分页），先确认再执行。
  function confirmMarkAllRead() {
    if (mailView !== "folder") {
      markAllRead.mutate(allMessages)
      return
    }
    setPendingConfirm({
      title: uiText("全部标为已读？"),
      description: uiMessage("将把“{0}”中的全部未读邮件标为已读，包括不在当前页的邮件。", [
        folderLabels[folder] || folder,
      ]),
      confirmText: "全部已读",
      onConfirm: () => {
        setPendingConfirm(null)
        markAllRead.mutate(allMessages)
      },
    })
  }
  function openCompose(draft?: ComposeDraft, intent = ++composeOpenIntentRef.current) {
    if (intent !== composeOpenIntentRef.current) return
    if (draft?.isDraft && !canManageSelectedDrafts) return
    if (!draft?.isDraft && !canComposeMail) return
    composeGenerationRef.current += 1
    setComposeDraft(draft || { key: `new-${Date.now()}` })
    setComposeOpen(true)
  }
  // 列表行对象只有 snippet，没有正文；从右键菜单「回复/转发」时必须先把整封取回来，
  // 否则引用的原文只剩摘要那一百来字（用户实测：转发后正文只剩半句话）。
  async function withFullBody(message: MailMessage): Promise<MailMessage | null> {
    if (message.bodyText || message.bodyHtml) return message
    try {
      return message.externalAccountId
        ? await api.externalMessage(message.externalAccountId, message.id)
        : await api.message(message.id, { markRead: false })
    } catch {
      // 不能退化成列表行：它只有 snippet，引用出去就是半句话、附件也没有。
      // 返回 null 让调用方明确告诉用户「原文没取到」并停止打开编辑器。
      return null
    }
  }
  // 外部账号的消息在「已发送」里 From 就是账号自己；只拿 mailboxAddress 判断
  // （local 模式是本邮箱地址、remote 模式是显示名）会把自己的地址当成对方，
  // 回复直接发给自己。把账号用户名/授权邮箱一起算进「自己」。
  function selfAddressesFor(message: MailMessage): Set<string> {
    const account = message.externalAccountId
      ? externalAccountItems.find((item) => item.id === message.externalAccountId)
      : undefined
    return replySelfAddresses(
      message.mailboxAddress,
      selectedMailbox?.address,
      account?.username,
      account?.oauthEmail
    )
  }
  async function openReply(message: MailMessage) {
    if (!canSendSelectedMailbox) return
    const intent = ++composeOpenIntentRef.current
    const full = await withFullBody(message)
    if (intent !== composeOpenIntentRef.current) return
    if (!full) {
      toast({
        title: uiText("原文加载失败"),
        description: uiText("引用所需的正文没有取到，已取消打开回复。"),
      })
      return
    }
    const self = selfAddressesFor(full)
    // Reply-To 头部可能是 `"Support" <support@example.com>`；直接把整串塞进
    // To 会被后端按地址校验丢弃，回复就发不出去。这里只取尖括号里的地址。
    let to = extractAddress(full.replyTo || full.from) || (full.replyTo || full.from).trim()
    // 回复自己 Sent 里的邮件时，收件人应该是原收件人，不是自己。
    if (self.has(to.toLowerCase())) {
      to = firstRecipientOutsideSelf(full.to, self) || to
    }
    openCompose(
      {
        key: `reply-${full.id}-${Date.now()}`,
        to,
        subject: withPrefix(full.subject, "Re:"),
        inReplyTo: full.messageId,
        references: [full.references, full.messageId].filter(Boolean).join(" "),
        ...quoteMessage(full, "reply", language),
      },
      intent
    )
  }
  async function openReplyAll(message: MailMessage) {
    if (!canSendSelectedMailbox) return
    const intent = ++composeOpenIntentRef.current
    const full = await withFullBody(message)
    if (intent !== composeOpenIntentRef.current) return
    if (!full) {
      toast({
        title: uiText("原文加载失败"),
        description: uiText("引用所需的正文没有取到，已取消打开回复。"),
      })
      return
    }
    const self = selfAddressesFor(full)
    const primary = extractAddress(full.replyTo || full.from) || (full.replyTo || full.from).trim()
    const to = Array.from(
      new Set(
        [primary, ...(full.to || [])].map((address) => extractAddress(address) || address.trim())
      )
    ).filter((address) => address && !self.has(address.toLowerCase()))
    // 全部收件人都是自己时（例如给自己发的备份信），至少保留原发件人。
    if (to.length === 0 && primary) to.push(primary)
    const toLower = new Set(to.map((address) => address.toLowerCase()))
    const cc = Array.from(
      new Set(
        (full.cc || [])
          .map((address) => extractAddress(address) || address.trim())
          .filter(
            (address) =>
              address && !self.has(address.toLowerCase()) && !toLower.has(address.toLowerCase())
          )
      )
    )
    openCompose(
      {
        key: `reply-all-${full.id}-${Date.now()}`,
        to: to.join(", "),
        cc: cc.join(", "),
        subject: withPrefix(full.subject, "Re:"),
        inReplyTo: full.messageId,
        references: [full.references, full.messageId].filter(Boolean).join(" "),
        ...quoteMessage(full, "reply", language),
      },
      intent
    )
  }
  async function openForward(message: MailMessage) {
    if (!canSendSelectedMailbox) return
    const intent = ++composeOpenIntentRef.current
    try {
      const full = await withFullBody(message)
      if (!full) {
        if (intent !== composeOpenIntentRef.current) return
        toast({
          title: uiText("原文加载失败"),
          description: uiText("引用所需的正文和附件没有取到，已取消打开转发。"),
        })
        return
      }
      // 转发必须带上原附件；只复制正文会让「转发发票」变成一封没有发票的信。
      // 个别附件下载失败时仍然打开编辑器并提示缺了哪些，而不是整封转发失败。
      const { files, missing, detailUnavailable } = await attachmentFilesFromMessage(full)
      if (intent !== composeOpenIntentRef.current) return
      openCompose(
        {
          key: `forward-${full.id}-${Date.now()}`,
          subject: withPrefix(full.subject, "Fwd:"),
          ...quoteMessage(full, "forward", language),
          files,
          missingAttachments: missing,
          attachmentsDetailUnavailable: detailUnavailable,
        },
        intent
      )
    } catch (error) {
      if (intent !== composeOpenIntentRef.current) return
      toast({ title: uiText("转发失败"), description: errorMessage(error) })
    }
  }
  async function openDraft(message: MailMessage) {
    if (!canManageSelectedDrafts) return
    const intent = ++composeOpenIntentRef.current
    if (scheduledDraftIds.has(message.id)) {
      toast({
        title: uiText("这封草稿已在待发送队列中"),
        description: uiText("请先取消定时发送，再继续编辑。"),
      })
      openScheduled()
      return
    }
    try {
      const detail = await api.message(message.id, { markRead: false })
      const { files, missing, detailUnavailable } = await attachmentFilesFromMessage(detail)
      if (intent !== composeOpenIntentRef.current) return
      openCompose(
        {
          key: `draft-${detail.id}-${Date.now()}`,
          id: detail.id,
          mailboxId: detail.mailboxId,
          to: (detail.to || []).join(", "),
          cc: (detail.cc || []).join(", "),
          bcc: (detail.bcc || []).join(", "),
          subject: detail.subject === "(无主题)" ? "" : detail.subject,
          text: detail.bodyText || "",
          html: detail.bodyHtml || undefined,
          inReplyTo: detail.inReplyTo,
          references: detail.references,
          imapModseq: detail.imapModseq,
          files,
          missingAttachments: missing,
          attachmentsDetailUnavailable: detailUnavailable,
          isDraft: true,
        },
        intent
      )
      setSelectedId(null)
    } catch (error) {
      if (intent !== composeOpenIntentRef.current) return
      toast({
        title: uiText("打开草稿失败"),
        description: errorMessage(error),
      })
    }
  }
  function switchMailbox(mailboxId: string) {
    setSelectedMailboxId(mailboxId)
    setSelectedExternalAccountId("")
    setFolder("Inbox")
    setMailView("folder")
    setSelectedLabelId("")
    setSelectedId(null)
    setMailFilter("all")
    setMobileSidebarOpen(false)
  }
  function openFolder(nextFolder: string) {
    setSelectedExternalAccountId("")
    setFolder(nextFolder)
    setMailView("folder")
    setSelectedLabelId("")
    setSelectedId(null)
    setMailFilter("all")
    setMobileSidebarOpen(false)
  }
  function openStarred() {
    setSelectedExternalAccountId("")
    setMailView("starred")
    setSelectedLabelId("")
    setSelectedId(null)
    setMailFilter("all")
    setMobileSidebarOpen(false)
  }
  function openScheduled() {
    setSelectedExternalAccountId("")
    setMailView("scheduled")
    setSelectedLabelId("")
    setSelectedId(null)
    setMailFilter("all")
    setMobileSidebarOpen(false)
  }
  function openMessageContextMenu(event: React.MouseEvent, message: MailMessage) {
    // 远端直连模式的 id 是服务端 UID，删除/移动这些本地接口处理不了；
    // 本地存储模式导入的邮件就是普通本地邮件，右键菜单要能用。
    if (mailView === "external" && !externalMessagesStoredLocally) return
    event.preventDefault()
    event.stopPropagation()
    // 手机上长按也会触发原生 contextmenu；移动端只走自定义长按菜单，
    // 不要在打开菜单时顺手把邮件选中（否则列表会跳进详情页）。
    if (isMobile) return
    if (message.folder !== "Drafts") setSelectedId(message.id)
    setMessageContextMenu({ message, ...contextMenuAnchorPoint(event) })
  }
  function closeMessageContextMenu() {
    setMessageContextMenu(null)
  }
  function openMessageMenuAt(x: number, y: number, message: MailMessage) {
    if (mailView === "external" && !externalMessagesStoredLocally) return
    setMessageContextMenu({ message, x, y })
  }
  function openSidebarContextMenu(event: React.MouseEvent, item: MailMenuItem) {
    event.preventDefault()
    event.stopPropagation()
    // Android Chrome 长按会先发 contextmenu；移动端统一交给 touch 手势，
    // 松手未拖动时才由 endTouchGesture 打开菜单，拖动时不被菜单打断。
    if (isMobile) return
    setSidebarContextMenu({ item, ...contextMenuAnchorPoint(event) })
  }
  function closeSidebarContextMenu() {
    setSidebarContextMenu(null)
  }
  function openLabelContextMenu(event: React.MouseEvent, label: MailLabel | null) {
    if (!canManageSelectedLabels) return
    event.preventDefault()
    event.stopPropagation()
    if (isMobile) return
    setLabelContextMenu({ label, ...contextMenuAnchorPoint(event) })
  }
  function closeLabelContextMenu() {
    setLabelContextMenu(null)
  }
  function handleLabelContextMenuKeyDown(event: React.KeyboardEvent, label: MailLabel | null) {
    if (!canManageSelectedLabels) return
    if (event.key !== "ContextMenu" && !(event.shiftKey && event.key === "F10")) return
    event.preventDefault()
    event.stopPropagation()
    const rect = event.currentTarget.getBoundingClientRect()
    openLabelContextMenuAt(
      label,
      Math.round(rect.left + rect.width / 2),
      Math.round(rect.bottom + 2)
    )
  }
  function openExternalAccountContextMenu(event: React.MouseEvent, account: ExternalImapAccount) {
    event.preventDefault()
    event.stopPropagation()
    if (isMobile) return
    setExternalAccountContextMenu({ account, ...contextMenuAnchorPoint(event) })
  }
  function closeExternalAccountContextMenu() {
    setExternalAccountContextMenu(null)
  }
  function confirmDeleteExternalAccount(account: ExternalImapAccount) {
    setPendingConfirm({
      destructive: true,
      title: uiMessage("删除外部邮箱“{0}”？", [externalAccountLabel(account)]),
      description: uiText("会删除这个账号的本地同步邮件和映射；远端邮箱本身不会被删除。"),
      confirmText: "删除外部邮箱",
      onConfirm: () => deleteExternalAccount.mutate(account.id),
    })
  }
  function activateSidebarItem(item: MailMenuItem) {
    if (item.type === "starred") openStarred()
    else if (item.type === "scheduled") openScheduled()
    else if (item.type === "sendQueue") openSendQueue()
    else openFolder(item.folderName)
  }
  function openExternalFolder(account: ExternalImapAccount, folderName = "INBOX") {
    setSelectedExternalAccountId(account.id)
    setExpandedExternalAccountIds([account.id])
    setExternalFolder(folderName)
    setMailView("external")
    setSelectedLabelId("")
    setSelectedId(null)
    setMailFilter("all")
    setMobileSidebarOpen(false)
  }
  function toggleExternalAccount(account: ExternalImapAccount) {
    if (sidebarCollapsed) {
      openExternalFolder(account, "INBOX")
      return
    }
    const expanded = expandedExternalAccountIds.includes(account.id)
    if (expanded) {
      setExpandedExternalAccountIds((items) => items.filter((id) => id !== account.id))
      return
    }
    setExpandedExternalAccountIds([account.id])
    if (isMobile) {
      // 手机先展开账号，让用户自己选文件夹；不要一按就跳进收件箱。
      if (selectedExternalAccountId !== account.id) setSelectedExternalAccountId(account.id)
      return
    }
    if (selectedExternalAccountId !== account.id || mailView !== "external") {
      openExternalFolder(account, "INBOX")
    }
  }
  function reorderCustomFolder(draggedId: string, target: FolderDropTarget) {
    if (!canEditFolders || reorderFolders.isPending) return
    const foldersByID = new Map(effectiveFolders.map((item) => [item.id, item]))
    const dragged = foldersByID.get(draggedId)
    if (!dragged || !isCustomMailFolder(dragged)) return
    const menuWithoutDragged = mailMenuItems.filter(
      (item) => !(item.type === "folder" && item.folderId === draggedId)
    )
    let insertIndex = menuWithoutDragged.length
    if (target.edge !== "end") {
      const targetIndex = menuWithoutDragged.findIndex((item) => item.key === target.key)
      if (targetIndex < 0) return
      insertIndex = target.edge === "before" ? targetIndex : targetIndex + 1
    }
    const draggedMenuItem: MailMenuItem = {
      type: "folder",
      key: dragged.id,
      folderId: dragged.id,
      folderName: dragged.name,
      label: folderLabels[dragged.name] ? uiText(folderLabels[dragged.name]) : dragged.name,
      icon: folderIcons[dragged.role] || <Inbox className="h-4 w-4" />,
      count: dragged.name === "Drafts" ? dragged.totalCount : dragged.unreadCount,
      custom: true,
      order: dragged.sortOrder,
    }
    const nextMenu = [...menuWithoutDragged]
    nextMenu.splice(insertIndex, 0, draggedMenuItem)
    const nextFolders = assignCustomFolderOrders(nextMenu)
    reorderFolders.mutate(nextFolders)
  }
  function reorderLabel(draggedId: string, target: LabelDropTarget) {
    if (!canManageSelectedLabels || reorderLabels.isPending) return
    const next = reorderByDrop(labelItems, draggedId, target)
    if (!next) return
    reorderLabels.mutate(next.map((item) => item.id))
  }
  function confirmDeleteFolder(item: MailMenuItem) {
    if (item.type !== "folder" || !item.custom) return
    setPendingConfirm({
      destructive: true,
      title: uiMessage("删除文件夹“{0}”？", [item.label]),
      description: uiText("文件夹内的邮件会移回收件箱，不会被删除。"),
      confirmText: "删除文件夹",
      onConfirm: () => deleteFolder.mutate(item),
    })
  }
  function confirmDeleteLabel(label: MailLabel) {
    // 删除标签会从所有邮件上摘掉它，且没有撤销入口；以前排序模式里点一下垃圾桶
    // 就直接删了，误点只能逐封重新打标。与文件夹删除同一套确认弹窗。
    setPendingConfirm({
      destructive: true,
      title: uiMessage("删除标签“{0}”？", [label.name]),
      description: uiText("标签会从所有邮件上移除，邮件本身不会被删除。"),
      confirmText: "删除标签",
      onConfirm: () => deleteLabel.mutate(label.id),
    })
  }
  const {
    start: handleFolderDragStart,
    over: handleFolderDragOver,
    drop: handleFolderDrop,
  } = useReorderableDrag<MailMenuItem, FolderDropTarget>({
    draggingId: draggingFolderId,
    setDraggingId: setDraggingFolderId,
    setDropTarget: setFolderDropTarget,
    canStart: (item) =>
      item.type === "folder" &&
      Boolean(item.custom) &&
      !sidebarCollapsed &&
      canOrganizeSelectedMailbox,
    getItemId: (item) => (item.type === "folder" ? item.folderId : ""),
    getTargetId: (item) => item.key,
    makeTarget: (key, edge) => ({ key, edge }),
    isSameTarget: (current, key, edge) => current.key === key && current.edge === edge,
    onDrop: reorderCustomFolder,
  })
  function clearFolderDragState() {
    setDraggingFolderId("")
    setFolderDropTarget(null)
  }
  const {
    start: handleLabelDragStart,
    over: handleLabelDragOver,
    drop: handleLabelDrop,
  } = useReorderableDrag<MailLabel, LabelDropTarget>({
    draggingId: draggingLabelId,
    setDraggingId: setDraggingLabelId,
    setDropTarget: setLabelDropTarget,
    canStart: () => canManageSelectedLabels && !sidebarCollapsed,
    getItemId: (label) => label.id,
    getTargetId: (label) => label.id,
    makeTarget: (id, edge) => ({ id, edge }),
    isSameTarget: (current, id, edge) => current.id === id && current.edge === edge,
    onDrop: reorderLabel,
  })
  function clearLabelDragState() {
    setDraggingLabelId("")
    setLabelDropTarget(null)
  }
  function reorderExternalAccount(
    draggedId: string,
    target: { id: string; edge: "before" | "after" }
  ) {
    if (reorderExternalAccounts.isPending || draggedId === target.id) return
    const next = reorderByDrop(externalAccountItems, draggedId, target)
    if (!next) return
    reorderExternalAccounts.mutate(next.map((item) => item.id))
  }
  const {
    start: handleExternalAccountDragStart,
    over: handleExternalAccountDragOver,
    drop: handleExternalAccountDrop,
  } = useReorderableDrag<ExternalImapAccount, { id: string; edge: DragEdge }>({
    draggingId: draggingExternalAccountId,
    setDraggingId: setDraggingExternalAccountId,
    setDropTarget: setExternalAccountDropTarget,
    canStart: () => !sidebarCollapsed && externalAccountItems.length >= 2,
    getItemId: (account) => account.id,
    getTargetId: (account) => account.id,
    makeTarget: (id, edge) => ({ id, edge }),
    isSameTarget: (current, id, edge) => current.id === id && current.edge === edge,
    onDrop: reorderExternalAccount,
  })
  function clearExternalAccountDragState() {
    setDraggingExternalAccountId("")
    setExternalAccountDropTarget(null)
  }
  // 移动端侧栏是 Radix 模态 Sheet：菜单如果渲染在 Sheet 外，会被 body 的
  // pointer-events:none 挡住；所以手机上的侧栏菜单直接渲染在 Sheet 内部，
  // 长按后不再关闭侧栏，避免松手时抽屉先缩回去。
  function openSidebarMenu(openMenu: () => void) {
    setSidebarContextMenu(null)
    setLabelContextMenu(null)
    setExternalAccountContextMenu(null)
    openMenu()
  }
  function openSidebarContextMenuAt(item: MailMenuItem, x: number, y: number) {
    openSidebarMenu(() => setSidebarContextMenu({ item, x, y }))
  }
  function openLabelContextMenuAt(label: MailLabel | null, x: number, y: number) {
    if (!canManageSelectedLabels) return
    openSidebarMenu(() => setLabelContextMenu({ label, x, y }))
  }
  function openExternalAccountContextMenuAt(account: ExternalImapAccount, x: number, y: number) {
    openSidebarMenu(() => setExternalAccountContextMenu({ account, x, y }))
  }
  function detachTouchMove(gesture: NonNullable<typeof touchGestureRef.current>) {
    if (gesture.nativeElement && gesture.nativeMove) {
      gesture.nativeElement.removeEventListener("touchmove", gesture.nativeMove)
    }
    gesture.nativeElement = undefined
    gesture.nativeMove = undefined
  }
  function clearTouchGesture() {
    const gesture = touchGestureRef.current
    if (gesture) {
      window.clearTimeout(gesture.timer)
      detachTouchMove(gesture)
    }
    touchGestureRef.current = null
    setDraggingFolderId("")
    setFolderDropTarget(null)
    setDraggingLabelId("")
    setLabelDropTarget(null)
    setDraggingExternalAccountId("")
    setExternalAccountDropTarget(null)
  }
  // 侧栏 Sheet 关闭后，留在状态里的菜单不能再等下一次打开时冒出来。
  React.useEffect(() => {
    if (!isMobile || mobileSidebarOpen) return
    setSidebarContextMenu(null)
    setLabelContextMenu(null)
    setExternalAccountContextMenu(null)
  }, [isMobile, mobileSidebarOpen])
  // 侧栏在长按等待/拖拽中被卸载（切换邮箱、关闭 Sheet）时不会走到
  // endTouchGesture，定时器和挂在已分离节点上的原生监听都要在这里清掉。
  React.useEffect(() => {
    return () => {
      const gesture = touchGestureRef.current
      if (!gesture) return
      window.clearTimeout(gesture.timer)
      if (gesture.nativeElement && gesture.nativeMove) {
        gesture.nativeElement.removeEventListener("touchmove", gesture.nativeMove)
      }
      gesture.nativeElement = undefined
      gesture.nativeMove = undefined
      touchGestureRef.current = null
    }
  }, [])
  function beginTouchGesture(
    event: React.TouchEvent,
    kind: "folder" | "label" | "label-group" | "external",
    id: string,
    canDrag = true
  ) {
    // 多指手势（缩放/双指点击）不应继续长按候选：第二指落下就取消计时器。
    if (event.touches.length !== 1) {
      clearTouchGesture()
      return
    }
    if ((kind === "label" || kind === "label-group") && !canManageSelectedLabels) return
    clearTouchGesture()
    const touch = event.touches[0]
    const gesture = {
      kind,
      id,
      startX: touch.clientX,
      startY: touch.clientY,
      active: false,
      moved: false,
      canDrag,
      timer: 0,
      distance: 0,
    } as NonNullable<typeof touchGestureRef.current>
    gesture.timer = window.setTimeout(() => {
      if (touchGestureRef.current !== gesture) return
      gesture.active = true
      if (!gesture.canDrag) return
      if (kind === "folder") setDraggingFolderId(id)
      if (kind === "label") setDraggingLabelId(id)
      if (kind === "external") setDraggingExternalAccountId(id)
    }, 450)
    touchGestureRef.current = gesture
    // React 的 touchmove 在 iOS 上是 passive 的，preventDefault 不能阻止页面滚动。
    // 长按激活后挂一条原生非 passive 监听，拖拽时真正把滚动拦下来。
    const nativeElement = event.currentTarget as HTMLElement | null
    if (nativeElement) {
      const nativeMove = (nativeEvent: TouchEvent) => {
        if (touchGestureRef.current !== gesture || !gesture.active || !gesture.canDrag) return
        nativeEvent.preventDefault()
        moveTouchGesture(nativeEvent as unknown as React.TouchEvent)
      }
      gesture.nativeElement = nativeElement
      gesture.nativeMove = nativeMove
      nativeElement.addEventListener("touchmove", nativeMove, { passive: false })
    }
  }
  function moveTouchGesture(event: React.TouchEvent) {
    const gesture = touchGestureRef.current
    if (!gesture) return
    if (event.touches.length !== 1) {
      clearTouchGesture()
      return
    }
    const touch = event.touches[0]
    const distance = Math.hypot(touch.clientX - gesture.startX, touch.clientY - gesture.startY)
    gesture.distance = distance
    // 分组标题只支持长按菜单，不参与排序；滑动时仍允许正常滚动。
    if (gesture.kind === "label-group") {
      if (distance > 12) clearTouchGesture()
      return
    }
    if (!gesture.active) {
      // 真手指长按时会有几像素漂移；阈值太小会把长按误判成滚动。
      if (distance > 12) clearTouchGesture()
      return
    }
    // 不可排序的行仍然支持长按菜单，但不进入拖拽态，也不点亮投放目标。
    if (!gesture.canDrag) {
      if (distance > 12) clearTouchGesture()
      return
    }
    // 滚动拦截由 beginTouchGesture 里挂的原生非 passive touchmove 完成；
    // React 的 touchmove 是 passive 的，这里再 preventDefault 只会刷控制台警告。
    gesture.moved = true
    const target = document.elementFromPoint(touch.clientX, touch.clientY) as Element | null
    const selector =
      gesture.kind === "folder"
        ? "[data-touch-folder]"
        : gesture.kind === "label"
          ? "[data-touch-label]"
          : "[data-touch-external]"
    const row = target?.closest(selector) as HTMLElement | null
    if (!row) {
      gesture.drop = undefined
      if (gesture.kind === "folder") setFolderDropTarget(null)
      if (gesture.kind === "label") setLabelDropTarget(null)
      if (gesture.kind === "external") setExternalAccountDropTarget(null)
      return
    }
    const targetID =
      gesture.kind === "folder"
        ? row.getAttribute("data-touch-folder") || ""
        : gesture.kind === "label"
          ? row.getAttribute("data-touch-label") || ""
          : row.getAttribute("data-touch-external") || ""
    if (!targetID || targetID === gesture.id) {
      gesture.drop = undefined
      if (gesture.kind === "folder") setFolderDropTarget(null)
      if (gesture.kind === "label") setLabelDropTarget(null)
      if (gesture.kind === "external") setExternalAccountDropTarget(null)
      return
    }
    const rect = row.getBoundingClientRect()
    const edge = touch.clientY < rect.top + rect.height / 2 ? "before" : "after"
    gesture.drop = { id: targetID, edge }
    if (gesture.kind === "folder") setFolderDropTarget({ key: targetID, edge })
    if (gesture.kind === "label") setLabelDropTarget({ id: targetID, edge })
    if (gesture.kind === "external") setExternalAccountDropTarget({ id: targetID, edge })
  }
  function endTouchGesture(event: React.TouchEvent) {
    const gesture = touchGestureRef.current
    if (!gesture) return
    window.clearTimeout(gesture.timer)
    detachTouchMove(gesture)
    touchGestureRef.current = null
    if (!gesture.active) {
      clearTouchGesture()
      return
    }
    event.preventDefault()
    suppressTouchClickUntilRef.current = Date.now() + 500
    if (gesture.kind === "label-group") {
      openLabelContextMenuAt(null, gesture.startX, gesture.startY)
    } else if (gesture.moved && gesture.drop) {
      if (gesture.kind === "folder") {
        reorderCustomFolder(gesture.id, { key: gesture.drop.id, edge: gesture.drop.edge })
      } else if (gesture.kind === "label") {
        reorderLabel(gesture.id, { id: gesture.drop.id, edge: gesture.drop.edge })
      } else {
        reorderExternalAccount(gesture.id, { id: gesture.drop.id, edge: gesture.drop.edge })
      }
    } else if (!gesture.moved || gesture.distance <= 14) {
      // 长按后手指轻微抖动仍应打开菜单；只有真正拖到别的行才走排序。
      if (gesture.kind === "folder") {
        // 特殊项（稍后提醒/发送队列/星标）的 id 是 item.key，不是 folderId；
        // 这里按 key 兜底，否则长按这些行会静默无反应。
        const item = mailMenuItems.find((entry) =>
          entry.type === "folder"
            ? entry.folderId === gesture.id || entry.key === gesture.id
            : entry.key === gesture.id
        )
        if (item) openSidebarContextMenuAt(item, gesture.startX, gesture.startY)
      } else if (gesture.kind === "label") {
        const label = labelItems.find((item) => item.id === gesture.id)
        if (label) openLabelContextMenuAt(label, gesture.startX, gesture.startY)
      } else {
        const account = externalAccountItems.find((item) => item.id === gesture.id)
        if (account) openExternalAccountContextMenuAt(account, gesture.startX, gesture.startY)
      }
    }
    clearTouchGesture()
  }
  function tapAllowed() {
    return Date.now() >= suppressTouchClickUntilRef.current
  }
  function resolveMessageExternalAccountId(message: MailMessage): string | undefined {
    return (
      message.externalAccountId ||
      (mailView === "external" ? selectedExternalAccountId : "") ||
      undefined
    )
  }
  function runMessageContextAction(
    action:
      | "open"
      | "reply"
      | "replyAll"
      | "forward"
      | "read"
      | "star"
      | "archive"
      | "trash"
      | "spam"
      | "notspam"
      | "untrash"
      | "delete",
    message: MailMessage
  ) {
    closeMessageContextMenu()
    const externalAccountId = resolveMessageExternalAccountId(message)
    if (action === "open") {
      openMessage(message.id, message)
      return
    }
    if (action === "reply") {
      openReply(message)
      return
    }
    if (action === "replyAll") {
      openReplyAll(message)
      return
    }
    if (action === "forward") {
      openForward(message)
      return
    }
    if (action === "read") {
      // 与 openMessage 保持一致：直连远端且关闭已读同步时服务端会直接 400。
      if (!canOrganizeSelectedMailbox || !externalReadStateWritable) return
      if (mailView === "external" && externalAccountId)
        markExternalRead.mutate({
          id: externalAccountId,
          remoteId: message.id,
          read: !message.isRead,
        })
      else if (mailView !== "external") markRead.mutate({ id: message.id, read: !message.isRead })
      return
    }
    if (action === "star") {
      toggleStar(message)
      return
    }
    if (action === "archive") {
      if (mailView === "external" && !externalMessagesStoredLocally) return
      if (mailView === "external" && !externalAccountId) return
      move.mutate({
        id: message.id,
        folder: isArchiveFolder(message.folder) ? "Inbox" : "Archive",
        externalAccountId,
      })
      return
    }
    if (action === "trash") {
      if (mailView === "external" && !externalMessagesStoredLocally) return
      if (mailView === "external" && !externalAccountId) return
      move.mutate({
        id: message.id,
        folder: "Trash",
        externalAccountId,
      })
      return
    }
    if (action === "spam") {
      if (mailView === "external" && !externalMessagesStoredLocally) return
      if (mailView === "external" && !externalAccountId) return
      move.mutate({
        id: message.id,
        folder: "Spam",
        externalAccountId,
      })
      return
    }
    if (action === "notspam") {
      if (mailView === "external" && !externalMessagesStoredLocally) return
      if (mailView === "external" && !externalAccountId) return
      move.mutate({
        id: message.id,
        folder: "Inbox",
        externalAccountId,
      })
      return
    }
    if (action === "untrash") {
      if (mailView === "external" && !externalMessagesStoredLocally) return
      if (mailView === "external" && !externalAccountId) return
      move.mutate({
        id: message.id,
        folder: "Inbox",
        externalAccountId,
      })
      return
    }
    if (action === "delete") {
      if (mailView === "external" && !externalMessagesStoredLocally) return
      confirmDeleteMessage(message)
    }
    // 这里不能再写「兜底 = 删除」：以前新增菜单项漏分支时会静默落到删除
    // （notspam 就踩过）。未知 action 应当什么都不做。
  }
  function moveMessageToFolder(message: MailMessage, folderName: string) {
    const externalAccountId = resolveMessageExternalAccountId(message)
    if (mailView === "external" && !externalAccountId) return
    move.mutate({
      id: message.id,
      folder: folderName,
      // 外部视图移动必须带账号，后端才会把 Spam/Trash/Archive 解析成
      // 该账号的镜像文件夹；漏了会落到普通文件夹并从外部视图消失。
      externalAccountId,
    })
  }
  function allowSender(message: MailMessage) {
    const email = senderAddress(message)
    if (!email) {
      toast({ title: uiText("无法识别发件人地址") })
      return
    }
    void api
      .createAllowedSender({
        mailboxId: message.mailboxId || activeMailboxId || selectedMailbox?.id || "",
        email,
        reason: "",
      })
      .then((item) => {
        if (item.removedOpposite) void qc.invalidateQueries({ queryKey: ["blocked-senders"] })
        void qc.invalidateQueries({ queryKey: ["allowed-senders"] })
        toast({
          title: uiText("已加入白名单"),
          description: item.removedOpposite
            ? uiMessage("{0}（该地址原在拦截列表中，已自动移出）", [email])
            : email,
        })
      })
      .catch((error) =>
        toast({ title: uiText("加入白名单失败"), description: errorMessage(error) })
      )
  }
  function openSendQueue() {
    setSelectedExternalAccountId("")
    setMailView("sendQueue")
    setSelectedLabelId("")
    setSelectedId(null)
    setMailFilter("all")
    setMobileSidebarOpen(false)
  }
  function openMessageSendTimeline(message: MailMessage) {
    if (!message.sendQueueId) return
    setSendQueueAuditId(message.sendQueueId)
  }
  function openLabel(labelId: string) {
    setSelectedExternalAccountId("")
    setSelectedLabelId(labelId)
    setMailView("label")
    setSelectedId(null)
    setMailFilter("all")
    setMobileSidebarOpen(false)
  }
  function openMessage(messageId: string | null, known?: MailMessage) {
    if (!messageId) {
      setSelectedId(null)
      return
    }
    // 会话面板/上一封/下一封里的邮件常常不在当前列表页（allMessages 只装当前页），
    // 只按 id 查会找不到 folder，草稿就被当成普通邮件打开成只读详情。
    const message = known || allMessages.find((item) => item.id === messageId)
    if (mailView !== "external" && message?.folder === "Drafts" && canManageSelectedDrafts) {
      void openDraft(message)
      return
    }
    setSelectedId(messageId)
    if (message && !message.isRead && canOrganizeSelectedMailbox && externalReadStateWritable) {
      // 与详情自动已读 effect 共用守卫，避免同一封邮件发两次 mark-read。
      autoReadMessageRef.current = message.id
      if (mailView === "external" && selectedExternalAccountId)
        markExternalRead.mutate({ id: selectedExternalAccountId, remoteId: message.id, read: true })
      else markRead.mutate({ id: message.id, read: true })
    }
  }
  async function refreshMail() {
    if (refreshing || autoRefreshing) return
    setRefreshing(true)
    try {
      // 在外部邮箱里点刷新 = 立刻同步一次，不用等后台 5 分钟轮询。
      // 远端直连模式没有本地库，同步接口会直接报错，所以只对 local 模式调。
      const externalAccount =
        mailView === "external"
          ? externalAccountItems.find((item) => item.id === selectedExternalAccountId)
          : undefined
      if (externalAccount && externalAccount.storageMode === "local") {
        try {
          await api.syncExternalImapAccount(externalAccount.id)
        } catch (error) {
          toast({ title: uiText("同步外部邮箱失败"), description: errorMessage(error) })
        }
      }
      await Promise.all([
        refreshMailData(),
        new Promise((resolve) => window.setTimeout(resolve, 500)),
      ])
    } finally {
      setRefreshing(false)
    }
  }
  async function copyCurrentMailbox() {
    if (!selectedMailbox?.address) return
    const copied = await copyToClipboard(selectedMailbox.address)
    toast({ title: copied ? "邮箱地址已复制" : "复制失败，请手动选择地址" })
  }
  function openSettings() {
    navigate("/profile")
  }
  const systemMenuItems = mailMenuItems.filter((item) => !(item.type === "folder" && item.custom))
  const customFolderItems = mailMenuItems.filter((item) => item.type === "folder" && item.custom)

  const renderMailMenuItem = (item: MailMenuItem) => (
    <SidebarMenuItem
      key={item.key}
      className="select-none [-webkit-touch-callout:none]"
      data-touch-folder={item.key}
      draggable={
        !isMobile && item.type === "folder" && item.custom && canEditFolders && !sidebarCollapsed
      }
      onDragStart={(event) => handleFolderDragStart(event, item)}
      onDragOver={(event) => handleFolderDragOver(event, item)}
      onDragLeave={() => {
        if (folderDropTarget?.key === item.key) setFolderDropTarget(null)
      }}
      onDrop={(event) => handleFolderDrop(event, item)}
      onDragEnd={clearFolderDragState}
      onContextMenu={(event) => openSidebarContextMenu(event, item)}
      onTouchStart={(event) =>
        beginTouchGesture(
          event,
          "folder",
          item.type === "folder" ? item.folderId : item.key,
          item.type === "folder" && item.custom && canEditFolders && !sidebarCollapsed
        )
      }
      onTouchMove={moveTouchGesture}
      onTouchEnd={endTouchGesture}
      onTouchCancel={clearTouchGesture}
    >
      <SidebarMenuButton
        isActive={
          item.type === "starred"
            ? mailView === "starred"
            : item.type === "scheduled"
              ? mailView === "scheduled"
              : item.type === "sendQueue"
                ? mailView === "sendQueue"
                : mailView === "folder" && folder === item.folderName
        }
        className={cn(
          "h-9 px-3 text-sm",
          sidebarCollapsed && "justify-center px-0",
          item.type === "folder" &&
            item.custom &&
            canEditFolders &&
            !sidebarCollapsed &&
            "cursor-grab active:cursor-grabbing",
          item.type === "folder" &&
            item.custom &&
            draggingFolderId === item.folderId &&
            "opacity-50",
          folderDropTarget?.key === item.key && "bg-brand-soft/60",
          folderDropTarget?.key === item.key &&
            folderDropTarget.edge === "before" &&
            "border-t-2 border-t-brand",
          folderDropTarget?.key === item.key &&
            folderDropTarget.edge === "after" &&
            "border-b-2 border-b-brand"
        )}
        onClick={() => {
          if (tapAllowed()) activateSidebarItem(item)
        }}
      >
        {item.icon}
        {!sidebarCollapsed && (
          <span>{item.type === "folder" && item.custom ? item.label : uiText(item.label)}</span>
        )}
        {!sidebarCollapsed && item.count > 0 && (
          <span className="ml-auto text-xs tabular-nums text-muted-foreground">
            {uiText("{0}", [item.count])}
          </span>
        )}
      </SidebarMenuButton>
    </SidebarMenuItem>
  )

  // 手机端菜单必须留在 Sheet 内部，否则 Radix 模态层会把 Sheet 外的点击吃掉。
  // 同一个节点在桌面渲染在根节点、手机渲染在侧栏里，保证两种布局各只有一份。
  const sidebarContextMenuNode = (
    <SidebarContextMenu
      state={sidebarContextMenu}
      canOrganize={canEditFolders}
      pending={reorderFolders.isPending || renameFolder.isPending}
      onClose={closeSidebarContextMenu}
      onOpen={(item) => {
        closeSidebarContextMenu()
        activateSidebarItem(item)
      }}
      onRefresh={() => {
        closeSidebarContextMenu()
        void refreshMail()
      }}
      onRename={(item) => {
        closeSidebarContextMenu()
        if (item.type === "folder") setFolderRename({ item, name: item.folderName })
      }}
      onCreateFolder={() => {
        closeSidebarContextMenu()
        setFolderDialogOpen(true)
      }}
      onDelete={(item) => {
        closeSidebarContextMenu()
        confirmDeleteFolder(item)
      }}
    />
  )

  const externalAccountContextMenuNode = (
    <ExternalAccountContextMenu
      state={externalAccountContextMenu}
      onClose={closeExternalAccountContextMenu}
      onOpen={() => {
        if (!externalAccountContextMenu) return
        const account = externalAccountContextMenu.account
        closeExternalAccountContextMenu()
        openExternalFolder(account, "INBOX")
      }}
      onRefresh={() => {
        if (!externalAccountContextMenu) return
        const account = externalAccountContextMenu.account
        closeExternalAccountContextMenu()
        // 右键的不一定是当前选中的账号，externalFolders.refetch() 只会刷当前 key。
        void qc.prefetchQuery({
          queryKey: ["mail-external-folders", account.id],
          queryFn: () => api.externalFolders(account.id),
          staleTime: 0,
        })
      }}
      onSettings={() => {
        closeExternalAccountContextMenu()
        navigate("/profile?tab=mailboxes")
      }}
      onDelete={() => {
        if (!externalAccountContextMenu) return
        const account = externalAccountContextMenu.account
        closeExternalAccountContextMenu()
        confirmDeleteExternalAccount(account)
      }}
    />
  )

  const sidebarContent = (
    <Sidebar collapsible="none" className="h-full w-full border-r border-border/70 bg-sidebar">
      <SidebarHeader
        className={cn("border-b border-border/70 py-3", sidebarCollapsed ? "px-2" : "px-3")}
      >
        <AccountHeader
          collapsed={sidebarCollapsed}
          name={me.data?.user.displayName || selectedMailbox?.address || "BlueMail"}
          email={me.data?.user.email || selectedMailbox?.address}
          avatarUrl={me.data?.user.avatarUrl}
          darkMode={darkMode}
          onToggleTheme={() => setDarkMode((value) => !value)}
          onSettings={openSettings}
        />
        <div className={cn("mt-2 flex gap-2", sidebarCollapsed && "justify-center")}>
          <MailboxSwitcher
            collapsed={sidebarCollapsed}
            mailboxes={mailboxList.data?.items || []}
            selectedMailbox={selectedMailbox}
            allSelected={allMailboxesView}
            onSelect={switchMailbox}
          />
          {!sidebarCollapsed && (
            <Button
              type="button"
              variant="outline"
              size="icon"
              className="h-9 w-9 shrink-0 rounded-lg"
              onClick={copyCurrentMailbox}
              disabled={!selectedMailbox}
              aria-label={uiText("复制邮箱地址")}
              title={uiText("复制邮箱地址")}
            >
              <Copy className="h-4 w-4" />
            </Button>
          )}
        </div>
        {canComposeMail && (
          <Button
            className={cn("mt-2 h-10 w-full rounded-lg text-sm", sidebarCollapsed && "px-0")}
            size={sidebarCollapsed ? "icon" : "default"}
            onClick={() => openCompose()}
            disabled={!selectedMailbox && !allMailboxesView}
          >
            <PencilLine className="h-4 w-4" />
            {!sidebarCollapsed && <span>{uiText("写邮件")}</span>}
          </Button>
        )}
      </SidebarHeader>
      <SidebarContent className="gap-0">
        <SidebarGroup className="p-0">
          {!sidebarCollapsed && (
            <div className="flex items-center justify-between px-2 pb-1 pt-3">
              <SidebarGroupLabel className="m-0 h-5 p-0 text-xs font-semibold uppercase text-muted-foreground">
                {uiText("邮件")}
              </SidebarGroupLabel>
            </div>
          )}
          <SidebarGroupContent>
            <SidebarMenu>{systemMenuItems.map(renderMailMenuItem)}</SidebarMenu>
            {folders.isLoading && <FolderSkeleton />}
          </SidebarGroupContent>
        </SidebarGroup>
        {externalImapEnabled && (
          <SidebarGroup className="p-0">
            {!sidebarCollapsed && (
              <div className="flex items-center justify-between px-2 pb-1 pt-3">
                <Button
                  type="button"
                  variant="ghost"
                  className="h-auto gap-1 p-0 text-xs font-semibold uppercase text-muted-foreground hover:bg-transparent hover:text-foreground [&_svg]:size-3.5"
                  aria-expanded={!externalCollapsed}
                  onClick={() => setExternalCollapsed((value) => !value)}
                >
                  <ChevronDown
                    className={cn(
                      "h-3.5 w-3.5 transition-transform",
                      externalCollapsed && "-rotate-90"
                    )}
                  />
                  <SidebarGroupLabel className="m-0 h-5 p-0 text-xs font-semibold uppercase text-muted-foreground">
                    {uiText("外部邮箱")}
                  </SidebarGroupLabel>
                </Button>
              </div>
            )}
            <SidebarGroupContent>
              {!externalCollapsed && (
                <SidebarMenu>
                  {externalAccountItems.map((account) => {
                    const expanded = expandedExternalAccountIds.includes(account.id)
                    return (
                      <React.Fragment key={account.id}>
                        <SidebarMenuItem
                          data-touch-external={account.id}
                          className="select-none [-webkit-touch-callout:none]"
                          onTouchStart={(event) => beginTouchGesture(event, "external", account.id)}
                          onTouchMove={moveTouchGesture}
                          onTouchEnd={endTouchGesture}
                          onTouchCancel={clearTouchGesture}
                        >
                          <SidebarMenuButton
                            isActive={
                              mailView === "external" && selectedExternalAccountId === account.id
                            }
                            size={sidebarCollapsed ? "default" : "lg"}
                            draggable={
                              !isMobile && !sidebarCollapsed && externalAccountItems.length > 1
                            }
                            onDragStart={(event) => handleExternalAccountDragStart(event, account)}
                            onDragOver={(event) => handleExternalAccountDragOver(event, account)}
                            onDrop={(event) => handleExternalAccountDrop(event, account)}
                            onDragEnd={clearExternalAccountDragState}
                            className={cn(
                              sidebarCollapsed && "justify-center px-0",
                              !sidebarCollapsed &&
                                externalAccountItems.length > 1 &&
                                "cursor-grab active:cursor-grabbing",
                              draggingExternalAccountId === account.id && "opacity-50",
                              externalAccountDropTarget?.id === account.id &&
                                externalAccountDropTarget.edge === "before" &&
                                "shadow-[inset_0_2px_0_hsl(var(--brand))]",
                              externalAccountDropTarget?.id === account.id &&
                                externalAccountDropTarget.edge === "after" &&
                                "shadow-[inset_0_-2px_0_hsl(var(--brand))]"
                            )}
                            title={`${externalAccountLabel(account)}${account.name && account.name !== externalAccountLabel(account) ? ` · ${account.name}` : ""}`}
                            onClick={() => {
                              if (tapAllowed()) toggleExternalAccount(account)
                            }}
                            onContextMenu={(event) =>
                              openExternalAccountContextMenu(event, account)
                            }
                          >
                            <Mail className="h-4 w-4" />
                            {!sidebarCollapsed && (
                              <>
                                <span className="min-w-0 flex-1">
                                  <span className="block truncate">
                                    {externalAccountLabel(account)}
                                  </span>
                                  <span className="block truncate text-xs font-normal text-muted-foreground">
                                    {externalAccountSubtitle(account)}
                                  </span>
                                </span>
                                <ChevronDown
                                  className={cn(
                                    "h-4 w-4 text-muted-foreground transition-transform",
                                    !expanded && "-rotate-90"
                                  )}
                                />
                              </>
                            )}
                          </SidebarMenuButton>
                        </SidebarMenuItem>
                        {!sidebarCollapsed &&
                          expanded &&
                          externalFolderItems.map((item) => (
                            <SidebarMenuItem key={`${account.id}-${item.name}`}>
                              <SidebarMenuButton
                                isActive={externalFolder === item.name}
                                className="pl-8"
                                onClick={() => openExternalFolder(account, item.name)}
                              >
                                {folderIcons[item.role.toLowerCase()] || (
                                  <Inbox className="h-4 w-4" />
                                )}
                                <span>
                                  {folderLabels[item.role] || folderLabels[item.name]
                                    ? uiText(folderLabels[item.role] || folderLabels[item.name])
                                    : item.displayName || item.name}
                                </span>
                                {item.unreadCount > 0 && (
                                  <span className="ml-auto text-xs tabular-nums text-muted-foreground">
                                    {uiText("{0}", [item.unreadCount])}
                                  </span>
                                )}
                              </SidebarMenuButton>
                            </SidebarMenuItem>
                          ))}
                        {!sidebarCollapsed && expanded && externalFolders.isLoading && (
                          <FolderSkeleton />
                        )}
                      </React.Fragment>
                    )
                  })}
                  {!sidebarCollapsed && externalAccountItems.length === 0 && (
                    <div className="py-2 pl-8 pr-3 text-sm text-muted-foreground">
                      {uiText("暂无外部邮箱")}
                    </div>
                  )}
                </SidebarMenu>
              )}
            </SidebarGroupContent>
          </SidebarGroup>
        )}
        <SidebarGroup className="p-0">
          {!sidebarCollapsed && (
            <div className="flex items-center justify-between px-2 pb-1 pt-3">
              <Button
                type="button"
                variant="ghost"
                className="h-auto gap-1 p-0 text-xs font-semibold uppercase text-muted-foreground hover:bg-transparent hover:text-foreground [&_svg]:size-3.5"
                aria-expanded={!foldersCollapsed}
                onClick={() => setFoldersCollapsed((value) => !value)}
              >
                <ChevronDown
                  className={cn(
                    "h-3.5 w-3.5 transition-transform",
                    foldersCollapsed && "-rotate-90"
                  )}
                />
                <SidebarGroupLabel className="m-0 h-5 p-0 text-xs font-semibold uppercase text-muted-foreground">
                  {uiText("文件夹")}
                </SidebarGroupLabel>
              </Button>
            </div>
          )}
          <SidebarGroupContent>
            {!foldersCollapsed && (
              <SidebarMenu>
                {customFolderItems.map(renderMailMenuItem)}
                {!folders.isLoading && customFolderItems.length === 0 && (
                  <div className="py-2 pl-8 pr-3 text-sm text-muted-foreground">
                    {uiText("暂无自定义文件夹")}
                  </div>
                )}
              </SidebarMenu>
            )}
          </SidebarGroupContent>
        </SidebarGroup>
        {canReadMail && (
          <SidebarGroup className="p-0">
            {!sidebarCollapsed && (
              <div className="flex items-center justify-between px-2 pb-1 pt-3">
                <Button
                  type="button"
                  variant="ghost"
                  className="h-auto gap-1 p-0 text-xs font-semibold uppercase text-muted-foreground hover:bg-transparent hover:text-foreground [&_svg]:size-3.5"
                  aria-expanded={!labelsCollapsed}
                  aria-haspopup={canManageSelectedLabels ? "menu" : undefined}
                  onClick={() => {
                    if (tapAllowed()) setLabelsCollapsed((value) => !value)
                  }}
                  onContextMenu={(event) => openLabelContextMenu(event, null)}
                  onKeyDown={(event) => handleLabelContextMenuKeyDown(event, null)}
                  onTouchStart={(event) => beginTouchGesture(event, "label-group", "")}
                  onTouchMove={moveTouchGesture}
                  onTouchEnd={endTouchGesture}
                  onTouchCancel={clearTouchGesture}
                >
                  <ChevronDown
                    className={cn(
                      "h-3.5 w-3.5 transition-transform",
                      labelsCollapsed && "-rotate-90"
                    )}
                  />
                  <SidebarGroupLabel className="m-0 h-5 p-0 text-xs font-semibold uppercase text-muted-foreground">
                    {uiText("标签")}
                  </SidebarGroupLabel>
                </Button>
              </div>
            )}
            <SidebarGroupContent>
              <SidebarMenu>
                {!labelsCollapsed &&
                  labelItems.map((label) => {
                    const colors = { backgroundColor: labelDotColor(label) }
                    return (
                      <SidebarMenuItem
                        key={label.id}
                        className="select-none [-webkit-touch-callout:none]"
                        data-touch-label={label.id}
                        draggable={!isMobile && canManageSelectedLabels && !sidebarCollapsed}
                        onDragStart={(event) => handleLabelDragStart(event, label)}
                        onDragOver={(event) => handleLabelDragOver(event, label)}
                        onDragLeave={() => {
                          if (labelDropTarget?.id === label.id) setLabelDropTarget(null)
                        }}
                        onDrop={(event) => handleLabelDrop(event, label)}
                        onDragEnd={clearLabelDragState}
                        onContextMenu={(event) => openLabelContextMenu(event, label)}
                        onKeyDown={(event) => handleLabelContextMenuKeyDown(event, label)}
                        onTouchStart={(event) => beginTouchGesture(event, "label", label.id)}
                        onTouchMove={moveTouchGesture}
                        onTouchEnd={endTouchGesture}
                        onTouchCancel={clearTouchGesture}
                      >
                        <SidebarMenuButton
                          isActive={mailView === "label" && selectedLabelId === label.id}
                          className={cn(
                            sidebarCollapsed && "justify-center px-0",
                            canManageSelectedLabels &&
                              !sidebarCollapsed &&
                              "cursor-grab active:cursor-grabbing",
                            draggingLabelId === label.id && "opacity-50",
                            labelDropTarget?.id === label.id && "bg-brand-soft/60",
                            labelDropTarget?.id === label.id &&
                              labelDropTarget.edge === "before" &&
                              "border-t-2 border-t-brand",
                            labelDropTarget?.id === label.id &&
                              labelDropTarget.edge === "after" &&
                              "border-b-2 border-b-brand"
                          )}
                          onClick={() => {
                            if (tapAllowed()) openLabel(label.id)
                          }}
                        >
                          <span className="flex w-4 shrink-0 items-center justify-center">
                            <span
                              className="h-2.5 w-2.5 rounded-[2px]"
                              style={{ backgroundColor: colors.backgroundColor }}
                            />
                          </span>
                          {!sidebarCollapsed && (
                            <span className="min-w-0 flex-1 truncate text-sm">{label.name}</span>
                          )}
                        </SidebarMenuButton>
                      </SidebarMenuItem>
                    )
                  })}
                {!labelsCollapsed &&
                  !sidebarCollapsed &&
                  !labels.isLoading &&
                  labelItems.length === 0 && (
                    <div className="px-2 py-1 text-xs text-muted-foreground">
                      {uiText("暂无标签")}
                    </div>
                  )}
                {canManageSelectedLabels && newLabelEditing && (
                  <SidebarMenuItem>
                    <NewLabelButton
                      collapsed={sidebarCollapsed}
                      pending={createLabel.isPending}
                      onCreate={(name) => {
                        const key = name.trim().replace(/\s+/g, " ").toLocaleLowerCase()
                        const duplicate = labelItems.some(
                          (item) =>
                            item.name.trim().replace(/\s+/g, " ").toLocaleLowerCase() === key
                        )
                        if (duplicate) {
                          toast({ title: uiText("标签已存在") })
                        } else {
                          createLabel.mutate(name)
                        }
                        setNewLabelEditing(false)
                      }}
                      editing={newLabelEditing}
                      onEditingChange={setNewLabelEditing}
                      onExpand={toggleSidebar}
                    />
                  </SidebarMenuItem>
                )}
              </SidebarMenu>
              {labels.isLoading && <FolderSkeleton />}
            </SidebarGroupContent>
          </SidebarGroup>
        )}
      </SidebarContent>
      {!isMobile && (
        <div
          className={cn(
            "mt-auto border-t border-border/70 p-2",
            sidebarCollapsed ? "flex flex-col items-center gap-1" : ""
          )}
        >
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
        </div>
      )}
      <LabelContextMenu
        state={canManageSelectedLabels ? labelContextMenu : null}
        onClose={closeLabelContextMenu}
        onCreate={() => {
          closeLabelContextMenu()
          if (!canManageSelectedLabels) return
          if (isMobile) {
            // 菜单与标签编辑器都在侧栏 Sheet 里，长按后 Sheet 不会关闭；
            // 这里保留 setMobileSidebarOpen(true) 作为兜底，防止外部状态把它关掉。
            setMobileSidebarOpen(true)
          } else if (sidebarCollapsed) {
            sidebarPanelRef.current?.expand()
            setSidebarCollapsed(false)
          }
          setLabelsCollapsed(false)
          setNewLabelEditing(true)
        }}
        onOpen={(label) => {
          closeLabelContextMenu()
          openLabel(label.id)
        }}
        onRefresh={() => {
          closeLabelContextMenu()
          void refreshMail()
        }}
        onRename={(label) => {
          closeLabelContextMenu()
          setLabelRename({ label, name: label.name })
        }}
        onDelete={(label) => {
          closeLabelContextMenu()
          confirmDeleteLabel(label)
        }}
      />
      {isMobile && sidebarContextMenuNode}
      {isMobile && externalAccountContextMenuNode}
    </Sidebar>
  )
  function toggleSidebar() {
    if (sidebarCollapsed) {
      sidebarPanelRef.current?.expand()
      setSidebarCollapsed(false)
    } else {
      sidebarPanelRef.current?.collapse()
      setSidebarCollapsed(true)
    }
  }

  const [selectedTaskId, setSelectedTaskId] = React.useState<string | null>(null)
  const [checkedTaskIds, setCheckedTaskIds] = React.useState<string[]>([])

  React.useEffect(() => {
    setSelectedTaskId(null)
    setCheckedTaskIds([])
  }, [mailView, folder, activeMailboxId, selectedExternalAccountId])

  const normalMailLeftPane = (
    <div className="flex h-full min-h-0 flex-col">
      <div className="flex h-full min-h-0 flex-col">
        <div className="relative z-20 shrink-0 px-4 pb-3 pt-3">
          <div className="flex items-center gap-2">
            <div className="group relative min-w-0 flex-1">
              <Search className="absolute left-3 top-1/2 h-4 w-4 -translate-y-1/2 text-muted-foreground transition-colors duration-200 group-focus-within:text-brand/80" />
              <Input
                value={query}
                onChange={(event) => setQuery(event.target.value)}
                placeholder={uiText("搜索发件人、主题、内容...")}
                aria-label={uiText("搜索邮件")}
                maxLength={MAX_SEARCH_QUERY_LENGTH}
                className="h-9 py-2 pl-9 pr-8 text-sm"
              />
            </div>
            <DropdownMenu>
              <DropdownMenuTrigger asChild>
                <Button
                  type="button"
                  variant="ghost"
                  className={cn(
                    "relative inline-flex h-9 flex-none items-center gap-1.5 rounded-lg border px-2.5 text-xs font-normal transition-[border-color,background-color,color,box-shadow] duration-200 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-brand/20",
                    mailFilter === "all"
                      ? "border-input bg-background/80 text-muted-foreground shadow-[var(--control-shadow)] hover:border-brand/30 hover:bg-accent/70 hover:text-foreground"
                      : "border-brand/30 bg-brand-soft text-brand"
                  )}
                >
                  <SlidersHorizontal className="h-4 w-4" />
                  <span className="hidden sm:inline">{uiText("筛选")}</span>
                </Button>
              </DropdownMenuTrigger>
              <DropdownMenuContent align="end">
                {(Object.keys(filterLabels) as MailFilter[])
                  // 远端直连模式没有本地副本，附件数也无法用 IMAP SEARCH 表达；
                  // 这项留着只会永远筛出空列表。
                  .filter(
                    (value) =>
                      value !== "attachments" ||
                      mailView !== "external" ||
                      externalMessagesStoredLocally
                  )
                  .map((value) => (
                    <DropdownMenuItem key={value} onSelect={() => setMailFilter(value)}>
                      {uiText(filterLabels[value])}
                    </DropdownMenuItem>
                  ))}
              </DropdownMenuContent>
            </DropdownMenu>
          </div>
        </div>
        <div className="shrink-0 border-b border-border/70 p-3 md:p-4">
          <div className="flex items-center justify-between gap-2">
            <div className="flex min-w-0 flex-1 items-center gap-2">
              {canOrganizeCurrentView && (
                <Checkbox
                  aria-label={uiText("选择当前页邮件")}
                  checked={
                    compactAllSelected ? true : compactSomeSelected ? "indeterminate" : false
                  }
                  onCheckedChange={(value) => toggleCompactSelectAll(value === true)}
                  className="h-4 w-4 flex-none"
                />
              )}
              <h1
                className="min-w-0 flex-1 truncate whitespace-nowrap text-lg font-semibold md:text-xl"
                title={mailView === "label" && selectedLabel ? selectedLabel.name : viewTitle}
              >
                {mailView === "label" && selectedLabel ? selectedLabel.name : viewTitle}
              </h1>
              <Button
                variant="ghost"
                size="icon"
                className="size-8 flex-none text-muted-foreground"
                onClick={refreshMail}
                disabled={refreshing || autoRefreshing}
                title={autoRefreshing ? uiText("自动刷新中") : uiText("刷新邮件")}
              >
                <RefreshCcw className={cn("h-4 w-4", mailRefreshSpin && "animate-spin")} />
              </Button>
              {selectedCountOnPage > 0 && canOrganizeCurrentView && (
                <BulkActionMenu
                  pending={bulkPending}
                  onAction={runBulkAction}
                  currentFolder={currentBulkFolder}
                  archiveAvailable={externalArchiveAvailable}
                />
              )}
              {selectedCountOnPage > 0 && (
                <span className="text-sm text-muted-foreground">
                  {uiText("已选 {0} 封", [selectedCountOnPage])}
                </span>
              )}
              {/* 与窄屏一致：有勾选时不提供整箱「全部已读」，避免误把未勾选邮件也标为已读。 */}
              {selectedCountOnPage === 0 && canOrganizeCurrentView && (
                <Button
                  variant="ghost"
                  size="icon"
                  className="size-8 flex-none text-muted-foreground"
                  aria-label={uiText("全部已读")}
                  onClick={confirmMarkAllRead}
                  disabled={
                    !activeMailboxId ||
                    markAllRead.isPending ||
                    (mailView === "folder" && query.trim() !== "") ||
                    readAllFilterBlocked ||
                    (mailView !== "folder" && unreadCount === 0)
                  }
                  title={
                    mailView === "folder" && query.trim() !== ""
                      ? uiText("清空搜索后才能全部已读")
                      : readAllFilterBlocked
                        ? uiText("清空筛选后才能全部已读")
                        : mailView === "folder"
                          ? uiText("全部已读")
                          : uiText("当前页标为已读")
                  }
                >
                  <MailCheck className="h-4 w-4" />
                </Button>
              )}
              {selectedCountOnPage === 0 && clearableFolderTarget && (
                <Button
                  type="button"
                  variant="ghost"
                  size="icon"
                  className="size-8 flex-none text-destructive hover:text-destructive"
                  onClick={confirmClearCurrentFolder}
                  disabled={clearFolder.isPending || (messageTotalCount ?? 0) === 0}
                  title={clearableFolderTarget.label}
                  aria-label={clearableFolderTarget.label}
                >
                  <Trash2 className="h-4 w-4" />
                </Button>
              )}
            </div>
          </div>
        </div>
        <ScrollArea
          key={`mail-page-${mailListScope}-${messagePageIndex}`}
          className="min-h-0 flex-1"
        >
          {(mailView === "external" ? externalMessages.isLoading : messages.isLoading) && (
            <MessageSkeleton />
          )}
          {displayedMessages.map((m) => (
            <MessageRow
              key={m.id}
              message={m}
              active={selectedId === m.id}
              checked={compactSelectedIds.includes(m.id)}
              scheduled={scheduledDraftIds.has(m.id)}
              onCheckedChange={(checked) => toggleCompactSelect(m.id, checked)}
              onClick={() => openMessage(m.id)}
              onContextMenu={(event) => openMessageContextMenu(event, m)}
              onLongPress={(x, y) => openMessageMenuAt(x, y, m)}
              onStar={() => toggleStar(m)}
              canOrganize={canOrganizeCurrentView}
            />
          ))}
          {!(mailView === "external" ? externalMessages.isLoading : messages.isLoading) &&
            (mailView === "external" ? externalMessages.isError : messages.isError) && (
              <div role="alert">
                <MailEmptyState
                  tone="danger"
                  text={errorMessage(
                    mailView === "external" ? externalMessages.error : messages.error
                  )}
                  icon={<TriangleAlert className="h-6 w-6" />}
                  action={
                    <Button
                      variant="outline"
                      size="sm"
                      onClick={() =>
                        void (mailView === "external"
                          ? externalMessages.refetch()
                          : messages.refetch())
                      }
                    >
                      {uiText("重试")}
                    </Button>
                  }
                />
              </div>
            )}
          {!(mailView === "external" ? externalMessages.isLoading : messages.isLoading) &&
            !(mailView === "external" ? externalMessages.isError : messages.isError) &&
            visibleMessages.length === 0 && (
              <MailEmptyState
                text={
                  // 服务端 filter 之外还有一层客户端过滤（打开即标已读）：本页
                  // 全被过滤掉时列表空白，但页脚仍按整页算「1–20 / N」。
                  allMessages.length > 0
                    ? uiText("本页没有符合筛选的邮件，可翻到下一页")
                    : uiText(emptyMessage)
                }
                icon={emptyMailIcon(
                  mailView,
                  mailView === "external" ? externalFolder : folder,
                  debouncedQuery.trim() !== ""
                )}
              />
            )}
        </ScrollArea>
        <MailPagination
          pageIndex={messagePageIndex}
          pageSize={messagePageSize}
          itemCount={visibleMessages.length}
          totalCount={messageTotalCount}
          hasPreviousPage={hasPreviousMessagePage}
          hasNextPage={hasNextMessagePage}
          loading={messagePageLoading}
          onPageSizeChange={setMailPageSize}
          onPreviousPage={previousMessagePage}
          onNextPage={() => void nextMessagePage()}
        />
      </div>
    </div>
  )
  const normalMailRightPane = (
    <section className="h-full min-h-0">
      {!selectedId && (
        <div className="mail-detail-empty relative flex h-full items-center justify-center overflow-hidden p-6 text-muted-foreground">
          <div className="mail-detail-empty-inner relative text-center">
            <div className="mail-detail-empty-icon mx-auto mb-4 flex size-16 items-center justify-center rounded-xl border border-border/70 bg-muted/80">
              <Mail className="h-7 w-7 text-brand/70" />
            </div>
            <p className="text-sm">{uiText("选择一封邮件以查看详情")}</p>
          </div>
        </div>
      )}
      {detail.isLoading && (
        <div aria-hidden="true" className="space-y-5 p-5 sm:p-8">
          <div className="flex items-start justify-between gap-4">
            <Skeleton className="h-7 w-2/3 max-w-xl" />
            <div className="hidden shrink-0 gap-2 sm:flex">
              <Skeleton className="h-8 w-16" />
              <Skeleton className="h-8 w-16" />
              <Skeleton className="h-8 w-16" />
            </div>
          </div>
          <div className="flex items-center gap-3 rounded-lg bg-muted/40 p-3">
            <Skeleton className="size-9 shrink-0 rounded-full" />
            <div className="min-w-0 flex-1 space-y-2">
              <Skeleton className="h-3.5 w-1/3" />
              <Skeleton className="h-3 w-2/5" />
            </div>
          </div>
          <div className="space-y-2.5 pt-2">
            <Skeleton className="h-4 w-full" />
            <Skeleton className="h-4 w-[92%]" />
            <Skeleton className="h-4 w-[84%]" />
            <Skeleton className="h-4 w-[61%]" />
          </div>
        </div>
      )}
      {detail.isError && !detail.isLoading && (
        <div role="alert" className="flex h-full items-center justify-center p-6">
          <div className="mail-empty max-w-md text-center">
            <div className="mx-auto mb-4 flex size-14 items-center justify-center rounded-xl border border-border/70 bg-muted/80 text-destructive/80">
              <TriangleAlert className="h-6 w-6" />
            </div>
            <p className="text-sm font-medium text-muted-foreground">
              {errorMessage(detail.error)}
            </p>
            <Button
              className="mt-4"
              variant="outline"
              size="sm"
              onClick={() => void detail.refetch()}
            >
              {uiText("重试")}
            </Button>
          </div>
        </div>
      )}
      {selected && (
        <div className="flex h-full min-h-0 flex-col">
          <div className="border-b border-border/70 p-5 sm:p-6">
            <div className="mb-4 flex flex-wrap items-start justify-between gap-3">
              {/* basis 14rem：按钮组的 max-content 宽度加上它仍放不进一行时，
                      整行换行让标题独占一行；否则 flex-1 会把标题压到 0 宽，
                      长主题就被拆成一字一行。 */}
              <h2 className="min-w-0 grow shrink basis-full break-words pr-2 text-xl font-semibold tracking-tight sm:basis-[14rem]">
                {selected.subject}
              </h2>
              <div className="ml-auto flex max-w-full shrink-0 flex-wrap justify-end gap-2">
                {canSendSelectedMailbox && (
                  <Button variant="default" size="sm" onClick={() => openReply(selected)}>
                    <Reply className="h-4 w-4" />
                    {uiText("回复")}
                  </Button>
                )}
                {canSendSelectedMailbox && (
                  <Button variant="outline" size="sm" onClick={() => openReplyAll(selected)}>
                    <ReplyAll className="h-4 w-4" />
                    {uiText("全部回复")}
                  </Button>
                )}
                {canSendSelectedMailbox && (
                  <Button variant="outline" size="sm" onClick={() => openForward(selected)}>
                    <Forward className="h-4 w-4" />
                    {uiText("转发")}
                  </Button>
                )}
                {mailView !== "external" && selected.sendQueueId && (
                  <Button
                    variant="outline"
                    size="sm"
                    onClick={() => openMessageSendTimeline(selected)}
                  >
                    <History className="h-4 w-4" />
                    {uiText("投递时间线")}
                  </Button>
                )}
                {canSendSelectedMailbox &&
                  canOrganizeSelectedMailbox &&
                  (mailView !== "external" || externalMessagesStoredLocally) && (
                    <span
                      aria-hidden="true"
                      className="mx-0.5 h-5 w-px shrink-0 self-center bg-border/70"
                    />
                  )}
                {(mailView !== "external" || externalMessagesStoredLocally) &&
                  canOrganizeSelectedMailbox &&
                  (mailView !== "external" ||
                    externalActionAllowed("archive", selected.folder, externalMirrorRoles)) &&
                  (isArchiveFolder(selected.folder) ? (
                    <Button
                      variant="outline"
                      size="sm"
                      onClick={() =>
                        move.mutate({
                          id: selected.id,
                          folder: "Inbox",
                          externalAccountId:
                            mailView === "external" ? selectedExternalAccountId || "" : undefined,
                        })
                      }
                    >
                      <ArchiveRestore className="h-4 w-4" />
                      {uiText("取消归档")}
                    </Button>
                  ) : (
                    <Button
                      variant="outline"
                      size="sm"
                      onClick={() =>
                        move.mutate({
                          id: selected.id,
                          folder: "Archive",
                          externalAccountId:
                            mailView === "external" ? selectedExternalAccountId || "" : undefined,
                        })
                      }
                    >
                      <Archive className="h-4 w-4" />
                      {uiText("归档")}
                    </Button>
                  ))}
                {canSendSelectedMailbox &&
                  canOrganizeSelectedMailbox &&
                  (mailView !== "external" || externalMessagesStoredLocally) && (
                    <span
                      aria-hidden="true"
                      className="mx-0.5 h-5 w-px shrink-0 self-center bg-border/70"
                    />
                  )}
                {(mailView !== "external" || externalMessagesStoredLocally) &&
                  canOrganizeSelectedMailbox && (
                    <Button
                      variant="ghost"
                      size="icon"
                      className="size-8 text-destructive hover:text-destructive"
                      title={uiText("删除")}
                      aria-label={uiText("删除")}
                      onClick={() => confirmDeleteMessage(selected)}
                    >
                      <Trash2 className="h-4 w-4" />
                    </Button>
                  )}
              </div>
            </div>
            <MessageMetaPanel
              message={selected}
              {...(canManageSelectedLabels && mailView !== "external"
                ? {
                    availableLabels: labelItems,
                    onAddLabel: (label: MailLabel) => addLabel.mutate({ id: selected.id, label }),
                    onRemoveLabel: (labelId: string) =>
                      removeLabel.mutate({ id: selected.id, labelId }),
                    labelPending: addLabel.isPending || removeLabel.isPending,
                  }
                : {})}
            />
          </div>
          <ScrollArea className="min-h-0 flex-1">
            <div className="p-6">
              <TranslatableMailBody key={selected.id} message={selected} language={language} />
              {selected.attachments && selected.attachments.length > 0 && (
                <div className="mt-8 rounded-xl border border-border/70 p-4">
                  <div className="mb-3 font-medium">{uiText("附件")}</div>
                  <div className="space-y-2">
                    {selected.attachments.map((a) => (
                      <MailAttachment
                        key={`${selected.id}-${a.id}`}
                        {...a}
                        href={attachmentHref(selected, a.id)}
                        sizeLabel={formatBytes(a.sizeBytes)}
                        allowed={canDownloadAttachments}
                      />
                    ))}
                  </div>
                </div>
              )}
            </div>
          </ScrollArea>
        </div>
      )}
    </section>
  )

  const contentView = !canAccessMail ? (
    <PermissionEmptyState
      title={uiText("无邮箱前台权限")}
      description={uiText("当前账号未开启邮箱前台访问权限。")}
      onOpenSettings={openSettings}
    />
  ) : !canReadMail ? (
    <PermissionEmptyState
      title={uiText("无邮件查看权限")}
      description={uiText("当前账号可以访问邮箱前台，但未开启邮件查看权限。")}
      onOpenSettings={openSettings}
    />
  ) : !mailboxList.isLoading && !hasMailboxes ? (
    <NoMailboxState onOpenSettings={openSettings} />
  ) : mailView === "scheduled" && canScheduleSelectedMailbox ? (
    <ScheduledSendView
      part="both"
      selectedTaskId={selectedTaskId}
      onSelectedTaskChange={setSelectedTaskId}
      checkedTaskIds={checkedTaskIds}
      onCheckedTaskIdsChange={setCheckedTaskIds}
      items={visibleScheduledItems}
      total={filteredScheduledItems.length}
      loading={scheduledSends.isLoading}
      refreshing={scheduledSends.isFetching}
      query={query}
      onQueryChange={setQuery}
      statusFilter={scheduledStatusFilter}
      onStatusFilterChange={setScheduledStatusFilter}
      onRefresh={() => void scheduledSends.refetch()}
      cancelingId={cancelingScheduledId}
      onCancel={(item) => cancelScheduledSend.mutate(item)}
      onBatchCancel={confirmBatchCancelScheduled}
      batchPending={batchCancelScheduled.isPending}
      canMutate={canScheduleSelectedMailbox}
      pageIndex={scheduledPageIndex}
      pageSize={scheduledPageSize}
      onPageIndexChange={setScheduledPageIndex}
      onPageSizeChange={(size) => {
        setScheduledPageSize(size)
        setScheduledPageIndex(0)
      }}
    />
  ) : mailView === "scheduled" ? (
    <PermissionEmptyState
      title={uiText("无定时发送权限")}
      description={uiText("当前账号不能查看或管理定时发送任务。")}
      onOpenSettings={openSettings}
    />
  ) : mailView === "sendQueue" && canViewSendQueue ? (
    <SendQueueView
      part="both"
      selectedTaskId={selectedTaskId}
      onSelectedTaskChange={setSelectedTaskId}
      checkedTaskIds={checkedTaskIds}
      onCheckedTaskIdsChange={setCheckedTaskIds}
      items={visibleSendQueueItems}
      total={sendQueueTotal}
      nextCursor={sendQueue.data?.nextCursor || ""}
      onAdvancePage={(cursor) => advanceSendQueueCursor(cursor)}
      loading={sendQueue.isLoading}
      refreshing={sendQueue.isFetching}
      onRefresh={() => void sendQueue.refetch()}
      status={sendQueueStatus}
      messageId={sendQueueMessageId}
      recipient={sendQueueRecipient}
      from={sendQueueFrom}
      to={sendQueueTo}
      pendingId={sendQueuePendingId}
      onStatusChange={setSendQueueStatus}
      onMessageIdChange={setSendQueueMessageId}
      onRecipientChange={setSendQueueRecipient}
      onFromChange={setSendQueueFrom}
      onToChange={setSendQueueTo}
      onClearFilters={() => {
        setSendQueueMessageId("")
        setSendQueueRecipient("")
        setSendQueueFrom("")
        setSendQueueTo("")
        setSendQueueStatus("all")
        setQuery("")
      }}
      onRetry={(item) => retrySendQueue.mutate(item)}
      onCancel={(item) => cancelSendQueue.mutate(item)}
      onBatchCancel={confirmBatchCancelSendQueue}
      batchPending={batchCancelSendQueue.isPending}
      onBatchRetry={(items) => {
        items
          .filter((i) => i.status === "failed" && i.retryable !== false)
          .forEach((i) => retrySendQueue.mutate(i))
      }}
      onAudit={(item) => setSendQueueAuditId(item.id)}
      onClearQueue={confirmClearSendQueue}
      clearing={clearSendQueue.isPending}
      activeCount={sendQueueCount}
      canMutate={canSendSelectedMailbox}
      searchQuery={query}
      onSearchQueryChange={setQuery}
      pageIndex={sendQueuePageIndex}
      pageSize={sendQueuePageSize}
      onPreviousPage={() => setSendQueuePageIndex((p) => Math.max(0, p - 1))}
      onPageSizeChange={(size) => setSendQueuePageSize(size)}
    />
  ) : mailView === "sendQueue" ? (
    <PermissionEmptyState
      title={uiText("无发送队列权限")}
      description={uiText("当前账号不能查看发送队列。")}
      onOpenSettings={openSettings}
    />
  ) : isMobile || displayMode === "compact" ? (
    <CompactMailView
      title={viewTitle}
      hideTitle={isMobile}
      searchQuery={query}
      onSearchQueryChange={setQuery}
      currentFolder={currentBulkFolder}
      icon={
        mailView === "label" && selectedLabel ? (
          <Badge variant="outline" className="gap-1.5 rounded-lg font-normal">
            <span
              className="h-2.5 w-2.5 shrink-0 rounded-[2px]"
              style={{ backgroundColor: labelDotColor(selectedLabel) }}
            />
            {selectedLabel.name}
          </Badge>
        ) : undefined
      }
      messages={displayedMessages}
      pageItemCount={visibleMessages.length}
      total={messageTotalCount}
      selectedIds={compactSelectedIds}
      allSelected={compactAllSelected}
      someSelected={compactSomeSelected}
      loading={mailView === "external" ? externalMessages.isLoading : messages.isLoading}
      pageIndex={messagePageIndex}
      pageSize={messagePageSize}
      hasPreviousPage={hasPreviousMessagePage}
      hasNextPage={hasNextMessagePage}
      pageLoading={messagePageLoading}
      onPageSizeChange={setMailPageSize}
      onPreviousPage={previousMessagePage}
      onNextPage={() => void nextMessagePage()}
      emptyMessage={uiText(emptyMessage)}
      emptyIcon={emptyMailIcon(
        mailView,
        mailView === "external" ? externalFolder : folder,
        debouncedQuery.trim() !== ""
      )}
      selectedId={selectedId}
      selected={selected}
      detailLoading={detail.isLoading}
      threadMessages={thread.data?.items || []}
      labels={labelItems}
      labelPending={addLabel.isPending || removeLabel.isPending}
      folders={folders.data?.items || []}
      externalRoles={externalMirrorRoles}
      archiveAvailable={externalArchiveAvailable}
      folderLabel={(item) =>
        folderLabels[item.name] ? uiText(folderLabels[item.name]) : item.name
      }
      canManageBlocked={canManageBlocked}
      onMoveToFolder={moveMessageToFolder}
      onAllowSender={allowSender}
      onMarkAllRead={confirmMarkAllRead}
      markAllReadPending={markAllRead.isPending}
      onRefresh={() => void refreshMail()}
      refreshing={refreshing || autoRefreshing}
      onClearFolder={confirmClearCurrentFolder}
      clearFolderLabel={clearableFolderTarget?.label}
      clearFolderPending={clearFolder.isPending}
      markAllReadDisabled={
        !activeMailboxId ||
        markAllRead.isPending ||
        (mailView === "folder" && query.trim() !== "") ||
        readAllFilterBlocked ||
        (mailView !== "folder" && unreadCount === 0)
      }
      markAllReadTitle={
        mailView === "folder" && query.trim() !== ""
          ? uiText("清空搜索后才能全部已读")
          : readAllFilterBlocked
            ? uiText("清空筛选后才能全部已读")
            : mailView === "folder"
              ? uiText("全部已读")
              : uiText("当前页标为已读")
      }
      filterLabel={mailFilter === "all" ? "" : uiText(filterLabels[mailFilter])}
      onClearFilter={() => setMailFilter("all")}
      onSelect={openMessage}
      onSelectAll={toggleCompactSelectAll}
      onToggleSelected={toggleCompactSelect}
      scheduledDraftIds={scheduledDraftIds}
      onCloseReader={closeReader}
      onStar={toggleStar}
      onReply={openReply}
      onReplyAll={openReplyAll}
      onForward={openForward}
      onSendTimeline={openMessageSendTimeline}
      onArchive={(message) => {
        if (mailView !== "external" || externalMessagesStoredLocally)
          move.mutate({
            id: message.id,
            folder: isArchiveFolder(message.folder) ? "Inbox" : "Archive",
            externalAccountId:
              mailView === "external" ? selectedExternalAccountId || "" : undefined,
          })
      }}
      onDelete={(message) => {
        if (mailView !== "external" || externalMessagesStoredLocally) confirmDeleteMessage(message)
      }}
      onToggleRead={(message) =>
        mailView === "external" && selectedExternalAccountId
          ? markExternalRead.mutate({
              id: selectedExternalAccountId,
              remoteId: message.id,
              read: !message.isRead,
            })
          : markRead.mutate({ id: message.id, read: !message.isRead })
      }
      onAddLabel={(message, label) => addLabel.mutate({ id: message.id, label })}
      onRemoveLabel={(message, labelId) => removeLabel.mutate({ id: message.id, labelId })}
      bulkPending={bulkPending}
      onBulkAction={runBulkAction}
      onContextMenu={openMessageContextMenu}
      onLongPressMenu={openMessageMenuAt}
      canSend={canSendSelectedMailbox}
      canOrganize={canOrganizeCurrentView}
      canManageLabels={canManageSelectedLabels && mailView !== "external"}
      canDownloadAttachments={canDownloadAttachments}
      language={language}
    />
  ) : (
    normalMailLeftPane
  )

  const renderTaskPane = (part: "left" | "right") =>
    mailView === "scheduled" && canScheduleSelectedMailbox ? (
      <ScheduledSendView
        part={part}
        selectedTaskId={selectedTaskId}
        onSelectedTaskChange={setSelectedTaskId}
        checkedTaskIds={checkedTaskIds}
        onCheckedTaskIdsChange={setCheckedTaskIds}
        items={visibleScheduledItems}
        total={filteredScheduledItems.length}
        loading={scheduledSends.isLoading}
        refreshing={scheduledSends.isFetching}
        query={query}
        onQueryChange={setQuery}
        statusFilter={scheduledStatusFilter}
        onStatusFilterChange={setScheduledStatusFilter}
        onRefresh={() => void scheduledSends.refetch()}
        cancelingId={cancelingScheduledId}
        onCancel={(item) => cancelScheduledSend.mutate(item)}
        onBatchCancel={confirmBatchCancelScheduled}
        batchPending={batchCancelScheduled.isPending}
        canMutate={canScheduleSelectedMailbox}
        pageIndex={scheduledPageIndex}
        pageSize={scheduledPageSize}
        onPageIndexChange={setScheduledPageIndex}
        onPageSizeChange={(size) => {
          setScheduledPageSize(size)
          setScheduledPageIndex(0)
        }}
      />
    ) : mailView === "sendQueue" && canViewSendQueue ? (
      <SendQueueView
        part={part}
        selectedTaskId={selectedTaskId}
        onSelectedTaskChange={setSelectedTaskId}
        checkedTaskIds={checkedTaskIds}
        onCheckedTaskIdsChange={setCheckedTaskIds}
        items={visibleSendQueueItems}
        total={sendQueueTotal}
        nextCursor={sendQueue.data?.nextCursor || ""}
        onAdvancePage={(cursor) => advanceSendQueueCursor(cursor)}
        loading={sendQueue.isLoading}
        refreshing={sendQueue.isFetching}
        onRefresh={() => void sendQueue.refetch()}
        status={sendQueueStatus}
        messageId={sendQueueMessageId}
        recipient={sendQueueRecipient}
        from={sendQueueFrom}
        to={sendQueueTo}
        pendingId={sendQueuePendingId}
        onStatusChange={setSendQueueStatus}
        onMessageIdChange={setSendQueueMessageId}
        onRecipientChange={setSendQueueRecipient}
        onFromChange={setSendQueueFrom}
        onToChange={setSendQueueTo}
        onClearFilters={() => {
          setSendQueueMessageId("")
          setSendQueueRecipient("")
          setSendQueueFrom("")
          setSendQueueTo("")
          setSendQueueStatus("all")
          setQuery("")
        }}
        onRetry={(item) => retrySendQueue.mutate(item)}
        onCancel={(item) => cancelSendQueue.mutate(item)}
        onBatchCancel={confirmBatchCancelSendQueue}
        batchPending={batchCancelSendQueue.isPending}
        onBatchRetry={(items) => {
          items
            .filter((i) => i.status === "failed" && i.retryable !== false)
            .forEach((i) => retrySendQueue.mutate(i))
        }}
        onAudit={(item) => setSendQueueAuditId(item.id)}
        onClearQueue={confirmClearSendQueue}
        clearing={clearSendQueue.isPending}
        activeCount={sendQueueCount}
        canMutate={canSendSelectedMailbox}
        searchQuery={query}
        onSearchQueryChange={setQuery}
        pageIndex={sendQueuePageIndex}
        pageSize={sendQueuePageSize}
        onPreviousPage={() => setSendQueuePageIndex((p) => Math.max(0, p - 1))}
        onPageSizeChange={(size) => setSendQueuePageSize(size)}
      />
    ) : null

  const desktopSplittable =
    !isMobile &&
    displayMode !== "compact" &&
    canAccessMail &&
    canReadMail &&
    (mailboxList.isLoading || hasMailboxes) &&
    ((mailView === "scheduled" && canScheduleSelectedMailbox) ||
      (mailView === "sendQueue" && canViewSendQueue) ||
      (mailView !== "scheduled" && mailView !== "sendQueue"))

  const renderedContent = desktopSplittable ? (
    <ResizablePanelGroup direction="horizontal" className="min-h-0 flex-1">
      <ResizablePanel defaultSize="28%" minSize="22%" maxSize="38%">
        {mailView === "scheduled" || mailView === "sendQueue"
          ? renderTaskPane("left")
          : normalMailLeftPane}
      </ResizablePanel>
      <ResizableHandle />
      <ResizablePanel defaultSize="72%" minSize="44%">
        <section className="h-full min-h-0">
          {mailView === "scheduled" || mailView === "sendQueue"
            ? renderTaskPane("right")
            : normalMailRightPane}
        </section>
      </ResizablePanel>
    </ResizablePanelGroup>
  ) : (
    contentView
  )

  return (
    <div className="h-svh overflow-hidden bg-background">
      <SidebarProvider className="h-full min-h-0 w-full flex-col">
        {isMobile ? (
          <div className="flex h-full min-h-0 flex-col">
            {!selectedId && (
              <header className="flex min-h-14 shrink-0 flex-wrap items-center gap-2 border-b border-border/70 px-3 py-2">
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
                    <SheetTitle className="sr-only">{uiText("邮箱导航")}</SheetTitle>
                    <div className="h-svh">{sidebarContent}</div>
                  </SheetContent>
                </Sheet>

                <div className="min-w-0 flex-1 truncate text-lg font-semibold">
                  {mailView === "label" && selectedLabel ? (
                    <Badge variant="outline" className="gap-1.5 rounded-lg font-normal">
                      <span
                        className="h-2.5 w-2.5 shrink-0 rounded-[2px]"
                        style={{
                          backgroundColor: labelDotColor(selectedLabel),
                        }}
                      />
                      {selectedLabel.name}
                    </Badge>
                  ) : (
                    viewTitle
                  )}
                </div>
                {canSendSelectedMailbox && (
                  <Button
                    type="button"
                    size="icon"
                    onClick={() => openCompose()}
                    disabled={!selectedMailbox}
                    aria-label={uiText("写邮件")}
                  >
                    <PencilLine className="h-4 w-4" />
                  </Button>
                )}
              </header>
            )}
            <section className="flex min-h-0 flex-1 flex-col">{renderedContent}</section>
          </div>
        ) : (
          <ResizablePanelGroup direction="horizontal" className="h-full min-h-0 w-full">
            <ResizablePanel
              panelRef={sidebarPanelRef}
              collapsible
              collapsedSize={56}
              defaultSize={getSidebarWidth()}
              minSize={SIDEBAR_MIN_WIDTH}
              maxSize={SIDEBAR_MAX_WIDTH}
              groupResizeBehavior="preserve-pixel-size"
              onResize={({ inPixels }) => {
                setSidebarCollapsed(inPixels <= 60)
                if (inPixels > 60) saveSidebarWidth(inPixels)
              }}
            >
              {sidebarContent}
            </ResizablePanel>
            <ResizableHandle />
            <ResizablePanel defaultSize="85%" minSize="60%">
              <section className="flex h-full min-h-0 flex-col">{renderedContent}</section>
            </ResizablePanel>
          </ResizablePanelGroup>
        )}
      </SidebarProvider>

      {(composeOpen || composeDraft) && (
        <React.Suspense fallback={null}>
          <ComposeDialog
            key={composeDraft?.key}
            mailbox={selectedMailbox}
            mailboxes={sendableMailboxes}
            open={composeOpen}
            draft={composeDraft}
            limits={user?.limits}
            canSend={canComposeMail}
            canManageDrafts={canManageSelectedDrafts}
            canSchedule={canScheduleSelectedMailbox}
            canManageSignatures={canManageSignatures && selectedMailboxOwned}
            onOpenChange={(open) => {
              setComposeOpen(open)
              if (!open) setComposeDraft(undefined)
            }}
            onSent={() => {
              // 已关闭的 A 仍可能完成发送；它不能关闭后来新建的 B。
              if (composeGeneration === composeGenerationRef.current) {
                setComposeOpen(false)
                setComposeDraft(undefined)
              }
              qc.invalidateQueries({ queryKey: ["messages"] })
              qc.invalidateQueries({ queryKey: ["folders"] })
              qc.invalidateQueries({ queryKey: ["mail-stats"] })
              qc.invalidateQueries({ queryKey: ["labels"] })
              qc.invalidateQueries({ queryKey: ["scheduled-sends"] })
              qc.invalidateQueries({ queryKey: ["send-queue"] })
              // 回复后原会话里多了一封（已发送），面板计数与条目必须跟着刷新。
              qc.invalidateQueries({ queryKey: ["message-thread"] })
            }}
          />
        </React.Suspense>
      )}
      <SendQueueAuditDialog
        open={!!sendQueueAuditId}
        loading={sendQueueAudit.isLoading}
        events={sendQueueAudit.data?.items || []}
        onOpenChange={(open) => {
          if (!open) setSendQueueAuditId("")
        }}
      />
      <MessageContextMenu
        state={messageContextMenu}
        labels={labelItems}
        folders={folders.data?.items || []}
        externalRoles={externalMirrorRoles}
        canManageBlocked={canManageBlocked}
        canSend={canSendSelectedMailbox}
        canOrganize={canOrganizeSelectedMailbox}
        canManageLabels={canManageSelectedLabels && mailView !== "external"}
        labelPending={addLabel.isPending || removeLabel.isPending}
        onClose={closeMessageContextMenu}
        onAction={runMessageContextAction}
        onMoveToFolder={(message, folderName) => {
          closeMessageContextMenu()
          moveMessageToFolder(message, folderName)
        }}
        onToggleLabel={(message, label) => {
          const active = (message.labels || []).some(
            (item) =>
              item.id === label.id ||
              item.name.trim().toLowerCase() === label.name.trim().toLowerCase()
          )
          if (active)
            removeLabel.mutate({ id: message.id, labelId: label.id, labelName: label.name })
          else addLabel.mutate({ id: message.id, label })
        }}
        onAllowSender={allowSender}
      />
      {!isMobile && sidebarContextMenuNode}
      {!isMobile && externalAccountContextMenuNode}
      <RenameLabelDialog
        state={labelRename}
        pending={updateLabel.isPending}
        onOpenChange={(open) => {
          if (!open) setLabelRename(null)
        }}
        onNameChange={(name) =>
          setLabelRename((current) => (current ? { ...current, name } : current))
        }
        onSave={(name) => {
          if (!labelRename) return
          updateLabel.mutate({ id: labelRename.label.id, name })
        }}
      />
      <CreateFolderDialog
        open={folderDialogOpen}
        pending={createFolder.isPending}
        onOpenChange={setFolderDialogOpen}
        onCreate={(name) => createFolder.mutate(name)}
      />
      <RenameFolderDialog
        state={folderRename}
        pending={renameFolder.isPending}
        onOpenChange={(open) => {
          if (!open) setFolderRename(null)
        }}
        onNameChange={(name) =>
          setFolderRename((current) => (current ? { ...current, name } : current))
        }
        onSave={(name) => {
          if (folderRename) renameFolder.mutate({ item: folderRename.item, name })
        }}
      />
      <ConfirmDialog
        open={!!pendingConfirm}
        title={pendingConfirm?.title || ""}
        description={pendingConfirm?.description}
        confirmText={pendingConfirm?.confirmText || uiText("确认")}
        destructive={!!pendingConfirm?.destructive}
        pending={
          deleteLabel.isPending ||
          deleteExternalAccount.isPending ||
          del.isPending ||
          bulkPending ||
          clearSendQueue.isPending ||
          batchCancelScheduled.isPending ||
          batchCancelSendQueue.isPending ||
          clearFolder.isPending ||
          deleteFolder.isPending
        }
        onOpenChange={(open) => {
          if (!open) setPendingConfirm(null)
        }}
        onConfirm={() => pendingConfirm?.onConfirm()}
      />
    </div>
  )
}

function buildMailMenuItems(
  folders: MailFolder[],
  starredCount: number,
  includeStarred: boolean,
  restrictedFolders: boolean,
  scheduledCount: number,
  includeScheduled: boolean,
  sendQueueCount: number,
  includeSendQueue: boolean
): MailMenuItem[] {
  const byName = new Map(folders.map((item) => [item.name, item]))
  const normalizedFolders = restrictedFolders
    ? [...folders]
    : ["Inbox", "Drafts", "Sent", "Archive", "Spam", "Trash"].map(
        (name) =>
          byName.get(name) || {
            id: `virtual-${name}`,
            name,
            role: name.toLowerCase(),
            sortOrder: 0,
            unreadCount: 0,
            totalCount: 0,
            uidValidity: 0,
            uidNext: 1,
            highestModseq: 1,
          }
      )
  for (const item of folders) {
    if (!normalizedFolders.some((folder) => folder.name === item.name)) normalizedFolders.push(item)
  }
  const folderItems: MailMenuItem[] = normalizedFolders.map((item) => ({
    type: "folder",
    key: item.id,
    folderId: item.id,
    folderName: item.name,
    label: folderLabels[item.name] ? uiText(folderLabels[item.name]) : item.name,
    icon: folderIcons[(item.role || "").toLowerCase()] || <Inbox className="h-4 w-4" />,
    count: item.name === "Drafts" ? item.totalCount : item.unreadCount,
    custom: isCustomMailFolder(item),
    order: isCustomMailFolder(item) ? item.sortOrder || 100000 : menuAnchorOrder(item.name),
  }))
  const starredItem: MailMenuItem = {
    type: "starred",
    key: "starred",
    label: "星标邮件",
    icon: <Star className="h-4 w-4" />,
    count: starredCount,
    order: 2000,
  }
  const scheduledItem: MailMenuItem = {
    type: "scheduled",
    key: "scheduled",
    label: "定时发送",
    icon: <Clock3 className="h-4 w-4" />,
    count: scheduledCount,
    order: 6000,
  }
  const sendQueueItem: MailMenuItem = {
    type: "sendQueue",
    key: "send-queue",
    label: "发送队列",
    icon: <History className="h-4 w-4" />,
    count: sendQueueCount,
    order: 6500,
  }
  const specialItems: MailMenuItem[] = includeStarred ? [starredItem] : []
  if (includeScheduled) specialItems.push(scheduledItem)
  if (includeSendQueue) specialItems.push(sendQueueItem)
  return [...folderItems, ...specialItems].sort(
    (a, b) => a.order - b.order || a.label.localeCompare(b.label)
  )
}

function isCustomMailFolder(folder: Pick<MailFolder, "name" | "id">) {
  return (
    !folder.id.startsWith("virtual-") &&
    !["inbox", "sent", "drafts", "archive", "spam", "trash"].includes(
      folder.name.trim().toLowerCase()
    )
  )
}

function compareMailFolders(a: MailFolder, b: MailFolder) {
  return (
    (isCustomMailFolder(a) ? a.sortOrder || 100000 : menuAnchorOrder(a.name)) -
      (isCustomMailFolder(b) ? b.sortOrder || 100000 : menuAnchorOrder(b.name)) ||
    a.name.localeCompare(b.name)
  )
}

function assignCustomFolderOrders(items: MailMenuItem[]) {
  const out: { id: string; sortOrder: number }[] = []
  for (let i = 0; i < items.length; i++) {
    const item = items[i]
    if (!isCustomMenuFolder(item)) continue
    let start = 0
    for (let j = i - 1; j >= 0; j--) {
      if (!isCustomMenuFolder(items[j])) {
        start = items[j].order
        break
      }
    }
    const groupStart = i
    let groupEnd = i
    while (groupEnd + 1 < items.length && isCustomMenuFolder(items[groupEnd + 1])) groupEnd++
    let end = start + (groupEnd - groupStart + 2) * 1000
    for (let j = groupEnd + 1; j < items.length; j++) {
      if (!isCustomMenuFolder(items[j])) {
        end = items[j].order
        break
      }
    }
    const step = Math.max(1, Math.floor((end - start) / (groupEnd - groupStart + 2)))
    for (let j = groupStart; j <= groupEnd; j++) {
      const folder = items[j] as Extract<MailMenuItem, { type: "folder" }>
      out.push({ id: folder.folderId, sortOrder: start + step * (j - groupStart + 1) })
    }
    i = groupEnd
  }
  return out
}

function isCustomMenuFolder(item: MailMenuItem): item is Extract<MailMenuItem, { type: "folder" }> {
  return item.type === "folder" && item.custom
}

function menuAnchorOrder(name: string) {
  switch (name) {
    case "Inbox":
      return 1000
    case "Drafts":
      return 3000
    case "Sent":
      return 4000
    case "Archive":
      return 5000
    case "Trash":
      return 7000
    case "Spam":
      return 8000
    default:
      return 100000
  }
}

function FolderSkeleton() {
  useUiLanguage()

  return (
    <div className="space-y-2 p-2">
      <Skeleton className="h-8 w-full" />
      <Skeleton className="h-8 w-4/5" />
      <Skeleton className="h-8 w-3/4" />
    </div>
  )
}
function MessageSkeleton({ compact = false }: { compact?: boolean }) {
  useUiLanguage()

  // 占位行按真实邮件行的节奏排，加载完成后不跳高度。默认详细模式是
  // 三行（发件人 + 日期 / 主题 / 摘要），紧凑模式是两行网格。
  const subjectWidths = ["w-[78%]", "w-[62%]", "w-[71%]", "w-[84%]", "w-[57%]", "w-[73%]"]
  const previewWidths = ["w-[54%]", "w-[66%]", "w-[45%]", "w-[61%]", "w-[40%]", "w-[52%]"]

  if (compact) {
    return (
      <div aria-hidden="true">
        {Array.from({ length: 6 }).map((_, index) => (
          <div
            key={index}
            data-mail-skeleton="row"
            className="flex items-start gap-3 border-b border-border/60 px-3 py-3 sm:grid sm:grid-cols-[28px_minmax(140px,220px)_minmax(0,1fr)_104px] sm:items-center sm:gap-2 sm:px-4 sm:py-2"
          >
            <Skeleton className="hidden h-4 w-4 rounded-full sm:block" />
            <div className="min-w-0 flex-1 sm:contents">
              <div className="flex items-center justify-between gap-2 sm:block">
                <Skeleton className="h-3.5 w-2/5 sm:w-3/4" />
                <Skeleton className="h-3 w-12 sm:hidden" />
              </div>
              <div className="mt-2 space-y-1.5 sm:mt-0.5 sm:space-y-1">
                <Skeleton className={cn("h-3.5", subjectWidths[index])} />
                <Skeleton className={cn("h-3", previewWidths[index])} />
              </div>
            </div>
            <Skeleton className="hidden h-3 w-14 sm:block" />
          </div>
        ))}
      </div>
    )
  }

  return (
    <div aria-hidden="true">
      {Array.from({ length: 6 }).map((_, index) => (
        <div
          key={index}
          data-mail-skeleton="row"
          className="flex items-start gap-3 border-b border-border/60 px-3 py-1.5"
        >
          <div className="hidden w-5 shrink-0 md:block" />
          <div className="min-w-0 flex-1 space-y-2">
            <div className="flex items-center justify-between gap-2">
              <Skeleton className="h-4 w-2/5 max-w-[180px]" />
              <Skeleton className="h-3.5 w-10" />
            </div>
            <Skeleton className={cn("h-4", subjectWidths[index])} />
            <Skeleton className={cn("h-3", previewWidths[index])} />
          </div>
        </div>
      ))}
    </div>
  )
}

function getEmptyMessage(
  mailView: MailView,
  folder: string,
  total: number,
  searching: boolean,
  filtered: boolean
) {
  if (mailView === "external") {
    if (total > 0) return "当前筛选条件下没有远端邮件"
    if (searching) return "当前搜索没有匹配的远端邮件"
    if (filtered) return "当前筛选条件下没有远端邮件"
    return "远端文件夹没有邮件"
  }
  if (mailView === "scheduled") return total === 0 ? "没有待发送邮件" : "当前搜索没有匹配的定时邮件"
  if (mailView === "sendQueue") return total === 0 ? "发送队列为空" : "当前搜索没有匹配的发送任务"
  if (total > 0) return "当前筛选条件下没有邮件"
  // 搜索/筛选无结果时不能报「收件箱暂时为空」：文件夹里明明有邮件，
  // 只是当前条件没有命中，用户会以为整箱被清空了。
  if (searching) return "当前搜索没有匹配的邮件"
  if (filtered) return "当前筛选条件下没有邮件"
  if (mailView === "starred") return "暂无星标邮件"
  if (mailView === "label") return "当前标签没有邮件"
  if (folder === "Inbox") return "收件箱暂时为空"
  if (folder === "Drafts") return "还没有草稿"
  if (folder === "Sent") return "还没有已发送邮件"
  if (folder === "Trash") return "回收站是空的"
  if (folder === "Spam") return "暂无垃圾邮件"
  return "当前文件夹没有邮件"
}

function externalAccountLabel(account: ExternalImapAccount) {
  return account.oauthEmail || account.username || account.name || uiText("外部邮箱")
}

function externalAccountSubtitle(account: ExternalImapAccount) {
  const label = externalAccountLabel(account)
  const mode = uiText(account.storageMode === "local" ? "同步" : "直连")
  const name = account.name && account.name !== label ? account.name : ""
  return [name, account.host, mode].filter(Boolean).join(" · ")
}

function emptyMailIcon(mailView: MailView, folder: string, searching: boolean) {
  if (searching) return <Search className="h-6 w-6" />
  if (mailView === "starred") return <Star className="h-6 w-6" />
  if (mailView === "label") return <Tag className="h-6 w-6" />
  if (mailView === "scheduled") return <Clock3 className="h-6 w-6" />
  if (mailView === "sendQueue") return <History className="h-6 w-6" />
  switch (folder) {
    case "Inbox":
      return <Inbox className="h-6 w-6" />
    case "Sent":
      return <Send className="h-6 w-6" />
    case "Drafts":
      return <PencilLine className="h-6 w-6" />
    case "Trash":
      return <Trash2 className="h-6 w-6" />
    case "Spam":
      return <Ban className="h-6 w-6" />
    case "Archive":
      return <Archive className="h-6 w-6" />
    default:
      return <MailOpen className="h-6 w-6" />
  }
}

function MailEmptyState({
  text,
  icon,
  action,
  tone = "brand",
}: {
  text: string
  icon?: React.ReactNode
  action?: React.ReactNode
  tone?: "brand" | "danger"
}) {
  return (
    <div className="mail-empty flex min-h-52 flex-col items-center justify-center gap-3 px-6 py-10 text-center">
      <div
        className={cn(
          "flex size-14 items-center justify-center rounded-xl border border-border/70 bg-muted/80",
          tone === "danger" ? "text-destructive/80" : "text-brand/70"
        )}
      >
        {icon ?? <MailOpen className="h-6 w-6" />}
      </div>
      <div className="text-sm font-medium text-muted-foreground">{text}</div>
      {action}
    </div>
  )
}

function NoMailboxState({ onOpenSettings }: { onOpenSettings: () => void }) {
  useUiLanguage()

  return (
    <div className="grid min-h-0 flex-1 place-items-center p-6">
      <div className="mail-empty w-full max-w-md rounded-xl border border-dashed border-border/80 bg-muted/20 p-8 text-center">
        <div className="mx-auto mb-4 grid size-16 place-items-center rounded-xl border border-border/70 bg-muted/80">
          <Mail className="h-7 w-7 text-brand/70" />
        </div>
        <div className="text-lg font-semibold">{uiText("还没有可用邮箱")}</div>
        <div className="mt-2 text-sm text-muted-foreground">
          {uiText("请在个人中心申请邮箱，或联系管理员为当前账号分配邮箱。")}
        </div>
        <Button className="mt-5" onClick={onOpenSettings}>
          <Settings className="h-4 w-4" />
          {uiText("前往个人中心")}
        </Button>
      </div>
    </div>
  )
}

function PermissionEmptyState({
  title,
  description,
  onOpenSettings,
}: {
  title: string
  description: string
  onOpenSettings: () => void
}) {
  useUiLanguage()

  return (
    <div className="grid min-h-0 flex-1 place-items-center p-6">
      <div className="mail-empty w-full max-w-md rounded-xl border border-dashed border-border/80 bg-muted/20 p-8 text-center">
        <div className="mx-auto mb-4 grid size-16 place-items-center rounded-xl border border-border/70 bg-muted/80">
          <ShieldCheck className="h-7 w-7 text-brand/70" />
        </div>
        <div className="text-lg font-semibold">{uiText(title)}</div>
        <div className="mt-2 text-sm text-muted-foreground">{uiText(description)}</div>
        <Button className="mt-5" onClick={onOpenSettings}>
          <Settings className="h-4 w-4" />
          {uiText("前往个人中心")}
        </Button>
      </div>
    </div>
  )
}

type ScheduledStatusFilter = "all" | ScheduledSend["status"]

function ScheduledSendView(props: {
  part?: "left" | "right" | "both"
  selectedTaskId: string | null
  onSelectedTaskChange: (id: string | null) => void
  checkedTaskIds: string[]
  onCheckedTaskIdsChange: React.Dispatch<React.SetStateAction<string[]>>
  items: ScheduledSend[]
  total: number
  loading: boolean
  refreshing: boolean
  query: string
  onQueryChange: (value: string) => void
  statusFilter: ScheduledStatusFilter
  onStatusFilterChange: (value: ScheduledStatusFilter) => void
  onRefresh: () => void
  cancelingId: string
  onCancel: (item: ScheduledSend) => void
  onBatchCancel: (items: ScheduledSend[]) => void
  batchPending: boolean
  onOpenDraft?: (draftId: string) => void
  canMutate: boolean
  pageIndex: number
  pageSize: MailPageSize
  onPageIndexChange: (index: number) => void
  onPageSizeChange: (size: MailPageSize) => void
}) {
  useUiLanguage()

  const statusOptions: { value: ScheduledStatusFilter; label: string }[] = [
    { value: "all", label: "全部状态" },
    { value: "pending", label: "等待发送" },
    { value: "sending", label: "发送中" },
    { value: "failed", label: "发送失败" },
    { value: "sent", label: "已发送" },
  ]

  const rows: TaskMailRow[] = React.useMemo(
    () =>
      props.items.map((item) => {
        const labelName =
          item.status === "pending"
            ? uiText("等待发送")
            : item.status === "sending"
              ? uiText("发送中")
              : item.status === "failed"
                ? uiText("发送失败")
                : item.status === "sent"
                  ? uiText("已发送")
                  : uiText("已取消")
        const labelColor =
          item.status === "failed"
            ? "hsl(var(--destructive))"
            : item.status === "sent"
              ? "hsl(var(--success))"
              : item.status === "sending"
                ? "hsl(var(--warning))"
                : "hsl(var(--muted-foreground))"
        const failure =
          item.status === "failed" && item.error ? deliveryErrorMessage(item.error) : ""
        const recipients = item.to?.length ? item.to.join(", ") : "未填写收件人"
        const msg: MailMessage = {
          id: item.id,
          folderId: "",
          folder: "Scheduled",
          messageUid: item.id,
          imapUid: 0,
          imapModseq: 0,
          messageId: item.id,
          subject: item.subject || uiText("(无主题)"),
          from: item.to?.[0] || "",
          fromName: recipients,
          to: item.to || [],
          cc: [],
          sentAt: item.sendAt,
          receivedAt: item.sendAt || item.updatedAt,
          snippet: failure || item.snippet || `计划发送：${formatDateTime(item.sendAt)}`,
          isRead: item.status !== "failed",
          isStarred: false,
          hasAttachments: false,
          sizeBytes: 0,
          labels: [{ id: `sched-${item.status}`, name: labelName, color: labelColor }],
        }
        return { id: item.id, message: msg, raw: item }
      }),
    [props.items]
  )

  const renderDetail = (id: string, onClose: () => void) => {
    const item = props.items.find((entry) => entry.id === id)
    if (!item) return null
    const canCancelItem = item.status === "pending" || item.status === "failed"
    return (
      <div className="flex h-full min-h-0 flex-col bg-background">
        <div className="border-b border-border/70 p-5 sm:p-6">
          <div className="mb-4 flex flex-wrap items-start justify-between gap-3">
            <div className="flex min-w-0 basis-full items-center gap-2 sm:basis-auto">
              {props.part === "both" && (
                <Button
                  variant="ghost"
                  size="icon"
                  className="size-8 shrink-0"
                  onClick={onClose}
                  aria-label={uiText("返回列表")}
                >
                  <ChevronLeft className="h-4 w-4" />
                </Button>
              )}
              <h2 className="min-w-0 break-words text-xl font-semibold tracking-tight">
                {item.subject || uiText("(无主题)")}
              </h2>
            </div>
            <div className="ml-auto flex max-w-full shrink-0 flex-wrap justify-end gap-2">
              <Button variant="outline" size="sm" onClick={onClose}>
                {uiText("关闭")}
              </Button>
              {props.canMutate && canCancelItem && (
                <Button
                  variant="outline"
                  size="sm"
                  className="border-destructive/30 text-destructive hover:border-destructive/50 hover:bg-destructive/10 hover:text-destructive"
                  disabled={props.cancelingId === item.id}
                  onClick={() => props.onCancel(item)}
                >
                  <Trash2 className="h-4 w-4" />
                  {props.cancelingId === item.id
                    ? uiText("处理中...")
                    : item.status === "failed"
                      ? uiText("移除记录")
                      : uiText("取消发送")}
                </Button>
              )}
            </div>
          </div>
          <div className="space-y-1 text-sm text-muted-foreground">
            <div>
              {uiText("收件人：")}
              <span className="break-all text-foreground">{item.to?.join(", ") || "—"}</span>
            </div>
            <div>
              {uiText("计划发送时间：")}
              <span className="tabular-nums text-foreground">{formatDateTime(item.sendAt)}</span>
            </div>
          </div>
        </div>
        <ScrollArea className="min-h-0 flex-1">
          <div className="space-y-5 p-5 sm:p-8">
            <div className="flex items-center gap-2">
              <ScheduledStatusBadge status={item.status} />
              <span className="text-xs text-muted-foreground">
                {uiText("创建于 {0}", [formatDateTime(item.createdAt)])}
              </span>
            </div>
            {item.snippet && (
              <div className="rounded-xl border border-border/70 bg-muted/20 p-4 text-sm leading-relaxed">
                {item.snippet}
              </div>
            )}
            {item.sentAt && (
              <p className="text-sm text-muted-foreground">
                {uiText("实际发送时间：")} {formatDateTime(item.sentAt)}
              </p>
            )}
            {item.status === "failed" && item.error && (
              <div className="rounded-xl border border-destructive/25 bg-destructive/5 p-4 text-xs text-destructive">
                <div className="mb-1.5 font-medium">{uiText("失败原因")}</div>
                <div className="whitespace-pre-wrap break-words leading-relaxed">
                  {uiText(deliveryErrorMessage(item.error))}
                </div>
              </div>
            )}
          </div>
        </ScrollArea>
      </div>
    )
  }

  return (
    <MailboxStyleListView
      part={props.part}
      selectedTaskId={props.selectedTaskId}
      onSelectedTaskChange={props.onSelectedTaskChange}
      checkedTaskIds={props.checkedTaskIds}
      onCheckedTaskIdsChange={props.onCheckedTaskIdsChange}
      title={uiText("定时发送")}
      rows={rows}
      total={props.total}
      loading={props.loading}
      refreshing={props.refreshing}
      query={props.query}
      onQueryChange={props.onQueryChange}
      filterActive={props.statusFilter !== "all"}
      filterLabel={statusOptions.find((o) => o.value === props.statusFilter)?.label || "筛选"}
      filterOptions={statusOptions.map((o) => ({ value: o.value, label: o.label }))}
      onFilterSelect={(v) => props.onStatusFilterChange(v as ScheduledStatusFilter)}
      onRefresh={props.onRefresh}
      onBatchCancel={
        props.canMutate
          ? (items) => props.onBatchCancel(items.map((it) => it.raw as ScheduledSend))
          : undefined
      }
      emptyText={
        props.query.trim() || props.statusFilter !== "all"
          ? uiText("当前筛选没有匹配的定时邮件")
          : uiText("没有待发送邮件")
      }
      pageIndex={props.pageIndex}
      pageSize={props.pageSize}
      onPageSizeChange={(size) => {
        props.onPageSizeChange(size)
      }}
      hasNextPage={props.pageIndex + 1 < Math.max(1, Math.ceil(props.total / props.pageSize))}
      onNextPage={() =>
        props.onPageIndexChange(
          Math.min(Math.max(0, Math.ceil(props.total / props.pageSize) - 1), props.pageIndex + 1)
        )
      }
      onPreviousPage={() => props.onPageIndexChange(Math.max(0, props.pageIndex - 1))}
      renderDetail={renderDetail}
    />
  )
}

function ScheduledStatusBadge({ status }: { status: ScheduledSend["status"] }) {
  useUiLanguage()

  const labels: Record<ScheduledSend["status"], string> = {
    pending: "等待发送",
    sending: "发送中",
    failed: "发送失败",
    sent: "已发送",
    canceled: "已取消",
    cancelled: "已取消",
  }
  const styles: Record<ScheduledSend["status"], string> = {
    pending: "border-border bg-muted/60 text-muted-foreground",
    sending: "border-warning-border bg-warning-soft text-warning-strong dark:text-warning",
    failed: "border-destructive/30 bg-destructive/10 text-destructive",
    sent: "border-success-border bg-success-soft text-success-strong dark:text-success",
    canceled: "border-border bg-muted text-muted-foreground/80",
    cancelled: "border-border bg-muted text-muted-foreground/80",
  }
  return (
    <Badge
      variant="outline"
      className={cn(
        "h-5 shrink-0 gap-1 rounded-md px-1.5 text-[11px] font-medium",
        styles[status] || styles.pending
      )}
    >
      <span className="h-1.5 w-1.5 rounded-full bg-current" />
      {uiText(labels[status] || status)}
    </Badge>
  )
}

const sendQueueStatusOptions: { value: SendQueueStatus | "all"; label: string }[] = [
  { value: "all", label: "全部状态" },
  { value: "queued", label: "排队中" },
  { value: "sending", label: "发送中" },
  { value: "failed", label: "发送失败" },
  { value: "delivered", label: "已投递" },
  { value: "canceled", label: "已取消" },
]

function SendQueueView({
  part,
  selectedTaskId,
  onSelectedTaskChange,
  checkedTaskIds,
  onCheckedTaskIdsChange,
  items,
  total,
  nextCursor,
  onAdvancePage,
  loading,
  refreshing,
  onRefresh,
  status,
  messageId,
  recipient,
  from,
  to,
  pendingId,
  onStatusChange,
  onMessageIdChange,
  onRecipientChange,
  onFromChange,
  onToChange,
  onClearFilters,
  onRetry,
  onCancel,
  onBatchCancel,
  onBatchRetry,
  onAudit,
  onClearQueue,
  clearing,
  activeCount,
  canMutate,
  searchQuery,
  onSearchQueryChange,
  pageIndex,
  pageSize,
  onPreviousPage,
  onPageSizeChange,
}: {
  part?: "left" | "right" | "both"
  selectedTaskId: string | null
  onSelectedTaskChange: (id: string | null) => void
  checkedTaskIds: string[]
  onCheckedTaskIdsChange: React.Dispatch<React.SetStateAction<string[]>>
  items: SendQueueItem[]
  total: number
  nextCursor: string
  onAdvancePage: (cursor: string) => void
  loading: boolean
  refreshing: boolean
  onRefresh: () => void
  status: SendQueueStatus | "all"
  messageId: string
  recipient: string
  from: string
  to: string
  pendingId: string
  onStatusChange: (status: SendQueueStatus | "all") => void
  onMessageIdChange: (value: string) => void
  onRecipientChange: (value: string) => void
  onFromChange: (value: string) => void
  onToChange: (value: string) => void
  onClearFilters: () => void
  onRetry: (item: SendQueueItem) => void
  onCancel: (item: SendQueueItem) => void
  onBatchCancel: (items: SendQueueItem[]) => void
  batchPending: boolean
  onBatchRetry?: (items: SendQueueItem[]) => void
  onAudit: (item: SendQueueItem) => void
  onClearQueue: () => void
  clearing: boolean
  activeCount: number
  canMutate: boolean
  searchQuery: string
  onSearchQueryChange: (value: string) => void
  pageIndex: number
  pageSize: MailPageSize
  onPreviousPage: () => void
  onPageSizeChange: (size: MailPageSize) => void
}) {
  useUiLanguage()

  const rows: TaskMailRow[] = React.useMemo(
    () =>
      items.map((item) => {
        const retrying = item.retryState === "scheduled"
        const labelMap: Record<string, { text: string; color: string }> = {
          queued: { text: uiText("排队中"), color: "hsl(var(--muted-foreground))" },
          sending: { text: uiText("发送中"), color: "hsl(var(--warning))" },
          delivered: { text: uiText("已投递"), color: "hsl(var(--success))" },
          failed: {
            text: retrying ? uiText("等待重试") : uiText("发送失败"),
            color: retrying ? "hsl(var(--warning))" : "hsl(var(--destructive))",
          },
          canceled: { text: uiText("已取消"), color: "hsl(var(--muted-foreground))" },
        }
        const info = labelMap[item.status] || labelMap.queued
        const failure = item.lastError || item.error || item.failureReason || ""
        const rejected = item.rejectedRecipients?.length || 0
        const snippet = failure
          ? deliveryErrorMessage(failure)
          : rejected > 0
            ? `${uiText("{0} 个收件人被拒收", [rejected])} · ${item.recipients?.join(", ") || ""}`
            : `${uiText("发给 {0}", [item.recipients?.join(", ") || "未记录收件人"])} · ${uiText(sendQueueSourceLabel(item.source))}`
        const msg: MailMessage = {
          id: item.id,
          folderId: "",
          folder: "SendQueue",
          messageUid: item.id,
          imapUid: 0,
          imapModseq: 0,
          messageId: item.messageId || item.id,
          subject: item.subject || uiText("(无主题)"),
          from: item.headerFrom || item.mailFrom || "",
          fromName: item.recipients?.join(", ") || uiText("未记录收件人"),
          to: item.recipients || [],
          cc: [],
          sentAt: item.createdAt,
          receivedAt: item.updatedAt || item.createdAt,
          snippet,
          isRead: item.status !== "failed",
          isStarred: false,
          hasAttachments: false,
          sizeBytes: 0,
          labels: [{ id: `sq-${item.status}-${retrying}`, name: info.text, color: info.color }],
        }
        return { id: item.id, message: msg, raw: item }
      }),
    [items]
  )

  const [filterDialogOpen, setFilterDialogOpen] = React.useState(false)

  const renderDetail = (id: string, onClose: () => void) => {
    const item = items.find((entry) => entry.id === id)
    if (!item) return null
    const canRetry = item.status === "failed" && item.retryable !== false
    const retryScheduled = item.status === "failed" && item.retryState === "scheduled"
    const canCancel = item.status === "queued" || item.status === "failed"
    const failure = item.lastError || item.error || item.failureReason || ""

    return (
      <div className="flex h-full min-h-0 flex-col bg-background">
        <div className="border-b border-border/70 p-5 sm:p-6">
          <div className="mb-4 flex flex-wrap items-start justify-between gap-3">
            <div className="flex min-w-0 basis-full items-center gap-2 sm:basis-auto">
              {part === "both" && (
                <Button
                  variant="ghost"
                  size="icon"
                  className="size-8 shrink-0"
                  onClick={onClose}
                  aria-label={uiText("返回列表")}
                >
                  <ChevronLeft className="h-4 w-4" />
                </Button>
              )}
              <h2 className="min-w-0 break-words text-xl font-semibold tracking-tight">
                {item.subject || uiText("(无主题)")}
              </h2>
            </div>
            <div className="ml-auto flex max-w-full shrink-0 flex-wrap justify-end gap-2">
              <Button variant="outline" size="sm" onClick={() => onAudit(item)}>
                <History className="h-4 w-4" />
                {uiText("时间线")}
              </Button>
              {canMutate && canRetry && (
                <Button
                  variant="outline"
                  size="sm"
                  disabled={pendingId === item.id}
                  onClick={() => onRetry(item)}
                >
                  <RotateCcw className={cn("h-4 w-4", pendingId === item.id && "animate-spin")} />
                  {uiText("重试任务")}
                </Button>
              )}
              {canMutate && canCancel && (
                <Button
                  variant="outline"
                  size="sm"
                  className="border-destructive/30 text-destructive hover:border-destructive/50 hover:bg-destructive/10 hover:text-destructive"
                  disabled={pendingId === item.id}
                  onClick={() => onCancel(item)}
                >
                  <X className="h-4 w-4" />
                  {uiText("取消任务")}
                </Button>
              )}
            </div>
          </div>
          <div className="space-y-1 text-sm text-muted-foreground">
            <div className="break-all">
              {uiText("发件人：")}
              <span className="text-foreground">{item.headerFrom || item.mailFrom || "—"}</span>
            </div>
            <div className="break-all">
              {uiText("收件人：")}
              <span className="text-foreground">{item.recipients?.join(", ") || "—"}</span>
            </div>
          </div>
        </div>
        <ScrollArea className="min-h-0 flex-1">
          <div className="space-y-5 p-5 sm:p-8">
            <div className="flex flex-wrap items-center gap-2">
              <SendQueueStatusBadge status={item.status} retrying={retryScheduled} />
              <span className="text-xs text-muted-foreground">
                {uiText(sendQueueSourceLabel(item.source))}
              </span>
            </div>
            <div className="rounded-xl border border-border/70 p-4 text-sm">
              <div className="space-y-3">
                <div className="flex justify-between gap-4">
                  <span className="text-muted-foreground">{uiText("投递次数")}</span>
                  <span className="tabular-nums">
                    {uiText("尝试 {0}/{1}", [item.attemptCount, item.maxAttempts])}
                  </span>
                </div>
                <div className="flex justify-between gap-4">
                  <span className="text-muted-foreground">{uiText("创建时间")}</span>
                  <span>{formatDateTime(item.createdAt)}</span>
                </div>
                <div className="flex justify-between gap-4">
                  <span className="text-muted-foreground">{uiText("更新时间")}</span>
                  <span>{formatDateTime(item.updatedAt || item.createdAt)}</span>
                </div>
                {item.nextAttemptAt && (
                  <div className="flex justify-between gap-4">
                    <span className="text-muted-foreground">{uiText("下次重试")}</span>
                    <span>{formatDateTime(item.nextAttemptAt)}</span>
                  </div>
                )}
                {item.deliveredAt && (
                  <div className="flex justify-between gap-4">
                    <span className="text-muted-foreground">{uiText("投递时间")}</span>
                    <span>{formatDateTime(item.deliveredAt)}</span>
                  </div>
                )}
                {item.messageId && (
                  <div className="flex flex-col gap-1 sm:flex-row sm:justify-between sm:gap-4">
                    <span className="shrink-0 text-muted-foreground">Message-ID</span>
                    <span className="min-w-0 break-all font-mono text-xs sm:text-right">
                      {item.messageId}
                    </span>
                  </div>
                )}
              </div>
            </div>
            {item.rejectedRecipients && item.rejectedRecipients.length > 0 && (
              <div className="rounded-xl border border-warning-border bg-warning-soft p-4 text-xs text-warning-strong dark:text-warning">
                <div className="mb-2 font-medium">
                  {uiText("{0} 个收件人被拒收", [item.rejectedRecipients.length])}
                </div>
                <div className="space-y-1">
                  {item.rejectedRecipients.map((r) => (
                    <div key={r.recipient} className="break-all">
                      {r.recipient}
                      {r.reason ? `：${r.reason}` : ""}
                    </div>
                  ))}
                </div>
              </div>
            )}
            {failure && (
              <div className="rounded-xl border border-destructive/25 bg-destructive/5 p-4 text-xs text-destructive">
                <div className="mb-1.5 font-medium">{uiText("失败原因")}</div>
                <div className="whitespace-pre-wrap break-words leading-relaxed">
                  {uiText(deliveryErrorMessage(failure))}
                </div>
                {item.status === "failed" && (
                  <div className="mt-2 text-muted-foreground">
                    {retryScheduled && item.nextAttemptAt
                      ? uiText("将于 {0} 自动重试", [formatDateTime(item.nextAttemptAt)])
                      : uiText("已停止自动重试")}
                  </div>
                )}
              </div>
            )}
          </div>
        </ScrollArea>
      </div>
    )
  }

  return (
    <>
      <MailboxStyleListView
        part={part}
        selectedTaskId={selectedTaskId}
        onSelectedTaskChange={onSelectedTaskChange}
        checkedTaskIds={checkedTaskIds}
        onCheckedTaskIdsChange={onCheckedTaskIdsChange}
        title={uiText("发送队列")}
        rows={rows}
        total={total}
        loading={loading}
        refreshing={refreshing}
        query={searchQuery}
        onQueryChange={onSearchQueryChange}
        filterActive={status !== "all" || !!messageId || !!recipient || !!from || !!to}
        filterLabel={
          status !== "all"
            ? sendQueueStatusOptions.find((o) => o.value === status)?.label || "筛选"
            : "筛选"
        }
        filterOptions={sendQueueStatusOptions.map((o) => ({ value: o.value, label: o.label }))}
        onFilterSelect={(v) => onStatusChange(v as SendQueueStatus | "all")}
        onExtraFilterClick={() => setFilterDialogOpen(true)}
        extraFilterLabel={uiText("高级筛选")}
        onClearFilters={onClearFilters}
        onRefresh={onRefresh}
        onBatchCancel={
          canMutate ? (list) => onBatchCancel(list.map((r) => r.raw as SendQueueItem)) : undefined
        }
        onBatchRetry={
          canMutate && onBatchRetry
            ? (list) =>
                onBatchRetry(
                  list
                    .map((r) => r.raw as SendQueueItem)
                    .filter((i) => i.status === "failed" && i.retryable !== false)
                )
            : undefined
        }
        onClearAll={
          canMutate
            ? {
                onClear: onClearQueue,
                disabled: clearing || (activeCount === 0 && total === 0),
                label: uiText("清空发送队列"),
              }
            : undefined
        }
        emptyText={
          searchQuery.trim() || status !== "all" || messageId || recipient || from || to
            ? uiText("当前筛选没有匹配的发送任务")
            : uiText("发送队列为空")
        }
        pageIndex={pageIndex}
        pageSize={pageSize}
        onPageSizeChange={onPageSizeChange}
        hasNextPage={pageIndex + 1 < Math.max(1, Math.ceil(total / pageSize)) && !!nextCursor}
        onNextPage={() => {
          if (nextCursor) onAdvancePage(nextCursor)
        }}
        onPreviousPage={onPreviousPage}
        renderDetail={renderDetail}
      />
      <Dialog open={filterDialogOpen} onOpenChange={setFilterDialogOpen}>
        <DialogContent aria-describedby={undefined} className="sm:max-w-md">
          <DialogHeader>
            <DialogTitle>{uiText("高级筛选")}</DialogTitle>
          </DialogHeader>
          <div className="space-y-3">
            <div className="space-y-1.5">
              <label className="text-xs font-medium text-muted-foreground">Message-ID</label>
              <Input
                value={messageId}
                onChange={(e) => onMessageIdChange(e.target.value)}
                placeholder={uiText("精确匹配 Message-ID")}
              />
            </div>
            <div className="space-y-1.5">
              <label className="text-xs font-medium text-muted-foreground">
                {uiText("收件人")}
              </label>
              <Input
                value={recipient}
                onChange={(e) => onRecipientChange(e.target.value)}
                placeholder={uiText("按收件人地址筛选")}
              />
            </div>
            <div className="grid grid-cols-2 gap-2">
              <div className="space-y-1.5">
                <label className="text-xs font-medium text-muted-foreground">
                  {uiText("开始时间")}
                </label>
                <Input
                  type="datetime-local"
                  value={from}
                  onChange={(e) => onFromChange(e.target.value)}
                />
              </div>
              <div className="space-y-1.5">
                <label className="text-xs font-medium text-muted-foreground">
                  {uiText("结束时间")}
                </label>
                <Input
                  type="datetime-local"
                  value={to}
                  onChange={(e) => onToChange(e.target.value)}
                />
              </div>
            </div>
          </div>
          <DialogFooter>
            <Button
              type="button"
              variant="outline"
              onClick={() => {
                onClearFilters()
                setFilterDialogOpen(false)
              }}
            >
              {uiText("重置筛选")}
            </Button>
            <Button type="button" onClick={() => setFilterDialogOpen(false)}>
              {uiText("完成")}
            </Button>
          </DialogFooter>
        </DialogContent>
      </Dialog>
    </>
  )
}

// MailboxStyleListView 与收件箱共用同一套页面骨架：顶部搜索+筛选、标题行+工具按钮、
// ResizablePanel 双栏、MessageRow / CompactMessageRow 列表行、MailPagination 分页。
type TaskMailRow = { id: string; message: MailMessage; raw: unknown }

function MailboxStyleListView({
  part = "both",
  selectedTaskId,
  onSelectedTaskChange,
  checkedTaskIds,
  onCheckedTaskIdsChange,
  title,
  rows,
  total,
  loading,
  refreshing,
  query,
  onQueryChange,
  filterActive,
  filterLabel,
  filterOptions,
  onFilterSelect,
  onExtraFilterClick,
  extraFilterLabel,
  onClearFilters,
  onRefresh,
  onBatchCancel,
  onBatchRetry,
  onClearAll,
  emptyText,
  pageIndex,
  pageSize,
  onPageSizeChange,
  hasNextPage,
  onNextPage,
  onPreviousPage,
  renderDetail,
}: {
  part?: "left" | "right" | "both"
  selectedTaskId: string | null
  onSelectedTaskChange: (id: string | null) => void
  checkedTaskIds: string[]
  onCheckedTaskIdsChange: React.Dispatch<React.SetStateAction<string[]>>
  title: string
  rows: TaskMailRow[]
  total: number
  loading: boolean
  refreshing: boolean
  query: string
  onQueryChange: (value: string) => void
  filterActive: boolean
  filterLabel: string
  filterOptions: { value: string; label: string }[]
  onFilterSelect: (value: string) => void
  onExtraFilterClick?: () => void
  extraFilterLabel?: string
  onClearFilters?: () => void
  onRefresh: () => void
  onBatchCancel?: (items: TaskMailRow[]) => void
  onBatchRetry?: (items: TaskMailRow[]) => void
  onClearAll?: { onClear: () => void; disabled: boolean; label: string }
  emptyText: string
  pageIndex: number
  pageSize: MailPageSize
  onPageSizeChange: (size: MailPageSize) => void
  hasNextPage: boolean
  onNextPage: () => void
  onPreviousPage: () => void
  renderDetail: (id: string, onClose: () => void) => React.ReactNode
}) {
  useUiLanguage()

  const selectedId = selectedTaskId
  const setSelectedId = onSelectedTaskChange
  const checkedIds = checkedTaskIds
  const setCheckedIds = onCheckedTaskIdsChange
  const compactMode = useIsMobile() || part === "both"

  React.useEffect(() => {
    if (part === "left") {
      setCheckedIds((prev) => prev.filter((id) => rows.some((row) => row.id === id)))
    }
  }, [rows, part, setCheckedIds])

  const canOrganize = !!onBatchCancel
  const checkedRows = rows.filter((row) => checkedIds.includes(row.id))
  const checkedCount = checkedRows.length
  const allChecked = rows.length > 0 && checkedCount === rows.length
  const someChecked = checkedCount > 0 && !allChecked
  const toggleRowChecked = (id: string, checked: boolean) => {
    setCheckedIds((prev) => (checked ? [...new Set([...prev, id])] : prev.filter((x) => x !== id)))
  }
  const toggleSelectAll = (checked: boolean) => {
    setCheckedIds(checked ? rows.map((row) => row.id) : [])
  }

  const batchActionMenu =
    checkedCount > 0 ? (
      <DropdownMenu>
        <DropdownMenuTrigger asChild>
          <Button type="button" variant="ghost" size="sm" className="h-8 gap-1 px-2 text-xs">
            {uiText("批量操作")}
            <ChevronDown className="h-3.5 w-3.5" />
          </Button>
        </DropdownMenuTrigger>
        <DropdownMenuContent align="end">
          {onBatchRetry && (
            <DropdownMenuItem
              onSelect={() => {
                onBatchRetry(checkedRows)
                setCheckedIds([])
              }}
            >
              <RotateCcw className="h-4 w-4" />
              {uiText("重试选中任务")}
            </DropdownMenuItem>
          )}
          {onBatchCancel && (
            <DropdownMenuItem
              className="text-destructive"
              onSelect={() => {
                onBatchCancel(checkedRows)
                setCheckedIds([])
              }}
            >
              <X className="h-4 w-4" />
              {uiText("取消选中任务")}
            </DropdownMenuItem>
          )}
        </DropdownMenuContent>
      </DropdownMenu>
    ) : null

  const filterMenu = (
    <DropdownMenu>
      <DropdownMenuTrigger asChild>
        <Button
          type="button"
          variant="ghost"
          className={cn(
            "relative inline-flex h-9 flex-none items-center gap-1.5 rounded-lg border px-2.5 text-xs font-normal transition-[border-color,background-color,color,box-shadow] duration-200 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-brand/20",
            filterActive
              ? "border-brand/30 bg-brand-soft text-brand"
              : "border-input bg-background/80 text-muted-foreground shadow-[var(--control-shadow)] hover:border-brand/30 hover:bg-accent/70 hover:text-foreground"
          )}
        >
          <SlidersHorizontal className="h-4 w-4" />
          <span className="hidden sm:inline">{uiText(filterLabel)}</span>
        </Button>
      </DropdownMenuTrigger>
      <DropdownMenuContent align="end">
        {filterOptions.map((option) => (
          <DropdownMenuItem key={option.value} onSelect={() => onFilterSelect(option.value)}>
            {uiText(option.label)}
          </DropdownMenuItem>
        ))}
        {onExtraFilterClick && (
          <>
            <DropdownMenuSeparator />
            <DropdownMenuItem onSelect={onExtraFilterClick}>
              <Clock3 className="h-4 w-4" />
              <span>{extraFilterLabel || uiText("高级筛选")}</span>
            </DropdownMenuItem>
          </>
        )}
      </DropdownMenuContent>
    </DropdownMenu>
  )

  const searchInput = (placeholder: string, heightClass: string) => (
    <div className="group relative min-w-0 flex-1">
      <Search className="pointer-events-none absolute left-3 top-1/2 h-4 w-4 -translate-y-1/2 text-muted-foreground transition-colors duration-200 group-focus-within:text-brand/80" />
      <Input
        value={query}
        onChange={(event) => onQueryChange(event.target.value)}
        placeholder={uiText(placeholder)}
        aria-label={uiText(placeholder)}
        maxLength={MAX_SEARCH_QUERY_LENGTH}
        className={cn(heightClass, "py-2 pl-9 pr-8 text-sm")}
      />
    </div>
  )

  const toolbarActions = (
    <>
      <Button
        variant="ghost"
        size="icon"
        className="size-8 flex-none text-muted-foreground"
        onClick={onRefresh}
        disabled={refreshing}
        title={uiText("刷新")}
        aria-label={uiText("刷新")}
      >
        <RefreshCcw className={cn("h-4 w-4", refreshing && "animate-spin")} />
      </Button>
      {onClearFilters && filterActive && (
        <Button
          variant="ghost"
          size="icon"
          className="size-8 flex-none text-muted-foreground"
          onClick={onClearFilters}
          title={uiText("重置筛选")}
          aria-label={uiText("重置筛选")}
        >
          <X className="h-4 w-4" />
        </Button>
      )}
      {onClearAll && (
        <Button
          type="button"
          variant="ghost"
          size="icon"
          className="size-8 flex-none text-destructive hover:text-destructive"
          onClick={onClearAll.onClear}
          disabled={onClearAll.disabled}
          title={onClearAll.label}
          aria-label={onClearAll.label}
        >
          <Trash2 className="h-4 w-4" />
        </Button>
      )}
    </>
  )

  const listContent = (
    <ScrollArea
      key={`task-mail-list-${pageIndex}-${pageSize}-${filterLabel}`}
      className="min-h-0 flex-1"
    >
      {loading && <MessageSkeleton compact={compactMode} />}
      {!loading &&
        rows.map((row) =>
          compactMode ? (
            <CompactMessageRow
              key={row.id}
              message={row.message}
              active={selectedId === row.id}
              checked={checkedIds.includes(row.id)}
              onCheckedChange={(checked) => toggleRowChecked(row.id, checked)}
              onClick={() => setSelectedId(row.id)}
              onContextMenu={(event) => event.preventDefault()}
              onStar={() => undefined}
              canOrganize={canOrganize}
            />
          ) : (
            <MessageRow
              key={row.id}
              message={row.message}
              active={selectedId === row.id}
              checked={checkedIds.includes(row.id)}
              onCheckedChange={(checked) => toggleRowChecked(row.id, checked)}
              onClick={() => setSelectedId(row.id)}
              onContextMenu={(event) => event.preventDefault()}
              onStar={() => undefined}
              canOrganize={canOrganize}
            />
          )
        )}
      {!loading && rows.length === 0 && (
        <MailEmptyState
          text={emptyText}
          icon={<MailOpen className="h-6 w-6" />}
          action={
            onClearFilters && filterActive ? (
              <Button
                type="button"
                variant="link"
                size="sm"
                className="text-muted-foreground"
                onClick={onClearFilters}
              >
                {uiText("重置筛选")}
              </Button>
            ) : undefined
          }
        />
      )}
    </ScrollArea>
  )

  const pagination = (
    <MailPagination
      pageIndex={pageIndex}
      pageSize={pageSize}
      itemCount={rows.length}
      totalCount={total}
      hasPreviousPage={pageIndex > 0}
      hasNextPage={hasNextPage}
      loading={loading || refreshing}
      onPageSizeChange={onPageSizeChange}
      onPreviousPage={onPreviousPage}
      onNextPage={onNextPage}
    />
  )

  if (compactMode) {
    if (selectedId && rows.some((row) => row.id === selectedId)) {
      return (
        <div className="flex min-h-0 flex-1 flex-col">
          {renderDetail(selectedId, () => setSelectedId(null))}
        </div>
      )
    }
    return (
      <div className="flex min-h-0 flex-1 flex-col bg-background">
        <div className="flex min-h-12 shrink-0 items-center justify-between gap-2 border-b border-border/70 px-2 sm:px-4">
          <div className="flex min-w-0 flex-1 items-center gap-2">
            {canOrganize && (
              <Checkbox
                aria-label={uiText("选择当前页任务")}
                checked={allChecked ? true : someChecked ? "indeterminate" : false}
                onCheckedChange={(value) => toggleSelectAll(value === true)}
                className="flex-none"
              />
            )}
            {searchInput("搜索主题、收件人...", "h-8 text-xs")}
          </div>
          <div className="flex shrink-0 items-center gap-1">
            {checkedCount > 0 ? (
              batchActionMenu
            ) : (
              <>
                {filterMenu}
                {toolbarActions}
              </>
            )}
          </div>
        </div>
        {listContent}
        {pagination}
      </div>
    )
  }

  const leftPane = (
    <div className="flex h-full min-h-0 flex-col">
      <div className="relative z-20 shrink-0 px-4 pb-3 pt-3">
        <div className="flex items-center gap-2">
          {searchInput("搜索主题、收件人...", "h-9 text-sm")}
          {filterMenu}
        </div>
      </div>
      <div className="shrink-0 border-b border-border/70 p-3 md:p-4">
        <div className="flex items-center justify-between gap-2">
          <div className="flex min-w-0 flex-1 items-center gap-2">
            {canOrganize && (
              <Checkbox
                aria-label={uiText("选择当前页任务")}
                checked={allChecked ? true : someChecked ? "indeterminate" : false}
                onCheckedChange={(value) => toggleSelectAll(value === true)}
                className="h-4 w-4 flex-none"
              />
            )}
            <h1 className="min-w-0 flex-1 truncate whitespace-nowrap text-lg font-semibold md:text-xl">
              {title}
            </h1>
            {checkedCount > 0 ? (
              <>
                <span className="text-xs tabular-nums text-muted-foreground">
                  {uiText("已选 {0}", [checkedCount])}
                </span>
                {batchActionMenu}
              </>
            ) : (
              toolbarActions
            )}
          </div>
        </div>
      </div>
      {listContent}
      {pagination}
    </div>
  )
  const rightPane = (
    <section className="h-full min-h-0">
      {selectedId ? (
        renderDetail(selectedId, () => setSelectedId(null))
      ) : (
        <div className="mail-detail-empty relative flex h-full items-center justify-center overflow-hidden p-6 text-muted-foreground">
          <div className="mail-detail-empty-inner relative text-center">
            <div className="mail-detail-empty-icon mx-auto mb-4 flex size-16 items-center justify-center rounded-xl border border-border/70 bg-muted/80">
              <Mail className="h-7 w-7 text-brand/70" />
            </div>
            <p className="text-sm">{uiText("点击一封任务以查看详情")}</p>
          </div>
        </div>
      )}
    </section>
  )
  if (part === "left") return leftPane
  if (part === "right") return rightPane
  return (
    <div className="flex min-h-0 flex-1 flex-col bg-background">
      <div className="flex min-h-12 shrink-0 items-center justify-between gap-2 border-b border-border/70 px-2 sm:px-4">
        <div className="flex min-w-0 flex-1 items-center gap-2">
          {canOrganize && (
            <Checkbox
              aria-label={uiText("选择当前页任务")}
              checked={allChecked ? true : someChecked ? "indeterminate" : false}
              onCheckedChange={(value) => toggleSelectAll(value === true)}
              className="flex-none"
            />
          )}
          {searchInput("搜索主题、收件人...", "h-8 text-xs")}
        </div>
        <div className="flex shrink-0 items-center gap-1">
          {checkedCount > 0 ? (
            batchActionMenu
          ) : (
            <>
              {filterMenu}
              {toolbarActions}
            </>
          )}
        </div>
      </div>
      {listContent}
      {pagination}
    </div>
  )
}

function SendQueueStatusBadge({
  status,
  retrying,
}: {
  status: SendQueueStatus
  /** failed 但退避重试已排期：文案要与「已停止自动重试」区分开。 */
  retrying?: boolean
}) {
  useUiLanguage()

  const tone = status === "failed" && retrying ? "warning" : status
  const labels: Record<SendQueueStatus | "warning", string> = {
    queued: "排队中",
    sending: "发送中",
    delivered: "已投递",
    failed: "发送失败",
    canceled: "已取消",
    warning: "等待重试",
  }
  const styles: Record<SendQueueStatus | "warning", string> = {
    queued: "border-border bg-muted/60 text-muted-foreground",
    sending: "border-warning-border bg-warning-soft text-warning-strong dark:text-warning",
    delivered: "border-success-border bg-success-soft text-success-strong dark:text-success",
    failed: "border-destructive/30 bg-destructive/10 text-destructive",
    canceled: "border-border bg-muted text-muted-foreground/80",
    warning: "border-warning-border bg-warning-soft text-warning-strong dark:text-warning",
  }
  const label = labels[tone]
  return (
    <Badge
      variant="outline"
      className={cn("h-5 shrink-0 gap-1 rounded-md px-1.5 text-[11px] font-medium", styles[tone])}
    >
      <span className="h-1.5 w-1.5 rounded-full bg-current" />
      {uiText(label)}
    </Badge>
  )
}

function SendQueueAuditDialog({
  open,
  loading,
  events,
  onOpenChange,
}: {
  open: boolean
  loading: boolean
  events: SendQueueAuditEvent[]
  onOpenChange: (open: boolean) => void
}) {
  useUiLanguage()

  return (
    <Dialog open={open} onOpenChange={onOpenChange}>
      <DialogContent className="w-[min(92vw,42rem)] max-w-none">
        <DialogHeader>
          <DialogTitle>{uiText("投递时间线")}</DialogTitle>
        </DialogHeader>
        <div className="max-h-[60vh] overflow-auto pr-1">
          {loading && (
            <div className="space-y-3">
              {Array.from({ length: 4 }).map((_, index) => (
                <Skeleton key={index} className="h-14 w-full" />
              ))}
            </div>
          )}
          {!loading && events.length === 0 && (
            <div className="rounded-lg border border-dashed border-border/80 bg-muted/20 p-6 text-center text-sm text-muted-foreground">
              {uiText("暂无投递事件")}
            </div>
          )}
          {!loading && events.length > 0 && (
            <div className="ml-2 border-l border-border/70">
              {events.map((event) => (
                <div key={event.id} className="relative pb-5 pl-5 last:pb-0">
                  <span className="absolute -left-[5px] top-1.5 h-2.5 w-2.5 rounded-full border-2 border-background bg-brand" />
                  <div className="flex flex-wrap items-center justify-between gap-2">
                    <div className="flex items-center gap-2 text-sm font-medium">
                      {event.status && <SendQueueStatusBadge status={event.status} />}
                      <span>
                        {event.message || event.event || event.eventType || uiText("队列事件")}
                      </span>
                    </div>
                    <span className="text-xs text-muted-foreground">
                      {formatDateTime(event.createdAt)}
                    </span>
                  </div>
                  <div className="mt-1.5 flex flex-wrap gap-x-3 gap-y-1 text-xs text-muted-foreground">
                    {typeof event.attemptCount === "number" && (
                      <span>{uiText("尝试次数：{0}", [event.attemptCount])}</span>
                    )}
                    {event.error && (
                      <span className="w-full rounded bg-destructive/[0.08] px-2 py-1.5 text-destructive">
                        {uiText(deliveryErrorMessage(event.error))}
                      </span>
                    )}
                  </div>
                </div>
              ))}
            </div>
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

function sendQueueSourceLabel(source: string) {
  const normalized = source.toLowerCase()
  if (normalized === "submission") return "SMTP Submission"
  if (normalized === "webmail") return "Webmail"
  if (normalized === "open_api") return "Open API"
  if (normalized === "scheduled") return "定时发送"
  if (normalized === "forward_verification") return "转发邮箱验证"
  if (normalized.startsWith("rule_forward:")) return "收件规则自动转发"
  return source || "未知"
}

function datetimeLocalToISO(value: string) {
  if (!value) return ""
  const date = new Date(value)
  return Number.isNaN(date.getTime()) ? "" : date.toISOString()
}

type BulkAction =
  | "read"
  | "unread"
  | "star"
  | "unstar"
  | "archive"
  | "unarchive"
  | "trash"
  | "spam"
  | "untrash"
  | "notspam"
  | "delete"

function BulkActionMenu({
  pending,
  onAction,
  currentFolder,
  archiveAvailable = true,
}: {
  pending: boolean
  onAction: (action: BulkAction) => void
  currentFolder: string
  archiveAvailable?: boolean
}) {
  useUiLanguage()
  const inTrash = isTrashFolder(currentFolder)
  const inSpam = isSpamFolder(currentFolder)
  const inArchive = isArchiveFolder(currentFolder)

  return (
    <DropdownMenu>
      <DropdownMenuTrigger asChild>
        <Button variant="outline" size="sm" disabled={pending}>
          {uiText("批量操作")}
        </Button>
      </DropdownMenuTrigger>
      <DropdownMenuContent align="end">
        <DropdownMenuItem onSelect={() => onAction("read")}>{uiText("标为已读")}</DropdownMenuItem>
        <DropdownMenuItem onSelect={() => onAction("unread")}>
          {uiText("标为未读")}
        </DropdownMenuItem>
        <DropdownMenuItem onSelect={() => onAction("star")}>{uiText("添加星标")}</DropdownMenuItem>
        <DropdownMenuItem onSelect={() => onAction("unstar")}>
          {uiText("取消星标")}
        </DropdownMenuItem>
        {inArchive ? (
          <DropdownMenuItem onSelect={() => onAction("unarchive")}>
            {uiText("取消归档")}
          </DropdownMenuItem>
        ) : (
          archiveAvailable && (
            <DropdownMenuItem onSelect={() => onAction("archive")}>
              {uiText("归档")}
            </DropdownMenuItem>
          )
        )}
        <DropdownMenuItem onSelect={() => onAction(inTrash ? "untrash" : "trash")}>
          {inTrash ? uiText("移出回收站") : uiText("移入回收站")}
        </DropdownMenuItem>
        <DropdownMenuItem onSelect={() => onAction(inSpam ? "notspam" : "spam")}>
          {inSpam ? uiText("移出垃圾邮件") : uiText("移入垃圾邮件")}
        </DropdownMenuItem>
        <DropdownMenuItem onSelect={() => onAction("delete")} className="text-destructive">
          {uiText("删除")}
        </DropdownMenuItem>
      </DropdownMenuContent>
    </DropdownMenu>
  )
}

function SidebarContextMenu({
  state,
  canOrganize,
  pending,
  onClose,
  onOpen,
  onRefresh,
  onRename,
  onCreateFolder,
  onDelete,
}: {
  state: SidebarContextMenuState | null
  canOrganize: boolean
  pending: boolean
  onClose: () => void
  onOpen: (item: MailMenuItem) => void
  onRefresh: () => void
  onRename: (item: MailMenuItem) => void
  onCreateFolder: () => void
  onDelete: (item: MailMenuItem) => void
}) {
  useUiLanguage()
  const menuRef = React.useRef<HTMLDivElement>(null)

  // 触发按钮可能刚被浏览器滚进可视区（focus/scrollIntoView），那个 scroll 事件
  // 会晚一帧才到，立刻关菜单会表现成「点了⋯什么都没发生」。滚动关闭延后 250ms
  // 生效，之后列表滚动仍会关掉菜单，避免菜单和锚点脱节。
  useDismissOnOutsideInteraction(Boolean(state), menuRef, onClose, { scrollArmDelayMs: 250 })
  useContextMenuA11y(Boolean(state), menuRef, onClose)
  const position = useContextMenuPosition(Boolean(state), state?.x ?? 0, state?.y ?? 0, menuRef)

  if (!state) return null
  const item = state.item
  const itemClass =
    "h-8 w-full justify-start rounded-md px-2 py-1.5 text-left text-sm font-normal focus-visible:ring-0"
  const entries = sidebarMenuEntries(item, {
    canOrganize,
    pending,
    onOpen: () => onOpen(item),
    onRefresh,
    onRename: () => onRename(item),
    onCreateFolder,
    onDelete: () => onDelete(item),
  })
  return (
    <div
      ref={menuRef}
      className="ui-popover-enter fixed z-[110] w-48 overflow-y-auto rounded-xl border border-border/70 bg-popover p-1 text-sm text-popover-foreground shadow-[var(--overlay-shadow)]"
      style={{ left: position.x, top: position.y, maxHeight: `calc(100vh - ${position.y + 8}px)` }}
      onPointerDown={(event) => event.stopPropagation()}
      onContextMenu={(event) => event.preventDefault()}
      onKeyDown={(event) => handleContextMenuKeyDown(event, onClose)}
      role="menu"
      aria-label={uiText("文件夹操作")}
    >
      {entries.map((entry) => (
        <React.Fragment key={entry.key}>
          {entry.separatorBefore && <div role="separator" className="my-1 h-px bg-border/60" />}
          <Button
            type="button"
            variant="ghost"
            role="menuitem"
            tabIndex={-1}
            disabled={entry.disabled}
            className={cn(
              itemClass,
              entry.destructive && "text-destructive hover:bg-destructive/10 hover:text-destructive"
            )}
            onClick={entry.onSelect}
          >
            {entry.icon}
            {uiText(entry.label)}
          </Button>
        </React.Fragment>
      ))}
    </div>
  )
}

// 文件夹菜单的一份定义，同时喂给桌面右键的 fixed 菜单和触屏的 DropdownMenu，
// 避免「右键有删除、⋯里没有」这类两套菜单走偏。
type SidebarMenuEntry = {
  key: string
  label: string
  icon: React.ReactNode
  onSelect: () => void
  destructive?: boolean
  disabled?: boolean
  separatorBefore?: boolean
}

function sidebarMenuEntries(
  item: MailMenuItem,
  actions: {
    canOrganize: boolean
    pending: boolean
    onOpen: () => void
    onRefresh: () => void
    onRename: () => void
    onCreateFolder: () => void
    onDelete: () => void
  }
): SidebarMenuEntry[] {
  const entries: SidebarMenuEntry[] = [
    { key: "open", label: "打开", icon: <Inbox className="h-4 w-4" />, onSelect: actions.onOpen },
    {
      key: "refresh",
      label: "刷新",
      icon: <RefreshCcw className="h-4 w-4" />,
      onSelect: actions.onRefresh,
    },
  ]
  if (actions.canOrganize && item.type === "folder" && item.custom) {
    entries.push({
      key: "rename",
      label: "重命名",
      icon: <PencilLine className="h-4 w-4" />,
      onSelect: actions.onRename,
      disabled: actions.pending,
    })
  }
  if (actions.canOrganize) {
    entries.push({
      key: "new-folder",
      label: "新建",
      icon: <Plus className="h-4 w-4" />,
      onSelect: actions.onCreateFolder,
    })
  }
  if (actions.canOrganize && item.type === "folder" && item.custom) {
    entries.push({
      key: "delete",
      label: "删除",
      icon: <Trash2 className="h-4 w-4" />,
      onSelect: actions.onDelete,
      destructive: true,
      separatorBefore: true,
    })
  }
  return entries
}

function LabelContextMenu({
  state,
  onClose,
  onCreate,
  onOpen,
  onRefresh,
  onRename,
  onDelete,
}: {
  state: { label: MailLabel | null; x: number; y: number } | null
  onClose: () => void
  onCreate: () => void
  onOpen: (label: MailLabel) => void
  onRefresh: () => void
  onRename: (label: MailLabel) => void
  onDelete: (label: MailLabel) => void
}) {
  useUiLanguage()
  const menuRef = React.useRef<HTMLDivElement>(null)

  useDismissOnOutsideInteraction(Boolean(state), menuRef, onClose)
  useContextMenuA11y(Boolean(state), menuRef, onClose)
  const position = useContextMenuPosition(Boolean(state), state?.x ?? 0, state?.y ?? 0, menuRef)

  if (!state) return null
  const itemClass =
    "h-8 w-full justify-start rounded-md px-2 py-1.5 text-left text-sm font-normal focus-visible:ring-0"
  return (
    <div
      ref={menuRef}
      className="ui-popover-enter fixed z-[110] w-44 overflow-y-auto rounded-xl border border-border/70 bg-popover p-1 text-sm text-popover-foreground shadow-[var(--overlay-shadow)]"
      style={{ left: position.x, top: position.y, maxHeight: `calc(100vh - ${position.y + 8}px)` }}
      onPointerDown={(event) => event.stopPropagation()}
      onContextMenu={(event) => event.preventDefault()}
      onKeyDown={(event) => handleContextMenuKeyDown(event, onClose)}
      role="menu"
      aria-label={uiText("标签操作")}
    >
      {state.label && (
        <Button
          type="button"
          variant="ghost"
          role="menuitem"
          tabIndex={-1}
          className={itemClass}
          onClick={() => state.label && onOpen(state.label)}
        >
          <Tag className="h-4 w-4" />
          <span>{uiText("打开")}</span>
        </Button>
      )}
      {state.label && (
        <Button
          type="button"
          variant="ghost"
          role="menuitem"
          tabIndex={-1}
          className={itemClass}
          onClick={onRefresh}
        >
          <RefreshCcw className="h-4 w-4" />
          <span>{uiText("刷新")}</span>
        </Button>
      )}
      {state.label && (
        <Button
          type="button"
          variant="ghost"
          role="menuitem"
          tabIndex={-1}
          className={itemClass}
          onClick={() => state.label && onRename(state.label)}
        >
          <PencilLine className="h-4 w-4" />
          <span>{uiText("重命名")}</span>
        </Button>
      )}
      <Button
        type="button"
        variant="ghost"
        role="menuitem"
        tabIndex={-1}
        className={itemClass}
        onClick={onCreate}
      >
        <Plus className="h-4 w-4" />
        <span>{uiText("新建")}</span>
      </Button>
      {state.label && (
        <>
          <div role="separator" className="my-1 h-px bg-border/60" />
          <Button
            type="button"
            variant="ghost"
            role="menuitem"
            tabIndex={-1}
            className={cn(
              itemClass,
              "text-destructive hover:bg-destructive/10 hover:text-destructive"
            )}
            onClick={() => state.label && onDelete(state.label)}
          >
            <Trash2 className="h-4 w-4" />
            <span>{uiText("删除")}</span>
          </Button>
        </>
      )}
    </div>
  )
}

function RenameLabelDialog({
  state,
  pending,
  onOpenChange,
  onNameChange,
  onSave,
}: {
  state: { label: MailLabel; name: string } | null
  pending: boolean
  onOpenChange: (open: boolean) => void
  onNameChange: (name: string) => void
  onSave: (name: string) => void
}) {
  useUiLanguage()
  return (
    <Dialog open={!!state} onOpenChange={onOpenChange}>
      <DialogContent className="sm:max-w-sm">
        <DialogHeader>
          <DialogTitle>{uiText("重命名标签")}</DialogTitle>
        </DialogHeader>
        <form
          onSubmit={(event) => {
            event.preventDefault()
            const name = state?.name.trim() || ""
            if (name) onSave(name)
          }}
        >
          <Input
            autoFocus
            value={state?.name || ""}
            onChange={(event) => onNameChange(event.target.value)}
            disabled={pending}
            placeholder={uiText("标签名称")}
          />
          <DialogFooter className="mt-4">
            <Button type="button" variant="outline" onClick={() => onOpenChange(false)}>
              {uiText("取消")}
            </Button>
            <Button type="submit" disabled={pending || !state?.name.trim()}>
              {uiText("保存")}
            </Button>
          </DialogFooter>
        </form>
      </DialogContent>
    </Dialog>
  )
}

function RenameFolderDialog({
  state,
  pending,
  onOpenChange,
  onNameChange,
  onSave,
}: {
  state: { name: string } | null
  pending: boolean
  onOpenChange: (open: boolean) => void
  onNameChange: (name: string) => void
  onSave: (name: string) => void
}) {
  useUiLanguage()
  return (
    <Dialog open={!!state} onOpenChange={onOpenChange}>
      <DialogContent className="sm:max-w-sm">
        <DialogHeader>
          <DialogTitle>{uiText("重命名文件夹")}</DialogTitle>
        </DialogHeader>
        <form
          onSubmit={(event) => {
            event.preventDefault()
            const name = state?.name.trim() || ""
            if (name) onSave(name)
          }}
        >
          <Input
            autoFocus
            value={state?.name || ""}
            onChange={(event) => onNameChange(event.target.value)}
            disabled={pending}
            placeholder={uiText("文件夹名称")}
          />
          <DialogFooter className="mt-4">
            <Button type="button" variant="outline" onClick={() => onOpenChange(false)}>
              {uiText("取消")}
            </Button>
            <Button type="submit" disabled={pending || !state?.name.trim()}>
              {uiText("保存")}
            </Button>
          </DialogFooter>
        </form>
      </DialogContent>
    </Dialog>
  )
}

function ExternalAccountContextMenu({
  state,
  onClose,
  onOpen,
  onRefresh,
  onSettings,
  onDelete,
}: {
  state: { account: ExternalImapAccount; x: number; y: number } | null
  onClose: () => void
  onOpen: () => void
  onRefresh: () => void
  onSettings: () => void
  onDelete: () => void
}) {
  useUiLanguage()
  const menuRef = React.useRef<HTMLDivElement>(null)

  useDismissOnOutsideInteraction(Boolean(state), menuRef, onClose)
  useContextMenuA11y(Boolean(state), menuRef, onClose)
  const position = useContextMenuPosition(Boolean(state), state?.x ?? 0, state?.y ?? 0, menuRef)

  if (!state) return null
  const itemClass =
    "h-8 w-full justify-start rounded-md px-2 py-1.5 text-left text-sm font-normal focus-visible:ring-0"
  return (
    <div
      ref={menuRef}
      className="ui-popover-enter fixed z-[110] w-48 overflow-y-auto rounded-xl border border-border/70 bg-popover p-1 text-sm text-popover-foreground shadow-[var(--overlay-shadow)]"
      style={{ left: position.x, top: position.y, maxHeight: `calc(100vh - ${position.y + 8}px)` }}
      onPointerDown={(event) => event.stopPropagation()}
      onContextMenu={(event) => event.preventDefault()}
      onKeyDown={(event) => handleContextMenuKeyDown(event, onClose)}
      role="menu"
      aria-label={uiText("外部邮箱操作")}
    >
      <Button
        type="button"
        variant="ghost"
        role="menuitem"
        tabIndex={-1}
        className={itemClass}
        onClick={onOpen}
      >
        <Mail className="h-4 w-4" />
        <span>{uiText("打开收件箱")}</span>
      </Button>
      <Button
        type="button"
        variant="ghost"
        role="menuitem"
        tabIndex={-1}
        className={itemClass}
        onClick={onRefresh}
      >
        <RefreshCcw className="h-4 w-4" />
        <span>{uiText("刷新文件夹")}</span>
      </Button>
      <Button
        type="button"
        variant="ghost"
        role="menuitem"
        tabIndex={-1}
        className={itemClass}
        onClick={onSettings}
      >
        <Settings className="h-4 w-4" />
        <span>{uiText("在设置中管理")}</span>
      </Button>
      <div role="separator" className="my-1 h-px bg-border/60" />
      <Button
        type="button"
        variant="ghost"
        role="menuitem"
        tabIndex={-1}
        className={cn(itemClass, "text-destructive hover:bg-destructive/10 hover:text-destructive")}
        onClick={onDelete}
      >
        <Trash2 className="h-4 w-4" />
        <span>{uiText("删除外部邮箱")}</span>
      </Button>
    </div>
  )
}

function MessageContextMenu({
  state,
  labels,
  folders,
  externalRoles,
  canSend,
  canOrganize,
  canManageBlocked,
  canManageLabels,
  labelPending,
  onClose,
  onAction,
  onMoveToFolder,
  onToggleLabel,
  onAllowSender,
}: {
  state: MessageContextMenuState | null
  labels: MailLabel[]
  folders: MailFolder[]
  externalRoles: ReadonlySet<string>
  canSend: boolean
  canOrganize: boolean
  canManageBlocked: boolean
  canManageLabels: boolean
  labelPending: boolean
  onClose: () => void
  onAction: (
    action:
      | "open"
      | "reply"
      | "replyAll"
      | "forward"
      | "read"
      | "star"
      | "archive"
      | "trash"
      | "spam"
      | "notspam"
      | "untrash"
      | "delete",
    message: MailMessage
  ) => void
  onMoveToFolder: (message: MailMessage, folderName: string) => void
  onToggleLabel: (message: MailMessage, label: MailLabel) => void
  onAllowSender: (message: MailMessage) => void
}) {
  useUiLanguage()
  const menuRef = React.useRef<HTMLDivElement>(null)

  useDismissOnOutsideInteraction(Boolean(state), menuRef, onClose)
  useContextMenuA11y(Boolean(state), menuRef, onClose)
  const position = useContextMenuPosition(Boolean(state), state?.x ?? 0, state?.y ?? 0, menuRef)

  if (!state) return null
  const { message } = state
  const draft = message.folder === "Drafts"
  const external = Boolean(message.externalAccountId)
  // 外部导入件的整理动作由后端按镜像角色解析；「移动到」会按实际角色过滤目标。
  const itemClass =
    "h-8 w-full justify-start rounded-md px-2 py-1.5 text-left text-sm font-normal focus-visible:ring-0"

  function item(
    label: string,
    icon: React.ReactNode,
    action: Parameters<typeof onAction>[0],
    destructive = false
  ) {
    return (
      <Button
        type="button"
        variant="ghost"
        role="menuitem"
        tabIndex={-1}
        className={cn(
          itemClass,
          destructive && "text-destructive hover:bg-destructive/10 hover:text-destructive"
        )}
        onClick={() => onAction(action, message)}
      >
        {icon}
        <span>{uiText(label)}</span>
      </Button>
    )
  }
  function toggleLabel(label: MailLabel) {
    onToggleLabel(message, label)
    onClose()
  }
  function moveToFolder(folderName: string) {
    onMoveToFolder(message, folderName)
    onClose()
  }
  const movableFolders = folders.filter((folder) => {
    if (folder.name === message.folder || folder.name === "Drafts") return false
    if (external)
      return externalMoveTargetAllowed(
        folder.role,
        externalRoles,
        externalMirrorRole(message.folder)
      )
    return true
  })

  return (
    <div
      ref={menuRef}
      className="ui-popover-enter fixed z-[110] w-52 overflow-y-auto rounded-xl border border-border/70 bg-popover p-1 text-popover-foreground shadow-[var(--overlay-shadow)]"
      style={{ left: position.x, top: position.y, maxHeight: `calc(100vh - ${position.y + 8}px)` }}
      onClick={(event) => event.stopPropagation()}
      onContextMenu={(event) => event.preventDefault()}
      onPointerDown={(event) => event.stopPropagation()}
      onKeyDown={(event) => handleContextMenuKeyDown(event, onClose)}
      role="menu"
      aria-label={uiText("邮件操作")}
    >
      {item(
        draft ? uiText("编辑草稿") : uiText("打开邮件"),
        draft ? <PencilLine className="h-4 w-4" /> : <Mail className="h-4 w-4" />,
        "open"
      )}
      {!draft && canSend && (
        <>
          {item(uiText("回复"), <Reply className="h-4 w-4" />, "reply")}
          {item(uiText("全部回复"), <ReplyAll className="h-4 w-4" />, "replyAll")}
          {item(uiText("转发"), <Forward className="h-4 w-4" />, "forward")}
        </>
      )}
      {!draft && canOrganize && (
        <>
          <div role="separator" className="my-1 h-px bg-border/60" />
          {item(
            message.isRead ? uiText("标为未读") : uiText("标为已读"),
            <MailCheck className="h-4 w-4" />,
            "read"
          )}
          {item(
            message.isStarred ? uiText("取消星标") : uiText("添加星标"),
            <Star className={cn("h-4 w-4", message.isStarred && "mail-star-active")} />,
            "star"
          )}
          {canManageBlocked && (
            <Button
              type="button"
              variant="ghost"
              role="menuitem"
              tabIndex={-1}
              className={itemClass}
              onClick={() => {
                onAllowSender(message)
                onClose()
              }}
            >
              <ShieldCheck className="h-4 w-4" />
              <span>{uiText("加入白名单")}</span>
            </Button>
          )}
        </>
      )}
      {!draft && canOrganize && movableFolders.length > 0 && (
        <>
          <div role="separator" className="my-1 h-px bg-border/60" />
          <div role="group" aria-label={uiText("移动到")}>
            <div
              aria-hidden="true"
              className="px-3 py-1.5 text-xs font-medium text-muted-foreground"
            >
              {uiText("移动到")}
            </div>
            <div className="max-h-44 overflow-y-auto">
              {movableFolders.map((folder) => (
                <Button
                  key={folder.id}
                  type="button"
                  variant="ghost"
                  role="menuitem"
                  tabIndex={-1}
                  className={itemClass}
                  onClick={() => moveToFolder(folder.name)}
                >
                  {folderIcons[(folder.role || "").toLowerCase()] || <Inbox className="h-4 w-4" />}
                  <span className="min-w-0 flex-1 truncate text-left">
                    {folderLabels[folder.name] ? uiText(folderLabels[folder.name]) : folder.name}
                  </span>
                  {folder.totalCount > 0 && (
                    <span className="text-xs text-muted-foreground">
                      {uiText("{0}", [folder.totalCount])}
                    </span>
                  )}
                </Button>
              ))}
            </div>
          </div>
        </>
      )}
      {canManageLabels && labels.length > 0 && (
        <>
          <div role="separator" className="my-1 h-px bg-border/60" />
          <div role="group" aria-label={uiText("标签")}>
            <div
              aria-hidden="true"
              className="px-3 py-1.5 text-xs font-medium text-muted-foreground"
            >
              {uiText("标签")}
            </div>
            <div className="max-h-44 overflow-y-auto">
              {labels.map((label) => {
                const active = (message.labels || []).some(
                  (item) =>
                    item.id === label.id ||
                    item.name.trim().toLowerCase() === label.name.trim().toLowerCase()
                )
                const colors = { backgroundColor: labelDotColor(label) }
                return (
                  <Button
                    key={label.id}
                    type="button"
                    variant="ghost"
                    role="menuitem"
                    tabIndex={-1}
                    className={itemClass}
                    disabled={labelPending}
                    onClick={() => toggleLabel(label)}
                  >
                    <span className="flex h-4 w-4 shrink-0 items-center justify-center">
                      <span
                        className="h-2.5 w-2.5 rounded-[2px]"
                        style={{ backgroundColor: colors.backgroundColor }}
                      />
                    </span>
                    <span className="min-w-0 flex-1 truncate text-left">
                      {active ? uiText("移除 {0}", [label.name]) : label.name}
                    </span>
                    {active ? <Check className="ml-auto h-4 w-4 shrink-0 text-brand" /> : null}
                  </Button>
                )
              })}
            </div>
          </div>
        </>
      )}
      {canOrganize && (
        <>
          <div role="separator" className="my-1 h-px bg-border/60" />
          {item(uiText("删除"), <Trash2 className="h-4 w-4" />, "delete", true)}
        </>
      )}
    </div>
  )
}

function useContextMenuPosition(
  open: boolean,
  x: number,
  y: number,
  menuRef: React.RefObject<HTMLDivElement | null>
) {
  const padding = 8
  const [position, setPosition] = React.useState(() => ({
    x: Math.max(padding, x),
    y: Math.max(padding, y),
  }))
  const update = React.useCallback(() => {
    const menu = menuRef.current
    if (!menu) return
    // 不同菜单宽度和内容高度差异很大，按实际尺寸夹取，避免把 w-44/w-48 推离右边缘，
    // 也避免较高的菜单被 312px 的固定估算压扁。
    const style = window.getComputedStyle(menu)
    const borderY =
      (Number.parseFloat(style.borderTopWidth) || 0) +
      (Number.parseFloat(style.borderBottomWidth) || 0)
    const width = menu.offsetWidth
    const height = Math.max(menu.offsetHeight, menu.scrollHeight + borderY)
    const maxX = Math.max(padding, window.innerWidth - width - padding)
    const maxY = Math.max(padding, window.innerHeight - height - padding)
    const next = {
      x: Math.min(Math.max(x, padding), maxX),
      y: Math.min(Math.max(y, padding), maxY),
    }
    setPosition((current) => (current.x === next.x && current.y === next.y ? current : next))
  }, [menuRef, x, y])
  React.useLayoutEffect(() => {
    if (!open) return
    update()
    const menu = menuRef.current
    if (!menu || typeof ResizeObserver === "undefined") return
    const observer = new ResizeObserver(update)
    observer.observe(menu)
    return () => observer.disconnect()
  }, [menuRef, open, update])
  return position
}

// 键盘触发的 click（Enter/Space 激活按钮）没有鼠标坐标，clientX/clientY 都是 0；
// 直接拿来定位会把菜单钉在左上角。坐标为空时改用触发元素的矩形。
function contextMenuAnchorPoint(event: React.MouseEvent) {
  if (event.clientX > 0 || event.clientY > 0) return { x: event.clientX, y: event.clientY }
  const target = event.currentTarget
  const rect = target instanceof Element ? target.getBoundingClientRect() : null
  if (!rect) return { x: 12, y: 12 }
  return { x: Math.round(rect.left + rect.width / 2), y: Math.round(rect.bottom + 2) }
}

const contextMenuItemSelector = '[role="menuitem"]:not([disabled])'

// 三个上下文菜单原先各复制一份 pointerdown/resize/scroll/keydown 关闭逻辑，
// 并且都把父级每次渲染新建的 onClose 放进依赖数组，导致菜单打开期间不断重挂
// 监听（250ms 滚动保护也会被反复重置）。这里用 ref 固定最新回调，effect 只随
// 打开状态变化。
function useDismissOnOutsideInteraction(
  open: boolean,
  menuRef: React.RefObject<HTMLDivElement | null>,
  onClose: () => void,
  options?: { scrollArmDelayMs?: number }
) {
  const onCloseRef = React.useRef(onClose)
  React.useEffect(() => {
    onCloseRef.current = onClose
  })
  const scrollArmDelayMs = options?.scrollArmDelayMs ?? 0
  React.useEffect(() => {
    if (!open) return
    let scrollArmed = scrollArmDelayMs === 0
    const armTimer =
      scrollArmDelayMs === 0
        ? null
        : window.setTimeout(() => {
            scrollArmed = true
          }, scrollArmDelayMs)
    const close = (event?: Event) => {
      // 菜单自己的文件夹/标签列表滚动时不能关菜单（capture 阶段会收到子元素 scroll）。
      if (event?.target instanceof Node && menuRef.current?.contains(event.target)) return
      if (event?.type === "scroll" && !scrollArmed) return
      onCloseRef.current()
    }
    const onKeyDown = (event: KeyboardEvent) => {
      if (event.key === "Escape") onCloseRef.current()
    }
    window.addEventListener("pointerdown", close)
    window.addEventListener("resize", close)
    window.addEventListener("scroll", close, true)
    window.addEventListener("keydown", onKeyDown)
    return () => {
      if (armTimer !== null) window.clearTimeout(armTimer)
      window.removeEventListener("pointerdown", close)
      window.removeEventListener("resize", close)
      window.removeEventListener("scroll", close, true)
      window.removeEventListener("keydown", onKeyDown)
    }
  }, [open, menuRef, scrollArmDelayMs])
}

// 自绘上下文菜单的键盘可达性：打开后焦点移进第一项，方向键/Home/End 在项之间
// 移动，Tab/Esc 关闭并把焦点还给打开它的元素。鼠标打开同样生效。
function useContextMenuA11y(
  open: boolean,
  menuRef: React.RefObject<HTMLDivElement | null>,
  onClose: () => void
) {
  // 父级每次渲染都会新建 onClose，不能让它进依赖数组：否则菜单打开期间任何
  // 后台重新渲染都会重跑 effect，把焦点从第二项拽回第一项。
  const onCloseRef = React.useRef(onClose)
  React.useEffect(() => {
    onCloseRef.current = onClose
  })
  React.useEffect(() => {
    if (!open) return
    const menu = menuRef.current
    if (!menu) return
    const previous = document.activeElement instanceof HTMLElement ? document.activeElement : null
    const items = () => Array.from(menu.querySelectorAll<HTMLElement>(contextMenuItemSelector))
    items()[0]?.focus({ preventScroll: true })
    const onKeyDown = (event: KeyboardEvent) => {
      if (event.key === "Escape") onCloseRef.current()
    }
    window.addEventListener("keydown", onKeyDown)
    return () => {
      window.removeEventListener("keydown", onKeyDown)
      const active = document.activeElement
      const focusLost =
        active === null || active === document.body || active === document.documentElement
      if (previous && previous.isConnected && (focusLost || menu.contains(active))) {
        previous.focus({ preventScroll: true })
      }
    }
  }, [open, menuRef])
}

function handleContextMenuKeyDown(event: React.KeyboardEvent<HTMLDivElement>, onClose: () => void) {
  const items = Array.from(
    event.currentTarget.querySelectorAll<HTMLElement>(contextMenuItemSelector)
  )
  if (items.length === 0) return
  const activeIndex = items.indexOf(document.activeElement as HTMLElement)
  const focusAt = (next: number) => items[(next + items.length) % items.length]?.focus()
  switch (event.key) {
    case "ArrowDown":
      event.preventDefault()
      focusAt(activeIndex < 0 ? 0 : activeIndex + 1)
      break
    case "ArrowUp":
      event.preventDefault()
      focusAt(activeIndex < 0 ? items.length - 1 : activeIndex - 1)
      break
    case "Home":
      event.preventDefault()
      focusAt(0)
      break
    case "End":
      event.preventDefault()
      focusAt(items.length - 1)
      break
    case "Tab":
    case "Escape":
      event.preventDefault()
      onClose()
      break
  }
}

function CreateFolderDialog({
  open,
  pending,
  onOpenChange,
  onCreate,
}: {
  open: boolean
  pending: boolean
  onOpenChange: (open: boolean) => void
  onCreate: (name: string) => void
}) {
  useUiLanguage()

  const [name, setName] = React.useState("")
  React.useEffect(() => {
    if (open) setName("")
  }, [open])
  const trimmed = name.trim()
  return (
    <Dialog open={open} onOpenChange={onOpenChange}>
      <DialogContent className="w-[min(92vw,28rem)] max-w-none">
        <DialogHeader>
          <DialogTitle>{uiText("新建文件夹")}</DialogTitle>
        </DialogHeader>
        <form
          className="space-y-4"
          onSubmit={(event) => {
            event.preventDefault()
            if (trimmed) onCreate(trimmed)
          }}
        >
          <div className="space-y-2">
            <Label htmlFor="new-folder-name">{uiText("文件夹名称")}</Label>
            <Input
              id="new-folder-name"
              autoFocus
              value={name}
              onChange={(event) => setName(event.target.value)}
              placeholder={uiText("例如：客户、账单、项目归档")}
            />
          </div>
          <DialogFooter className="gap-2">
            <Button type="button" variant="outline" onClick={() => onOpenChange(false)}>
              {uiText("取消")}
            </Button>
            <Button disabled={!trimmed || pending}>
              {pending ? uiText("创建中...") : uiText("创建")}
            </Button>
          </DialogFooter>
        </form>
      </DialogContent>
    </Dialog>
  )
}

function MailPagination({
  pageIndex,
  pageSize,
  itemCount,
  totalCount,
  hasPreviousPage,
  hasNextPage,
  loading,
  onPageSizeChange,
  onPreviousPage,
  onNextPage,
}: {
  pageIndex: number
  pageSize: MailPageSize
  itemCount: number
  totalCount?: number
  hasPreviousPage: boolean
  hasNextPage: boolean
  loading: boolean
  onPageSizeChange: (size: MailPageSize) => void
  onPreviousPage: () => void
  onNextPage: () => void
}) {
  useUiLanguage()

  const totalPages =
    typeof totalCount === "number" ? Math.max(1, Math.ceil(totalCount / pageSize)) : undefined
  // 索引比实际页数大时（页数刚收缩、clamp effect 还没跑）按最后一页渲染，
  // 避免页脚出现「31–30 / 30」这种自相矛盾的数字。
  const safePageIndex = totalPages ? clampPageIndex(pageIndex, totalPages) : pageIndex
  const pageNumber = safePageIndex + 1
  const rangeStart = itemCount > 0 ? safePageIndex * pageSize + 1 : 0
  const rangeEnd =
    itemCount > 0 ? Math.min(totalCount ?? Number.MAX_SAFE_INTEGER, rangeStart + itemCount - 1) : 0
  // itemCount 是「本页可见条数」：筛选把整页过滤掉时不能显示「21–20 / N」，
  // 只报总数。
  const rangeLabel =
    itemCount > 0 ? `${rangeStart}–${rangeEnd} / ${totalCount ?? ""}` : `0 / ${totalCount ?? 0}`
  return (
    <div className="flex min-h-12 shrink-0 items-center justify-between gap-2 border-t border-border/70 bg-background px-3 py-2 text-xs text-muted-foreground sm:px-4">
      <div className="min-w-0 truncate whitespace-nowrap tabular-nums">
        {typeof totalCount === "number" ? rangeLabel : uiText("第 {0} 页", [pageNumber])}
      </div>
      <div className="flex shrink-0 items-center gap-1.5">
        <span className="hidden whitespace-nowrap min-[420px]:inline">{uiText("每页")}</span>
        <Select
          value={String(pageSize)}
          onValueChange={(value) => onPageSizeChange(Number(value) as MailPageSize)}
          disabled={loading}
        >
          <SelectTrigger
            className="h-8 w-[68px] bg-background px-2"
            aria-label={uiText("每页邮件数")}
          >
            <SelectValue />
          </SelectTrigger>
          <SelectContent align="end">
            <SelectItem value="20">20</SelectItem>
            <SelectItem value="30">30</SelectItem>
            <SelectItem value="50">50</SelectItem>
          </SelectContent>
        </Select>
        <Button
          type="button"
          variant="ghost"
          size="icon"
          className="h-8 w-8"
          disabled={!hasPreviousPage || loading}
          onClick={onPreviousPage}
          title={uiText("上一页")}
          aria-label={uiText("上一页")}
        >
          <ChevronLeft className="h-4 w-4" />
        </Button>
        <span className="min-w-10 whitespace-nowrap text-center tabular-nums text-foreground">
          {uiText("{0}", [pageNumber])}
          {totalPages ? ` / ${totalPages}` : ""}
        </span>
        <Button
          type="button"
          variant="ghost"
          size="icon"
          className="h-8 w-8"
          disabled={!hasNextPage || loading}
          onClick={onNextPage}
          title={uiText("下一页")}
          aria-label={uiText("下一页")}
        >
          <ChevronRight className="h-4 w-4" />
        </Button>
      </div>
    </div>
  )
}

function CompactMailView({
  title,
  hideTitle,
  searchQuery,
  onSearchQueryChange,
  icon,
  currentFolder,
  messages,
  pageItemCount,
  total,
  selectedIds,
  allSelected,
  someSelected,
  loading,
  pageIndex,
  pageSize,
  hasPreviousPage,
  hasNextPage,
  pageLoading,
  emptyMessage,
  emptyIcon,
  selectedId,
  selected,
  threadMessages,
  detailLoading,
  labels,
  labelPending,
  folders,
  externalRoles,
  archiveAvailable,
  folderLabel,
  canManageBlocked,
  onMoveToFolder,
  onAllowSender,
  onMarkAllRead,
  markAllReadPending,
  onRefresh,
  refreshing,
  onClearFolder,
  clearFolderLabel,
  clearFolderPending,
  markAllReadDisabled,
  markAllReadTitle,
  filterLabel,
  onClearFilter,
  onSelect,
  onSelectAll,
  onToggleSelected,
  scheduledDraftIds,
  onPageSizeChange,
  onPreviousPage,
  onNextPage,
  onCloseReader,
  onStar,
  onReply,
  onReplyAll,
  onForward,
  onSendTimeline,
  onArchive,
  onDelete,
  onToggleRead,
  onAddLabel,
  onRemoveLabel,
  bulkPending,
  onBulkAction,
  onContextMenu,
  onLongPressMenu,
  canSend,
  canOrganize,
  canManageLabels,
  canDownloadAttachments,
  language,
}: {
  title: string
  hideTitle?: boolean
  searchQuery: string
  onSearchQueryChange: (value: string) => void
  icon?: React.ReactNode
  currentFolder: string
  messages: MailMessage[]
  pageItemCount: number
  total?: number
  selectedIds: string[]
  allSelected: boolean
  someSelected: boolean
  loading: boolean
  pageIndex: number
  pageSize: MailPageSize
  hasPreviousPage: boolean
  hasNextPage: boolean
  pageLoading: boolean
  emptyMessage: string
  emptyIcon?: React.ReactNode
  selectedId: string | null
  selected?: MailMessage
  threadMessages: MailMessage[]
  detailLoading: boolean
  labels: MailLabel[]
  labelPending: boolean
  folders: MailFolder[]
  externalRoles: ReadonlySet<string>
  archiveAvailable: boolean
  folderLabel: (folder: MailFolder) => string
  canManageBlocked: boolean
  onMoveToFolder: (message: MailMessage, folderName: string) => void
  onAllowSender: (message: MailMessage) => void
  onMarkAllRead: () => void
  markAllReadPending: boolean
  onRefresh: () => void
  refreshing: boolean
  onClearFolder: () => void
  clearFolderLabel?: string
  clearFolderPending: boolean
  markAllReadDisabled: boolean
  markAllReadTitle: string
  // 当前生效的筛选（已翻译）；紧凑布局没有筛选下拉，靠这个 chip 提示并可清除。
  filterLabel: string
  onClearFilter: () => void
  onSelect: (id: string | null) => void
  onSelectAll: (checked: boolean) => void
  onToggleSelected: (id: string, checked: boolean) => void
  scheduledDraftIds: Set<string>
  onPageSizeChange: (size: MailPageSize) => void
  onPreviousPage: () => void
  onNextPage: () => void
  onCloseReader: () => void
  onStar: (message: MailMessage) => void
  onReply: (message: MailMessage) => void
  onReplyAll: (message: MailMessage) => void
  onForward: (message: MailMessage) => void
  onSendTimeline: (message: MailMessage) => void
  onArchive: (message: MailMessage) => void
  onDelete: (message: MailMessage) => void
  onToggleRead: (message: MailMessage) => void
  onAddLabel: (message: MailMessage, label: MailLabel) => void
  onRemoveLabel: (message: MailMessage, labelId: string) => void
  bulkPending: boolean
  onBulkAction: (action: BulkAction) => void
  onContextMenu: (event: React.MouseEvent, message: MailMessage) => void
  onLongPressMenu: (x: number, y: number, message: MailMessage) => void
  canSend: boolean
  canOrganize: boolean
  canManageLabels: boolean
  canDownloadAttachments: boolean
  language: Language
}) {
  useUiLanguage()

  const selectedIndex = selectedId ? messages.findIndex((message) => message.id === selectedId) : -1
  const previousMessage = selectedIndex > 0 ? messages[selectedIndex - 1] : undefined
  const nextMessage =
    selectedIndex >= 0 && selectedIndex < messages.length - 1
      ? messages[selectedIndex + 1]
      : undefined

  if (selectedId) {
    return (
      <CompactMessageDetail
        selected={selected}
        threadMessages={threadMessages}
        loading={detailLoading}
        labels={labels}
        labelPending={labelPending}
        previousMessage={previousMessage}
        nextMessage={nextMessage}
        onBack={onCloseReader}
        onSelect={onSelect}
        onStar={onStar}
        onReply={onReply}
        onReplyAll={onReplyAll}
        onForward={onForward}
        onSendTimeline={onSendTimeline}
        onArchive={onArchive}
        onDelete={onDelete}
        onToggleRead={onToggleRead}
        onAddLabel={onAddLabel}
        onRemoveLabel={onRemoveLabel}
        onMoveToFolder={onMoveToFolder}
        onAllowSender={onAllowSender}
        folders={folders}
        externalRoles={externalRoles}
        folderLabel={folderLabel}
        canSend={canSend}
        canOrganize={canOrganize}
        canManageLabels={canManageLabels}
        canManageBlocked={canManageBlocked}
        canDownloadAttachments={canDownloadAttachments}
        language={language}
      />
    )
  }

  return (
    <div className="flex min-h-0 flex-1 flex-col bg-background">
      <div className="flex min-h-12 shrink-0 items-center justify-between gap-2 border-b border-border/70 px-2 sm:px-4">
        <div className="flex min-w-0 flex-1 items-center gap-2 sm:gap-3">
          {canOrganize && (
            <Checkbox
              aria-label={uiText("选择当前页邮件")}
              checked={allSelected ? true : someSelected ? "indeterminate" : false}
              onCheckedChange={(value) => onSelectAll(value === true)}
              className="flex-none"
            />
          )}
          {!hideTitle && (
            <div className="flex min-w-0 shrink-0 items-center gap-2 text-base font-semibold">
              {icon}
              <span className="truncate">{title}</span>
            </div>
          )}
          <div className="group relative min-w-0 max-w-56 flex-1">
            <Search className="pointer-events-none absolute left-2.5 top-1/2 h-3.5 w-3.5 -translate-y-1/2 text-muted-foreground" />
            <Input
              value={searchQuery}
              onChange={(event) => onSearchQueryChange(event.target.value)}
              placeholder={uiText("搜索邮件...")}
              aria-label={uiText("搜索邮件")}
              maxLength={MAX_SEARCH_QUERY_LENGTH}
              className="h-8 rounded-lg pl-8 pr-7 text-xs"
            />
            {searchQuery && (
              <Button
                type="button"
                variant="ghost"
                size="icon"
                onClick={() => onSearchQueryChange("")}
                className="absolute right-1 top-1/2 size-5 -translate-y-1/2 text-muted-foreground hover:text-foreground"
                aria-label={uiText("清除搜索")}
              >
                <X className="h-3 w-3" />
              </Button>
            )}
          </div>
        </div>
        <div className="flex shrink-0 items-center gap-2">
          {filterLabel && (
            <Button
              type="button"
              variant="ghost"
              onClick={onClearFilter}
              aria-label={uiText("清除筛选 {0}", [filterLabel])}
              className="block h-auto max-w-[40vw] truncate rounded-lg bg-brand-soft px-2 py-1 text-xs font-medium text-brand hover:bg-brand-soft hover:text-brand"
            >
              {filterLabel} ×
            </Button>
          )}
          {selectedIds.length > 0 ? (
            <>
              <span className="hidden text-sm text-muted-foreground min-[380px]:inline">
                {uiText("已选 {0} 封", [selectedIds.length])}
              </span>
              {canOrganize && (
                <BulkActionMenu
                  pending={bulkPending}
                  onAction={onBulkAction}
                  currentFolder={currentFolder}
                  archiveAvailable={archiveAvailable}
                />
              )}
            </>
          ) : (
            <>
              <Button
                type="button"
                variant="ghost"
                size="icon"
                className="size-8 flex-none text-muted-foreground"
                onClick={onRefresh}
                disabled={refreshing}
                title={uiText("刷新邮件")}
                aria-label={uiText("刷新邮件")}
              >
                <RefreshCcw className={cn("h-4 w-4", refreshing && "animate-spin")} />
              </Button>
              {canOrganize && (
                <Button
                  variant="ghost"
                  size="icon"
                  className="size-8 flex-none text-muted-foreground"
                  aria-label={uiText("全部已读")}
                  onClick={onMarkAllRead}
                  disabled={markAllReadDisabled || markAllReadPending}
                  title={markAllReadTitle}
                >
                  <MailCheck className={cn("h-4 w-4", markAllReadPending && "animate-pulse")} />
                </Button>
              )}
              {canOrganize && clearFolderLabel && (
                <Button
                  type="button"
                  variant="ghost"
                  size="icon"
                  className="size-8 flex-none text-destructive hover:text-destructive"
                  onClick={onClearFolder}
                  disabled={clearFolderPending || total === 0}
                  title={clearFolderLabel}
                  aria-label={clearFolderLabel}
                >
                  <Trash2 className="h-4 w-4" />
                </Button>
              )}
              <div className="text-sm text-muted-foreground">
                {typeof total === "number"
                  ? uiText("{0} / {1} 封", [messages.length, total])
                  : uiText("{0} 封", [messages.length])}
              </div>
            </>
          )}
        </div>
      </div>
      <ScrollArea key={`compact-mail-page-${pageIndex}`} className="min-h-0 flex-1">
        {loading && <MessageSkeleton compact />}
        {messages.map((message) => (
          <CompactMessageRow
            key={message.id}
            message={message}
            active={selectedId === message.id}
            checked={selectedIds.includes(message.id)}
            scheduled={scheduledDraftIds.has(message.id)}
            onCheckedChange={(checked) => onToggleSelected(message.id, checked)}
            onClick={() => onSelect(message.id)}
            onContextMenu={(event) => onContextMenu(event, message)}
            onLongPress={(x, y) => onLongPressMenu(x, y, message)}
            onStar={() => onStar(message)}
            canOrganize={canOrganize}
          />
        ))}
        {!loading && messages.length === 0 && (
          <MailEmptyState text={emptyMessage} icon={emptyIcon} />
        )}
      </ScrollArea>
      <MailPagination
        pageIndex={pageIndex}
        pageSize={pageSize}
        itemCount={pageItemCount}
        totalCount={total}
        hasPreviousPage={hasPreviousPage}
        hasNextPage={hasNextPage}
        loading={pageLoading}
        onPageSizeChange={onPageSizeChange}
        onPreviousPage={onPreviousPage}
        onNextPage={onNextPage}
      />
    </div>
  )
}

function AccountHeader({
  collapsed,
  name,
  email,
  avatarUrl,
  darkMode,
  onToggleTheme,
  onSettings,
}: {
  collapsed: boolean
  name: string
  email?: string
  avatarUrl?: string
  darkMode: boolean
  onToggleTheme: () => void
  onSettings: () => void
}) {
  useUiLanguage()

  const displayName = cleanAccountName(name, email)
  if (collapsed) {
    return (
      <div className="flex justify-center">
        <UserAvatar
          src={avatarUrl}
          name={displayName}
          className="size-8 rounded-full"
          fallbackClassName="text-xs font-semibold"
        />
      </div>
    )
  }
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
          aria-label={uiText(darkMode ? "切换到浅色" : "切换到深色")}
          onClick={onToggleTheme}
        >
          {darkMode ? <Sun className="h-4 w-4" /> : <Moon className="h-4 w-4" />}
        </Button>
        <Button
          type="button"
          variant="ghost"
          size="icon"
          className="size-8 rounded-lg text-muted-foreground"
          aria-label={uiText("设置")}
          onClick={onSettings}
        >
          <Settings className="h-4 w-4" />
        </Button>
      </div>
    </div>
  )
}

function MailboxSwitcher({
  collapsed,
  mailboxes,
  selectedMailbox,
  allSelected = false,
  onSelect,
}: {
  collapsed: boolean
  mailboxes: Mailbox[]
  selectedMailbox?: Mailbox
  allSelected?: boolean
  onSelect: (mailboxId: string) => void
}) {
  useUiLanguage()

  const owned = mailboxes.filter((mailbox) => mailbox.access !== "read")
  // 「我的邮箱」把当前邮箱置顶：在个人中心点过「设为当前」后，
  // 回到邮箱页打开切换器应当第一眼看到它，而不是还要在列表里找勾。
  const currentOwned = owned.find((mailbox) => mailbox.id === selectedMailbox?.id)
  const orderedOwned = currentOwned
    ? [currentOwned, ...owned.filter((mailbox) => mailbox.id !== currentOwned.id)]
    : owned
  const shared = mailboxes.filter((mailbox) => mailbox.access === "read")
  return (
    <DropdownMenu>
      <DropdownMenuTrigger asChild>
        <Button
          variant="outline"
          className={cn(
            "h-9 min-w-0 flex-1 justify-start gap-2 rounded-lg bg-background px-2 text-left font-normal",
            collapsed && "w-8 flex-none justify-center px-0"
          )}
        >
          <Mail className="h-4 w-4 shrink-0 text-muted-foreground" />
          {!collapsed && (
            <>
              <span className="min-w-0 flex-1 truncate text-sm font-medium">
                {allSelected ? uiText("全部邮件") : selectedMailbox?.address || uiText("当前邮箱")}
              </span>
              {!allSelected && selectedMailbox?.access === "read" && (
                <Badge variant="secondary" className="h-5 px-1.5 text-[10px]">
                  {uiText("共享")}
                </Badge>
              )}
              <ChevronsUpDown className="h-4 w-4 shrink-0 text-muted-foreground" />
            </>
          )}
        </Button>
      </DropdownMenuTrigger>
      <DropdownMenuContent align="start" className="w-72">
        {mailboxes.length === 0 && (
          <DropdownMenuItem disabled>{uiText("没有可用邮箱")}</DropdownMenuItem>
        )}
        {owned.length > 0 && (
          <DropdownMenuLabel className="text-xs text-muted-foreground">
            {uiText("我的邮箱")}
          </DropdownMenuLabel>
        )}
        {owned.length > 0 && (
          <DropdownMenuItem onSelect={() => onSelect(ALL_MAILBOXES_ID)} className="gap-2">
            <Check className={cn("h-4 w-4", allSelected ? "opacity-100" : "opacity-0")} />
            <Inbox className="h-4 w-4 shrink-0 text-muted-foreground" />
            <span className="min-w-0 flex-1 truncate font-medium">{uiText("全部邮件")}</span>
          </DropdownMenuItem>
        )}
        {orderedOwned.map((mailbox) => (
          <DropdownMenuItem
            key={mailbox.id}
            onSelect={() => onSelect(mailbox.id)}
            className="gap-2"
          >
            <Check
              className={cn(
                "h-4 w-4",
                !allSelected && selectedMailbox?.id === mailbox.id ? "opacity-100" : "opacity-0"
              )}
            />
            <span className="min-w-0 flex-1 truncate font-medium">{mailbox.address}</span>
          </DropdownMenuItem>
        ))}
        {owned.length > 0 && shared.length > 0 && <DropdownMenuSeparator />}
        {shared.length > 0 && (
          <DropdownMenuLabel className="text-xs text-muted-foreground">
            {uiText("共享给我")}
          </DropdownMenuLabel>
        )}
        {shared.map((mailbox) => (
          <DropdownMenuItem
            key={mailbox.id}
            onSelect={() => onSelect(mailbox.id)}
            className="gap-2 py-2"
          >
            <Check
              className={cn(
                "h-4 w-4",
                selectedMailbox?.id === mailbox.id ? "opacity-100" : "opacity-0"
              )}
            />
            <span className="min-w-0 flex-1">
              <span className="block truncate font-medium">{mailbox.address}</span>
              <span className="block truncate text-xs text-muted-foreground">
                {uiText("来自 {0}", [mailbox.sharedBy])}
              </span>
            </span>
            <Badge variant="outline" className="shrink-0 text-[10px]">
              {uiText("只读")}
            </Badge>
          </DropdownMenuItem>
        ))}
      </DropdownMenuContent>
    </DropdownMenu>
  )
}

// 复制到剪贴板。navigator.clipboard 只在 HTTPS / localhost 可用，
// 局域网 http 部署（以及部分老浏览器）会拿到 undefined，这里回退到 execCommand。

// 只返回真正能解析出的地址；显示用的兜底文案交给 senderDisplayName，
// 否则调用方永远判断不出「拿不到地址」，会把「未知发件人地址」当成邮箱发出去。

function playIncomingMailSound(ref: React.MutableRefObject<AudioContext | null>) {
  const AudioContextCtor =
    window.AudioContext ||
    (window as unknown as { webkitAudioContext?: typeof AudioContext }).webkitAudioContext
  if (!AudioContextCtor) return
  const ctx = ref.current || new AudioContextCtor()
  ref.current = ctx
  if (ctx.state === "suspended") void ctx.resume()
  const now = ctx.currentTime
  const gain = ctx.createGain()
  gain.gain.setValueAtTime(0.0001, now)
  gain.gain.exponentialRampToValueAtTime(0.12, now + 0.02)
  gain.gain.exponentialRampToValueAtTime(0.0001, now + 0.45)
  gain.connect(ctx.destination)
  for (const [index, frequency] of [880, 1175].entries()) {
    const osc = ctx.createOscillator()
    const start = now + index * 0.14
    osc.type = "sine"
    osc.frequency.setValueAtTime(frequency, start)
    osc.connect(gain)
    osc.start(start)
    osc.stop(start + 0.18)
  }
}
function quoteMessage(
  message: MailMessage,
  mode: "reply" | "forward" = "reply",
  language: Language = "zh-CN"
) {
  // 转发和回复用不同的分隔行：收件端只折叠「原始邮件」（回复），
  // 转发是整封内容的主体，折叠了就什么都看不见了。
  const marker =
    language === "en"
      ? mode === "forward"
        ? "Forwarded Message"
        : "Original Message"
      : language === "zh-TW"
        ? mode === "forward"
          ? "轉寄郵件"
          : "原始郵件"
        : mode === "forward"
          ? "转发邮件"
          : "原始邮件"
  const headers = `----- ${marker} -----\nFrom: ${senderTitle(message)}\nTo: ${(message.to || []).join(", ")}\nDate: ${formatDateTime(message.receivedAt, language)}\nSubject: ${message.subject}`
  // 有 HTML 就引用 HTML（图文、链接、排版都在），只有纯文本的邮件才退回文本引用
  if (message.bodyHtml && message.bodyHtml.trim()) {
    return quotedHtmlComposerValue(headers, message.bodyHtml, message.bodyText || "")
  }
  return quotedComposerValue(headers, message.bodyText || message.snippet || "")
}
// 缺附件不能拖垮整封邮件：草稿里只要有一个附件文件在服务器上丢了（恢复不完整、
// 磁盘清理），旧的 Promise.all 会让「打开草稿」直接失败——正文和其余附件都打不开，
// 用户也没法把坏附件去掉。这里逐个下载，成功的进编辑器，失败的只记名字，由编辑器
// 明确提示「发送时不会包含」。
async function attachmentFilesFromMessage(message: MailMessage) {
  // 外部邮件没有真实附件时，后端会合成一条 id="raw" 的 message/rfc822 供
  // 「下载原件」。它不是附件，转发时带上等于把整封原信再塞一遍（远端大信还会
  // 因 GetPart 上限 413 让转发直接失败）。
  const attachments = (message.attachments || []).filter((attachment) => attachment.id !== "raw")
  if (!attachments.length) {
    // has_attachments=1 但明细为空（共享未授权、详情刚同步）时不能当成「没有附件」：
    // 转发出去会静默少附件，收件人以为原信本来就没带。
    return {
      files: [] as File[],
      missing: [] as string[],
      detailUnavailable: Boolean(message.hasAttachments),
    }
  }
  const settled = await Promise.allSettled(
    attachments.map(async (attachment) => {
      const response = await fetch(attachmentHref(message, attachment.id), {
        credentials: "include",
      })
      // 403/404 的响应体是 JSON 错误文本，直接包成 File 会把错误页当附件发出去。
      if (!response.ok) {
        throw new Error(`attachment ${attachment.filename} download failed: ${response.status}`)
      }
      const blob = await response.blob()
      return new File([blob], attachment.filename, {
        type: attachment.contentType || blob.type || "application/octet-stream",
      })
    })
  )
  const files: File[] = []
  const missing: string[] = []
  settled.forEach((result, index) => {
    if (result.status === "fulfilled") files.push(result.value)
    else {
      console.warn("attachment download failed", {
        filename: attachments[index].filename,
        reason: result.reason,
      })
      missing.push(attachments[index].filename || "未命名附件")
    }
  })
  return { files, missing, detailUnavailable: false }
}
