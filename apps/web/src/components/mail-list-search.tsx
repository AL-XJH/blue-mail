import * as React from "react"
import {
  Check,
  Inbox,
  LoaderCircle,
  Mail,
  Paperclip,
  Search,
  SlidersHorizontal,
  Star,
  X,
} from "lucide-react"

import { Dialog, DialogContent, DialogHeader, DialogTitle } from "@/components/ui/dialog"
import { Button } from "@/components/ui/button"
import {
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuItem,
  DropdownMenuSeparator,
  DropdownMenuTrigger,
} from "@/components/ui/dropdown-menu"
import { Input } from "@/components/ui/input"
import { Skeleton } from "@/components/ui/skeleton"
import { uiText } from "@/lib/language"
import {
  availableMailFilters,
  MAX_SEARCH_QUERY_LENGTH,
  type MailFilter,
} from "@/lib/mail-pagination"
import type { createMailSearch } from "@/lib/mail-search"
import { cn } from "@/lib/utils"

const AdvancedSearchForm = React.lazy(() => import("@/components/mail-list-advanced-search"))

const filterLabels: Record<MailFilter, string> = {
  all: "全部邮件",
  unread: "未读邮件",
  starred: "星标邮件",
  attachments: "有附件",
}

const filterIcons = { all: Inbox, unread: Mail, starred: Star, attachments: Paperclip }

// 保持首行通栏、其余字段双列（手机单列），分块到达时标题和关闭按钮不跳位。
function AdvancedSearchSkeleton() {
  return (
    <div role="status" aria-label={uiText("加载中")} className="flex min-h-0 flex-col gap-3">
      <div className="grid auto-rows-max grid-cols-1 gap-3 overflow-hidden py-1 sm:grid-cols-2 sm:gap-x-4">
        {Array.from({ length: 17 }, (_, index) => (
          <div key={index} className="sm:first:col-span-2">
            <div className="flex h-4 items-center">
              <div className="h-2.5 w-16 rounded bg-muted" />
            </div>
            <Skeleton className="mt-1.5 h-9" />
          </div>
        ))}
        <div className="h-5 sm:col-span-2" />
      </div>
      <Skeleton className="h-[38px] shrink-0" />
      <div className="flex shrink-0 gap-2">
        <Skeleton className="mr-auto h-9 w-16" />
        <Skeleton className="h-9 w-16" />
        <Skeleton className="h-9 w-20" />
      </div>
    </div>
  )
}

