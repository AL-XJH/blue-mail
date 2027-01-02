import * as React from "react"
import { SidebarTooltipProvider } from "@/components/ui/sidebar"
import { Tooltip, TooltipContent, TooltipProvider, TooltipTrigger } from "@/components/ui/tooltip"

export type SidebarTooltipProps = {
  children: React.ReactElement
  tooltip: string | React.ComponentProps<typeof TooltipContent>
  hidden: boolean
}

function SidebarTooltip({
  children,
  tooltip,
  hidden,
  deferUnused = false,
}: SidebarTooltipProps & { deferUnused?: boolean }) {
  const content = typeof tooltip === "string" ? { children: tooltip } : tooltip
  const disabled = content.hidden ?? hidden
  const [open, setOpen] = React.useState<boolean>()
  // 仅隐藏内容仍会挂载定位层、测量菜单并关联不可见的说明。保留触发器，
  // 以免快捷键折叠侧栏时重建链接，丢失键盘焦点。
  if (disabled && open) setOpen(false)
  return (
    <Tooltip open={!disabled && open === true} onOpenChange={disabled ? undefined : setOpen}>
      <TooltipTrigger asChild>{children}</TooltipTrigger>
      {!disabled && (!deferUnused || open !== undefined || content.forceMount) && (
        <TooltipContent side="right" align="center" {...content} />
      )}
    </Tooltip>
  )
}

export function SidebarTooltips({ children }: React.PropsWithChildren) {
  return (
    <TooltipProvider delayDuration={0}>
      <SidebarTooltipProvider value={SidebarTooltip}>{children}</SidebarTooltipProvider>
    </TooltipProvider>
  )
}

// 独立使用菜单时按需加载，后台菜单共用外层 Provider。
export default function StandaloneSidebarTooltip(props: SidebarTooltipProps) {
  return (
    <TooltipProvider delayDuration={0}>
      <SidebarTooltip {...props} deferUnused />
    </TooltipProvider>
  )
}
