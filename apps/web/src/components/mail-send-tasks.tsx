import * as React from "react"
import {
  ArrowLeft,
  Check,
  ChevronDown,
  Clock3,
  History,
  LoaderCircle,
  MailOpen,
  RotateCcw,
  SlidersHorizontal,
  Trash2,
  WifiOff,
  X,
} from "lucide-react"
import {
  MailEmptyState,
  MailListTitle,
  MailRefreshButton,
  MailReader,
  MailPageSelection,
  MailListScrollArea,
  MailPagination,
  MailStateButton,
  MessageSkeleton,
  ReaderEmptyState,
} from "@/components/mail-list-parts"
import { mailReaderActionClassName } from "@/lib/mail-reader-styles"
import { MessageRows, type MessageRowData } from "@/components/mail-message-row"
import { ActionLabel } from "@/components/action-label"
import { Badge } from "@/components/ui/badge"
import { Button } from "@/components/ui/button"
import { MailListSearch } from "@/components/mail-list-search"
import { mailPageSelections, toggleMailSelection, type MailSelection } from "@/lib/mail-selection"
import { canRunDeliveryTask } from "@/lib/mail-delivery-tasks"
import {
  Dialog,
  DialogContent,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from "@/components/ui/dialog"
import {
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuItem,
  DropdownMenuSeparator,
  DropdownMenuTrigger,
} from "@/components/ui/dropdown-menu"
import { Input } from "@/components/ui/input"
import { Skeleton } from "@/components/ui/skeleton"
import type {
  ScheduledSend,
  SendQueueItem,
  SendQueueAuditEvent,
  SendQueueStatus,
} from "@/lib/api-types"
import { uiText, useLanguage as useUiLanguage } from "@/lib/language"
import { type MailPageSize } from "@/lib/mail-pagination"
import { deliveryErrorMessage } from "@/lib/ui-errors"
import { cn, formatDateTime } from "@/lib/utils"

type ScheduledStatusFilter = "all" | ScheduledSend["status"]

type DeliveryTask = ScheduledSend | SendQueueItem
type TaskSelectionAnchor = React.RefObject<MailSelection>
type PausedFetch = "initial" | "refresh"
type TaskMailRow<T extends DeliveryTask> = { id: string; message: MessageRowData; raw: T }
const noDrafts = new Set<string>()
const emptyTaskItems: [] = []
type TaskSearch = Pick<React.ComponentProps<typeof MailListSearch>, "search" | "inputRef">

// 双栏共享 React Query 返回的不可变任务。轮询只替换变化的对象，按对象复用
// 摘要可让其余 TaskRow 命中 memo；相同 ID 的新状态和批量操作仍取新对象。
function taskRowMapper<T extends DeliveryTask>(messageFor: (item: T) => MessageRowData) {
  const cache = new WeakMap<T, TaskMailRow<T>>()
  return (item: T) => {
    const cached = cache.get(item)
    if (cached) return cached
    const row = { id: item.id, message: messageFor(item), raw: item }
    cache.set(item, row)
    return row
  }
}

const scheduledRow = taskRowMapper<ScheduledSend>((item) => {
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
  const failure = item.status === "failed" && item.error ? deliveryErrorMessage(item.error) : ""
  return {
    id: item.id,
    folderId: "",
    folder: "Scheduled",
    messageUid: item.id,
    imapUid: 0,
    imapModseq: 0,
    messageId: item.id,
    subject: item.subject || uiText("(无主题)"),
    from: "",
    recipientLabel: item.to?.join(", ") || uiText("未填写收件人"),
    deliveryStatusLabel: labelName,
    to: item.to || [],
    cc: [],
    sentAt: item.sendAt,
    receivedAt: item.sendAt || item.updatedAt,
    snippet: failure || item.snippet || "",
    scheduledSnippetAt: !failure && !item.snippet ? item.sendAt : undefined,
    isRead: item.status !== "failed",
    isStarred: false,
    hasAttachments: false,
    sizeBytes: 0,
    labels: [{ id: `sched-${item.status}`, name: labelName, color: labelColor }],
  }
})

// Read task details from the already validated list result. A poll can update
// the selected entity without changing the reader or issuing a detail request.
function useTaskSelection<T extends DeliveryTask>({
  items,
  selectedTaskId,
  part,
  loading,
  pausedFetch,
  loadError,
  onSelectedTaskChange,
}: {
  items: T[]
  selectedTaskId: string | null
  part?: "left" | "right" | "both"
  loading: boolean
  pausedFetch?: PausedFetch
  loadError?: string
  onSelectedTaskChange: (id: string | null) => void
}) {
  const byId = React.useMemo(() => new Map(items.map((item) => [item.id, item])), [items])
  const selected = selectedTaskId && !loadError ? byId.get(selectedTaskId) : undefined
  const pending = loading || pausedFetch === "initial"
  React.useEffect(() => {
    if (part !== "right" && selectedTaskId && !selected && !pending) {
      onSelectedTaskChange(null)
    }
  }, [part, selectedTaskId, selected, pending, onSelectedTaskChange])
  return selected
}

function TaskReaderEmpty() {
  return <ReaderEmptyState text={uiText("点击一封任务以查看详情")} />
}

function TaskPauseNotice({ phase }: { phase: PausedFetch }) {
  if (phase === "initial") {
    return (
      <div role="status">
        <MailEmptyState
          text={uiText("网络连接已断开，联网后将继续加载。")}
          icon={<WifiOff className="size-6" />}
        />
      </div>
    )
  }
  return (
    <p role="status" className="flex items-center gap-2 px-3 py-2 text-sm text-muted-foreground">
      <WifiOff aria-hidden="true" className="shrink-0" />
      {uiText("网络连接已断开，当前显示上次结果。")}
    </p>
  )
}

function CompactTaskReader({
  children,
  pausedFetch,
}: React.PropsWithChildren<{ pausedFetch?: PausedFetch }>) {
  return (
    <section data-mail-reader className="flex min-h-0 flex-1 flex-col">
      {pausedFetch && <TaskPauseNotice phase={pausedFetch} />}
      {children}
    </section>
  )
}

export function ScheduledSendView(props: {
  part?: "left" | "right" | "both"
  selectedTaskId: string | null
  onSelectedTaskChange: (id: string | null) => void
  checkedTaskIds: string[]
  onCheckedTaskIdsChange: React.Dispatch<React.SetStateAction<string[]>>
  selectionAnchor: TaskSelectionAnchor
  items: ScheduledSend[]
  total: number
  loading: boolean
  pausedFetch?: PausedFetch
  refreshing: boolean
  loadError?: string
  query: string
  search: TaskSearch["search"]
  inputRef: TaskSearch["inputRef"]
  statusFilter: ScheduledStatusFilter
  onStatusFilterChange: (value: ScheduledStatusFilter) => void
  onRefresh: () => void
  pendingIds: ReadonlySet<string>
  onCancel: (item: ScheduledSend) => void
  onBatchCancel: (items: ScheduledSend[]) => void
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
    { value: "canceled", label: "已取消" },
  ]

  const renderDetail = (item: ScheduledSend, onClose: () => void) => {
    const canCancelItem = item.status === "pending" || item.status === "failed"
    return (
      <MailReader
        messageKey={item.id}
        header={
          <>
            <div className="mb-4 flex flex-wrap items-start justify-between gap-3">
              <div className="flex min-w-0 basis-full items-center gap-2 sm:basis-auto">
                {props.part === "both" && (
                  <Button
                    variant="ghost"
                    size="icon"
                    className="size-8"
                    onClick={onClose}
                    aria-label={uiText("返回列表")}
                  >
                    <ArrowLeft />
                  </Button>
                )}
                <h2 className="min-w-0 break-words text-xl font-semibold tracking-tight">
                  {item.subject || uiText("(无主题)")}
                </h2>
              </div>
              <div className="ml-auto flex max-w-full shrink-0 flex-wrap justify-end gap-2">
                <Button
                  variant="outline"
                  size="sm"
                  className={cn("min-w-0 max-w-full", mailReaderActionClassName)}
                  onClick={onClose}
                >
                  <ActionLabel icon={X}>{uiText("关闭")}</ActionLabel>
                </Button>
                {props.canMutate && canCancelItem && (
                  <Button
                    variant="destructive"
                    size="sm"
                    className="min-w-0 max-w-full"
                    aria-busy={props.pendingIds.has(item.id)}
                    disabled={props.pendingIds.has(item.id)}
                    onClick={() => props.onCancel(item)}
                  >
                    <ActionLabel
                      icon={item.status === "failed" ? Trash2 : X}
                      pendingText={props.pendingIds.has(item.id) ? uiText("处理中...") : undefined}
                    >
                      {uiText(item.status === "failed" ? "移除记录" : "取消发送")}
                    </ActionLabel>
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
          </>
        }
      >
        <div className="space-y-5 p-4 @lg/reader:px-6">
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
            <div className="rounded-lg border border-destructive/25 bg-destructive/5 p-4 text-sm leading-relaxed text-destructive [overflow-wrap:anywhere]">
              <div className="mb-1.5 font-medium">{uiText("失败原因")}</div>
              <div className="whitespace-pre-wrap break-words leading-relaxed">
                {uiText(deliveryErrorMessage(item.error))}
              </div>
            </div>
          )}
        </div>
      </MailReader>
    )
  }

  const selected = useTaskSelection(props)
  if (props.part === "right")
    return selected ? (
      renderDetail(selected, () => props.onSelectedTaskChange(null))
    ) : (
      <TaskReaderEmpty />
    )
  const compact = props.part !== "left"
  if (compact && selected)
    return (
      <CompactTaskReader pausedFetch={props.pausedFetch}>
        {renderDetail(selected, () => props.onSelectedTaskChange(null))}
      </CompactTaskReader>
    )

  return (
    <MailboxStyleListView
      compact={compact}
      selectedTaskId={selected?.id ?? null}
      onSelectedTaskChange={props.onSelectedTaskChange}
      checkedTaskIds={props.checkedTaskIds}
      onCheckedTaskIdsChange={props.onCheckedTaskIdsChange}
      selectionAnchor={props.selectionAnchor}
      pendingIds={props.pendingIds}
      title={uiText("定时发送")}
      items={props.loadError ? emptyTaskItems : props.items}
      mapRow={scheduledRow}
      total={props.total}
      loading={props.loading}
      pausedFetch={props.pausedFetch}
      refreshing={props.refreshing}
      loadError={props.loadError}
      query={props.query}
      search={props.search}
      localSearch
      inputRef={props.inputRef}
      onClearFilters={() => props.onStatusFilterChange("all")}
      filterActive={props.statusFilter !== "all"}
      filterLabel={statusOptions.find((o) => o.value === props.statusFilter)?.label || "筛选"}
      filterOptions={statusOptions.map((o) => ({ value: o.value, label: o.label }))}
      onFilterSelect={(v) => props.onStatusFilterChange(v as ScheduledStatusFilter)}
      onRefresh={props.onRefresh}
      onBatchCancel={
        props.canMutate ? (items) => props.onBatchCancel(items.map((it) => it.raw)) : undefined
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
      hasPreviousPage={!props.loadError && props.pageIndex > 0}
      hasNextPage={props.pageIndex + 1 < Math.max(1, Math.ceil(props.total / props.pageSize))}
      onNextPage={() =>
        props.onPageIndexChange(
          Math.min(Math.max(0, Math.ceil(props.total / props.pageSize) - 1), props.pageIndex + 1)
        )
      }
      onPreviousPage={() => props.onPageIndexChange(Math.max(0, props.pageIndex - 1))}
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

const queueRow = taskRowMapper<SendQueueItem>((item) => {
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
  const recipients = item.recipients?.join(", ") || ""
  const snippet = failure
    ? deliveryErrorMessage(failure)
    : rejected > 0
      ? `${uiText("{0} 个收件人被拒收", [rejected])} · ${recipients}`
      : `${uiText("发给 {0}", [recipients || "未记录收件人"])} · ${uiText(sendQueueSourceLabel(item.source))}`
  return {
    id: item.id,
    folderId: "",
    folder: "SendQueue",
    messageUid: item.id,
    imapUid: 0,
    imapModseq: 0,
    messageId: item.messageId || item.id,
    subject: item.subject || uiText("(无主题)"),
    from: item.headerFrom || item.mailFrom || "",
    recipientLabel: recipients || uiText("未记录收件人"),
    deliveryStatusLabel: info.text,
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
})

export function SendQueueView({
  part,
  filterKey,
  selectedTaskId,
  onSelectedTaskChange,
  checkedTaskIds,
  onCheckedTaskIdsChange,
  selectionAnchor,
  items,
  total,
  nextCursor,
  onAdvancePage,
  loading,
  pausedFetch,
  refreshing,
  loadError,
  onRefresh,
  status,
  messageId,
  recipient,
  from,
  to,
  pendingIds,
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
  search,
  inputRef,
  pageIndex,
  pageSize,
  onPreviousPage,
  onPageSizeChange,
}: {
  part?: "left" | "right" | "both"
  filterKey: string
  selectedTaskId: string | null
  onSelectedTaskChange: (id: string | null) => void
  checkedTaskIds: string[]
  onCheckedTaskIdsChange: React.Dispatch<React.SetStateAction<string[]>>
  selectionAnchor: TaskSelectionAnchor
  items: SendQueueItem[]
  total?: number
  nextCursor: string
  onAdvancePage: (cursor: string) => void
  loading: boolean
  pausedFetch?: PausedFetch
  refreshing: boolean
  loadError?: string
  onRefresh: () => void
  status: SendQueueStatus | "all"
  messageId: string
  recipient: string
  from: string
  to: string
  pendingIds: ReadonlySet<string>
  onStatusChange: (status: SendQueueStatus | "all") => void
  onMessageIdChange: (value: string) => void
  onRecipientChange: (value: string) => void
  onFromChange: (value: string) => void
  onToChange: (value: string) => void
  onClearFilters: () => void
  onRetry: (item: SendQueueItem) => void
  onCancel: (item: SendQueueItem) => void
  onBatchCancel: (items: SendQueueItem[]) => void
  onBatchRetry?: (items: SendQueueItem[]) => void
  onAudit: (item: SendQueueItem, trigger: HTMLButtonElement) => void
  onClearQueue: () => void
  clearing: boolean
  activeCount: number
  canMutate: boolean
  searchQuery: string
  search: TaskSearch["search"]
  inputRef: TaskSearch["inputRef"]
  pageIndex: number
  pageSize: MailPageSize
  onPreviousPage: () => void
  onPageSizeChange: (size: MailPageSize) => void
}) {
  useUiLanguage()

  const filterId = React.useId()
  const [filterDialogOpen, setFilterDialogOpen] = React.useState(false)
  const filterActive =
    status !== "all" || !!messageId.trim() || !!recipient.trim() || !!from || !!to
  const filtered = filterActive || !!searchQuery.trim()
  // 活动任务数不含投递历史。只有未筛选的结果才能确认整个邮箱没有可清理的记录。
  const queueEmpty =
    !filtered &&
    activeCount === 0 &&
    (total === 0 || (total === undefined && pageIndex === 0 && !items.length && !nextCursor))

  const renderDetail = (item: SendQueueItem, onClose: () => void) => {
    const canRetry = canRunDeliveryTask(item, "retry")
    const retryScheduled = item.status === "failed" && item.retryState === "scheduled"
    const canCancel = item.status === "queued" || item.status === "failed"
    const failure = item.lastError || item.error || item.failureReason || ""

    return (
      <MailReader
        messageKey={item.id}
        header={
          <>
            <div className="mb-4 flex flex-wrap items-start justify-between gap-3">
              <div className="flex min-w-0 basis-full items-center gap-2 sm:basis-auto">
                {part === "both" && (
                  <Button
                    variant="ghost"
                    size="icon"
                    className="size-8"
                    onClick={onClose}
                    aria-label={uiText("返回列表")}
                  >
                    <ArrowLeft />
                  </Button>
                )}
                <h2 className="min-w-0 break-words text-xl font-semibold tracking-tight">
                  {item.subject || uiText("(无主题)")}
                </h2>
              </div>
              <div className="ml-auto flex max-w-full shrink-0 flex-wrap justify-end gap-2">
                <Button
                  variant="outline"
                  size="sm"
                  className={cn("min-w-0 max-w-full", mailReaderActionClassName)}
                  disabled={loading}
                  onClick={(event) => onAudit(item, event.currentTarget)}
                >
                  <ActionLabel icon={History}>{uiText("时间线")}</ActionLabel>
                </Button>
                {canMutate && canRetry && (
                  <Button
                    variant="outline"
                    size="sm"
                    className={cn("min-w-0 max-w-full", mailReaderActionClassName)}
                    aria-busy={pendingIds.has(item.id)}
                    disabled={clearing || pendingIds.has(item.id)}
                    onClick={() => onRetry(item)}
                  >
                    <ActionLabel
                      icon={RotateCcw}
                      pendingText={pendingIds.has(item.id) ? uiText("重试任务") : undefined}
                    >
                      {uiText("重试任务")}
                    </ActionLabel>
                  </Button>
                )}
                {canMutate && canCancel && (
                  <Button
                    variant="destructive"
                    size="sm"
                    className="min-w-0 max-w-full"
                    aria-busy={pendingIds.has(item.id)}
                    disabled={clearing || pendingIds.has(item.id)}
                    onClick={() => onCancel(item)}
                  >
                    <ActionLabel
                      icon={X}
                      pendingText={pendingIds.has(item.id) ? uiText("取消任务") : undefined}
                    >
                      {uiText("取消任务")}
                    </ActionLabel>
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
          </>
        }
      >
        <div className="space-y-5 p-4 @lg/reader:px-6">
          <div className="flex flex-wrap items-center gap-2">
            <SendQueueStatusBadge status={item.status} retrying={retryScheduled} />
            <span className="text-xs text-muted-foreground">
              {uiText(sendQueueSourceLabel(item.source))}
            </span>
          </div>
          {item.status === "failed" && item.payloadAvailable === false && (
            <p className="text-sm text-muted-foreground">
              {uiText("原始报文")}：{uiText("已清理，无法重试")}
            </p>
          )}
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
            <div className="rounded-lg border border-destructive/25 bg-destructive/5 p-4 text-sm leading-relaxed text-destructive [overflow-wrap:anywhere]">
              <div className="mb-1.5 font-medium">{uiText("失败原因")}</div>
              <div className="whitespace-pre-wrap break-words leading-relaxed">
                {uiText(deliveryErrorMessage(failure))}
              </div>
              {item.status === "failed" && (
                <div className="mt-2 text-muted-foreground">
                  {retryScheduled
                    ? item.nextAttemptAt
                      ? uiText("将于 {0} 自动重试", [formatDateTime(item.nextAttemptAt)])
                      : uiText("等待自动重试，具体时间待定")
                    : uiText("已停止自动重试")}
                </div>
              )}
            </div>
          )}
        </div>
      </MailReader>
    )
  }

  const selected = useTaskSelection({
    items,
    selectedTaskId,
    loadError,
    loading,
    pausedFetch,
    part,
    onSelectedTaskChange,
  })
  if (part === "right")
    return selected ? renderDetail(selected, () => onSelectedTaskChange(null)) : <TaskReaderEmpty />
  const compact = part !== "left"
  if (compact && selected)
    return (
      <CompactTaskReader pausedFetch={pausedFetch}>
        {renderDetail(selected, () => onSelectedTaskChange(null))}
      </CompactTaskReader>
    )

  return (
    <>
      <MailboxStyleListView
        compact={compact}
        selectedTaskId={selected?.id ?? null}
        onSelectedTaskChange={onSelectedTaskChange}
        checkedTaskIds={checkedTaskIds}
        onCheckedTaskIdsChange={onCheckedTaskIdsChange}
        selectionAnchor={selectionAnchor}
        pendingIds={pendingIds}
        clearing={clearing}
        title={uiText("发送队列")}
        filterKey={filterKey}
        items={loading || loadError ? emptyTaskItems : items}
        mapRow={queueRow}
        total={total}
        loading={loading}
        pausedFetch={pausedFetch}
        refreshing={refreshing}
        loadError={loadError}
        query={searchQuery}
        search={search}
        inputRef={inputRef}
        filterActive={filterActive}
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
        onBatchCancel={canMutate ? (list) => onBatchCancel(list.map((r) => r.raw)) : undefined}
        onBatchRetry={
          canMutate && onBatchRetry ? (list) => onBatchRetry(list.map((r) => r.raw)) : undefined
        }
        onClearAll={
          canMutate
            ? {
                onClear: onClearQueue,
                disabled: clearing || pendingIds.size > 0 || queueEmpty,
                label: uiText("清空发送队列"),
              }
            : undefined
        }
        emptyText={filtered ? uiText("当前筛选没有匹配的发送任务") : uiText("发送队列为空")}
        pageIndex={pageIndex}
        pageSize={pageSize}
        onPageSizeChange={onPageSizeChange}
        hasPreviousPage={pageIndex > 0}
        hasNextPage={
          !!nextCursor && (total === undefined || pageIndex + 1 < Math.ceil(total / pageSize))
        }
        onNextPage={() => {
          if (nextCursor) onAdvancePage(nextCursor)
        }}
        onPreviousPage={onPreviousPage}
      />
      <Dialog open={filterDialogOpen} onOpenChange={setFilterDialogOpen}>
        <DialogContent aria-describedby={undefined} className="sm:max-w-md">
          <DialogHeader>
            <DialogTitle>{uiText("高级筛选")}</DialogTitle>
          </DialogHeader>
          <div className="space-y-3">
            <div className="space-y-1.5">
              <label
                htmlFor={`${filterId}-message-id`}
                className="text-xs font-medium text-muted-foreground"
              >
                Message-ID
              </label>
              <Input
                id={`${filterId}-message-id`}
                value={messageId}
                onChange={(e) => onMessageIdChange(e.target.value)}
                placeholder={uiText("精确匹配 Message-ID")}
              />
            </div>
            <div className="space-y-1.5">
              <label
                htmlFor={`${filterId}-recipient`}
                className="text-xs font-medium text-muted-foreground"
              >
                {uiText("收件人")}
              </label>
              <Input
                id={`${filterId}-recipient`}
                value={recipient}
                onChange={(e) => onRecipientChange(e.target.value)}
                placeholder={uiText("按收件人地址筛选")}
              />
            </div>
            <div className="grid grid-cols-2 gap-2">
              <div className="space-y-1.5">
                <label
                  htmlFor={`${filterId}-from`}
                  className="text-xs font-medium text-muted-foreground"
                >
                  {uiText("开始时间")}
                </label>
                <Input
                  id={`${filterId}-from`}
                  type="datetime-local"
                  value={from}
                  onChange={(e) => onFromChange(e.target.value)}
                />
              </div>
              <div className="space-y-1.5">
                <label
                  htmlFor={`${filterId}-to`}
                  className="text-xs font-medium text-muted-foreground"
                >
                  {uiText("结束时间")}
                </label>
                <Input
                  id={`${filterId}-to`}
                  type="datetime-local"
                  value={to}
                  onChange={(e) => onToChange(e.target.value)}
                />
              </div>
            </div>
          </div>
          <DialogFooter className="[&>button]:min-w-0">
            <Button
              type="button"
              variant="outline"
              className={mailReaderActionClassName}
              onClick={() => {
                onClearFilters()
                setFilterDialogOpen(false)
              }}
            >
              <ActionLabel icon={X}>{uiText("重置筛选")}</ActionLabel>
            </Button>
            <Button type="button" onClick={() => setFilterDialogOpen(false)}>
              <ActionLabel icon={Check}>{uiText("完成")}</ActionLabel>
            </Button>
          </DialogFooter>
        </DialogContent>
      </Dialog>
    </>
  )
}

// MailboxStyleListView 与收件箱共用同一套页面骨架：顶部搜索+筛选、标题行+工具按钮、
// ResizablePanel 双栏、MessageRow / CompactMessageRow 列表行、MailPagination 分页。

function MailboxStyleListView<T extends DeliveryTask>({
  compact: compactMode,
  selectedTaskId,
  onSelectedTaskChange,
  checkedTaskIds,
  onCheckedTaskIdsChange,
  selectionAnchor: anchor,
  title,
  items,
  mapRow,
  total,
  loading,
  pausedFetch,
  refreshing,
  loadError,
  query,
  search,
  localSearch = false,
  inputRef,
  filterActive,
  filterKey,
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
  pendingIds,
  clearing,
  emptyText,
  pageIndex,
  pageSize,
  onPageSizeChange,
  hasPreviousPage,
  hasNextPage,
  onNextPage,
  onPreviousPage,
}: {
  compact: boolean
  selectedTaskId: string | null
  onSelectedTaskChange: (id: string | null) => void
  checkedTaskIds: string[]
  onCheckedTaskIdsChange: React.Dispatch<React.SetStateAction<string[]>>
  selectionAnchor: TaskSelectionAnchor
  title: string
  items: T[]
  mapRow: (item: T) => TaskMailRow<T>
  total?: number
  loading: boolean
  pausedFetch?: PausedFetch
  refreshing: boolean
  loadError?: string
  query: string
  search: TaskSearch["search"]
  localSearch?: boolean
  inputRef: TaskSearch["inputRef"]
  filterActive: boolean
  filterKey?: string
  filterLabel: string
  filterOptions: { value: string; label: string }[]
  onFilterSelect: (value: string) => void
  onExtraFilterClick?: () => void
  extraFilterLabel?: string
  onClearFilters?: () => void
  onRefresh: () => void
  onBatchCancel?: (items: TaskMailRow<T>[]) => void
  onBatchRetry?: (items: TaskMailRow<T>[]) => void
  pendingIds: ReadonlySet<string>
  clearing?: boolean
  onClearAll?: { onClear: () => void; disabled: boolean; label: string }
  emptyText: string
  pageIndex: number
  pageSize: MailPageSize
  onPageSizeChange: (size: MailPageSize) => void
  hasPreviousPage: boolean
  hasNextPage: boolean
  onNextPage: () => void
  onPreviousPage: () => void
}) {
  useUiLanguage()

  const selectedId = selectedTaskId
  const rows = React.useMemo(() => items.map(mapRow), [items, mapRow])
  const setSelectedId = onSelectedTaskChange
  const checkedIds = checkedTaskIds
  const setCheckedIds = onCheckedTaskIdsChange
  const pending = loading || pausedFetch === "initial"

  React.useEffect(() => {
    if (pending || loadError) return
    // 分页会重新切出 rows 数组。只在勾选项超出当前页时更新，避免触发连续渲染。
    if (!checkedIds.length) return
    const visibleIds = new Set(rows.map((row) => row.id))
    if (checkedIds.some((id) => !visibleIds.has(id))) {
      const remaining = checkedIds.filter((id) => visibleIds.has(id))
      if (anchor.current.ids === checkedIds) {
        anchor.current = {
          ids: remaining,
          anchor:
            anchor.current.anchor && visibleIds.has(anchor.current.anchor)
              ? anchor.current.anchor
              : undefined,
        }
      }
      // 清理只属于本次可见页快照，期间用户的新选择交给下一次渲染核对。
      setCheckedIds((prev) => (prev === checkedIds ? remaining : prev))
    }
  }, [rows, pending, loadError, checkedIds, setCheckedIds, anchor])

  const canOrganize = !loadError && !!onBatchCancel
  const checked = new Set(checkedIds)
  const checkedRows = loadError ? [] : rows.filter((row) => checked.has(row.id))
  const checkedCount = checkedRows.length
  const batchPending = clearing || checkedRows.some((row) => pendingIds.has(row.id))
  const messages = React.useMemo(() => rows.map((row) => row.message), [rows])
  const choices = React.useMemo(
    () => mailPageSelections(messages, checkedIds),
    [messages, checkedIds]
  )
  const cancelAction = onBatchRetry ? "cancel" : "cancelSchedule"
  const options: [string, string[]][] = [
    [
      "可取消的任务",
      rows.filter((row) => canRunDeliveryTask(row.raw, cancelAction)).map((row) => row.id),
    ],
  ]
  if (onBatchRetry)
    options.push([
      "可重试的任务",
      rows.filter((row) => canRunDeliveryTask(row.raw, "retry")).map((row) => row.id),
    ])
  const toggle = (id: string, value: boolean, extend: boolean) => {
    if (!canOrganize || clearing || pending) return
    const next = toggleMailSelection(
      {
        ids: checkedIds,
        anchor: anchor.current.ids === checkedIds ? anchor.current.anchor : undefined,
      },
      new Set(choices.all),
      id,
      value,
      extend
    )
    anchor.current = next
    setCheckedIds(next.ids)
  }
  const selection = canOrganize && (
    <MailPageSelection
      tasks
      all={choices.all}
      inverse={choices.inverse}
      options={options}
      disabled={!!clearing || pending || batchPending}
      onChange={setCheckedIds}
    />
  )

  const batchActionMenu =
    checkedCount > 0 ? (
      <DropdownMenu>
        <DropdownMenuTrigger asChild>
          <Button
            disabled={batchPending}
            type="button"
            variant="outline"
            size="sm"
            className="group/menu min-w-0 max-w-full"
          >
            <span className="truncate">{uiText("批量操作")}</span>
            <ChevronDown
              aria-hidden="true"
              className="text-icon-muted transition-[color,rotate] group-hover/menu:text-icon-hover group-focus-visible/menu:text-icon-hover group-data-[state=open]/menu:text-icon-selected group-data-[state=open]/menu:rotate-180"
            />
          </Button>
        </DropdownMenuTrigger>
        <DropdownMenuContent align="end">
          {onBatchRetry && (
            <DropdownMenuItem
              disabled={
                batchPending || !checkedRows.some((row) => canRunDeliveryTask(row.raw, "retry"))
              }
              onSelect={() => {
                onBatchRetry(checkedRows)
              }}
            >
              <RotateCcw className="h-4 w-4" />
              {uiText("重试选中任务")}
            </DropdownMenuItem>
          )}
          {onBatchCancel && (
            <DropdownMenuItem
              variant="destructive"
              disabled={
                batchPending ||
                !checkedRows.some((row) => canRunDeliveryTask(row.raw, cancelAction))
              }
              onSelect={() => {
                onBatchCancel(checkedRows)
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
          variant={filterActive ? "secondary" : "outline"}
          size={compactMode ? "sm" : "default"}
          aria-label={uiText(filterLabel)}
          title={uiText(filterLabel)}
          className={cn(
            "group/menu min-w-0 max-w-full shrink-0 gap-1.5 px-2.5 text-xs @min-[11rem]/search:max-w-1/2 @max-[18rem]/tools:aspect-square @max-[18rem]/tools:p-0",
            filterActive && "forced-colors:border-[ButtonText] forced-colors:underline"
          )}
        >
          <SlidersHorizontal
            aria-hidden="true"
            className={cn(
              "transition-colors group-hover/menu:text-icon-hover group-focus-visible/menu:text-icon-hover group-data-[state=open]/menu:text-icon-selected",
              filterActive ? "text-icon-selected" : "text-icon-muted"
            )}
          />
          <span className="hidden truncate @[18rem]/tools:block">{uiText(filterLabel)}</span>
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

  const searchInput = (
    <MailListSearch
      compact={compactMode}
      search={search}
      inputRef={inputRef}
      pending={loading}
      localSearch={localSearch}
      taskFilter={filterMenu}
    />
  )
  const toolbarActions = (
    <>
      <MailRefreshButton
        onRefresh={onRefresh}
        disabled={refreshing || !!pausedFetch}
        spinning={refreshing}
        label={uiText("刷新")}
      />
      {onClearFilters && filterActive && (
        <Button
          variant="ghost"
          size="icon"
          className="size-8"
          onClick={onClearFilters}
          title={uiText("重置筛选")}
          aria-label={uiText("重置筛选")}
        >
          <X className="h-4 w-4" />
        </Button>
      )}
      {onClearAll && !loadError && (
        <Button
          type="button"
          variant="destructive"
          size="icon"
          className="size-8"
          onClick={onClearAll.onClear}
          aria-busy={clearing}
          disabled={onClearAll.disabled || pending}
          title={onClearAll.label}
          aria-label={onClearAll.label}
        >
          {clearing ? (
            <LoaderCircle aria-hidden="true" className="motion-safe:animate-spin" />
          ) : (
            <Trash2 aria-hidden="true" />
          )}
        </Button>
      )}
    </>
  )

  const listContent = (
    <MailListScrollArea
      scope={filterKey ?? JSON.stringify([pageSize, filterLabel, query])}
      page={pageIndex}
      pending={loading && !loadError}
    >
      {loadError && <TaskLoadError message={loadError} retrying={refreshing} onRetry={onRefresh} />}
      {pausedFetch && <TaskPauseNotice phase={pausedFetch} />}
      {loading && <MessageSkeleton compact={compactMode} />}
      {!pending && !loadError && (
        <MessageRows
          messages={messages}
          compact={compactMode}
          searchQuery={query}
          structuredSearch={false}
          selectedId={selectedId}
          selectedIds={checkedIds}
          scheduledDraftIds={noDrafts}
          canOrganize={canOrganize}
          selectionDisabled={clearing}
          onSelect={setSelectedId}
          onToggleSelected={toggle}
          onContextMenu={(event) => event.preventDefault()}
          onLongPressMenu={(_x, _y, message) => toggle(message.id, !checked.has(message.id), false)}
        />
      )}
      {!pending && !loadError && rows.length === 0 && (
        <MailEmptyState
          text={emptyText}
          icon={<MailOpen className="h-6 w-6" />}
          action={
            onClearFilters && filterActive ? (
              <MailStateButton type="button" icon={X} onClick={onClearFilters}>
                {uiText("重置筛选")}
              </MailStateButton>
            ) : undefined
          }
        />
      )}
    </MailListScrollArea>
  )

  // 队列可沿已保存的游标返回上一页，定时发送的本地分页则依赖整份列表。
  const pagination = (!loadError || hasPreviousPage) && (
    <MailPagination
      pageIndex={pageIndex}
      pageSize={pageSize}
      itemCount={rows.length}
      totalCount={pending || loadError ? undefined : total}
      hasPreviousPage={hasPreviousPage}
      hasNextPage={!loadError && hasNextPage}
      loading={loading || refreshing}
      onPageSizeChange={onPageSizeChange}
      onPreviousPage={onPreviousPage}
      onNextPage={onNextPage}
    />
  )

  const singlePane = (
    <div data-mail-list className="@container/tools flex min-h-0 flex-1 flex-col bg-card">
      <div className="flex min-h-12 shrink-0 flex-wrap items-center justify-between gap-2 border-b border-border/80 px-3 py-2 sm:px-4">
        <div className="flex min-w-0 flex-[1_1_10rem] items-center gap-2">
          {selection}
          <span className="hidden max-w-[25%] truncate font-semibold @sm/tools:inline">
            {title}
          </span>
          {searchInput}
        </div>
        <div className="ml-auto flex min-w-0 max-w-full flex-wrap items-center justify-end gap-1">
          {checkedCount > 0 ? (
            <>
              <span className="min-w-0 max-w-full rounded bg-brand-soft px-1.5 py-1 text-xs font-medium text-brand-strong tabular-nums [overflow-wrap:anywhere]">
                {uiText("已选 {0}", [checkedCount])}
              </span>
              {batchActionMenu}
            </>
          ) : (
            <>{toolbarActions}</>
          )}
        </div>
      </div>
      {listContent}
      {pagination}
    </div>
  )

  if (compactMode) return singlePane

  return (
    <div data-mail-list className="@container/tools flex h-full min-h-0 flex-col bg-card">
      <div className="relative z-20 shrink-0 px-2 pt-3 @xs/tools:px-3 @sm/tools:px-4">
        <div className="flex items-center gap-2">{searchInput}</div>
      </div>
      <div className="shrink-0 border-b border-border/80 px-2 py-2 @xs/tools:px-3 @sm/tools:px-4">
        <div className="flex min-w-0 max-w-full items-center justify-between gap-2">
          <div className="flex min-w-0 max-w-full flex-1 flex-wrap items-center gap-1 @xs/tools:gap-2">
            {selection}
            <MailListTitle title={title} />
            {checkedCount > 0 ? (
              <>
                <span className="min-w-0 max-w-full rounded bg-brand-soft px-1.5 py-1 text-xs font-medium text-brand-strong tabular-nums [overflow-wrap:anywhere]">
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

function TaskLoadError({
  message,
  retrying,
  onRetry,
}: {
  message: string
  retrying: boolean
  onRetry: () => void
}) {
  return (
    <div role="alert" className="space-y-3 p-6 text-center text-sm">
      <p className="text-destructive [overflow-wrap:anywhere]">{uiText(message)}</p>
      <MailStateButton
        type="button"
        icon={RotateCcw}
        aria-busy={retrying}
        onClick={onRetry}
        disabled={retrying}
      >
        {uiText(retrying ? "正在重试…" : "重试")}
      </MailStateButton>
    </div>
  )
}

export function SendQueueAuditDialog({
  open,
  subject,
  loading,
  pausedFetch,
  loadError,
  onRetry,
  events,
  onOpenChange,
  onCloseAutoFocus,
}: {
  open: boolean
  subject?: string
  loading: boolean
  pausedFetch?: PausedFetch
  loadError?: string
  onRetry: () => void
  events: SendQueueAuditEvent[]
  onOpenChange: (open: boolean) => void
  onCloseAutoFocus: (event: Event) => void
}) {
  useUiLanguage()
  const showEvents = !loading && !loadError && pausedFetch !== "initial"

  return (
    <Dialog open={open} onOpenChange={onOpenChange}>
      <DialogContent className="w-[min(92vw,42rem)] max-w-none" onCloseAutoFocus={onCloseAutoFocus}>
        <DialogHeader>
          <DialogTitle className="wrap-anywhere">
            {uiText("投递时间线")}
            {subject && ` · ${subject}`}
          </DialogTitle>
        </DialogHeader>
        <div className="max-h-[60vh] overflow-auto pr-1">
          {loadError && <TaskLoadError message={loadError} retrying={loading} onRetry={onRetry} />}
          {pausedFetch && <TaskPauseNotice phase={pausedFetch} />}
          {loading && !loadError && (
            <div className="space-y-3">
              {Array.from({ length: 4 }).map((_, index) => (
                <Skeleton key={index} className="h-14 w-full" />
              ))}
            </div>
          )}
          {showEvents && events.length === 0 && (
            <div className="rounded-lg border border-dashed border-border/80 bg-muted/20 p-6 text-center text-sm text-muted-foreground">
              {uiText("暂无投递事件")}
            </div>
          )}
          {showEvents && events.length > 0 && (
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
                      <span className="w-full rounded bg-destructive/[0.08] px-2 py-1.5 leading-relaxed text-destructive [overflow-wrap:anywhere]">
                        {uiText(deliveryErrorMessage(event.error))}
                      </span>
                    )}
                  </div>
                </div>
              ))}
            </div>
          )}
        </div>
        <DialogFooter className="[&>button]:min-w-0">
          <Button
            type="button"
            variant="outline"
            className={mailReaderActionClassName}
            onClick={() => onOpenChange(false)}
          >
            <ActionLabel icon={X}>{uiText("关闭")}</ActionLabel>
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
