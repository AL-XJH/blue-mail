import { authApi } from "@/lib/auth-api"
import { StartupReady } from "@/components/route-startup"
import { RootErrorBoundary } from "@/components/route-error-page"
import {
  uiMessage,
  type UiText,
  uiText,
  useLanguage as useUiLanguage,
  Language,
  useLanguage,
} from "@/lib/language"
import {
  checkedExternalAccounts,
  externalMailScope,
  type MailIdentity,
} from "@/lib/mail-validation"
import { ApiError, errorMessage } from "@/lib/ui-errors"
import { copyToClipboard } from "@/lib/clipboard"

import * as React from "react"
import {
  mutationOptions,
  type QueryKey,
  useInfiniteQuery,
  useMutation,
  useMutationState,
  useQuery,
  useQueryClient,
  type UseQueryResult,
} from "@tanstack/react-query"
import { useLocation, useNavigate, useNavigationType, useSearchParams } from "react-router-dom"
import {
  Archive,
  ArchiveRestore,
  Ban,
  Check,
  ChevronDown,
  ChevronsUpDown,
  Clock3,
  Copy,
  Forward,
  History,
  Inbox,
  LoaderCircle,
  Mail,
  MailCheck,
  MailOpen,
  PanelLeftOpen,
  PencilLine,
  Plus,
  Reply,
  ReplyAll,
  RotateCcw,
  Save,
  Search,
  Send,
  Settings,
  ShieldCheck,
  Star,
  Tag,
  Trash2,
  TriangleAlert,
  WifiOff,
  X,
} from "lucide-react"
import {
  api,
  ExternalImapAccount,
  ExternalImapFolder,
  ListResponse,
  Mailbox,
  MailFolder,
  MailLabel,
  MailMessage,
  ScheduledSend,
  SendQueueItem,
  SendQueueStatus,
} from "@/lib/api"
import { cn, formatDateTime } from "@/lib/utils"
import { isMailOffline } from "@/lib/use-online"
import { SidebarCollapse, SidebarAccountActions } from "@/components/sidebar-account-actions"
import { useDisplayMode } from "@/lib/display-mode"
import { SELECTED_MAILBOX_STORAGE_KEY } from "@/lib/mail-storage"
import { ActionLabel } from "@/components/action-label"
import { Button } from "@/components/ui/button"
import type { ComposeToAddress } from "@/lib/mail-mailto"
import { useMailListPage } from "@/lib/mail-list-page"
import { createMailSearch } from "@/lib/mail-search"
import { CommandPalette } from "@/components/command-palette"
import { MailListSearch } from "@/components/mail-list-search"
import { Input } from "@/components/ui/input"
import { Badge } from "@/components/ui/badge"
import {
  Dialog,
  DialogContent,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from "@/components/ui/dialog"
import { Sheet, SheetTitle, SheetTrigger } from "@/components/ui/sheet"
import { Label } from "@/components/ui/label"
import {
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuItem,
  DropdownMenuLabel,
  DropdownMenuSeparator,
  DropdownMenuTrigger,
} from "@/components/ui/dropdown-menu"
import { Skeleton } from "@/components/ui/skeleton"
import { AccountHeader } from "@/components/account-header"
import { ConfirmDialog } from "@/components/confirm-dialog"
import { withPrefix } from "@/lib/compose-subject"
import { draftRecipientInput } from "@/lib/compose-address"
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
import { useMe } from "@/hooks/use-me"
import { useIsMobile } from "@/hooks/use-mobile"
import type { CloseBeforeNavigation } from "@/hooks/use-compose-navigation"
import { useDebouncedValue } from "@/lib/use-debounced-value"

import { MESSAGE_DETAIL_QUERY_KEY, refreshAfterWrite } from "@/lib/query-cache"
import {
  contextMenuAnchorPoint,
  isContextMenuKey,
  isTouchContextMenu,
  type MailContextTrigger,
} from "@/lib/mail-context-trigger"
import {
  planMailDeletion,
  selectedBulkFolder,
  isArchiveFolder,
  isSpamFolder,
  isTrashFolder,
  labelDotColor,
  replyRecipients,
  replySelfAddresses,
  allowMessageSender,
  selectedSenderDraft,
  senderDisplayName,
  senderTitle,
} from "@/lib/mail-format"
import {
  externalActionAllowed,
  externalBulkFolderName,
  externalRoleSet,
} from "@/lib/external-organize"
import {
  isNavigableMailPage,
  mailPagePosition,
  mailPageSharing,
  mailPageActionsReady,
  mailSearchPlaceholder,
  loadNextMailPage,
  probeMailPages,
  shouldProbeInboxNotifications,
  taskPageIndex,
  MAX_SEARCH_QUERY_LENGTH,
  mailFilterValues,
  externalMailFilter,
  type MailFilter,
  type MailPageSize,
} from "@/lib/mail-pagination"
import {
  confirmMailFolder,
  confirmMailLabel,
  confirmMailSidebar,
  patchMailSidebar,
  reorderMailLabels,
  rollbackMailLabelOrder,
  requireExternalOrderReceipt,
} from "@/lib/mail-sidebar-cache"
import { inboxArrivals, type MailNotificationState } from "@/lib/mail-notifications"
import {
  externalFolderClearPayload,
  FolderBatchError,
  runFolderBatches,
} from "@/lib/mail-folder-batches"
import {
  currentMailMenuRow,
  isMailRouteId,
  mailDeepLinkStatus,
  mailPageSelections,
  markMailPageRead,
  planMailRead,
  type MailReadAction,
  mailReaderNeighbors,
  nextUnreadOnPage,
  type MailReaderAnchor,
  finishBulkSelection,
  matchesBulkReceipt,
  submitMailDeletion,
  toggleMailSelection,
  trackMailSelection,
  type MailSelection,
  type MailReaderSelection,
} from "@/lib/mail-selection"
import {
  ALL_MAILBOXES_ID,
  activeComposeDetail,
  usableComposeBody,
  cancelMailRefreshes,
  confirmMailRead,
  confirmMailStar,
  cachedMailMessage,
  checkedMailPage,
  checkedMailPages,
  checkedScheduledSends,
  checkedSendQueue,
  mailListUsesFlag,
  hasMailSyncSnapshot,
  invalidateMailQueries,
  applyOptimisticMailFlag,
  mailDetailKey,
  readableMailData,
  mailShareScope,
  sharedAttachmentsAllowed,
  mailMessageKey,
  type RemoteMailTarget,
  matchesMailAccount,
  matchesMailDetail,
  validMailRow,
  mailThreadKey,
  mailThreadForReader,
  mailReadTarget,
  refreshMailBatch,
  refreshMailDelivery,
  refreshMailLabels,
  refreshRemovedMail,
  refreshSendQueueTasks,
  refreshSyncedMail,
  removeCachedExternalAccount,
  removeCachedMailLabel,
  addCachedMailLabel,
} from "@/lib/mail-message-cache"
import {
  deliverySelection,
  eligibleDeliveryTasks,
  finishDeliverySelection,
  runDeliveryTasks,
  type DeliveryAction,
} from "@/lib/mail-delivery-tasks"
import { prepareQueueClear } from "@/lib/mail-send-queue"
import {
  MailAutoRead,
  mailSessionRevisions,
  requireMailLabelReceipt,
  requireMailMutationReceipt,
} from "@/lib/mail-mutation-revisions"
import {
  DetailSkeleton,
  MailEmptyState,
  MailListScrollArea,
  MailListTitle,
  MailRefreshButton,
  MailPageSelection,
  MailPagination,
  MailReaderNavigation,
  MailStateButton,
  MessageSkeleton,
  ReaderEmptyState,
} from "@/components/mail-list-parts"
import { mailReaderActionClassName } from "@/lib/mail-reader-styles"
import { MessageRows } from "@/components/mail-message-row"

import { draftHasSchedule, loadDraftForEditing, refreshDraftSchedules } from "@/lib/draft-schedule"
import { draftAttachmentIds, matchesDraft } from "@/lib/draft-identity"
import { messageComposeMailboxId, type ComposeDraft } from "@/lib/compose-types"

import type {
  MailMenuItem,
  MessageContextMenuState,
  SidebarContextMenuState,
} from "@/components/mail-context-menus"

// 手机只用抽屉导航，桌面拖拽面板随桌面布局一起加载。
const MailDesktop = React.lazy(() => import("@/components/mail-desktop"))
const loadMailMenus = () => import("@/components/mail-context-menus")
const SidebarContextMenu = React.lazy(() =>
  loadMailMenus().then((m) => ({ default: m.SidebarContextMenu }))
)
const ExternalAccountContextMenu = React.lazy(() =>
  loadMailMenus().then((m) => ({ default: m.ExternalAccountContextMenu }))
)
const LabelContextMenu = React.lazy(() =>
  loadMailMenus().then((m) => ({ default: m.LabelContextMenu }))
)
const MessageContextMenu = React.lazy(() =>
  loadMailMenus().then((m) => ({ default: m.MessageContextMenu }))
)

const ComposeDialog = React.lazy(() => {
  // 打开写信时让编辑器和弹窗并行下载，实际挂载仍由弹窗内的 lazy 决定。
  void import("@/components/mail-body-composer").catch(() => {})
  return import("@/components/mail-compose-dialog").then((mod) => ({ default: mod.ComposeDialog }))
})
import { toast } from "@/hooks/use-toast"
import { hasPermission } from "@/lib/permissions"

// 选择邮件时同步挂载阅读器，让分块下载和详情 API 并行。桌面端只挂起右栏。
const loadMailDetail = () => import("@/components/mail-detail")
const CompactMessageDetail = React.lazy(() =>
  loadMailDetail().then((m) => ({ default: m.CompactMessageDetail }))
)
const DetailedMessageContent = React.lazy(() =>
  loadMailDetail().then((m) => ({ default: m.DetailedMessageContent }))
)
const MessageDetailError = React.lazy(() =>
  loadMailDetail().then((m) => ({ default: m.MessageDetailError }))
)

const loadSendTasks = () => import("@/components/mail-send-tasks")
function createSendTaskModules(attempt = 0) {
  return {
    attempt,
    ScheduledSendView: React.lazy(() =>
      loadSendTasks().then((m) => ({ default: m.ScheduledSendView }))
    ),
    SendQueueView: React.lazy(() => loadSendTasks().then((m) => ({ default: m.SendQueueView }))),
    SendQueueAuditDialog: React.lazy(() =>
      loadSendTasks().then((m) => ({ default: m.SendQueueAuditDialog }))
    ),
  }
}

function MailTaskLoadError({ onRetry }: { onRetry: () => void }) {
  useUiLanguage()
  return (
    <div role="alert" className="min-h-0 min-w-0 overflow-auto">
      <MailEmptyState
        tone="danger"
        text={uiText("加载失败，请重试。")}
        action={
          <MailStateButton icon={RotateCcw} onClick={onRetry}>
            {uiText("重试")}
          </MailStateButton>
        }
      />
    </div>
  )
}

// 暂停的首查没有结果，后台刷新暂停时仍可展示上次成功的数据。
function pausedTaskFetch(query: UseQueryResult, enabled = true) {
  if (!enabled || !query.isPaused || query.isError) return
  return query.isPending ? "initial" : "refresh"
}

const sendQueueAuditVersions = new WeakMap<
  object,
  Pick<SendQueueItem, "status" | "attemptCount" | "updatedAt">
>()

function useSendQueueAuditRefresh(
  scope: string | undefined,
  items?: SendQueueItem[],
  auditId?: string
) {
  const qc = useQueryClient()
  const lastPage = React.useRef<{ scope: string; items: SendQueueItem[] } | null>(null)
  React.useEffect(() => {
    if (!scope) {
      lastPage.current = null
      return
    }
    // 刷新失败不丢掉快照。版本随时间线查询回收，跨筛选仍可核对同一任务。
    if (!items) return
    const previous = lastPage.current
    lastPage.current = { scope, items }

    const audits = new Map(
      qc
        .getQueryCache()
        .getAll()
        .filter((query) => query.queryKey[0] === "send-queue-audit" && query.queryKey.length === 2)
        .map((query) => [query.queryKey[1], query])
    )
    const current = new Set(items.map((item) => item.id))
    for (const item of items) {
      const key = ["send-queue-audit", item.id]
      const query = audits.get(item.id)
      if (!query) continue
      const version = sendQueueAuditVersions.get(query)
      sendQueueAuditVersions.set(query, {
        status: item.status,
        attemptCount: item.attemptCount,
        updatedAt: item.updatedAt,
      })
      if (
        version &&
        version.status === item.status &&
        version.attemptCount === item.attemptCount &&
        version.updatedAt === item.updatedAt
      )
        continue
      if (version || query.state.dataUpdatedAt) void refreshAfterWrite(qc, key)
    }
    // 只有同一筛选和页码才能用离页判断状态变化。
    if (previous?.scope !== scope) return
    for (const item of previous.items) {
      if (current.has(item.id)) continue
      const key = ["send-queue-audit", item.id]
      if (audits.has(item.id)) void refreshAfterWrite(qc, key)
    }
    // 打开时间线会创建查询，需同时登记当前版本。
  }, [qc, scope, items, auditId])
}

// 标签颜色优先用服务端存的值（seek.li 就是这么做的），缺失时才按名字哈希兜底。
const folderIcons: Record<string, React.ReactNode> = {
  inbox: <Inbox className="h-4 w-4" />,
  收件箱: <Inbox className="h-4 w-4" />,
  sent: <Send className="h-4 w-4" />,
  已发送: <Send className="h-4 w-4" />,
  已发邮件: <Send className="h-4 w-4" />,
  drafts: <PencilLine className="h-4 w-4" />,
  草稿: <PencilLine className="h-4 w-4" />,
  草稿箱: <PencilLine className="h-4 w-4" />,
  archive: <Archive className="h-4 w-4" />,
  存档: <Archive className="h-4 w-4" />,
  归档: <Archive className="h-4 w-4" />,
  spam: <Ban className="h-4 w-4" />,
  垃圾邮件: <Ban className="h-4 w-4" />,
  trash: <Trash2 className="h-4 w-4" />,
  已删除: <Trash2 className="h-4 w-4" />,
  已删除邮件: <Trash2 className="h-4 w-4" />,
}
const localFolderLabels: Record<string, string> = {
  Inbox: "收件箱",
  Sent: "已发送",
  Drafts: "草稿箱",
  Archive: "已归档",
  Spam: "垃圾邮件",
  Trash: "已删除",
}

const externalFolderLabels: Record<string, string> = {
  ...localFolderLabels,
  // Outlook/QQ 的回收站 SPECIAL-USE role 不一定是标准 Trash：QQ 是
  // "Deleted Messages"，Outlook 还有个 "Deleted" 别名。不补这几个键，
  // 同一个回收站在 Gmail/Outlook 显示「已删除」、QQ 却显示「已删除邮件」。
  Deleted: "已删除",
  "Deleted Messages": "已删除",
  "Deleted Items": "已删除",
  Bin: "已删除",
}

function localFolderLabel(name: string, language?: Language) {
  return Object.hasOwn(localFolderLabels, name)
    ? uiText(localFolderLabels[name], undefined, language)
    : name
}

function externalFolderLabel({
  name,
  role,
  displayName,
}: Pick<ExternalImapFolder, "name"> & Partial<Pick<ExternalImapFolder, "role" | "displayName">>) {
  if (role && Object.hasOwn(externalFolderLabels, role)) return uiText(externalFolderLabels[role])
  if (Object.hasOwn(externalFolderLabels, name)) return uiText(externalFolderLabels[name])
  return displayName || name
}

// 外部账号的垃圾邮件文件夹名是「外部 · Gmail · 垃圾邮件」这种镜像名，
// 判断统一放在 lib/mail-format（isSpamFolder / isTrashFolder），这里不再重复实现。

type MailView = "folder" | "starred" | "label" | "scheduled" | "sendQueue" | "external"
type PendingConfirm = {
  operation?: "message" | "label" | "account" | "folder" | "bulk"
  title: UiText
  description?: UiText
  confirmText: string
  destructive?: boolean
  onConfirm: () => void
}

type OnlineWrite = {
  listKey?: QueryKey
  offlineHint?: string
}

// 提交后即使在 onMutate 期间断网，也不能把删除、整箱操作或投递指令留到重连后执行。
const confirmedWrite = { networkMode: "always", retry: false } as const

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
  if (next.every((item, index) => item.id === items[index].id)) return null
  return next
}

type ReorderableDragConfig<TItem, TTarget extends { edge: string }> = {
  draggingId: string
  disabled: boolean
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
    disabled,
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
    if (disabled || !canStart(item)) {
      event.preventDefault()
      return
    }
    const id = getItemId(item)
    if (!id) return
    event.dataTransfer.effectAllowed = "move"
    event.dataTransfer.setData("text/plain", id)
    setDraggingId(id)
  }
  const over = (event: React.DragEvent, item: TItem) => {
    if (disabled) {
      setDropTarget(null)
      return
    }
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
    if (!disabled) onDrop(draggedId, makeTarget(getTargetId(item), edge))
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
    const externalId = str(parsed.selectedExternalAccountId)
    return {
      mailboxId: str(parsed.mailboxId),
      mailView,
      folder: str(parsed.folder) || "Inbox",
      selectedLabelId: str(parsed.selectedLabelId),
      selectedExternalAccountId: isMailRouteId(externalId) ? externalId : "",
      externalFolder: str(parsed.externalFolder) || "INBOX",
      mailFilter,
      query: str(parsed.query).slice(0, MAX_SEARCH_QUERY_LENGTH),
    }
  } catch {
    return null
  }
}

