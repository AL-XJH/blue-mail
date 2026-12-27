import * as React from "react"
import { useInfiniteQuery, useQuery, type UseInfiniteQueryResult } from "@tanstack/react-query"
import { Copy, RefreshCcw, Search } from "lucide-react"
import { api, type MailMessage, type SendQueueAuditEvent } from "@/lib/api"
import { copyToClipboard } from "@/lib/clipboard"
import { uiText, useLanguage as useUiLanguage } from "@/lib/language"
import { errorMessage } from "@/lib/ui-errors"
import { MESSAGE_DETAIL_QUERY_KEY } from "@/lib/query-cache"
import { useDebouncedValue } from "@/lib/use-debounced-value"
import { useMinSpin } from "@/lib/use-min-spin"
import { cn, decodeMimeHeader, formatBytes, formatDate, formatDateTime } from "@/lib/utils"
import { useIsMobile } from "@/hooks/use-mobile"
import { toast } from "@/hooks/use-toast"
import { Empty } from "@/components/admin-fields"
import { StatusBadge, type StatusTone } from "@/components/status-badge"
import { Button } from "@/components/ui/button"
import { Input } from "@/components/ui/input"
import { Badge } from "@/components/ui/badge"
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

type ActivityQuery = Pick<
  UseInfiniteQueryResult,
  | "isLoading"
  | "isFetching"
  | "isFetchingNextPage"
  | "isFetchNextPageError"
  | "hasNextPage"
  | "isError"
  | "refetch"
  | "fetchNextPage"
>

function RefreshActivity({ query }: { query: ActivityQuery }) {
  const refreshing = query.isFetching && !query.isFetchingNextPage
  const spinning = useMinSpin(refreshing)
  const label = refreshing ? uiText("刷新中...") : uiText("刷新")
  return (
    <Button
      variant="outline"
      size="icon"
      className="shrink-0"
      aria-label={label}
      title={label}
      disabled={query.isFetching}
      onClick={() => void query.refetch({ cancelRefetch: false })}
    >
      <RefreshCcw className={cn("h-4 w-4", spinning && "animate-spin")} />
    </Button>
  )
}

// 拉取下一页失败时保留当前行和游标。重试翻页不需要重新下载所有已查看的页。
function ActivityFooter({
  query,
  hasRows,
  name,
}: {
  query: ActivityQuery
  hasRows: boolean
  name: string
}) {
  if (query.isLoading) return <Empty text={uiText("加载中...")} />
  const nextFailed = query.isFetchNextPageError
  if (query.isError) {
    return (
      <div className="flex flex-wrap items-center justify-center gap-2">
        <span role="alert" className="text-sm text-destructive">
          {nextFailed
            ? uiText("下一页加载失败")
            : hasRows
              ? uiText("刷新失败，当前显示上次加载的数据。")
              : uiText("无法加载{0}", [name])}
        </span>
        <Button
          variant="outline"
          size="sm"
          disabled={query.isFetching}
          onClick={() =>
            nextFailed
              ? void query.fetchNextPage({ cancelRefetch: false })
              : void query.refetch({ cancelRefetch: false })
          }
        >
          {nextFailed ? uiText("重试加载更多") : hasRows ? uiText("重试刷新") : uiText("重试")}
        </Button>
      </div>
    )
  }
  if (!query.hasNextPage) return hasRows ? null : <Empty text={uiText("暂无{0}", [name])} />
  return (
    <div className="flex justify-center">
      <Button
        variant="outline"
        size="sm"
        disabled={query.isFetching}
        onClick={() => void query.fetchNextPage({ cancelRefetch: false })}
      >
        {query.isFetchingNextPage ? uiText("加载中...") : uiText("加载更多")}
      </Button>
    </div>
  )
}

