import * as React from "react"
import { Input } from "@/components/ui/input"
import { SidebarMenuButton } from "@/components/ui/sidebar"
import { ScrollArea } from "@/components/ui/scroll-area"
import { ChevronLeft, ChevronRight, MailOpen, Plus } from "lucide-react"
import { Button } from "@/components/ui/button"
import { Skeleton } from "@/components/ui/skeleton"
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from "@/components/ui/select"
import { uiText, useLanguage as useUiLanguage } from "@/lib/language"
import { clampPageIndex, type MailPageSize } from "@/lib/mail-pagination"
import { cn } from "@/lib/utils"

// 只重置滚动位置。用关键词作 React key 会把仍在显示的占位结果整页重新挂载。
export function MailListScrollArea({
  scope,
  busy,
  page,
  children,
}: {
  scope: string
  busy: boolean
  page: number
  children: React.ReactNode
}) {
  const root = React.useRef<HTMLDivElement>(null)
  React.useLayoutEffect(() => {
    root.current?.querySelector("[data-radix-scroll-area-viewport]")?.scrollTo(0, 0)
  }, [scope, page])
  return (
    <ScrollArea ref={root} aria-busy={busy} className="min-h-0 flex-1">
      {/* 占位行仍在 DOM 中。阻止旧邮件被打开、自动已读或通过内嵌按钮修改。 */}
      <div inert={busy} className={cn(busy && "pointer-events-none opacity-50")}>
        {children}
      </div>
    </ScrollArea>
  )
}

export function MessageSkeleton({ compact = false }: { compact?: boolean }) {
  useUiLanguage()

  // 详细模式的占位行与邮件行共用发件人、主题和摘要的行高及左侧缩进。
  const subjectWidths = ["w-[78%]", "w-[62%]", "w-[71%]", "w-[84%]", "w-[57%]", "w-[73%]"]
  const previewWidths = ["w-[54%]", "w-[66%]", "w-[45%]", "w-[61%]", "w-[40%]", "w-[52%]"]

  if (compact) {
    return (
      <div aria-hidden="true">
        {Array.from({ length: 6 }).map((_, index) => (
          <div
            key={index}
            data-mail-skeleton="row"
            className="flex items-start gap-3 border-b border-border/60 px-3 py-3 sm:grid sm:grid-cols-[28px_minmax(140px,220px)_minmax(0,1fr)_104px] sm:items-center sm:gap-2 sm:px-4 sm:py-2"
          >
            <Skeleton className="hidden h-4 w-4 rounded-full sm:block" />
            <div className="min-w-0 flex-1 sm:contents">
              <div className="flex items-center justify-between gap-2 sm:block">
                <Skeleton className="h-3.5 w-2/5 sm:w-3/4" />
                <Skeleton className="h-3 w-12 sm:hidden" />
              </div>
              <div className="mt-2 space-y-1.5 sm:mt-0.5 sm:space-y-1">
                <Skeleton className={cn("h-3.5", subjectWidths[index])} />
                <Skeleton className={cn("h-3", previewWidths[index])} />
              </div>
            </div>
            <Skeleton className="hidden h-3 w-14 sm:block" />
          </div>
        ))}
      </div>
    )
  }

  return (
    <div aria-hidden="true">
      {Array.from({ length: 6 }).map((_, index) => (
        <div
          key={index}
          data-mail-skeleton="row"
          className="flex items-start gap-3 border-b border-border/60 px-3 py-1.5 sm:px-4"
        >
          <div className="w-5 shrink-0" />
          <div className="min-w-0 flex-1 space-y-0.5">
            <div className="flex h-5 items-center justify-between gap-2">
              <Skeleton className="h-3.5 w-2/5 max-w-[140px] rounded-full md:max-w-[180px]" />
              <Skeleton className="h-2.5 w-10 rounded-full" />
            </div>
            <div className="flex h-[18px] items-center">
              <Skeleton className={cn("h-3.5 rounded-full", subjectWidths[index])} />
            </div>
            <div className="flex h-[18px] items-center">
              <Skeleton className={cn("h-2.5 rounded-full", previewWidths[index])} />
            </div>
          </div>
        </div>
      ))}
    </div>
  )
}

export function MailEmptyState({
  text,
  icon,
  action,
  tone = "brand",
}: {
  text: string
  icon?: React.ReactNode
  action?: React.ReactNode
  tone?: "brand" | "danger"
}) {
  return (
    <div className="mail-empty flex min-h-52 flex-col items-center justify-center gap-3.5 px-6 py-10 text-center">
      <div
        aria-hidden="true"
        className={cn(
          "flex size-14 shrink-0 items-center justify-center rounded-lg border shadow-sm",
          tone === "danger"
            ? "border-destructive/20 bg-destructive/10 text-destructive"
            : "border-brand/20 bg-brand-soft text-brand"
        )}
      >
        {icon ?? <MailOpen className="h-6 w-6" />}
      </div>
      <div className="max-w-sm break-words text-sm leading-6 font-medium text-foreground/85">
        {text}
      </div>
      {action}
    </div>
  )
}

