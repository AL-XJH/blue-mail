import * as React from "react"
import { ActionLabel } from "@/components/action-label"
import { ScrollArea } from "@/components/ui/scroll-area"
import {
  Check,
  ChevronDown,
  ChevronLeft,
  ChevronRight,
  type LucideIcon,
  Mail,
  MailOpen,
} from "lucide-react"
import { Checkbox } from "@/components/ui/checkbox"
import { RefreshIcon } from "@/components/refresh-icon"
import { Button } from "@/components/ui/button"
import { Skeleton } from "@/components/ui/skeleton"
import {
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuItem,
  DropdownMenuLabel,
  DropdownMenuSeparator,
  DropdownMenuTrigger,
} from "@/components/ui/dropdown-menu"
import { uiText, useLanguage as useUiLanguage } from "@/lib/language"
import type { MailMessage } from "@/lib/api-types"
import { clampPageIndex, type MailPageSize } from "@/lib/mail-pagination"
import { mailReaderActionClassName } from "@/lib/mail-reader-styles"
import { cn } from "@/lib/utils"

const menuChevronClassName =
  "text-icon-muted transition-[color,rotate] group-hover/menu:text-icon-hover group-focus-visible/menu:text-icon-hover group-data-[state=open]/menu:text-icon-selected group-data-[state=open]/menu:rotate-180"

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
  const focusedRow = React.useRef<{
    row: HTMLElement
    neighbors: HTMLElement[]
    scope: string
    page: number
  } | null>(null)
  React.useLayoutEffect(() => {
    root.current?.querySelector("[data-radix-scroll-area-viewport]")?.scrollTo(0, 0)
  }, [scope, page])
  React.useLayoutEffect(() => {
    const saved = focusedRow.current
    if (!saved) return
    if (saved.scope !== scope || saved.page !== page) {
      focusedRow.current = null
      return
    }
    if (saved.row.isConnected || pending) return
    focusedRow.current = null
    const active = document.activeElement
    if (active && active !== document.body && active !== document.documentElement) return
    const target =
      saved.neighbors.find((row) => row.isConnected && root.current?.contains(row)) ??
      root.current?.closest("[data-mail-list]")?.querySelector<HTMLElement>("[data-mail-search]")
    target?.focus({ preventScroll: true })
  })
  return (
    // 旧快照仍占位时，禁止打开、勾选或右键操作，避免误操作上一份结果。
    <ScrollArea
      ref={root}
      onFocusCapture={(event) => {
        const target = event.target
        if (!(target instanceof HTMLElement) || !target.matches("[data-mail-row-id]")) {
          focusedRow.current = null
          return
        }
        const rows = Array.from(
          target.parentElement?.querySelectorAll<HTMLElement>(":scope > [data-mail-row-id]") ?? []
        )
        const index = rows.indexOf(target)
        focusedRow.current = {
          row: target,
          neighbors: [...rows.slice(index + 1), ...rows.slice(0, index).reverse()],
          scope,
          page,
        }
      }}
      onBlurCapture={(event) => {
        if (
          event.relatedTarget instanceof Node &&
          !event.currentTarget.contains(event.relatedTarget)
        )
          focusedRow.current = null
      }}
      aria-busy={pending}
      inert={pending}
      className="@container/mail min-h-0 flex-1 bg-card transition-opacity aria-busy:opacity-60"
    >
      {children}
    </ScrollArea>
  )
}

export const MessageSkeleton = React.memo(function MessageSkeleton({
  compact = false,
}: {
  compact?: boolean
}) {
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
            <div className={cn("flex h-6 items-center justify-between gap-2", compact && "h-8")}>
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
              <Skeleton className="size-8" />
            </div>
          )}
        </div>
      ))}
    </div>
  )
})

export function ReaderEmptyState({ text }: { text: string }) {
  return (
    <div className="mail-detail-empty relative flex h-full items-center justify-center overflow-hidden bg-background p-6">
      <div className="mail-detail-empty-inner relative text-center">
        <div aria-hidden="true" className="relative mx-auto mb-5 size-16">
          <span className="absolute inset-0 -rotate-12 rounded-lg border border-brand/15 bg-brand-soft" />
          <div className="mail-detail-empty-icon relative flex size-full items-center justify-center rounded-lg border border-brand/20 bg-card text-brand-strong">
            <Mail className="size-8" />
          </div>
        </div>
        <p className="text-sm font-medium text-muted-foreground">{text}</p>
      </div>
    </div>
  )
}

