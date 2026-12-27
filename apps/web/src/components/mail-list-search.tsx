import * as React from "react"
import { Check, Search, SlidersHorizontal, X } from "lucide-react"

import { Button } from "@/components/ui/button"
import {
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuItem,
  DropdownMenuTrigger,
} from "@/components/ui/dropdown-menu"
import { Input } from "@/components/ui/input"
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

export function MailListSearch({
  compact,
  inputRef,
  search,
  filter,
  onFilterChange,
  attachmentsStoredLocally,
}: {
  compact: boolean
  inputRef: React.RefObject<HTMLInputElement | null>
  search: ReturnType<typeof createMailSearch>
  filter: MailFilter
  onFilterChange: (value: MailFilter) => void
  attachmentsStoredLocally: boolean
}) {
  const query = React.useSyncExternalStore(search.subscribe, search.getEditingInput)
  // 切换布局可能直接卸载输入框，浏览器不会再触发 compositionend。
  React.useEffect(() => search.cancelComposition, [search])
  const trigger = React.useRef<HTMLButtonElement>(null)
  const active = filter !== "all"
  const label = uiText(filterLabels[filter])
  const menuLabel = uiText("筛选") + " · " + label
  return (
    <>
      <div className={cn("group relative min-w-0 flex-1", compact && "max-w-56")}>
        <Search
          className={cn(
            "pointer-events-none absolute top-1/2 -translate-y-1/2 text-muted-foreground transition-colors group-focus-within:text-brand/80",
            compact ? "left-2.5 size-3.5" : "left-3 size-4"
          )}
        />
        <Input
          ref={inputRef}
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
            if (search.isComposing() || event.nativeEvent.isComposing || event.nativeEvent.keyCode === 229) return
            if (event.key !== "Enter" && !(event.key === "Escape" && query)) return
            event.preventDefault()
            event.stopPropagation()
            search.setInput(event.key === "Escape" ? "" : event.currentTarget.value, true)
          }}
          placeholder={uiText(compact ? "搜索邮件..." : "搜索发件人、主题、内容...")}
          aria-label={uiText("搜索邮件")}
          maxLength={MAX_SEARCH_QUERY_LENGTH}
          className={compact ? "h-8 pl-8 pr-7 text-xs" : "h-9 py-2 pl-9 pr-8 text-sm"}
        />
        {query && (
          <Button
            type="button"
            variant="ghost"
            size="icon"
            onClick={() => {
              search.setInput("", true)
              inputRef.current?.focus()
            }}
            className="absolute inset-y-0 right-0.5 my-auto size-6 text-muted-foreground hover:text-foreground"
            aria-label={uiText("清除搜索")}
          >
            <X className="size-3.5" />
          </Button>
        )}
      </div>
      <div
        className={cn(
          "flex shrink-0 items-center rounded-lg border",
          active
            ? "border-brand/30 bg-brand-soft text-brand"
            : "border-input bg-background/80 text-muted-foreground"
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
                "gap-1.5 px-2 text-xs font-normal",
                compact ? "h-[30px]" : "h-[34px]",
                active && "pr-1"
              )}
            >
              <SlidersHorizontal className="size-4" />
              {active
                ? label
                : !compact && <span className="hidden sm:inline">{uiText("筛选")}</span>}
            </Button>
          </DropdownMenuTrigger>
          <DropdownMenuContent align="end">
            {availableMailFilters(attachmentsStoredLocally).map((value) => (
              <DropdownMenuItem
                key={value}
                role="menuitemradio"
                aria-checked={value === filter}
                onSelect={() => onFilterChange(value)}
              >
                {uiText(filterLabels[value])}
                {value === filter && <Check className="ml-auto text-brand" />}
              </DropdownMenuItem>
            ))}
          </DropdownMenuContent>
        </DropdownMenu>
        {active && (
          <Button
            type="button"
            size="icon"
            variant="ghost"
            aria-label={uiText("清除筛选 {0}", [label])}
            className="size-7"
            onClick={() => {
              onFilterChange("all")
              trigger.current?.focus()
            }}
          >
            <X className="size-3.5" />
          </Button>
        )}
      </div>
    </>
  )
}
