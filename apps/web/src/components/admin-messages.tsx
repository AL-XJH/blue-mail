import { adminApi } from "@/lib/admin-api"
import { StartupReady } from "@/components/route-startup"
import * as React from "react"
import {
  infiniteQueryOptions,
  useInfiniteQuery,
  useQuery,
  useQueryClient,
} from "@tanstack/react-query"
import { Eye, Search } from "lucide-react"
import type { ListResponse, MailMessage } from "@/lib/api-types"
import { uiText, useLanguage as useUiLanguage } from "@/lib/language"
import { errorMessage } from "@/lib/ui-errors"
import { MESSAGE_DETAIL_QUERY_KEY } from "@/lib/query-cache"
import { cn, decodeMimeHeader, formatBytes, formatDate, formatDateTime } from "@/lib/utils"
import { useIsMobile } from "@/hooks/use-mobile"
import { useLocalDateContext } from "@/hooks/use-local-date-context"
import { ActionLabel } from "@/components/action-label"
import { adminActionIconClassName, AdminRetryButton } from "@/components/admin-fields"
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

import { useAdminActivityFilters } from "@/hooks/use-admin-activity-filters"
import {
  ActivityFooter,
  AdminMailboxFilter,
  RefreshActivity,
} from "@/components/admin-activity-controls"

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
  const client = useQueryClient()
  const dateContext = useLocalDateContext()

  const [query, setQuery] = React.useState("")
  const {
    filters: debouncedQuery,
    pending,
    mailboxId,
    selectMailbox,
    category: folder,
    selectCategory,
  } = useAdminActivityFilters(query.trim())
  const [selectedId, setSelectedId] = React.useState<string | null>(null)
  const detailTrigger = React.useRef<HTMLButtonElement>(null)
  const searchInput = React.useRef<HTMLInputElement>(null)
  const showDetail = React.useCallback((id: string, trigger: HTMLButtonElement) => {
    detailTrigger.current = trigger
    setSelectedId(id)
  }, [])
  const messageOptions = infiniteQueryOptions({
    queryKey: ["admin", "messages", mailboxId, folder, debouncedQuery],
    queryFn: ({ pageParam, signal }) =>
      adminApi.adminMessages(
        {
          mailboxId: mailboxId === "all" ? "" : mailboxId,
          folder: folder === "all" ? "" : folder,
          q: debouncedQuery,
          cursor: typeof pageParam === "string" ? pageParam : "",
        },
        signal
      ),
    initialPageParam: "",
    getNextPageParam: (lastPage, _pages, _pageParam, pageParams) => {
      const next = lastPage.nextCursor
      return next && !pageParams.includes(next) ? next : undefined
    },
  })
  const messages = useInfiniteQuery(messageOptions)
  // 手动刷新只读最新首页；读取失败时仍保留此前已加载的全部页。
  const refreshMessages = () => {
    void client.fetchInfiniteQuery({ ...messageOptions, pages: 1, staleTime: 0 }).catch(() => {})
  }
  const detail = useQuery({
    // 共用正文排除前缀，避免管理员查看的正文被持久化到 sessionStorage。
    queryKey: [MESSAGE_DETAIL_QUERY_KEY, "admin", userId, selectedId],
    gcTime: 0,
    staleTime: 0,
    queryFn: ({ signal }) => adminApi.adminMessage(selectedId as string, signal),
    enabled: canRead && !!selectedId,
  })
  const pages = messages.data?.pages
  return (
    <Card>
      <CardContent className="space-y-4 p-6">
        <StartupReady waiting={messages.isLoading} />
        <div className="flex flex-col gap-3 xl:flex-row xl:items-center">
          <div className="flex items-center gap-2 xl:flex-1">
            <div className="group/search relative flex-1">
              <Search
                aria-hidden="true"
                className="pointer-events-none absolute left-3 top-1/2 size-4 -translate-y-1/2 text-icon-muted transition-colors group-hover/search:text-icon-hover group-focus-within/search:text-icon-hover"
              />
              <Input
                ref={searchInput}
                value={query}
                onChange={(event) => setQuery(event.target.value)}
                placeholder={uiText("搜索主题、发件人或邮箱")}
                aria-label={uiText("搜索主题、发件人或邮箱")}
                className="pl-9"
              />
            </div>
            <RefreshActivity pending={pending} query={messages} onRefresh={refreshMessages} />
          </div>
          <div className="grid grid-cols-2 gap-3 xl:flex xl:items-center">
            <AdminMailboxFilter value={mailboxId} onChange={selectMailbox} includeUnregistered />
            <Select value={folder} onValueChange={selectCategory}>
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
        <AdminMessagesList
          pages={pages}
          dateContext={dateContext}
          canRead={canRead}
          onView={showDetail}
        />
        <ActivityFooter
          pending={pending}
          query={messages}
          onRefresh={refreshMessages}
          name="邮件"
          hasRows={!!pages?.some((page) => page.items?.length)}
        />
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
        onCloseAutoFocus={(event) => {
          const target = detailTrigger.current?.isConnected
            ? detailTrigger.current
            : searchInput.current
          if (target) {
            event.preventDefault()
            target.focus()
          }
        }}
      />
    </Card>
  )
}