export function MailReaderScrollArea({
  messageKey,
  children,
}: {
  messageKey: string
  children: React.ReactNode
}) {
  const root = React.useRef<HTMLDivElement>(null)
  React.useLayoutEffect(() => {
    const viewport = root.current?.querySelector<HTMLElement>("[data-radix-scroll-area-viewport]")
    if (viewport) viewport.scrollTop = viewport.scrollLeft = 0
  }, [messageKey])
  return (
    <ScrollArea ref={root} className="min-h-0 flex-1">
      {children}
    </ScrollArea>
  )
}

export function MailReader({
  messageKey,
  header,
  children,
}: {
  messageKey: string
  header: React.ReactNode
  children: React.ReactNode
}) {
  const headerRef = React.useRef<HTMLDivElement>(null)
  React.useLayoutEffect(() => {
    if (headerRef.current) headerRef.current.scrollTop = 0
  }, [messageKey])
  return (
    <div className="@container/reader flex h-full min-h-0 flex-col bg-background">
      <div
        ref={headerRef}
        className="max-h-[50%] shrink-0 overflow-y-auto border-b border-border/80 bg-card p-4 @lg/reader:px-6 @lg/reader:py-5"
      >
        {header}
      </div>
      <MailReaderScrollArea messageKey={messageKey}>{children}</MailReaderScrollArea>
    </div>
  )
}