export function MailPagination({
  pageIndex,
  pageSize,
  itemCount,
  totalCount,
  hasPreviousPage,
  hasNextPage,
  loading,
  onPageSizeChange,
  onPreviousPage,
  onNextPage,
}: {
  pageIndex: number
  pageSize: MailPageSize
  itemCount: number
  totalCount?: number
  hasPreviousPage: boolean
  hasNextPage: boolean
  loading: boolean
  onPageSizeChange: (size: MailPageSize) => void
  onPreviousPage: () => void
  onNextPage: () => void
}) {
  useUiLanguage()

  const totalPages =
    typeof totalCount === "number" ? Math.max(1, Math.ceil(totalCount / pageSize)) : undefined
  // 索引比实际页数大时（页数刚收缩、clamp effect 还没跑）按最后一页渲染，
  // 避免页脚出现「31–30 / 30」这种自相矛盾的数字。
  const safePageIndex = totalPages ? clampPageIndex(pageIndex, totalPages) : pageIndex
  const pageNumber = safePageIndex + 1
  const rangeStart = itemCount > 0 ? safePageIndex * pageSize + 1 : 0
  const rangeEnd =
    itemCount > 0 ? Math.min(totalCount ?? Number.MAX_SAFE_INTEGER, rangeStart + itemCount - 1) : 0
  // itemCount 是「本页可见条数」：筛选把整页过滤掉时不能显示「21–20 / N」，
  // 只报总数。
  const rangeLabel =
    itemCount > 0 ? `${rangeStart}–${rangeEnd} / ${totalCount ?? ""}` : `0 / ${totalCount ?? 0}`
  return (
    <div className="flex min-h-12 shrink-0 items-center justify-between gap-2 border-t border-border/70 bg-background px-3 py-2 text-xs text-muted-foreground sm:px-4">
      <div className="min-w-0 truncate whitespace-nowrap tabular-nums">
        {typeof totalCount === "number" ? rangeLabel : uiText("第 {0} 页", [pageNumber])}
      </div>
      <div className="flex shrink-0 items-center gap-1.5">
        <span className="hidden whitespace-nowrap min-[420px]:inline">{uiText("每页")}</span>
        <Select
          value={String(pageSize)}
          onValueChange={(value) => onPageSizeChange(Number(value) as MailPageSize)}
          disabled={loading}
        >
          <SelectTrigger
            className="h-8 w-[68px] bg-background px-2"
            aria-label={uiText("每页邮件数")}
          >
            <SelectValue />
          </SelectTrigger>
          <SelectContent align="end">
            <SelectItem value="20">20</SelectItem>
            <SelectItem value="30">30</SelectItem>
            <SelectItem value="50">50</SelectItem>
          </SelectContent>
        </Select>
        <Button
          type="button"
          variant="ghost"
          size="icon"
          className="h-8 w-8"
          disabled={!hasPreviousPage || loading}
          onClick={onPreviousPage}
          title={uiText("上一页")}
          aria-label={uiText("上一页")}
        >
          <ChevronLeft className="h-4 w-4" />
        </Button>
        <span className="min-w-10 whitespace-nowrap text-center tabular-nums text-foreground">
          {uiText("{0}", [pageNumber])}
          {totalPages ? ` / ${totalPages}` : ""}
        </span>
        <Button
          type="button"
          variant="ghost"
          size="icon"
          className="h-8 w-8"
          disabled={!hasNextPage || loading}
          onClick={onNextPage}
          title={uiText("下一页")}
          aria-label={uiText("下一页")}
        >
          <ChevronRight className="h-4 w-4" />
        </Button>
      </div>
    </div>
  )
}

export function NewLabelButton({
  collapsed,
  pending,
  onCreate,
  editing,
  onEditingChange,
  onExpand,
}: {
  collapsed: boolean
  pending: boolean
  onCreate: (name: string) => void
  editing?: boolean
  onEditingChange?: (v: boolean) => void
  onExpand?: () => void
}) {
  useUiLanguage()

  const [internalEditing, setInternalEditing] = React.useState(false)
  const isEditing = editing ?? internalEditing
  const setEditingState = onEditingChange ?? setInternalEditing
  const [value, setValue] = React.useState("")
  if (collapsed) {
    return (
      <SidebarMenuButton
        className="justify-center px-0"
        onClick={() => {
          setEditingState(true)
          onExpand?.()
        }}
      >
        <Plus className="h-4 w-4" />
      </SidebarMenuButton>
    )
  }
  if (isEditing) {
    return (
      <form
        className="px-2 py-1"
        onSubmit={(event) => {
          event.preventDefault()
          const name = value.trim()
          if (!name) return
          onCreate(name)
          setValue("")
          setEditingState(false)
        }}
      >
        <Input
          autoFocus
          value={value}
          onChange={(event) => setValue(event.target.value)}
          onBlur={() => {
            if (!value.trim()) setEditingState(false)
          }}
          placeholder={uiText("新建标签")}
          disabled={pending}
        />
      </form>
    )
  }
  return (
    <SidebarMenuButton className="text-muted-foreground" onClick={() => setEditingState(true)}>
      <Plus className="h-4 w-4" />
      <span>{uiText("新建标签")}</span>
    </SidebarMenuButton>
  )
}
