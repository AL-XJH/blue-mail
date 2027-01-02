import { adminApi } from "@/lib/admin-api"
import * as React from "react"
import { useQuery, type UseInfiniteQueryResult } from "@tanstack/react-query"
import { ChevronDown } from "lucide-react"
import { uiText } from "@/lib/language"
import { cn } from "@/lib/utils"
import { ActionLabel } from "@/components/action-label"
import {
  adminActionIconClassName,
  AdminRetryButton,
  Empty,
  ListSkeleton,
} from "@/components/admin-fields"
import { RefreshIcon } from "@/components/refresh-icon"
import { Button } from "@/components/ui/button"
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from "@/components/ui/select"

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
> & {
  data?: { pages: { nextCursor?: string }[]; pageParams: unknown[] }
}

export function RefreshActivity({ query, pending }: { query: ActivityQuery; pending: boolean }) {
  const refreshing = query.isFetching && !query.isFetchingNextPage
  const label = refreshing ? uiText("刷新中...") : uiText("刷新")
  return (
    <Button
      variant="outline"
      size="icon"
      className={cn("shrink-0", adminActionIconClassName)}
      aria-label={label}
      aria-busy={refreshing}
      title={label}
      disabled={pending || query.isFetching}
      onClick={() => void query.refetch({ cancelRefetch: false })}
    >
      <RefreshIcon active={refreshing} />
    </Button>
  )
}

// 拉取下一页失败时保留当前行和游标。重试翻页不需要重新下载所有已查看的页。
export function ActivityFooter({
  query,
  pending,
  hasRows,
  name,
}: {
  query: ActivityQuery
  pending: boolean
  hasRows: boolean
  name: string
}) {
  if (query.isLoading) return <ListSkeleton />
  const nextFailed = query.isFetchNextPageError
  if (query.isError) {
    return (
      <div className="flex flex-wrap items-center justify-center gap-3 rounded-lg border border-destructive/25 bg-destructive/5 p-3">
        <span role="alert" className="min-w-0 text-sm wrap-anywhere text-destructive">
          {nextFailed
            ? uiText("下一页加载失败")
            : hasRows
              ? uiText("刷新失败，当前显示上次加载的数据。")
              : uiText("无法加载{0}", [name])}
        </span>
        <AdminRetryButton
          aria-busy={query.isFetching}
          disabled={pending || query.isFetching}
          onClick={() =>
            nextFailed
              ? void query.fetchNextPage({ cancelRefetch: false })
              : void query.refetch({ cancelRefetch: false })
          }
        >
          {nextFailed ? uiText("重试加载更多") : hasRows ? uiText("重试刷新") : uiText("重试")}
        </AdminRetryButton>
      </div>
    )
  }
  const next = query.data?.pages[query.data.pages.length - 1]?.nextCursor
  if (next && query.data?.pageParams.includes(next))
    return (
      <p role="status" className="text-center text-sm text-muted-foreground">
        {uiText("后续分页无法继续，请刷新列表后重试。")}
      </p>
    )
  if (!query.hasNextPage) return hasRows ? null : <Empty text={uiText("暂无{0}", [name])} />
  return (
    <div className="flex min-w-0 max-w-full justify-center">
      <Button
        variant="outline"
        size="sm"
        className={cn("min-w-0 max-w-full", adminActionIconClassName)}
        aria-busy={query.isFetchingNextPage}
        disabled={pending || query.isFetching}
        onClick={() => void query.fetchNextPage({ cancelRefetch: false })}
      >
        <ActionLabel
          icon={ChevronDown}
          pendingText={query.isFetchingNextPage ? uiText("加载中...") : undefined}
        >
          {uiText("加载更多")}
        </ActionLabel>
      </Button>
    </div>
  )
}

// 邮件和审计列表自带邮箱地址。只有打开筛选器时才需要完整的邮箱目录。
export const AdminMailboxFilter = React.memo(function AdminMailboxFilter({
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
    queryFn: ({ signal }) => adminApi.mailboxes(signal),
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