export function MailReaderNavigation({
  layout,
  previousMessage,
  nextMessage,
  nextUnread,
  onSelect,
}: {
  layout: "desktop" | "tablet" | "mobile"
  previousMessage?: MailMessage
  nextMessage?: MailMessage
  nextUnread?: MailMessage
  onSelect: (id: string, message: MailMessage) => void
}) {
  const navigation = React.useRef<HTMLDivElement>(null)
  const pendingUnreadFocus = React.useRef<HTMLButtonElement | null>(null)
  React.useLayoutEffect(() => {
    const trigger = pendingUnreadFocus.current
    pendingUnreadFocus.current = null
    if (!trigger || trigger.isConnected) return
    const active = trigger.ownerDocument.activeElement
    if (active && active !== trigger.ownerDocument.body) return
    const target = navigation.current?.querySelector<HTMLButtonElement>("button:not(:disabled)")
    ;(target ?? navigation.current)?.focus({ preventScroll: true })
  })
  const mobile = layout === "mobile"
  const showLabels = layout === "tablet"
  const button = {
    type: "button",
    variant: mobile ? "ghost" : "outline",
    className: "group/navigation",
  } as const
  const iconClassName =
    "text-icon-muted transition-colors group-hover/navigation:text-icon-hover group-focus-visible/navigation:text-icon-hover"
  const arrow = {
    ...button,
    size: showLabels ? "sm" : "icon",
    className: cn(
      button.className,
      showLabels ? "min-w-0 max-w-full" : layout === "desktop" ? "size-8" : undefined
    ),
  } as const
  return (
    <div
      ref={navigation}
      role="group"
      aria-label={uiText("邮件导航")}
      tabIndex={-1}
      className={cn(
        "flex min-w-0 max-w-full flex-wrap items-center",
        mobile ? "gap-1 @xs/reader:gap-2" : "gap-1.5 @4xl/reader:gap-2",
        showLabels && "ml-auto"
      )}
    >
      <Button
        {...arrow}
        disabled={!previousMessage}
        title={previousMessage?.subject || uiText("上一封")}
        aria-label={uiText("上一封")}
        onClick={() => previousMessage && onSelect(previousMessage.id, previousMessage)}
      >
        <ChevronLeft aria-hidden="true" className={iconClassName} />
        {showLabels && <span className="truncate">{uiText("上一封")}</span>}
      </Button>
      <Button
        {...arrow}
        disabled={!nextMessage}
        title={nextMessage?.subject || uiText("下一封")}
        aria-label={uiText("下一封")}
        onClick={() => nextMessage && onSelect(nextMessage.id, nextMessage)}
      >
        <ChevronRight aria-hidden="true" className={iconClassName} />
        {showLabels && <span className="truncate">{uiText("下一封")}</span>}
      </Button>
      {nextUnread && (
        <Button
          {...button}
          size={mobile ? "icon" : "sm"}
          className={cn(
            button.className,
            !mobile && "min-w-0 max-w-full @max-xl/reader:size-8 @max-xl/reader:p-0"
          )}
          title={uiText("本页下一封未读 · {0}", [nextUnread.subject || uiText("(无主题)")])}
          aria-label={uiText("本页下一封未读")}
          onClick={(event) => {
            if (
              event.detail === 0 &&
              event.currentTarget === event.currentTarget.ownerDocument.activeElement
            ) {
              pendingUnreadFocus.current = event.currentTarget
            }
            onSelect(nextUnread.id, nextUnread)
          }}
        >
          <Mail aria-hidden="true" className={iconClassName} />
          {!mobile && (
            <span className="hidden truncate @xl/reader:inline">{uiText("下一封未读")}</span>
          )}
        </Button>
      )}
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

export function MailStateButton({
  icon,
  children,
  "aria-busy": busy,
  ...props
}: Pick<React.ComponentProps<typeof Button>, "type" | "onClick" | "disabled" | "aria-busy"> & {
  icon: LucideIcon
  children: string
}) {
  return (
    <Button
      variant="outline"
      size="sm"
      className={cn("min-w-0 max-w-full", mailReaderActionClassName)}
      aria-busy={busy}
      {...props}
    >
      <ActionLabel
        icon={icon}
        pendingText={busy === true || busy === "true" ? children : undefined}
      >
        {children}
      </ActionLabel>
    </Button>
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
    <div className="mail-empty flex min-h-60 min-w-0 max-w-full flex-col items-center justify-center gap-4 px-3 py-10 @xs/mail:px-6 text-center">
      <div
        aria-hidden="true"
        className={cn(
          "flex size-12 shrink-0 items-center justify-center rounded-lg border ring-4",
          tone === "danger"
            ? "border-destructive/25 bg-destructive/10 text-destructive ring-destructive/5"
            : "border-brand/20 bg-brand-soft text-brand-strong ring-brand/5"
        )}
      >
        {icon ?? <MailOpen className="h-6 w-6" />}
      </div>
      <div className="max-w-full text-sm leading-6 font-medium text-balance text-foreground/85 [overflow-wrap:anywhere] sm:max-w-[min(100%,24rem)]">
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
      <div className="flex min-h-12 flex-wrap items-center justify-between gap-x-1 gap-y-1 px-2 py-1.5 @xs/footer:px-3 @sm/footer:px-4">
        <div className="min-w-0 flex-auto [overflow-wrap:anywhere]">
          {typeof totalCount === "number" ? rangeLabel : uiText("第 {0} 页", [pageNumber])}
        </div>
        <div className="flex shrink-0 items-center gap-1.5">
          <span className="hidden whitespace-nowrap @[24rem]/footer:inline">{uiText("每页")}</span>
          <DropdownMenu>
            <DropdownMenuTrigger asChild disabled={loading}>
              <Button
                size="sm"
                type="button"
                variant="outline"
                className="group/menu w-14 justify-between gap-1 px-1.5 @sm/footer:w-16"
                aria-label={uiText("每页邮件数") + " " + pageSize}
              >
                {pageSize}
                <ChevronDown aria-hidden="true" className={menuChevronClassName} />
              </Button>
            </DropdownMenuTrigger>
            <DropdownMenuContent align="end" aria-label={uiText("每页邮件数")} className="min-w-20">
              {([20, 30, 50] as const).map((size) => (
                <DropdownMenuItem
                  key={size}
                  role="menuitemradio"
                  aria-checked={pageSize === size}
                  disabled={loading}
                  className="min-h-9 justify-between"
                  onSelect={() => {
                    if (size !== pageSize) onPageSizeChange(size)
                  }}
                >
                  {size}
                  {pageSize === size && <Check />}
                </DropdownMenuItem>
              ))}
            </DropdownMenuContent>
          </DropdownMenu>
        </div>
        <div className="flex min-w-0 items-center gap-0.5 @max-[14rem]/footer:w-full @max-[14rem]/footer:justify-between @sm/footer:ml-2">
          <Button
            type="button"
            variant="ghost"
            size="icon"
            className="size-8"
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
            className="size-8"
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

export function MailListTitle({ title }: { title: string }) {
  return (
    <h1
      className="min-w-0 flex-[1_1_4rem] truncate text-base font-semibold tracking-tight @xs/tools:text-lg"
      title={title}
    >
      {title}
    </h1>
  )
}

export function MailRefreshButton({
  label,
  onRefresh,
  disabled,
  spinning = disabled,
}: {
  label: string
  onRefresh: () => void
  disabled: boolean
  spinning?: boolean
}) {
  return (
    <Button
      type="button"
      variant="ghost"
      size="icon"
      className="size-8"
      onClick={onRefresh}
      disabled={disabled}
      title={label}
      aria-label={label}
    >
      <RefreshIcon active={spinning} />
    </Button>
  )
}

export function MailPageSelection({
  tasks = false,
  all,
  inverse,
  options: extra,
  disabled,
  onChange,
}: {
  tasks?: boolean
  all: string[]
  inverse: string[]
  options: ReadonlyArray<readonly [string, string[]]>
  disabled: boolean
  onChange: (ids: string[]) => void
}) {
  useUiLanguage()
  const selectLabel = uiText(tasks ? "选择当前页任务" : "选择当前页邮件")
  const menuLabel = uiText(tasks ? "按条件选择本页任务" : "按条件选择本页邮件")
  const selected = inverse.length !== all.length
  const unavailable = disabled || !all.length
  return (
    <div className="flex shrink-0 items-center gap-0.5">
      <Checkbox
        aria-label={selectLabel}
        checked={!selected ? false : inverse.length ? "indeterminate" : true}
        disabled={unavailable}
        onCheckedChange={(value) => onChange(value === true ? all : [])}
        className="h-4 w-4"
      />
      <DropdownMenu>
        <DropdownMenuTrigger asChild>
          <Button
            type="button"
            variant="ghost"
            size="icon"
            className="group/menu h-8 w-6"
            disabled={unavailable}
            title={menuLabel}
            aria-label={menuLabel}
          >
            <ChevronDown aria-hidden="true" className={menuChevronClassName} />
          </Button>
        </DropdownMenuTrigger>
        <DropdownMenuContent align="start" className="min-w-44">
          <MailPageSelectionOptions
            tasks={tasks}
            all={all}
            inverse={inverse}
            options={extra}
            disabled={disabled}
            onChange={onChange}
          />
        </DropdownMenuContent>
      </DropdownMenu>
    </div>
  )
}

function MailPageSelectionOptions({
  tasks = false,
  all,
  inverse,
  options: extra,
  disabled,
  onChange,
}: React.ComponentProps<typeof MailPageSelection>) {
  useUiLanguage()
  const options = [[tasks ? "全部任务" : "全部邮件", all], ...extra] as const
  const selected = inverse.length !== all.length
  const unavailable = disabled || !all.length
  return (
    <>
      <DropdownMenuLabel>{uiText(tasks ? "选择当前页任务" : "选择当前页邮件")}</DropdownMenuLabel>
      {options.map(([label, ids]) => (
        <DropdownMenuItem
          key={label}
          disabled={unavailable || !ids.length}
          onSelect={() => onChange(ids)}
        >
          {uiText(label)}
          <span className="ml-auto pl-3 text-xs tabular-nums text-muted-foreground">
            {uiText(tasks ? "{0} 项" : "{0} 封", [ids.length])}
          </span>
        </DropdownMenuItem>
      ))}
      <DropdownMenuSeparator />
      <DropdownMenuItem disabled={unavailable} onSelect={() => onChange(inverse)}>
        {uiText("反选")}
        <span className="ml-auto pl-3 text-xs tabular-nums text-muted-foreground">
          {uiText(tasks ? "{0} 项" : "{0} 封", [inverse.length])}
        </span>
      </DropdownMenuItem>
      <DropdownMenuItem disabled={unavailable || !selected} onSelect={() => onChange([])}>
        {uiText("取消选择")}
      </DropdownMenuItem>
    </>
  )
}
