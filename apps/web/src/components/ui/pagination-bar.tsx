import * as React from "react"
import { Button } from "@/components/ui/button"
import { Input } from "@/components/ui/input"
import { uiText } from "@/lib/language"

export function PaginationBar({
  page,
  totalPages,
  totalItems,
  onPageChange,
}: {
  page: number
  totalPages: number
  totalItems: number
  onPageChange: (page: number) => void
}) {
  const [draft, setDraft] = React.useState(String(page))
  const errorId = React.useId()
  React.useEffect(() => setDraft(String(page)), [page, totalPages, totalItems])
  if (totalPages <= 1) return null

  const target = Number(draft)
  const valid = /^\d+$/.test(draft) && target >= 1 && target <= totalPages
  function jump() {
    if (!valid) return
    setDraft(String(target))
    if (target !== page) onPageChange(target)
  }
  return (
    <div className="flex flex-wrap items-center justify-between gap-3 pt-1 text-xs text-muted-foreground">
      <span role="status" className="tabular-nums">
        {uiText("共 {0} 条，第 {1}/{2} 页", [totalItems, page, totalPages])}
      </span>
      <div className="flex flex-wrap items-center gap-2">
        <div className="flex items-center gap-2">
          <Button
            type="button"
            variant="outline"
            size="sm"
            disabled={page <= 1}
            onClick={() => onPageChange(page - 1)}
          >
            {uiText("上一页")}
          </Button>
          <Button
            type="button"
            variant="outline"
            size="sm"
            disabled={page >= totalPages}
            onClick={() => onPageChange(page + 1)}
          >
            {uiText("下一页")}
          </Button>
        </div>
        {totalPages > 2 && (
          <div className="flex items-center gap-2">
            <Input
              className="h-8 w-16 px-2 text-center tabular-nums text-foreground"
              inputMode="numeric"
              enterKeyHint="go"
              autoComplete="off"
              aria-label={uiText("跳转页码")}
              aria-invalid={!valid}
              aria-describedby={!valid ? errorId : undefined}
              value={draft}
              onFocus={(event) => event.currentTarget.select()}
              onChange={(event) => setDraft(event.target.value)}
              onKeyDown={(event) => {
                if (event.nativeEvent.isComposing) return
                if (event.key !== "Enter" && event.key !== "Escape") return
                event.preventDefault()
                event.stopPropagation()
                if (event.key === "Enter") jump()
                else setDraft(String(page))
                event.currentTarget.select()
              }}
            />
            <Button
              type="button"
              variant="outline"
              size="sm"
              disabled={!valid || target === page}
              onClick={jump}
            >
              {uiText("跳转")}
            </Button>
          </div>
        )}
      </div>
      {totalPages > 2 && !valid && (
        <span id={errorId} role="status" className="w-full text-destructive">
          {uiText("请输入 1 到 {0} 之间的整数", [String(totalPages)])}
        </span>
      )}
    </div>
  )
}
