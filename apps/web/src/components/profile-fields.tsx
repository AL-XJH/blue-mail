import { type UiText, uiText, useLanguage as useUiLanguage } from "@/lib/language"
import * as React from "react"
import { ChevronLeft, ChevronRight, Inbox, RotateCcw, X } from "lucide-react"
import type { Mailbox } from "@/lib/api"
import { cn } from "@/lib/utils"
import { ActionLabel } from "@/components/action-label"
import { Button } from "@/components/ui/button"
import { Label } from "@/components/ui/label"
import { DirectorySelect } from "@/components/ui/directory-select"

export const profileActionIconClassName =
  "[&>svg]:text-icon-muted [&>svg]:transition-colors hover:[&>svg]:text-icon-hover focus-visible:[&>svg]:text-icon-hover aria-pressed:[&>svg]:text-icon-selected"

export type PendingConfirm = {
  title: UiText
  description?: UiText
  confirmText: string
  destructive?: boolean
  onConfirm: () => void
}

export function MailboxSelect({
  id,
  disabled,
  value,
  mailboxes,
  onChange,
}: {
  id?: string
  disabled?: boolean
  value: string
  mailboxes: Mailbox[]
  onChange: (value: string) => void
}) {
  useUiLanguage()

  const options = React.useMemo(
    () => [{ id: "all", address: uiText("全部邮箱") }, ...mailboxes],
    [mailboxes]
  )
  return (
    <DirectorySelect
      id={id}
      value={value}
      onValueChange={onChange}
      disabled={disabled}
      items={options}
      itemLabel={(item) => item.address}
    />
  )
}
export function Field({ label, children }: { label: string; children: React.ReactNode }) {
  useUiLanguage()
  const generatedId = React.useId()
  // 把 id 注入唯一的子输入框，让 <Label htmlFor> 建立可访问名称；子元素自带 id 时沿用。
  const child = React.isValidElement<{ id?: string }>(children) ? children : null
  const id = child?.props.id || generatedId

  return (
    <div className="space-y-2">
      <Label htmlFor={child ? id : undefined}>{uiText(label)}</Label>
      {child ? React.cloneElement(child, { id }) : children}
    </div>
  )
}

export function ProfileRetryAlert({
  children,
  className,
  retryLabel = uiText("重试"),
  "aria-busy": busy,
  disabled,
  onRetry,
}: {
  children: React.ReactNode
  className?: string
  retryLabel?: string
  "aria-busy"?: boolean
  disabled?: boolean
  onRetry: () => void
}) {
  return (
    <div
      role="alert"
      className={cn(
        "flex flex-wrap items-center justify-between gap-2 text-sm wrap-anywhere",
        className
      )}
    >
      {children}
      <Button
        type="button"
        variant="outline"
        size="sm"
        className={cn("min-w-0 max-w-full", profileActionIconClassName)}
        aria-busy={busy}
        disabled={disabled}
        onClick={onRetry}
      >
        <ActionLabel icon={RotateCcw} pendingText={busy ? retryLabel : undefined}>
          {retryLabel}
        </ActionLabel>
      </Button>
    </div>
  )
}

export function ProfileClearFiltersButton({
  children,
  size = "sm",
  disabled,
  onClick,
}: {
  children: string
  size?: "sm" | "default"
  disabled?: boolean
  onClick: () => void
}) {
  return (
    <Button
      type="button"
      variant="outline"
      size={size}
      className={cn("min-w-0 max-w-full", profileActionIconClassName)}
      disabled={disabled}
      onClick={onClick}
    >
      <X aria-hidden="true" />
      <span className="truncate">{children}</span>
    </Button>
  )
}

// 外层 @container 取卡片实际可用宽度。窄栏将页码排在上方，翻页按钮使用 32px 图标档。
export function ProfilePageControls({
  page,
  pages,
  onPageChange,
}: {
  page: number
  pages: number
  onPageChange: (page: number) => void
}) {
  const navigationButtonClassName = cn(
    "min-w-0 max-w-full @max-[14rem]:size-8 @max-[14rem]:p-0 @max-[14rem]:[&>span]:hidden",
    profileActionIconClassName
  )
  return (
    <div className="flex min-w-0 max-w-full flex-wrap items-center justify-between gap-2 @min-[14rem]:flex-nowrap">
      <Button
        type="button"
        size="sm"
        variant="outline"
        className={navigationButtonClassName}
        aria-label={uiText("上一页")}
        title={uiText("上一页")}
        disabled={page === 1}
        onClick={() => onPageChange(page - 1)}
      >
        <ActionLabel icon={ChevronLeft}>{uiText("上一页")}</ActionLabel>
      </Button>
      <span
        role="status"
        className="min-w-0 max-w-full text-center text-xs wrap-anywhere tabular-nums text-muted-foreground @max-[14rem]:order-first @max-[14rem]:w-full"
      >
        {uiText("第 {0}/{1} 页", [page, pages])}
      </span>
      <Button
        type="button"
        size="sm"
        variant="outline"
        className={navigationButtonClassName}
        aria-label={uiText("下一页")}
        title={uiText("下一页")}
        disabled={page === pages}
        onClick={() => onPageChange(page + 1)}
      >
        <ActionLabel icon={ChevronRight}>{uiText("下一页")}</ActionLabel>
      </Button>
    </div>
  )
}

export function EmptyState({ text }: { text: string }) {
  useUiLanguage()

  return (
    <div className="flex flex-col items-center gap-3 rounded-lg border border-dashed border-border bg-muted/20 px-4 py-7 text-center text-sm leading-6 text-muted-foreground">
      <span
        aria-hidden="true"
        className="grid size-10 place-items-center rounded-lg border border-border/80 bg-card shadow-[var(--control-shadow)]"
      >
        <Inbox className="size-5" />
      </span>
      <span className="max-w-sm text-pretty wrap-anywhere">{uiText(text)}</span>
    </div>
  )
}
