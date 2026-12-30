import { Suspense } from "react"
import { LogOut, Palette, PanelLeftClose, PanelLeftOpen } from "lucide-react"
import { Button } from "@/components/ui/button"
import { AppearancePicker } from "@/components/ui/appearance-picker"
import { SidebarMenuButton } from "@/components/ui/sidebar"
import { useLogout } from "@/hooks/use-logout"
import { uiText, useLanguage } from "@/lib/language"
import { cn } from "@/lib/utils"

export function SidebarAppearance({ collapsed }: { collapsed: boolean }) {
  useLanguage()
  const appearanceLabel = uiText("主题外观")
  const className = cn("gap-3", collapsed && "size-9 justify-center px-0")
  const appearanceTrigger = (tooltip: boolean) => (
    <SidebarMenuButton
      type="button"
      className={className}
      aria-label={collapsed ? appearanceLabel : undefined}
      title={collapsed && !tooltip ? appearanceLabel : undefined}
      tooltip={tooltip ? { children: appearanceLabel, hidden: false } : undefined}
    >
      <Palette aria-hidden="true" />
      {!collapsed && <span>{appearanceLabel}</span>}
    </SidebarMenuButton>
  )

  return (
    <Suspense fallback={<AppearancePicker trigger={appearanceTrigger(false)} />}>
      <AppearancePicker trigger={appearanceTrigger(collapsed)} />
    </Suspense>
  )
}

export function SidebarAccountActions({ collapsed }: { collapsed: boolean }) {
  useLanguage()
  const logout = useLogout()
  const logoutLabel = uiText("退出登录")

  return (
    <SidebarMenuButton
      type="button"
      className={cn(
        "gap-3 hover:bg-destructive/10 hover:text-destructive",
        collapsed && "size-9 justify-center px-0"
      )}
      aria-label={collapsed ? logoutLabel : undefined}
      title={collapsed ? logoutLabel : undefined}
      onClick={logout}
    >
      <LogOut aria-hidden="true" />
      {!collapsed && <span>{logoutLabel}</span>}
    </SidebarMenuButton>
  )
}

export function SidebarCollapse({
  collapsed,
  onClick,
  shortcut,
}: {
  collapsed: boolean
  onClick: () => void
  shortcut?: boolean
}) {
  useLanguage()
  return (
    <Button
      type="button"
      variant="ghost"
      size={collapsed ? "icon" : "sm"}
      className={cn("h-9 gap-3 text-sm", !collapsed && "w-full justify-start")}
      aria-label={collapsed ? uiText("展开侧栏") : undefined}
      aria-expanded={!collapsed}
      aria-keyshortcuts={shortcut ? "Control+b Meta+b" : undefined}
      onClick={onClick}
    >
      {collapsed ? <PanelLeftOpen /> : <PanelLeftClose />}
      {!collapsed && <span>{uiText("收起侧栏")}</span>}
    </Button>
  )
}
