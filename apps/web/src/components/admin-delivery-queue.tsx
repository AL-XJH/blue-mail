import { adminApi } from "@/lib/admin-api"
import { StartupReady } from "@/components/route-startup"
import * as React from "react"
import { useIsMutating, useMutation, useQuery, useQueryClient } from "@tanstack/react-query"
import { useSearchParams } from "react-router-dom"
import { ArrowLeft, ChevronLeft, ChevronRight, Copy, RotateCcw, Search, X } from "lucide-react"
import type { AdminDeliveryQueueItem } from "@/lib/api-types"
import { uiMessage, uiText, useLanguage as useUiLanguage } from "@/lib/language"
import { authSessionGeneration, useAuthSession } from "@/lib/auth-session"
import { refreshAfterWrite } from "@/lib/query-cache"
import { ApiError, deliveryErrorMessage, errorMessage } from "@/lib/ui-errors"
import { copyToClipboard } from "@/lib/clipboard"
import { cn, formatDate, formatDateTime } from "@/lib/utils"
import { Input } from "@/components/ui/input"
import {
  adminActionIconClassName,
  adminDetailButtonClass,
  Empty,
  ListSkeleton,
} from "@/components/admin-fields"
import { PaginationBar } from "@/components/ui/pagination-bar"
import { ConfirmDialog } from "@/components/confirm-dialog"
import { StatusBadge, type StatusTone } from "@/components/status-badge"
import { Dialog, DialogContent, DialogHeader, DialogTitle } from "@/components/ui/dialog"
import { Switch } from "@/components/ui/switch"
import { ActionLabel } from "@/components/action-label"
import { RefreshIcon } from "@/components/refresh-icon"
import { Button } from "@/components/ui/button"
import { Card, CardContent } from "@/components/ui/card"
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from "@/components/ui/select"
import {
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from "@/components/ui/table"
import { useIsMobile } from "@/hooks/use-mobile"
import { usePageVisible } from "@/hooks/use-page-visible"
import { toast } from "@/hooks/use-toast"

const queueNavigationButtonClassName = cn(
  "min-w-0 max-w-full @max-[14rem]/queue-pagination:size-8 @max-[14rem]/queue-pagination:p-0 @max-[14rem]/queue-pagination:[&>span]:hidden",
  adminActionIconClassName
)

// 队列操作直接跟后端的取消/重试守卫保持一致，桌面端与移动端共用同一条件，
// 避免视图自己推导 status 后渲染出必然被服务端拒绝的按钮。
const cancellable = (item: AdminDeliveryQueueItem) => item.cancelable === true
const retryable = (item: AdminDeliveryQueueItem) => item.retryable === true

function sameAttempt(current: AdminDeliveryQueueItem, reviewed: AdminDeliveryQueueItem) {
  return (
    current.queueType === reviewed.queueType &&
    current.id === reviewed.id &&
    current.status === reviewed.status &&
    current.attemptCount === reviewed.attemptCount &&
    current.updatedAt === reviewed.updatedAt &&
    current.createdAt === reviewed.createdAt
  )
}

function queueTone(status: string): StatusTone {
  if (status === "failed") return "danger"
  if (status === "delivered") return "success"
  if (status === "pending" || status === "queued") return "info"
  if (status === "sending" || status === "retrying") return "warning"
  return "muted"
}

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

// 这些视图互斥。通知的自动重试任务属于 pending，发信的则属于 failed，
// 不能再叠加默认的失败筛选。精确 ID 查询同样跨类型和状态检索。
function queueFilter(view: string): Parameters<typeof adminApi.adminDeliveryQueue>[0] {
  switch (view) {
    case "scheduled":
    case "terminal":
      return { retryState: view }
    case "ready":
    case "backoff":
    case "in_flight":
    case "recovery_pending":
      return { deliveryState: view }
    case "rejected":
      return { hasSmtpRejections: true }
    default:
      return { status: view }
  }
}

function deliveryStage(item: AdminDeliveryQueueItem) {
  switch (item.deliveryState) {
    case "ready":
      return uiText("等待投递")
    case "backoff":
      return uiText("等待下次尝试")
    case "in_flight":
      return uiText("投递中")
    case "recovery_pending":
      return uiText("等待恢复")
    default:
      return item.inFlight ? uiText("投递中") : ""
  }
}

function queueError(item: AdminDeliveryQueueItem) {
  if (!item.lastError) return "-"
  return uiText(
    item.queueType === "send" ? deliveryErrorMessage(item.lastError) : errorMessage(item.lastError)
  )
}

function TaskDetail({ item }: { item: AdminDeliveryQueueItem }) {
  const terminal = item.status === "failed" && item.retryState === "terminal"
  return (
    <dl className="grid min-w-0 grid-cols-[auto_minmax(0,1fr)] items-baseline gap-x-4 gap-y-3 text-sm [&>dt]:text-muted-foreground">
      <dt>{uiText("任务 ID")}</dt>
      <dd className="flex items-center gap-2">
        <span className="min-w-0 select-all break-all font-mono">{item.id}</span>
        <Button
          type="button"
          variant="outline"
          size="icon"
          className={cn("size-8 shrink-0", adminActionIconClassName)}
          aria-label={uiText("复制任务 ID")}
          onClick={async () => {
            const copied = await copyToClipboard(item.id)
            toast({
              title: uiText(copied ? "已复制任务 ID" : "复制失败，请手动选择任务 ID"),
              variant: copied ? "default" : "destructive",
            })
          }}
        >
          <Copy aria-hidden="true" />
        </Button>
      </dd>
      <dt>{uiText("类型")}</dt>
      <dd>{uiText(label(item.queueType))}</dd>
      <dt>{uiText("状态")}</dt>
      <dd>
        <StatusBadge tone={queueTone(item.status)}>{uiText(label(item.status))}</StatusBadge>
      </dd>
      {deliveryStage(item) && (
        <>
          <dt>{uiText("投递阶段")}</dt>
          <dd>{deliveryStage(item)}</dd>
        </>
      )}
      {item.deliveryState === "ready" && !!item.readyForSeconds && (
        <>
          <dt>{uiText("已等待")}</dt>
          <dd>{uiText("{0} 秒（刷新时）", [item.readyForSeconds])}</dd>
        </>
      )}
      {item.inFlight && !!item.leaseRemainingSeconds && (
        <>
          <dt>{uiText("剩余租约")}</dt>
          <dd>{uiText("{0} 秒（刷新时）", [item.leaseRemainingSeconds])}</dd>
        </>
      )}
      {item.retryState === "scheduled" && (
        <>
          <dt>{uiText("自动重试")}</dt>
          <dd>{uiText("已安排")}</dd>
        </>
      )}
      {item.retryBlockedReason === "outcome_unknown" && (
        <>
          <dt>{uiText("手动重试")}</dt>
          <dd>{uiText("投递结果未知，为避免重复发送，无法重试")}</dd>
        </>
      )}
      {item.smtpRejectionCount !== undefined && item.smtpRejectionCount > 0 && (
        <>
          <dt>{uiText("SMTP 拒收回执")}</dt>
          <dd>{uiText("{0} 条，其他收件人仍可能已收到邮件", [item.smtpRejectionCount])}</dd>
        </>
      )}
      <dt>{uiText("尝试")}</dt>
      <dd>{uiText("{0}/{1}", [item.attemptCount, item.maxAttempts])}</dd>
      <dt>{uiText("创建时间")}</dt>
      <dd>{formatDateTime(item.createdAt)}</dd>
      <dt>{uiText("更新时间")}</dt>
      <dd>{formatDateTime(item.updatedAt)}</dd>
      {item.deliveredAt && (
        <>
          <dt>{uiText("投递时间")}</dt>
          <dd>{formatDateTime(item.deliveredAt)}</dd>
        </>
      )}
      {(item.status === "pending" || item.status === "failed") && (
        <>
          <dt>{uiText("下次重试")}</dt>
          <dd>
            {terminal
              ? uiText("已终止，不再自动重试")
              : item.nextAttemptAt
                ? formatDateTime(item.nextAttemptAt)
                : "-"}
          </dd>
        </>
      )}
      {item.queueType === "send" &&
        item.status === "failed" &&
        (item.payloadAvailable === false || item.retryBlockedReason === "payload_missing") && (
          <>
            <dt>{uiText("原始报文")}</dt>
            <dd>{uiText("已清理，无法重试")}</dd>
          </>
        )}
      {item.lastError && (
        <>
          <dt>{uiText("最近错误")}</dt>
          <dd className="wrap-anywhere text-destructive">{queueError(item)}</dd>
        </>
      )}
    </dl>
  )
}

// 输入草稿不影响过滤条件，提交时才更新队列和分页。
function QueueSearch({
  enabled,
  queueId,
  onSearch,
}: {
  enabled: boolean
  queueId: string
  onSearch: (id: string) => void
}) {
  const [idDraft, setIdDraft] = React.useState(queueId)
  React.useEffect(() => setIdDraft(queueId), [queueId])
  return (
    <form
      className="flex min-w-0 max-w-full flex-wrap items-center gap-2"
      role="search"
      onSubmit={(event) => {
        event.preventDefault()
        const id = idDraft.trim()
        if (id && enabled) onSearch(id)
      }}
    >
      <Input
        className="h-8 w-36 min-w-0 max-w-full flex-auto"
        aria-label={uiText("任务 ID")}
        placeholder={uiText("输入完整任务 ID，查询所有类型和状态")}
        autoComplete="off"
        value={idDraft}
        onChange={(event) => setIdDraft(event.target.value)}
      />
      <Button
        size="sm"
        type="submit"
        className="min-w-0 max-w-full"
        disabled={!idDraft.trim() || !enabled}
      >
        <ActionLabel icon={Search}>{uiText("查询任务")}</ActionLabel>
      </Button>
      {queueId && (
        <Button
          variant="outline"
          size="sm"
          type="button"
          className={cn("min-w-0 max-w-full", adminActionIconClassName)}
          onClick={() => {
            setIdDraft("")
            onSearch("")
          }}
        >
          <ActionLabel icon={ArrowLeft}>{uiText("返回筛选列表")}</ActionLabel>
        </Button>
      )}
    </form>
  )
}

type QueueProps = { canUpdate: boolean; enabled: boolean }

export default function AdminDeliveryQueueSection(props: QueueProps) {
  const { generation } = useAuthSession()
  // 更换账号后不能继承打开的详情或取消确认，即使新账号也能管理同一任务。
  return <QueueView key={generation} {...props} generation={generation} />
}

function QueueView({ canUpdate, enabled, generation }: QueueProps & { generation: number }) {
  useUiLanguage()

  const qc = useQueryClient()
  const [params, setParams] = useSearchParams()
  const [type, setType] = React.useState("all")
  const [view, setView] = React.useState("failed")
  const queueId = params.get("queueId")?.trim() || ""
  const sendLookup = !!queueId && params.get("queueType") === "send"
  const [listPage, setPage] = React.useState(1)
  // 同一 ID 在每种队列至多命中一次，查询期间保留原筛选页码。
  const page = queueId ? 1 : listPage
  const [detail, setDetail] = React.useState<AdminDeliveryQueueItem | null>(null)
  const [autoRefresh, setAutoRefresh] = React.useState(true)
  const isMobile = useIsMobile()
  const isVisible = usePageVisible(() => {
    if (enabled && autoRefresh && !detail) void queue.refetch({ cancelRefetch: false })
  })
  const limit = 50
  // 每次只刷新当前页。筛选条件和页码共同区分缓存，翻回已访问页时可以复用结果。
  const filter = React.useMemo(
    () =>
      queueId
        ? sendLookup
          ? { queueId, queueType: "send" }
          : { queueId }
        : { queueType: type, ...queueFilter(view) },
    [queueId, sendLookup, type, view]
  )
  const filterKey = JSON.stringify(filter)
  const queryKey = React.useMemo(
    () => ["admin", "delivery-queue", filter, page] as const,
    [filter, page]
  )
  const queue = useQuery({
    queryKey,
    queryFn: ({ signal }) => adminApi.adminDeliveryQueue({ ...filter, page, limit }, signal),
    enabled,
    refetchInterval: enabled && isVisible && autoRefresh && !detail ? 15000 : false,
  })
  const items = queue.data?.items ?? []
  const [paginationSnapshot, setPaginationSnapshot] = React.useState<{
    filterKey: string
    total?: number
  }>()
  const paginationSettled = queue.isSuccess && queue.fetchStatus === "idle"
  const responseTotal = queue.data?.totalCount
  if (
    paginationSettled &&
    (paginationSnapshot?.filterKey !== filterKey || paginationSnapshot.total !== responseTotal)
  ) {
    setPaginationSnapshot({ filterKey, total: responseTotal })
  }
  // 新页还在读取时保留同一筛选的分页控件，避免卸载正在使用的跳转输入框。
  const total =
    !paginationSettled && paginationSnapshot?.filterKey === filterKey
      ? paginationSnapshot.total
      : responseTotal
  const lastPage = total === undefined ? undefined : Math.max(1, Math.ceil(total / limit))
  const hasNextPage = queue.data?.hasMore ?? (lastPage === undefined && items.length === limit)

  // 取消、重试或后台投递可能让当前末页消失。
  React.useEffect(() => {
    if (!paginationSettled || lastPage === undefined || page <= lastPage) return
    // 回退后的越界页不能继续命中新鲜旧计数，再次进入时先补读该页。
    void qc.invalidateQueries({ queryKey, exact: true, refetchType: "none" })
    setPage(lastPage)
  }, [paginationSettled, lastPage, page, qc, queryKey])
  const [confirmCancel, setConfirmCancel] = React.useState<AdminDeliveryQueueItem | null>(null)
  // 浏览器前进或后退可能改变精确查询，此时关闭上一个查询的详情与确认。
  React.useLayoutEffect(() => {
    setDetail(null)
    setConfirmCancel(null)
  }, [queueId, sendLookup])
  // 跨页共享写入状态。离线也只尝试一次，不能在恢复连接后自动重发或取消任务。
  const writes = { mutationKey: ["admin-delivery-queue-write"] }
  const pending = useIsMutating(writes) > 0
  const unavailable = !enabled || !canUpdate || !queue.isSuccess || queue.fetchStatus !== "idle"
  type QueueWrite = {
    item: AdminDeliveryQueueItem
    retry: boolean
    session: number
    key: typeof queryKey
  }
  const write = useMutation({
    ...writes,
    networkMode: "always",
    retry: false,
    gcTime: 0,
    mutationFn: ({ item, retry, session, key }: QueueWrite) => {
      if (session !== authSessionGeneration()) throw new ApiError(401, "unauthorized")
      // 自动刷新可以先更新缓存，随后 React 才收到通知。按提交时所在页核对任务及租约。
      const state = qc.getQueryState<Awaited<ReturnType<typeof adminApi.adminDeliveryQueue>>>(key)
      const current = state?.data?.items.find((row) => sameAttempt(row, item))
      if (
        !current ||
        state?.status !== "success" ||
        state.fetchStatus !== "idle" ||
        state.isInvalidated ||
        !(retry ? retryable(current) : cancellable(current))
      )
        throw new ApiError(409, "任务状态已变化，请刷新后重新核对。")
      return retry
        ? adminApi.retryAdminDeliveryQueue(item.queueType, item.id)
        : adminApi.cancelAdminDeliveryQueue(item.queueType, item.id)
    },
    onSettled: (_, error, { retry, item, session }) => {
      if (session !== authSessionGeneration()) return
      if (error) {
        toast({
          title: uiText(retry ? "重试失败" : "取消失败"),
          description: errorMessage(error),
          variant: "destructive",
        })
        // 请求超时、回执丢失也可能已经执行。先同步列表，再允许操作。
        if (
          error instanceof ApiError &&
          error.status >= 400 &&
          error.status < 500 &&
          ![404, 408, 409].includes(error.status)
        )
          return
      } else {
        toast({ title: uiText(retry ? "已重新加入队列" : "任务已取消") })
      }
      setConfirmCancel(null)
      if (item.queueType === "send") {
        // 发信重试与取消同时写入审计，用户侧的队列及该任务的时间线也会变化。
        void refreshAfterWrite(qc, ["admin", "send-audit"])
        void refreshAfterWrite(qc, ["send-queue"])
        void refreshAfterWrite(qc, ["send-queue-audit", item.id])
      }
      return refreshAfterWrite(qc, ["admin", "delivery-queue"])
    },
  })
  function submit(item: AdminDeliveryQueueItem, retry: boolean) {
    if (!unavailable && !qc.isMutating(writes))
      write.mutate({ item, retry, session: generation, key: queryKey })
  }
  const currentCancel = confirmCancel && items.find((item) => sameAttempt(item, confirmCancel))
  const canCancel = !unavailable && !!currentCancel && cancellable(currentCancel)
  const detailTrigger = React.useRef<HTMLButtonElement>(null)
  function taskLink(item: AdminDeliveryQueueItem) {
    return (
      <Button
        type="button"
        variant="link"
        size="sm"
        className={adminDetailButtonClass}
        aria-haspopup="dialog"
        aria-label={uiText("查看任务详情：{0}", [item.id])}
        title={item.id}
        onClick={(event) => {
          detailTrigger.current = event.currentTarget
          setDetail(item)
        }}
      >
        <span className="truncate py-1">{item.id}</span>
      </Button>
    )
  }
  function taskActions(item: AdminDeliveryQueueItem) {
    const retrying =
      write.isPending &&
      write.variables.retry &&
      write.variables.item.queueType === item.queueType &&
      write.variables.item.id === item.id
    return (
      <div
        className={cn(
          "flex min-w-0 max-w-full flex-wrap items-center",
          isMobile ? "mt-3 gap-2" : "justify-end gap-1"
        )}
      >
        {canUpdate && retryable(item) && (
          <Button
            size="sm"
            variant="outline"
            className={cn("min-w-0 max-w-full", adminActionIconClassName)}
            aria-busy={retrying}
            onClick={() => submit(item, true)}
            disabled={pending || unavailable}
          >
            <ActionLabel icon={RotateCcw} pendingText={retrying ? uiText("重试") : undefined}>
              {uiText("重试")}
            </ActionLabel>
          </Button>
        )}
        {canUpdate && cancellable(item) && (
          <Button
            size="sm"
            variant="destructive"
            className="min-w-0 max-w-full"
            onClick={() => setConfirmCancel(item)}
            disabled={pending || unavailable}
          >
            <ActionLabel icon={X}>{uiText("取消")}</ActionLabel>
          </Button>
        )}
      </div>
    )
  }
  return (
    <Card>
      <CardContent className="space-y-4 p-6">
        <StartupReady waiting={queue.isLoading} />
        <div className="flex flex-wrap items-center justify-between gap-3">
          <div className="grid w-full min-w-0 grid-cols-2 gap-3 sm:flex sm:w-auto sm:max-w-full sm:grow sm:items-center">
            <Select
              disabled={!!queueId}
              value={sendLookup ? "send" : queueId ? "all" : type}
              onValueChange={(value) => {
                setType(value)
                if (
                  value !== "all" &&
                  value !== "send" &&
                  (view === "rejected" || view === "recovery_pending")
                )
                  setView("all")
                setPage(1)
              }}
            >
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
            <Select
              disabled={!!queueId}
              value={queueId ? "all" : view}
              onValueChange={(value) => {
                setView(value)
                setPage(1)
              }}
            >
              <SelectTrigger className="h-8 sm:w-[158px]" aria-label={uiText("状态筛选")}>
                <SelectValue />
              </SelectTrigger>
              <SelectContent>
                <SelectItem value="all">{uiText("全部状态")}</SelectItem>
                <SelectItem value="pending">{uiText("待处理")}</SelectItem>
                <SelectItem value="failed">{uiText("失败")}</SelectItem>
                <SelectItem value="delivered">{uiText("已投递")}</SelectItem>
                <SelectItem value="canceled">{uiText("已取消")}</SelectItem>
                <SelectItem value="scheduled">{uiText("已安排自动重试")}</SelectItem>
                <SelectItem value="terminal">{uiText("已终止重试")}</SelectItem>
                <SelectItem value="ready">{uiText("等待投递")}</SelectItem>
                <SelectItem value="backoff">{uiText("等待下次尝试")}</SelectItem>
                <SelectItem value="in_flight">{uiText("投递中")}</SelectItem>
                {type === "all" || type === "send" ? (
                  <>
                    <SelectItem value="recovery_pending">{uiText("等待恢复")}</SelectItem>
                    <SelectItem value="rejected">{uiText("有 SMTP 拒收")}</SelectItem>
                  </>
                ) : null}
              </SelectContent>
            </Select>
          </div>
          <label className="flex items-center gap-2 text-sm">
            <Switch
              checked={autoRefresh}
              onCheckedChange={(checked) => {
                setAutoRefresh(checked)
                if (checked && enabled && isVisible) void queue.refetch({ cancelRefetch: false })
              }}
            />
            {uiText("自动刷新")}
          </label>
          <Button
            type="button"
            variant="outline"
            size="sm"
            className={cn("min-w-0 max-w-full", adminActionIconClassName)}
            onClick={() => void queue.refetch()}
            disabled={queue.isFetching}
            aria-busy={queue.isFetching}
          >
            <RefreshIcon active={queue.isFetching} />
            <span className="truncate">
              {queue.isFetching ? uiText("刷新中...") : uiText("刷新")}
            </span>
          </Button>
        </div>
        <QueueSearch
          enabled={enabled}
          queueId={queueId}
          onSearch={(id) => {
            if (id === queueId && !sendLookup) {
              void queue.refetch({ cancelRefetch: false })
              return
            }
            const next = new URLSearchParams(params)
            next.delete("queueType")
            if (id) next.set("queueId", id)
            else next.delete("queueId")
            setParams(next)
          }}
        />
        {queueId && (
          <p role="status" className="text-sm text-muted-foreground wrap-anywhere">
            {uiText(sendLookup ? "正在查看发信任务 {0}" : "正在查看所有类型和状态下的任务 {0}", [
              queueId,
            ])}
          </p>
        )}
        {queue.data?.truncated && (
          <p role="status" className="text-sm text-muted-foreground">
            {uiText("结果已达展示上限，请缩小筛选范围或按完整任务 ID 查询。")}
          </p>
        )}
        {queue.isError && items.length > 0 && (
          <p role="alert" className="text-sm text-destructive">
            {uiText("刷新失败，当前显示上次的结果。请刷新后再操作。")}
          </p>
        )}
        {isMobile ? (
          <div className="space-y-3">
            {items.map((item) => (
              <div key={`${item.queueType}:${item.id}`} className="rounded-lg bg-muted/40 p-4">
                <div className="flex items-start justify-between gap-3">
                  <div className="min-w-0">
                    <div className="font-medium">{uiText(label(item.queueType))}</div>
                    {taskLink(item)}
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
                    <div className="line-clamp-2 text-destructive">{queueError(item)}</div>
                  )}
                </div>
                {taskActions(item)}
              </div>
            ))}
          </div>
        ) : (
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
                  <TableCell>{taskLink(item)}</TableCell>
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
                  <TableCell className="truncate text-destructive" title={queueError(item)}>
                    {queueError(item)}
                  </TableCell>
                  <TableCell className="text-muted-foreground">
                    {formatDate(item.updatedAt)}
                  </TableCell>
                  <TableCell>{taskActions(item)}</TableCell>
                </TableRow>
              ))}
            </TableBody>
          </Table>
        )}
        {(queue.isLoading || items.length === 0) && (
          <div className="grid min-h-52">
            {queue.isLoading ? (
              <ListSkeleton />
            ) : queue.isError ? (
              <div role="alert" className="grid">
                <Empty state="error" text={uiText("无法加载队列任务，请刷新重试")} />
              </div>
            ) : (
              <Empty text={uiText(queueId ? "未找到该任务，请核对完整任务 ID" : "暂无队列任务")} />
            )}
          </div>
        )}
        {lastPage !== undefined && total !== undefined && lastPage > 1 ? (
          <div
            key={filterKey}
            aria-busy={queue.fetchStatus !== "idle"}
            className="transition-opacity aria-busy:opacity-60"
          >
            <PaginationBar
              page={page}
              totalPages={lastPage}
              totalItems={total}
              onPageChange={setPage}
            />
          </div>
        ) : (
          <div className="@container/queue-pagination mt-4 flex min-w-0 max-w-full flex-wrap items-center justify-center gap-2">
            <Button
              type="button"
              variant="outline"
              size="sm"
              className={queueNavigationButtonClassName}
              aria-label={uiText("上一页")}
              title={uiText("上一页")}
              disabled={page <= 1}
              onClick={() => setPage((current) => current - 1)}
            >
              <ActionLabel icon={ChevronLeft}>{uiText("上一页")}</ActionLabel>
            </Button>
            <span className="min-w-0 max-w-full text-center text-xs wrap-anywhere tabular-nums text-muted-foreground @max-[14rem]/queue-pagination:order-first @max-[14rem]/queue-pagination:w-full @min-[16rem]/queue-pagination:min-w-28">
              {lastPage === undefined
                ? uiText("第 {0} 页", [page])
                : uiText("共 {0} 条，第 {1}/{2} 页", [total, page, lastPage])}
            </span>
            <Button
              type="button"
              variant="outline"
              size="sm"
              className={queueNavigationButtonClassName}
              aria-label={uiText("下一页")}
              title={uiText("下一页")}
              disabled={!hasNextPage}
              onClick={() => setPage((current) => current + 1)}
            >
              <ActionLabel icon={ChevronRight}>{uiText("下一页")}</ActionLabel>
            </Button>
          </div>
        )}
      </CardContent>
      <Dialog
        open={!!detail}
        onOpenChange={(open) => {
          if (open) return
          setDetail(null)
          if (enabled && isVisible && autoRefresh && queue.isStale)
            void queue.refetch({ cancelRefetch: false })
        }}
      >
        <DialogContent
          aria-describedby={undefined}
          onCloseAutoFocus={(event) => {
            if (detailTrigger.current?.isConnected) {
              event.preventDefault()
              detailTrigger.current.focus()
            }
          }}
        >
          <DialogHeader>
            <DialogTitle>{uiText("任务详情")}</DialogTitle>
          </DialogHeader>
          {detail && <TaskDetail item={detail} />}
        </DialogContent>
      </Dialog>
      <ConfirmDialog
        open={!!confirmCancel}
        title={uiText(
          pending || canCancel
            ? "取消这个任务？"
            : queue.isFetching
              ? "正在核对任务状态…"
              : "任务状态已变化，暂时无法取消"
        )}
        description={
          canCancel || pending
            ? uiMessage(
                confirmCancel?.queueType === "send"
                  ? "取消后这条排队中的邮件会被丢弃，无法再重试；已投递或正在投递的任务不受影响。"
                  : "取消后这条通知会被删除，不会再发送。"
              )
            : undefined
        }
        confirmDisabled={!canCancel}
        cancelText="返回"
        confirmText="取消任务"
        destructive
        pending={pending}
        onOpenChange={(open) => {
          if (!open) setConfirmCancel(null)
        }}
        onConfirm={() => {
          if (canCancel && currentCancel && !pending) submit(currentCancel, false)
        }}
      />
    </Card>
  )
}
