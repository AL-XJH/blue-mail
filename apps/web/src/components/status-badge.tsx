import * as React from "react"

import { Badge, type BadgeProps } from "@/components/ui/badge"
import { cn } from "@/lib/utils"

export type StatusTone = "success" | "warning" | "danger" | "info" | "muted"

/**
 * 状态徽章与发送队列共用语义色，圆点跟随文字颜色和全站圆角。
 */
const toneVariants: Record<StatusTone, NonNullable<BadgeProps["variant"]>> = {
  success: "success",
  warning: "warning",
  danger: "destructive",
  info: "default",
  muted: "muted",
}

type StatusBadgeProps = React.ComponentProps<typeof Badge> & {
  tone?: StatusTone
  dot?: boolean
}

const StatusBadge = React.memo(function StatusBadge({
  tone = "muted",
  dot = true,
  className,
  children,
  ...props
}: StatusBadgeProps) {
  return (
    <Badge
      variant={toneVariants[tone]}
      className={cn("min-h-5 shrink-0 gap-1.5 px-1.5 py-0 text-xs leading-4", className)}
      {...props}
    >
      {dot && (
        <span
          aria-hidden="true"
          className="status-badge-dot size-1.5 shrink-0 rounded-full bg-current"
        />
      )}
      {children}
    </Badge>
  )
})

export { StatusBadge }
