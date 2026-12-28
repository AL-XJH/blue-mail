import * as React from "react"
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query"
import { Copy, RefreshCcw } from "lucide-react"
import { api, type AdminDeliveryQueueItem } from "@/lib/api"
import { uiMessage, uiText, useLanguage as useUiLanguage } from "@/lib/language"
import { refreshAfterWrite } from "@/lib/query-cache"
import { ApiError, deliveryErrorMessage, errorMessage } from "@/lib/ui-errors"
import { copyToClipboard } from "@/lib/clipboard"
import { cn, formatDate, formatDateTime } from "@/lib/utils"
import { destructiveOutlineClass } from "@/components/admin-config"
import { Input } from "@/components/ui/input"
import { Empty, PaginationBar } from "@/components/admin-fields"
import { ConfirmDialog } from "@/components/confirm-dialog"
import { StatusBadge, type StatusTone } from "@/components/status-badge"
import { Dialog, DialogContent, DialogHeader, DialogTitle } from "@/components/ui/dialog"
import { Switch } from "@/components/ui/switch"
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

// 队列操作直接跟后端的取消/重试守卫保持一致，桌面端与移动端共用同一条件，
// 避免视图自己推导 status 后渲染出必然被服务端拒绝的按钮。
const cancellable = (item: AdminDeliveryQueueItem) => item.cancelable === true
const retryable = (item: AdminDeliveryQueueItem) => item.retryable === true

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
function queueFilter(view: string): Parameters<typeof api.adminDeliveryQueue>[0] {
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
          className="size-8 shrink-0"
          aria-label={uiText("复制任务 ID")}
          onClick={async () => {
            const copied = await copyToClipboard(item.id)
            toast({
              title: uiText(copied ? "已复制任务 ID" : "复制失败，请手动选择任务 ID"),
              variant: copied ? "default" : "destructive",
            })
          }}
        >
          <Copy />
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

export default function AdminDeliveryQueueSection({
  canUpdate,
  enabled,
}: {
  canUpdate: boolean
  enabled: boolean
}) {
  useUiLanguage()

  const qc = useQueryClient()
  const [type, setType] = React.useState("all")
  const [view, setView] = React.useState("failed")
  const [queueId, setQueueId] = React.useState("")
  const [idDraft, setIdDraft] = React.useState("")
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
  const filter = queueId ? { queueId } : { queueType: type, ...queueFilter(view) }
  const queue = useQuery({
    queryKey: ["admin", "delivery-queue", filter, page],
    queryFn: ({ signal }) => api.adminDeliveryQueue({ ...filter, page, limit }, signal),
    enabled,
    refetchInterval: enabled && isVisible && autoRefresh && !detail ? 15000 : false,
  })
  const items = queue.data?.items ?? []
  const total = queue.data?.totalCount
  const lastPage = total === undefined ? undefined : Math.max(1, Math.ceil(total / limit))
  const hasNextPage = queue.data?.hasMore ?? (lastPage === undefined && items.length === limit)

  // 取消、重试或后台投递可能让当前末页消失。
  React.useEffect(() => {
    if (lastPage !== undefined && page > lastPage) setPage(lastPage)
  }, [lastPage, page])
  const [confirmCancel, setConfirmCancel] = React.useState<AdminDeliveryQueueItem | null>(null)
  // 写入后等当前页回查完成再开放操作。状态或租约已变化时也要刷新，避免反复提交过期任务。
  function refreshQueue() {
    return refreshAfterWrite(qc, ["admin", "delivery-queue"])
  }
  function handleWriteError(title: string, error: unknown) {
    toast({ title: uiText(title), description: errorMessage(error), variant: "destructive" })
    if (error instanceof ApiError && (error.status === 404 || error.status === 409)) {
      setConfirmCancel(null)
      return refreshQueue()
    }
  }
  const retry = useMutation({
    mutationFn: (item: AdminDeliveryQueueItem) =>
      api.retryAdminDeliveryQueue(item.queueType, item.id),
    onSuccess: () => {
      toast({ title: uiText("已重新加入队列") })
      return refreshQueue()
    },
    onError: (error) => handleWriteError("重试失败", error),
  })
  const cancel = useMutation({
    mutationFn: (item: AdminDeliveryQueueItem) =>
      api.cancelAdminDeliveryQueue(item.queueType, item.id),
    onSuccess: () => {
      setConfirmCancel(null)
      toast({ title: uiText("任务已取消") })
      return refreshQueue()
    },
    onError: (error) => handleWriteError("取消失败", error),
  })
  const pending = retry.isPending || cancel.isPending
  const currentCancel =
    confirmCancel &&
    items.find((item) => item.queueType === confirmCancel.queueType && item.id === confirmCancel.id)
  const canCancel = canUpdate && !queue.isError && !!currentCancel && cancellable(currentCancel)
  const detailTrigger = React.useRef<HTMLButtonElement>(null)
  function taskLink(item: AdminDeliveryQueueItem) {
    return (
      <Button
        type="button"
        variant="link"
        size="sm"
        className="h-auto max-w-full justify-start p-0 text-left text-xs underline underline-offset-4 sm:text-sm"
        aria-haspopup="dialog"
        aria-label={uiText("查看任务详情：{0}", [item.id])}
        title={item.id}
        onClick={(event) => {
          detailTrigger.current = event.currentTarget
          setDetail(item)
        }}
      >
        <span className="truncate">{item.id}</span>
      </Button>
    )
  }
  return (
    <Card>
      <CardContent className="space-y-4 p-6">
        <div className="flex flex-wrap items-center justify-between gap-3">
          <div className="grid flex-1 grid-cols-2 gap-3 sm:flex sm:items-center">
            <Select
              disabled={!!queueId}
              value={queueId ? "all" : type}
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
            onClick={() => void queue.refetch()}
            disabled={queue.isFetching}
          >
            <RefreshCcw className={cn("h-4 w-4", queue.isFetching && "animate-spin")} />
            {queue.isFetching ? uiText("刷新中...") : uiText("刷新")}
          </Button>
        </div>
        <form
          className="flex flex-wrap items-center gap-2"
          role="search"
          onSubmit={(event) => {
            event.preventDefault()
            const id = idDraft.trim()
            if (!id) return
            if (queueId === id) void queue.refetch({ cancelRefetch: false })
            setQueueId(id)
          }}
        >
          <Input
            className="h-8 min-w-36 flex-1"
            aria-label={uiText("任务 ID")}
            placeholder={uiText("输入完整任务 ID，查询所有类型和状态")}
            autoComplete="off"
            value={idDraft}
            onChange={(event) => setIdDraft(event.target.value)}
          />
          <Button size="sm" type="submit" disabled={!idDraft.trim() || !enabled}>
            {uiText("查询任务")}
          </Button>
          {queueId && (
            <Button
              variant="outline"
              size="sm"
              type="button"
              onClick={() => {
                setIdDraft("")
                setQueueId("")
              }}
            >
              {uiText("返回筛选列表")}
            </Button>
          )}
        </form>
        {queueId && (
          <p role="status" className="text-sm text-muted-foreground wrap-anywhere">
            {uiText("正在查看所有类型和状态下的任务 {0}", [queueId])}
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
                <div className="mt-3 flex gap-2">
                  {canUpdate && retryable(item) && (
                    <Button
                      size="sm"
                      variant="outline"
                      onClick={() => retry.mutate(item)}
                      disabled={pending || queue.isError}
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
                      disabled={pending || queue.isError}
                    >
                      {uiText("取消")}
                    </Button>
                  )}
                </div>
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
                  <TableCell>
                    <div className="flex justify-end gap-1">
                      {canUpdate && retryable(item) && (
                        <Button
                          size="sm"
                          variant="outline"
                          onClick={() => retry.mutate(item)}
                          disabled={pending || queue.isError}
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
                          disabled={pending || queue.isError}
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
        )}
        {queue.isLoading && <Empty text={uiText("加载中...")} />}
        {!queue.isLoading && queue.isError && items.length === 0 && (
          <div role="alert">
            <Empty text={uiText("无法加载队列任务，请刷新重试")} />
          </div>
        )}
        {!queue.isLoading && !queue.isError && items.length === 0 && (
          <Empty text={uiText(queueId ? "未找到该任务，请核对完整任务 ID" : "暂无队列任务")} />
        )}
        {lastPage !== undefined && total !== undefined && lastPage > 1 ? (
          <PaginationBar
            key={type + ":" + view}
            page={page}
            totalPages={lastPage}
            totalItems={total}
            onPageChange={setPage}
          />
        ) : (
          <div className="mt-4 flex flex-wrap items-center justify-center gap-2">
            <Button
              type="button"
              variant="outline"
              size="sm"
              disabled={page <= 1}
              onClick={() => setPage((current) => current - 1)}
            >
              {uiText("上一页")}
            </Button>
            <span className="text-xs tabular-nums text-muted-foreground">
              {lastPage === undefined
                ? uiText("第 {0} 页", [page])
                : uiText("共 {0} 条，第 {1}/{2} 页", [total, page, lastPage])}
            </span>
            <Button
              type="button"
              variant="outline"
              size="sm"
              disabled={!hasNextPage}
              onClick={() => setPage((current) => current + 1)}
            >
              {uiText("下一页")}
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
        title={uiText(canCancel || pending ? "取消这个任务？" : "任务状态已变化，暂时无法取消")}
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
        pending={cancel.isPending}
        onOpenChange={(open) => {
          if (!open) setConfirmCancel(null)
        }}
        onConfirm={() => {
          if (canCancel && currentCancel && !pending) cancel.mutate(currentCancel)
        }}
      />
    </Card>
  )
}
