import * as React from "react"
import { Input } from "@/components/ui/input"
import { SidebarMenuButton } from "@/components/ui/sidebar"
import { ScrollArea } from "@/components/ui/scroll-area"
import { Check, ChevronDown, ChevronLeft, ChevronRight, Mail, MailOpen, Plus } from "lucide-react"
import { Button } from "@/components/ui/button"
import { Skeleton } from "@/components/ui/skeleton"
import {
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuItem,
  DropdownMenuTrigger,
} from "@/components/ui/dropdown-menu"
import { uiText, useLanguage as useUiLanguage } from "@/lib/language"
import { clampPageIndex, type MailPageSize } from "@/lib/mail-pagination"
import { cn } from "@/lib/utils"

// 只重置滚动位置。用关键词作 React key 会把仍在显示的占位结果整页重新挂载。
export function MailListScrollArea({
  scope,
  pending,
  page,
  children,
}: {
  scope: string
  pending: boolean
  page: number
  children: React.ReactNode
}) {
  const root = React.useRef<HTMLDivElement>(null)
  React.useLayoutEffect(() => {
    root.current?.querySelector("[data-radix-scroll-area-viewport]")?.scrollTo(0, 0)
  }, [scope, page])
  return (
    // 旧快照仍占位时，禁止打开、勾选或右键操作，避免误操作上一份结果。
    <ScrollArea
      ref={root}
      aria-busy={pending}
      inert={pending}
      className="@container/mail min-h-0 flex-1 bg-card transition-opacity aria-busy:opacity-60 [&_[data-radix-scroll-area-viewport]>div:has(.mail-empty)]:min-h-full [&_[data-radix-scroll-area-viewport]>div:has(.mail-empty)]:content-center"
    >
      {children}
    </ScrollArea>
  )
}

export function MessageSkeleton({ compact = false }: { compact?: boolean }) {
  useUiLanguage()

  // 详细模式的占位行与邮件行共用发件人、主题和摘要的行高及左侧缩进。
  const subjectWidths = ["w-[78%]", "w-[62%]", "w-[71%]", "w-[84%]", "w-[57%]", "w-[73%]"]
  const previewWidths = ["w-[54%]", "w-[66%]", "w-[45%]", "w-[61%]", "w-[40%]", "w-[52%]"]

  return (
    <div aria-hidden="true" className="@container/mail bg-card">
      {subjectWidths.map((width, index) => (
        <div
          key={index}
          data-mail-skeleton="row"
          className={cn(
            "flex items-start border-b border-border/70 py-2.5",
            compact
              ? "gap-3 px-3 sm:px-4 @xl/mail:grid @xl/mail:grid-cols-[24px_min(20%,14rem)_minmax(0,1fr)_auto] @xl/mail:items-center @xl/mail:py-2"
              : "gap-2 px-2 @xs/mail:gap-3 @xs/mail:px-3 @sm/mail:px-4"
          )}
        >
          {compact ? (
            <Skeleton className="mt-1.5 size-4 shrink-0 @xl/mail:mt-0" />
          ) : (
            <div className="w-4 shrink-0" />
          )}
          <div className={cn("min-w-0 flex flex-1 flex-col gap-1", compact && "@xl/mail:contents")}>
            <div className={cn("flex h-5 items-center justify-between gap-2", compact && "h-7")}>
              <Skeleton className={cn("h-3 w-2/5 max-w-40", compact && "@xl/mail:w-3/4")} />
              <Skeleton className={cn("h-2.5 w-1/5 max-w-16", compact && "@xl/mail:hidden")} />
            </div>
            <div className="flex h-5 items-center">
              <Skeleton className={cn("h-3.5", width)} />
            </div>
            <div
              className={cn("flex h-[18px] items-center", compact && "mt-0.5 h-5 @xl/mail:hidden")}
            >
              <Skeleton className={cn("h-2.5", previewWidths[index])} />
            </div>
          </div>
          {compact && (
            <div className="hidden items-center gap-5 @xl/mail:flex">
              <Skeleton className="h-2.5 w-16" />
              <Skeleton className="size-4" />
            </div>
          )}
        </div>
      ))}
    </div>
  )
}

export function ReaderEmptyState({ text }: { text: string }) {
  return (
    <div className="mail-detail-empty relative flex h-full items-center justify-center overflow-hidden bg-background p-6">
      <div className="mail-detail-empty-inner relative text-center">
        <div aria-hidden="true" className="relative mx-auto mb-5 size-16">
          <span className="absolute inset-0 -rotate-12 rounded-lg border border-brand/15 bg-brand-soft" />
          <div className="mail-detail-empty-icon relative flex size-full items-center justify-center rounded-lg border border-brand/20 bg-card text-brand-strong">
            <Mail className="size-8" strokeWidth={1.6} />
          </div>
        </div>
        <p className="text-sm font-medium text-muted-foreground">{text}</p>
      </div>
    </div>
  )
}

