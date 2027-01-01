import { adminApi } from "@/lib/admin-api"
import { StartupReady } from "@/components/route-startup"
import * as React from "react"
import { useInfiniteQuery } from "@tanstack/react-query"
import { Link } from "react-router-dom"
import { Copy, Eye, ListOrdered, Search } from "lucide-react"
import type { ListResponse, SendQueueAuditEvent } from "@/lib/api-types"
import { copyToClipboard } from "@/lib/clipboard"
import { uiText, useLanguage as useUiLanguage } from "@/lib/language"
import { errorMessage } from "@/lib/ui-errors"
import { cn, formatDate, formatDateTime } from "@/lib/utils"
import { useIsMobile } from "@/hooks/use-mobile"
import { toast } from "@/hooks/use-toast"
import { ActionLabel } from "@/components/action-label"
import { adminActionIconClassName } from "@/components/admin-fields"
import { StatusBadge, type StatusTone } from "@/components/status-badge"
import { Button } from "@/components/ui/button"
import { Input } from "@/components/ui/input"
import { Card, CardContent } from "@/components/ui/card"
import { Dialog, DialogContent, DialogHeader, DialogTitle } from "@/components/ui/dialog"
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

import { useAdminActivityFilters } from "@/hooks/use-admin-activity-filters"
import {
  ActivityFooter,
  AdminMailboxFilter,
  RefreshActivity,
} from "@/components/admin-activity-controls"