// 邮件和审计列表自带邮箱地址。只有打开筛选器时才需要完整的邮箱目录。
const AdminMailboxFilter = React.memo(function AdminMailboxFilter({
  value,
  onChange,
  includeUnregistered = false,
}: {
  value: string
  onChange: (id: string) => void
  includeUnregistered?: boolean
}) {
  const [open, setOpen] = React.useState(false)
  const mailboxes = useQuery({
    queryKey: ["admin", "mailboxes"],
    queryFn: api.mailboxes,
    enabled: open,
  })
  // Radix 在关闭时也会挂载选项以生成触发器文案，此时只保留当前项。
  const items = mailboxes.data?.items || []
  const selected =
    value === "all" || value === "unregistered"
      ? undefined
      : items.find((item) => item.id === value)
  const options = open ? items : selected ? [selected] : []
  return (
    <Select open={open} onOpenChange={setOpen} value={value} onValueChange={onChange}>
      <SelectTrigger
        className={includeUnregistered ? "xl:w-64" : "xl:w-[170px]"}
        aria-label={uiText("筛选邮箱")}
      >
        <SelectValue />
      </SelectTrigger>
      <SelectContent>
        <SelectItem value="all">{uiText("全部邮箱")}</SelectItem>
        {includeUnregistered && (
          <SelectItem value="unregistered">{uiText("未注册收件")}</SelectItem>
        )}
        {open && mailboxes.isLoading && (
          <div role="status" className="px-2 py-1.5 text-sm">
            {uiText("加载中...")}
          </div>
        )}
        {open && mailboxes.isError && (
          <div role="alert" className="px-2 py-1.5 text-sm text-destructive">
            {uiText("邮箱加载失败，请重新打开重试")}
          </div>
        )}
        {options.map((mailbox) => (
          <SelectItem key={mailbox.id} value={mailbox.id}>
            {mailbox.address}
          </SelectItem>
        ))}
      </SelectContent>
    </Select>
  )
})

export function AdminMessagesSection({
  userId,
  canRead,
  canDownload,
}: {
  userId: string
  canRead: boolean
  canDownload: boolean
}) {
  useUiLanguage()

  const [query, setQuery] = React.useState("")
  const debouncedQuery = useDebouncedValue(query, 300)
  const [mailboxId, setMailboxId] = React.useState("all")
  const [folder, setFolder] = React.useState("all")
  const [selectedId, setSelectedId] = React.useState<string | null>(null)
  const messages = useInfiniteQuery({
    queryKey: ["admin", "messages", mailboxId, folder, debouncedQuery],
    queryFn: ({ pageParam, signal }) =>
      api.adminMessages(
        {
          mailboxId: mailboxId === "all" ? "" : mailboxId,
          folder: folder === "all" ? "" : folder,
          q: debouncedQuery,
          cursor: typeof pageParam === "string" ? pageParam : "",
        },
        signal
      ),
    initialPageParam: "",
    getNextPageParam: (lastPage) => lastPage.nextCursor || undefined,
  })
  const detail = useQuery({
    // 共用正文排除前缀，避免管理员查看的正文被持久化到 sessionStorage。
    queryKey: [MESSAGE_DETAIL_QUERY_KEY, "admin", userId, selectedId],
    gcTime: 0,
    staleTime: 0,
    queryFn: ({ signal }) => api.adminMessage(selectedId as string, signal),
    enabled: canRead && !!selectedId,
  })
  const items = React.useMemo(
    () => messages.data?.pages.flatMap((page) => page.items || []) || [],
    [messages.data?.pages]
  )
  return (
    <Card>
      <CardContent className="space-y-4 p-6">
        <div className="flex flex-col gap-3 xl:flex-row xl:items-center">
          <div className="flex items-center gap-2 xl:flex-1">
            <div className="relative flex-1">
              <Search className="absolute left-3 top-2.5 h-4 w-4 text-muted-foreground" />
              <Input
                value={query}
                onChange={(event) => setQuery(event.target.value)}
                placeholder={uiText("搜索主题、发件人或邮箱")}
                aria-label={uiText("搜索主题、发件人或邮箱")}
                className="pl-9"
              />
            </div>
            <RefreshActivity query={messages} />
          </div>
          <div className="grid grid-cols-2 gap-3 xl:flex xl:items-center">
            <AdminMailboxFilter value={mailboxId} onChange={setMailboxId} includeUnregistered />
            <Select value={folder} onValueChange={setFolder}>
              <SelectTrigger className="xl:w-40" aria-label={uiText("筛选文件夹")}>
                <SelectValue />
              </SelectTrigger>
              <SelectContent>
                <SelectItem value="all">{uiText("全部文件夹")}</SelectItem>
                <SelectItem value="Inbox">{uiText("收件箱")}</SelectItem>
                <SelectItem value="Sent">{uiText("已发送")}</SelectItem>
                <SelectItem value="Archive">{uiText("归档")}</SelectItem>
                <SelectItem value="Spam">{uiText("垃圾邮件")}</SelectItem>
                <SelectItem value="Trash">{uiText("回收站")}</SelectItem>
                <SelectItem value="Unregistered">{uiText("未注册收件")}</SelectItem>
              </SelectContent>
            </Select>
          </div>
        </div>
        <AdminMessagesList items={items} canRead={canRead} onView={setSelectedId} />
        <ActivityFooter query={messages} name="邮件" hasRows={items.length > 0} />
      </CardContent>
      <AdminMessageDialog
        message={canRead && !detail.isError ? detail.data : undefined}
        canDownload={canDownload}
        error={detail.isError ? errorMessage(detail.error) : ""}
        onRetry={() => void detail.refetch()}
        loading={detail.isLoading}
        open={canRead && !!selectedId}
        onOpenChange={(open) => {
          if (!open) setSelectedId(null)
        }}
      />
    </Card>
  )
}

