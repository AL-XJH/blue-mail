import { Suspense } from "react"
import { LogOut, Palette } from "lucide-react"
import { AppearancePicker } from "@/components/ui/appearance-picker"
import { SidebarMenuButton } from "@/components/ui/sidebar"
import { useLogout } from "@/hooks/use-logout"
import { uiText, useLanguage } from "@/lib/language"
import { cn } from "@/lib/utils"

export function SidebarAccountActions({ collapsed }: { collapsed: boolean }) {
  useLanguage()
  const logout = useLogout()
  const appearanceLabel = uiText("主题外观")
  const logoutLabel = uiText("退出登录")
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
    <>
      <Suspense fallback={<AppearancePicker trigger={appearanceTrigger(false)} />}>
        <AppearancePicker trigger={appearanceTrigger(collapsed)} />
      </Suspense>
      <SidebarMenuButton
        type="button"
        className={cn(className, "hover:bg-destructive/10 hover:text-destructive")}
        aria-label={collapsed ? logoutLabel : undefined}
        title={collapsed ? logoutLabel : undefined}
        onClick={logout}
      >
        <LogOut aria-hidden="true" />
        {!collapsed && <span>{logoutLabel}</span>}
      </SidebarMenuButton>
    </>
  )
}
