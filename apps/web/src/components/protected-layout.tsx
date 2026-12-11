import { uiText, useLanguage as useUiLanguage } from "@/lib/language"
import * as React from "react"
import { Outlet, Link, useLocation } from "react-router-dom"
import {
  BarChart3,
  Copy,
  DatabaseBackup,
  Globe2,
  Inbox,
  ListOrdered,
  LockKeyhole,
  LogOut,
  Mail,
  Mailbox,
  ScrollText,
  Settings,
  ShieldCheck,
  Users,
} from "lucide-react"
import { useMe } from "@/hooks/use-me"
import { api } from "@/lib/api"
import { DEFAULT_SITE_TITLE } from "@/lib/constants"
import { useQuery } from "@tanstack/react-query"
import { useLogout } from "@/hooks/use-logout"
import { AuthGuard } from "@/components/auth-guard"
import { Button } from "@/components/ui/button"
import { Badge } from "@/components/ui/badge"
import { Avatar, AvatarFallback, AvatarImage } from "@/components/ui/avatar"
import { hasAnyPermission } from "@/lib/permissions"
import {
  adminSectionKeys,
  adminSectionLabels,
  adminSectionPermissions,
  type AdminSection,
} from "@/components/admin-config"
import {
  Sidebar,
  SidebarContent,
  SidebarFooter,
  SidebarGroup,
  SidebarGroupContent,
  SidebarHeader,
  SidebarInset,
  SidebarMenu,
  SidebarMenuButton,
  SidebarMenuItem,
  SidebarProvider,
  SidebarRail,
  SidebarTrigger,
  useSidebar,
} from "@/components/ui/sidebar"

const adminSectionIcons: Record<AdminSection, React.ReactNode> = {
  overview: <BarChart3 />,
  users: <Users />,
  permissionGroups: <ShieldCheck />,
  domains: <Globe2 />,
  domainCertificate: <LockKeyhole />,
  mailboxes: <Mailbox />,
  aliases: <Copy />,
  messages: <Inbox />,
  sendAudit: <ScrollText />,
  deliveryQueue: <ListOrdered />,
  backups: <DatabaseBackup />,
  settings: <Settings />,
}

const adminSections = adminSectionKeys.map((key) => ({
  key,
  label: adminSectionLabels[key],
  icon: adminSectionIcons[key],
  permissions: adminSectionPermissions[key],
  superAdminOnly: key === "backups",
}))

export function ProtectedLayout() {
  return (
    <AuthGuard>
      <ProtectedContent />
    </AuthGuard>
  )
}