export function AdminSendAuditSection({ canViewQueue = false }: { canViewQueue?: boolean }) {
  useUiLanguage()

  const [detail, setDetail] = React.useState<SendQueueAuditEvent | null>(null)
  const detailTrigger = React.useRef<HTMLButtonElement>(null)
  const showDetail = React.useCallback((item: SendQueueAuditEvent, trigger: HTMLButtonElement) => {
    detailTrigger.current = trigger
    setDetail(item)
  }, [])
  const [messageId, setMessageId] = React.useState("")
  const [from, setFrom] = React.useState("")
  const [to, setTo] = React.useState("")
  // ID 与日期共用一个防抖窗口，避免先请求缺少起止日期的审计记录。
  const trimmedId = messageId.trim()
  const draft = React.useMemo(() => ({ messageId: trimmedId, from, to }), [trimmedId, from, to])
  const {
    filters,
    pending,
    mailboxId,
    selectMailbox,
    category: event,
    selectCategory,
  } = useAdminActivityFilters(draft)
  const invalidRange = Date.parse(filters.from) > Date.parse(filters.to)
  const audit = useInfiniteQuery({
    queryKey: [
      "admin",
      "send-audit",
      mailboxId,
      event,
      filters.messageId,
      filters.from,
      filters.to,
    ],
    enabled: !invalidRange,
    queryFn: ({ pageParam, signal }) =>
      adminApi.adminSendAudit(
        {
          mailboxId: mailboxId === "all" ? "" : mailboxId,
          event: event === "all" ? "" : event,
          ...filters,
          cursor: typeof pageParam === "string" ? pageParam : "",
        },
        signal
      ),
    initialPageParam: "",
    getNextPageParam: (lastPage) => lastPage.nextCursor || undefined,
  })
  const pages = audit.data?.pages
  return (
    <Card>
      <CardContent className="space-y-4 p-6">
        <StartupReady waiting={audit.isLoading} />
        <div className="flex flex-col gap-3 xl:flex-row xl:items-center">
          <div className="flex items-center gap-2 xl:flex-1">
            <div className="relative flex-1">
              <Search className="absolute left-3 top-2.5 h-4 w-4 text-muted-foreground" />
              <Input
                value={messageId}
                onChange={(event) => setMessageId(event.target.value)}
                placeholder={uiText("Message-ID 或已发送邮件 ID")}
                aria-label={uiText("按 Message-ID 或已发送邮件 ID 搜索")}
                className="pl-9"
              />
            </div>
            {!invalidRange && <RefreshActivity pending={pending} query={audit} />}
          </div>
          <div className="grid grid-cols-2 gap-3 xl:flex xl:items-center">
            <AdminMailboxFilter value={mailboxId} onChange={selectMailbox} />
            <Select value={event} onValueChange={selectCategory}>
              <SelectTrigger className="xl:w-[150px]" aria-label={uiText("筛选事件")}>
                <SelectValue />
              </SelectTrigger>
              <SelectContent>
                <SelectItem value="all">{uiText("全部事件")}</SelectItem>
                {sendAuditEvents.map((item) => (
                  <SelectItem key={item} value={item}>
                    {uiText(sendAuditEventLabel(item))}
                  </SelectItem>
                ))}
              </SelectContent>
            </Select>
          </div>
          <div className="grid grid-cols-2 gap-3 xl:flex xl:items-center">
            <div className="relative xl:w-[150px]">
              <span className="pointer-events-none absolute left-3 top-1/2 -translate-y-1/2 text-xs text-muted-foreground">
                {uiText("起")}
              </span>
              <Input
                type="date"
                value={from}
                onChange={(event) => setFrom(event.target.value)}
                aria-label={uiText("开始日期")}
                title={uiText("开始日期")}
                className="pl-8"
              />
            </div>
            <div className="relative xl:w-[150px]">
              <span className="pointer-events-none absolute left-3 top-1/2 -translate-y-1/2 text-xs text-muted-foreground">
                {uiText("止")}
              </span>
              <Input
                type="date"
                value={to}
                onChange={(event) => setTo(event.target.value)}
                aria-label={uiText("结束日期")}
                title={uiText("结束日期")}
                className="pl-8"
              />
            </div>
          </div>
        </div>
        {invalidRange ? (
          <p role="alert" className="text-sm text-destructive">
            {uiText("结束日期不能早于开始日期")}
          </p>
        ) : (
          <>
            <AdminSendAuditList pages={pages} onView={showDetail} />
            <ActivityFooter
              pending={pending}
              query={audit}
              name="发送审计"
              hasRows={!!pages?.some((page) => page.items?.length)}
            />
          </>
        )}
      </CardContent>
      <Dialog open={!!detail} onOpenChange={(open) => !open && setDetail(null)}>
        <DialogContent
          aria-describedby={undefined}
          className="max-w-xl"
          onCloseAutoFocus={(event) => {
            if (detailTrigger.current?.isConnected) {
              event.preventDefault()
              detailTrigger.current.focus()
            }
          }}
        >
          <DialogHeader>
            <DialogTitle>{uiText("发送审计详情")}</DialogTitle>
          </DialogHeader>
          {detail && <SendAuditDetail item={detail} canViewQueue={canViewQueue} />}
        </DialogContent>
      </Dialog>
    </Card>
  )
}

