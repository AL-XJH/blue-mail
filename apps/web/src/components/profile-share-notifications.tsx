import { useEffect, useState } from "react"
import { useIsMutating, useMutation, useQuery, useQueryClient } from "@tanstack/react-query"
import { Bell, ChevronLeft, ChevronRight, MailCheck } from "lucide-react"
import { ActionLabel } from "@/components/action-label"
import { Badge } from "@/components/ui/badge"
import { Button } from "@/components/ui/button"
import { Card, CardContent, CardHeader, CardTitle } from "@/components/ui/card"
import { ProfileRetryAlert, profileActionIconClassName } from "@/components/profile-fields"
import { toast } from "@/hooks/use-toast"
import { api } from "@/lib/api"
import {
  authSessionGeneration,
  credentialMutationOptions,
  useAuthSession,
} from "@/lib/auth-session"
import { getInitialLanguage, uiText } from "@/lib/language"
import { refreshAfterWrite } from "@/lib/query-cache"
import { errorMessage } from "@/lib/ui-errors"
import { cn, formatDateTimeFull } from "@/lib/utils"

const pageSize = 5
const mutationKey = ["notifications", "read"]
const navigationButtonClassName = cn(
  "min-w-0 max-w-full @max-[14rem]/notifications:size-8 @max-[14rem]/notifications:p-0 @max-[14rem]/notifications:[&>span]:hidden",
  profileActionIconClassName
)

export function ShareNotifications() {
  const { generation, expired } = useAuthSession()
  return expired ? null : <ShareNotificationList key={generation} generation={generation} />
}