const AdminMessagesList = React.memo(function AdminMessagesList({
  items,
  canRead,
  onView,
}: {
  items: MailMessage[]
  canRead: boolean
  onView: (id: string) => void
}) {
  const isMobile = useIsMobile()
  return isMobile ? (
    <div className="space-y-3">
      {items.map((message) => {
        const recipientSummary = adminMessageRecipientSummary(message)
        return (
          <div key={message.id} className="rounded-lg bg-muted/40 p-4">
            <div className="flex items-start justify-between gap-3">
              <div className="min-w-0">
                <div className="truncate font-medium">{message.subject}</div>
                <div className="mt-1 line-clamp-2 text-xs text-muted-foreground">
                  {message.snippet}
                </div>
              </div>
              {canRead && (
                <Button variant="ghost" size="sm" onClick={() => onView(message.id)}>
                  {uiText("查看")}
                </Button>
              )}
            </div>
            <div className="mt-3 space-y-1.5 text-xs text-muted-foreground">
              <div className="truncate">
                {uiText("发件人：{0}", [adminSenderDisplayName(message)])}
              </div>
              <div className="truncate">
                {uiText("邮箱：{0}", [message.mailboxAddress || message.recipientAddress || "-"])}
              </div>
              {message.ownerEmail && message.ownerEmail !== message.mailboxAddress && (
                <div className="truncate">{uiText("归属：{0}", [message.ownerEmail])}</div>
              )}
              {message.mailboxAddress &&
                !recipientSummary.sameAsMailbox &&
                recipientSummary.text && (
                  <div className="truncate" title={recipientSummary.text}>
                    {uiText("收件人：{0}", [recipientSummary.text])}
                  </div>
                )}
            </div>
            <div className="mt-3 flex items-center gap-2">
              <Badge variant="secondary">{folderName(message.folder)}</Badge>
              <span className="text-xs tabular-nums text-muted-foreground">
                {formatDate(message.receivedAt)}
              </span>
            </div>
          </div>
        )
      })}
    </div>
  ) : (
    <Table className="min-w-[860px] table-fixed">
      <TableHeader>
        <TableRow>
          <TableHead className="w-[23%]">{uiText("邮件")}</TableHead>
          <TableHead className="w-[19%]">{uiText("邮箱")}</TableHead>
          <TableHead className="hidden w-[12%] lg:table-cell">{uiText("发件人")}</TableHead>
          <TableHead className="w-[18%]">{uiText("文件夹")}</TableHead>
          <TableHead className="w-[15%]">{uiText("时间")}</TableHead>
          <TableHead className="w-[13%] text-right">{uiText("操作")}</TableHead>
        </TableRow>
      </TableHeader>
      <TableBody>
        {items.map((message) => {
          const recipientSummary = adminMessageRecipientSummary(message)
          return (
            <TableRow key={message.id}>
              <TableCell>
                <div className="truncate font-medium">{message.subject}</div>
                <div className="truncate text-xs text-muted-foreground">{message.snippet}</div>
              </TableCell>
              <TableCell>
                <div className="truncate font-medium">
                  {message.mailboxAddress || message.recipientAddress || "-"}
                </div>
                {message.ownerEmail && message.ownerEmail !== message.mailboxAddress && (
                  <div className="truncate text-xs text-muted-foreground">
                    {uiText("归属：{0}", [message.ownerEmail])}
                  </div>
                )}
                {message.mailboxAddress &&
                  !recipientSummary.sameAsMailbox &&
                  recipientSummary.text && (
                    <div
                      className="truncate text-xs text-muted-foreground"
                      title={recipientSummary.text}
                    >
                      {uiText("收件人：{0}", [recipientSummary.text])}
                    </div>
                  )}
              </TableCell>
              <TableCell
                className="hidden truncate lg:table-cell"
                title={adminSenderTitle(message)}
              >
                {adminSenderDisplayName(message)}
              </TableCell>
              <TableCell>
                <Badge variant="secondary" className="max-w-full">
                  <span className="min-w-0 truncate">{folderName(message.folder)}</span>
                </Badge>
              </TableCell>
              <TableCell className="tabular-nums text-muted-foreground">
                {formatDate(message.receivedAt)}
              </TableCell>
              <TableCell className="text-right">
                {canRead && (
                  <Button variant="ghost" size="sm" onClick={() => onView(message.id)}>
                    {uiText("查看")}
                  </Button>
                )}
              </TableCell>
            </TableRow>
          )
        })}
      </TableBody>
    </Table>
  )
})