export function DetailSkeleton({ compact = false }: { compact?: boolean }) {
  return (
    <div aria-hidden="true" className="@container/reader min-h-0 overflow-hidden bg-background">
      <div className="space-y-4 border-b border-border/80 bg-card p-4 @lg/reader:p-6">
        <div className="flex items-center justify-between gap-4">
          <Skeleton className="h-6 w-2/3 max-w-xl" />
          {compact ? (
            <Skeleton className="size-8 shrink-0" />
          ) : (
            <div className="hidden shrink-0 gap-2 @lg/reader:flex">
              <Skeleton className="h-8 w-16" />
              <Skeleton className="h-8 w-16" />
              <Skeleton className="h-8 w-16" />
            </div>
          )}
        </div>
        <div className="flex items-center gap-3">
          <Skeleton className="size-10 shrink-0" />
          <div className="min-w-0 flex-1 space-y-2">
            <div className="flex justify-between">
              <Skeleton className="h-3.5 w-1/3" />
              <Skeleton className="h-3 w-1/4 max-w-28" />
            </div>
            <Skeleton className="h-3 w-2/5" />
          </div>
        </div>
        <Skeleton className="h-3 w-1/2 @sm/reader:ml-13" />
      </div>
      <div className="p-4 @lg/reader:px-6">
        <Skeleton className="mb-3 h-8 w-24" />
        <div className="space-y-3 rounded-lg border border-border/80 bg-card p-4">
          <Skeleton className="h-3.5 w-1/4" />
          <Skeleton className="h-3.5 w-full" />
          <Skeleton className="h-3.5 w-[92%]" />
          <Skeleton className="h-3.5 w-[61%]" />
        </div>
      </div>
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
    <div className="mail-empty flex min-h-44 flex-col items-center justify-center gap-3 px-3 py-6 text-center @xs/mail:px-6">
      <div
        aria-hidden="true"
        className={cn(
          "mb-1 flex size-12 shrink-0 items-center justify-center rounded-lg border shadow-[var(--control-shadow)] ring-4",
          tone === "danger"
            ? "border-destructive/25 bg-destructive/10 text-destructive dark:[--destructive:346_78%_76%] ring-destructive/5"
            : "border-brand/20 bg-brand-soft text-brand-strong ring-brand/5"
        )}
      >
        {icon ?? <MailOpen className="h-6 w-6" />}
      </div>
      <div className="max-w-[min(100%,24rem)] text-sm leading-6 font-medium text-balance text-foreground/85 [overflow-wrap:anywhere]">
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
    <div className="@container/footer shrink-0 border-t border-border/80 bg-card text-xs text-muted-foreground tabular-nums">
      <div className="flex min-h-12 flex-wrap items-center justify-between gap-x-1 gap-y-1.5 px-2 py-1.5 @xs/footer:px-3 @sm/footer:px-4">
        <div className="min-w-0 flex-auto [overflow-wrap:anywhere]">
          {typeof totalCount === "number" ? rangeLabel : uiText("第 {0} 页", [pageNumber])}
        </div>
        <div className="flex shrink-0 items-center gap-1.5">
          <span className="hidden whitespace-nowrap @[24rem]/footer:inline">{uiText("每页")}</span>
          <DropdownMenu>
            <DropdownMenuTrigger asChild disabled={loading}>
              <Button
                type="button"
                variant="outline"
                className="group/size h-8 w-14 justify-between gap-1 bg-card px-1.5 text-xs text-foreground hover:border-brand/40 data-[state=open]:border-brand/45 data-[state=open]:bg-brand-soft data-[state=open]:text-brand-strong @sm/footer:w-16"
                aria-label={uiText("每页邮件数") + " " + pageSize}
              >
                {pageSize}
                <ChevronDown className="text-muted-foreground transition-transform group-data-[state=open]/size:rotate-180" />
              </Button>
            </DropdownMenuTrigger>
            <DropdownMenuContent align="end" aria-label={uiText("每页邮件数")} className="min-w-20">
              {([20, 30, 50] as const).map((size) => (
                <DropdownMenuItem
                  key={size}
                  role="menuitemradio"
                  aria-checked={pageSize === size}
                  disabled={loading}
                  className="min-h-9 justify-between tabular-nums aria-checked:bg-brand-soft aria-checked:font-medium aria-checked:text-brand-strong"
                  onSelect={() => {
                    if (size !== pageSize) onPageSizeChange(size)
                  }}
                >
                  {size}
                  {pageSize === size && <Check className="text-brand-strong" />}
                </DropdownMenuItem>
              ))}
            </DropdownMenuContent>
          </DropdownMenu>
        </div>
        <div className="ml-auto flex min-w-0 items-center justify-between gap-0.5 rounded-lg bg-muted/60 @max-[16rem]/footer:w-full @sm/footer:ml-2">
          <Button
            type="button"
            variant="ghost"
            size="icon"
            className="size-8 shrink-0 hover:bg-brand-soft hover:text-brand-strong focus-visible:ring-inset focus-visible:ring-offset-0 disabled:opacity-40"
            disabled={!hasPreviousPage || loading}
            onClick={onPreviousPage}
            title={uiText("上一页")}
            aria-label={uiText("上一页")}
          >
            <ChevronLeft className="h-4 w-4" />
          </Button>
          <span className="min-w-0 px-1 text-center text-xs font-medium text-foreground [overflow-wrap:anywhere]">
            {uiText("{0}", [pageNumber])}
            {totalPages ? ` / ${totalPages}` : ""}
          </span>
          <Button
            type="button"
            variant="ghost"
            size="icon"
            className="size-8 shrink-0 hover:bg-brand-soft hover:text-brand-strong focus-visible:ring-inset focus-visible:ring-offset-0 disabled:opacity-40"
            disabled={!hasNextPage || loading}
            onClick={onNextPage}
            title={uiText("下一页")}
            aria-label={uiText("下一页")}
          >
            <ChevronRight className="h-4 w-4" />
          </Button>
        </div>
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
