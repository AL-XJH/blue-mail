import * as React from "react"
import { CircleAlert, Search, SearchX } from "lucide-react"
import { Button } from "@/components/ui/button"
import { Input } from "@/components/ui/input"
import { uiText, useLanguage as useUiLanguage } from "@/lib/language"
import { cn } from "@/lib/utils"
import {
  filterReviewedRecipients,
  reviewRecipients,
  type RecipientRange,
  type ReviewedRecipient,
} from "@/lib/compose-recipients"

const recipientLabels = { to: "收件人", cc: "抄送", bcc: "密送" }

export type ReviewProps = {
  to: string
  cc: string
  bcc: string
  invalid: number
  duplicates: number
  setOpen: (open: boolean) => void
  onLocate: (range: RecipientRange) => void
  onMove: (item: ReviewedRecipient, target: RecipientRange["name"]) => void
  onRemove: (item: ReviewedRecipient) => void
}

export default function RecipientReviewPanel({
  to,
  cc,
  bcc,
  invalid,
  duplicates,
  setOpen,
  onLocate,
  onMove,
  onRemove,
}: ReviewProps) {
  const [moving, setMoving] = React.useState<ReviewedRecipient>()
  const [limit, setLimit] = React.useState(50)
  const [query, setQuery] = React.useState("")
  const [duplicatesOnly, setDuplicatesOnly] = React.useState(false)
  const searchRef = React.useRef<HTMLInputElement>(null)
  const resultsRef = React.useRef<HTMLDivElement>(null)
  // 筛选时回到顶部，保留仍可见的行和按钮。展开更多时保持滚动位置。
  React.useLayoutEffect(() => {
    if (resultsRef.current) resultsRef.current.scrollTop = 0
  }, [query, duplicatesOnly])
  function updateFilter(text: string, repeated: boolean) {
    setQuery(text)
    setDuplicatesOnly(repeated)
    setMoving(undefined)
    setLimit(50)
  }
  // 优先显示需核对的项，原输入和实际投递顺序不变。
  const items = React.useMemo(() => {
    const rows = reviewRecipients({ to, cc, bcc })
    return rows.sort(
      (a, b) => Number(a.valid) - Number(b.valid) || Number(b.duplicate) - Number(a.duplicate)
    )
  }, [to, cc, bcc])
  const visible = React.useMemo(
    () => filterReviewedRecipients(items, query, duplicatesOnly),
    [items, query, duplicatesOnly]
  )
  return (
    <>
      {(items.length >= 6 || duplicates > 0 || query || duplicatesOnly) && (
        <div className="flex flex-wrap items-center gap-2 py-1.5">
          <div className="relative min-w-0 flex-1 basis-full sm:basis-44">
            <Search
              aria-hidden="true"
              className="pointer-events-none absolute top-1/2 left-2.5 size-4 -translate-y-1/2 text-muted-foreground"
            />
            <Input
              ref={searchRef}
              className="h-8 min-w-0 bg-card pl-8 shadow-none placeholder:text-sm focus-visible:border-brand/70"
              role="searchbox"
              aria-label={uiText("筛选收件人姓名或邮箱")}
              placeholder={uiText("筛选姓名或邮箱")}
              autoComplete="off"
              spellCheck={false}
              maxLength={256}
              data-recipient-filter={query || duplicatesOnly ? "active" : "idle"}
              value={query}
              onChange={(event) => updateFilter(event.target.value, duplicatesOnly)}
              onKeyDown={(event) => {
                if (event.nativeEvent.isComposing || event.nativeEvent.keyCode === 229) return
                if (event.key === "Enter") event.preventDefault()
                if (event.key === "Escape" && (query || duplicatesOnly)) {
                  event.preventDefault()
                  event.stopPropagation()
                  updateFilter("", false)
                }
              }}
            />
          </div>
          {(duplicates > 0 || duplicatesOnly) && (
            <Button
              type="button"
              size="sm"
              className="px-2 aria-pressed:border-brand/40 aria-pressed:bg-brand-soft aria-pressed:text-brand-strong aria-pressed:hover:bg-brand-soft"
              variant={duplicatesOnly ? "secondary" : "outline"}
              aria-pressed={duplicatesOnly}
              onClick={() => updateFilter(query, !duplicatesOnly)}
            >
              {uiText("只看重复")}
            </Button>
          )}
          <span
            role="status"
            className={cn(
              "inline-flex min-h-6 items-center gap-1 rounded-md px-1.5 font-medium tabular-nums",
              !visible.length
                ? "bg-warning-soft text-warning-strong"
                : query || duplicatesOnly
                  ? "bg-brand-soft text-brand-strong"
                  : "text-muted-foreground"
            )}
          >
            {!visible.length && <SearchX aria-hidden="true" className="size-4" />}
            {visible.length
              ? uiText("{0} / {1} 项", [visible.length, items.length])
              : uiText("无匹配")}
          </span>
          {(query || duplicatesOnly) && (
            <Button
              type="button"
              size="sm"
              variant="ghost"
              className="ml-auto h-8 px-2 text-brand-strong"
              onClick={() => {
                updateFilter("", false)
                searchRef.current?.focus()
              }}
            >
              {uiText("清除筛选")}
            </Button>
          )}
        </div>
      )}
      {visible.length > 0 && (
        <div
          ref={resultsRef}
          className="@container my-1 max-h-56 divide-y divide-border/80 overflow-y-auto overscroll-contain rounded-xl border bg-card px-1.5 shadow-[var(--control-shadow)]"
        >
          <p className="px-1.5 py-1.5 leading-5 text-muted-foreground">
            {uiText(
              invalid ? "点击地址可定位并编辑，修正格式后可移动地址" : "点击地址可定位并编辑"
            )}
          </p>
          {visible.slice(0, limit).map((item) => (
            <RecipientReviewRow
              key={item.range.name + item.range.start}
              item={item}
              moving={moving === item}
              canMove={!invalid}
              setMoving={setMoving}
              setOpen={setOpen}
              onLocate={onLocate}
              onMove={onMove}
              onRemove={onRemove}
            />
          ))}
          {visible.length > limit && (
            <Button
              type="button"
              variant="link"
              size="sm"
              className="w-full text-brand-strong focus-visible:ring-inset"
              onClick={() => setLimit(limit + 50)}
            >
              {uiText("显示更多（剩余 {0} 项）", [visible.length - limit])}
            </Button>
          )}
        </div>
      )}
    </>
  )
}
const RecipientReviewRow = React.memo(function RecipientReviewRow({
  item,
  moving,
  canMove,
  setMoving,
  setOpen,
  onLocate,
  onMove,
  onRemove,
}: Pick<ReviewProps, "onLocate" | "onMove" | "onRemove"> & {
  item: ReviewedRecipient
  moving: boolean
  canMove: boolean
  setMoving: (item?: ReviewedRecipient) => void
  setOpen: (open: boolean) => void
}) {
  useUiLanguage()
  const { address, range, valid, duplicate } = item
  const copies = item.group?.count ?? 0
  return (
    <div>
      <div className="flex items-center gap-1 py-1">
        <Button
          type="button"
          variant="ghost"
          size="sm"
          className="h-auto min-h-8 min-w-0 flex-1 flex-wrap justify-start gap-x-1.5 gap-y-1 px-1 py-1 text-left text-xs font-normal hover:bg-brand-soft/60 focus-visible:bg-brand-soft @md:flex-nowrap @md:gap-2"
          onClick={() => {
            setOpen(false)
            setMoving(undefined)
            onLocate(range)
          }}
        >
          <span className="shrink-0 rounded-md bg-muted px-1.5 py-0.5 text-center font-medium text-muted-foreground @md:min-w-12">
            {uiText(recipientLabels[range.name])}
          </span>
          <bdi className="order-last min-w-0 basis-full text-[13px] leading-5 whitespace-normal [overflow-wrap:anywhere] @md:order-none @md:flex-1 @md:text-sm">
            {address}
          </bdi>
          {!valid && (
            <span className="shrink-0 rounded-md bg-destructive/10 px-1.5 py-0.5 font-medium text-destructive dark:text-rose-300">
              {uiText("格式不完整")}
            </span>
          )}
          {duplicate && (
            <span className="shrink-0 rounded-md bg-warning-soft px-1.5 py-0.5 font-medium text-warning-strong">
              {uiText("重复")}
            </span>
          )}
        </Button>
        {canMove && (
          <Button
            type="button"
            variant="link"
            size="sm"
            className="min-h-9 shrink-0 px-1.5 text-brand-strong aria-expanded:bg-brand-soft @md:px-2.5"
            aria-expanded={moving}
            aria-label={uiText("移动{0}中的 {1}", [uiText(recipientLabels[range.name]), address])}
            onClick={() => setMoving(moving ? undefined : item)}
          >
            {uiText(moving ? "取消" : "移动")}
          </Button>
        )}
        <Button
          type="button"
          variant="ghost"
          size="sm"
          className="min-h-9 shrink-0 px-1.5 text-muted-foreground hover:bg-destructive/10 hover:text-destructive focus-visible:bg-destructive/10 focus-visible:text-destructive @md:px-2.5 dark:hover:text-rose-300 dark:focus-visible:text-rose-300"
          aria-label={uiText("从{0}移除 {1}", [uiText(recipientLabels[range.name]), address])}
          onClick={() => {
            setMoving(undefined)
            onRemove(item)
          }}
        >
          {uiText("移除")}
        </Button>
      </div>
      {moving && (
        <div className="mb-1.5 flex flex-wrap gap-1.5 rounded-lg border border-brand/20 bg-brand-soft/40 p-2 leading-5 [&>p]:basis-full">
          {copies > 1 && <p>{uiText("同一邮箱的 {0} 项会合并为选中的地址。", [copies])}</p>}
          {range.name === "bcc" && (
            <p className="flex gap-1.5 rounded-md bg-warning-soft px-2 py-1.5 text-warning-strong">
              <CircleAlert aria-hidden="true" className="mt-0.5 size-4 shrink-0" />
              {uiText("移出密送后，普通群发时其他收件人可见此地址。")}
            </p>
          )}
          {(["to", "cc", "bcc"] as const).map(
            (target) =>
              target !== range.name && (
                <Button
                  key={target}
                  type="button"
                  variant="outline"
                  size="sm"
                  className="flex-1 border-brand/20 px-2 text-brand-strong hover:text-brand-strong @md:flex-none"
                  onClick={() => {
                    setMoving(undefined)
                    setOpen(false)
                    onMove(item, target)
                  }}
                >
                  {uiText("移至{0}", [uiText(recipientLabels[target])])}
                </Button>
              )
          )}
        </div>
      )}
    </div>
  )
})