export function AdminSendAuditSection() {
  useUiLanguage()

  const [detail, setDetail] = React.useState<SendQueueAuditEvent | null>(null)
  const detailTrigger = React.useRef<HTMLButtonElement>(null)
  const showDetail = React.useCallback((item: SendQueueAuditEvent, trigger: HTMLButtonElement) => {
    detailTrigger.current = trigger
    setDetail(item)
  }, [])
  const [mailboxId, setMailboxId] = React.useState("all")
  const [event, setEvent] = React.useState("all")
  const [messageId, setMessageId] = React.useState("")
  const [from, setFrom] = React.useState("")
  const [to, setTo] = React.useState("")
  const debouncedMessageId = useDebouncedValue(messageId.trim(), 300)
  const debouncedFrom = useDebouncedValue(from, 300)
  const debouncedTo = useDebouncedValue(to, 300)
  const audit = useInfiniteQuery({
    queryKey: [
      "admin",
      "send-audit",
      mailboxId,
      event,
      debouncedMessageId,
      debouncedFrom,
      debouncedTo,
    ],
    queryFn: ({ pageParam, signal }) =>
      api.adminSendAudit(
        {
          mailboxId: mailboxId === "all" ? "" : mailboxId,
          event: event === "all" ? "" : event,
          messageId: debouncedMessageId,
          from: debouncedFrom,
          to: debouncedTo,
          cursor: typeof pageParam === "string" ? pageParam : "",
        },
        signal
      ),
    initialPageParam: "",
    getNextPageParam: (lastPage) => lastPage.nextCursor || undefined,
  })
  const items = React.useMemo(
    () => audit.data?.pages.flatMap((page) => page.items || []) || [],
    [audit.data?.pages]
  )
  return (
    <Card>
      <CardContent className="space-y-4 p-6">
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
            <RefreshActivity query={audit} />
          </div>
          <div className="grid grid-cols-2 gap-3 xl:flex xl:items-center">
            <AdminMailboxFilter value={mailboxId} onChange={setMailboxId} />
            <Select value={event} onValueChange={setEvent}>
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
        <AdminSendAuditList items={items} onView={showDetail} />
        <ActivityFooter query={audit} name="发送审计" hasRows={items.length > 0} />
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
          {detail && <SendAuditDetail item={detail} />}
        </DialogContent>
      </Dialog>
    </Card>
  )
}

