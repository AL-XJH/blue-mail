"use client"

import { uiText, type UiMessage } from "@/lib/language"
import { lazy, Suspense, type ReactNode } from "react"
import { useToasts } from "@/hooks/use-toast"
import { Button } from "@/components/ui/button"
import { cn } from "@/lib/utils"

type ToastListProps = { toasts: ReturnType<typeof useToasts> }

// 仅在第一条通知到达时加载 Radix。订阅留在外层，加载期间的替换、撤销也会生效。
const ToastList = lazy(async () => {
  try {
    const { Toast, ToastClose, ToastDescription, ToastProvider, ToastTitle, ToastViewport } =
      await import("@/components/ui/toast")
    return {
      default: function ToastList({ toasts }: ToastListProps) {
        return (
          <ToastProvider label={uiText("通知")}>
            {toasts.map(function ({ id, title, description, action, ...props }) {
              return (
                <Toast key={id} {...props}>
                  <div className="grid min-w-0 gap-1 wrap-anywhere">
                    {title && <ToastTitle>{localizeNotice(title)}</ToastTitle>}
                    {description && (
                      <ToastDescription>{localizeNotice(description)}</ToastDescription>
                    )}
                  </div>
                  {action}
                  <ToastClose />
                </Toast>
              )
            })}
            <ToastViewport />
          </ToastProvider>
        )
      },
    }
  } catch {
    // 网络断开或部署后分块失效时仍能看到错误，避免通知失败导致整页卸载。
    return { default: OfflineNotices }
  }
})

export function Toaster() {
  const toasts = useToasts()
  if (!toasts.length) return null
  return (
    <Suspense fallback={null}>
      <ToastList toasts={toasts} />
    </Suspense>
  )
}

function OfflineNotices({ toasts }: ToastListProps) {
  return (
    <ul
      aria-live="polite"
      className="fixed right-3 top-[max(0.75rem,env(safe-area-inset-top))] z-[100] grid w-[calc(100%-1.5rem)] gap-2 sm:right-4 sm:max-w-sm"
    >
      {toasts.map(
        ({
          id,
          open,
          title,
          description,
          variant,
          onOpenChange,
          role,
          tabIndex,
          onClick,
          onKeyDown,
        }) =>
          open && (
            <li
              key={id}
              role={role ?? "alert"}
              tabIndex={tabIndex}
              onClick={onClick}
              onKeyDown={onKeyDown}
              className={cn(
                "flex items-start justify-between gap-2 rounded-xl border bg-card px-4 py-3 text-sm text-card-foreground shadow-[var(--overlay-shadow)] focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-ring",
                variant === "destructive" &&
                  "border-destructive/45 border-l-[3px] border-l-destructive",
                onClick && "cursor-pointer hover:border-brand"
              )}
            >
              <div className="grid min-w-0 gap-1 wrap-anywhere">
                {title && (
                  <div
                    className={cn("font-semibold", variant === "destructive" && "text-destructive")}
                  >
                    {localizeNotice(title)}
                  </div>
                )}
                {description && (
                  <div className="text-[0.8125rem] leading-5 text-muted-foreground">
                    {localizeNotice(description)}
                  </div>
                )}
              </div>
              <Button
                type="button"
                size="sm"
                variant="outline"
                className="shrink-0"
                onKeyDown={(event) => {
                  if (event.key === "Enter" || event.key === " ") event.stopPropagation()
                }}
                onClick={(event) => {
                  event.stopPropagation()
                  onOpenChange?.(false)
                }}
              >
                {uiText("关闭")}
              </Button>
            </li>
          )
      )}
    </ul>
  )
}

function localizeNotice(value: ReactNode | UiMessage): ReactNode {
  if (typeof value === "string") return uiText(value)
  if (
    value &&
    typeof value === "object" &&
    "key" in value &&
    !("$$typeof" in value) &&
    typeof value.key === "string"
  )
    return uiText(value as UiMessage)
  return value as ReactNode
}