function ProtectedContent() {
  useUiLanguage()

  const me = useMe()
  const publicSettings = useQuery({ queryKey: ["public-settings"], queryFn: api.publicSettings })
  const location = useLocation()
  const logout = useLogout()

  const user = me.data?.user
  const pathname = location.pathname.toLowerCase()
  const isMailRoute = pathname === "/" || pathname.startsWith("/mail")
  const isProfileRoute = pathname.startsWith("/profile")
  const isAdminRoute = pathname.startsWith("/admin")
  const requestedAdminSection = new URLSearchParams(location.search).get("section")
  const adminSection: AdminSection | undefined = requestedAdminSection
    ? adminSectionKeys.find((key) => key === requestedAdminSection)
    : "overview"
  // AuthGuard 到这里时 me.data 应当已经就绪；仍然兜一层，避免 undefined.user
  // 把整页顶进错误边界。
  if (!user) return null
  const visibleAdminSections = adminSections.filter((item) =>
    item.superAdminOnly ? user.role === "admin" : hasAnyPermission(user, item.permissions)
  )

  if (isMailRoute || isProfileRoute) {
    return <Outlet />
  }

  return (
    <SidebarProvider>
      <Sidebar collapsible="icon" className="border-r border-border/70">
        <SidebarHeader>
          <SidebarMenu>
            <SidebarMenuItem>
              <SidebarMenuButton size="lg" asChild>
                <Link to="/">
                  <div className="flex aspect-square size-8 items-center justify-center rounded-lg bg-brand-soft text-brand-strong ring-1 ring-inset ring-brand/20">
                    <Mail className="size-4" />
                  </div>
                  <div className="grid flex-1 text-left text-sm leading-tight">
                    <span className="truncate font-semibold">
                      {publicSettings.data?.siteTitle || DEFAULT_SITE_TITLE}
                    </span>
                  </div>
                </Link>
              </SidebarMenuButton>
            </SidebarMenuItem>
          </SidebarMenu>
        </SidebarHeader>
        <SidebarContent>
          {isAdminRoute && visibleAdminSections.length > 0 && (
            <SidebarGroup className="p-0 pr-px">
              <SidebarGroupContent>
                <SidebarMenu>
                  <AdminSectionItems
                    activeSection={adminSection ?? ""}
                    sections={visibleAdminSections}
                  />
                </SidebarMenu>
              </SidebarGroupContent>
            </SidebarGroup>
          )}
        </SidebarContent>
        <SidebarFooter>
          <SidebarMenu>
            <SidebarMenuItem>
              <SidebarMenuButton size="lg" className="group-data-[collapsible=icon]:!p-0" asChild>
                <Link to="/profile">
                  <Avatar className="h-8 w-8 rounded-lg">
                    {user.avatarUrl ? (
                      <AvatarImage src={user.avatarUrl} alt={user.displayName} />
                    ) : null}
                    <AvatarFallback className="rounded-lg bg-muted text-foreground">
                      {user.displayName.slice(0, 1).toUpperCase()}
                    </AvatarFallback>
                  </Avatar>
                  <div className="grid flex-1 text-left text-sm leading-tight">
                    <span className="truncate font-semibold">{user.displayName}</span>
                    <span className="truncate text-xs text-muted-foreground">{user.email}</span>
                  </div>
                  <Badge
                    variant={user.role === "admin" ? "default" : "secondary"}
                    className="ml-auto text-[10px]"
                  >
                    {user.role === "admin" ? uiText("超级管理员") : uiText("普通用户")}
                  </Badge>
                </Link>
              </SidebarMenuButton>
            </SidebarMenuItem>
          </SidebarMenu>
          <div className="p-2">
            <Button variant="outline" size="sm" className="w-full gap-2 text-xs" onClick={logout}>
              <LogOut className="h-3.5 w-3.5" />
              {uiText("退出登录")}
            </Button>
          </div>
        </SidebarFooter>
        <SidebarRail />
      </Sidebar>
      <SidebarInset>
        <div className="flex min-h-svh flex-col bg-muted/20">
          <div className="flex h-12 items-center gap-3 border-b bg-background px-3 md:hidden">
            <SidebarTrigger aria-label={uiText("打开导航")} />
            <div className="min-w-0 flex-1 truncate text-sm font-semibold">
              {isAdminRoute
                ? uiText(adminSection ? adminSectionLabels[adminSection] : "系统管理")
                : publicSettings.data?.siteTitle || DEFAULT_SITE_TITLE}
            </div>
          </div>
          <Outlet />
        </div>
      </SidebarInset>
    </SidebarProvider>
  )
}

function AdminSectionItems({
  activeSection,
  sections,
}: {
  activeSection: string
  sections: typeof adminSections
}) {
  useUiLanguage()

  const { isMobile, setOpenMobile } = useSidebar()

  function closeMobile() {
    if (isMobile) setOpenMobile(false)
  }
  return sections.map((item) => (
    <SidebarMenuItem key={item.key}>
      <SidebarMenuButton
        asChild
        isActive={activeSection === item.key}
        tooltip={uiText(item.label)}
        className="h-9 w-full px-3 text-sm"
      >
        <Link to={`/admin?section=${item.key}`} onClick={closeMobile}>
          {item.icon}
          <span>{uiText(item.label)}</span>
        </Link>
      </SidebarMenuButton>
    </SidebarMenuItem>
  ))
}
