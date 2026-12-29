import { ArrowLeft } from "lucide-react"
import { Link } from "react-router-dom"
import { UserAvatar } from "@/components/user-avatar"
import { AppearancePicker } from "@/components/ui/appearance-picker"
import { Button } from "@/components/ui/button"
import { uiText, useLanguage } from "@/lib/language"
import { cn } from "@/lib/utils"

export function AccountHeader({
  collapsed,
  name,
  email,
  avatarUrl,
  onBack,
  linkToProfile = false,
}: {
  collapsed: boolean
  name: string
  email?: string
  avatarUrl?: string
  onBack: () => void
  linkToProfile?: boolean
}) {
  useLanguage()
  const displayName = cleanAccountName(name, email)
  const identity = (
    <>
      <UserAvatar
        src={avatarUrl}
        name={displayName}
        className="size-8 shrink-0 rounded-full"
        fallbackClassName={cn("font-semibold", collapsed ? "text-sm" : "text-xs")}
      />
      {!collapsed && (
        <span className="truncate text-sm font-semibold leading-5">{displayName}</span>
      )}
    </>
  )
  return (
    <div
      className={cn(
        "flex items-center gap-2",
        collapsed ? (linkToProfile ? "flex-col" : "h-8 justify-center") : "h-8 justify-between"
      )}
    >
      {linkToProfile ? (
        <Link
          to="/profile"
          aria-label={uiText("个人中心")}
          title={[displayName, email].filter(Boolean).join(" · ")}
          className={cn(
            "flex min-w-0 items-center gap-2 rounded-lg hover:text-brand-strong focus-visible:ring-2 focus-visible:ring-ring",
            !collapsed && "mr-auto"
          )}
        >
          {identity}
        </Link>
      ) : (
        <div className="flex min-w-0 items-center gap-2">{identity}</div>
      )}
      {/* 个人中心已有页头入口。后台在账户旁提供相同的设置，折叠后仍可使用。 */}
      {linkToProfile && <AppearancePicker compact />}
      {!collapsed && (
        <Button
          type="button"
          variant="ghost"
          size="icon"
          aria-label={uiText("返回邮箱")}
          className="size-8 shrink-0 rounded-lg text-muted-foreground"
          onClick={onBack}
        >
          <ArrowLeft className="size-4" />
        </Button>
      )}
    </div>
  )
}

function cleanAccountName(name: string, email?: string) {
  const value = name.trim()
  if (!value || (email && value.toLowerCase() === email.toLowerCase()))
    return email?.split("@")[0] || "用户"
  return value
}
