import { Suspense } from "react"
import { LogOut, Palette, PanelLeftClose, PanelLeftOpen } from "lucide-react"
import { AppearancePicker } from "@/components/ui/appearance-picker"
import { SidebarMenuButton } from "@/components/ui/sidebar"
import { useLogout } from "@/hooks/use-logout"
import { uiText, useLanguage } from "@/lib/language"

export function SidebarAppearance({ collapsed }: { collapsed: boolean }) {
  useLanguage()
  const appearanceLabel = uiText("主题外观")
  const appearanceTrigger = (tooltip: boolean) => (
    <SidebarMenuButton
      type="button"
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
      className="hover:bg-destructive/10 hover:text-destructive"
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
    <SidebarMenuButton
      type="button"
      aria-label={collapsed ? uiText("展开侧栏") : undefined}
      title={collapsed ? uiText("展开侧栏") : undefined}
      aria-expanded={!collapsed}
      aria-keyshortcuts={shortcut ? "Control+b Meta+b" : undefined}
      onClick={onClick}
    >
      {collapsed ? <PanelLeftOpen /> : <PanelLeftClose />}
      {!collapsed && <span>{uiText("收起侧栏")}</span>}
    </SidebarMenuButton>
  )
}