function SendAuditDetail({
  item,
  canViewQueue,
}: {
  item: SendQueueAuditEvent
  canViewQueue: boolean
}) {
  const ids = [
    ["Message-ID", item.messageId],
    [uiText("已发送邮件 ID"), item.sentMessageId],
    [uiText("队列 ID"), item.queueId?.trim(), true],
    [uiText("事件 ID"), item.id],
  ] as const
  return (
    <dl className="grid min-w-0 grid-cols-[auto_minmax(0,1fr)] items-baseline gap-x-4 gap-y-3 text-sm [&>dd]:[overflow-wrap:anywhere] [&>dt]:text-muted-foreground">
      <dt>{uiText("事件")}</dt>
      <dd className="flex flex-wrap items-center gap-2">
        <StatusBadge tone={sendAuditTone(item.event)}>
          {uiText(sendAuditEventLabel(item.event || ""))}
        </StatusBadge>
        <time dateTime={item.createdAt}>{formatDateTime(item.createdAt)}</time>
      </dd>
      {item.error && (
        <>
          <dt>{uiText("错误")}</dt>
          <dd className="text-destructive">{uiText(errorMessage(item.error))}</dd>
        </>
      )}
      <dt>{uiText("来源")}</dt>
      <dd>{item.source || "-"}</dd>
      <dt>{uiText("发件邮箱")}</dt>
      <dd>{item.mailboxAddress || item.mailboxId || "-"}</dd>
      <dt>{uiText("信封发件人")}</dt>
      <dd>{item.mailFrom || "-"}</dd>
      <dt>{uiText("邮件头 From")}</dt>
      <dd>{item.headerFrom || "-"}</dd>
      {ids.map(([label, value, isQueueId]) =>
        value ? (
          <React.Fragment key={label}>
            <dt>{label}</dt>
            <dd className="min-w-0 space-y-2">
              <div className="flex items-center gap-2">
                <span className="min-w-0 select-all break-all font-mono">{value}</span>
                <Button
                  type="button"
                  size="icon"
                  variant="outline"
                  className={cn("size-8 shrink-0", adminActionIconClassName)}
                  aria-label={uiText("复制 {0}", [label])}
                  onClick={async () => {
                    const copied = await copyToClipboard(value)
                    toast({
                      title: copied
                        ? uiText("已复制 {0}", [label])
                        : uiText("复制失败，请手动选择"),
                      variant: copied ? "default" : "destructive",
                    })
                  }}
                >
                  <Copy aria-hidden="true" />
                </Button>
              </div>
              {canViewQueue && isQueueId && (
                <Button
                  asChild
                  variant="outline"
                  size="sm"
                  className={cn("min-w-0 max-w-full", adminActionIconClassName)}
                >
                  <Link
                    to={{
                      pathname: "/admin",
                      search: new URLSearchParams({
                        section: "deliveryQueue",
                        queueType: "send",
                        queueId: value,
                      }).toString(),
                    }}
                  >
                    <ActionLabel icon={ListOrdered}>{uiText("在投递队列中查看")}</ActionLabel>
                  </Link>
                </Button>
              )}
            </dd>
          </React.Fragment>
        ) : null
      )}
      <dt>{uiText("收件人")}</dt>
      <dd>
        {item.recipients?.length ? (
          <ul className="space-y-1">
            {item.recipients.map((address, index) => (
              <li key={index}>{address}</li>
            ))}
          </ul>
        ) : (
          "-"
        )}
      </dd>
    </dl>
  )
}

const AdminSendAuditList = React.memo(function AdminSendAuditList({
  pages,
  onView,
}: {
  pages?: ListResponse<SendQueueAuditEvent>[]
  onView: (item: SendQueueAuditEvent, trigger: HTMLButtonElement) => void
}) {
  const isMobile = useIsMobile()
  const rows = pages?.map((page, index) => (
    <AdminSendAuditPage key={index} items={page.items} isMobile={isMobile} onView={onView} />
  ))
  return isMobile ? (
    <div className="space-y-3">{rows}</div>
  ) : (
    <Table className="min-w-[860px] table-fixed">
      <TableHeader>
        <TableRow>
          <TableHead className="w-[9%]">{uiText("事件")}</TableHead>
          <TableHead>{uiText("发件邮箱")}</TableHead>
          <TableHead>{uiText("收件人")}</TableHead>
          <TableHead className="hidden lg:table-cell">Message-ID</TableHead>
          <TableHead>{uiText("错误")}</TableHead>
          <TableHead className="w-[13%]">{uiText("时间")}</TableHead>
          <TableHead className="w-24 text-center">{uiText("操作")}</TableHead>
        </TableRow>
      </TableHeader>
      <TableBody>{rows}</TableBody>
    </Table>
  )
})

