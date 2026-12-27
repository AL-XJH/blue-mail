import * as React from "react"
import {
  ChevronDown,
  ChevronLeft,
  Clock3,
  History,
  Mail,
  MailOpen,
  RefreshCcw,
  RotateCcw,
  Search,
  SlidersHorizontal,
  Trash2,
  X,
} from "lucide-react"
import { MailEmptyState, MailPagination, MessageSkeleton } from "@/components/mail-list-parts"
import { CompactMessageRow, MessageRow } from "@/components/mail-message-row"
import { Badge } from "@/components/ui/badge"
import { Button } from "@/components/ui/button"
import { Checkbox } from "@/components/ui/checkbox"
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
import { ScrollArea } from "@/components/ui/scroll-area"
import { Skeleton } from "@/components/ui/skeleton"
import { useIsMobile } from "@/hooks/use-mobile"
import type {
  MailMessage,
  ScheduledSend,
  SendQueueItem,
  SendQueueAuditEvent,
  SendQueueStatus,
} from "@/lib/api-types"
import { uiText, useLanguage as useUiLanguage } from "@/lib/language"
import { MAX_SEARCH_QUERY_LENGTH, type MailPageSize } from "@/lib/mail-pagination"
import { deliveryErrorMessage } from "@/lib/ui-errors"
import { cn, formatDateTime } from "@/lib/utils"

type ScheduledStatusFilter = "all" | ScheduledSend["status"]

type TaskMailRow = { id: string; message: MailMessage; raw: unknown }

// 双栏共享 React Query 返回的不可变任务。轮询只替换变化的对象，按对象复用
// 摘要可让其余 TaskRow 命中 memo；相同 ID 的新状态和批量操作仍取新对象。
function taskRowMapper<T extends { id: string }>(messageFor: (item: T) => MailMessage) {
  const cache = new WeakMap<T, TaskMailRow>()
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
  const recipients = item.to?.length ? item.to.join(", ") : "未填写收件人"
  return {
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
})

export function ScheduledSendView(props: {
  part?: "left" | "right" | "both"
  selectedTaskId: string | null
  onSelectedTaskChange: (id: string | null) => void
  checkedTaskIds: string[]
  onCheckedTaskIdsChange: React.Dispatch<React.SetStateAction<string[]>>
  items: ScheduledSend[]
  total: number
  loading: boolean
  refreshing: boolean
  loadError?: string
  query: string
  onQueryChange: (value: string) => void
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
  ]

  const rows = React.useMemo(() => props.items.map(scheduledRow), [props.items])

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
                  disabled={props.pendingIds.has(item.id)}
                  onClick={() => props.onCancel(item)}
                >
                  <Trash2 className="h-4 w-4" />
                  {props.pendingIds.has(item.id)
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
      pendingIds={props.pendingIds}
      title={uiText("定时发送")}
      rows={rows}
      total={props.total}
      loading={props.loading}
      refreshing={props.refreshing}
      loadError={props.loadError}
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
  const snippet = failure
    ? deliveryErrorMessage(failure)
    : rejected > 0
      ? `${uiText("{0} 个收件人被拒收", [rejected])} · ${item.recipients?.join(", ") || ""}`
      : `${uiText("发给 {0}", [item.recipients?.join(", ") || "未记录收件人"])} · ${uiText(sendQueueSourceLabel(item.source))}`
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
})

