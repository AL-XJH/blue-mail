"use client"

import { uiText, type UiMessage } from "@/lib/language"
import { useEffect, useRef, useState, type ComponentType, type ReactNode } from "react"
import { useToasts } from "@/hooks/use-toast"
import { Button } from "@/components/ui/button"
import { cn } from "@/lib/utils"

type ToastListProps = { toasts: ReturnType<typeof useToasts> }

// 仅在第一条通知到达时加载 Radix。订阅留在外层，加载期间的替换、撤销也会生效。
async function loadToastList() {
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
}

export function Toaster() {
  const toasts = useToasts()
  const [Content, setContent] = useState<ComponentType<ToastListProps>>()
  const latestId = toasts[0]?.id
  useEffect(() => {
    if (Content || !latestId) return
    let cancelled = false
    // 一次失败不缓存备用组件；下一条通知会再次尝试加载常规界面。
    void loadToastList()
      .then(({ default: component }) => {
        if (!cancelled) setContent(() => component)
      })
      .catch(() => {})
    return () => {
      cancelled = true
    }
  }, [Content, latestId])
  if (!toasts.length) return null
  return Content ? <Content toasts={toasts} /> : <OfflineNotices toasts={toasts} />
}

function OfflineNotices({ toasts }: ToastListProps) {
  return (
    <ul
      aria-live="polite"
      className="fixed right-3 top-[max(0.75rem,env(safe-area-inset-top))] z-[100] grid w-[calc(100%-1.5rem)] gap-2 sm:right-4 sm:max-w-sm"
    >
      {toasts.map((toast) => (
        <OfflineNotice key={toast.id} toast={toast} />
      ))}
    </ul>
  )
}

function OfflineNotice({ toast }: { toast: ToastListProps["toasts"][number] }) {
  const { open, title, description, variant, onOpenChange, role, tabIndex, onClick, onKeyDown } =
    toast
  const duration = toast.duration || 5000
  const remaining = useRef(duration)
  const [hovered, setHovered] = useState(false)
  const [focused, setFocused] = useState(false)
  const [windowActive, setWindowActive] = useState(() => document.hasFocus())
  useEffect(() => {
    const focus = () => setWindowActive(true)
    const blur = () => setWindowActive(false)
    window.addEventListener("focus", focus)
    window.addEventListener("blur", blur)
    return () => {
      window.removeEventListener("focus", focus)
      window.removeEventListener("blur", blur)
    }
  }, [])
  useEffect(() => {
    remaining.current = duration
  }, [duration])
  useEffect(() => {
    if (!open) {
      remaining.current = duration
      return
    }
    if (hovered || focused || !windowActive || duration === Infinity) return
    const started = performance.now()
    const timer = window.setTimeout(() => onOpenChange?.(false), remaining.current)
    return () => {
      window.clearTimeout(timer)
      remaining.current = Math.max(0, remaining.current - (performance.now() - started))
    }
  }, [open, duration, hovered, focused, windowActive, onOpenChange])
  return open ? (
    <li
      role={role ?? "alert"}
      tabIndex={tabIndex}
      onClick={onClick}
      onKeyDown={onKeyDown}
      onPointerEnter={() => setHovered(true)}
      onPointerLeave={() => setHovered(false)}
      onFocusCapture={() => setFocused(true)}
      onBlurCapture={(event) => {
        if (!event.currentTarget.contains(event.relatedTarget as Node | null)) setFocused(false)
      }}
      className={cn(
        "flex items-start justify-between gap-2 rounded-xl border bg-card px-4 py-3 text-sm text-card-foreground shadow-[var(--overlay-shadow)] focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-ring",
        variant === "destructive" && "border-destructive/45 border-l-[3px] border-l-destructive",
        onClick && "cursor-pointer hover:border-brand"
      )}
    >
      <div className="grid min-w-0 gap-1 wrap-anywhere">
        {title && (
          <div className={cn("font-semibold", variant === "destructive" && "text-destructive")}>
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
  ) : null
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
