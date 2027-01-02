import * as React from "react"
import {
  ChevronLeft,
  ChevronRight,
  ChevronsLeft,
  ChevronsRight,
  CircleAlert,
  CornerDownRight,
} from "lucide-react"
import { ActionLabel } from "@/components/action-label"
import { Button } from "@/components/ui/button"
import { Input } from "@/components/ui/input"
import { uiText } from "@/lib/language"
import { cn } from "@/lib/utils"

const paginationActionClassName =
  "[&>svg]:text-icon-muted [&>svg]:transition-colors hover:[&>svg]:text-icon-hover focus-visible:[&>svg]:text-icon-hover"

const navigationButtonClassName = cn(
  "min-w-0 max-w-full flex-1 @max-[14rem]/pagination:size-8 @max-[14rem]/pagination:flex-none @max-[14rem]/pagination:p-0 @max-[14rem]/pagination:[&>span]:hidden",
  paginationActionClassName
)

export const PaginationBar = React.memo(function PaginationBar({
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
  const [edit, setEdit] = React.useState<{ page: number; text: string }>()
  const errorId = React.useId()
  // 轮询时总数变化只重新校验目标页，不覆盖正在输入的页码。
  const canJump = totalPages > 2
  // 未编辑时直接显示当前页，翻页无需先提交旧值再用 effect 修正。保留输入框焦点。
  if (edit && (edit.page !== page || !canJump)) setEdit(undefined)
  const draft = edit?.text ?? String(page)
  if (totalPages <= 1) return null

  const digits = draft.trim().replace(/[０-９]/g, (digit) => String(digit.charCodeAt(0) - 0xff10))
  const target = Number(digits)
  const valid = /^\d+$/.test(digits) && target >= 1 && target <= totalPages
  function jump() {
    if (!valid) return
    setEdit(target === page ? undefined : { page, text: String(target) })
    if (target !== page) onPageChange(target)
  }
  return (
    <div className="@container/pagination flex min-w-0 flex-wrap items-start gap-x-5 gap-y-2.5 border-t border-border pt-3 text-xs text-muted-foreground">
      <span
        role="status"
        className="min-w-0 max-w-full py-2 leading-4 font-medium tabular-nums wrap-anywhere"
      >
        {uiText("共 {0} 条，第 {1}/{2} 页", [totalItems, page, totalPages])}
      </span>
      <div className="ml-auto flex min-w-0 max-w-full flex-wrap items-start gap-x-4 gap-y-2.5">
        <div className="flex min-w-0 max-w-full flex-wrap items-center gap-1">
          {canJump && (
            <Button
              type="button"
              variant="outline"
              size="icon"
              className={cn("size-8", paginationActionClassName)}
              aria-label={uiText("第一页")}
              title={uiText("第一页")}
              disabled={page <= 1}
              onClick={() => onPageChange(1)}
            >
              <ChevronsLeft aria-hidden="true" />
            </Button>
          )}
          <Button
            type="button"
            variant="outline"
            size="sm"
            className={navigationButtonClassName}
            aria-label={uiText("上一页")}
            title={uiText("上一页")}
            disabled={page <= 1}
            onClick={() => onPageChange(page - 1)}
          >
            <ActionLabel icon={ChevronLeft}>{uiText("上一页")}</ActionLabel>
          </Button>
          <Button
            type="button"
            variant="outline"
            size="sm"
            className={navigationButtonClassName}
            aria-label={uiText("下一页")}
            title={uiText("下一页")}
            disabled={page >= totalPages}
            onClick={() => onPageChange(page + 1)}
          >
            <ActionLabel icon={ChevronRight}>{uiText("下一页")}</ActionLabel>
          </Button>
          {canJump && (
            <Button
              type="button"
              variant="outline"
              size="icon"
              className={cn("size-8", paginationActionClassName)}
              aria-label={uiText("最后一页")}
              title={uiText("最后一页")}
              disabled={page >= totalPages}
              onClick={() => onPageChange(totalPages)}
            >
              <ChevronsRight aria-hidden="true" />
            </Button>
          )}
        </div>
        {canJump && (
          <div className="grid w-44 min-w-0 max-w-full gap-2">
            <div className="flex min-w-0 items-center gap-1">
              <Input
                data-pagination-jump
                className="h-8 min-w-0 flex-1 px-2 text-center tabular-nums text-foreground"
                inputMode="numeric"
                enterKeyHint="go"
                autoComplete="off"
                aria-label={uiText("跳转页码")}
                aria-invalid={!valid}
                aria-describedby={!valid ? errorId : undefined}
                value={draft}
                onFocus={(event) => event.currentTarget.select()}
                onChange={(event) => setEdit({ page, text: event.target.value })}
                onKeyDown={(event) => {
                  // 部分输入法的候选确认键只报告 keyCode 229。
                  if (event.nativeEvent.isComposing || event.nativeEvent.keyCode === 229) return
                  if (event.key !== "Enter" && event.key !== "Escape") return
                  event.preventDefault()
                  event.stopPropagation()
                  if (event.key === "Enter") jump()
                  else setEdit(undefined)
                  event.currentTarget.select()
                }}
              />
              <Button
                type="button"
                variant="outline"
                size="sm"
                className={cn("min-w-0 max-w-1/2 shrink-0", paginationActionClassName)}
                title={uiText("跳转")}
                disabled={!valid || target === page}
                onClick={jump}
              >
                <ActionLabel icon={CornerDownRight}>{uiText("跳转")}</ActionLabel>
              </Button>
            </div>
            {!valid && (
              <span
                id={errorId}
                role="status"
                className="flex items-start gap-1.5 text-destructive"
              >
                <CircleAlert aria-hidden="true" className="mt-0.5 size-3 shrink-0" />
                <span className="wrap-anywhere">
                  {uiText("请输入 1 到 {0} 之间的整数", [String(totalPages)])}
                </span>
              </span>
            )}
          </div>
        )}
      </div>
    </div>
  )
})
