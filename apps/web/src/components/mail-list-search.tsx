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
  filter = "all",
  onFilterChange,
  attachmentsStoredLocally = false,
  taskFilter,
}: {
  compact: boolean
  inputRef: React.RefObject<HTMLInputElement | null>
  search: ReturnType<typeof createMailSearch>
  pending: boolean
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
              if (pending || search.getListInput() === undefined) return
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
            "h-9 min-w-0 text-ellipsis bg-muted/40 shadow-none hover:border-brand/45 focus-visible:bg-card focus-visible:border-brand focus-visible:ring-brand/30",
            query && "border-brand/40 bg-card",
            compact ? "pl-8" : "pl-9",
            query ? "pr-9" : "pr-2",
            !query && singleKeys && "@min-[20rem]/search:pr-8"
          )}
        />
        {!query && singleKeys && (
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
      {taskFilter ?? (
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