const AdminSendAuditPage = React.memo(function AdminSendAuditPage({
  items,
  isMobile,
  onView,
}: {
  items: SendQueueAuditEvent[]
  isMobile: boolean
  onView: (item: SendQueueAuditEvent, trigger: HTMLButtonElement) => void
}) {
  function detailButton(item: SendQueueAuditEvent) {
    return (
      <Button
        type="button"
        size="sm"
        variant="ghost"
        className={cn("ml-auto min-w-0 max-w-full shrink-0 px-2", adminActionIconClassName)}
        aria-haspopup="dialog"
        aria-label={uiText("查看发送审计详情：{0}", [item.id])}
        onClick={(event) => onView(item, event.currentTarget)}
      >
        <ActionLabel icon={Eye}>{uiText("详情")}</ActionLabel>
      </Button>
    )
  }
  if (!items?.length) return null
  return items.map((item) =>
    isMobile ? (
      <div key={item.id} className="rounded-lg bg-muted/40 p-4">
        <div className="flex items-start justify-between gap-3">
          <div className="min-w-0">
            <div className="truncate font-medium" title={(item.recipients || []).join(", ")}>
              {(item.recipients || [])[0] || "-"}
            </div>
            <div className="mt-1 truncate text-xs text-muted-foreground">
              {uiText("发件邮箱：{0}", [item.mailboxAddress || item.mailboxId || "-"])}
            </div>
          </div>
          <StatusBadge tone={sendAuditTone(item.event)}>
            {uiText(sendAuditEventLabel(item.event || ""))}
          </StatusBadge>
        </div>
        <div className="mt-2 space-y-1 text-xs text-muted-foreground">
          <div className="truncate" title={item.messageId || item.sentMessageId || ""}>
            Message-ID：{item.messageId || item.sentMessageId || "-"}
          </div>
          {item.error && (
            <div className="line-clamp-2 text-destructive">
              {uiText("错误：{0}", [uiText(errorMessage(item.error))])}
            </div>
          )}
        </div>
        <div className="mt-2 flex min-w-0 flex-wrap items-center gap-1.5 text-xs tabular-nums text-muted-foreground">
          <span>{formatDate(item.createdAt)}</span>
          {(item.recipients || []).length > 1 && (
            <>
              <span aria-hidden="true">·</span>
              <span>{uiText("{0} 个收件人", [(item.recipients || []).length])}</span>
            </>
          )}
          {detailButton(item)}
        </div>
      </div>
    ) : (
      <TableRow key={item.id}>
        <TableCell>
          <StatusBadge tone={sendAuditTone(item.event)} className="max-w-full">
            <span className="min-w-0 truncate">
              {uiText(sendAuditEventLabel(item.event || ""))}
            </span>
          </StatusBadge>
        </TableCell>
        <TableCell className="truncate">{item.mailboxAddress || item.mailboxId || "-"}</TableCell>
        <TableCell className="truncate" title={(item.recipients || []).join(", ")}>
          {(item.recipients || []).join(", ") || "-"}
        </TableCell>
        <TableCell
          className="hidden truncate lg:table-cell"
          title={item.messageId || item.sentMessageId || ""}
        >
          {item.messageId || item.sentMessageId || "-"}
        </TableCell>
        <TableCell
          className="truncate text-destructive"
          title={item.error ? uiText(errorMessage(item.error)) : ""}
        >
          {item.error ? uiText(errorMessage(item.error)) : "-"}
        </TableCell>
        <TableCell className="tabular-nums text-muted-foreground">
          {formatDate(item.createdAt)}
        </TableCell>
        <TableCell className="text-center">{detailButton(item)}</TableCell>
      </TableRow>
    )
  )
})

const sendAuditEvents = ["accepted", "queued", "retry", "delivered", "failed", "canceled"]

function sendAuditEventLabel(event: string) {
  switch (event) {
    case "accepted":
      return "已接受"
    case "queued":
      return "已入队"
    case "retry":
      return "重试"
    case "delivered":
      return "已投递"
    case "failed":
      return "失败"
    case "canceled":
      return "已取消"
    default:
      return event || "-"
  }
}

function sendAuditTone(event?: string): StatusTone {
  if (event === "failed") return "danger"
  if (event === "retry" || event === "queued") return "warning"
  if (event === "delivered") return "success"
  if (event === "accepted") return "info"
  return "muted"
}