// 追加游标页时保留旧页的引用和渲染结果。刷新、权限或布局变化仍会更新对应页。
const AdminMessagesList = React.memo(function AdminMessagesList({
  pages,
  dateContext,
  canRead,
  onView,
}: {
  pages?: ListResponse<MailMessage>[]
  dateContext: string
  canRead: boolean
  onView: (id: string, trigger: HTMLButtonElement) => void
}) {
  const isMobile = useIsMobile()
  const rows = pages?.map((page, index) => (
    <AdminMessagesPage
      key={index}
      items={page.items}
      dateContext={dateContext}
      isMobile={isMobile}
      canRead={canRead}
      onView={onView}
    />
  ))
  return isMobile ? (
    <div className="space-y-3">{rows}</div>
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
      <TableBody>{rows}</TableBody>
    </Table>
  )
})

// 日期上下文参与 memo 比较，让旧游标页也按当前时区重新格式化。
const AdminMessagesPage = React.memo(function AdminMessagesPage({
  items,
  isMobile,
  canRead,
  onView,
}: {
  items: MailMessage[]
  dateContext: string
  isMobile: boolean
  canRead: boolean
  onView: (id: string, trigger: HTMLButtonElement) => void
}) {
  if (!items?.length) return null
  return items.map((message) => {
    const recipientSummary = adminMessageRecipientSummary(message)
    return isMobile ? (
      <div key={message.id} className="rounded-lg bg-muted/40 p-4">
        <div className="flex items-start justify-between gap-3">
          <div className="min-w-0">
            <div className="truncate font-medium">{message.subject}</div>
            <div className="mt-1 line-clamp-2 text-xs text-muted-foreground">{message.snippet}</div>
          </div>
          {canRead && (
            <Button
              variant="ghost"
              size="sm"
              className={cn("min-w-0 max-w-full", adminActionIconClassName)}
              onClick={(event) => onView(message.id, event.currentTarget)}
            >
              <ActionLabel icon={Eye}>{uiText("查看")}</ActionLabel>
            </Button>
          )}
        </div>
        <div className="mt-3 space-y-1.5 text-xs text-muted-foreground">
          <div className="truncate">{uiText("发件人：{0}", [adminSenderDisplayName(message)])}</div>
          <div className="truncate">
            {uiText("邮箱：{0}", [message.mailboxAddress || message.recipientAddress || "-"])}
          </div>
          {message.ownerEmail && message.ownerEmail !== message.mailboxAddress && (
            <div className="truncate">{uiText("归属：{0}", [message.ownerEmail])}</div>
          )}
          {message.mailboxAddress && !recipientSummary.sameAsMailbox && recipientSummary.text && (
            <div className="truncate" title={recipientSummary.text}>
              {uiText("收件人：{0}", [recipientSummary.text])}
            </div>
          )}
        </div>
        <div className="mt-3 flex items-center gap-2">
          <Badge variant="secondary">{folderName(message.folder)}</Badge>
          <span
            className="text-xs tabular-nums text-muted-foreground"
            title={formatDateTime(message.receivedAt)}
          >
            {formatDate(message.receivedAt)}
          </span>
        </div>
      </div>
    ) : (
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
          {message.mailboxAddress && !recipientSummary.sameAsMailbox && recipientSummary.text && (
            <div className="truncate text-xs text-muted-foreground" title={recipientSummary.text}>
              {uiText("收件人：{0}", [recipientSummary.text])}
            </div>
          )}
        </TableCell>
        <TableCell className="hidden truncate lg:table-cell" title={adminSenderTitle(message)}>
          {adminSenderDisplayName(message)}
        </TableCell>
        <TableCell>
          <Badge variant="secondary" className="max-w-full">
            <span className="min-w-0 truncate">{folderName(message.folder)}</span>
          </Badge>
        </TableCell>
        <TableCell
          className="tabular-nums text-muted-foreground"
          title={formatDateTime(message.receivedAt)}
        >
          {formatDate(message.receivedAt)}
        </TableCell>
        <TableCell className="text-right">
          {canRead && (
            <Button
              variant="ghost"
              size="sm"
              className={cn("min-w-0 max-w-full", adminActionIconClassName)}
              onClick={(event) => onView(message.id, event.currentTarget)}
            >
              <ActionLabel icon={Eye}>{uiText("查看")}</ActionLabel>
            </Button>
          )}
        </TableCell>
      </TableRow>
    )
  })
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
  onCloseAutoFocus,
}: {
  message?: MailMessage
  canDownload: boolean
  error: string
  onRetry: () => void
  loading: boolean
  open: boolean
  onOpenChange: (open: boolean) => void
  onCloseAutoFocus: React.ComponentProps<typeof DialogContent>["onCloseAutoFocus"]
}) {
  useUiLanguage()
  return (
    <Dialog open={open} onOpenChange={onOpenChange}>
      <DialogContent
        className="max-h-[86vh] overflow-y-auto sm:max-w-4xl"
        onCloseAutoFocus={onCloseAutoFocus}
      >
        <DialogHeader>
          <DialogTitle>
            {loading ? uiText("加载中...") : message?.subject || uiText("邮件详情")}
          </DialogTitle>
        </DialogHeader>
        {error && (
          <div role="alert" className="min-w-0 space-y-3 text-sm wrap-anywhere">
            <p>{uiText(error)}</p>
            <AdminRetryButton onClick={onRetry} />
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
              <MessageMeta label={uiText("时间")} value={formatDateTime(message.receivedAt)} />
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
                      variant="outline"
                      className="h-auto min-w-0 w-full justify-between p-3"
                      key={attachment.id}
                    >
                      <a
                        href={`/api/admin/attachments/${encodeURIComponent(attachment.id)}`}
                        download={attachment.filename}
                      >
                        <span className="truncate">{attachment.filename}</span>
                        <span className="shrink-0 text-muted-foreground">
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
      <div className="font-medium whitespace-pre-wrap wrap-anywhere">{value || "-"}</div>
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
  return Object.hasOwn(labels, folder) ? uiText(labels[folder]) : folder
}

function adminSenderDisplayName(message: MailMessage) {
  const fromName = decodeMimeHeader(message.fromName?.trim() || "").trim()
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
  const name = decodeMimeHeader(message.fromName?.trim() || "").trim()
  const from = decodeMimeHeader(message.from)
  return name ? `${name} <${from}>` : from
}