export function SendQueueView({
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

  const rows = React.useMemo(() => items.map(queueRow), [items])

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
                  disabled={clearing || pendingIds.has(item.id)}
                  onClick={() => onRetry(item)}
                >
                  <RotateCcw className={cn("h-4 w-4", pendingIds.has(item.id) && "animate-spin")} />
                  {uiText("重试任务")}
                </Button>
              )}
              {canMutate && canCancel && (
                <Button
                  variant="outline"
                  size="sm"
                  className="border-destructive/30 text-destructive hover:border-destructive/50 hover:bg-destructive/10 hover:text-destructive"
                  disabled={clearing || pendingIds.has(item.id)}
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
        pendingIds={pendingIds}
        clearing={clearing}
        title={uiText("发送队列")}
        rows={rows}
        total={total}
        loading={loading}
        refreshing={refreshing}
        loadError={loadError}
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
            ? (list) => onBatchRetry(list.map((r) => r.raw as SendQueueItem))
            : undefined
        }
        onClearAll={
          canMutate
            ? {
                onClear: onClearQueue,
                disabled: clearing || pendingIds.size > 0 || (activeCount === 0 && total === 0),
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

// 只把稳定的状态更新函数传给行。任务可以勾选，没有星标或邮件长按菜单。
const TaskRow = React.memo(function TaskRow({
  message,
  compact,
  active,
  checked,
  canOrganize,
  onSelect,
  setCheckedIds,
}: {
  message: MailMessage
  compact: boolean
  active: boolean
  checked: boolean
  canOrganize: boolean
  today: string
  onSelect: (id: string) => void
  setCheckedIds: React.Dispatch<React.SetStateAction<string[]>>
}) {
  const Row = compact ? CompactMessageRow : MessageRow
  const { id } = message
  return (
    <Row
      message={message}
      active={active}
      checked={checked}
      onCheckedChange={(value) =>
        setCheckedIds((prev) =>
          value ? [...new Set([...prev, id])] : prev.filter((x) => x !== id)
        )
      }
      onClick={() => onSelect(id)}
      onContextMenu={(event) => event.preventDefault()}
      canOrganize={canOrganize}
    />
  )
})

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
  loadError,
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
  pendingIds,
  clearing,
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
  loadError?: string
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
  pendingIds: ReadonlySet<string>
  clearing?: boolean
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

  const selectedId =
    !loadError && rows.some((row) => row.id === selectedTaskId) ? selectedTaskId : null
  const setSelectedId = onSelectedTaskChange
  const checkedIds = checkedTaskIds
  const setCheckedIds = onCheckedTaskIdsChange
  const compactMode = useIsMobile() || part === "both"

  React.useEffect(() => {
    if (part === "right" || loading || loadError) return
    if (selectedTaskId && !selectedId) setSelectedId(null)
    // 分页会重新切出 rows 数组。只在勾选项超出当前页时更新，避免触发连续渲染。
    if (!checkedIds.length) return
    const visibleIds = new Set(rows.map((row) => row.id))
    if (checkedIds.some((id) => !visibleIds.has(id))) {
      setCheckedIds((prev) => prev.filter((id) => visibleIds.has(id)))
    }
  }, [
    rows,
    part,
    loading,
    loadError,
    selectedTaskId,
    selectedId,
    setSelectedId,
    checkedIds,
    setCheckedIds,
  ])

  const canOrganize = !loadError && !!onBatchCancel
  const checked = new Set(checkedIds)
  const checkedRows = loadError ? [] : rows.filter((row) => checked.has(row.id))
  const checkedCount = checkedRows.length
  const batchPending = clearing || checkedRows.some((row) => pendingIds.has(row.id))
  const allChecked = rows.length > 0 && checkedCount === rows.length
  const someChecked = checkedCount > 0 && !allChecked
  const today = new Date().toDateString()
  const toggleSelectAll = (checked: boolean) => {
    setCheckedIds(checked ? rows.map((row) => row.id) : [])
  }

  const batchActionMenu =
    checkedCount > 0 ? (
      <DropdownMenu>
        <DropdownMenuTrigger asChild>
          <Button
            disabled={batchPending}
            type="button"
            variant="ghost"
            size="sm"
            className="h-8 gap-1 px-2 text-xs"
          >
            {uiText("批量操作")}
            <ChevronDown className="h-3.5 w-3.5" />
          </Button>
        </DropdownMenuTrigger>
        <DropdownMenuContent align="end">
          {onBatchRetry && (
            <DropdownMenuItem
              disabled={batchPending}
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
              className="text-destructive"
              disabled={batchPending}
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
      {onClearAll && !loadError && (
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
      {loadError && <TaskLoadError message={loadError} retrying={refreshing} onRetry={onRefresh} />}
      {loading && <MessageSkeleton compact={compactMode} />}
      {!loading &&
        !loadError &&
        rows.map((row) => (
          <TaskRow
            key={row.id}
            today={today}
            message={row.message}
            compact={compactMode}
            active={selectedId === row.id}
            checked={checked.has(row.id)}
            onSelect={setSelectedId}
            setCheckedIds={setCheckedIds}
            canOrganize={canOrganize}
          />
        ))}
      {!loading && !loadError && rows.length === 0 && (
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

  const pagination = !loadError && (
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
    if (selectedId) {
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
      <p className="text-destructive">{uiText(message)}</p>
      <Button type="button" variant="outline" size="sm" onClick={onRetry} disabled={retrying}>
        {uiText(retrying ? "正在重试…" : "重试")}
      </Button>
    </div>
  )
}

export function SendQueueAuditDialog({
  open,
  loading,
  loadError,
  onRetry,
  events,
  onOpenChange,
}: {
  open: boolean
  loading: boolean
  loadError?: string
  onRetry: () => void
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
          {loadError && <TaskLoadError message={loadError} retrying={loading} onRetry={onRetry} />}
          {loading && !loadError && (
            <div className="space-y-3">
              {Array.from({ length: 4 }).map((_, index) => (
                <Skeleton key={index} className="h-14 w-full" />
              ))}
            </div>
          )}
          {!loading && !loadError && events.length === 0 && (
            <div className="rounded-lg border border-dashed border-border/80 bg-muted/20 p-6 text-center text-sm text-muted-foreground">
              {uiText("暂无投递事件")}
            </div>
          )}
          {!loading && !loadError && events.length > 0 && (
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