function SendAuditDetail({ item }: { item: SendQueueAuditEvent }) {
  const ids = [
    ["Message-ID", item.messageId],
    [uiText("已发送邮件 ID"), item.sentMessageId],
    [uiText("队列 ID"), item.queueId],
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
      {ids.map(([label, value]) =>
        value ? (
          <React.Fragment key={label}>
            <dt>{label}</dt>
            <dd className="flex items-center gap-2">
              <span className="min-w-0 select-all break-all font-mono">{value}</span>
              <Button
                type="button"
                size="icon"
                variant="outline"
                className="size-8 shrink-0"
                aria-label={uiText("复制 {0}", [label])}
                onClick={async () => {
                  const copied = await copyToClipboard(value)
                  toast({
                    title: copied ? uiText("已复制 {0}", [label]) : uiText("复制失败，请手动选择"),
                    variant: copied ? "default" : "destructive",
                  })
                }}
              >
                <Copy />
              </Button>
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
  items,
  onView,
}: {
  items: SendQueueAuditEvent[]
  onView: (item: SendQueueAuditEvent, trigger: HTMLButtonElement) => void
}) {
  const isMobile = useIsMobile()
  function detailButton(item: SendQueueAuditEvent) {
    return (
      <Button
        type="button"
        size="sm"
        variant="ghost"
        className="ml-auto shrink-0 px-2 text-foreground"
        aria-haspopup="dialog"
        aria-label={uiText("查看发送审计详情：{0}", [item.id])}
        onClick={(event) => onView(item, event.currentTarget)}
      >
        {uiText("详情")}
      </Button>
    )
  }
  return isMobile ? (
    <div className="space-y-3">
      {items.map((item) => (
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
          <div className="mt-2 flex items-center gap-1.5 text-xs tabular-nums text-muted-foreground">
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
      ))}
    </div>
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
          <TableHead className="w-16 text-center">{uiText("操作")}</TableHead>
        </TableRow>
      </TableHeader>
      <TableBody>
        {items.map((item) => (
          <TableRow key={item.id}>
            <TableCell>
              <StatusBadge tone={sendAuditTone(item.event)} className="max-w-full">
                <span className="min-w-0 truncate">
                  {uiText(sendAuditEventLabel(item.event || ""))}
                </span>
              </StatusBadge>
            </TableCell>
            <TableCell className="truncate">
              {item.mailboxAddress || item.mailboxId || "-"}
            </TableCell>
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
        ))}
      </TableBody>
    </Table>
  )
})

// 正文阅读器包含 HTML 净化和沙箱逻辑，浏览其他管理区或邮件摘要时无需下载。
const AdminMessageBody = React.lazy(() => import("@/components/admin-message-body"))

function AdminMessageDialog({
  message,
  canDownload,
  error,
  onRetry,
  loading,
  open,
  onOpenChange,
}: {
  message?: MailMessage
  canDownload: boolean
  error: string
  onRetry: () => void
  loading: boolean
  open: boolean
  onOpenChange: (open: boolean) => void
}) {
  useUiLanguage()
  return (
    <Dialog open={open} onOpenChange={onOpenChange}>
      <DialogContent className="max-h-[86vh] overflow-y-auto sm:max-w-4xl">
        <DialogHeader>
          <DialogTitle>
            {loading ? uiText("加载中...") : message?.subject || uiText("邮件详情")}
          </DialogTitle>
        </DialogHeader>
        {error && (
          <div role="alert" className="space-y-3 text-sm">
            <p>{uiText(error)}</p>
            <Button variant="outline" onClick={onRetry}>
              {uiText("重试")}
            </Button>
          </div>
        )}
        {message && (
          <div className="space-y-5">
            <div className="grid gap-3 rounded-lg bg-muted/30 p-4 text-sm md:grid-cols-2">
              <MessageMeta
                label={uiText("所属邮箱")}
                value={message.mailboxAddress || message.recipientAddress || ""}
              />
              <MessageMeta label={uiText("所属用户")} value={message.ownerEmail || ""} />
              <MessageMeta label={uiText("发件人")} value={adminSenderTitle(message)} />
              <MessageMeta
                label={uiText("收件人")}
                value={message.recipientAddress || message.to?.join(", ") || ""}
              />
              <MessageMeta label={uiText("文件夹")} value={folderName(message.folder)} />
              <MessageMeta label={uiText("时间")} value={formatDate(message.receivedAt)} />
            </div>
            <div className="overflow-hidden rounded-lg border">
              <React.Suspense fallback={<p role="status">{uiText("加载中...")}</p>}>
                <AdminMessageBody message={message} canDownload={canDownload} />
              </React.Suspense>
            </div>
            {canDownload && message.attachments && message.attachments.length > 0 && (
              <div className="rounded-lg bg-muted/30 p-4">
                <div className="mb-3 font-medium">{uiText("附件")}</div>
                <div className="space-y-2">
                  {message.attachments.map((attachment) => (
                    <Button
                      asChild
                      variant="ghost"
                      className="h-auto w-full justify-between bg-card p-3 text-sm font-normal"
                      key={attachment.id}
                    >
                      <a
                        href={`/api/admin/attachments/${encodeURIComponent(attachment.id)}`}
                        download={attachment.filename}
                      >
                        <span className="truncate">{attachment.filename}</span>
                        <span className="text-muted-foreground">
                          {formatBytes(attachment.sizeBytes)}
                        </span>
                      </a>
                    </Button>
                  ))}
                </div>
              </div>
            )}
          </div>
        )}
      </DialogContent>
    </Dialog>
  )
}

function MessageMeta({ label, value }: { label: string; value: string }) {
  useUiLanguage()

  return (
    <div className="min-w-0">
      <div className="text-xs text-muted-foreground">{uiText(label)}</div>
      <div className="truncate font-medium">{value || "-"}</div>
    </div>
  )
}

function folderName(folder: string) {
  const labels: Record<string, string> = {
    Inbox: "收件箱",
    Sent: "已发送",
    Drafts: "草稿箱",
    Archive: "归档",
    Spam: "垃圾邮件",
    Trash: "回收站",
    Unregistered: "未注册收件",
  }
  return labels[folder] ? uiText(labels[folder]) : folder
}

function adminSenderDisplayName(message: MailMessage) {
  const fromName = decodeMimeHeader(message.fromName?.trim() || "")
  if (fromName) return fromName
  const text = decodeMimeHeader(message.from.trim())
  const namedAddress = text.match(/^"?([^"<]+?)"?\s*<[^>]+>$/)
  const name = namedAddress?.[1]?.trim()
  if (name) return name
  const address = text.match(/<([^>]+)>/)?.[1]?.trim() || text
  return address.split("@")[0]?.trim() || text || uiText("未知发件人")
}

// 收件人与邮箱地址一致时不再重复展示（投递到本地邮箱的常态）；别名/未注册收件等
// 两者不同的场景仍保留两处信息。
function adminMessageRecipientSummary(message: MailMessage): {
  text: string
  sameAsMailbox: boolean
} {
  const text = message.recipientAddress || message.to?.join(", ") || ""
  const mailbox = message.mailboxAddress || ""
  return {
    text,
    sameAsMailbox: !!text && !!mailbox && text.toLowerCase() === mailbox.toLowerCase(),
  }
}

function adminSenderTitle(message: MailMessage) {
  const name = decodeMimeHeader(message.fromName?.trim() || "")
  const from = decodeMimeHeader(message.from)
  return name ? `${name} <${from}>` : from
}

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
