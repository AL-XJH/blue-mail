import * as React from "react"
import { RotateCcw, Search, SlidersHorizontal, TriangleAlert, X } from "lucide-react"
import { ActionLabel } from "@/components/action-label"
import { mailReaderActionClassName } from "@/lib/mail-reader-styles"
import { Button } from "@/components/ui/button"
import { Dialog, DialogContent, DialogHeader, DialogTitle } from "@/components/ui/dialog"
import { Input } from "@/components/ui/input"
import { Label } from "@/components/ui/label"
import { uiText } from "@/lib/language"
import {
  buildMailSearchQuery,
  parseMailSearchDraft,
  type MailSearchDraft,
} from "@/lib/mail-list-search"
import { MAX_SEARCH_QUERY_LENGTH } from "@/lib/mail-pagination"
import { cn } from "@/lib/utils"

const fields: [keyof MailSearchDraft, string, string?][] = [
  ["keywords", "关键词与其他条件", "例如 项目 is:unread -subject:通知"],
  ["from", "发件人", "姓名或地址"],
  ["to", "收件人", "包括抄送和密送"],
  ["participant", "往来联系人", "发件人或收件人"],
  ["label", "标签", "完整标签名"],
  ["subject", "主题包含"],
  ["body", "正文包含"],
  ["filename", "附件名包含"],
  ["filetype", "附件扩展名", "如 pdf 或 tar.gz"],
  ["start", "开始日期（含，UTC）"],
  ["end", "结束日期（含，UTC）"],
]

export function MailListAdvancedSearch({
  initial,
  filterLabel,
  onApply,
  onClose,
  returnFocus,
}: {
  initial: string
  filterLabel: string
  onApply: (query: string) => void
  onClose: () => void
  returnFocus: React.RefObject<HTMLInputElement | null>
}) {
  const [source] = React.useState(() => ({
    query: initial,
    draft: parseMailSearchDraft(initial),
  }))
  const [draft, setDraft] = React.useState(source.draft)
  const built = buildMailSearchQuery(draft)
  const unchanged = fields.every(([field]) => draft[field] === source.draft[field])
  const result = unchanged && !("error" in built) ? { query: source.query } : built
  const id = React.useId()
  const composing = React.useRef(false)
  return (
    <Dialog
      open
      onOpenChange={(open) => {
        if (!open) onClose()
      }}
    >
      <DialogContent
        aria-describedby={undefined}
        className="flex w-[calc(100%-1.5rem)] max-w-xl flex-col gap-3 overflow-hidden bg-card p-4 sm:p-5"
        onCloseAutoFocus={(event) => {
          event.preventDefault()
          returnFocus.current?.focus({ preventScroll: true })
        }}
        onEscapeKeyDown={(event) => {
          if (composing.current || event.isComposing || event.keyCode === 229)
            event.preventDefault()
        }}
      >
        <DialogHeader className="shrink-0">
          <DialogTitle className="flex flex-wrap items-center gap-2 pr-6 text-base sm:text-lg">
            <SlidersHorizontal className="size-4 text-brand-strong" aria-hidden />
            {uiText("高级搜索")}
            <span className="rounded-md border border-brand/20 bg-brand-soft px-2 py-1 text-xs font-medium tracking-normal text-brand-strong">
              {filterLabel}
            </span>
          </DialogTitle>
        </DialogHeader>
        <form
          autoComplete="off"
          className="flex min-h-0 min-w-0 flex-col gap-3"
          onCompositionStart={() => {
            composing.current = true
          }}
          onCompositionEnd={() => {
            composing.current = false
          }}
          onSubmit={(event) => {
            event.preventDefault()
            if (composing.current || "error" in result) return
            onApply(result.query)
            onClose()
          }}
        >
          <div className="-mx-1 grid min-h-0 grid-cols-1 gap-3 overflow-y-auto overscroll-contain p-1 sm:grid-cols-2 sm:gap-x-4">
            {fields.map(([key, label, placeholder]) => {
              const date = key === "start" || key === "end"
              const invalid = "error" in result && result.field === key
              return (
                <div key={key} className={key === "keywords" ? "min-w-0 sm:col-span-2" : "min-w-0"}>
                  <Label
                    className={cn(
                      "mb-1.5 block text-[13px] leading-4",
                      draft[key] && !invalid && "text-brand-strong"
                    )}
                    htmlFor={id + key}
                  >
                    {uiText(label)}
                  </Label>
                  <Input
                    id={id + key}
                    name={key}
                    type={date ? "date" : "text"}
                    className={cn(
                      "min-w-0 bg-muted/40 shadow-none hover:border-brand/40 focus-visible:border-brand focus-visible:bg-card aria-invalid:border-destructive aria-invalid:ring-destructive/20",
                      draft[key] && !invalid && "border-brand/35 bg-brand-soft/40",
                      date && "tabular-nums"
                    )}
                    aria-invalid={invalid}
                    aria-describedby={invalid ? id + "error" : undefined}
                    placeholder={placeholder && uiText(placeholder)}
                    value={draft[key]}
                    onChange={(event) => setDraft({ ...draft, [key]: event.target.value })}
                  />
                </div>
              )
            })}
          </div>
          {"error" in result ? (
            <p
              role="alert"
              id={id + "error"}
              className="flex shrink-0 items-start gap-2 rounded-lg border border-destructive/25 bg-destructive/5 px-2.5 py-2 text-xs leading-5 text-destructive"
            >
              <TriangleAlert className="mt-0.5 size-4 shrink-0" aria-hidden />
              {uiText(result.error)}
            </p>
          ) : (
            <div className="flex min-w-0 shrink-0 items-center gap-2 rounded-lg border border-border/70 bg-muted/60 px-2.5 py-2 text-xs leading-5 text-muted-foreground">
              <Search className="size-4 shrink-0 text-brand-strong" aria-hidden />
              <span
                className={cn("min-w-0 flex-1 truncate", result.query && "text-foreground")}
                title={result.query}
              >
                {result.query || uiText("不限制搜索词")}
              </span>
              <span className="shrink-0 border-l pl-2 tabular-nums">
                {result.query.length}/{MAX_SEARCH_QUERY_LENGTH}
              </span>
            </div>
          )}
          <div className="flex min-w-0 shrink-0 flex-wrap justify-end gap-2">
            <Button
              type="button"
              variant="ghost"
              className={cn("mr-auto min-w-0 max-w-full px-2", mailReaderActionClassName)}
              onClick={() => setDraft(parseMailSearchDraft(""))}
            >
              <ActionLabel icon={RotateCcw}>{uiText("重置")}</ActionLabel>
            </Button>
            <Button
              type="button"
              variant="outline"
              className={cn("min-w-0 max-w-full", mailReaderActionClassName)}
              onClick={onClose}
            >
              <ActionLabel icon={X}>{uiText("取消")}</ActionLabel>
            </Button>
            <Button type="submit" className="min-w-0 max-w-full" disabled={"error" in result}>
              <ActionLabel icon={Search}>{uiText("搜索")}</ActionLabel>
            </Button>
          </div>
        </form>
      </DialogContent>
    </Dialog>
  )
}
