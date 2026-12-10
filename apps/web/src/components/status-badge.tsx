import * as React from "react"

import { Badge, type BadgeProps } from "@/components/ui/badge"
import { cn } from "@/lib/utils"

export type StatusTone = "success" | "warning" | "danger" | "info" | "muted"

/**
 * 状态徽章：与发送队列/协议能力共用「柔和色块 + 发丝边 + 1.5px 圆点」。
 * 品牌蓝留给身份与交互（角色、选中、链接），状态用语义色，深色下不发光。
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

function StatusBadge({
  tone = "muted",
  dot = true,
  className,
  children,
  ...props
}: StatusBadgeProps) {
  return (
    <Badge
      variant={toneVariants[tone]}
      className={cn("h-5 shrink-0 gap-1 px-1.5 text-[11px] font-medium", className)}
      {...props}
    >
      {dot && <span aria-hidden="true" className="h-1.5 w-1.5 rounded-full bg-current" />}
      {children}
    </Badge>
  )
}

export { StatusBadge }
