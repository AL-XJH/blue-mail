import { CircleAlert, Inbox, LoaderCircle, RotateCcw } from "lucide-react"
import { cn } from "@/lib/utils"
import { ActionLabel } from "@/components/action-label"
import { Button } from "@/components/ui/button"
import { Skeleton } from "@/components/ui/skeleton"
import { uiText, useLanguage as useUiLanguage } from "@/lib/language"
import * as React from "react"

export const adminActionIconClassName =
  "[&>svg]:text-icon-muted [&>svg]:transition-colors hover:[&>svg]:text-icon-hover focus-visible:[&>svg]:text-icon-hover"

export const adminDetailButtonClass =
  "max-w-full justify-start px-0 align-middle underline hover:decoration-2 focus-visible:decoration-2"

export const adminActionAlertClass =
  "flex flex-wrap items-center gap-2 text-sm wrap-anywhere text-destructive"

type RetryAction = {
  "aria-busy"?: boolean
  disabled?: boolean
  onClick: () => void
}

export function AdminRetryButton({
  children,
  "aria-busy": busy,
  ...action
}: RetryAction & { children?: string }) {
  const label = children ?? uiText("重试")
  return (
    <Button
      type="button"
      variant="outline"
      size="sm"
      className={cn("min-w-0 max-w-full", adminActionIconClassName)}
      aria-busy={busy}
      {...action}
    >
      <ActionLabel icon={RotateCcw} pendingText={busy ? label : undefined}>
        {label}
      </ActionLabel>
    </Button>
  )
}

export function AdminRetryAlert({ children, ...action }: RetryAction & { children: string }) {
  return (
    <div role="alert" className={adminActionAlertClass}>
      {children}
      <AdminRetryButton {...action} />
    </div>
  )
}

export function InfoLine({ label, value }: { label: string; value: React.ReactNode }) {
  useUiLanguage()

  return (
    <div className="flex min-w-0 flex-wrap items-baseline justify-between gap-x-3 gap-y-1 rounded-lg bg-muted/50 px-3 py-2.5 text-sm">
      <span className="shrink-0 text-muted-foreground">{uiText(label)}</span>
      <span
        className="min-w-0 max-w-full font-medium tabular-nums text-foreground [overflow-wrap:anywhere]"
        title={typeof value === "string" ? uiText(value) : undefined}
      >
        {typeof value === "string" ? uiText(value) : value}
      </span>
    </div>
  )
}

export function Empty({
  text,
  state = "empty",
}: {
  text: string
  state?: "empty" | "loading" | "error"
}) {
  useUiLanguage()
  const loading = state === "loading"
  const failed = state === "error"
  const Icon = loading ? LoaderCircle : failed ? CircleAlert : Inbox
  return (
    <div
      role={loading ? "status" : undefined}
      className={cn(
        "flex items-center justify-center gap-3 rounded-lg border px-4 text-center text-sm leading-6",
        state === "empty"
          ? "flex-col border-dashed bg-muted/20 py-7 text-muted-foreground"
          : "py-4",
        loading && "border-brand/15 bg-brand-soft/40 text-brand-strong",
        failed && "border-destructive/25 bg-destructive/5 text-destructive"
      )}
    >
      <span
        aria-hidden="true"
        className={cn(
          "shrink-0",
          state === "empty" &&
            "grid size-10 place-items-center rounded-lg border border-border/80 bg-card shadow-[var(--control-shadow)]"
        )}
      >
        <Icon className={cn("size-5", loading && "motion-safe:animate-spin")} />
      </span>
      <span className="min-w-0 wrap-anywhere text-pretty">{uiText(text)}</span>
    </div>
  )
}

export function ListSkeleton({ text = "加载中..." }: { text?: string }) {
  return (
    <div
      role="status"
      aria-busy="true"
      className="@container divide-y divide-border/70 rounded-lg border border-border/80 bg-card px-4"
    >
      <span className="sr-only">{uiText(text)}</span>
      {["w-1/3", "w-1/2", "w-2/5"].map((width) => (
        <div key={width} aria-hidden="true" className="flex items-center gap-4 py-4">
          <div className="min-w-0 flex-1 space-y-2">
            <Skeleton className={"h-4 " + width} />
            <Skeleton className="h-3 w-2/3" />
          </div>
          <Skeleton className="hidden h-3 w-1/4 @sm:block" />
          <Skeleton className="h-5 w-14 shrink-0" />
          <Skeleton className="size-8 shrink-0" />
        </div>
      ))}
    </div>
  )
}
