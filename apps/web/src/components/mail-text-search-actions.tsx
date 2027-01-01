import { CaseSensitive, ChevronDown, ChevronUp } from "lucide-react"
import { Button } from "@/components/ui/button"
import { uiText } from "@/lib/language"
import { cn } from "@/lib/utils"

export function MailTextSearchActions({
  caseSensitive,
  onToggleCase,
  hasQuery,
  index,
  count,
  onAdvance,
}: {
  caseSensitive: boolean
  onToggleCase: () => void
  hasQuery: boolean
  index: number
  count: number
  onAdvance: (step: number) => void
}) {
  return (
    <div className="flex max-w-full items-center gap-1 @max-[20rem]/find:w-full">
      <Button
        type="button"
        variant={caseSensitive ? "secondary" : "ghost"}
        size="icon"
        className="size-8 aria-pressed:border-brand/30 aria-pressed:bg-brand-soft aria-pressed:text-icon-selected aria-pressed:hover:bg-brand-soft forced-colors:aria-pressed:border-[ButtonText]"
        aria-pressed={caseSensitive}
        aria-label={uiText("区分大小写")}
        title={uiText("区分大小写")}
        onClick={onToggleCase}
      >
        <CaseSensitive aria-hidden="true" />
      </Button>
      <span
        role="status"
        className={cn(
          "min-w-0 flex-auto rounded-md px-1.5 text-center text-xs leading-6 font-medium tabular-nums wrap-anywhere empty:p-0",
          hasQuery &&
            (count ? "bg-brand-soft text-brand-strong" : "bg-warning-soft text-warning-strong")
        )}
      >
        {hasQuery && (count ? uiText("{0} / {1}", [index + 1, count]) : uiText("无匹配"))}
      </span>
      <Button
        type="button"
        variant="ghost"
        size="icon"
        className="size-8"
        disabled={!count}
        aria-label={uiText("上一个匹配项")}
        title={uiText("上一个匹配项 (Shift + Enter)")}
        onClick={() => onAdvance(-1)}
      >
        <ChevronUp aria-hidden="true" />
      </Button>
      <Button
        type="button"
        variant="ghost"
        size="icon"
        className="size-8"
        disabled={!count}
        aria-label={uiText("下一个匹配项")}
        title={uiText("下一个匹配项 (Enter)")}
        onClick={() => onAdvance(1)}
      >
        <ChevronDown aria-hidden="true" />
      </Button>
    </div>
  )
}