function ShareNotificationList({ generation }: { generation: number }) {
  const client = useQueryClient()
  const [cursors, setCursors] = useState<string[]>([])
  const [legacyPage, setLegacyPage] = useState(0)
  const cursor = cursors.at(-1)
  const queryKey = ["notifications", "unread", pageSize, cursor]
  const notices = useQuery({
    queryKey,
    queryFn: ({ signal }) => api.notifications({ unread: true, limit: pageSize, cursor, signal }),
    staleTime: 0,
    gcTime: 0,
    refetchOnWindowFocus: true,
  })
  const writing = useIsMutating({ mutationKey }) > 0
  const read = useMutation({
    ...credentialMutationOptions,
    mutationKey,
    mutationFn: async (ids: string[]) => {
      if (generation !== authSessionGeneration()) return
      return ids.length === 1 ? api.readNotification(ids[0]) : api.readNotifications(ids)
    },
    onSettled: (_, error) => {
      if (generation !== authSessionGeneration()) return
      if (error)
        toast({
          title: uiText("未能确认已读状态"),
          description: errorMessage(error),
          variant: "destructive",
        })
      // 回执丢失时服务端可能已写入。重新读取当前页，同时使其他游标页失效。
      return refreshAfterWrite(client, ["notifications"])
    },
  })
  const data = notices.data
  const unread = data?.items.filter((item) => !item.readAt) ?? []
  const next = data?.nextCursor
  const legacy = data?.unreadCount === undefined && !cursor && !next
  // 旧服务端忽略 limit 和 unread，按过滤后的结果在本地分页。
  const page = legacy
    ? Math.min(legacyPage, Math.max(0, Math.ceil(unread.length / pageSize) - 1))
    : cursors.length
  const visible = legacy ? unread.slice(page * pageSize, (page + 1) * pageSize) : unread
  const hasNext = legacy ? (page + 1) * pageSize < unread.length : !!next && !cursors.includes(next)
  const busy = writing || notices.fetchStatus !== "idle"
  useEffect(() => {
    if (legacy && notices.isSuccess && notices.fetchStatus === "idle" && legacyPage !== page) {
      setLegacyPage((current) => Math.min(current, page))
    }
  }, [legacy, notices.isSuccess, notices.fetchStatus, legacyPage, page])
  function markRead(ids: string[]) {
    const current = client.getQueryState(queryKey)
    if (
      busy ||
      generation !== authSessionGeneration() ||
      client.isMutating({ mutationKey }) ||
      current?.status !== "success" ||
      current.fetchStatus !== "idle" ||
      current.isInvalidated ||
      current.data !== data
    )
      return
    read.mutate(ids)
  }
  if (notices.isSuccess && !visible.length && !cursor && !hasNext) return null
  return (
    <Card
      role="region"
      aria-label={uiText("共享通知")}
      className="@container/notifications overflow-hidden"
      aria-busy={busy}
    >
      <CardHeader className="flex-row flex-wrap items-center gap-2 space-y-0">
        <CardTitle className="flex items-center gap-2">
          <Bell aria-hidden="true" className="size-4 text-icon-muted" />
          {uiText("共享通知")}
        </CardTitle>
        {notices.isSuccess && (
          <Badge role="status" variant="secondary">
            {data?.unreadCount === undefined && !legacy
              ? uiText("本页 {0} 条未读", [unread.length])
              : uiText("{0} 条未读", [data?.unreadCount ?? unread.length])}
          </Badge>
        )}
        {!legacy && notices.isSuccess && visible.length > 1 && (
          <Button
            type="button"
            size="sm"
            variant="outline"
            className={cn("ml-auto min-w-0 max-w-full", profileActionIconClassName)}
            disabled={busy}
            onClick={() => markRead(visible.map((item) => item.id))}
          >
            <ActionLabel icon={MailCheck}>{uiText("本页标为已读")}</ActionLabel>
          </Button>
        )}
      </CardHeader>
      <CardContent className="space-y-2">
        {notices.isPending && (
          <div role="status" className="text-sm text-muted-foreground">
            {uiText("加载中...")}
          </div>
        )}
        {notices.isError && (
          <ProfileRetryAlert
            className="justify-start text-destructive"
            aria-busy={notices.isFetching}
            disabled={busy}
            onRetry={() => void notices.refetch()}
          >
            {uiText("共享通知加载失败")}
          </ProfileRetryAlert>
        )}
        {notices.isSuccess && !visible.length && (
          <p className="text-sm text-muted-foreground">{uiText("本页已无未读通知")}</p>
        )}
        {notices.isSuccess &&
          visible.map((item) => (
            <Button
              key={item.id}
              type="button"
              variant="ghost"
              disabled={busy}
              className="h-auto w-full min-w-0 max-w-full flex-wrap items-start justify-between gap-x-4 gap-y-1 whitespace-normal px-3 py-2 text-left font-normal [&_svg]:text-icon-muted [&_svg]:transition-colors hover:[&_svg]:text-icon-hover focus-visible:[&_svg]:text-icon-hover"
              onClick={() => markRead([item.id])}
            >
              <span className="min-w-0 grow basis-52 wrap-anywhere">
                <span className="block text-sm font-medium">{item.title}</span>
                <span className="block text-xs text-muted-foreground">{item.body}</span>
              </span>
              <span className="min-w-0 wrap-anywhere text-xs text-muted-foreground">
                {formatDateTimeFull(item.createdAt, getInitialLanguage())}
                <span className="flex items-center gap-1.5 text-brand-strong sm:justify-end">
                  <ActionLabel icon={MailCheck}>{uiText("标为已读")}</ActionLabel>
                </span>
              </span>
            </Button>
          ))}
        {(cursor || page > 0 || hasNext) && (
          <div className="flex min-w-0 max-w-full flex-wrap items-center justify-end gap-2 @max-[14rem]/notifications:justify-between">
            <Button
              type="button"
              size="sm"
              variant="outline"
              className={navigationButtonClassName}
              aria-label={uiText("上一页通知")}
              title={uiText("上一页通知")}
              disabled={writing || (!cursor && !page)}
              onClick={() => (cursor ? setCursors(cursors.slice(0, -1)) : setLegacyPage(page - 1))}
            >
              <ActionLabel icon={ChevronLeft}>{uiText("上一页通知")}</ActionLabel>
            </Button>
            <Button
              type="button"
              size="sm"
              variant="outline"
              className={navigationButtonClassName}
              aria-label={uiText("下一页通知")}
              title={uiText("下一页通知")}
              disabled={busy || !notices.isSuccess || !hasNext}
              onClick={() =>
                legacy ? setLegacyPage(page + 1) : next && setCursors([...cursors, next])
              }
            >
              <ActionLabel icon={ChevronRight}>{uiText("下一页通知")}</ActionLabel>
            </Button>
          </div>
        )}
      </CardContent>
    </Card>
  )
}