export function MailPage() {
  const qc = useQueryClient()
  const revisions = mailSessionRevisions(qc)

  const navigate = useNavigate()
  const [urlParams, setURLParams] = useSearchParams()
  const deepLinkMailboxId = urlParams.get("mailboxId") || ""
  const deepLinkMessageId = urlParams.get("messageId") || ""
  // 外部邮箱导入的邮件后端只让走 external 视图读，深链要带上 accountId。
  const deepLinkExternalAccountId = urlParams.get("externalAccountId") || ""
  // 路由守卫已在本次会话校验过用户。复用仍新鲜的偏好，过期或失效时照常刷新。
  const me = useMe({ refetchOnMount: true })
  // 仅本次「进入邮箱」优先使用卡片的选择。刷新和历史回退不重放旧的跳转。
  const location = useLocation()
  const navigationType = useNavigationType()
  const [openingMailboxId, setOpeningMailboxId] = React.useState(() => {
    const id: unknown = location.state?.openMailboxId
    return navigationType === "PUSH" &&
      typeof id === "string" &&
      isMailRouteId(id) &&
      id !== ALL_MAILBOXES_ID
      ? id
      : ""
  })
  const [selectedMailboxId, setSelectedMailboxId] = React.useState(
    () => openingMailboxId || readMailStorage(SELECTED_MAILBOX_STORAGE_KEY)
  )
  const [savedNavigation] = React.useState(() => {
    const saved = readMailNavigation()
    if (!saved) return null
    if (openingMailboxId && saved.mailView === "external") return null
    if (saved.mailboxId && selectedMailboxId && saved.mailboxId !== selectedMailboxId) return null
    return saved
  })
  const [folder, setFolder] = React.useState(() => savedNavigation?.folder || "Inbox")
  const [mailView, setMailView] = React.useState<MailView>(
    () => savedNavigation?.mailView || "folder"
  )
  const taskView = mailView === "scheduled" || mailView === "sendQueue"
  // 通知闭包（toast 是模块级稳定函数）读不到最新 mailView，用 ref 同步一份。
  const mailViewRef = React.useRef<MailView>(mailView)
  mailViewRef.current = mailView
  const previousMailViewRef = React.useRef<MailView | null>(null)
  const [selectedLabelId, setSelectedLabelId] = React.useState(
    () => savedNavigation?.selectedLabelId || ""
  )
  const [search] = React.useState(() => createMailSearch(savedNavigation?.query || ""))
  const setQuery = search.setInput
  const searchInput = React.useRef<HTMLInputElement>(null)
  const focusSearch = React.useRef(false)
  const debouncedQuery = React.useSyncExternalStore(search.subscribe, search.getRequest)
  // 定时任务按输入即时过滤，服务端搜索在输入法组合和防抖期间锁定旧结果。
  const query = React.useSyncExternalStore(
    search.subscribe,
    mailView === "scheduled" ? search.getInput : search.getListInput
  )
  const { messagePageIndex, setMessagePageIndex, selection, setSelection } =
    useMailListPage(debouncedQuery)
  const [messagePageSize, setMessagePageSize] = React.useState<MailPageSize>(getInitialMailPageSize)
  // 再次打开同一封信也是一次新的阅读操作，不能用 ID 结算旧请求。
  const [readerSelection, setReaderSelection] = React.useState<MailReaderSelection | null>(null)
  const [readerAnchor, setReaderAnchor] = React.useState<MailReaderAnchor>()
  const selectedId = readerSelection?.id ?? null
  const setSelectedId = React.useCallback((id: string | null) => {
    setReaderSelection(id === null ? null : { id })
  }, [])
  const [selectedTaskId, setSelectedTaskId] = React.useState<string | null>(null)

  const [composeOpen, setComposeOpen] = React.useState(false)
  const closeBeforeNavigation = React.useRef<CloseBeforeNavigation>(null)
  const [composeDraft, setComposeDraft] = React.useState<ComposeDraft | undefined>()
  const composeGenerationRef = React.useRef(0)
  const composeOpenIntentRef = React.useRef<AbortController | null>(null)
  const composeGeneration = composeGenerationRef.current
  const [desktopSidebarCollapsed, setSidebarCollapsed] = React.useState(false)
  const [mailPanelLayout, setMailPanelLayout] = React.useState<Record<string, number>>()
  const [requestedFilter, setMailFilter] = React.useState<MailFilter>(
    () => savedNavigation?.mailFilter || "all"
  )
  const [selectedExternalAccountId, setSelectedExternalAccountId] = React.useState(
    () => savedNavigation?.selectedExternalAccountId || ""
  )
  const [expandedExternalAccountId, setExpandedExternalAccountId] = React.useState("")
  const [externalFolder, setExternalFolder] = React.useState(
    () => savedNavigation?.externalFolder || "INBOX"
  )
  const [language] = useLanguage()
  const [displayMode] = useDisplayMode()
  const isMobile = useIsMobile()
  const compactLayout = isMobile || displayMode === "compact"
  const sidebarCollapsed = !isMobile && desktopSidebarCollapsed

  // 邮件与发送任务共用一条同页历史记录。换到另一封时沿用原记录。
  const readerOpen = Boolean(taskView ? selectedTaskId : selectedId)
  const readerHistory = React.useRef<{ href: string; closing: boolean } | null>(null)
  const closeReader = React.useCallback(() => {
    setSelectedId(null)
    setSelectedTaskId(null)
  }, [setSelectedId])
  const openReaderHistory = React.useCallback(() => {
    if (readerHistory.current) return
    const state: { blueMailReader?: boolean; idx?: number } | null = window.history.state
    if (!state?.blueMailReader) {
      // 保持 React Router 的历史位置连续，供站内导航和写信保护使用。
      window.history.pushState({ ...state, idx: (state?.idx ?? 0) + 1, blueMailReader: true }, "")
    }
    readerHistory.current = { href: window.location.href, closing: false }
  }, [])
  const handleReaderPopState = React.useEffectEvent((event: PopStateEvent) => {
    const entry = readerHistory.current
    if (!entry || event.state?.blueMailReader) return
    readerHistory.current = null
    if (!entry.closing) closeReader()
    // history.back() 是异步的。期间打开了新正文时保留这次选择。
    else if (isMobile && readerOpen && window.location.href === entry.href) openReaderHistory()
  })

  React.useLayoutEffect(() => {
    const onPopState = (event: PopStateEvent) => handleReaderPopState(event)
    window.addEventListener("popstate", onPopState)
    return () => window.removeEventListener("popstate", onPopState)
  }, [])

  React.useLayoutEffect(() => {
    if (readerOpen) {
      if (isMobile) openReaderHistory()
      return
    }
    // 点返回、切换视图或轮询移除任务都退回原列表记录。
    const entry = readerHistory.current
    if (!entry || entry.closing) return
    if (!window.history.state?.blueMailReader) {
      readerHistory.current = null
      return
    }
    entry.closing = true
    window.history.back()
  }, [isMobile, readerOpen, openReaderHistory])

  const selectTask = React.useCallback(
    (id: string | null) => {
      if (id === null) closeReader()
      else setSelectedTaskId(id)
    },
    [closeReader]
  )
  // 保留当前邮箱、文件夹和筛选，重新搜索时从第一页开始。手机端沿用阅读器的返回路径。
  function searchSender(address: string) {
    focusSearch.current = !isMobile
    // 本地搜索限定 From，避免误中抄送或正文。直连 IMAP 及加前缀会超长的
    // 地址沿用原有全文搜索，避免搜索框截断地址后命中其他发件人。
    const from = "from:" + address
    setQuery(
      attachmentsStoredLocally && from.length <= MAX_SEARCH_QUERY_LENGTH ? from : address,
      true
    )
    setMessagePageIndex(0)
    setSelection({ ids: [] })
    if (selectedId) closeReader()
  }
  React.useLayoutEffect(() => {
    if (!focusSearch.current) return
    focusSearch.current = false
    searchInput.current?.focus({ preventScroll: true })
    searchInput.current?.select()
  })
  const [refreshing, setRefreshing] = React.useState(false)
  const [listAutoRefreshing, setListAutoRefreshing] = React.useState(false)
  const [bulkPending, setBulkPending] = React.useState(false)
  const [pendingConfirm, setPendingConfirm] = React.useState<PendingConfirm | null>(null)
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
  const [sendQueuePages, setSendQueuePages] = React.useState<{
    filterKey: string
    cursors: string[]
  } | null>(null)
  const [sendQueueAuditTarget, setSendQueueAuditTarget] = React.useState<{
    id: string
    source?: MailReaderSelection
    subject?: string
  } | null>(null)
  const sendQueueAuditFocus = React.useRef<{
    source: HTMLElement | null
    closing: boolean
  } | null>(null)
  function changeSendQueueAuditOpen(open: boolean) {
    if (open) return
    if (sendQueueAuditFocus.current) sendQueueAuditFocus.current.closing = true
    setSendQueueAuditTarget(null)
  }
  function restoreSendQueueAuditFocus(event: Event) {
    const request = sendQueueAuditFocus.current
    // 加载失败后的模块替换也会卸载 Dialog，只在用户明确关闭后交还焦点。
    if (!request?.closing) return
    event.preventDefault()
    sendQueueAuditFocus.current = null
    const source = request.source
    const target =
      source?.isConnected && !source.matches(":disabled") ? source : searchInput.current
    target?.focus({ preventScroll: true })
  }
  const sendQueueAuditId =
    sendQueueAuditTarget &&
    (!sendQueueAuditTarget.source || sendQueueAuditTarget.source === readerSelection)
      ? sendQueueAuditTarget.id
      : ""
  React.useEffect(() => {
    if (sendQueueAuditTarget?.source && sendQueueAuditTarget.source !== readerSelection)
      setSendQueueAuditTarget(null)
  }, [readerSelection, sendQueueAuditTarget])
  const [sendTaskModules, setSendTaskModules] = React.useState(() => createSendTaskModules())
  const { ScheduledSendView, SendQueueView, SendQueueAuditDialog } = sendTaskModules
  function retrySendTaskModules() {
    setSendTaskModules((current) => createSendTaskModules(current.attempt + 1))
  }
  const [mobileSidebarOpen, setMobileSidebarOpen] = React.useState(false)
  const [labelsCollapsed, setLabelsCollapsed] = React.useState(false)
  const [labelContextMenu, setLabelContextMenu] = React.useState<{
    label: MailLabel | null
    x: number
    y: number
  } | null>(null)
  const [labelRename, setLabelRename] = React.useState<{
    mailboxId: string
    label: MailLabel
    name: string
  } | null>(null)
  const [externalCollapsed, setExternalCollapsed] = React.useState(false)
  const [foldersCollapsed, setFoldersCollapsed] = React.useState(false)
  const [labelDialog, setLabelDialog] = React.useState<{ mailboxId: string } | null>(null)
  const [messageContextMenu, setMessageContextMenu] = React.useState<
    (MessageContextMenuState & { scope: object }) | null
  >(null)
  const [sidebarContextMenu, setSidebarContextMenu] =
    React.useState<SidebarContextMenuState | null>(null)
  const [folderDialog, setFolderDialog] = React.useState<{ mailboxId: string } | null>(null)
  const [folderRename, setFolderRename] = React.useState<{
    mailboxId: string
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
    kind: "folder" | "folder-group" | "label" | "label-group" | "external"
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
  // 同一次阅读中，手动标为未读后即使详情刷新也不能自动改回已读。
  const autoRead = React.useRef(new MailAutoRead())
  const mailNotifyStateRef = React.useRef<Record<string, MailNotificationState>>({})
  const mailAudioContextRef = React.useRef<AudioContext | null>(null)
  const user = me.data?.user
  const canAccessMail = hasPermission(user, "mail.access")
  const canReadMail = canAccessMail && hasPermission(user, "mail.messages.read")
  // 深链核对期间保留上次导航，但不把旧搜索词发往中间视图或目标邮箱。
  const resolvingMailLink = canReadMail && !!deepLinkMailboxId && !!deepLinkMessageId
  const canSendMail = hasPermission(user, "mail.messages.send")
  const canManageDrafts = hasPermission(user, "mail.messages.drafts")
  const canScheduleMail = hasPermission(user, "mail.messages.schedule")
  const canOrganizeMail = hasPermission(user, "mail.messages.organize")
  const canManageBlocked = hasPermission(user, "mail.blocked_senders.manage")
  const canManageLabels = hasPermission(user, "mail.labels.manage")
  const hasAttachmentPermission = hasPermission(user, "mail.attachments.download")
  const canManageSignatures = hasPermission(user, "mail.signatures.manage")
  const publicSettings = useQuery({
    queryKey: ["public-settings"],
    queryFn: authApi.publicSettings,
    staleTime: 5 * 60_000,
  })
  const externalImapEnabled = publicSettings.data?.externalImapEnabled ?? false

  const mailboxList = useQuery({
    queryKey: ["mailboxes", "mine"],
    queryFn: api.myMailboxes,
    enabled: canAccessMail,
    // 个人中心使用独立的自有邮箱目录。邮件页的缓存即使未过期也可能缺少新邮箱。
    refetchOnMount: (query) =>
      openingMailboxId && !query.state.data?.items.some((item) => item.id === openingMailboxId)
        ? "always"
        : true,
  })
  const externalMailAccounts = useQuery({
    queryKey: ["mail-external-accounts"],
    queryFn: api.externalMailAccounts,
    select: checkedExternalAccounts,
    enabled: canAccessMail && canReadMail && externalImapEnabled,
    staleTime: 60_000,
  })
  const externalAccountItems = React.useMemo(
    () =>
      publicSettings.isSuccess && externalImapEnabled && externalMailAccounts.isSuccess
        ? externalMailAccounts.data.items
        : [],
    [
      publicSettings.isSuccess,
      externalImapEnabled,
      externalMailAccounts.isSuccess,
      externalMailAccounts.data,
    ]
  )
  const selectedExternalAccount = externalAccountItems.find(
    (item) => item.id === selectedExternalAccountId
  )
  const externalScope = externalMailScope(selectedExternalAccount)
  const [readerExternalScope, setReaderExternalScope] = React.useState<string>()
  const externalFolderOptions = (accountId: string) => {
    const account = externalAccountItems.find((item) => item.id === accountId)
    return {
      queryKey: ["mail-external-folders", accountId, externalMailScope(account)],
      queryFn: () => api.externalFolders(accountId),
      enabled: canReadMail && !!account,
      staleTime: 60_000,
    }
  }
  // 手机展开另一个账号只预览目录。标题、归档权限和批量操作仍取阅读账号的目录。
  const externalFolders = useQuery(externalFolderOptions(selectedExternalAccountId))
  const previewId =
    expandedExternalAccountId === selectedExternalAccountId ? "" : expandedExternalAccountId
  const previewFolders = useQuery(externalFolderOptions(previewId))
  const sidebarFolders = previewId ? previewFolders : externalFolders
  const sidebarFolderError = sidebarFolders.error
  const sidebarFolderAccessLost =
    sidebarFolderError instanceof ApiError && [401, 403, 404].includes(sidebarFolderError.status)
  const sidebarFolderItems = sidebarFolderAccessLost ? undefined : sidebarFolders.data?.items
  const sidebarFolderStatus = sidebarFolders.isPaused
    ? uiText("网络连接已断开，联网后将继续加载文件夹。")
    : sidebarFolders.isError
      ? sidebarFolderItems?.length
        ? uiText("文件夹刷新失败，当前显示上次加载的目录。")
        : uiText("无法加载文件夹。")
      : undefined
  const externalMode = selectedExternalAccount?.storageMode
  const externalMessagesStoredLocally = externalMode === "local"
  const mailFilter =
    mailView === "external" ? externalMailFilter(requestedFilter, externalMode) : requestedFilter
  React.useEffect(() => {
    if (mailFilter !== requestedFilter) setMailFilter(mailFilter)
  }, [mailFilter, requestedFilter])
  // 外部导入件的整理动作只能落到该账号的镜像文件夹；后端按角色解析，账号没有
  // Archive 角色时（Gmail / QQ）「归档」必然 400。按远端文件夹快照里真实存在的
  // 角色决定菜单项，避免摆一排点了就报错的动作。
  const externalMirrorRoles = React.useMemo(
    () => externalRoleSet(externalFolders.data?.items),
    [externalFolders.data?.items]
  )
  const externalArchiveAvailable = mailView !== "external" || externalMirrorRoles.has("archive")
  const allMailboxesView = selectedMailboxId === ALL_MAILBOXES_ID
  const openingMailbox =
    !!openingMailboxId && openingMailboxId === selectedMailboxId && mailView !== "external"
  const selectedMailbox = React.useMemo(() => {
    if (allMailboxesView) return undefined
    const items = mailboxList.data?.items || []
    return (
      items.find((item) => item.id === selectedMailboxId) ?? (openingMailbox ? undefined : items[0])
    )
  }, [mailboxList.data?.items, selectedMailboxId, allMailboxesView, openingMailbox])
  const waitingForMailbox = openingMailbox && !selectedMailbox
  const activeMailboxId = selectedMailbox?.id || ""
  const shareScope = mailShareScope(selectedMailbox, user?.id)
  const shareSuffix = shareScope ? [shareScope] : []
  const selectedMailboxOwned =
    allMailboxesView || (!!selectedMailbox && selectedMailbox.access !== "read")
  const hasConcreteMailbox = !!selectedMailbox
  const sendableMailboxes = React.useMemo(
    () => (mailboxList.data?.items || []).filter((item) => item.access !== "read"),
    [mailboxList.data?.items]
  )
  // 聚合接口只返回当前用户的自有邮箱。归属发生变化时旧列表和搜索占位页
  // 不能再驱动删除、自动已读等操作，详情也必须按同一份目录复核。
  const aggregateMailboxes = React.useMemo(() => {
    if (!allMailboxesView) return
    const ids = new Set<string>()
    if (mailboxList.isSuccess && user?.id) {
      for (const box of sendableMailboxes) {
        if (box.userId === user.id && box.status === "active") ids.add(box.id)
      }
    }
    return { ids, scope: JSON.stringify([user?.id, ...ids]) }
  }, [allMailboxesView, mailboxList.isSuccess, sendableMailboxes, user?.id])
  const listScope = aggregateMailboxes?.scope ?? shareScope
  const localMailboxReady = aggregateMailboxes
    ? aggregateMailboxes.ids.size > 0
    : !!activeMailboxId && (selectedMailbox?.access !== "read" || mailboxList.isSuccess)
  const attachmentsStoredLocally = mailView !== "external" || externalMessagesStoredLocally
  // 外部账号独立于侧栏之前选中的共享邮箱。
  const shareAllowsFiles = mailView === "external" || sharedAttachmentsAllowed(selectedMailbox)
  const canDownloadAttachments = hasAttachmentPermission && shareAllowsFiles
  const canSendSelectedMailbox = canSendMail && hasConcreteMailbox && selectedMailboxOwned
  // 「全部邮件」下也能写邮件：发件邮箱在编辑器里从自有邮箱下拉选择。
  const canComposeMail =
    canSendSelectedMailbox || (canSendMail && allMailboxesView && sendableMailboxes.length > 0)
  const canManageSelectedDrafts =
    canManageDrafts &&
    selectedMailboxOwned &&
    (hasConcreteMailbox || (allMailboxesView && sendableMailboxes.length > 0))
  const canEditDrafts = mailView !== "external" && canManageSelectedDrafts
  const canScheduleSelectedMailbox =
    canScheduleMail &&
    selectedMailboxOwned &&
    (hasConcreteMailbox || (allMailboxesView && sendableMailboxes.length > 0))
  const canOrganizeSelectedMailbox = canOrganizeMail && selectedMailboxOwned
  // 「全部邮件」里的文件夹是聚合出来的虚拟条目，改名/删除/拖拽排序必须回到具体邮箱再做。
  const canEditFolders = canOrganizeSelectedMailbox && !allMailboxesView
  React.useEffect(() => {
    setFolderDialog((dialog) =>
      canEditFolders && dialog?.mailboxId === activeMailboxId ? dialog : null
    )
    setFolderRename((dialog) =>
      canEditFolders && dialog?.mailboxId === activeMailboxId ? dialog : null
    )
  }, [activeMailboxId, canEditFolders])
  // 远端直连模式的邮件 id 是远端 UID，本地整理接口（移动/删除/星标/批量/全部已读）
  // 在这里一律 handle 不了：要么 404，要么批量接口把 id 记进 missing 后仍回 200。
  // 所以整理类入口必须按「当前视图可整理」统一判断，不能只看权限。
  const canOrganizeCurrentView =
    canOrganizeSelectedMailbox && (mailView !== "external" || externalMessagesStoredLocally)
  // 直连账号有独立的星标接口，无需启用本地批量操作或已读同步。
  const canStarCurrentView =
    canOrganizeCurrentView ||
    (canOrganizeSelectedMailbox &&
      mailView === "external" &&
      externalMode === "remote" &&
      externalMailAccounts.isSuccess)
  // 远端直连 + 关闭「同步已读状态」时，服务端 mark-read 直接 400；打开邮件时不要
  // 再去撞一次，否则每点开一封未读信都弹「操作失败」。
  const readTarget = React.useMemo(() => {
    const target = mailReadTarget(mailView === "external", selectedExternalAccount)
    if (!target) return null
    if (!target.accountId) return { folderAccountId: target.folderAccountId }
    if (!externalScope) return null
    return {
      remote: { id: target.accountId, scope: externalScope },
      folderAccountId: target.folderAccountId,
    }
  }, [mailView, selectedExternalAccount, externalScope])
  const canManageSelectedLabels =
    canManageLabels &&
    !allMailboxesView &&
    selectedMailboxOwned &&
    (mailView !== "external" || externalMessagesStoredLocally)
  React.useEffect(() => {
    setLabelRename((dialog) =>
      canManageSelectedLabels && dialog?.mailboxId === activeMailboxId ? dialog : null
    )
    setLabelContextMenu(null)
    setLabelDialog((dialog) =>
      canManageSelectedLabels && dialog?.mailboxId === activeMailboxId ? dialog : null
    )
  }, [activeMailboxId, canManageSelectedLabels])
  const restrictedSharedMailbox =
    selectedMailbox?.access === "read" && selectedMailbox.shareScope === "custom"
  const hasMailboxes = (mailboxList.data?.items.length || 0) > 0
  const folders = useQuery({
    queryKey: ["folders", activeMailboxId, ...shareSuffix],
    queryFn: () => api.folders(activeMailboxId),
    enabled: !!activeMailboxId && canReadMail,
  })
  const labels = useQuery({
    queryKey: ["labels", activeMailboxId, ...shareSuffix],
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
  const navigationFoldersReady = allMailboxesView ? allFolders.isSuccess : folders.isSuccess
  const navigationLabelsReady = allMailboxesView ? allLabels.isSuccess : labels.isSuccess
  const directoryFolders = allMailboxesView ? allFolders.data?.items : folders.data?.items
  // 列表按名称查询，缺失的标准文件夹返回空页。侧栏和导航校验共用同一份目录，
  // 自定义共享范围只使用接口明确返回的文件夹。
  const navigationFolders = React.useMemo(
    () =>
      restrictedSharedMailbox ? directoryFolders || [] : withStandardFolders(directoryFolders),
    [directoryFolders, restrictedSharedMailbox]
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
      // 目录回退仍在 folder 视图，视图切换逻辑不会清理原正文。
      setSelectedId(null)
      setReaderAnchor(undefined)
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
    setSelectedId,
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
    // 切回本地时同步关闭阅读器。等 mailView 的 effect 再清空会先用远端 UID 查一次本地详情。
    setSelectedId(null)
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
    setSelectedId,
  ])
  const sharedSelectionReady =
    allMailboxesView ||
    !restrictedSharedMailbox ||
    mailView === "external" ||
    (mailView === "folder" &&
      folders.isSuccess &&
      folders.data.items.some((item) => item.name === folder)) ||
    (mailView === "label" &&
      labels.isSuccess &&
      labels.data.items.some((item) => item.id === selectedLabelId)) ||
    (mailView === "starred" && !!selectedMailbox?.shareIncludesStarred)
  const mailStats = useQuery({
    queryKey: ["mail-stats", activeMailboxId],
    queryFn: () => api.mailStatsSummary(activeMailboxId),
    enabled: !!activeMailboxId && selectedMailboxOwned && hasPermission(user, "mail.stats.view"),
  })
  const scheduledEnabled =
    !resolvingMailLink && !!activeMailboxId && canAccessMail && canScheduleSelectedMailbox
  // 保持 select 引用稳定，避免侧栏、选中行等更新时再次遍历全部任务和收件人。
  const selectScheduled = React.useCallback(
    (page: ListResponse<ScheduledSend>) => checkedScheduledSends(page, activeMailboxId),
    [activeMailboxId]
  )
  const scheduledKey = ["scheduled-sends", activeMailboxId] as const
  const scheduledSends = useQuery({
    queryKey: scheduledKey,
    queryFn: () => api.scheduledSends(activeMailboxId),
    select: selectScheduled,
    enabled: scheduledEnabled,
    refetchInterval: () => (mailView === "scheduled" && !document.hidden ? 30000 : false),
  })
  // 时间线按队列 ID 查询，聚合视图也能查看自有邮箱的单封投递事件。
  const canViewAudit =
    canAccessMail && canReadMail && selectedMailboxOwned && mailView !== "external"
  const canViewSendQueue = canReadMail && selectedMailboxOwned && !allMailboxesView
  // 高级筛选的文本框输入防抖，顶部搜索框复用全局 query（同样防抖 300ms）。
  const sendQueueMessageIdFilter = useDebouncedValue(sendQueueMessageId, 300)
  const sendQueueRecipientFilter = useDebouncedValue(sendQueueRecipient, 300)
  // 缓存键和请求共用筛选参数，避免高级筛选只切换缓存却没传给服务端。
  const sendQueueFilters = React.useMemo(
    () => ({
      mailboxId: activeMailboxId,
      status: sendQueueStatus,
      q: debouncedQuery.trim(),
      messageId: sendQueueMessageIdFilter.trim(),
      recipient: sendQueueRecipientFilter.trim(),
      from: datetimeLocalToISO(sendQueueFrom),
      to: datetimeLocalToISO(sendQueueTo),
      limit: sendQueuePageSize,
    }),
    [
      activeMailboxId,
      sendQueueStatus,
      debouncedQuery,
      sendQueueMessageIdFilter,
      sendQueueRecipientFilter,
      sendQueueFrom,
      sendQueueTo,
      sendQueuePageSize,
    ]
  )
  const sendQueueFilterKey = JSON.stringify(sendQueueFilters)
  // 筛选变化的第一帧就丢弃旧游标，不能等 effect 再发第二次首页查询。
  const sendQueueCursors = React.useMemo(
    () => (sendQueuePages?.filterKey === sendQueueFilterKey ? sendQueuePages.cursors : []),
    [sendQueuePages, sendQueueFilterKey]
  )
  const sendQueuePageIndex = sendQueueCursors.length
  // 侧栏只读整个邮箱的 activeCount，不应把收件箱的每个关键词送去查投递队列。
  const sendQueueRequest = React.useMemo(
    () =>
      mailView === "sendQueue"
        ? { ...sendQueueFilters, cursor: sendQueueCursors.at(-1) || "" }
        : { mailboxId: activeMailboxId, limit: 1 },
    [mailView, sendQueueFilters, sendQueueCursors, activeMailboxId]
  )
  // 队列输入框即时更新，但三个文本条件都延迟请求。期间不能让旧任务继续
  // 接收重试、取消或全选操作，切回前台也不能用旧参数刷新。
  const queueSearchPending =
    mailView === "sendQueue" &&
    (search.getListInput() === undefined ||
      sendQueueMessageId.trim() !== sendQueueFilters.messageId ||
      sendQueueRecipient.trim() !== sendQueueFilters.recipient)
  // 防抖期间仍可阅读已提交条件下的当前任务，但暂停查询和写操作。
  const queueReadable = !resolvingMailLink && !!activeMailboxId && canViewSendQueue
  const queueEnabled = queueReadable && !queueSearchPending
  const selectQueue = React.useCallback(
    (page: Awaited<ReturnType<typeof api.sendQueue>>) =>
      checkedSendQueue(page, activeMailboxId, sendQueueCursors),
    [activeMailboxId, sendQueueCursors]
  )
  const sendQueueKey = React.useMemo(
    () => ["send-queue", sendQueueRequest] as const,
    [sendQueueRequest]
  )
  const sendQueue = useQuery({
    queryKey: sendQueueKey,
    queryFn: ({ signal }) => api.sendQueue(sendQueueRequest, { signal }),
    select: selectQueue,
    enabled: queueEnabled,
    refetchInterval: () => (mailView === "sendQueue" && !document.hidden ? 15000 : false),
  })
  // 全局关掉了 refetchOnWindowFocus，切回前台时给停掉的轮询补刷一次。
  // 手动 refetch 不检查 enabled，恢复旧视图时也必须先确认当前邮箱和权限。
  const refreshTasks =
    mailView === "scheduled" && scheduledEnabled
      ? scheduledSends.refetch
      : mailView === "sendQueue" && queueEnabled
        ? sendQueue.refetch
        : undefined
  React.useEffect(() => {
    if (!refreshTasks) return
    const onVisible = () => {
      if (!document.hidden) void refreshTasks()
    }
    document.addEventListener("visibilitychange", onVisible)
    return () => document.removeEventListener("visibilitychange", onVisible)
  }, [refreshTasks])

  const advanceSendQueueCursor = (nextCursor: string) => {
    setSendQueuePages({ filterKey: sendQueueFilterKey, cursors: [...sendQueueCursors, nextCursor] })
  }
  const previousSendQueuePage = () => {
    setSendQueuePages({ filterKey: sendQueueFilterKey, cursors: sendQueueCursors.slice(0, -1) })
  }
  const sendQueueAudit = useQuery({
    queryKey: ["send-queue-audit", sendQueueAuditId],
    queryFn: () => api.sendQueueAudit(sendQueueAuditId),
    enabled: !!sendQueueAuditId && canViewAudit,
  })
  const mailRefreshInterval = publicSettings.data?.mailAutoRefresh
    ? // 下限 5 秒；上限 1 小时，防止超过定时器上限（2^31-1ms）后退化成约 1ms 的轮询风暴。
      Math.min(Math.max(publicSettings.data.mailRefreshMs || 30000, 5000), 3_600_000)
    : false
  // 只有「未筛选的纯收件箱」才能直接拿列表首屏做新邮件通知源。
  // 带筛选（星标/有附件）时列表里没有新到邮件，必须回退到不带筛选的探针，
  // 否则筛选期间的新邮件不会触发声音/toast/系统通知。
  const isPlainInboxView =
    mailView === "folder" && folder === "Inbox" && debouncedQuery === "" && mailFilter === "all"
  React.useEffect(() => {
    // 首屏 publicSettings 还没回来时 externalImapEnabled 默认 false，不能借此
    // 把刚从 localStorage 恢复的外部邮箱视图清掉。
    if (!publicSettings.isSuccess || externalImapEnabled) return
    setSelectedExternalAccountId("")
    setExpandedExternalAccountId("")
    setExternalFolder("INBOX")
    if (mailView === "external") {
      setSelectedId(null)
      setMailView("folder")
      setFolder("Inbox")
    }
  }, [externalImapEnabled, mailView, publicSettings.isSuccess, setSelectedId])
  React.useEffect(() => {
    setExpandedExternalAccountId((current) =>
      externalMailAccounts.data?.items.some((account) => account.id === current) ? current : ""
    )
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
    setSelectedId,
  ])
  const inboxProbeEnabled = shouldProbeInboxNotifications(
    activeMailboxId,
    canReadMail,
    isPlainInboxView,
    mailRefreshInterval,
    !resolvingMailLink &&
      localMailboxReady &&
      (!restrictedSharedMailbox ||
        (folders.isSuccess && folders.data.items.some((item) => item.name === "Inbox")))
  )
  const inboxProbe = useQuery({
    queryKey: ["mail-notifications", activeMailboxId, ...shareSuffix],
    queryFn: async () =>
      checkedMailPage(await api.messages("Inbox", "", "", activeMailboxId), "", activeMailboxId),
    enabled: inboxProbeEnabled,
    refetchInterval: mailRefreshInterval,
  })
  const messageScopeMailboxId = allMailboxesView ? ALL_MAILBOXES_ID : activeMailboxId
  // 星标和标签请求不带上次浏览的文件夹，文件夹请求也不带标签。
  // 查询、缓存和占位数据使用同一组有效参数，保留侧栏的导航状态。
  const listFolder = mailView === "folder" ? folder : ""
  const listLabelId = mailView === "label" ? selectedLabelId : ""
  const localList = React.useMemo(() => {
    const queryKey = [
      "messages",
      messageScopeMailboxId,
      mailView,
      listFolder,
      listLabelId,
      debouncedQuery,
      messagePageSize,
      mailFilter,
      ...(listScope ? [listScope] : []),
    ]
    const loadPage = (cursor: string, signal: AbortSignal) => {
      if (allMailboxesView) {
        if (mailView === "starred")
          return api.allStarredMessages(debouncedQuery, cursor, messagePageSize, mailFilter, signal)
        if (mailView === "label") {
          const labelName = listLabelId.startsWith("all:") ? listLabelId.slice(4) : ""
          return api.allLabelMessages(
            labelName,
            debouncedQuery,
            cursor,
            messagePageSize,
            mailFilter,
            signal
          )
        }
        return api.allMessages(
          listFolder,
          debouncedQuery,
          cursor,
          messagePageSize,
          mailFilter,
          signal
        )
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
          listLabelId,
          debouncedQuery,
          cursor,
          activeMailboxId,
          messagePageSize,
          mailFilter,
          signal
        )
      return api.messages(
        listFolder,
        debouncedQuery,
        cursor,
        activeMailboxId,
        messagePageSize,
        mailFilter,
        signal
      )
    }
    return { queryKey, ...checkedMailPages(loadPage, aggregateMailboxes?.ids ?? activeMailboxId) }
  }, [
    activeMailboxId,
    aggregateMailboxes,
    allMailboxesView,
    debouncedQuery,
    listFolder,
    mailFilter,
    mailView,
    messagePageSize,
    messageScopeMailboxId,
    listScope,
    listLabelId,
  ])
  const localListEnabled =
    !resolvingMailLink &&
    localMailboxReady &&
    canReadMail &&
    sharedSelectionReady &&
    mailView !== "scheduled" &&
    mailView !== "sendQueue" &&
    mailView !== "external" &&
    (mailView !== "label" || !!listLabelId)
  const listMeta = React.useMemo(() => ({ mailPageIndex: messagePageIndex }), [messagePageIndex])
  const messages = useInfiniteQuery({
    meta: listMeta,
    queryKey: localList.queryKey,
    select: localList.select,
    structuralSharing: mailPageSharing(qc, localList.queryKey),
    queryFn: ({ pageParam, signal }) => localList.loadPage(pageParam, signal),
    initialPageParam: "",
    // 换关键词时先把上一份结果留着，避免整张列表塌成骨架屏；
    // 但换邮箱/文件夹/标签时必须丢掉旧数据，否则新标题下面挂着旧文件夹的邮件。
    placeholderData: (previous, previousQuery) =>
      mailSearchPlaceholder(previous, previousQuery, localList.queryKey),
    getNextPageParam: localList.nextPageParam,
    enabled: localListEnabled,
  })
  const externalList = React.useMemo(() => {
    const queryKey = [
      "external-messages",
      selectedExternalAccountId,
      externalFolder,
      debouncedQuery,
      messagePageSize,
      mailFilter,
      externalMode,
      externalScope,
    ]
    const loadPage = (cursor: string, signal: AbortSignal) =>
      api.externalMessages(
        selectedExternalAccountId,
        externalFolder,
        cursor,
        debouncedQuery,
        messagePageSize,
        mailFilter,
        signal
      )
    return {
      queryKey,
      ...checkedMailPages(loadPage, selectedExternalAccount?.mailboxId, selectedExternalAccountId),
    }
  }, [
    debouncedQuery,
    externalFolder,
    externalMode,
    externalScope,
    mailFilter,
    messagePageSize,
    selectedExternalAccount?.mailboxId,
    selectedExternalAccountId,
  ])
  const externalListEnabled =
    !resolvingMailLink && !!selectedExternalAccount && canReadMail && mailView === "external"
  const externalMessages = useInfiniteQuery({
    meta: listMeta,
    queryKey: externalList.queryKey,
    select: externalList.select,
    structuralSharing: mailPageSharing(qc, externalList.queryKey),
    queryFn: ({ pageParam, signal }) => externalList.loadPage(pageParam, signal),
    initialPageParam: "",
    getNextPageParam: externalList.nextPageParam,
    enabled: externalListEnabled,
  })
  // 只跟踪正在展示的目录；外部列表不随后台本地目录的变化复位。
  const messageListViewScope = JSON.stringify(
    mailView === "external"
      ? [
          mailView,
          selectedExternalAccountId,
          externalMode,
          externalScope,
          externalFolder,
          mailFilter,
          messagePageSize,
        ]
      : [
          mailView,
          selectedMailboxId,
          activeMailboxId,
          listScope,
          listFolder,
          listLabelId,
          mailFilter,
          messagePageSize,
        ]
  )
  // 显示模式只影响布局，跨标签页同步偏好时保留同一列表的页码和勾选。
  React.useEffect(() => {
    setMessagePageIndex(0)
    setSelection((current) => (current.ids.length || current.anchor ? { ids: [] } : current))
  }, [messageListViewScope, setMessagePageIndex, setSelection])
  const readerQueryKey = mailDetailKey(
    selectedId,
    mailView,
    selectedExternalAccountId,
    selectedMailbox,
    user?.id,
    externalScope,
    externalMode
  )
  // 暂时无法核对账号时保留阅读位置，确认已换连接后才关闭旧正文。
  React.useEffect(() => {
    if (mailView === "external" && externalScope && readerExternalScope !== externalScope)
      setSelectedId(null)
  }, [mailView, externalScope, readerExternalScope, setSelectedId])
  const readerEnabled =
    !resolvingMailLink &&
    !!selectedId &&
    canReadMail &&
    (mailView === "external"
      ? externalListEnabled && readerExternalScope === externalScope
      : localMailboxReady && sharedSelectionReady)
  // 正文和校验范围都未变时复用结果。切换归属或收紧附件授权必须立即重新校验。
  const readerMailboxId =
    mailView === "external" ? selectedExternalAccount?.mailboxId : activeMailboxId
  const readerAccountId = mailView === "external" ? selectedExternalAccountId : undefined
  const readerMailboxes = mailView === "external" ? undefined : aggregateMailboxes?.ids
  const selectDetail = React.useCallback(
    (message: MailMessage) => {
      if (
        (readerMailboxes && !readerMailboxes.has(message?.mailboxId ?? "")) ||
        !matchesMailDetail(message, {
          id: selectedId || "",
          mailboxId: readerMailboxId,
          externalAccountId: readerAccountId,
        })
      ) {
        throw new Error(uiText("邮件与当前邮箱不匹配，请重新打开。"))
      }
      if (!validMailRow(message)) throw new ApiError(0, "响应内容格式错误")
      if (!shareAllowsFiles && message.attachments?.length) return { ...message, attachments: [] }
      return message
    },
    [readerMailboxes, readerMailboxId, readerAccountId, selectedId, shareAllowsFiles]
  )
  const detail = useQuery<MailMessage>({
    queryKey: readerQueryKey,
    select: selectDetail,
    // 透传 signal 以中止后台刷新。首载保留，写操作成功时再校正迟到的详情。
    queryFn: ({ signal }) =>
      mailView === "external"
        ? api.externalMessage(selectedExternalAccountId, selectedId!, signal)
        : api.message(selectedId!, { markRead: false, signal }),
    enabled: readerEnabled,
  })
  // 被禁用或刷新失败的查询仍可能带旧缓存，不再据此展示通知内容。
  const notificationItems = isPlainInboxView
    ? readableMailData(localListEnabled && !messages.isPlaceholderData, messages)?.pages[0]?.items
    : readableMailData(inboxProbeEnabled, inboxProbe)?.items
  const autoRefreshing = Boolean(
    publicSettings.data?.mailAutoRefresh && (listAutoRefreshing || inboxProbe.isRefetching)
  )
  // 串行队列中的旧意图可能在账号重配后才轮到发送。发送前重新读取目录，
  // 也不能用已经撤销的已读同步权限发请求。
  function checkRemoteTarget(target: RemoteMailTarget, read = false) {
    const settings = qc.getQueryState<{ externalImapEnabled?: boolean }>(["public-settings"])
    const state = qc.getQueryState<ListResponse<ExternalImapAccount>>(["mail-external-accounts"])
    const account =
      settings?.status === "success" &&
      settings.data?.externalImapEnabled &&
      state?.status === "success" &&
      state.data
        ? checkedExternalAccounts(state.data).items.find((item) => item.id === target.id)
        : undefined
    if (!account || externalMailScope(account) !== target.scope || (read && !account.syncReadState))
      throw new Error(uiText("邮件与当前邮箱不匹配，请重新打开。"))
  }
  type MessageFlagWrite = {
    session: typeof revisions
    id: string
    field: "isRead" | "isStarred"
    value: boolean
    mailboxId?: string
    remote?: RemoteMailTarget
    folderAccountId?: string
  }
  function beginMessageFlag({
    session,
    id,
    field,
    value,
    mailboxId,
    remote,
    folderAccountId,
  }: MessageFlagWrite) {
    if (!session.active) return
    const key = mailMessageKey(id, remote)
    const flag = session.beginFlag(
      key + ":" + field,
      () => cachedMailMessage(qc, id, remote)?.[field],
      value
    )
    if (field === "isRead" && !value) autoRead.current.suppress(key)
    // cancelQueries 同步中止并恢复缓存。等待各自的清理 Promise 会让后一次
    // onMutate 先结束，写操作反而按相反顺序入队。
    void cancelMailRefreshes(qc, id, remote)
    const rollback = flag.isCurrent()
      ? applyOptimisticMailFlag(qc, id, field, value, flag.snapshots, remote)
      : undefined
    return { id, field, value, mailboxId, remote, folderAccountId, flag, rollback }
  }
  async function settleMessageFlag(
    context: ReturnType<typeof beginMessageFlag> | undefined,
    error: unknown
  ) {
    if (!context) return
    const { id, field, value, mailboxId, remote, flag } = context
    const result = flag.settle(error === null ? value : undefined)
    if (!result) return
    if (error !== null) {
      if (!result.confirmed) context.rollback?.()
      toast({ title: uiText("操作失败"), description: errorMessage(error) })
    }
    // 末次失败也可能有更早的成功写入，仍需按已确认的值校正迟到的详情和筛选总数。
    if (!result.confirmed || result.value === undefined) {
      flag.release()
      return
    }
    try {
      if (field === "isRead") {
        await confirmMailRead(
          qc,
          id,
          result.value,
          flag.isCurrent,
          remote,
          context.folderAccountId,
          mailboxId
        )
      } else {
        await confirmMailStar(qc, id, result.value, flag.isCurrent, remote, mailboxId)
      }
    } finally {
      flag.release()
    }
  }
  // 队列实例随点击提交。即使离线重试期间组件换了会话，也保留原来的身份检查。
  const { mutate: writeFlag } = useMutation({
    mutationFn: ({ session, id, field, value, remote }: MessageFlagWrite) =>
      session.run(mailMessageKey(id, remote) + ":" + field, async () => {
        if (remote) checkRemoteTarget(remote, field === "isRead")
        if (field === "isRead") {
          const receipt = remote
            ? await api.markExternalRead(remote.id, id, value)
            : await api.markRead(id, value)
          requireMailMutationReceipt(receipt, "read", value)
        } else {
          const receipt = remote
            ? await api.externalStar(remote.id, id, value)
            : await api.star(id, value)
          requireMailMutationReceipt(receipt, "starred", value)
        }
      }),
    onMutate: beginMessageFlag,
    onSettled: (_, error, _variables, context) => settleMessageFlag(context, error),
  })
  const toggleStar = (message: MailMessage) => {
    if (!canStarCurrentView) return
    let remote: RemoteMailTarget | undefined
    if (mailView === "external" && !externalMessagesStoredLocally) {
      if (
        !externalScope ||
        !selectedExternalAccountId ||
        message.externalAccountId !== selectedExternalAccountId ||
        message.mailboxId !== selectedExternalAccount?.mailboxId
      )
        return
      remote = { id: selectedExternalAccountId, scope: externalScope }
    }
    const key = mailMessageKey(message.id, remote) + ":isStarred"
    writeFlag({
      session: revisions,
      id: message.id,
      mailboxId: message.mailboxId,
      field: "isStarred",
      value: revisions.toggleFlag(key, message.isStarred),
      remote,
    })
  }
  const deleteExternalAccount = useMutation({
    ...confirmedWrite,
    mutationFn: async (id: string) => {
      requireMailMutationReceipt(await api.deleteExternalImapAccount(id))
    },
    onSuccess: (_data, id) => {
      setPendingConfirm(null)
      if (mailView === "external" && selectedExternalAccountId === id) {
        setSelectedExternalAccountId("")
        setExternalFolder("INBOX")
        setMailView("folder")
        setFolder("Inbox")
        setSelectedId(null)
      }
      setExpandedExternalAccountId((current) => (current === id ? "" : current))
      removeCachedExternalAccount(qc, id)
      toast({ title: uiText("外部邮箱已删除") })
    },
    // 服务端先清理本地映射，再删除账号。回执不确定时也重新核对账号和目录。
    onSettled: (_, error, id) =>
      invalidateMailQueries(
        qc,
        (key) =>
          key[0] === "mail-external-accounts" ||
          key[0] === "external-imap-accounts" ||
          key[0] === "folders" ||
          key[0] === "folders-all" ||
          (!!error &&
            (matchesMailAccount(key, id) || (key[0] === "mail-external-folders" && key[1] === id)))
      ),
    onError: (error) =>
      toast({ title: uiText("删除外部邮箱失败"), description: errorMessage(error) }),
  })

  function toggleRead(message: MailMessage) {
    if (!canOrganizeSelectedMailbox || !readTarget) return
    const key = mailMessageKey(message.id, readTarget.remote) + ":isRead"
    writeFlag({
      session: revisions,
      id: message.id,
      mailboxId: message.mailboxId,
      field: "isRead",
      value: revisions.toggleFlag(key, message.isRead),

      ...readTarget,
    })
  }
  // 使用已核对的邮件归属。等待写入时侧栏可能已切换到另一个邮箱。
  type LabelTarget = Pick<MailMessage, "id" | "mailboxId">
  const addLabel = useMutation({
    mutationFn: async ({ id, label }: LabelTarget & { label: MailLabel }) => {
      const receipt = await api.addLabel(id, { name: label.name, color: label.color })
      requireMailLabelReceipt(receipt, label.id, true, label.mailboxId)
    },
    onMutate: async ({ id, label }) => {
      await cancelMailRefreshes(qc, id)
      return { rollback: addCachedMailLabel(qc, id, label) }
    },
    onError: (error, _vars, context) => {
      context?.rollback?.()
      toast({ title: uiText("添加标签失败"), description: errorMessage(error) })
    },
    onSettled: (_, _error, { id, mailboxId }) =>
      refreshMailLabels(qc, { messageId: id, mailboxId }),
  })
  const removeLabel = useMutation({
    mutationFn: async ({ id, labelId }: LabelTarget & { labelId: string }) => {
      requireMailLabelReceipt(await api.removeLabel(id, labelId), labelId, false)
    },
    onMutate: async ({ id, labelId }) => {
      await cancelMailRefreshes(qc, id)
      return { rollback: removeCachedMailLabel(qc, labelId, id) }
    },
    onError: (error, _vars, context) => {
      context?.rollback?.()
      toast({ title: uiText("移除标签失败"), description: errorMessage(error) })
    },
    onSettled: (_, _error, { id, mailboxId }) =>
      refreshMailLabels(qc, { messageId: id, mailboxId }),
  })
  const addMessageLabel = addLabel.mutate
  const removeMessageLabel = removeLabel.mutate
  const onAddReaderLabel = React.useCallback(
    ({ id, mailboxId }: MailMessage, label: MailLabel) => addMessageLabel({ id, mailboxId, label }),
    [addMessageLabel]
  )
  const onRemoveReaderLabel = React.useCallback(
    ({ id, mailboxId }: MailMessage, labelId: string) =>
      removeMessageLabel({ id, mailboxId, labelId }),
    [removeMessageLabel]
  )
  const createLabel = useMutation({
    mutationFn: async ({
      dialog,
      name,
    }: {
      dialog: NonNullable<typeof labelDialog>
      name: string
    }) => {
      const { mailboxId } = dialog
      confirmMailLabel(qc, mailboxId, await api.createLabel({ mailboxId, name }))
    },
    onSuccess: (_, { dialog }) =>
      setLabelDialog((current) => (current === dialog ? null : current)),
    onError: (error) => {
      toast({ title: uiText("创建标签失败"), description: errorMessage(error) })
    },
    onSettled: (_, _error, { dialog }) =>
      refreshMailLabels(qc, { mailboxId: dialog.mailboxId, sidebarOnly: true }),
  })
  const reorderLabels = useMutation({
    mutationFn: async (input: { mailboxId: string; labelIds: string[] }) => {
      requireMailMutationReceipt(await api.reorderLabels(input))
    },
    onMutate: async ({ mailboxId, labelIds }) => {
      const key = ["labels", mailboxId] as const
      await qc.cancelQueries({ queryKey: key })
      return patchMailSidebar<MailLabel>(
        qc,
        key,
        (items) => reorderMailLabels(items, labelIds),
        rollbackMailLabelOrder
      )
    },
    onError: (error, _input, rollback) => {
      rollback?.()
      toast({ title: uiText("标签排序失败"), description: errorMessage(error) })
    },
    onSettled: (_, _error, { mailboxId }, rollback) => {
      rollback?.dispose?.()
      return refreshMailLabels(qc, { mailboxId, sidebarOnly: true })
    },
  })
  const updateLabel = useMutation({
    mutationFn: async (dialog: NonNullable<typeof labelRename>) => {
      const { mailboxId, label, name } = dialog
      const saved = await api.updateLabel(label.id, { mailboxId, name: name.trim() })
      confirmMailLabel(qc, mailboxId, saved, label.id)
    },
    onSuccess: (_, submitted) => {
      setLabelRename((current) => (current === submitted ? null : current))
      toast({ title: uiText("标签已重命名") })
    },
    onError: (error) =>
      toast({ title: uiText("重命名标签失败"), description: errorMessage(error) }),
    onSettled: (_, _error, { mailboxId }) => refreshMailLabels(qc, { mailboxId }),
  })
  const deleteLabel = useMutation({
    ...confirmedWrite,
    mutationFn: async ({ id, mailboxId }: { id: string; mailboxId: string }) => {
      requireMailLabelReceipt(await api.deleteLabel(id, mailboxId), id, false, mailboxId)
    },
    onMutate: async ({ id }) => {
      await cancelMailRefreshes(qc)
      return { rollbackMessages: removeCachedMailLabel(qc, id) }
    },
    onSuccess: (_data, { id, mailboxId }) => {
      // 导航会自动离开消失的标签。等删除确认后再从侧栏移除，失败时保留阅读位置。
      confirmMailSidebar<MailLabel>(qc, ["labels", mailboxId], (items) =>
        items.filter((label) => label.id !== id)
      )
      setPendingConfirm(null)
      if (activeMailboxId === mailboxId && mailView === "label" && selectedLabelId === id) {
        setMailView("folder")
        setFolder("Inbox")
        setSelectedLabelId("")
        setSelectedId(null)
      }
    },
    onError: (error, _id, context) => {
      setPendingConfirm(null)
      context?.rollbackMessages?.()
      toast({ title: uiText("删除标签失败"), description: errorMessage(error) })
    },
    onSettled: (_, _error, { mailboxId }) => refreshMailLabels(qc, { mailboxId }),
  })
  async function finishMessageRemoval(
    target: MailIdentity,
    reader: MailReaderSelection | null | undefined,
    permanent = false
  ) {
    const { id } = target
    setReaderSelection((current) => (current === reader && current?.id === id ? null : current))
    // 等待回执时用户可能已重新打开同一封信。保留活跃查询，让刷新校正文件夹和操作按钮。
    qc.removeQueries({
      queryKey: [MESSAGE_DETAIL_QUERY_KEY, id],
      type: "inactive",
      predicate: ({ queryKey }) => matchesMailAccount(queryKey),
    })
    await refreshRemovedMail(qc, target, permanent)
  }
  const del = useMutation({
    ...confirmedWrite,
    mutationFn: async ({
      id,
      permanent,
      externalAccountId,
    }: MailIdentity & { permanent: boolean }) => {
      const result = permanent
        ? await api.delete(id)
        : await api.move(id, "Trash", externalAccountId)
      if (result?.ok !== true) throw new Error("无法确认删除结果，请检查邮件所在文件夹。")
    },
    onMutate: () => readerSelection,
    onSuccess: async (_, target, reader) => {
      await finishMessageRemoval(target, reader, target.permanent)
      toast({ title: uiText("已删除") })
    },
    onError: async (error, target) => {
      await refreshRemovedMail(qc, target, target.permanent)
      toast({ title: uiText("请核对邮件位置后再删除"), description: errorMessage(error) })
    },
    // 超时前可能已移入回收站。沿用旧确认重试会变成永久删除。
    onSettled: () => setPendingConfirm(null),
  })
  const move = useMutation({
    mutationFn: async ({ id, folder, externalAccountId }: MailIdentity & { folder: string }) => {
      requireMailMutationReceipt(await api.move(id, folder, externalAccountId))
    },
    onMutate: () => readerSelection,
    onSuccess: async (_, target, reader) => {
      await finishMessageRemoval(target, reader)
      toast({ title: uiText("已移动") })
    },
    onError: async (error, target) => {
      await refreshRemovedMail(qc, target)
      toast({ title: uiText("移动失败"), description: errorMessage(error) })
    },
  })
  const createFolder = useMutation({
    mutationFn: async ({
      dialog,
      name,
    }: {
      dialog: NonNullable<typeof folderDialog>
      name: string
    }) => {
      const created = await api.createFolder({ mailboxId: dialog.mailboxId, name })
      return confirmMailFolder(qc, dialog.mailboxId, created)
    },
    onSuccess: (created, { dialog }) => {
      if (folderDialog === dialog && activeMailboxId === dialog.mailboxId && canEditFolders) {
        setFolderDialog(null)
        openFolder(created.name)
      }
      toast({ title: uiText("文件夹已创建") })
    },
    onSettled: (_, _error, { dialog }) =>
      invalidateMailQueries(
        qc,
        (key) => key[0] === "folders-all" || (key[0] === "folders" && key[1] === dialog.mailboxId)
      ),
    onError: (error) =>
      toast({
        title: uiText("创建文件夹失败"),
        description: errorMessage(error),
      }),
  })
  const renameFolder = useMutation({
    mutationFn: async ({
      dialog,
      name,
    }: {
      dialog: NonNullable<typeof folderRename>
      name: string
    }) => {
      const { item, mailboxId } = dialog
      const renamed = await api.renameFolder(item.folderId, name, mailboxId)
      return confirmMailFolder(qc, mailboxId, renamed, item.folderId)
    },
    onSuccess: (renamed, { dialog }) => {
      setFolderRename((current) => (current === dialog ? null : current))
      if (
        activeMailboxId === dialog.mailboxId &&
        mailView === "folder" &&
        folder === dialog.item.folderName
      ) {
        setFolder(renamed.name)
      }
      toast({ title: uiText("文件夹已重命名") })
    },
    onSettled: () => refreshSyncedMail(qc),
    onError: (error) =>
      toast({
        title: uiText("重命名文件夹失败"),
        description: errorMessage(error),
      }),
  })
  const reorderFolders = useMutation({
    mutationFn: ({
      mailboxId,
      items,
    }: {
      mailboxId: string
      items: { id: string; sortOrder: number }[]
    }) =>
      api.reorderFolders({
        mailboxId,
        folderIds: items.map((item) => item.id),
        folders: items,
      }),
    onMutate: async ({ mailboxId, items }) => {
      const key = ["folders", mailboxId] as const
      await qc.cancelQueries({ queryKey: key })
      return patchMailSidebar<MailFolder>(qc, key, (folders) => {
        const order = new Map(items.map((item) => [item.id, item.sortOrder]))
        return folders
          .map((item) =>
            order.has(item.id) ? { ...item, sortOrder: order.get(item.id) ?? item.sortOrder } : item
          )
          .sort(compareMailFolders)
      })
    },
    onError: (error, _input, rollback) => {
      rollback?.()
      toast({
        title: uiText("文件夹排序失败"),
        description: errorMessage(error),
      })
    },
    onSettled: (_, _error, { mailboxId }) =>
      qc.invalidateQueries({ queryKey: ["folders", mailboxId] }),
  })
  const reorderExternalAccounts = useMutation({
    mutationFn: async (accountIds: string[]) => {
      requireExternalOrderReceipt(await api.setExternalAccountOrder(accountIds), accountIds)
    },
    onMutate: async (accountIds) => {
      const key = ["mail-external-accounts"] as const
      await qc.cancelQueries({ queryKey: key, exact: true })
      return patchMailSidebar<ExternalImapAccount>(qc, key, (items) => {
        const remaining = new Map(items.map((item) => [item.id, item]))
        const ordered: ExternalImapAccount[] = []
        for (const id of accountIds) {
          const item = remaining.get(id)
          if (item) ordered.push(item)
          remaining.delete(id)
        }
        return [...ordered, ...remaining.values()]
      })
    },
    onError: (error, _ids, rollback) => {
      rollback?.()
      toast({ title: uiText("外部邮箱排序失败"), description: errorMessage(error) })
    },
    onSettled: () => qc.invalidateQueries({ queryKey: ["mail-external-accounts"] }),
  })
  const deleteFolder = useMutation({
    ...confirmedWrite,
    mutationFn: async ({
      item,
      mailboxId,
    }: {
      item: Extract<MailMenuItem, { type: "folder" }>
      mailboxId: string
    }) => {
      const result = await api.deleteFolder(item.folderId, mailboxId)
      requireMailMutationReceipt(result)
      return result
    },
    // 409/500 前可能已经把部分邮件移回收件箱，失败时同样要校正列表、正文和计数。
    onSettled: () => refreshSyncedMail(qc),
    onSuccess: (result, { item, mailboxId }) => {
      confirmMailSidebar<MailFolder>(qc, ["folders", mailboxId], (items) =>
        items.filter((folder) => folder.id !== item.folderId)
      )
      setPendingConfirm(null)
      if (activeMailboxId === mailboxId && mailView === "folder" && folder === item.folderName) {
        setFolder("Inbox")
        setSelectedId(null)
      }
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
  const [taskSelection, setTaskSelection] = React.useState(() => deliverySelection([]))
  // 紧凑阅读器会卸载任务列表，起点随上层勾选快照保留。数组变更后仍按原规则复位。
  const taskSelectionAnchor = React.useRef<MailSelection>({ ids: [] })
  const checkedTaskIds = taskSelection.ids
  const setCheckedTaskIds = React.useCallback((update: React.SetStateAction<string[]>) => {
    setTaskSelection((current) => {
      const ids = typeof update === "function" ? update(current.ids) : update
      return deliverySelection(ids, current)
    })
  }, [])
  type DeliveryRequest = {
    items: (ScheduledSend | SendQueueItem)[]
    action: DeliveryAction
    submitted?: typeof taskSelection
  }
  // mutation.isPending 仅跟踪最后一次调用。切换到另一行并发操作时，每行独立等待刷新。
  const deliveryKey = ["mail-delivery-action"]
  const pendingDeliveries = useMutationState({
    filters: { mutationKey: deliveryKey, status: "pending" },
    select: (mutation) => mutation.state.variables as DeliveryRequest,
  })
  const pendingTaskIds = new Set(
    pendingDeliveries.flatMap(({ items }) => items.map((item) => item.id))
  )
  const pendingQueueTaskIds = new Set(
    pendingDeliveries.flatMap(({ action, items }) =>
      action === "cancelSchedule"
        ? []
        : items.filter((item) => item.mailboxId === activeMailboxId).map((item) => item.id)
    )
  )
  const delivery = useMutation({
    ...confirmedWrite,
    mutationKey: deliveryKey,
    mutationFn: ({ items, action }: DeliveryRequest) => runDeliveryTasks(items, action, api),
    onSuccess: ({ completed, failed, firstError }, { action, items, submitted }) => {
      if (submitted) {
        setTaskSelection((current) => {
          const ids = finishDeliverySelection(
            current.ids,
            submitted.ids,
            completed,
            (id) => current.marks.get(id) === submitted.marks.get(id)
          )
          return deliverySelection(ids, current)
        })
      }
      const retry = action === "retry"
      if (failed) {
        toast({
          title:
            items.length === 1
              ? uiText(retry ? "重试失败" : "取消失败")
              : uiMessage("成功 {0} 条，失败 {1} 条", [completed.size, failed]),
          description: errorMessage(firstError),
        })
      } else if (items.length > 1) {
        toast({
          title: uiMessage(retry ? "已重试 {0} 条任务" : "已取消 {0} 条任务", [items.length]),
        })
      } else if (action === "cancelSchedule") {
        toast({ title: items[0].status === "failed" ? "已移除失败记录" : "已取消定时发送" })
      } else {
        toast({ title: uiText(retry ? "已重新加入发送队列" : "已取消发送任务") })
      }
    },
    // 单条冲突、部分成功或超时也需校正列表和时间线。整批只刷新一次。
    onSettled: (_, _error, { action, items }) =>
      action === "cancelSchedule"
        ? refreshDraftSchedules(qc, items[0]?.mailboxId)
        : refreshSendQueueTasks(qc),
  })
  function canSubmitOnline({ listKey, offlineHint }: OnlineWrite) {
    if (isMailOffline()) {
      if (listKey) void qc.invalidateQueries({ queryKey: listKey, exact: true })
      toast({
        title: uiText("网络已断开，操作未提交"),
        description: offlineHint ?? uiText("请联网后核对最新列表，再重新确认。"),
      })
      return false
    }
    if (!listKey) return true
    const state = qc.getQueryState(listKey)
    if (!state || state.isInvalidated) {
      toast({ title: uiText("列表尚未更新，请刷新后重新确认") })
      return false
    }
    return true
  }
  function confirmOnline(confirmation: PendingConfirm & OnlineWrite) {
    if (!canSubmitOnline(confirmation)) return
    setPendingConfirm({
      ...confirmation,
      onConfirm: () => {
        const ready = canSubmitOnline(confirmation)
        // 单项删除提交后保留弹窗等待回执，整箱操作、批量取消或未提交时立即关闭。
        if (!ready || confirmation.listKey) setPendingConfirm(null)
        if (ready) confirmation.onConfirm()
      },
    })
  }
  type QueueClearRequest = { mailboxId: string; clear: ReturnType<typeof prepareQueueClear> }
  const queueClearKey = ["mail-send-queue-clear"]
  const pendingQueueClears = useMutationState({
    filters: { mutationKey: queueClearKey, exact: true, status: "pending" },
    select: (mutation) => (mutation.state.variables as QueueClearRequest).mailboxId,
  })
  const clearingQueue = pendingQueueClears.includes(activeMailboxId)
  function queueClearPending(mailboxId: string) {
    return (
      qc.isMutating({
        mutationKey: queueClearKey,
        exact: true,
        predicate: (mutation) =>
          (mutation.state.variables as QueueClearRequest | undefined)?.mailboxId === mailboxId,
      }) > 0
    )
  }
  const clearSendQueue = useMutation({
    ...confirmedWrite,
    mutationKey: queueClearKey,
    mutationFn: ({ clear }: QueueClearRequest) => clear(() => qc.clear()),
    // 服务端逐条取消后再删除历史，失败也可能已有部分写入。
    onSettled: () => refreshSendQueueTasks(qc),
    onSuccess: (result) => {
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
    if (!selectedMailbox || !canSendSelectedMailbox || queueClearPending(selectedMailbox.id)) return
    const mailboxId = selectedMailbox.id
    const clear = prepareQueueClear(mailboxId)
    confirmOnline({
      listKey: sendQueueKey,
      destructive: true,
      title: uiText("清空发送队列？"),
      description: uiMessage(
        "将取消邮箱 {0} 所有排队中和发送失败的任务，并清除已发送和已取消的历史记录。正在发送的任务不受影响。",
        [selectedMailbox.address]
      ),
      confirmText: "清空发送队列",
      onConfirm: () => {
        if (!queueClearPending(mailboxId)) clearSendQueue.mutate({ mailboxId, clear })
      },
    })
  }
  const clearFolder = useMutation({
    ...confirmedWrite,
    mutationFn: ({
      payload,
    }: {
      payload: Parameters<typeof api.clearFolder>[0]
      scope: typeof pageRequestScope
      reader: MailReaderSelection | null
      submitted: MailSelection
    }) => runFolderBatches("clear", () => api.clearFolder(payload), 200),
    onSuccess: async ({ count, remaining }, { payload, scope, reader, submitted }) => {
      if (!remaining && mailListScopeRef.current === scope) {
        setSelection((current) => (current === submitted ? { ids: [] } : current))
        setReaderSelection((current) => (current === reader ? null : current))
      }
      await refreshMailBatch(qc, "clear", undefined, payload.mailboxId)
      toast({
        title: remaining > 0 ? uiText("部分邮件未能清空") : uiText("已清空文件夹"),
        description:
          remaining > 0
            ? uiMessage("已永久删除 {0} 封，剩余 {1} 封未处理，请稍后重试", [count, remaining])
            : uiMessage("已永久删除 {0} 封邮件，无法恢复", [count]),
      })
    },
    onError: async (error, { payload }) => {
      await refreshMailBatch(qc, "clear", undefined, payload.mailboxId)
      toast({
        title:
          error instanceof FolderBatchError && error.completed > 0
            ? uiMessage("清空中断，已确认永久删除 {0} 封邮件", [error.completed])
            : uiText("清空文件夹失败"),
        description: errorMessage(error instanceof FolderBatchError ? error.cause : error),
      })
    },
  })
  function submitDeliveryTasks(
    rows: (ScheduledSend | SendQueueItem)[],
    action: DeliveryAction,
    batch = false
  ) {
    const items = eligibleDeliveryTasks(rows, action)
    if (!items.length) {
      toast({ title: uiText(action === "retry" ? "没有可重试的任务" : "没有可取消的任务") })
      return
    }
    if (items.some((item) => pendingTaskIds.has(item.id))) return
    if (action !== "cancelSchedule" && items.some((item) => queueClearPending(item.mailboxId)))
      return
    const request = { items, action, submitted: batch ? taskSelection : undefined }
    const submit = () => {
      if (action !== "cancelSchedule" && items.some((item) => queueClearPending(item.mailboxId)))
        return
      delivery.mutate(request)
    }
    const guard = {
      listKey: action === "cancelSchedule" ? scheduledKey : sendQueueKey,
      offlineHint:
        action === "cancelSchedule" && items.some((item) => item.status === "pending")
          ? uiText("邮件仍可能按原计划发送。请联网后核对最新状态，再决定是否取消。")
          : undefined,
    }
    if (!batch || action === "retry") {
      if (canSubmitOnline(guard)) submit()
      return
    }
    confirmOnline({
      ...guard,
      destructive: true,
      title: uiText(action === "cancelSchedule" ? "取消选中的定时邮件？" : "取消选中的发送任务？"),
      description: uiMessage("将取消 {0} 条任务，跳过 {1} 条不可取消的任务。", [
        items.length,
        rows.length - items.length,
      ]),
      confirmText: "取消任务",
      onConfirm: submit,
    })
  }

  const markReadOptions = mutationOptions({
    mutationFn: async (target: MailReadAction) => {
      // 确认时固定邮箱和文件夹，切换视图不能改变本次操作的范围。
      if ("folder" in target) {
        const result = await runFolderBatches(
          "read",
          () => api.readAllFolder(target.mailboxId, target.folder),
          100
        )
        return { ...result, folder: true, missing: 0 }
      }
      const result = await markMailPageRead(
        target.ids,
        api.bulkMessageAction,
        target.externalAccountId
      )
      return { ...result, folder: false }
    },
    onSettled: (_, _error, target) =>
      "folder" in target
        ? refreshMailBatch(qc, "read", undefined, target.mailboxId)
        : refreshMailBatch(qc, "read", new Set(target.ids), target.mailboxId),
    onSuccess: ({ count, remaining, missing, folder: wholeFolder }) => {
      toast({
        title:
          remaining > 0
            ? wholeFolder
              ? uiMessage("已标记 {0} 封，{1} 封未处理，请稍后重试", [count, remaining])
              : uiMessage("已标记 {0} 封，{1} 封标记失败，请稍后重试", [count, remaining])
            : count > 0 || missing > 0
              ? uiMessage("已标记 {0} 封邮件为已读", [count])
              : "当前没有未读邮件",
        description:
          missing > 0
            ? uiMessage("另有 {0} 封已不存在，可能已在其它客户端删除", [missing])
            : undefined,
      })
    },
    onError: (error) =>
      toast({
        title:
          error instanceof FolderBatchError && error.completed > 0
            ? uiMessage("操作中断，已确认标记 {0} 封邮件为已读", [error.completed])
            : uiText("操作失败"),
        description: errorMessage(error instanceof FolderBatchError ? error.cause : error),
      }),
  })
  const markAllRead = useMutation({ ...markReadOptions, ...confirmedWrite })
  const markPageRead = useMutation(markReadOptions)
  const markReadPending = markAllRead.isPending || markPageRead.isPending
  const folderActionPending = clearFolder.isPending || markReadPending

  React.useEffect(() => {
    if (waitingForMailbox) {
      if (!mailboxList.isSuccess || !mailboxList.isFetchedAfterMount) return
      toast({ title: uiText("所选邮箱已不可用") })
    }
    if (openingMailboxId) setOpeningMailboxId("")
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
  }, [
    waitingForMailbox,
    openingMailboxId,
    mailboxList.isSuccess,
    mailboxList.isFetchedAfterMount,
    mailboxList.data?.items,
    selectedMailboxId,
    setSelectedId,
  ])

  const pendingOpenIdRef = React.useRef<string | null>(null)
  const selectionQueryRef = React.useRef(debouncedQuery)
  // 通知和深链指向具体邮件，不能让旧搜索的结果把选中的邮件清掉。
  const resetMessageSearch = React.useCallback(() => {
    selectionQueryRef.current = ""
    setQuery("", true)
    setMailFilter("all")
    setMessagePageIndex(0)
    setSelection({ ids: [] })
  }, [setQuery, setMessagePageIndex, setSelection])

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
      query: search.getInput(),
    }
    writeMailStorage(MAIL_NAVIGATION_STORAGE_KEY, JSON.stringify(navigation))
    // 即使列表仍在防抖，刷新页面也应恢复输入框中的最新内容。
    return search.subscribe(() => {
      if (navigation.query === search.getInput()) return
      navigation.query = search.getInput()
      writeMailStorage(MAIL_NAVIGATION_STORAGE_KEY, JSON.stringify(navigation))
    })
  }, [
    selectedMailboxId,
    mailView,
    folder,
    selectedLabelId,
    selectedExternalAccountId,
    externalFolder,
    mailFilter,
    search,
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
  }, [mailView, setSelectedId])

  const clearMailLink = React.useCallback(() => {
    const next = new URLSearchParams(urlParams)
    next.delete("mailboxId")
    next.delete("messageId")
    next.delete("externalAccountId")
    setURLParams(next, { replace: true })
  }, [setURLParams, urlParams])

  // 依赖查询失败时仍在等待核对。只有明确关闭外部邮箱或目录确认不匹配才拒绝链接。
  const link = (() => {
    if (!resolvingMailLink) return
    if (!mailboxList.isSuccess) return { waiting: mailboxList }
    const target = mailboxList.data.items.find((item) => item.id === deepLinkMailboxId)
    const accounts = !publicSettings.isSuccess
      ? undefined
      : !externalImapEnabled
        ? null
        : externalMailAccounts.isSuccess
          ? externalMailAccounts.data.items
          : undefined
    const status = mailDeepLinkStatus(
      deepLinkMailboxId,
      deepLinkMessageId,
      deepLinkExternalAccountId,
      accounts
    )
    if (!target || status === "invalid") return { view: "invalid" } as const
    if (status === "pending") {
      return { waiting: publicSettings.isSuccess ? externalMailAccounts : publicSettings }
    }
    if (selectedMailboxId !== target.id) return { view: "mailbox" } as const
    if (deepLinkExternalAccountId) return { view: "external" } as const
    if (!restrictedSharedMailbox) return { view: "folder", folder: "Inbox" } as const

    // 自定义共享可能只有标签或星标。先切到可读视图，再让阅读器接管邮件 ID。
    if (!folders.isSuccess) return { waiting: folders }
    const first = folders.data.items.find((item) => item.name === "Inbox") ?? folders.data.items[0]
    if (first) return { view: "folder", folder: first.name } as const
    if (!labels.isSuccess) return { waiting: labels }
    if (labels.data.items.length) return { view: "label", label: labels.data.items[0].id } as const
    return { view: target.shareIncludesStarred ? "starred" : "invalid" } as const
  })()
  const linkView = link?.view
  const linkFolder = link?.folder
  const linkLabel = link?.label
  React.useEffect(() => {
    if (!linkView) return
    if (linkView === "invalid") {
      toast({
        title: uiText("无法打开邮件"),
        description: uiText("邮件链接无效或当前账号无权访问"),
      })
      clearMailLink()
      return
    }
    resetMessageSearch()
    if (linkView === "mailbox") {
      setSelectedId(null)
      setSelectedMailboxId(deepLinkMailboxId)
      return
    }
    if (
      mailView !== linkView ||
      (linkView === "external" && selectedExternalAccountId !== deepLinkExternalAccountId) ||
      (linkView === "folder" && folder !== linkFolder) ||
      (linkView === "label" && selectedLabelId !== linkLabel)
    ) {
      setSelectedId(null)
      setSelectedExternalAccountId(deepLinkExternalAccountId)
      setSelectedLabelId(linkLabel ?? "")
      if (linkView === "external") setExternalFolder("INBOX")
      if (linkFolder) setFolder(linkFolder)
      setMailView(linkView)
      return
    }
    if (linkView === "external") setReaderExternalScope(externalScope)
    setSelectedId(deepLinkMessageId)
    clearMailLink()
  }, [
    clearMailLink,
    deepLinkExternalAccountId,
    deepLinkMailboxId,
    deepLinkMessageId,
    externalScope,
    linkView,
    linkFolder,
    linkLabel,
    folder,
    mailView,
    selectedExternalAccountId,
    selectedLabelId,
    resetMessageSearch,
    setSelectedId,
  ])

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

  const notificationReader = React.useRef<string | undefined>(undefined)
  React.useLayoutEffect(() => {
    notificationReader.current = canReadMail ? user?.id : undefined
    return () => {
      notificationReader.current = undefined
      mailNotifyStateRef.current = {}
    }
  }, [canReadMail, user?.id])
  React.useEffect(() => {
    if (!activeMailboxId || !notificationItems || !user?.id) return
    const readerId = user.id
    const { state, arrivals: newMessages } = inboxArrivals(
      notificationItems,
      activeMailboxId,
      mailNotifyStateRef.current[activeMailboxId]
    )
    mailNotifyStateRef.current[activeMailboxId] = state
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
      // 点击旧通知时可能已切到别的邮箱，甚至已经失去原邮箱的访问权。
      const current = qc.getQueryState<ListResponse<Mailbox>>(["mailboxes", "mine"])
      if (
        notificationReader.current !== readerId ||
        current?.status !== "success" ||
        !current.data?.items.some((item) => item.id === activeMailboxId && item.status === "active")
      ) {
        toast({
          title: uiText("无法打开邮件"),
          description: uiText("邮件链接无效或当前账号无权访问"),
        })
        return
      }
      pendingOpenIdRef.current = mailViewRef.current === "folder" ? null : first.id
      resetMessageSearch()
      setSelectedMailboxId(activeMailboxId)
      setSelectedExternalAccountId("")
      setSelectedLabelId("")
      setMailView("folder")
      setFolder("Inbox")
      setMobileSidebarOpen(false)
      // 由详情的自动已读逻辑检查最新权限，避免只读共享邮箱发出写请求。
      setSelectedId(first.id)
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
  }, [activeMailboxId, notificationItems, qc, resetMessageSearch, setSelectedId, user?.id])

  React.useEffect(() => {
    let source: EventSource | null = null
    let closed = false
    let attempts = 0
    let connected = false
    let timer: number | undefined
    let syncTimer: number | undefined
    // 连续同步只排一次后续刷新，避免不断重启慢首载或漏掉刷新期间到达的事件。
    let refreshing = false
    let pending = false
    const refreshMail = async () => {
      syncTimer = undefined
      if (refreshing) {
        pending = true
        return
      }
      refreshing = true
      try {
        do {
          pending = false
          await refreshSyncedMail(qc)
        } while (pending && !closed)
      } finally {
        refreshing = false
      }
    }
    const connect = () => {
      source = new EventSource("/api/events", { withCredentials: true })
      source.addEventListener("sync", (event) => {
        let isHandshake = false
        try {
          isHandshake = JSON.parse((event as MessageEvent<string>).data)?.status === "connected"
        } catch {
          // 旧服务端没有状态时仍按更新处理。
        }
        if (isHandshake) {
          const needsRefresh = connected || hasMailSyncSnapshot(qc)
          connected = true
          if (!needsRefresh) return
        }
        if (!closed && syncTimer === undefined) syncTimer = window.setTimeout(refreshMail, 150)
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
      window.clearTimeout(syncTimer)
      source?.close()
    }
  }, [qc])

  // 首载、翻页和定时检查共用请求参数和缓存键，所有视图都只检查首页和可见页。
  const refreshList = externalListEnabled ? externalList : localListEnabled ? localList : null
  const mailRefreshScheduleRef = React.useRef<{
    list: typeof refreshList
    interval: number
    nextAt: number
  } | null>(null)
  React.useEffect(() => {
    if (!mailRefreshInterval || !refreshList) {
      mailRefreshScheduleRef.current = null
      return
    }
    // 切页仍中止旧可见页的探测，但同一列表沿用下一次首页检查时间。
    const previous = mailRefreshScheduleRef.current
    const schedule =
      previous?.list === refreshList && previous.interval === mailRefreshInterval
        ? previous
        : {
            list: refreshList,
            interval: mailRefreshInterval,
            nextAt: performance.now() + mailRefreshInterval,
          }
    mailRefreshScheduleRef.current = schedule
    const { queryKey, loadPage } = refreshList
    const remote =
      externalListEnabled && externalMode === "remote" && externalScope
        ? { id: selectedExternalAccountId, scope: externalScope }
        : undefined
    const controller = new AbortController()
    const { signal } = controller
    let inFlight = false
    let indicatorTimer: number | undefined
    const probeFirstPage = async () => {
      // 后台标签页不轮询：没人看得见列表变化，白白每 30~60 秒打一次 API
      // （常驻标签页一天就是上千次请求）。切回前台时下面会立刻补一次。
      if (document.hidden) return
      if (inFlight) return
      try {
        await probeMailPages(qc, {
          queryKey,
          loadPage,
          signal,
          pageIndex: messagePageIndex,
          parallel: localListEnabled || externalMessagesStoredLocally,
          pendingFlags: () =>
            revisions.hasPendingFlags
              ? (id, field) => revisions.pendingFlag(mailMessageKey(id, remote) + ":" + field)
              : undefined,
          onStart: () => {
            // 上一次探测的计时器不能清除本次探测的刷新状态。
            window.clearTimeout(indicatorTimer)
            inFlight = true
            setListAutoRefreshing(true)
          },
        })
      } catch (error) {
        // 短暂断网保留当前列表。权限变化等确定性失败仍走查询的错误处理。
        if (
          !signal.aborted &&
          error instanceof ApiError &&
          error.status >= 400 &&
          error.status < 500
        ) {
          await qc.invalidateQueries({ queryKey, exact: true })
        }
      } finally {
        if (inFlight && !signal.aborted) {
          indicatorTimer = window.setTimeout(() => {
            indicatorTimer = undefined
            setListAutoRefreshing(false)
          }, 600)
        }
        inFlight = false
      }
    }
    let timer: number
    const tick = () => {
      schedule.nextAt = performance.now() + mailRefreshInterval
      timer = window.setTimeout(tick, mailRefreshInterval)
      void probeFirstPage()
    }
    timer = window.setTimeout(tick, Math.max(0, schedule.nextAt - performance.now()))
    const onVisibilityChange = () => {
      if (!document.hidden) void probeFirstPage()
    }
    document.addEventListener("visibilitychange", onVisibilityChange)
    return () => {
      controller.abort()
      window.clearTimeout(timer)
      window.clearTimeout(indicatorTimer)
      document.removeEventListener("visibilitychange", onVisibilityChange)
      setListAutoRefreshing(false)
    }
  }, [
    externalListEnabled,
    externalMode,
    externalScope,
    selectedExternalAccountId,
    revisions,
    externalMessagesStoredLocally,
    localListEnabled,
    mailRefreshInterval,
    messagePageIndex,
    qc,
    refreshList,
  ])

  // 刷新失败时查询仍可能带有缓存正文（例如共享权限刚被收回）。
  // 两种布局只展示当次错误，避免旧正文和操作按钮与错误页同时出现。
  const selected = readableMailData(readerEnabled, detail)
  // 首次读取暂停时既不在加载也没有报错。后台刷新暂停时仍可阅读已校验的缓存。
  const detailFailure =
    readerEnabled && detail.isPending && detail.isPaused ? (
      <div role="status" className="grid h-full min-h-0 flex-1 place-items-center overflow-y-auto">
        <MailEmptyState
          text={uiText("网络连接已断开，联网后将继续打开邮件。")}
          icon={<WifiOff className="size-6" />}
        />
      </div>
    ) : readerEnabled && detail.isError ? (
      <MessageDetailError
        error={detail.error}
        retrying={detail.isFetching}
        onRetry={() => void detail.refetch()}
      />
    ) : null
  const messageList = mailView === "external" ? externalMessages : messages
  const searchPending = messageList.isPlaceholderData || query !== debouncedQuery
  // React Query 把占位页也标为成功。请求暂停时只展示当前查询自己的缓存。
  const messageListWaitingForNetwork =
    !!refreshList &&
    messageList.isPaused &&
    (messageList.isPending || messageList.isPlaceholderData)
  const messageListLoading =
    messageList.isLoading ||
    (!sharedSelectionReady && (folders.isLoading || labels.isLoading)) ||
    (mailView === "external" && (publicSettings.isLoading || externalMailAccounts.isLoading))
  const messagePages =
    readableMailData(!!refreshList && !messageListWaitingForNetwork, messageList)?.pages || []
  // IMAP 先搜索 UID 再取摘要。期间邮件可能被移走，后续 UID 游标仍可用。
  const allowEmptyWithCursor = mailView === "external" && externalMode === "remote"
  const pagePosition = mailPagePosition(messagePages, messagePageIndex, allowEmptyWithCursor)
  const currentMessagePage = messagePages[pagePosition.index]
  // 只有可继续使用当前页的翻页错误才保留列表和勾选项供重试。
  const messageListError = messageList.isError && !messagePages.length
  const allMessages = React.useMemo(
    () => currentMessagePage?.items || [],
    [currentMessagePage?.items]
  )
  // 轮询同时更新首页和可见页。新回复可能把当前邮件挤出这一页，
  // 此时仍能从同邮箱的其他会话成员取得封数。搜索占位页不参与判断。
  const firstPageItems = messagePages[0]?.items
  const { listedCount, singleMessage } = React.useMemo(() => {
    if (messageList.isPlaceholderData || mailView === "external" || !selected?.threadId) return {}
    const matches = (row: MailMessage) =>
      row.mailboxId === selected.mailboxId &&
      row.threadId === selected.threadId &&
      !!row.threadCount
    const current = allMessages.find((row) => row.id === selected.id && matches(row))
    const member =
      current ??
      allMessages.find(matches) ??
      (firstPageItems !== allMessages ? firstPageItems?.find(matches) : undefined)
    return { listedCount: member?.threadCount, singleMessage: current?.threadCount === 1 }
  }, [allMessages, firstPageItems, mailView, messageList.isPlaceholderData, selected])
  // 只有当前页的所选邮件明确为单封时才跳过查询。
  const threadEnabled =
    !!selectedId &&
    canReadMail &&
    mailView !== "external" &&
    !selected?.externalAccountId &&
    detail.isSuccess &&
    !!selected?.threadId &&
    !singleMessage
  const ownsThreadMailbox = React.useMemo(
    () =>
      threadEnabled &&
      !!user?.id &&
      sendableMailboxes.some((box) => box.id === selected?.mailboxId && box.userId === user.id),
    [threadEnabled, user?.id, sendableMailboxes, selected?.mailboxId]
  )
  const thread = useQuery({
    queryKey: mailThreadKey(threadEnabled ? selected : undefined, ownsThreadMailbox, shareScope),
    queryFn: async () => {
      const { items } = await api.messageThread(selectedId!)
      return { sourceId: selectedId!, items }
    },
    enabled: threadEnabled,
  })
  const readerThread = React.useMemo(
    () =>
      threadEnabled && selected && thread.isSuccess
        ? mailThreadForReader(selected, thread.data)
        : undefined,
    [threadEnabled, selected, thread.isSuccess, thread.data]
  )
  const refetchThread = thread.refetch
  const threadFailure =
    threadEnabled && thread.isError ? (
      <div
        role="alert"
        className="mb-4 flex flex-wrap items-center justify-between gap-2 rounded-lg border border-destructive/25 bg-destructive/5 p-3 text-sm text-destructive"
      >
        <span>{uiText("同会话邮件加载失败，正文仍可阅读。")}</span>
        <MailStateButton
          icon={RotateCcw}
          aria-busy={thread.isFetching}
          disabled={thread.isFetching}
          onClick={() => void refetchThread({ cancelRefetch: false })}
        >
          {uiText(thread.isFetching ? "正在重试…" : "重试")}
        </MailStateButton>
      </div>
    ) : null
  React.useEffect(() => {
    if (readerThread?.refetch && !thread.isFetching) void refetchThread()
  }, [readerThread?.refetch, thread.isFetching, refetchThread])
  // 切入缓存会话或列表封数变化时，都核对一次成员数。事件同步和手动刷新
  // 可能已在重取会话，等它们完成后再判断，避免对同一封数反复补查。
  const threadMailboxId = ownsThreadMailbox ? selected?.mailboxId : undefined
  const threadId = selected?.threadId
  const readerCount = readerThread?.items.length
  const lastThreadCount = React.useRef<{
    mailboxId: string
    threadId: string
    count?: number
  } | null>(null)
  React.useEffect(() => {
    if (!threadMailboxId || !threadId) {
      lastThreadCount.current = null
      return
    }
    let previous = lastThreadCount.current
    if (previous?.mailboxId !== threadMailboxId || previous.threadId !== threadId) {
      previous = { mailboxId: threadMailboxId, threadId }
      lastThreadCount.current = previous
    }
    if (!listedCount || previous.count === listedCount || thread.fetchStatus !== "idle") return
    if (!readerCount) {
      if (!thread.isError) return
      const previousCount = previous.count
      previous.count = listedCount
      if (previousCount !== undefined) void refetchThread({ cancelRefetch: false })
      return
    }
    previous.count = listedCount
    if (readerCount !== listedCount) void refetchThread({ cancelRefetch: false })
  }, [
    threadMailboxId,
    threadId,
    listedCount,
    readerCount,
    thread.fetchStatus,
    thread.isError,
    refetchThread,
  ])
  const lastThreadReadProbe = React.useRef<{
    mailboxId: string
    threadId: string
    updatedAt: number
  } | null>(null)
  React.useEffect(() => {
    if (!threadMailboxId || !threadId) {
      lastThreadReadProbe.current = null
      return
    }
    if (
      !messageList.isSuccess ||
      messageList.isPlaceholderData ||
      !readerThread?.items.length ||
      thread.fetchStatus !== "idle" ||
      messageList.dataUpdatedAt <= thread.dataUpdatedAt
    )
      return
    const previous = lastThreadReadProbe.current
    if (
      previous?.mailboxId === threadMailboxId &&
      previous.threadId === threadId &&
      previous.updatedAt === messageList.dataUpdatedAt
    )
      return
    const listed = new Map(
      [...(firstPageItems ?? []), ...allMessages]
        .filter(
          (row) =>
            row.mailboxId === threadMailboxId && row.threadId === threadId && !row.externalAccountId
        )
        .map((row) => [row.id, row])
    )
    const changed = readerThread.items.some((member) => {
      const row = listed.get(member.id)
      return (
        row &&
        row.isRead !== member.isRead &&
        revisions.pendingFlag(mailMessageKey(member.id) + ":isRead") === undefined
      )
    })
    if (!changed) return
    // 同一份较新的列表只补查一次；已确认和在途写入仍由原标记协调逻辑保护。
    lastThreadReadProbe.current = {
      mailboxId: threadMailboxId,
      threadId,
      updatedAt: messageList.dataUpdatedAt,
    }
    void refetchThread({ cancelRefetch: false })
  }, [
    threadMailboxId,
    threadId,
    messageList.isSuccess,
    messageList.isPlaceholderData,
    messageList.dataUpdatedAt,
    thread.fetchStatus,
    thread.dataUpdatedAt,
    readerThread?.items,
    firstPageItems,
    allMessages,
    revisions,
    refetchThread,
  ])
  const resultPage = searchPending ? undefined : currentMessagePage
  const messageTotalCount = resultPage?.totalCount
  // 搜索条件变化后，旧的选中邮件若不在新结果中就清空，避免详情区像是命中了搜索。
  const messagesSettled = !!resultPage && !messageList.isFetching
  React.useEffect(() => {
    if (selectionQueryRef.current === debouncedQuery || !messagesSettled) return
    selectionQueryRef.current = debouncedQuery
    if (selectedId && !allMessages.some((message) => message.id === selectedId)) {
      setSelectedId(null)
    }
  }, [allMessages, debouncedQuery, messagesSettled, selectedId, setSelectedId])
  React.useEffect(() => {
    if (messagePageIndex === pagePosition.index || messageList.isPlaceholderData) return
    setMessagePageIndex(pagePosition.index)
    setSelection({ ids: [] })
  }, [
    messagePageIndex,
    pagePosition.index,
    messageList.isPlaceholderData,
    setMessagePageIndex,
    setSelection,
  ])
  const readerKey = selectedId ? mailMessageKey(selectedId, readTarget?.remote) : ""

  React.useLayoutEffect(() => {
    // 暂时无法确认直连账号或已读权限时，不能把同一 UID 当成本地邮件重新计次。
    if (!selectedId || readTarget) autoRead.current.select(readerKey)
  }, [readerKey, selectedId, readTarget])
  // 列表、会话和深链都等当前阅读器取得校验通过的详情后再自动标为已读。
  // 加载失败或提前切走不消耗本次机会，写入失败则等重新打开后再试。
  React.useEffect(() => {
    const message = selected
    if (!message || message.isRead) return
    if (!canOrganizeSelectedMailbox || !readTarget) return
    if (!autoRead.current.claim(readerKey)) return
    writeFlag({
      session: revisions,
      id: message.id,
      mailboxId: message.mailboxId,
      field: "isRead",
      value: true,
      ...readTarget,
    })
  }, [
    selected,
    readerKey,
    canOrganizeSelectedMailbox,
    readTarget,
    revisions,
    writeFlag,
    bulkPending,
  ])
  const visibleMessages = React.useMemo(() => {
    if (mailFilter === "all") return allMessages
    return allMessages.filter((message) => {
      if (mailFilter === "unread") return !message.isRead
      if (mailFilter === "starred") return message.isStarred
      return message.hasAttachments
    })
  }, [allMessages, mailFilter])
  // 以原始缓存行为键补地址。单封更新时其他行仍能命中 memo，邮箱列表改变时重建。
  const withMailboxAddress = React.useMemo(() => {
    if (!allMailboxesView) return null
    const addresses = new Map(mailboxList.data?.items.map((item) => [item.id, item.address]))
    const rows = new WeakMap<MailMessage, MailMessage>()
    return (message: MailMessage) => {
      const address = !message.mailboxAddress && addresses.get(message.mailboxId || "")
      if (!address) return message
      const previous = rows.get(message)
      if (previous) return previous
      const next = { ...message, mailboxAddress: address }
      rows.set(message, next)
      return next
    }
  }, [allMailboxesView, mailboxList.data?.items])
  const displayedMessages = React.useMemo(
    () => (withMailboxAddress ? visibleMessages.map(withMailboxAddress) : visibleMessages),
    [visibleMessages, withMailboxAddress]
  )
  const starredCount =
    mailStats.data?.starredMessages ?? (mailView === "starred" ? allMessages.length : 0)
  const scheduledData = readableMailData(scheduledEnabled, scheduledSends)
  const scheduledItems = React.useMemo(() => scheduledData?.items || [], [scheduledData?.items])
  const scheduledDraftIds = React.useMemo(() => {
    const ids = new Set<string>()
    for (const item of scheduledItems) if (item.draftId) ids.add(item.draftId)
    return ids
  }, [scheduledItems])
  const scheduledCount = scheduledItems.length
  const scheduledQuery = mailView === "scheduled" ? (query || "").trim().toLowerCase() : ""
  React.useEffect(() => {
    setScheduledPageIndex(0)
  }, [scheduledStatusFilter, scheduledQuery, activeMailboxId])
  const filteredScheduledItems = React.useMemo(
    () =>
      scheduledItems.filter((item) => {
        const status = item.status === "cancelled" ? "canceled" : item.status
        if (scheduledStatusFilter !== "all" && status !== scheduledStatusFilter) {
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
  const scheduledTotal = scheduledData ? filteredScheduledItems.length : undefined
  React.useEffect(() => {
    setScheduledPageIndex((page) => taskPageIndex(page, scheduledPageSize, scheduledTotal))
  }, [scheduledTotal, scheduledPageSize])
  const currentScheduledPage = taskPageIndex(scheduledPageIndex, scheduledPageSize, scheduledTotal)
  const visibleScheduledItems = React.useMemo(
    () =>
      filteredScheduledItems.slice(
        currentScheduledPage * scheduledPageSize,
        (currentScheduledPage + 1) * scheduledPageSize
      ),
    [currentScheduledPage, filteredScheduledItems, scheduledPageSize]
  )
  const queueData = readableMailData(queueReadable, sendQueue)
  const sendQueueItems = queueData?.items || []
  const queueResultTotal = mailView === "sendQueue" ? queueData?.total : undefined
  React.useEffect(() => {
    if (!sendQueuePages) return
    if (sendQueuePages.filterKey !== sendQueueFilterKey) {
      setSendQueuePages(null)
      return
    }
    if (
      mailView !== "sendQueue" ||
      !queueEnabled ||
      !sendQueue.isSuccess ||
      sendQueue.fetchStatus !== "idle" ||
      !queueData
    )
      return
    const currentPage = sendQueuePages.cursors.length
    const page =
      queueResultTotal === undefined && !queueData.items.length && !queueData.nextCursor
        ? Math.max(0, currentPage - 1)
        : taskPageIndex(currentPage, sendQueuePageSize, queueResultTotal)
    if (page === currentPage) return
    const cursors = sendQueuePages.cursors.slice(0, page)
    // 回退前使空尾页和目标页失效，避免目标页沿用旧的总数及下一页游标。
    void qc.invalidateQueries({ queryKey: sendQueueKey, exact: true, refetchType: "none" })
    void qc.invalidateQueries({
      queryKey: ["send-queue", { ...sendQueueKey[1], cursor: cursors.at(-1) || "" }],
      exact: true,
      refetchType: "none",
    })
    setSendQueuePages((current) =>
      current === sendQueuePages ? { ...sendQueuePages, cursors } : current
    )
  }, [
    mailView,
    queueEnabled,
    sendQueue.isSuccess,
    sendQueue.fetchStatus,
    queueData,
    queueResultTotal,
    sendQueuePageSize,
    sendQueueFilterKey,
    sendQueuePages,
    sendQueueKey,
    qc,
  ])
  const sendQueueCount =
    queueData?.activeCount ??
    sendQueueItems.filter(
      (item) => item.status === "failed" || item.status === "queued" || item.status === "sending"
    ).length
  const visibleSendQueueItems = sendQueueItems
  const includeStarredView =
    selectedMailboxOwned ||
    selectedMailbox?.shareScope === "all" ||
    !!selectedMailbox?.shareIncludesStarred
  const mailMenuItems = React.useMemo(
    () =>
      buildMailMenuItems(
        navigationFolders,
        allMailboxesView ? 0 : starredCount,
        allMailboxesView || includeStarredView,
        allMailboxesView || !canScheduleSelectedMailbox ? 0 : scheduledCount,
        !allMailboxesView && canScheduleSelectedMailbox,
        allMailboxesView || !canViewSendQueue ? 0 : sendQueueCount,
        !allMailboxesView && canViewSendQueue,
        language
      ),
    [
      navigationFolders,
      allMailboxesView,
      starredCount,
      includeStarredView,
      canScheduleSelectedMailbox,
      scheduledCount,
      canViewSendQueue,
      sendQueueCount,
      language,
    ]
  )
  const externalFolderItems = externalImapEnabled ? externalFolders.data?.items || [] : []
  // 标题要跟侧栏一致：远端原名（[Gmail]/垃圾邮件）只用于接口参数，展示走 displayName。
  const selectedExternalFolderItem = externalFolderItems.find(
    (item) => item.name === externalFolder
  )
  const externalMirrorFolder = externalBulkFolderName(
    selectedExternalAccount?.name || "",
    selectedExternalFolderItem
  )
  const externalFolderTitle = externalFolderLabel(
    selectedExternalFolderItem ?? { name: externalFolder }
  )
  const labelItems = navigationLabels
  const selectedLabel = labelItems.find((item) => item.id === selectedLabelId)
  const viewTitle =
    mailView === "external"
      ? `${selectedExternalAccount?.name || uiText("外部邮箱")} · ${externalFolderTitle}`
      : mailView === "sendQueue"
        ? uiText("发送队列")
        : mailView === "scheduled"
          ? uiText("定时发送")
          : mailView === "starred"
            ? uiText("星标邮件")
            : mailView === "label"
              ? selectedLabel?.name || uiText("标签")
              : localFolderLabel(folder, language)
  const emptyMessage = getEmptyMessage(
    mailView,
    mailView === "external" ? externalFolder : folder,
    allMessages.length,
    debouncedQuery !== "",
    mailFilter !== "all"
  )
  const pageActionsReady = mailPageActionsReady(
    query,
    debouncedQuery,
    messagePages[messagePageIndex],
    messageList
  )
  const listSearchQuery = pageActionsReady ? debouncedQuery : ""
  const readAction = React.useMemo(
    () =>
      pageActionsReady && canOrganizeCurrentView
        ? planMailRead({
            view: mailView,
            mailboxId: activeMailboxId,
            aggregate: allMailboxesView,
            folder,
            filter: mailFilter,
            query,
            externalAccountId: selectedExternalAccountId || undefined,
            rows: visibleMessages,
          })
        : undefined,
    [
      pageActionsReady,
      canOrganizeCurrentView,
      mailView,
      activeMailboxId,
      allMailboxesView,
      folder,
      mailFilter,
      query,
      selectedExternalAccountId,
      visibleMessages,
    ]
  )
  const markAllReadDisabled =
    !readAction || folderActionPending || bulkPending || messageList.isFetchingNextPage
  const markAllReadTitle =
    readAction && "folder" in readAction
      ? uiText("全部已读")
      : readAction
        ? uiText("本页标为已读（{0} 封）", [readAction.ids.length])
        : uiText("当前页标为已读")
  // 当前是否处于可清空的回收站/垃圾邮件视图；搜索或星标/附件筛选下不提供整箱清空。
  const clearableFolderTarget = (() => {
    if (!canOrganizeCurrentView || query !== "") return null
    if (
      !pageActionsReady ||
      mailFilter !== "all" ||
      (messageTotalCount ?? visibleMessages.length) === 0
    )
      return null
    if (mailView === "folder" && (isTrashFolder(folder) || isSpamFolder(folder))) {
      const currentFolderItem = (folders.data?.items || []).find((item) => item.name === folder)
      if (!activeMailboxId || !currentFolderItem) return null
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
        (!role && isTrashFolder(externalMirrorFolder)) ||
        (!role && lowerRemote === "trash")
      const isSpamView =
        role === "spam" ||
        role === "junk" ||
        (!role &&
          !isTrashView &&
          (isSpamFolder(externalMirrorFolder) ||
            ["spam", "junk", "junk email"].includes(lowerRemote)))
      if (!isTrashView && !isSpamView) return null
      if (!externalMailAccounts.isSuccess || !externalFolders.isSuccess || !mailboxList.isSuccess)
        return null
      const payload = externalFolderClearPayload(
        selectedExternalAccount,
        sendableMailboxes,
        externalFolder
      )
      if (!payload) return null
      return {
        isTrash: isTrashView,
        label: isTrashView ? uiText("清空已删除邮件") : uiText("清空垃圾邮件"),
        title: isTrashView ? uiText("清空已删除邮件？") : uiText("清空垃圾邮件？"),
        payload,
      }
    }
    return null
  })()
  function confirmClearCurrentFolder() {
    const target = clearableFolderTarget
    if (!target || !refreshList || folderActionPending) return
    // 本地会话成员可以来自其他文件夹，只关闭确认属于清空目标的正文。
    let reader = readerSelection
    if ("folderId" in target.payload) {
      const belongsToTarget =
        selected?.id === reader?.id &&
        selected?.mailboxId === target.payload.mailboxId &&
        selected?.folderId === target.payload.folderId
      if (!belongsToTarget) reader = null
    }
    confirmOnline({
      listKey: refreshList.queryKey,
      destructive: true,
      title: target.title,
      description:
        messageTotalCount === undefined
          ? uiMessage("将永久删除“{0}”中的全部邮件（含不在当前页的邮件），无法恢复。", [viewTitle])
          : uiMessage("将永久删除“{0}”中的全部 {1} 封邮件（含不在当前页的邮件），无法恢复。", [
              viewTitle,
              messageTotalCount,
            ]),
      confirmText: target.label,
      onConfirm: () =>
        clearFolder.mutate({
          payload: target.payload,
          scope: pageRequestScope,
          reader,
          submitted: selection,
        }),
    })
  }
  const visibleMessageIds = React.useMemo(
    () => new Set(visibleMessages.map((message) => message.id)),
    [visibleMessages]
  )
  const selectedIdsOnPage = React.useMemo(
    () => selection.ids.filter((id) => visibleMessageIds.has(id)),
    [selection.ids, visibleMessageIds]
  )
  const selectedCountOnPage = selectedIdsOnPage.length
  const selectionDisabled = !pageActionsReady || messageList.isFetchingNextPage
  const externalFolderError = externalFolders.error
  const externalFolderAccessLost =
    externalFolderError instanceof ApiError && [401, 403, 404].includes(externalFolderError.status)
  // 本地同步列表可能先于目录返回。只有所有选中行都指向同一系统角色时，
  // 才能从已校验的列表判断移出方向。空结果代表方向未知。
  const currentBulkFolder =
    mailView === "external"
      ? externalFolderAccessLost
        ? undefined
        : selectedExternalFolderItem
          ? externalMirrorFolder
          : selectedBulkFolder(visibleMessages, selectedIdsOnPage) || undefined
      : mailView === "folder"
        ? folder
        : selectedBulkFolder(visibleMessages, selectedIdsOnPage)

  const pageChoices = React.useMemo(
    () => mailPageSelections(visibleMessages, selectedIdsOnPage),
    [visibleMessages, selectedIdsOnPage]
  )
  const pageSelection = canOrganizeCurrentView ? (
    <MailPageSelection
      all={pageChoices.all}
      inverse={pageChoices.inverse}
      options={[
        ["未读邮件", pageChoices.unread],
        ["已读邮件", pageChoices.read],
        ["星标邮件", pageChoices.starred],
        ["带附件的邮件", pageChoices.attachments],
      ]}
      disabled={selectionDisabled || bulkPending}
      onChange={(ids) => setSelection((current) => trackMailSelection({ ids }, current))}
    />
  ) : null
  const hasPreviousMessagePage = messagePageIndex > 0
  const hasNextMessagePage = pagePosition.hasNext
  const emptyPageMessage =
    allowEmptyWithCursor && currentMessagePage?.nextCursor && !allMessages.length
      ? hasNextMessagePage
        ? "本页没有邮件，可翻到下一页"
        : "本页没有邮件"
      : allMessages.length > 0 && hasNextMessagePage
        ? "本页没有符合筛选的邮件，可翻到下一页"
        : emptyMessage
  // 翻页请求是异步的：await 期间用户可能切了文件夹，新列表已经被重置成第 0 页。
  // 用一个作用域指纹确认回来时还是同一份列表，否则晚到的响应会把页码写成 N+1，
  // 而新列表只有 1 页 —— 之后「下一页」永远点不动，列表还显示错页。
  const mailListScope = JSON.stringify([messageListViewScope, debouncedQuery])
  // 阅读位置跟随已提交的搜索和页码。取消防抖中的输入或输入法候选后，
  // 已自动标为已读的邮件仍需按打开时的顺序定位前后封。
  const readerPageScope = React.useMemo(
    () => ({ mailListScope, messagePageIndex }),
    [mailListScope, messagePageIndex]
  )
  // 输入后到防抖请求发出前也要丢弃旧翻页结果，避免重挂载正在显示的列表。
  // 页码变化或切走再返回同一查询时，之前的请求也已过期。只在提交渲染后
  // 更新引用，避免被中断的渲染使仍在显示的页面失效。
  const pageRequestScope = React.useMemo(
    () => ({ readerPageScope, query }),
    [readerPageScope, query]
  )
  const mailListScopeRef = React.useRef(pageRequestScope)
  React.useLayoutEffect(() => {
    mailListScopeRef.current = pageRequestScope
  }, [pageRequestScope])
  const { previousMessage, nextMessage, nextUnread } = React.useMemo<{
    previousMessage?: MailMessage
    nextMessage?: MailMessage
    nextUnread?: MailMessage
  }>(
    () =>
      searchPending
        ? {}
        : {
            ...mailReaderNeighbors(displayedMessages, selectedId, readerPageScope, readerAnchor),
            nextUnread: nextUnreadOnPage(
              displayedMessages,
              selectedId,
              readerPageScope,
              readerAnchor
            ),
          },
    [searchPending, displayedMessages, selectedId, readerPageScope, readerAnchor]
  )
  // 结构化搜索和筛选使用同一套失效条件。标志变更后当前行可能从新结果中消失。
  const listTracksRead = refreshList && mailListUsesFlag(refreshList.queryKey, "read")
  function selectReaderMessage(id: string) {
    // 进入紧凑阅读器后仍允许下一页填充缓存，但不能改写打开邮件时的列表页码。
    if (compactLayout) nextPageRequest.current += 1
    // 当前搜索结果里主动打开的邮件可能在回查后移到下一页，不能按新首页清理。
    if (!searchPending) selectionQueryRef.current = debouncedQuery
    setReaderExternalScope(externalScope)
    // 再次点击已选中的邮件不会改变 selectedId，也应取消尚未打开的草稿或回复。
    composeOpenIntentRef.current?.abort()
    setReaderAnchor((current) => {
      if (
        messageList.isPlaceholderData ||
        !refreshList ||
        !(listTracksRead || mailListUsesFlag(refreshList.queryKey, "starred"))
      )
        return undefined
      const order = displayedMessages.map((row) => row.id)
      // 自动已读等过滤会移除当前行，再次打开同一邮件仍沿用包含它的原行序。
      if (
        !order.includes(id) &&
        current?.scope === readerPageScope &&
        current.id === id &&
        current.order.includes(id)
      )
        return current
      return { scope: readerPageScope, id, order }
    })
    setSelectedId(id)
  }
  // 菜单坐标属于打开它的布局，列表切换单双栏后原位置已失效。
  React.useLayoutEffect(() => {
    setMessageContextMenu(null)
  }, [compactLayout])
  const menuRow = currentMailMenuRow(
    pageActionsReady ? messageContextMenu : null,
    pageRequestScope,
    displayedMessages,
    // 在未读筛选里，右键打开详情后这一行会因自动已读移出列表。
    listTracksRead && selected?.isRead ? selected : undefined
  )
  React.useEffect(() => {
    if (messageContextMenu && !menuRow) setMessageContextMenu(null)
  }, [messageContextMenu, menuRow])
  const messagePageLoading =
    searchPending || messageList.isFetching || (messageList.isPaused && !currentMessagePage)
  // 请求途中断网时，重试仍可填充缓存，但不能在重连后替用户翻页或清空新勾选。
  // 单独记录翻页请求，避免勾选变化影响批量操作和右键菜单的作用域。
  const nextPageRequest = React.useRef(0)
  const compactReaderSelection = compactLayout ? readerSelection : null
  React.useLayoutEffect(() => {
    return () => {
      nextPageRequest.current += 1
    }
  }, [pageRequestScope, selection, messageList.isPaused, compactReaderSelection, compactLayout])

  function toggleCompactSelect(messageId: string, checked: boolean, extend: boolean) {
    if (!canOrganizeCurrentView || selectionDisabled) return
    setSelection((current) =>
      trackMailSelection(
        toggleMailSelection(current, visibleMessageIds, messageId, checked, extend),
        current
      )
    )
  }
  function setMailPageSize(size: MailPageSize) {
    writeMailStorage(MAIL_PAGE_SIZE_KEY, String(size))
    setMessagePageSize(size)
    setMessagePageIndex(0)
    setSelection({ ids: [] })
  }
  function previousMessagePage() {
    if (!hasPreviousMessagePage) return
    setMessagePageIndex((page) => Math.max(0, page - 1))
    setSelection({ ids: [] })
  }
  async function nextMessagePage() {
    if (!hasNextMessagePage || messagePageLoading || !refreshList) return

    const request = ++nextPageRequest.current
    const current = () => nextPageRequest.current === request
    const nextIndex = messagePageIndex + 1
    try {
      // 只使用当前列表已校验的可读页，离线时不等待刷新，也不排队请求新游标。
      const cacheOnly = messageList.isPaused || isMailOffline()
      const next = cacheOnly
        ? messagePages[nextIndex]
        : await loadNextMailPage(
            qc,
            refreshList.queryKey,
            nextIndex,
            current,
            messageList.fetchNextPage
          )
      if (!current()) return
      if (cacheOnly && !next) {
        toast({ title: uiText("下一页尚未缓存，请联网后重试") })
      } else if (next && isNavigableMailPage(next, allowEmptyWithCursor)) {
        setMessagePageIndex(nextIndex)
        setSelection({ ids: [] })
      } else if (next) {
        // 游标已经过期。留在本页，重查总数与分页边界，不清空用户的勾选。
        await qc.invalidateQueries({ queryKey: refreshList.queryKey, exact: true })
      }
    } catch (error) {
      if (!current()) return
      toast({ title: uiText("加载下一页失败"), description: errorMessage(error) })
    }
  }
  async function runBulkAction(action: BulkAction) {
    if (!canOrganizeCurrentView || !pageActionsReady) return
    const ids = selectedIdsOnPage
    if (ids.length === 0) return
    if (action === "delete") {
      const plan = planMailDeletion(visibleMessages, ids)
      const permanent = plan.permanent.length
      const move = plan.move.length
      const allPermanent = permanent === ids.length
      setPendingConfirm({
        operation: "bulk",
        destructive: true,
        title: allPermanent ? "彻底删除所选邮件？" : "删除所选邮件？",
        description: allPermanent
          ? uiMessage("将彻底删除当前选中的 {0} 封邮件，无法恢复。", [permanent])
          : permanent > 0
            ? uiMessage("将永久删除回收站中的 {0} 封邮件，无法恢复。其余 {1} 封将移入回收站。", [
                permanent,
                move,
              ])
            : uiMessage("将把当前选中的 {0} 封邮件移入回收站。", [move]),
        confirmText: allPermanent ? "彻底删除" : permanent ? "确认删除所选邮件" : "删除邮件",
        onConfirm: () => runConfirmedBulkAction(plan, ids),
      })
      return
    }
    await runConfirmedBulkAction(action, ids)
  }
  async function runConfirmedBulkAction(
    action: Exclude<BulkAction, "delete"> | ReturnType<typeof planMailDeletion>,
    ids: string[]
  ) {
    setBulkPending(true)
    const remote =
      mailView === "external" && externalMode === "remote" && externalScope
        ? { id: selectedExternalAccountId, scope: externalScope }
        : undefined
    const settleUnread =
      action === "unread"
        ? autoRead.current.pause(ids.map((id) => mailMessageKey(id, remote)))
        : undefined
    let completedUnread: Set<string> | undefined
    try {
      const accountId = mailView === "external" ? selectedExternalAccountId : undefined
      const result =
        typeof action === "string"
          ? await api.bulkMessageAction(ids, action, accountId)
          : await submitMailDeletion(action, (part, operation) =>
              api.bulkMessageAction(part, operation, accountId)
            )
      if (!matchesBulkReceipt(ids, result)) {
        throw new Error("无法确认批量操作结果，请刷新列表后核对。")
      }
      const change =
        action === "read" || action === "unread"
          ? "read"
          : action === "star" || action === "unstar"
            ? "star"
            : "bulk"
      const finished = finishBulkSelection(selection, ids, result, change)
      if (mailListScopeRef.current === pageRequestScope) {
        setReaderSelection((current) => finished.reader(current, readerSelection))
        setSelection(finished.selection)
      }
      if (action === "unread") {
        completedUnread = new Set([...finished.completed].map((id) => mailMessageKey(id, remote)))
      }
      // 丢弃未使用的正文缓存，仍有读者的正文留给 refreshMailBatch 重取。
      qc.removeQueries({
        queryKey: [MESSAGE_DETAIL_QUERY_KEY],
        type: "inactive",
        predicate: ({ queryKey }) =>
          matchesMailAccount(queryKey) && finished.completed.has(String(queryKey[1])),
      })
      // 缺失或部分失败时邮件可能已被另一端移走，仍要核对全部计数和任务。
      const refresh = result.failed.length || result.missing.length ? "bulk" : change
      const mailboxId = !allMailboxesView && mailView !== "external" ? activeMailboxId : undefined
      await refreshMailBatch(qc, refresh, new Set(ids), mailboxId)
      if (result.failed?.length) {
        toast({
          title: uiMessage("已处理 {0} 封，{1} 封失败，可再试一次", [
            result.updated,
            result.failed.length,
          ]),
          description: result.missing?.length
            ? {
                key: "",
                lines: [
                  uiMessage("另有 {0} 封已不存在，可能已在其它客户端删除", [result.missing.length]),
                  result.error || "",
                ],
              }
            : result.error || undefined,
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
      await refreshMailBatch(qc, "bulk", new Set(ids))
      toast({
        title: uiText(typeof action === "string" ? "批量操作失败" : "请核对邮件位置后再删除"),
        description: errorMessage(error),
      })
    } finally {
      settleUnread?.(completedUnread)
      if (typeof action !== "string") setPendingConfirm(null)
      setBulkPending(false)
    }
  }
  function confirmDeleteMessage(message: MailMessage) {
    // 回收站里的「删除」是永久删除（行 + maildir 文件 + 附件），其它文件夹只是
    // 移入回收站。两者用同一句「将被删除」会让用户在不可恢复的操作前没有警觉。
    const permanent = isTrashFolder(message.folder)
    confirmOnline({
      operation: "message",
      destructive: true,
      title: permanent ? "彻底删除这封邮件？" : "删除这封邮件？",
      description: permanent
        ? uiMessage("邮件“{0}”将从服务器永久删除，无法恢复。", [
            message.subject || uiMessage("无主题"),
          ])
        : uiMessage("邮件“{0}”将移入回收站。", [message.subject || uiMessage("无主题")]),
      confirmText: permanent ? "彻底删除" : "删除邮件",
      onConfirm: () =>
        del.mutate({
          id: message.id,
          mailboxId: message.mailboxId,
          permanent,
          externalAccountId: resolveMessageExternalAccountId(message),
        }),
    })
  }
  function confirmMarkAllRead() {
    if (markAllReadDisabled || !readAction) return
    if ("ids" in readAction) {
      markPageRead.mutate(readAction)
      return
    }
    confirmOnline({
      listKey: localList.queryKey,
      title: uiText("全部标为已读？"),
      description: uiMessage("将把“{0}”中的全部未读邮件标为已读，包括不在当前页的邮件。", [
        localFolderLabel(readAction.folder, language),
      ]),
      confirmText: "全部已读",
      onConfirm: () => markAllRead.mutate(readAction),
    })
  }
  // 取原文或附件期间可能切换邮箱或打开另一封邮件。旧请求不得在新上下文中
  // 打开编辑器，否则原文会配上新邮箱的发件人和签名。
  React.useLayoutEffect(() => {
    return () => {
      composeOpenIntentRef.current?.abort()
    }
  }, [
    pageRequestScope,
    selectedId,
    canReadMail,
    canComposeMail,
    canManageSelectedDrafts,
    canScheduleSelectedMailbox,
    canDownloadAttachments,
    selectedExternalAccount?.mailboxId,
  ])
  const beginComposeIntent = React.useCallback(() => {
    composeOpenIntentRef.current?.abort()
    const controller = new AbortController()
    composeOpenIntentRef.current = controller
    return controller.signal
  }, [])
  const openCompose = React.useCallback(
    (draft?: ComposeDraft, intent = beginComposeIntent()) => {
      if (intent.aborted) return
      if (draft?.isDraft && !canManageSelectedDrafts) return
      if (!draft?.isDraft && !canComposeMail) return
      composeGenerationRef.current += 1
      setComposeDraft(draft || { key: `new-${Date.now()}` })
      setComposeOpen(true)
    },
    [beginComposeIntent, canManageSelectedDrafts, canComposeMail]
  )
  // 列表行对象只有 snippet，没有正文；从右键菜单「回复/转发」时必须先把整封取回来，
  // 否则引用的原文只剩摘要那一百来字（用户实测：转发后正文只剩半句话）。
  async function withFullBody(
    message: MailMessage,
    signal: AbortSignal
  ): Promise<MailMessage | null> {
    if ((message.bodyText || message.bodyHtml) && usableComposeBody(message)) return message
    try {
      const current = await activeComposeDetail(qc, readerQueryKey, message)
      if (signal.aborted) return null
      if (current) return current
      const loaded = message.externalAccountId
        ? await api.externalMessage(message.externalAccountId, message.id, signal)
        : await api.message(message.id, { markRead: false, signal })
      return matchesMailDetail(loaded, message) && validMailRow(loaded) && usableComposeBody(loaded)
        ? loaded
        : null
    } catch {
      // 不能退化成列表行：它只有 snippet，引用出去就是半句话、附件也没有。
      // 返回 null 让调用方明确告诉用户「原文没取到」并停止打开编辑器。
      return null
    }
  }
  // 外部账号的消息在「已发送」里 From 就是账号自己；只拿 mailboxAddress 判断
  // （local 模式是本邮箱地址、remote 模式是显示名）会把自己的地址当成对方，
  // 回复直接发给自己。把账号用户名/授权邮箱一起算进「自己」。
  function selfAddressesFor(message: MailMessage, composeMailboxId?: string): Set<string> {
    const account = message.externalAccountId
      ? externalAccountItems.find((item) => item.id === message.externalAccountId)
      : undefined
    return replySelfAddresses(
      message.mailboxAddress,
      sendableMailboxes.find((mailbox) => mailbox.id === composeMailboxId)?.address,
      account?.username,
      account?.oauthEmail
    )
  }
  const senderForMessage = React.useCallback(
    (message: Pick<MailMessage, "mailboxId" | "externalAccountId">) =>
      messageComposeMailboxId(
        sendableMailboxes,
        activeMailboxId,
        message,
        mailView === "external" ? selectedExternalAccount : null
      ),
    [sendableMailboxes, activeMailboxId, mailView, selectedExternalAccount]
  )
  const sourceMailbox = selected?.mailboxId
  const sourceAccount = selected?.externalAccountId
  // 从邮件头或正文链接写新信只继承发件邮箱，不携带其他收件人、原文、附件或会话标识。
  const composeToAddress = React.useCallback<ComposeToAddress>(
    (to, fields) => {
      if (!sourceMailbox || !canComposeMail) return
      try {
        const mailboxId = senderForMessage({
          mailboxId: sourceMailbox,
          externalAccountId: sourceAccount,
        })
        openCompose({
          key: `address-${Date.now()}`,
          mailboxId,
          to,
          subject: fields?.subject,
          text: fields?.text,
          focusSubject: true,
        })
      } catch (error) {
        toast({ title: uiText("写信失败"), description: errorMessage(error) })
      }
    },
    [sourceMailbox, sourceAccount, canComposeMail, senderForMessage, openCompose]
  )
  const onComposeTo = canComposeMail && sourceMailbox ? composeToAddress : undefined
  function composeToSelectedSenders() {
    if (!canComposeMail || !canOrganizeCurrentView || selectionDisabled || bulkPending) return
    try {
      const target = selectedSenderDraft(visibleMessages, selectedIdsOnPage)
      if (!target || senderForMessage(target) !== target.mailboxId) {
        throw new Error(uiText("无法确认所选邮件的发件邮箱，请刷新后重试。"))
      }
      openCompose({
        key: `senders-${Date.now()}`,
        mailboxId: target.mailboxId,
        bcc: target.bcc,
        focusSubject: true,
      })
    } catch (error) {
      toast({ title: uiText("写信失败"), description: errorMessage(error) })
    }
  }
  async function openReply(message: MailMessage, replyAll = false) {
    if (!canComposeMail) return
    const intent = beginComposeIntent()
    const full = await withFullBody(message, intent)
    if (intent.aborted) return
    if (!full) {
      toast({
        title: uiText("原文加载失败"),
        description: uiText("引用所需的正文没有取到，已取消打开回复。"),
      })
      return
    }
    try {
      const mailboxId = senderForMessage(full)
      openCompose(
        {
          key: `reply-${full.id}-${Date.now()}`,
          mailboxId,
          ...replyRecipients(full, selfAddressesFor(full, mailboxId), replyAll),
          subject: withPrefix(full.subject, "Re:"),
          inReplyTo: full.messageId,
          references: [full.references, full.messageId].filter(Boolean).join(" "),
          ...(await quoteMessage(full, "reply", language)),
        },
        intent
      )
    } catch (error) {
      if (!intent.aborted) toast({ title: uiText("回复失败"), description: errorMessage(error) })
    }
  }
  function openReplyAll(message: MailMessage) {
    return openReply(message, true)
  }
  // 列表摘要已知有附件时，下载模块和正文并行加载。以最终明细为准，
  // 包括摘要没有标记的附件和声明有附件但缺明细的邮件。
  function prepareComposeAttachments(row: MailMessage, intent: AbortSignal) {
    const load = () => import("@/lib/mail-attachment-download")
    const pending = row.hasAttachments || row.attachments?.length ? load() : undefined
    // 正文失败或操作取消时可能不会消费预加载结果。
    void pending?.catch(() => undefined)
    return async (detail: MailMessage) => {
      if (
        !detail.hasAttachments &&
        (detail.attachments == null ||
          (Array.isArray(detail.attachments) && !detail.attachments.length))
      ) {
        return { files: [], missing: [], detailUnavailable: false }
      }
      const { attachmentFilesFromMessage } = await (pending ?? load())
      return attachmentFilesFromMessage(
        detail,
        canDownloadAttachments,
        fetch,
        intent,
        externalAccountItems.find((account) => account.id === detail.externalAccountId)
      )
    }
  }
  async function openForward(message: MailMessage) {
    if (!canComposeMail) return
    const intent = beginComposeIntent()
    const loadAttachments = prepareComposeAttachments(message, intent)
    try {
      const full = await withFullBody(message, intent)
      if (intent.aborted) return
      if (!full) {
        toast({
          title: uiText("原文加载失败"),
          description: uiText("引用所需的正文和附件没有取到，已取消打开转发。"),
        })
        return
      }
      const mailboxId = senderForMessage(full)
      // 转发必须带上原附件；只复制正文会让「转发发票」变成一封没有发票的信。
      // 个别附件下载失败时仍然打开编辑器并提示缺了哪些，而不是整封转发失败。
      const { files, missing, detailUnavailable } = await loadAttachments(full)
      if (intent.aborted) return
      openCompose(
        {
          key: `forward-${full.id}-${Date.now()}`,
          mailboxId,
          subject: withPrefix(full.subject, "Fwd:"),
          ...(await quoteMessage(full, "forward", language)),
          files,
          missingAttachments: missing,
          attachmentsDetailUnavailable: detailUnavailable,
        },
        intent
      )
    } catch (error) {
      if (intent.aborted) return
      toast({ title: uiText("转发失败"), description: errorMessage(error) })
    }
  }
  async function openDraft(message: MailMessage) {
    if (!canManageSelectedDrafts) return
    const intent = beginComposeIntent()
    const loadAttachments = prepareComposeAttachments(message, intent)
    const mailboxId = message.mailboxId || activeMailboxId
    try {
      if (!mailboxId || !sendableMailboxes.some((item) => item.id === mailboxId)) {
        throw new Error(uiText("请先选择草稿所属邮箱。"))
      }
      const loaded = await loadDraftForEditing(
        intent,
        (signal) => api.message(message.id, { markRead: false, signal }),
        canScheduleSelectedMailbox
          ? () => draftHasSchedule(qc, mailboxId, message.id, api.scheduledSends)
          : undefined
      )
      if (intent.aborted) return
      if (loaded.scheduled) {
        toast({
          title: uiText("这封草稿已在待发送队列中"),
          description: uiText("请先取消定时发送，再继续编辑。"),
        })
        setSelectedMailboxId(mailboxId)
        resetMessageSearch()
        setScheduledStatusFilter("all")
        setScheduledPageIndex(0)
        openScheduled()
        return
      }
      const { detail } = loaded
      if (!matchesDraft(detail, mailboxId, message.id)) {
        throw new Error(uiText("无法确认草稿版本，请重试。"))
      }
      if (!usableComposeBody(detail)) throw new Error(uiText("草稿正文加载失败，请重试。"))
      const to = draftRecipientInput(detail.to)
      const cc = draftRecipientInput(detail.cc)
      const bcc = draftRecipientInput(detail.bcc)
      const { files, missing, detailUnavailable } = await loadAttachments(detail)
      if (intent.aborted) return
      openCompose(
        {
          key: `draft-${detail.id}-${Date.now()}`,
          id: detail.id,
          mailboxId: detail.mailboxId,
          to,
          cc,
          bcc,
          subject: detail.subject === "(无主题)" ? "" : detail.subject,
          text: detail.bodyText || "",
          html: detail.bodyHtml || undefined,
          inReplyTo: detail.inReplyTo,
          references: detail.references,
          imapModseq: detail.imapModseq,
          attachmentIds: draftAttachmentIds(detail),
          files,
          missingAttachments: missing,
          attachmentsDetailUnavailable: detailUnavailable,
          isDraft: true,
        },
        intent
      )
      setSelectedId(null)
    } catch (error) {
      if (intent.aborted) return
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
  function openMessageContextMenu(event: MailContextTrigger, message: MailMessage) {
    // 远端直连模式的 id 是服务端 UID，删除/移动这些本地接口处理不了；
    // 本地存储模式导入的邮件就是普通本地邮件，右键菜单要能用。
    if (mailView === "external" && !externalMessagesStoredLocally) return
    event.preventDefault()
    event.stopPropagation()
    // 窄屏、紧凑布局和键盘菜单都留在当前列表位置。
    if (!compactLayout && "clientX" in event && message.folder !== "Drafts") {
      selectReaderMessage(message.id)
    }
    setMessageContextMenu({ scope: pageRequestScope, message, ...contextMenuAnchorPoint(event) })
  }
  function closeMessageContextMenu() {
    setMessageContextMenu(null)
  }
  function openMessageMenuAt(x: number, y: number, message: MailMessage) {
    // 长按计时器可能在输入关键词前就已启动。
    if (searchPending || mailListScopeRef.current !== pageRequestScope) return
    if (mailView === "external" && !externalMessagesStoredLocally) return
    setMessageContextMenu({ scope: pageRequestScope, message, x, y })
  }
  function suppressSidebarTouchMenu(event: MailContextTrigger) {
    return isTouchContextMenu(event, touchGestureRef.current !== null || !tapAllowed())
  }
  function openSidebarContextMenu(event: MailContextTrigger, item: MailMenuItem | null) {
    if (!item && !canEditFolders) return
    event.preventDefault()
    event.stopPropagation()
    if (suppressSidebarTouchMenu(event)) return
    const point = contextMenuAnchorPoint(event)
    openSidebarContextMenuAt(item, point.x, point.y)
  }
  function handleFolderContextMenuKeyDown(event: React.KeyboardEvent, item: MailMenuItem | null) {
    if (isContextMenuKey(event)) openSidebarContextMenu(event, item)
  }
  function closeSidebarContextMenu() {
    setSidebarContextMenu(null)
  }
  function openLabelContextMenu(event: MailContextTrigger, label: MailLabel | null) {
    if (!canManageSelectedLabels) return
    event.preventDefault()
    event.stopPropagation()
    if (suppressSidebarTouchMenu(event)) return
    const point = contextMenuAnchorPoint(event)
    openLabelContextMenuAt(label, point.x, point.y)
  }
  function closeLabelContextMenu() {
    setLabelContextMenu(null)
  }
  function handleLabelContextMenuKeyDown(event: React.KeyboardEvent, label: MailLabel | null) {
    if (isContextMenuKey(event)) openLabelContextMenu(event, label)
  }
  function openExternalAccountContextMenu(event: MailContextTrigger, account: ExternalImapAccount) {
    event.preventDefault()
    event.stopPropagation()
    if (suppressSidebarTouchMenu(event)) return
    const point = contextMenuAnchorPoint(event)
    openExternalAccountContextMenuAt(account, point.x, point.y)
  }
  function closeExternalAccountContextMenu() {
    setExternalAccountContextMenu(null)
  }
  function confirmDeleteExternalAccount(account: ExternalImapAccount) {
    confirmOnline({
      operation: "account",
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
    setExpandedExternalAccountId(account.id)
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
    if (expandedExternalAccountId === account.id) {
      setExpandedExternalAccountId("")
      return
    }
    if (isMobile) {
      setExpandedExternalAccountId(account.id)
      return
    }
    if (selectedExternalAccountId !== account.id || mailView !== "external") {
      openExternalFolder(account, "INBOX")
    } else {
      setExpandedExternalAccountId(account.id)
    }
  }
  function reorderCustomFolder(draggedId: string, target: FolderDropTarget) {
    if (!canEditFolders || reorderFolders.isPending) return
    const dragged = directoryFolders?.find((item) => item.id === draggedId)
    if (!dragged || !isCustomMailFolder(dragged)) return
    const menuWithoutDragged = mailMenuItems.filter(
      (item) => !(item.type === "folder" && item.folderId === draggedId)
    )
    let insertIndex = menuWithoutDragged.length
    if (target.edge !== "end") {
      const targetIndex = menuWithoutDragged.findIndex((item) => item.key === target.key)
      if (targetIndex < 0 || !isCustomMenuFolder(menuWithoutDragged[targetIndex])) return
      insertIndex = target.edge === "before" ? targetIndex : targetIndex + 1
    }
    const draggedMenuItem: MailMenuItem = {
      type: "folder",
      key: dragged.id,
      folderId: dragged.id,
      folderName: dragged.name,
      label: dragged.name,
      icon: folderIcons[dragged.role] || <Inbox className="h-4 w-4" />,
      count: dragged.name === "Drafts" ? dragged.totalCount : dragged.unreadCount,
      custom: true,
      order: dragged.sortOrder,
    }
    const nextMenu = [...menuWithoutDragged]
    nextMenu.splice(insertIndex, 0, draggedMenuItem)
    const nextFolders = assignCustomFolderOrders(nextMenu)
    const previousFolders = mailMenuItems.filter(isCustomMenuFolder)
    if (nextFolders.every((item, index) => item.id === previousFolders[index]?.folderId)) return
    reorderFolders.mutate({ mailboxId: activeMailboxId, items: nextFolders })
  }
  function reorderLabel(draggedId: string, target: LabelDropTarget) {
    if (!canManageSelectedLabels || reorderLabels.isPending) return
    const next = reorderByDrop(labelItems, draggedId, target)
    if (!next) return
    reorderLabels.mutate({ mailboxId: activeMailboxId, labelIds: next.map((item) => item.id) })
  }
  function confirmDeleteFolder(item: MailMenuItem) {
    if (item.type !== "folder" || !item.custom) return
    confirmOnline({
      operation: "folder",
      destructive: true,
      title: uiMessage("删除文件夹“{0}”？", [item.folderName]),
      description: uiText("文件夹内的邮件会移回收件箱，不会被删除。"),
      confirmText: "删除文件夹",
      onConfirm: () => deleteFolder.mutate({ item, mailboxId: activeMailboxId }),
    })
  }
  function confirmDeleteLabel(label: MailLabel) {
    // 删除标签会从所有邮件上摘掉它，且没有撤销入口；以前排序模式里点一下垃圾桶
    // 就直接删了，误点只能逐封重新打标。与文件夹删除同一套确认弹窗。
    confirmOnline({
      operation: "label",
      destructive: true,
      title: uiMessage("删除标签“{0}”？", [label.name]),
      description: uiText("标签会从所有邮件上移除，邮件本身不会被删除。"),
      confirmText: "删除标签",
      onConfirm: () => deleteLabel.mutate({ mailboxId: activeMailboxId, id: label.id }),
    })
  }
  const {
    start: handleFolderDragStart,
    over: handleFolderDragOver,
    drop: handleFolderDrop,
  } = useReorderableDrag<MailMenuItem, FolderDropTarget>({
    draggingId: draggingFolderId,
    disabled: reorderFolders.isPending,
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
    disabled: reorderLabels.isPending,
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
    disabled: reorderExternalAccounts.isPending,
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
  function openSidebarContextMenuAt(item: MailMenuItem | null, x: number, y: number) {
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
  // 跨到桌面时 Sheet 会卸载，先清除它的打开状态和菜单。
  React.useLayoutEffect(() => {
    if (!isMobile) {
      if (!mobileSidebarOpen) return
      setMobileSidebarOpen(false)
    } else if (mobileSidebarOpen) {
      return
    }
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
    kind: "folder" | "folder-group" | "label" | "label-group" | "external",
    id: string,
    canDrag = true
  ) {
    // 多指手势（缩放/双指点击）不应继续长按候选：第二指落下就取消计时器。
    if (event.touches.length !== 1) {
      clearTouchGesture()
      return
    }
    if ((kind === "label" || kind === "label-group") && !canManageSelectedLabels) return
    if (kind === "folder-group" && !canEditFolders) return
    const sorting =
      kind === "folder"
        ? reorderFolders.isPending
        : kind === "label"
          ? reorderLabels.isPending
          : kind === "external" && reorderExternalAccounts.isPending
    canDrag &&= !sorting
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
    if (gesture.kind === "label-group" || gesture.kind === "folder-group") {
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
    if (distance <= 14) {
      gesture.drop = undefined
      if (gesture.kind === "folder") setFolderDropTarget(null)
      if (gesture.kind === "label") setLabelDropTarget(null)
      if (gesture.kind === "external") setExternalAccountDropTarget(null)
      return
    }
    // 滚动拦截由 beginTouchGesture 里挂的原生非 passive touchmove 完成；
    // React 的 touchmove 是 passive 的，这里再 preventDefault 只会刷控制台警告。
    gesture.moved = true
    const target = document.elementFromPoint(touch.clientX, touch.clientY) as Element | null
    const selector =
      gesture.kind === "folder"
        ? "[data-touch-folder-sort]"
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
    if (gesture.drop?.id === targetID && gesture.drop.edge === edge) return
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
    } else if (gesture.kind === "folder-group") {
      openSidebarContextMenuAt(null, gesture.startX, gesture.startY)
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
      toggleRead(message)
      return
    }
    if (action === "star") {
      toggleStar(message)
      return
    }
    if (action === "archive") {
      moveMessageToFolder(message, isArchiveFolder(message.folder) ? "Inbox" : "Archive")
      return
    }
    if (action === "trash") {
      moveMessageToFolder(message, "Trash")
      return
    }
    if (action === "spam") {
      moveMessageToFolder(message, "Spam")
      return
    }
    if (action === "notspam" || action === "untrash") {
      moveMessageToFolder(message, "Inbox")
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
    if (mailView === "external" && (!externalMessagesStoredLocally || !externalAccountId)) return
    move.mutate({
      id: message.id,
      mailboxId: message.mailboxId,
      folder: folderName,
      // 外部视图移动必须带账号，后端才会把 Spam/Trash/Archive 解析成
      // 该账号的镜像文件夹；漏了会落到普通文件夹并从外部视图消失。
      externalAccountId,
    })
  }
  async function allowSender(message: MailMessage) {
    if (!canManageBlocked) return
    try {
      const item = await allowMessageSender(message, sendableMailboxes, api.createAllowedSender)
      toast({
        title: uiText("已加入白名单"),
        description: item.removedOpposite
          ? uiMessage("{0}（该地址原在拦截列表中，已自动移出）", [item.email])
          : item.email,
      })
    } catch (error) {
      toast({ title: uiText("加入白名单失败"), description: errorMessage(error) })
    } finally {
      // 写入与移除冲突条目都可能早于回读失败，两个名单都需要重新核对。
      void invalidateMailQueries(
        qc,
        (key) => key[0] === "blocked-senders" || key[0] === "allowed-senders"
      )
    }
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
    if (!canViewAudit || !message.sendQueueId || readerSelection?.id !== message.id) return
    sendQueueAuditFocus.current = {
      source: document.activeElement instanceof HTMLElement ? document.activeElement : null,
      closing: false,
    }
    setSendQueueAuditTarget({
      id: message.sendQueueId,
      source: readerSelection,
      subject: message.subject || message.sendQueueId,
    })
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
    if (message?.folder === "Drafts" && canEditDrafts) {
      void openDraft(message)
      return
    }
    selectReaderMessage(messageId)
  }
  async function refreshMail() {
    return refreshMailView(true)
  }
  async function refreshMailView(syncExternal: boolean) {
    if (refreshing || autoRefreshing) return
    setRefreshing(true)
    try {
      // 在外部邮箱里点刷新 = 立刻同步一次，不用等后台 5 分钟轮询。
      // 远端直连模式没有本地库，同步接口会直接报错，所以只对 local 模式调。
      const externalAccount =
        syncExternal && mailView === "external"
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
        refreshSyncedMail(qc, true),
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
  function navigateToProfile(path: string) {
    if (closeBeforeNavigation.current) closeBeforeNavigation.current(() => navigate(path))
    else navigate(path)
  }
  function openSettings() {
    navigateToProfile("/profile")
  }
  // 搜索输入、阅读和轮询状态变化不重建侧栏。事件始终使用最近一次提交的拖拽状态和权限。
  const sidebarActions = {
    handleLabelDragStart,
    handleLabelDragOver,
    handleLabelDrop,
    clearLabelDragState,
    openLabelContextMenu,
    handleLabelContextMenuKeyDown,
    openLabel,
    handleFolderDragStart,
    handleFolderDragOver,
    handleFolderDrop,
    openSidebarContextMenu,
    handleFolderContextMenuKeyDown,
    beginTouchGesture,
    moveTouchGesture,
    endTouchGesture,
    clearFolderDragState,
    clearTouchGesture,
    activateSidebarItem,
    tapAllowed,
  }
  const sidebarHandlers = React.useRef(sidebarActions)
  React.useLayoutEffect(() => {
    sidebarHandlers.current = sidebarActions
  })
  const { systemRows, customRows } = React.useMemo(() => {
    const renderMailMenuItem = (item: MailMenuItem) => (
      <SidebarMenuItem
        key={item.key}
        className="select-none [-webkit-touch-callout:none]"
        data-touch-folder={item.key}
        data-touch-folder-sort={isCustomMenuFolder(item) ? "" : undefined}
        draggable={
          !isMobile &&
          item.type === "folder" &&
          item.custom &&
          canEditFolders &&
          !reorderFolders.isPending &&
          !sidebarCollapsed
        }
        onDragStart={(event) => sidebarHandlers.current.handleFolderDragStart(event, item)}
        onDragOver={(event) => {
          if (isCustomMenuFolder(item)) sidebarHandlers.current.handleFolderDragOver(event, item)
          else setFolderDropTarget(null)
        }}
        onDragLeave={() => {
          if (folderDropTarget?.key === item.key) setFolderDropTarget(null)
        }}
        onDrop={(event) => {
          if (isCustomMenuFolder(item)) sidebarHandlers.current.handleFolderDrop(event, item)
        }}
        onDragEnd={() => sidebarHandlers.current.clearFolderDragState()}
        onContextMenu={(event) => sidebarHandlers.current.openSidebarContextMenu(event, item)}
        onKeyDown={(event) => sidebarHandlers.current.handleFolderContextMenuKeyDown(event, item)}
        onTouchStart={(event) =>
          sidebarHandlers.current.beginTouchGesture(
            event,
            "folder",
            item.type === "folder" ? item.folderId : item.key,
            item.type === "folder" && item.custom && canEditFolders && !sidebarCollapsed
          )
        }
        onTouchMove={(event) => sidebarHandlers.current.moveTouchGesture(event)}
        onTouchEnd={(event) => sidebarHandlers.current.endTouchGesture(event)}
        onTouchCancel={() => sidebarHandlers.current.clearTouchGesture()}
      >
        <MailSidebarButton
          collapsed={sidebarCollapsed}
          label={isCustomMenuFolder(item) ? item.label : uiText(item.label)}
          count={item.count}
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
            item.type === "folder" &&
              item.custom &&
              canEditFolders &&
              !reorderFolders.isPending &&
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
            if (sidebarHandlers.current.tapAllowed())
              sidebarHandlers.current.activateSidebarItem(item)
          }}
        >
          {item.icon}
        </MailSidebarButton>
      </SidebarMenuItem>
    )
    const systemRows: React.ReactNode[] = []
    const customRows: React.ReactNode[] = []
    for (const item of mailMenuItems) {
      const rows = isCustomMenuFolder(item) ? customRows : systemRows
      rows.push(renderMailMenuItem(item))
    }
    return { systemRows, customRows }
  }, [
    mailMenuItems,
    isMobile,
    canEditFolders,
    reorderFolders.isPending,
    sidebarCollapsed,
    folderDropTarget,
    draggingFolderId,
    mailView,
    folder,
  ])

  const activeLabelId = mailView === "label" ? selectedLabelId : null
  const labelRows = React.useMemo(() => {
    if (labelsCollapsed) return null
    return labelItems.map((label) => {
      return (
        <SidebarMenuItem
          key={label.id}
          className="select-none [-webkit-touch-callout:none]"
          data-touch-label={label.id}
          draggable={
            !isMobile && canManageSelectedLabels && !reorderLabels.isPending && !sidebarCollapsed
          }
          onDragStart={(event) => sidebarHandlers.current.handleLabelDragStart(event, label)}
          onDragOver={(event) => sidebarHandlers.current.handleLabelDragOver(event, label)}
          onDragLeave={() => {
            if (labelDropTarget?.id === label.id) setLabelDropTarget(null)
          }}
          onDrop={(event) => sidebarHandlers.current.handleLabelDrop(event, label)}
          onDragEnd={() => sidebarHandlers.current.clearLabelDragState()}
          onContextMenu={(event) => sidebarHandlers.current.openLabelContextMenu(event, label)}
          onKeyDown={(event) => sidebarHandlers.current.handleLabelContextMenuKeyDown(event, label)}
          onTouchStart={(event) =>
            sidebarHandlers.current.beginTouchGesture(event, "label", label.id)
          }
          onTouchMove={(event) => sidebarHandlers.current.moveTouchGesture(event)}
          onTouchEnd={(event) => sidebarHandlers.current.endTouchGesture(event)}
          onTouchCancel={() => sidebarHandlers.current.clearTouchGesture()}
        >
          <MailSidebarButton
            collapsed={sidebarCollapsed}
            label={label.name}
            isActive={activeLabelId === label.id}
            className={cn(
              canManageSelectedLabels &&
                !reorderLabels.isPending &&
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
              if (sidebarHandlers.current.tapAllowed()) sidebarHandlers.current.openLabel(label.id)
            }}
          >
            <span className="flex w-4 shrink-0 items-center justify-center">
              <span
                className="h-2.5 w-2.5 rounded-[2px]"
                style={{ backgroundColor: labelDotColor(label) }}
              />
            </span>
          </MailSidebarButton>
        </SidebarMenuItem>
      )
    })
  }, [
    labelsCollapsed,
    labelItems,
    isMobile,
    canManageSelectedLabels,
    reorderLabels.isPending,
    sidebarCollapsed,
    labelDropTarget,
    draggingLabelId,
    activeLabelId,
  ])

  // 手机端菜单必须留在 Sheet 内部，否则 Radix 模态层会把 Sheet 外的点击吃掉。
  // 同一个节点在桌面渲染在根节点、手机渲染在侧栏里，保证两种布局各只有一份。
  const sidebarContextMenuNode = sidebarContextMenu &&
    (sidebarContextMenu.item || canEditFolders) && (
      <MailMenuBoundary onClose={closeSidebarContextMenu} scrollArmDelayMs={250}>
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
            void refreshMailView(false)
          }}
          onRename={(item) => {
            closeSidebarContextMenu()
            if (item.type === "folder")
              setFolderRename({ mailboxId: activeMailboxId, item, name: item.folderName })
          }}
          onCreateFolder={() => {
            closeSidebarContextMenu()
            setFolderDialog({ mailboxId: activeMailboxId })
          }}
          onDelete={(item) => {
            closeSidebarContextMenu()
            confirmDeleteFolder(item)
          }}
        />
      </MailMenuBoundary>
    )

  const externalAccountContextMenuNode = externalAccountContextMenu && (
    <MailMenuBoundary onClose={closeExternalAccountContextMenu}>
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
          const options = externalFolderOptions(account.id)
          if (options.enabled)
            void qc.fetchQuery({ ...options, staleTime: 0 }).catch((error: unknown) => {
              toast({
                title: uiText("刷新文件夹失败"),
                description: uiText("{0}：{1}。请重试刷新文件夹。", [
                  externalAccountLabel(account),
                  errorMessage(error),
                ]),
                variant: "destructive",
              })
            })
        }}
        onSettings={() => {
          closeExternalAccountContextMenu()
          navigateToProfile("/profile?tab=mailboxes")
        }}
        onDelete={() => {
          if (!externalAccountContextMenu) return
          const account = externalAccountContextMenu.account
          closeExternalAccountContextMenu()
          confirmDeleteExternalAccount(account)
        }}
      />
    </MailMenuBoundary>
  )

  const renderPalette = (trigger?: React.ComponentProps<typeof CommandPalette>["trigger"]) => (
    <CommandPalette
      trigger={trigger}
      sidebarCollapsed={sidebarCollapsed}
      disabled={composeOpen}
      mail={{
        items: canReadMail && hasMailboxes ? mailMenuItems : [],
        onOpen: activateSidebarItem,
        searchInput: canReadMail && hasMailboxes ? searchInput : undefined,
        onCompose: canComposeMail ? () => openCompose() : undefined,
      }}
    />
  )
  const sidebarContent = (
    <Sidebar collapsible="none" collapsed={sidebarCollapsed} className="w-full">
      <SidebarHeader>
        <AccountHeader
          collapsed={sidebarCollapsed}
          name={me.data?.user.displayName || selectedMailbox?.address || "LapisMail"}
          email={me.data?.user.email || selectedMailbox?.address}
          avatarUrl={me.data?.user.avatarUrl}
          action="settings"
          onAction={openSettings}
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
              className={mailReaderActionClassName}
              onClick={copyCurrentMailbox}
              disabled={!selectedMailbox}
              aria-label={uiText("复制邮箱地址")}
              title={uiText("复制邮箱地址")}
            >
              <Copy aria-hidden="true" />
            </Button>
          )}
        </div>
        {canComposeMail && (
          <Button
            className="mt-2 min-w-0 w-full max-w-full"
            size={sidebarCollapsed ? "icon" : "lg"}
            aria-label={uiText("写邮件")}
            title={uiText("写邮件")}
            onClick={() => openCompose()}
            disabled={!selectedMailbox && !allMailboxesView}
          >
            {sidebarCollapsed ? (
              <PencilLine aria-hidden="true" />
            ) : (
              <ActionLabel icon={PencilLine}>{uiText("写邮件")}</ActionLabel>
            )}
          </Button>
        )}
      </SidebarHeader>
      <SidebarContent>
        <SidebarGroup>
          {!sidebarCollapsed && (
            <SidebarGroupHeading>
              <SidebarGroupLabel>{uiText("邮件")}</SidebarGroupLabel>
            </SidebarGroupHeading>
          )}
          <SidebarGroupContent>
            <SidebarMenu>{systemRows}</SidebarMenu>
            {folders.isLoading && <FolderSkeleton />}
          </SidebarGroupContent>
        </SidebarGroup>
        {externalImapEnabled && (
          <SidebarGroup>
            {!sidebarCollapsed && (
              <MailSidebarGroupHeading
                label={uiText("外部邮箱")}
                collapsed={externalCollapsed}
                onClick={() => setExternalCollapsed((value) => !value)}
              >
                {reorderExternalAccounts.isPending && <SidebarSortStatus />}
              </MailSidebarGroupHeading>
            )}
            <SidebarGroupContent>
              {!externalCollapsed && (
                <SidebarMenu>
                  {externalAccountItems.map((account) => {
                    const expanded = expandedExternalAccountId === account.id
                    const showFolders = expanded && !sidebarCollapsed
                    const activeAccount =
                      mailView === "external" && selectedExternalAccountId === account.id
                    // 目录可见时只标记当前目录，收起或目录不可用时由账号行表示选中。
                    const activeFolder =
                      activeAccount && showFolders && sidebarFolderItems
                        ? selectedExternalFolderItem?.name
                        : undefined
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
                            isActive={activeAccount && activeFolder === undefined}
                            aria-expanded={sidebarCollapsed ? undefined : expanded}
                            draggable={
                              !isMobile &&
                              !sidebarCollapsed &&
                              !reorderExternalAccounts.isPending &&
                              externalAccountItems.length > 1
                            }
                            onDragStart={(event) => handleExternalAccountDragStart(event, account)}
                            onDragOver={(event) => handleExternalAccountDragOver(event, account)}
                            onDrop={(event) => handleExternalAccountDrop(event, account)}
                            onDragEnd={clearExternalAccountDragState}
                            className={cn(
                              !sidebarCollapsed &&
                                !reorderExternalAccounts.isPending &&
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
                            onKeyDown={(event) => {
                              if (isContextMenuKey(event)) {
                                openExternalAccountContextMenu(event, account)
                              }
                            }}
                          >
                            <Mail className="h-4 w-4" />
                            {!sidebarCollapsed && (
                              <>
                                <span className="min-w-0 flex-1">
                                  <span className="block truncate leading-4">
                                    {externalAccountLabel(account)}
                                  </span>
                                  <span className="block truncate text-xs font-normal leading-4 text-muted-foreground">
                                    {externalAccountSubtitle(account)}
                                  </span>
                                </span>
                                <ChevronDown
                                  aria-hidden="true"
                                  className={cn(!expanded && "-rotate-90")}
                                />
                              </>
                            )}
                          </SidebarMenuButton>
                        </SidebarMenuItem>
                        {showFolders && sidebarFolderStatus && (
                          <SidebarMenuItem className="space-y-1 py-1 pl-8 pr-2">
                            <p role="status" className="text-xs text-muted-foreground">
                              {sidebarFolderStatus}
                            </p>
                            {!sidebarFolders.isPaused && (
                              <MailStateButton
                                type="button"
                                icon={RotateCcw}
                                aria-busy={sidebarFolders.isFetching}
                                disabled={sidebarFolders.isFetching}
                                onClick={() =>
                                  void sidebarFolders.refetch({ cancelRefetch: false })
                                }
                              >
                                {uiText("重试")}
                              </MailStateButton>
                            )}
                          </SidebarMenuItem>
                        )}
                        {showFolders &&
                          sidebarFolderItems?.map((item) => (
                            <SidebarMenuItem key={`${account.id}-${item.name}`}>
                              <MailSidebarButton
                                collapsed={sidebarCollapsed}
                                label={externalFolderLabel(item)}
                                count={item.unreadCount}
                                isActive={activeFolder === item.name}
                                onClick={() => openExternalFolder(account, item.name)}
                              >
                                {folderIcons[item.role.toLowerCase()] || (
                                  <Inbox className="h-4 w-4" />
                                )}
                              </MailSidebarButton>
                            </SidebarMenuItem>
                          ))}
                        {showFolders && sidebarFolders.isLoading && <FolderSkeleton />}
                      </React.Fragment>
                    )
                  })}
                  {!sidebarCollapsed && mailView !== "external" && externalMailAccounts.isError && (
                    <Button
                      variant="ghost"
                      size="sm"
                      className={cn("min-w-0 max-w-full", mailReaderActionClassName)}
                      aria-busy={externalMailAccounts.isFetching}
                      disabled={externalMailAccounts.isFetching}
                      onClick={() => void externalMailAccounts.refetch()}
                    >
                      <ActionLabel
                        icon={RotateCcw}
                        pendingText={
                          externalMailAccounts.isFetching
                            ? `${uiText("外部邮箱")} · ${uiText("重试")}`
                            : undefined
                        }
                      >
                        {`${uiText("外部邮箱")} · ${uiText("重试")}`}
                      </ActionLabel>
                    </Button>
                  )}
                  {!sidebarCollapsed &&
                    externalMailAccounts.isSuccess &&
                    externalAccountItems.length === 0 && (
                      <div className="py-2 pl-8 pr-3 text-sm text-muted-foreground">
                        {uiText("暂无外部邮箱")}
                      </div>
                    )}
                </SidebarMenu>
              )}
            </SidebarGroupContent>
          </SidebarGroup>
        )}
        <SidebarGroup>
          {!sidebarCollapsed && (
            <MailSidebarGroupHeading
              label={uiText("文件夹")}
              collapsed={foldersCollapsed}
              aria-haspopup={canEditFolders ? "menu" : undefined}
              onClick={() => {
                if (tapAllowed()) setFoldersCollapsed((value) => !value)
              }}
              onContextMenu={(event) => openSidebarContextMenu(event, null)}
              onKeyDown={(event) => handleFolderContextMenuKeyDown(event, null)}
              onTouchStart={(event) => beginTouchGesture(event, "folder-group", "", false)}
              onTouchMove={moveTouchGesture}
              onTouchEnd={endTouchGesture}
              onTouchCancel={clearTouchGesture}
            >
              {canEditFolders && (
                <SidebarCreateButton
                  kind="folder"
                  onClick={() => setFolderDialog({ mailboxId: activeMailboxId })}
                />
              )}
              {reorderFolders.isPending && <SidebarSortStatus />}
            </MailSidebarGroupHeading>
          )}
          <SidebarGroupContent>
            {!foldersCollapsed && (
              <SidebarMenu>
                {customRows}
                {!sidebarCollapsed && !folders.isLoading && customRows.length === 0 && (
                  <div className="py-2 pl-8 pr-3 text-sm text-muted-foreground">
                    {uiText("暂无自定义文件夹")}
                  </div>
                )}
              </SidebarMenu>
            )}
          </SidebarGroupContent>
        </SidebarGroup>
        {canReadMail && (
          <SidebarGroup>
            {!sidebarCollapsed && (
              <MailSidebarGroupHeading
                label={uiText("标签")}
                collapsed={labelsCollapsed}
                aria-haspopup={canManageSelectedLabels ? "menu" : undefined}
                onClick={() => {
                  if (tapAllowed()) setLabelsCollapsed((value) => !value)
                }}
                onContextMenu={(event) => openLabelContextMenu(event, null)}
                onKeyDown={(event) => handleLabelContextMenuKeyDown(event, null)}
                onTouchStart={(event) => beginTouchGesture(event, "label-group", "", false)}
                onTouchMove={moveTouchGesture}
                onTouchEnd={endTouchGesture}
                onTouchCancel={clearTouchGesture}
              >
                {reorderLabels.isPending && <SidebarSortStatus />}
                {canManageSelectedLabels && (
                  <SidebarCreateButton
                    kind="label"
                    onClick={() => setLabelDialog({ mailboxId: activeMailboxId })}
                  />
                )}
              </MailSidebarGroupHeading>
            )}
            <SidebarGroupContent>
              <SidebarMenu>
                {labelRows}
                {!labelsCollapsed &&
                  !sidebarCollapsed &&
                  createLabel.isPending &&
                  createLabel.variables.dialog.mailboxId === activeMailboxId &&
                  !labelItems.some((item) => item.name === createLabel.variables.name) && (
                    <SidebarMenuItem
                      role="status"
                      className="truncate px-2 py-1 text-sm text-muted-foreground"
                    >
                      {uiText("正在创建标签“{0}”…", [createLabel.variables.name])}
                    </SidebarMenuItem>
                  )}
                {!labelsCollapsed &&
                  !sidebarCollapsed &&
                  !createLabel.isPending &&
                  !labels.isLoading &&
                  labelItems.length === 0 && (
                    <div className="px-2 py-1 text-xs text-muted-foreground">
                      {uiText("暂无标签")}
                    </div>
                  )}
              </SidebarMenu>
              {labels.isLoading && <FolderSkeleton />}
            </SidebarGroupContent>
          </SidebarGroup>
        )}
      </SidebarContent>
      <SidebarFooter>
        {!isMobile && (
          <>
            {renderPalette("sidebar")}
            <SidebarCollapse collapsed={sidebarCollapsed} onClick={toggleSidebar} />
          </>
        )}
        <SidebarAccountActions collapsed={sidebarCollapsed} />
      </SidebarFooter>
      {canManageSelectedLabels && labelContextMenu && (
        <MailMenuBoundary onClose={closeLabelContextMenu}>
          <LabelContextMenu
            state={labelContextMenu}
            onClose={closeLabelContextMenu}
            onCreate={() => {
              closeLabelContextMenu()
              if (canManageSelectedLabels) setLabelDialog({ mailboxId: activeMailboxId })
            }}
            onOpen={(label) => {
              closeLabelContextMenu()
              openLabel(label.id)
            }}
            onRefresh={() => {
              closeLabelContextMenu()
              void refreshMailView(false)
            }}
            onRename={(label) => {
              closeLabelContextMenu()
              setLabelRename({ mailboxId: activeMailboxId, label, name: label.name })
            }}
            onDelete={(label) => {
              closeLabelContextMenu()
              confirmDeleteLabel(label)
            }}
          />
        </MailMenuBoundary>
      )}
      {isMobile && sidebarContextMenuNode}
      {isMobile && externalAccountContextMenuNode}
    </Sidebar>
  )
  function toggleSidebar() {
    setSidebarCollapsed((value) => !value)
  }

  const taskSelectionScope =
    mailView === "sendQueue"
      ? JSON.stringify([sendQueueFilterKey, sendQueuePageIndex])
      : mailView === "scheduled"
        ? JSON.stringify([
            scheduledStatusFilter,
            scheduledQuery,
            currentScheduledPage,
            scheduledPageSize,
          ])
        : undefined
  useSendQueueAuditRefresh(
    mailView === "sendQueue" && queueReadable ? taskSelectionScope : undefined,
    queueEnabled ? queueData?.items : undefined,
    sendQueueAuditId
  )

  React.useEffect(() => {
    setSelectedTaskId(null)
    setTaskSelection(deliverySelection([]))
    setSendQueueAuditTarget(null)
  }, [mailView, folder, activeMailboxId, selectedExternalAccountId, taskSelectionScope])

  const canResetSearch = pageActionsReady && (listSearchQuery !== "" || mailFilter !== "all")
  // 等待联网时解除滚动区的 inert，让读屏可以读到提示。重连后旧空页不表示新搜索无匹配。
  const showSearchProgress = searchPending && !messageListWaitingForNetwork
  const showMessageSkeleton = messageListLoading || (showSearchProgress && !visibleMessages.length)
  const messageEmptyState = messageListWaitingForNetwork ? (
    <div role="status">
      <MailEmptyState
        text={uiText("网络连接已断开，联网后将继续加载邮件列表。")}
        icon={<WifiOff className="size-6" />}
      />
    </div>
  ) : messageListError ? (
    <div role="alert">
      <MailEmptyState
        tone="danger"
        text={errorMessage(messageList.error)}
        icon={<TriangleAlert className="h-6 w-6" />}
        action={
          <MailStateButton
            icon={RotateCcw}
            aria-busy={messageList.isFetching}
            onClick={() => void messageList.refetch()}
          >
            {uiText("重试")}
          </MailStateButton>
        }
      />
    </div>
  ) : (
    <MailEmptyState
      text={uiText(emptyPageMessage)}
      action={
        canResetSearch && (
          <MailStateButton
            icon={X}
            type="button"
            onClick={() => {
              setQuery("", true)
              setMailFilter("all")
              setMessagePageIndex(0)
              setSelection({ ids: [] })
              searchInput.current?.focus({ preventScroll: true })
            }}
          >
            {uiText(
              debouncedQuery
                ? mailFilter === "all"
                  ? "清除搜索条件"
                  : "清除搜索和筛选"
                : "清除筛选条件"
            )}
          </MailStateButton>
        )
      }
      icon={emptyMailIcon(
        mailView,
        mailView === "external" ? externalFolder : folder,
        debouncedQuery !== ""
      )}
    />
  )
  const listSearch = (
    <MailListSearch
      inputRef={searchInput}
      pending={showSearchProgress || messageListLoading}
      compact={compactLayout}
      search={search}
      filter={mailFilter}
      onFilterChange={setMailFilter}
      attachmentsStoredLocally={attachmentsStoredLocally}
    />
  )
  const normalMailLeftPane = (
    <div data-mail-list className="@container/tools flex h-full min-h-0 flex-col bg-card">
      <div className="flex h-full min-h-0 flex-col">
        <div className="relative z-20 shrink-0 px-2 pt-3 @xs/tools:px-3 @sm/tools:px-4">
          {listSearch}
        </div>
        <div className="shrink-0 border-b border-border/80 px-2 py-2 @xs/tools:px-3 @sm/tools:px-4">
          <div className="flex min-w-0 max-w-full items-center justify-between gap-2">
            <div className="flex min-w-0 max-w-full flex-1 flex-wrap items-center gap-x-1 gap-y-1 @xs/tools:gap-x-2">
              {pageSelection}
              <MailListTitle
                title={mailView === "label" && selectedLabel ? selectedLabel.name : viewTitle}
              />
              <MailRefreshButton
                onRefresh={refreshMail}
                disabled={refreshing || autoRefreshing}
                label={autoRefreshing ? uiText("自动刷新中") : uiText("刷新邮件")}
              />
              {selectedCountOnPage > 0 && canOrganizeCurrentView && (
                <BulkActionMenu
                  pending={bulkPending || selectionDisabled}
                  onComposeSenders={canComposeMail ? composeToSelectedSenders : undefined}
                  onAction={runBulkAction}
                  currentFolder={currentBulkFolder}
                  archiveAvailable={externalArchiveAvailable}
                />
              )}
              {selectedCountOnPage > 0 && (
                <span className="min-w-0 max-w-full rounded bg-brand-soft px-1.5 py-1 text-xs font-medium text-brand-strong tabular-nums [overflow-wrap:anywhere]">
                  {uiText("已选 {0} 封", [selectedCountOnPage])}
                </span>
              )}
              {/* 与窄屏一致：有勾选时不提供整箱「全部已读」，避免误把未勾选邮件也标为已读。 */}
              {selectedCountOnPage === 0 && canOrganizeCurrentView && (
                <Button
                  variant="ghost"
                  size="icon"
                  className="size-8"
                  aria-busy={markReadPending}
                  aria-label={markAllReadTitle}
                  onClick={confirmMarkAllRead}
                  disabled={markAllReadDisabled}
                  title={markAllReadTitle}
                >
                  {markReadPending ? (
                    <LoaderCircle aria-hidden="true" className="motion-safe:animate-spin" />
                  ) : (
                    <MailCheck aria-hidden="true" />
                  )}
                </Button>
              )}
              {selectedCountOnPage === 0 && clearableFolderTarget && (
                <Button
                  type="button"
                  variant="destructive"
                  size="icon"
                  className="size-8"
                  aria-busy={clearFolder.isPending}
                  onClick={confirmClearCurrentFolder}
                  disabled={
                    folderActionPending || (messageTotalCount ?? visibleMessages.length) === 0
                  }
                  title={clearableFolderTarget.label}
                  aria-label={clearableFolderTarget.label}
                >
                  {clearFolder.isPending ? (
                    <LoaderCircle aria-hidden="true" className="motion-safe:animate-spin" />
                  ) : (
                    <Trash2 aria-hidden="true" />
                  )}
                </Button>
              )}
            </div>
          </div>
        </div>
        <MailListScrollArea
          pending={showSearchProgress}
          scope={mailListScope}
          page={messagePageIndex}
        >
          {showMessageSkeleton && <MessageSkeleton />}

          <MessageRows
            structuredSearch={attachmentsStoredLocally}
            searchQuery={listSearchQuery}
            messages={displayedMessages}
            selectedId={selectedId}
            selectedIds={selectedIdsOnPage}
            selectionDisabled={selectionDisabled}
            scheduledDraftIds={scheduledDraftIds}
            onToggleSelected={toggleCompactSelect}
            onSelect={openMessage}
            onContextMenu={openMessageContextMenu}
            onLongPressMenu={
              mailView !== "external" || externalMessagesStoredLocally
                ? openMessageMenuAt
                : undefined
            }
            onStar={canStarCurrentView ? toggleStar : undefined}
            canOrganize={canOrganizeCurrentView}
          />
          {!showMessageSkeleton && visibleMessages.length === 0 && messageEmptyState}
        </MailListScrollArea>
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
  // 受限共享视图要依靠目录确认可见范围。目录读取失败不能展示旧正文，
  // 也不能把禁用的邮件查询显示成空文件夹。重试真正失败的依赖查询。
  const lookupFailure = (() => {
    if (resolvingMailLink) {
      const waiting = link?.waiting
      return waiting?.isError || waiting?.isPaused ? waiting : undefined
    }
    if (waitingForMailbox)
      return mailboxList.isError || mailboxList.isPaused ? mailboxList : undefined
    if (mailboxList.isError && !hasMailboxes) return mailboxList
    if (mailView === "external") {
      if (publicSettings.isError) return publicSettings
      if (externalImapEnabled && externalMailAccounts.isError) return externalMailAccounts
      return
    }
    if (mailboxList.isError && !localMailboxReady) return mailboxList
    if (sharedSelectionReady) return
    if (mailView === "label" && labels.isError) return labels
    if (folders.isError) return folders
    if (labels.isError) return labels
  })()
  const openingPaused = (resolvingMailLink || waitingForMailbox) && lookupFailure?.isPaused
  const startupPending =
    !lookupFailure &&
    canAccessMail &&
    (resolvingMailLink ||
      waitingForMailbox ||
      mailboxList.isLoading ||
      (canReadMail &&
        (messageListLoading ||
          (readerEnabled && detail.isLoading) ||
          (mailView === "scheduled" && scheduledSends.isLoading) ||
          (mailView === "sendQueue" && sendQueue.isLoading))))
  const normalMailRightPane = (
    <section className="h-full min-h-0">
      {!selectedId && <ReaderEmptyState text={uiText("选择一封邮件以查看详情")} />}
      {selectedId && (
        <React.Suspense fallback={<DetailSkeleton />}>
          <StartupReady waiting={startupPending} />
          {detailFailure || (
            <DetailedMessageContent
              searchQuery={listSearchQuery}
              message={selected}
              threadMessages={readerThread?.items ?? []}
              threadFailure={threadFailure}

              onSelect={openMessage}
              onSearchSender={searchSender}
              onComposeTo={onComposeTo}
              language={language}
              canDownloadAttachments={canDownloadAttachments}
              attachmentsStoredLocally={attachmentsStoredLocally}
              placeholder={detail.isLoading ? <DetailSkeleton /> : null}
              {...(selected && canManageSelectedLabels && mailView !== "external"
                ? {
                    availableLabels: labelItems,
                    onAddLabel: onAddReaderLabel,
                    onRemoveLabel: onRemoveReaderLabel,
                    labelPending: addLabel.isPending || removeLabel.isPending,
                  }
                : {})}
            >
              {selected && (
                <div className="mb-4 flex flex-wrap items-center justify-between gap-3">
                  {/* basis 14rem：按钮组的 max-content 宽度加上它仍放不进一行时，
                          整行换行让标题独占一行；否则 flex-1 会把标题压到 0 宽，
                          长主题就被拆成一字一行。 */}
                  <h2 className="min-w-0 grow shrink basis-full text-xl leading-snug font-semibold tracking-tight [overflow-wrap:anywhere] @xl/reader:basis-[14rem] @4xl/reader:text-2xl">
                    {selected.subject || uiText("(无主题)")}
                  </h2>
                  <div className="flex min-w-0 max-w-full shrink-0 flex-wrap items-center gap-1.5 [&>button]:min-w-0 [&>button]:max-w-full @4xl/reader:gap-2 @max-xl/reader:[&>button:not(.size-8)]:px-2">
                    <MailReaderNavigation
                      layout="desktop"
                      previousMessage={previousMessage}
                      nextMessage={nextMessage}
                      nextUnread={nextUnread}
                      onSelect={openMessage}
                    />
                    {canComposeMail && (
                      <Button variant="default" size="sm" onClick={() => openReply(selected)}>
                        <ActionLabel icon={Reply}>{uiText("回复")}</ActionLabel>
                      </Button>
                    )}
                    {canComposeMail && (
                      <Button
                        variant="outline"
                        size="sm"
                        className={mailReaderActionClassName}
                        onClick={() => openReplyAll(selected)}
                      >
                        <ActionLabel icon={ReplyAll}>{uiText("全部回复")}</ActionLabel>
                      </Button>
                    )}
                    {canComposeMail && (
                      <Button
                        variant="outline"
                        size="sm"
                        className={mailReaderActionClassName}
                        onClick={() => openForward(selected)}
                      >
                        <ActionLabel icon={Forward}>{uiText("转发")}</ActionLabel>
                      </Button>
                    )}
                    {canViewAudit && selected.sendQueueId && (
                      <Button
                        variant="outline"
                        size="sm"
                        className={mailReaderActionClassName}
                        onClick={() => openMessageSendTimeline(selected)}
                      >
                        <ActionLabel icon={History}>{uiText("投递时间线")}</ActionLabel>
                      </Button>
                    )}
                    {canSendSelectedMailbox &&
                      canOrganizeSelectedMailbox &&
                      (mailView !== "external" || externalMessagesStoredLocally) && (
                        <span
                          aria-hidden="true"
                          className="mx-0.5 hidden h-5 w-px shrink-0 bg-border @2xl/reader:block"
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
                          className={mailReaderActionClassName}
                          onClick={() => moveMessageToFolder(selected, "Inbox")}
                        >
                          <ActionLabel icon={ArchiveRestore}>{uiText("取消归档")}</ActionLabel>
                        </Button>
                      ) : (
                        <Button
                          variant="outline"
                          size="sm"
                          className={mailReaderActionClassName}
                          onClick={() => moveMessageToFolder(selected, "Archive")}
                        >
                          <ActionLabel icon={Archive}>{uiText("归档")}</ActionLabel>
                        </Button>
                      ))}
                    {canSendSelectedMailbox &&
                      canOrganizeSelectedMailbox &&
                      (mailView !== "external" || externalMessagesStoredLocally) && (
                        <span
                          aria-hidden="true"
                          className="mx-0.5 hidden h-5 w-px shrink-0 bg-border @2xl/reader:block"
                        />
                      )}
                    {(mailView !== "external" || externalMessagesStoredLocally) &&
                      canOrganizeSelectedMailbox && (
                        <Button
                          variant="destructive"
                          size="icon"
                          className="size-8"
                          title={uiText("删除")}
                          aria-label={uiText("删除")}
                          onClick={() => confirmDeleteMessage(selected)}
                        >
                          <Trash2 className="h-4 w-4" />
                        </Button>
                      )}
                  </div>
                </div>
              )}
            </DetailedMessageContent>
          )}
        </React.Suspense>
      )}
    </section>
  )

  const renderTaskPaneContent = (part: "left" | "right" | "both") =>
    mailView === "scheduled" && canScheduleSelectedMailbox ? (
      <ScheduledSendView
        part={part}
        selectedTaskId={selectedTaskId}
        onSelectedTaskChange={selectTask}
        checkedTaskIds={checkedTaskIds}
        onCheckedTaskIdsChange={setCheckedTaskIds}
        selectionAnchor={taskSelectionAnchor}
        items={visibleScheduledItems}
        total={filteredScheduledItems.length}
        loading={scheduledSends.isLoading}
        pausedFetch={pausedTaskFetch(scheduledSends, scheduledEnabled)}
        refreshing={scheduledSends.isFetching}
        loadError={scheduledSends.isError ? errorMessage(scheduledSends.error) : undefined}
        query={query ?? ""}
        search={search}
        inputRef={searchInput}
        statusFilter={scheduledStatusFilter}
        onStatusFilterChange={setScheduledStatusFilter}
        onRefresh={() => void refreshTasks?.()}
        pendingIds={pendingTaskIds}
        onCancel={(item) => submitDeliveryTasks([item], "cancelSchedule")}
        onBatchCancel={(items) => submitDeliveryTasks(items, "cancelSchedule", true)}
        canMutate={scheduledEnabled}
        pageIndex={currentScheduledPage}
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
        filterKey={sendQueueFilterKey}
        selectedTaskId={selectedTaskId}
        onSelectedTaskChange={selectTask}
        checkedTaskIds={checkedTaskIds}
        onCheckedTaskIdsChange={setCheckedTaskIds}
        selectionAnchor={taskSelectionAnchor}
        items={visibleSendQueueItems}
        total={queueResultTotal}
        nextCursor={queueData?.nextCursor || ""}
        onAdvancePage={(cursor) => advanceSendQueueCursor(cursor)}
        loading={queueSearchPending || sendQueue.isLoading}
        pausedFetch={pausedTaskFetch(sendQueue, queueEnabled)}
        refreshing={queueSearchPending || sendQueue.isFetching}
        loadError={queueEnabled && sendQueue.isError ? errorMessage(sendQueue.error) : undefined}
        onRefresh={() => void refreshTasks?.()}
        status={sendQueueStatus}
        messageId={sendQueueMessageId}
        recipient={sendQueueRecipient}
        from={sendQueueFrom}
        to={sendQueueTo}
        pendingIds={pendingQueueTaskIds}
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
        onRetry={(item) => submitDeliveryTasks([item], "retry")}
        onCancel={(item) => submitDeliveryTasks([item], "cancel")}
        onBatchCancel={(items) => submitDeliveryTasks(items, "cancel", true)}
        onBatchRetry={(items) => submitDeliveryTasks(items, "retry", true)}
        onAudit={(item, trigger) => {
          sendQueueAuditFocus.current = { source: trigger, closing: false }
          setSendQueueAuditTarget({ id: item.id })
        }}
        onClearQueue={confirmClearSendQueue}
        clearing={clearingQueue}
        activeCount={sendQueueCount}
        canMutate={queueEnabled && canSendSelectedMailbox}
        searchQuery={query ?? ""}
        search={search}
        inputRef={searchInput}
        pageIndex={sendQueuePageIndex}
        pageSize={sendQueuePageSize}
        onPreviousPage={previousSendQueuePage}
        onPageSizeChange={(size) => setSendQueuePageSize(size)}
      />
    ) : null
  const renderTaskPane = (part: "left" | "right" | "both") => (
    <RootErrorBoundary
      resetKey={`${sendTaskModules.attempt}:${mailView}`}
      fallback={<MailTaskLoadError onRetry={retrySendTaskModules} />}
    >
      {renderTaskPaneContent(part)}
    </RootErrorBoundary>
  )

  const fallback = <MessageSkeleton compact={compactLayout} />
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
  ) : lookupFailure ? (
    <div role="alert" className="grid min-h-0 min-w-0 flex-1 place-items-center p-6">
      <MailEmptyState
        tone="danger"
        text={
          openingPaused
            ? uiText("网络连接已断开，联网后将继续打开邮件。")
            : errorMessage(lookupFailure.error)
        }
        icon={<TriangleAlert className="h-6 w-6" />}
        action={
          <div className="flex max-w-full flex-wrap justify-center gap-2">
            <MailStateButton
              icon={RotateCcw}
              aria-busy={lookupFailure.isFetching}
              disabled={lookupFailure.isFetching || openingPaused}
              onClick={() => void lookupFailure.refetch()}
            >
              {uiText("重试")}
            </MailStateButton>
            {resolvingMailLink && (
              <MailStateButton icon={X} onClick={clearMailLink}>
                {uiText("取消打开")}
              </MailStateButton>
            )}
          </div>
        }
      />
    </div>
  ) : resolvingMailLink || waitingForMailbox ? (
    fallback
  ) : mailboxList.isSuccess && !hasMailboxes ? (
    <NoMailboxState onOpenSettings={openSettings} />
  ) : mailView === "scheduled" && canScheduleSelectedMailbox ? (
    renderTaskPane("both")
  ) : mailView === "scheduled" ? (
    <PermissionEmptyState
      title={uiText("无定时发送权限")}
      description={uiText("当前账号不能查看或管理定时发送任务。")}
      onOpenSettings={openSettings}
    />
  ) : mailView === "sendQueue" && canViewSendQueue ? (
    renderTaskPane("both")
  ) : mailView === "sendQueue" ? (
    <PermissionEmptyState
      title={uiText("无发送队列权限")}
      description={uiText("当前账号不能查看发送队列。")}
      onOpenSettings={openSettings}
    />
  ) : compactLayout ? (
    <CompactMailView
      mailListScope={mailListScope}
      title={viewTitle}
      hideTitle={isMobile}
      listSearch={listSearch}
      listSearchQuery={listSearchQuery}

      searchPending={showSearchProgress}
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
      hasPage={!!resultPage}
      total={messageTotalCount}
      selectedIds={selectedIdsOnPage}
      pageSelection={pageSelection}
      selectionDisabled={selectionDisabled}
      loading={showMessageSkeleton}

      pageIndex={messagePageIndex}
      pageSize={messagePageSize}
      hasPreviousPage={hasPreviousMessagePage}
      hasNextPage={hasNextMessagePage}
      pageLoading={messagePageLoading}
      onPageSizeChange={setMailPageSize}
      onPreviousPage={previousMessagePage}
      onNextPage={() => void nextMessagePage()}
      emptyState={messageEmptyState}
      selectedId={selectedId}
      previousMessage={previousMessage}
      nextMessage={nextMessage}
      nextUnread={nextUnread}
      selected={selected}
      detailLoading={detail.isLoading}
      detailFailure={detailFailure}
      threadMessages={readerThread?.items ?? []}
      threadFailure={threadFailure}
      labels={labelItems}
      labelPending={addLabel.isPending || removeLabel.isPending}
      folders={folders.data?.items || []}
      externalRoles={externalMirrorRoles}
      archiveAvailable={externalArchiveAvailable}
      folderLabel={(item) => localFolderLabel(item.name, language)}
      canManageBlocked={canManageBlocked}
      onMoveToFolder={moveMessageToFolder}
      onAllowSender={allowSender}
      onMarkAllRead={confirmMarkAllRead}
      markAllReadPending={markReadPending}
      onRefresh={() => void refreshMail()}
      refreshing={refreshing || autoRefreshing}
      onClearFolder={confirmClearCurrentFolder}
      clearFolderLabel={clearableFolderTarget?.label}
      clearFolderPending={folderActionPending}
      clearingFolder={clearFolder.isPending}
      markAllReadDisabled={markAllReadDisabled}
      markAllReadTitle={markAllReadTitle}
      onSelect={openMessage}
      onToggleSelected={toggleCompactSelect}
      scheduledDraftIds={scheduledDraftIds}
      onCloseReader={closeReader}
      onStar={canStarCurrentView ? toggleStar : undefined}
      onReply={openReply}
      onReplyAll={openReplyAll}
      onComposeTo={onComposeTo}
      onSearchSender={searchSender}
      onForward={openForward}
      onSendTimeline={canViewAudit ? openMessageSendTimeline : undefined}
      onArchive={(message) =>
        moveMessageToFolder(message, isArchiveFolder(message.folder) ? "Inbox" : "Archive")
      }
      onDelete={(message) => {
        if (mailView !== "external" || externalMessagesStoredLocally) confirmDeleteMessage(message)
      }}
      onToggleRead={toggleRead}
      onAddLabel={onAddReaderLabel}
      onRemoveLabel={onRemoveReaderLabel}
      bulkPending={bulkPending}
      onBulkAction={runBulkAction}
      onComposeSenders={canComposeMail ? composeToSelectedSenders : undefined}
      onContextMenu={openMessageContextMenu}
      onLongPressMenu={
        mailView !== "external" || externalMessagesStoredLocally ? openMessageMenuAt : undefined
      }
      canSend={canComposeMail}
      canEditDrafts={canEditDrafts}
      canOrganize={canOrganizeCurrentView}
      canManageLabels={canManageSelectedLabels && mailView !== "external"}
      canDownloadAttachments={canDownloadAttachments}
      attachmentsStoredLocally={attachmentsStoredLocally}
      language={language}
    />
  ) : (
    normalMailLeftPane
  )

  const desktopSplittable =
    !compactLayout &&
    !resolvingMailLink &&
    !waitingForMailbox &&
    !lookupFailure &&
    canAccessMail &&
    canReadMail &&
    (mailboxList.isLoading || hasMailboxes) &&
    ((mailView === "scheduled" && canScheduleSelectedMailbox) ||
      (mailView === "sendQueue" && canViewSendQueue) ||
      (mailView !== "scheduled" && mailView !== "sendQueue"))

  const split = desktopSplittable
    ? {
        left: taskView ? renderTaskPane("left") : normalMailLeftPane,
        right: taskView ? renderTaskPane("right") : normalMailRightPane,
      }
    : undefined
  return (
    <div className="h-svh overflow-hidden bg-background">
      <SidebarProvider className="h-full min-h-0 w-full flex-col">
        {isMobile ? (
          <div className="flex h-full min-h-0 flex-col">
            {selectedId && !lookupFailure ? (
              renderPalette()
            ) : (
              <header className="flex min-h-14 shrink-0 flex-wrap items-center gap-2 border-b border-border/70 px-3 py-2">
                <Sheet open={mobileSidebarOpen} onOpenChange={setMobileSidebarOpen}>
                  <SheetTrigger asChild>
                    <Button size="icon" variant="ghost" aria-label={uiText("打开导航")}>
                      <PanelLeftOpen className="h-4 w-4" />
                    </Button>
                  </SheetTrigger>
                  <SidebarSheetContent
                    onEscapeKeyDown={(event) => {
                      if (!sidebarContextMenu && !labelContextMenu && !externalAccountContextMenu)
                        return
                      event.preventDefault()
                      closeSidebarContextMenu()
                      closeLabelContextMenu()
                      closeExternalAccountContextMenu()
                    }}
                  >
                    <SheetTitle className="sr-only">{uiText("邮箱导航")}</SheetTitle>
                    {sidebarContent}
                  </SidebarSheetContent>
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
                {renderPalette("icon")}
                {canComposeMail && (
                  <Button
                    type="button"
                    size="icon"
                    onClick={() => openCompose()}
                    aria-label={uiText("写邮件")}
                  >
                    <PencilLine className="h-4 w-4" />
                  </Button>
                )}
              </header>
            )}
            <section className="flex min-h-0 flex-1 flex-col">
              <React.Suspense fallback={fallback}>
                <StartupReady waiting={startupPending} />
                {contentView}
              </React.Suspense>
            </section>
          </div>
        ) : (
          <React.Suspense fallback={fallback}>
            <MailDesktop
              sidebar={sidebarContent}
              collapsed={sidebarCollapsed}
              onCollapseChange={setSidebarCollapsed}
              split={split}
              panelLayout={mailPanelLayout}
              onPanelLayoutChange={setMailPanelLayout}
              fallback={fallback}
              startupPending={startupPending || (!!split && !taskView && !!selectedId)}
            >
              {contentView}
            </MailDesktop>
          </React.Suspense>
        )}
      </SidebarProvider>

      {(composeOpen || composeDraft) && (
        <React.Suspense fallback={null}>
          <ComposeDialog
            key={composeDraft?.key}
            mailbox={selectedMailbox}
            mailboxes={sendableMailboxes}
            open={composeOpen}
            closeBeforeNavigation={closeBeforeNavigation}
            draft={composeDraft}
            limits={user?.limits}
            canSend={canComposeMail}
            canManageDrafts={canManageSelectedDrafts}
            canSchedule={canScheduleSelectedMailbox}
            canManageSignatures={canManageSignatures && selectedMailboxOwned}
            canUseContacts={hasPermission(user, "mail.contacts.manage")}
            onOpenChange={(open) => {
              setComposeOpen(open)
              if (!open) setComposeDraft(undefined)
            }}
            onSent={(result, mailboxId) => {
              // 已关闭的 A 仍可能完成发送；它不能关闭后来新建的 B。
              if (composeGeneration === composeGenerationRef.current) {
                setComposeOpen(false)
                setComposeDraft(undefined)
              }
              // 定时标记和侧栏计数都从排期列表派生。草稿保存独立刷新草稿箱。
              void refreshDraftSchedules(qc, mailboxId)
              if (result === "sent") void refreshMailDelivery(qc)
            }}
          />
        </React.Suspense>
      )}
      {sendQueueAuditId && canViewAudit && (
        <RootErrorBoundary
          resetKey={`${sendTaskModules.attempt}:${sendQueueAuditId}`}
          fallback={
            <Dialog open onOpenChange={changeSendQueueAuditOpen}>
              <DialogContent onCloseAutoFocus={restoreSendQueueAuditFocus}>
                <DialogHeader>
                  <DialogTitle className="wrap-anywhere">
                    {uiText("投递时间线")}
                    {sendQueueAuditTarget?.subject && ` · ${sendQueueAuditTarget.subject}`}
                  </DialogTitle>
                </DialogHeader>
                <MailTaskLoadError onRetry={retrySendTaskModules} />
              </DialogContent>
            </Dialog>
          }
        >
          <React.Suspense fallback={null}>
            <SendQueueAuditDialog
              open
              subject={sendQueueAuditTarget?.subject}
              loading={
                sendQueueAudit.isLoading || (sendQueueAudit.isError && sendQueueAudit.isFetching)
              }
              pausedFetch={pausedTaskFetch(sendQueueAudit)}
              loadError={sendQueueAudit.isError ? errorMessage(sendQueueAudit.error) : undefined}
              onRetry={() => void sendQueueAudit.refetch()}
              events={sendQueueAudit.data?.items || []}
              onOpenChange={changeSendQueueAuditOpen}
              onCloseAutoFocus={restoreSendQueueAuditFocus}
            />
          </React.Suspense>
        </RootErrorBoundary>
      )}
      {menuRow && messageContextMenu && (
        <MailMenuBoundary onClose={closeMessageContextMenu}>
          <MessageContextMenu
            state={{ ...messageContextMenu, message: menuRow }}
            folderLabel={(item) => localFolderLabel(item.name, language)}
            folderIcons={folderIcons}
            labels={labelItems}
            folders={folders.data?.items || []}
            externalRoles={externalMirrorRoles}
            canManageBlocked={canManageBlocked}
            canSend={canComposeMail}
            canEditDrafts={canEditDrafts}
            canOrganize={canOrganizeSelectedMailbox}
            canManageLabels={canManageSelectedLabels && mailView !== "external"}
            labelPending={addLabel.isPending || removeLabel.isPending}
            onClose={closeMessageContextMenu}
            onAction={runMessageContextAction}
            onSearchSender={searchSender}
            onMoveToFolder={(message, folderName) => {
              closeMessageContextMenu()
              moveMessageToFolder(message, folderName)
            }}
            onToggleLabel={(message, label) => {
              const active = message.labels?.some((item) => item.id === label.id)
              if (active) onRemoveReaderLabel(message, label.id)
              else onAddReaderLabel(message, label)
            }}
            onAllowSender={allowSender}
          />
        </MailMenuBoundary>
      )}
      {!isMobile && sidebarContextMenuNode}
      {!isMobile && externalAccountContextMenuNode}
      <RenameDialog
        kind="label"
        state={
          canManageSelectedLabels && labelRename?.mailboxId === activeMailboxId ? labelRename : null
        }
        pending={updateLabel.isPending}
        onOpenChange={(open) => {
          if (!open) setLabelRename(null)
        }}
        onNameChange={(name) =>
          setLabelRename((current) => (current ? { ...current, name } : current))
        }
        onSave={() => {
          if (
            canManageSelectedLabels &&
            labelRename?.mailboxId === activeMailboxId &&
            !updateLabel.isPending
          )
            updateLabel.mutate(labelRename)
        }}
      />
      <CreateSidebarItemDialog
        kind="label"
        open={canManageSelectedLabels && labelDialog?.mailboxId === activeMailboxId}
        pending={createLabel.isPending}
        onOpenChange={(open) => {
          if (!open) setLabelDialog(null)
        }}
        onCreate={(name) => {
          if (
            !canManageSelectedLabels ||
            labelDialog?.mailboxId !== activeMailboxId ||
            createLabel.isPending
          )
            return
          const normalize = (value: string) => value.trim().replace(/\s+/g, " ").toLocaleLowerCase()
          if (labelItems.some((item) => normalize(item.name) === normalize(name))) {
            toast({ title: uiText("标签已存在") })
            return
          }
          createLabel.mutate({ dialog: labelDialog, name })
        }}
      />
      <CreateSidebarItemDialog
        kind="folder"
        open={canEditFolders && folderDialog?.mailboxId === activeMailboxId}
        pending={createFolder.isPending}
        onOpenChange={(open) => {
          if (!open) setFolderDialog(null)
        }}
        onCreate={(name) => {
          if (
            canEditFolders &&
            folderDialog?.mailboxId === activeMailboxId &&
            !createFolder.isPending
          )
            createFolder.mutate({ dialog: folderDialog, name })
        }}
      />
      <RenameDialog
        kind="folder"
        state={canEditFolders && folderRename?.mailboxId === activeMailboxId ? folderRename : null}
        pending={renameFolder.isPending}
        onOpenChange={(open) => {
          if (!open) setFolderRename(null)
        }}
        onNameChange={(name) =>
          setFolderRename((current) => (current ? { ...current, name } : current))
        }
        onSave={(name) => {
          if (
            canEditFolders &&
            folderRename?.mailboxId === activeMailboxId &&
            !renameFolder.isPending
          )
            renameFolder.mutate({ dialog: folderRename, name })
        }}
      />
      <MemoConfirmDialog
        open={!!pendingConfirm}
        title={pendingConfirm?.title || ""}
        description={pendingConfirm?.description}
        confirmText={pendingConfirm?.confirmText || uiText("确认")}
        destructive={!!pendingConfirm?.destructive}
        pending={
          (pendingConfirm?.operation === "label" && deleteLabel.isPending) ||
          (pendingConfirm?.operation === "account" && deleteExternalAccount.isPending) ||
          (pendingConfirm?.operation === "message" && del.isPending) ||
          (pendingConfirm?.operation === "bulk" && bulkPending) ||
          (pendingConfirm?.operation === "folder" && deleteFolder.isPending)
        }
        onOpenChange={(open) => {
          if (!open) setPendingConfirm(null)
        }}
        onConfirm={() => pendingConfirm?.onConfirm()}
      />
    </div>
  )
}

function withStandardFolders(folders: MailFolder[] = []) {
  const byName = new Map(folders.map((item) => [item.name, item]))
  for (const name of ["Inbox", "Drafts", "Sent", "Archive", "Spam", "Trash"]) {
    if (byName.has(name)) continue
    byName.set(name, {
      id: "virtual-" + name,
      name,
      role: name.toLowerCase(),
      sortOrder: 0,
      unreadCount: 0,
      totalCount: 0,
      uidValidity: 0,
      uidNext: 1,
      highestModseq: 1,
    })
  }
  return [...byName.values()]
}

function buildMailMenuItems(
  folders: MailFolder[],
  starredCount: number,
  includeStarred: boolean,
  scheduledCount: number,
  includeScheduled: boolean,
  sendQueueCount: number,
  includeSendQueue: boolean,
  language: Language
): MailMenuItem[] {
  const folderItems: MailMenuItem[] = folders.map((item) => ({
    type: "folder",
    key: item.id,
    folderId: item.id,
    folderName: item.name,
    label: localFolderLabel(item.name, language),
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
        <Button className="mt-5 min-w-0 max-w-full" onClick={onOpenSettings}>
          <ActionLabel icon={Settings}>{uiText("前往个人中心")}</ActionLabel>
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
  onComposeSenders,
  onAction,
  currentFolder,
  archiveAvailable = true,
}: {
  pending: boolean
  onComposeSenders?: () => void
  onAction: (action: BulkAction) => void
  currentFolder: string | undefined
  archiveAvailable?: boolean
}) {
  useUiLanguage()
  const inTrash = isTrashFolder(currentFolder ?? "")
  const inSpam = isSpamFolder(currentFolder ?? "")
  const inArchive = isArchiveFolder(currentFolder ?? "")
  const TrashIcon = inTrash ? Inbox : Trash2
  const SpamIcon = inSpam ? Inbox : Ban

  return (
    <DropdownMenu>
      <DropdownMenuTrigger asChild>
        <Button
          variant="outline"
          size="sm"
          className="group/menu min-w-0 max-w-full"
          disabled={pending}
        >
          <span className="truncate">{uiText("批量操作")}</span>
          <ChevronDown
            aria-hidden="true"
            className="text-icon-muted transition-[color,rotate] group-hover/menu:text-icon-hover group-focus-visible/menu:text-icon-hover group-data-[state=open]/menu:text-icon-selected group-data-[state=open]/menu:rotate-180"
          />
        </Button>
      </DropdownMenuTrigger>
      <DropdownMenuContent align="end">
        {onComposeSenders && (
          <>
            <DropdownMenuItem onSelect={onComposeSenders}>
              <Mail aria-hidden="true" />
              {uiText("密送给所选发件人")}
            </DropdownMenuItem>
            <DropdownMenuSeparator />
          </>
        )}
        <DropdownMenuItem onSelect={() => onAction("read")}>
          <MailCheck aria-hidden="true" />
          {uiText("标为已读")}
        </DropdownMenuItem>
        <DropdownMenuItem onSelect={() => onAction("unread")}>
          <Mail aria-hidden="true" />
          {uiText("标为未读")}
        </DropdownMenuItem>
        <DropdownMenuItem onSelect={() => onAction("star")}>
          <Star aria-hidden="true" />
          {uiText("添加星标")}
        </DropdownMenuItem>
        <DropdownMenuItem onSelect={() => onAction("unstar")}>
          <Star aria-hidden="true" className="mail-star-active" />
          {uiText("取消星标")}
        </DropdownMenuItem>
        {currentFolder === undefined ? (
          <DropdownMenuItem disabled>
            <TriangleAlert aria-hidden="true" />
            {uiText("无法确认当前文件夹，暂不能移动")}
          </DropdownMenuItem>
        ) : (
          <>
            {inArchive ? (
              <DropdownMenuItem onSelect={() => onAction("unarchive")}>
                <ArchiveRestore aria-hidden="true" />
                {uiText("取消归档")}
              </DropdownMenuItem>
            ) : (
              archiveAvailable && (
                <DropdownMenuItem onSelect={() => onAction("archive")}>
                  <Archive aria-hidden="true" />
                  {uiText("归档")}
                </DropdownMenuItem>
              )
            )}
            <DropdownMenuItem onSelect={() => onAction(inTrash ? "untrash" : "trash")}>
              <TrashIcon aria-hidden="true" />
              {inTrash ? uiText("移出回收站") : uiText("移入回收站")}
            </DropdownMenuItem>
            <DropdownMenuItem onSelect={() => onAction(inSpam ? "notspam" : "spam")}>
              <SpamIcon aria-hidden="true" />
              {inSpam ? uiText("移出垃圾邮件") : uiText("移入垃圾邮件")}
            </DropdownMenuItem>
          </>
        )}
        <DropdownMenuItem onSelect={() => onAction("delete")} variant="destructive">
          <Trash2 aria-hidden="true" />
          {uiText("删除")}
        </DropdownMenuItem>
      </DropdownMenuContent>
    </DropdownMenu>
  )
}

const MemoConfirmDialog = React.memo(ConfirmDialog, (before, after) => !before.open && !after.open)

const RenameDialog = React.memo(
  function RenameDialog({
    kind,
    state,
    pending,
    onOpenChange,
    onNameChange,
    onSave,
  }: {
    kind: "folder" | "label"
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
            <DialogTitle>{uiText(kind === "folder" ? "重命名文件夹" : "重命名标签")}</DialogTitle>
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
              placeholder={uiText(kind === "folder" ? "文件夹名称" : "标签名称")}
            />
            <DialogFooter className="mt-4">
              <Button
                type="button"
                variant="outline"
                className={cn("min-w-0", mailReaderActionClassName)}
                onClick={() => onOpenChange(false)}
              >
                <ActionLabel icon={X}>{uiText("取消")}</ActionLabel>
              </Button>
              <Button type="submit" className="min-w-0" disabled={pending || !state?.name.trim()}>
                <ActionLabel icon={Save} pendingText={pending ? uiText("保存中...") : undefined}>
                  {uiText("保存")}
                </ActionLabel>
              </Button>
            </DialogFooter>
          </form>
        </DialogContent>
      </Dialog>
    )
  },
  (before, after) => !before.state && !after.state
)

// 菜单分块下载期间也要能点外部或按 Escape 取消，不能让迟到的菜单抢走焦点。
// 侧栏按钮可能刚被滚进可视区，延迟启用滚动关闭，避免误关刚打开的菜单。
function MailMenuBoundary({
  children,
  onClose,
  scrollArmDelayMs = 0,
}: {
  children: React.ReactNode
  onClose: () => void
  scrollArmDelayMs?: number
}) {
  const menuRef = React.useRef<HTMLDivElement>(null)
  const onCloseRef = React.useRef(onClose)
  React.useEffect(() => {
    onCloseRef.current = onClose
  })
  React.useEffect(() => {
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
  }, [scrollArmDelayMs])
  return (
    <div ref={menuRef} className="contents">
      <React.Suspense fallback={null}>{children}</React.Suspense>
    </div>
  )
}

function MailSidebarButton({
  collapsed,
  label,
  count = 0,
  children,
  ...props
}: React.ComponentProps<typeof SidebarMenuButton> & {
  collapsed: boolean
  label: string
  count?: number
}) {
  if (!collapsed) {
    return (
      <SidebarMenuButton {...props}>
        {children}
        <span className="min-w-0 truncate">{label}</span>
        {count > 0 && (
          <span className="ml-auto shrink-0 text-xs tabular-nums text-muted-foreground">
            {uiText("{0}", [count])}
          </span>
        )}
      </SidebarMenuButton>
    )
  }

  // 邮件侧栏独立控制收起状态。提示组件按需加载时保留按钮，避免整页切回加载态。
  const button = (tooltip: boolean) => (
    <SidebarMenuButton
      {...props}
      aria-label={label}
      title={tooltip ? undefined : label}
      tooltip={tooltip ? { children: label, hidden: false } : undefined}
    >
      {children}
    </SidebarMenuButton>
  )
  return <React.Suspense fallback={button(false)}>{button(true)}</React.Suspense>
}

function MailSidebarGroupHeading({
  label,
  collapsed,
  children,
  ...toggleProps
}: React.ComponentPropsWithoutRef<"button"> & { label: string; collapsed: boolean }) {
  return (
    <SidebarGroupHeading className="gap-2 py-0.5 pl-0 pointer-coarse:py-1">
      <Button
        type="button"
        variant="ghost"
        size="sm"
        className="group/expand min-w-0 px-2 font-semibold uppercase text-icon-muted hover:text-icon-hover focus-visible:text-icon-hover pointer-coarse:h-9"
        aria-expanded={!collapsed}
        {...toggleProps}
      >
        <ChevronDown
          aria-hidden="true"
          className={cn(
            "text-icon-muted transition-[color,rotate] group-hover/expand:text-icon-hover group-focus-visible/expand:text-icon-hover group-aria-expanded/expand:text-icon-selected",
            collapsed && "-rotate-90"
          )}
        />
        <span data-sidebar="group-label" className="truncate">
          {label}
        </span>
      </Button>
      {children}
    </SidebarGroupHeading>
  )
}

function SidebarSortStatus() {
  return (
    <LoaderCircle
      role="status"
      aria-label={uiText("正在保存顺序...")}
      className="size-4 shrink-0 text-icon-muted motion-safe:animate-spin"
    />
  )
}

function SidebarCreateButton({ kind, onClick }: { kind: "folder" | "label"; onClick: () => void }) {
  const label = uiText(kind === "folder" ? "新建文件夹" : "新建标签")
  return (
    <Button
      type="button"
      variant="ghost"
      size="icon"
      className="size-8 pointer-coarse:size-9"
      title={label}
      aria-label={label}
      onClick={onClick}
    >
      <Plus aria-hidden="true" />
    </Button>
  )
}

const CreateSidebarItemDialog = React.memo(
  function CreateSidebarItemDialog({
    kind,
    open,
    pending,
    onOpenChange,
    onCreate,
  }: {
    kind: "folder" | "label"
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
    const nameId = React.useId()
    const trimmed = name.trim()
    return (
      <Dialog open={open} onOpenChange={onOpenChange}>
        <DialogContent className="w-[min(92vw,28rem)] max-w-none">
          <DialogHeader>
            <DialogTitle>{uiText(kind === "folder" ? "新建文件夹" : "新建标签")}</DialogTitle>
          </DialogHeader>
          <form
            className="space-y-4"
            onSubmit={(event) => {
              event.preventDefault()
              if (trimmed) onCreate(trimmed)
            }}
          >
            <div className="space-y-2">
              <Label htmlFor={nameId}>
                {uiText(kind === "folder" ? "文件夹名称" : "标签名称")}
              </Label>
              <Input
                id={nameId}
                autoFocus
                value={name}
                onChange={(event) => setName(event.target.value)}
                disabled={pending}
                placeholder={uiText(kind === "folder" ? "例如：客户、账单、项目归档" : "标签名称")}
              />
            </div>
            <DialogFooter className="gap-2">
              <Button
                type="button"
                variant="outline"
                className={cn("min-w-0", mailReaderActionClassName)}
                onClick={() => onOpenChange(false)}
              >
                <ActionLabel icon={X}>{uiText("取消")}</ActionLabel>
              </Button>
              <Button className="min-w-0" disabled={!trimmed || pending}>
                <ActionLabel icon={Plus} pendingText={pending ? uiText("创建中...") : undefined}>
                  {uiText("创建")}
                </ActionLabel>
              </Button>
            </DialogFooter>
          </form>
        </DialogContent>
      </Dialog>
    )
  },
  (before, after) => !before.open && !after.open
)

function CompactMailView({
  mailListScope,
  title,
  hideTitle,
  listSearch,
  listSearchQuery,
  searchPending,

  icon,
  currentFolder,
  messages,
  hasPage,
  total,
  selectedIds,
  pageSelection,
  selectionDisabled,
  loading,
  pageIndex,
  pageSize,
  hasPreviousPage,
  hasNextPage,
  pageLoading,
  emptyState,
  selectedId,
  previousMessage,
  nextMessage,
  nextUnread,
  selected,
  threadMessages,
  threadFailure,
  detailLoading,
  detailFailure,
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
  clearingFolder,
  markAllReadDisabled,
  markAllReadTitle,
  onSelect,
  onToggleSelected,
  scheduledDraftIds,
  onPageSizeChange,
  onPreviousPage,
  onNextPage,
  onCloseReader,
  onStar,
  onReply,
  onReplyAll,
  onComposeTo,
  onSearchSender,
  onForward,
  onSendTimeline,
  onArchive,
  onDelete,
  onToggleRead,
  onAddLabel,
  onRemoveLabel,
  bulkPending,
  onBulkAction,
  onComposeSenders,
  onContextMenu,
  onLongPressMenu,
  canSend,
  canEditDrafts,
  canOrganize,
  canManageLabels,
  canDownloadAttachments,
  attachmentsStoredLocally,
  language,
}: {
  title: string
  hideTitle?: boolean
  mailListScope: string
  listSearch: React.ReactNode
  listSearchQuery: string
  searchPending: boolean

  icon?: React.ReactNode
  currentFolder: string | undefined
  messages: MailMessage[]
  hasPage: boolean
  total?: number
  selectedIds: string[]
  pageSelection: React.ReactNode
  selectionDisabled: boolean
  loading: boolean
  pageIndex: number
  pageSize: MailPageSize
  hasPreviousPage: boolean
  hasNextPage: boolean
  pageLoading: boolean
  emptyState: React.ReactNode
  selectedId: string | null
  previousMessage?: MailMessage
  nextMessage?: MailMessage
  nextUnread?: MailMessage
  selected?: MailMessage
  threadMessages: MailMessage[]
  threadFailure: React.ReactNode
  detailLoading: boolean
  detailFailure: React.ReactNode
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
  clearingFolder: boolean
  markAllReadDisabled: boolean
  markAllReadTitle: string
  onSelect: (id: string | null, message?: MailMessage) => void
  onToggleSelected: (id: string, checked: boolean, extend: boolean) => void
  scheduledDraftIds: Set<string>
  onPageSizeChange: (size: MailPageSize) => void
  onPreviousPage: () => void
  onNextPage: () => void
  onCloseReader: () => void
  onStar?: (message: MailMessage) => void
  onReply: (message: MailMessage) => void
  onReplyAll: (message: MailMessage) => void
  onComposeTo?: ComposeToAddress
  onSearchSender: (query: string) => void
  onForward: (message: MailMessage) => void
  onSendTimeline?: (message: MailMessage) => void
  onArchive: (message: MailMessage) => void
  onDelete: (message: MailMessage) => void
  onToggleRead: (message: MailMessage) => void
  onAddLabel: (message: MailMessage, label: MailLabel) => void
  onRemoveLabel: (message: MailMessage, labelId: string) => void
  bulkPending: boolean
  onBulkAction: (action: BulkAction) => void
  onComposeSenders?: () => void
  onContextMenu: (event: MailContextTrigger, message: MailMessage) => void
  onLongPressMenu?: (x: number, y: number, message: MailMessage) => void
  canSend: boolean
  canEditDrafts: boolean
  canOrganize: boolean
  canManageLabels: boolean
  canDownloadAttachments: boolean
  attachmentsStoredLocally: boolean
  language: Language
}) {
  useUiLanguage()

  const listRoot = React.useRef<HTMLDivElement>(null)
  const returnTo = React.useRef<{
    scope: string
    page: number
    id: string
    next?: string
    previous?: string
  } | null>(null)
  const selectedOnPage = !!selectedId && messages.some((message) => message.id === selectedId)
  React.useLayoutEffect(() => {
    if (selectedId) {
      const saved = returnTo.current
      // 页外会话成员没有列表行；保留本页最近可返回的行及其邻居。
      if (
        saved?.scope === mailListScope &&
        saved.page === pageIndex &&
        !selectedOnPage &&
        !nextMessage?.id &&
        !previousMessage?.id
      )
        return
      returnTo.current = {
        scope: mailListScope,
        page: pageIndex,
        id: selectedId,
        next: nextMessage?.id,
        previous: previousMessage?.id,
      }
      return
    }
    // 紧凑模式打开详情会卸载整个列表。返回时优先定位原行，已读被过滤则定位邻居。
    const saved = returnTo.current
    returnTo.current = null
    if (!saved || saved.scope !== mailListScope || saved.page !== pageIndex) return
    const root = listRoot.current
    if (!root || document.activeElement !== document.body) return
    const rows = Array.from(root.querySelectorAll<HTMLElement>("[data-mail-row-id]"))
    for (const id of [saved.id, saved.next, saved.previous]) {
      const target = id && rows.find((row) => row.dataset.mailRowId === id)
      if (!target) continue
      target.focus({ preventScroll: true })
      target.scrollIntoView({ block: "nearest" })
      break
    }
  }, [selectedId, mailListScope, pageIndex, selectedOnPage, nextMessage?.id, previousMessage?.id])

  if (selectedId) {
    return (
      <CompactMessageDetail
        searchQuery={listSearchQuery}

        selected={selected}
        threadMessages={threadMessages}
        threadFailure={threadFailure}
        loading={detailLoading}
        failure={detailFailure}
        labels={labels}
        labelPending={labelPending}
        previousMessage={previousMessage}
        nextMessage={nextMessage}
        nextUnread={nextUnread}
        onBack={onCloseReader}
        onSelect={onSelect}
        onStar={onStar}
        onReply={onReply}
        onReplyAll={onReplyAll}
        onComposeTo={onComposeTo}
        onSearchSender={onSearchSender}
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
        canEditDrafts={canEditDrafts}
        canOrganize={canOrganize}
        canManageLabels={canManageLabels}
        canManageBlocked={canManageBlocked}
        canDownloadAttachments={canDownloadAttachments}
        attachmentsStoredLocally={attachmentsStoredLocally}
        language={language}
      />
    )
  }

  return (
    <div
      ref={listRoot}
      data-mail-list
      className="@container/tools flex min-h-0 flex-1 flex-col bg-card"
    >
      <div className="flex min-h-12 shrink-0 flex-wrap items-center justify-between gap-x-2 gap-y-1 border-b border-border/80 px-3 py-2 sm:px-4">
        <div className="flex min-w-0 flex-[1_1_19rem] items-center gap-2 sm:gap-3">
          {pageSelection}
          {!hideTitle && (
            <div className="flex min-w-0 max-w-[25%] items-center gap-2 text-base font-semibold">
              {icon}
              <span className="truncate">{title}</span>
            </div>
          )}
          {listSearch}
        </div>
        <div className="ml-auto flex min-w-0 max-w-full flex-wrap items-center justify-end gap-1">
          {selectedIds.length > 0 ? (
            <>
              <span className="min-w-0 max-w-full rounded bg-brand-soft px-2 py-1 text-xs font-medium text-brand-strong tabular-nums [overflow-wrap:anywhere]">
                {uiText("已选 {0} 封", [selectedIds.length])}
              </span>
              {canOrganize && (
                <BulkActionMenu
                  pending={bulkPending || selectionDisabled}
                  onComposeSenders={onComposeSenders}
                  onAction={onBulkAction}
                  currentFolder={currentFolder}
                  archiveAvailable={archiveAvailable}
                />
              )}
            </>
          ) : (
            <>
              <MailRefreshButton
                onRefresh={onRefresh}
                disabled={refreshing}
                label={uiText("刷新邮件")}
              />
              {canOrganize && (
                <Button
                  variant="ghost"
                  size="icon"
                  className="size-8"
                  aria-busy={markAllReadPending}
                  aria-label={markAllReadTitle}
                  onClick={onMarkAllRead}
                  disabled={markAllReadDisabled || markAllReadPending}
                  title={markAllReadTitle}
                >
                  {markAllReadPending ? (
                    <LoaderCircle aria-hidden="true" className="motion-safe:animate-spin" />
                  ) : (
                    <MailCheck aria-hidden="true" />
                  )}
                </Button>
              )}
              {canOrganize && clearFolderLabel && (
                <Button
                  type="button"
                  variant="destructive"
                  size="icon"
                  className="size-8"
                  aria-busy={clearingFolder}
                  onClick={onClearFolder}
                  disabled={clearFolderPending || total === 0}
                  title={clearFolderLabel}
                  aria-label={clearFolderLabel}
                >
                  {clearingFolder ? (
                    <LoaderCircle aria-hidden="true" className="motion-safe:animate-spin" />
                  ) : (
                    <Trash2 aria-hidden="true" />
                  )}
                </Button>
              )}
              {hasPage && (
                <div className="ml-1 min-w-0 max-w-full rounded bg-muted/70 px-2 py-1 text-xs text-muted-foreground tabular-nums [overflow-wrap:anywhere]">
                  {typeof total === "number"
                    ? uiText("{0} / {1} 封", [messages.length, total])
                    : uiText("{0} 封", [messages.length])}
                </div>
              )}
            </>
          )}
        </div>
      </div>
      <MailListScrollArea pending={searchPending} scope={mailListScope} page={pageIndex}>
        {loading && <MessageSkeleton compact />}
        <MessageRows
          structuredSearch={attachmentsStoredLocally}
          searchQuery={listSearchQuery}
          compact
          messages={messages}
          selectedId={selectedId}
          selectedIds={selectedIds}
          selectionDisabled={selectionDisabled}
          scheduledDraftIds={scheduledDraftIds}
          onToggleSelected={onToggleSelected}
          onSelect={onSelect}
          onContextMenu={onContextMenu}
          onLongPressMenu={onLongPressMenu}
          onStar={onStar}
          canOrganize={canOrganize}
        />
        {!loading && messages.length === 0 && emptyState}
      </MailListScrollArea>
      <MailPagination
        pageIndex={pageIndex}
        pageSize={pageSize}
        itemCount={messages.length}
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

type MailboxOptionsProps = {
  mailboxes: Mailbox[]
  selectedMailbox?: Mailbox
  allSelected?: boolean
  onSelect: (mailboxId: string) => void
}

function MailboxSwitcher({ collapsed, ...options }: MailboxOptionsProps & { collapsed: boolean }) {
  useUiLanguage()
  const select = React.useRef(options.onSelect)
  React.useLayoutEffect(() => {
    select.current = options.onSelect
  }, [options.onSelect])
  const selectMailbox = React.useCallback((id: string) => select.current(id), [])
  const { allSelected, selectedMailbox } = options
  const label = allSelected ? uiText("全部邮件") : selectedMailbox?.address || uiText("当前邮箱")
  return (
    <DropdownMenu>
      <DropdownMenuTrigger asChild>
        <Button
          variant="outline"
          size={collapsed ? "icon" : "default"}
          aria-label={collapsed ? uiText("切换邮箱：{0}", [label]) : undefined}
          className={cn(
            "bg-background data-[state=open]:[&>svg]:text-icon-selected",
            mailReaderActionClassName,
            !collapsed && "min-w-0 max-w-full flex-1 justify-start px-2 text-left font-normal"
          )}
        >
          <Mail aria-hidden="true" />
          {!collapsed && (
            <>
              <span className="min-w-0 flex-1 truncate text-sm font-medium">{label}</span>
              {!allSelected && selectedMailbox?.access === "read" && (
                <Badge variant="secondary" className="h-5 px-1.5 text-[10px]">
                  {uiText("共享")}
                </Badge>
              )}
              <ChevronsUpDown aria-hidden="true" />
            </>
          )}
        </Button>
      </DropdownMenuTrigger>
      <DropdownMenuContent align="start" className="w-72">
        <MailboxOptions {...options} onSelect={selectMailbox} />
      </DropdownMenuContent>
    </DropdownMenu>
  )
}

// 邮箱可能有数百个。等下拉菜单实际挂载时再分组、置顶并创建各选项。
const mailboxCheckPlaceholderClassName = "before:size-4 before:shrink-0 before:content-['']"

const MailboxOptions = React.memo(function MailboxOptions({
  mailboxes,
  selectedMailbox,
  allSelected,
  onSelect,
}: MailboxOptionsProps) {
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
    <>
      {mailboxes.length === 0 && (
        <DropdownMenuItem disabled>{uiText("没有可用邮箱")}</DropdownMenuItem>
      )}
      {owned.length > 0 && (
        <DropdownMenuLabel className="text-xs text-muted-foreground">
          {uiText("我的邮箱")}
        </DropdownMenuLabel>
      )}
      {owned.length > 0 && (
        <DropdownMenuItem
          onSelect={() => onSelect(ALL_MAILBOXES_ID)}
          className={cn("gap-2", !allSelected && mailboxCheckPlaceholderClassName)}
        >
          {allSelected && <Check className="h-4 w-4" />}
          <Inbox />
          <span className="min-w-0 flex-1 truncate font-medium">{uiText("全部邮件")}</span>
        </DropdownMenuItem>
      )}
      {orderedOwned.map((mailbox) => (
        <DropdownMenuItem
          key={mailbox.id}
          onSelect={() => onSelect(mailbox.id)}
          className={cn(
            "gap-2",
            (allSelected || selectedMailbox?.id !== mailbox.id) && mailboxCheckPlaceholderClassName
          )}
        >
          {!allSelected && selectedMailbox?.id === mailbox.id && <Check className="h-4 w-4" />}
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
          className={cn(
            "gap-2 py-2",
            selectedMailbox?.id !== mailbox.id && mailboxCheckPlaceholderClassName
          )}
        >
          {selectedMailbox?.id === mailbox.id && <Check className="h-4 w-4" />}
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
    </>
  )
})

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
async function quoteMessage(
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
  const date =
    formatDateTime(message.sentAt, language) || formatDateTime(message.receivedAt, language)
  const headers = `----- ${marker} -----\nFrom: ${senderTitle(message)}\nTo: ${(message.to || []).join(", ")}\nDate: ${date}\nSubject: ${message.subject}`
  // 回复和转发才需要 DOMPurify 与 HTML 引用处理，保持普通列表首屏轻量。
  const { quotedComposerValue, quotedHtmlComposerValue } = await import("@/components/mail-content")
  if (message.bodyHtml && message.bodyHtml.trim()) {
    return quotedHtmlComposerValue(headers, message.bodyHtml, message.bodyText || "")
  }
  return quotedComposerValue(headers, message.bodyText || "")
}
