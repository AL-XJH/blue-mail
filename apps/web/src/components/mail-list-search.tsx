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

import { MailListAdvancedSearch } from "@/components/mail-list-advanced-search"
import { Button } from "@/components/ui/button"
import {
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuItem,
  DropdownMenuSeparator,
  DropdownMenuTrigger,
} from "@/components/ui/dropdown-menu"
import { Input } from "@/components/ui/input"
import { useSingleKeys } from "@/lib/keyboard-shortcuts"
import { uiText } from "@/lib/language"
import {
  availableMailFilters,
  MAX_SEARCH_QUERY_LENGTH,
  type MailFilter,
} from "@/lib/mail-pagination"
import type { createMailSearch } from "@/lib/mail-search"
import { cn } from "@/lib/utils"

const filterLabels: Record<MailFilter, string> = {
  all: "全部邮件",
  unread: "未读邮件",
  starred: "星标邮件",
  attachments: "有附件",
}

const filterIcons = { all: Inbox, unread: Mail, starred: Star, attachments: Paperclip }

export const MailListSearch = React.memo(function MailListSearch({
  compact,
  inputRef,
  search,
  pending,
  localSearch = false,
  filter = "all",
  onFilterChange,
  attachmentsStoredLocally = false,
  taskFilter,
}: {
  compact: boolean
  inputRef: React.RefObject<HTMLInputElement | null>
  search: ReturnType<typeof createMailSearch>
  pending: boolean
  localSearch?: boolean
} & (
  | {
      taskFilter: React.ReactElement
      filter?: never
      onFilterChange?: never
      attachmentsStoredLocally?: never
    }
  | {
      taskFilter?: never
      filter: MailFilter
      onFilterChange: (value: MailFilter) => void
      attachmentsStoredLocally: boolean
    }
)) {
  const query = React.useSyncExternalStore(search.subscribe, search.getEditingInput)
  const composing = React.useSyncExternalStore(search.subscribe, search.isComposing)
  const singleKeys = useSingleKeys()
  // 切换布局可能直接卸载输入框，浏览器不会再触发 compositionend。
  React.useEffect(() => search.cancelComposition, [search])
  const trigger = React.useRef<HTMLButtonElement>(null)
  const [advanced, setAdvanced] = React.useState(false)
  React.useEffect(() => {
    if (!attachmentsStoredLocally) setAdvanced(false)
  }, [attachmentsStoredLocally])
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
      <div className="group/search relative min-w-0 flex-1 @max-[11rem]/search:basis-full">
        <SearchIcon
          aria-hidden="true"
          className={cn(
            "pointer-events-none absolute top-1/2 z-10 size-4 -translate-y-1/2 transition-colors",
            pending
              ? "motion-safe:animate-spin text-icon-selected"
              : "text-icon-muted group-hover/search:text-icon-hover group-focus-within/search:text-icon-hover",
            compact ? "left-2" : "left-3"
          )}
        />
        <Input
          ref={inputRef}
          data-mail-search
          data-composing={composing || undefined}
          aria-keyshortcuts={
            (singleKeys ? "/ " : "") +
            (attachmentsStoredLocally ? "ArrowDown Control+Enter Meta+Enter" : "ArrowDown")
          }
          aria-busy={pending}
          title={uiText(
            singleKeys ? "按 ↓ 聚焦首封邮件，列表中按 / 返回搜索" : "按 ↓ 聚焦首封邮件"
          )}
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
              if (pending || (!localSearch && search.getListInput() === undefined)) return
              const row = event.currentTarget
                .closest("[data-mail-list]")
                ?.querySelector<HTMLElement>("[data-mail-row-id]")
              if (!row || row.closest("[inert]")) return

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
          placeholder={uiText(
            taskFilter
              ? "搜索主题、收件人..."
              : compact
                ? "搜索邮件..."
                : "搜索发件人、主题、内容..."
          )}
          aria-label={uiText(taskFilter ? "搜索主题、收件人..." : "搜索邮件")}
          maxLength={MAX_SEARCH_QUERY_LENGTH}
          className={cn(
            "min-w-0 text-ellipsis bg-muted/40 shadow-none hover:border-brand/45 focus-visible:bg-card focus-visible:border-brand focus-visible:ring-brand/30",
            query && "border-brand/40 bg-card",
            compact ? "h-8 px-8" : "px-9",
            !query && "pr-2",
            !query && singleKeys && "@min-[20rem]/search:pr-8"
          )}
        />
        {!query && singleKeys && (
          <kbd
            aria-hidden="true"
            className="pointer-events-none absolute inset-y-0 right-2 my-auto hidden size-5 place-items-center rounded border bg-muted font-sans text-xs text-muted-foreground group-focus-within/search:hidden @min-[20rem]/search:grid"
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
            className={cn(
              "absolute right-0 top-0 focus-visible:ring-inset focus-visible:ring-offset-0",
              compact && "size-8"
            )}
            aria-label={uiText("清除搜索")}
          >
            <X />
          </Button>
        )}
      </div>
      {taskFilter ?? (
        <div
          className={cn(
            "flex min-w-0 max-w-full shrink-0 items-center @max-[11rem]/search:w-full @max-[11rem]/search:[&>button:first-child]:flex-1 @min-[16rem]/search:max-w-1/2",
            compact ? "h-8" : "h-9"
          )}
        >
          <DropdownMenu>
            <DropdownMenuTrigger asChild>
              <Button
                ref={trigger}
                type="button"
                variant={active ? "secondary" : "outline"}
                size="sm"
                title={menuLabel}
                aria-label={menuLabel}
                className={cn(
                  "group/menu h-full min-w-0 max-w-full focus-visible:ring-inset focus-visible:ring-offset-0",
                  compact ? "px-1.5" : "px-2",
                  active &&
                    "rounded-r-none pr-1.5 forced-colors:border-[ButtonText] forced-colors:underline"
                )}
              >
                <FilterIcon
                  aria-hidden="true"
                  className={cn(
                    "transition-colors group-hover/menu:text-icon-hover group-focus-visible/menu:text-icon-hover group-data-[state=open]/menu:text-icon-selected",
                    active ? "text-icon-selected" : "text-icon-muted"
                  )}
                />
                <span
                  className={cn(
                    "hidden truncate @max-[11rem]/search:inline",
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
                    <Icon />
                    {uiText(filterLabels[value])}
                    {value === filter && <Check className="ml-auto" />}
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
                    <Search />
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
              variant="secondary"
              aria-label={uiText("清除筛选 {0}", [label])}
              className="group/clear relative aspect-square h-full w-auto rounded-l-none before:absolute before:left-0 before:h-4 before:w-px before:bg-border focus-visible:ring-inset focus-visible:ring-offset-0"
              onClick={() => {
                onFilterChange("all")
                trigger.current?.focus()
              }}
            >
              <X
                aria-hidden="true"
                className="text-icon-muted transition-colors group-hover/clear:text-icon-hover group-focus-visible/clear:text-icon-hover"
              />
            </Button>
          )}
        </div>
      )}
      {advanced && attachmentsStoredLocally && (
        <MailListAdvancedSearch
          initial={search.getInput()}
          filterLabel={label}
          returnFocus={inputRef}
          onApply={(value) => search.setInput(value, true)}
          onClose={() => setAdvanced(false)}
        />
      )}
    </div>
  )
})
