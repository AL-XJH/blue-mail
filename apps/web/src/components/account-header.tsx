import { ArrowLeft, Settings } from "lucide-react"
import { Link } from "react-router-dom"
import { Button } from "@/components/ui/button"
import { UserAvatar } from "@/components/user-avatar"
import { uiText, useLanguage as useUiLanguage } from "@/lib/language"

export function AccountHeader({
  collapsed,
  name,
  email,
  avatarUrl,
  action = "back",
  onAction,
  profileLink,
}: {
  collapsed: boolean
  name: string
  email?: string
  avatarUrl?: string
  profileLink?: boolean
  action?: "back" | "settings"
  onAction: () => void
}) {
  useUiLanguage()

  const displayName = cleanAccountName(name, email)
  const identity = (
    <>
      <UserAvatar
        src={avatarUrl}
        name={displayName}
        className="size-8 shrink-0 rounded-full"
        fallbackClassName="text-xs"
      />
      {!collapsed && (
        <span className="truncate text-sm font-semibold leading-5">{displayName}</span>
      )}
    </>
  )
  const account = profileLink ? (
    <Link
      to="/profile"
      aria-label={uiText("个人中心")}
      title={uiText("个人中心")}
      className="flex min-w-0 items-center gap-2 rounded-lg hover:text-brand-strong"
    >
      {identity}
    </Link>
  ) : (
    <div className="flex min-w-0 items-center gap-2">{identity}</div>
  )
  if (collapsed) return <div className="flex justify-center">{account}</div>
  return (
    <div className="flex h-8 items-center justify-between gap-2">
      {account}
      <div className="flex shrink-0 items-center gap-1">
        <Button
          type="button"
          variant="ghost"
          size="icon"
          className="size-8 rounded-lg text-muted-foreground"
          aria-label={uiText(action === "settings" ? "设置" : "返回邮箱")}
          onClick={onAction}
        >
          {action === "settings" ? <Settings /> : <ArrowLeft />}
        </Button>
      </div>
    </div>
  )
}
function cleanAccountName(name: string, email?: string) {
  const value = name.trim()
  if (!value || (email && value.toLowerCase() === email.toLowerCase()))
    return email?.split("@")[0] || "用户"
  return value
}