export const MailListSearch = React.memo(function MailListSearch({
  compact,
  inputRef,
  search,
  pending,
  filter,
  onFilterChange,
  attachmentsStoredLocally,
}: {
  compact: boolean
  inputRef: React.RefObject<HTMLInputElement | null>
  search: ReturnType<typeof createMailSearch>
  pending: boolean
  filter: MailFilter
  onFilterChange: (value: MailFilter) => void
  attachmentsStoredLocally: boolean
}) {
  const query = React.useSyncExternalStore(search.subscribe, search.getEditingInput)
  // 切换布局可能直接卸载输入框，浏览器不会再触发 compositionend。
  React.useEffect(() => search.cancelComposition, [search])
  const trigger = React.useRef<HTMLButtonElement>(null)
  const [advanced, setAdvanced] = React.useState(false)
  const composingDraft = React.useRef(false)
  React.useEffect(() => {
    if (!attachmentsStoredLocally) setAdvanced(false)
  }, [attachmentsStoredLocally])
  // 首次进入和空列表没有可接收快捷键的邮件行。只处理页面本身的按键，
  // 保留输入框、正文、菜单和弹窗自己的键盘行为。
  React.useEffect(() => {
    const focusSearch = (event: KeyboardEvent) => {
      if (
        event.key !== "/" ||
        event.target !== document.body ||
        document.activeElement !== document.body ||
        document.body.isContentEditable ||
        event.defaultPrevented ||
        event.repeat ||
        event.ctrlKey ||
        event.metaKey ||
        event.altKey ||
        event.isComposing ||
        event.keyCode === 229 ||
        search.isComposing()
      )
        return
      const field = inputRef.current
      if (
        !field ||
        field.closest('[inert], [hidden], [aria-hidden="true"]') ||
        document.querySelector(
          'dialog[open], [role="dialog"], [role="alertdialog"], [role="menu"], [role="listbox"]'
        )
      )
        return
      field.focus({ preventScroll: true })
      if (document.activeElement === field) event.preventDefault()
    }
    document.addEventListener("keydown", focusSearch)
    return () => document.removeEventListener("keydown", focusSearch)
  }, [inputRef, search])
  const SearchIcon = pending ? LoaderCircle : Search
  const active = filter !== "all"
  const FilterIcon = active ? filterIcons[filter] : SlidersHorizontal
  const label = uiText(filterLabels[filter])
  const menuLabel = uiText("筛选") + " · " + label
  return (
    <div
      className={cn(
        "@container/search flex min-w-0 flex-1 flex-wrap items-center gap-1.5",
        compact && "@xl/tools:max-w-md"
      )}
    >
      <div className="group relative min-w-0 flex-1 @max-[11rem]/search:basis-full">
        <SearchIcon
          className={cn(
            "pointer-events-none absolute top-1/2 z-10 -translate-y-1/2 text-muted-foreground transition-colors group-focus-within:text-brand-strong",
            pending && "animate-spin text-brand-strong motion-reduce:animate-none",
            compact ? "left-2.5 size-3.5" : "left-3 size-4"
          )}
        />
        <Input
          ref={inputRef}
          data-mail-search
          aria-keyshortcuts={
            attachmentsStoredLocally ? "/ ArrowDown Control+Enter Meta+Enter" : "/ ArrowDown"
          }
          aria-busy={pending}
          value={query}
          enterKeyHint="search"
          onCompositionStart={(event) => search.setComposition(event.currentTarget.value)}
          onCompositionEnd={(event) => {
            if (search.isComposing()) search.setInput(event.currentTarget.value)
          }}
          onChange={(event) => {
            if (search.isComposing()) search.setComposition(event.target.value)
            else search.setInput(event.target.value)
          }}
          onKeyDown={(event) => {
            if (
              event.defaultPrevented ||
              search.isComposing() ||
              event.nativeEvent.isComposing ||
              event.nativeEvent.keyCode === 229
            )
              return
            if (
              event.key === "ArrowDown" &&
              !event.altKey &&
              !event.ctrlKey &&
              !event.metaKey &&
              !event.shiftKey
            ) {
              if (pending || search.getListInput() === undefined) return
              const row = event.currentTarget
                .closest("[data-mail-list]")
                ?.querySelector<HTMLElement>("[data-mail-row-id]")
              if (!row) return
              event.preventDefault()
              row.focus({ preventScroll: true })
              row.scrollIntoView({ block: "nearest" })
              return
            }
            if (event.key !== "Enter" && !(event.key === "Escape" && query)) return
            event.preventDefault()
            event.stopPropagation()
            if (
              event.key === "Enter" &&
              (event.ctrlKey || event.metaKey) &&
              attachmentsStoredLocally
            ) {
              setAdvanced(true)
              return
            }
            search.setInput(event.key === "Escape" ? "" : event.currentTarget.value, true)
          }}
          placeholder={uiText(compact ? "搜索邮件..." : "搜索发件人、主题、内容...")}
          aria-label={uiText("搜索邮件")}
          maxLength={MAX_SEARCH_QUERY_LENGTH}
          className={cn(
            "h-9 min-w-0 text-ellipsis bg-muted/40 shadow-none hover:border-brand/45 focus-visible:bg-card focus-visible:border-brand focus-visible:ring-brand/30",
            query && "border-brand/40 bg-card",
            compact ? "pl-8" : "pl-9",
            query ? "pr-9" : "pr-2 @min-[20rem]/search:pr-8"
          )}
        />
        {!query && (
          <kbd
            aria-hidden="true"
            className="pointer-events-none absolute inset-y-0 right-2 my-auto hidden size-5 place-items-center rounded border bg-muted font-sans text-xs text-muted-foreground group-focus-within:hidden @min-[20rem]/search:grid"
          >
            /
          </kbd>
        )}
        {query && (
          <Button
            type="button"
            variant="ghost"
            size="icon"
            onClick={() => {
              search.setInput("", true)
              inputRef.current?.focus()
            }}
            className="absolute inset-y-0 right-1 my-auto size-7 text-muted-foreground hover:bg-brand-soft hover:text-brand-strong focus-visible:ring-offset-0 [&_svg]:size-3.5"
            aria-label={uiText("清除搜索")}
          >
            <X className="size-3.5" />
          </Button>
        )}
      </div>
      <div
        className={cn(
          "flex shrink-0 items-center rounded-lg border shadow-[var(--control-shadow)] transition-colors hover:border-brand/45 focus-within:border-brand @max-[11rem]/search:w-full @max-[11rem]/search:[&>button:first-child]:flex-1",
          active
            ? "border-brand/30 bg-brand-soft text-brand-strong"
            : "border-input bg-card text-muted-foreground"
        )}
      >
        <DropdownMenu>
          <DropdownMenuTrigger asChild>
            <Button
              ref={trigger}
              type="button"
              variant="ghost"
              title={menuLabel}
              aria-label={menuLabel}
              className={cn(
                "h-[34px] gap-1.5 rounded-[inherit] px-2 text-xs hover:bg-accent hover:text-foreground focus-visible:ring-inset focus-visible:ring-offset-0 data-[state=open]:bg-brand-soft data-[state=open]:text-brand-strong",
                active && "rounded-r-none pr-1.5 hover:bg-brand/10 hover:text-brand-strong"
              )}
            >
              <FilterIcon className="size-4" />
              <span
                className={cn(
                  "hidden @max-[11rem]/search:inline",
                  compact ? "@[16rem]/search:inline" : "@[21rem]/search:inline"
                )}
              >
                {active ? label : uiText("筛选")}
              </span>
            </Button>
          </DropdownMenuTrigger>
          <DropdownMenuContent
            align="end"
            className="min-w-44 space-y-0.5"
            onCloseAutoFocus={(event) => {
              if (advanced) event.preventDefault()
            }}
          >
            {availableMailFilters(attachmentsStoredLocally).map((value) => {
              const Icon = filterIcons[value]
              return (
                <DropdownMenuItem
                  key={value}
                  role="menuitemradio"
                  aria-checked={value === filter}
                  className={cn(
                    "min-h-9 gap-3 px-2.5",
                    value === filter && "bg-brand-soft font-medium text-brand-strong"
                  )}
                  onSelect={() => onFilterChange(value)}
                >
                  <Icon
                    className={value === filter ? "text-brand-strong" : "text-muted-foreground"}
                  />
                  {uiText(filterLabels[value])}
                  {value === filter && <Check className="ml-auto text-brand-strong" />}
                </DropdownMenuItem>
              )
            })}
            {attachmentsStoredLocally && (
              <>
                <DropdownMenuSeparator />
                <DropdownMenuItem
                  className="min-h-9 gap-3 px-2.5"
                  onSelect={() => setAdvanced(true)}
                >
                  <Search className="text-muted-foreground" />
                  {uiText("高级搜索")}
                  <kbd className="ml-auto hidden rounded border border-border bg-muted px-1.5 py-0.5 font-sans text-[11px] leading-none text-muted-foreground sm:inline">
                    Ctrl+Enter
                  </kbd>
                </DropdownMenuItem>
              </>
            )}
          </DropdownMenuContent>
        </DropdownMenu>
        {active && (
          <Button
            type="button"
            size="icon"
            variant="ghost"
            aria-label={uiText("清除筛选 {0}", [label])}
            className="relative mr-0.5 size-7 rounded-l-none before:absolute before:left-0 before:h-3.5 before:w-px before:bg-brand/30 hover:bg-brand/10 hover:text-brand-strong focus-visible:ring-inset focus-visible:ring-offset-0 [&_svg]:size-3.5"
            onClick={() => {
              onFilterChange("all")
              trigger.current?.focus()
            }}
          >
            <X className="size-3.5" />
          </Button>
        )}
      </div>
      {advanced && attachmentsStoredLocally && (
        <Dialog open onOpenChange={setAdvanced}>
          <DialogContent
            aria-describedby={undefined}
            className="flex w-[calc(100%-1.5rem)] max-w-xl flex-col gap-3 overflow-hidden bg-card p-4 sm:p-5"
            onCloseAutoFocus={(event) => {
              composingDraft.current = false
              event.preventDefault()
              inputRef.current?.focus({ preventScroll: true })
            }}
            onEscapeKeyDown={(event) => {
              if (composingDraft.current || event.isComposing || event.keyCode === 229)
                event.preventDefault()
            }}
          >
            <DialogHeader className="shrink-0">
              <DialogTitle className="flex flex-wrap items-center gap-2 pr-6 text-base sm:text-lg">
                <span className="grid size-7 place-items-center rounded-lg bg-brand-soft text-brand-strong">
                  <SlidersHorizontal className="size-4" aria-hidden />
                </span>
                {uiText("高级搜索")}
                <span
                  className={cn(
                    "rounded-md border px-2 py-1 text-xs font-medium tracking-normal",
                    active
                      ? "border-brand/20 bg-brand-soft text-brand-strong"
                      : "border-border/80 bg-muted/50 text-muted-foreground"
                  )}
                >
                  {label}
                </span>
              </DialogTitle>
            </DialogHeader>
            {/* 下载表单和查询解析器期间仍可用 Escape 或关闭按钮取消。 */}
            <React.Suspense fallback={<AdvancedSearchSkeleton />}>
              <AdvancedSearchForm
                initial={search.getInput()}
                composing={composingDraft}
                onApply={(value) => search.setInput(value, true)}
                onClose={() => setAdvanced(false)}
              />
            </React.Suspense>
          </DialogContent>
        </Dialog>
      )}
    </div>
  )
})
