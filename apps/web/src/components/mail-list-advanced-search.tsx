import * as React from "react"
import { RotateCcw, Search, TriangleAlert } from "lucide-react"
import { Button } from "@/components/ui/button"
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
  ["cc", "抄送", "仅搜索抄送地址"],
  ["bcc", "密送", "仅搜索密送地址"],
  ["participant", "往来联系人", "发件人或收件人"],
  ["label", "标签", "完整标签名"],
  ["subject", "主题包含"],
  ["body", "正文包含"],
  ["filename", "附件名包含"],
  ["filetype", "附件扩展名", "如 pdf 或 tar.gz"],
  ["start", "开始日期（含，UTC）"],
  ["end", "结束日期（含，UTC）"],
  ["larger", "邮件大于", "如 512 KB"],
  ["smaller", "邮件小于", "如 10 MB"],
  ["attachment-larger", "有附件大于", "如 1 MB"],
  ["attachment-smaller", "有附件小于", "如 5 MB"],
]

export default function AdvancedSearchForm({
  initial,
  composing,
  onApply,
  onClose,
}: {
  initial: string
  composing: React.RefObject<boolean>
  onApply: (query: string) => void
  onClose: () => void
}) {
  const [draft, setDraft] = React.useState(() => parseMailSearchDraft(initial))
  const result = buildMailSearchQuery(draft)
  const id = React.useId()
  return (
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
      <div className="-mx-1 grid min-h-0 auto-rows-max grid-cols-1 gap-3 overflow-y-auto overscroll-contain p-1 sm:grid-cols-2 sm:gap-x-4">
        {fields.map(([key, label, placeholder]) => {
          const date = key === "start" || key === "end"
          const invalid = "error" in result && result.field === key
          return (
            <div
              key={key}
              className={cn("min-w-0", key === "keywords" && "relative sm:col-span-2")}
            >
              <Label
                className={cn(
                  "mb-1.5 block text-[13px] leading-4",
                  invalid && "text-destructive dark:[--destructive:346_78%_76%]",
                  draft[key] && !invalid && "text-brand-strong"
                )}
                htmlFor={id + key}
              >
                {uiText(label)}
              </Label>
              {key === "keywords" && (
                <Search
                  aria-hidden
                  className="pointer-events-none absolute bottom-2.5 left-3 size-4 text-muted-foreground"
                />
              )}
              <Input
                id={id + key}
                autoFocus={key === "keywords"}
                name={key}
                type={date ? "date" : "text"}
                className={cn(
                  "min-w-0 bg-muted/40 shadow-none hover:border-brand/40 focus-visible:border-brand focus-visible:bg-card aria-invalid:border-destructive aria-invalid:ring-destructive/20 dark:[--destructive:346_78%_76%]",
                  draft[key] && !invalid && "border-brand/35 bg-brand-soft/40",
                  key === "keywords" && "pl-9",
                  date && "tabular-nums"
                )}
                aria-invalid={invalid}
                aria-describedby={
                  invalid ? id + "error" : key.startsWith("attachment-") ? id + "sizes" : undefined
                }
                placeholder={placeholder && uiText(placeholder)}
                value={draft[key]}
                onChange={(event) => setDraft({ ...draft, [key]: event.target.value })}
              />
            </div>
          )
        })}
        <p id={id + "sizes"} className="text-xs leading-5 text-muted-foreground sm:col-span-2">
          {uiText("未填单位时按字节计算。两个附件条件可以由不同附件分别满足。")}
        </p>
      </div>
      {"error" in result ? (
        <div
          role="alert"
          className="flex shrink-0 items-start gap-2 rounded-lg border border-destructive/25 bg-destructive/5 px-2.5 py-2 text-xs leading-5 text-destructive dark:[--destructive:346_78%_76%]"
        >
          <TriangleAlert className="mt-0.5 size-4 shrink-0" aria-hidden />
          <span id={id + "error"} className="min-w-0 flex-1">
            {uiText(result.error)}
          </span>
          <button
            type="button"
            className="shrink-0 rounded-sm font-medium underline underline-offset-2 focus-visible:outline-2"
            onClick={(event) => {
              const field = event.currentTarget.form?.elements.namedItem(result.field)
              if (!(field instanceof HTMLInputElement)) return
              field.focus({ preventScroll: true })
              field.scrollIntoView({ block: "center", inline: "nearest" })
            }}
          >
            {uiText("定位条件")}
          </button>
        </div>
      ) : (
        <div
          className={cn(
            "flex min-w-0 shrink-0 items-center gap-2 rounded-lg border border-border/70 bg-muted/60 px-2.5 py-2 text-xs leading-5 text-muted-foreground transition-colors",
            result.query && "border-brand/20 bg-brand-soft/60"
          )}
        >
          <Search className="size-4 shrink-0 text-brand-strong" aria-hidden />
          <span
            className={cn("min-w-0 flex-1 truncate", result.query && "text-foreground")}
            title={result.query}
          >
            {result.query || uiText("不限制搜索词")}
          </span>
          <span className="shrink-0 border-l border-current/25 pl-2 tabular-nums">
            {result.query.length}/{MAX_SEARCH_QUERY_LENGTH}
          </span>
        </div>
      )}
      <div className="flex shrink-0 flex-wrap justify-end gap-2 max-sm:[&>button]:px-2">
        <Button
          type="button"
          variant="ghost"
          className="mr-auto gap-1.5 px-2 text-muted-foreground hover:text-foreground [&_svg]:size-3.5"
          onClick={() => setDraft(parseMailSearchDraft(""))}
        >
          <RotateCcw aria-hidden />
          {uiText("重置")}
        </Button>
        <Button type="button" variant="outline" onClick={onClose}>
          {uiText("取消")}
        </Button>
        <Button type="submit" disabled={"error" in result}>
          <Search />
          {uiText("搜索")}
        </Button>
      </div>
    </form>
  )
}
