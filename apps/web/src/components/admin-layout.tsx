import { uiText, useLanguage as useUiLanguage } from "@/lib/language"
import * as React from "react"
import { Link } from "react-router-dom"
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
import type { User } from "@/lib/api"
import { api } from "@/lib/api"
import { DEFAULT_SITE_TITLE } from "@/lib/constants"
import { useQuery } from "@tanstack/react-query"
import { useLogout } from "@/hooks/use-logout"
import { Button } from "@/components/ui/button"
import { Badge } from "@/components/ui/badge"
import { Avatar, AvatarFallback, AvatarImage } from "@/components/ui/avatar"
import { adminSectionLabels, type AdminSection } from "@/components/admin-config"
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

// 侧栏只由懒加载的管理页使用，菜单与正文共用相同的权限过滤和当前分区。
export function AdminLayout({
  user,
  section,
  sections,
  children,
}: {
  user: User
  section: AdminSection
  sections: AdminSection[]
  children: React.ReactNode
}) {
  useUiLanguage()
  const publicSettings = useQuery({ queryKey: ["public-settings"], queryFn: api.publicSettings })
  const logout = useLogout()

  return (
    <SidebarProvider>
      <Sidebar collapsible="icon" className="border-r border-border/70">
        <SidebarHeader className="h-16 shrink-0 justify-center border-b border-sidebar-border">
          <SidebarMenu>
            <SidebarMenuItem>
              <SidebarMenuButton size="lg" asChild>
                <Link to="/" aria-label={publicSettings.data?.siteTitle || DEFAULT_SITE_TITLE}>
                  <div className="flex aspect-square size-8 shrink-0 items-center justify-center rounded-lg bg-brand-soft text-brand-strong ring-1 ring-inset ring-brand/20">
                    <Mail className="size-4" />
                  </div>
                  <div className="grid min-w-0 flex-1 gap-0.5 text-left text-sm leading-tight group-data-[collapsible=icon]:hidden">
                    <span className="truncate font-semibold">
                      {publicSettings.data?.siteTitle || DEFAULT_SITE_TITLE}
                    </span>
                  </div>
                </Link>
              </SidebarMenuButton>
            </SidebarMenuItem>
          </SidebarMenu>
        </SidebarHeader>
        <SidebarContent className="group-data-[collapsible=icon]:overflow-y-auto">
          {sections.length > 0 && (
            <SidebarGroup className="py-3">
              <SidebarGroupContent>
                <SidebarMenu>
                  <AdminSectionItems activeSection={section} sections={sections} />
                </SidebarMenu>
              </SidebarGroupContent>
            </SidebarGroup>
          )}
        </SidebarContent>
        <SidebarFooter className="shrink-0 border-t border-sidebar-border">
          <SidebarMenu>
            <SidebarMenuItem>
              <SidebarMenuButton size="lg" className="group-data-[collapsible=icon]:!p-0" asChild>
                <Link to="/profile" aria-label={uiText("个人中心")}>
                  <Avatar className="h-8 w-8 rounded-lg">
                    {user.avatarUrl ? (
                      <AvatarImage src={user.avatarUrl} alt={user.displayName} />
                    ) : null}
                    <AvatarFallback className="rounded-lg bg-brand-soft font-semibold text-brand-strong">
                      {user.displayName.slice(0, 1).toUpperCase()}
                    </AvatarFallback>
                  </Avatar>
                  <div className="grid min-w-0 flex-1 gap-0.5 text-left text-sm leading-tight group-data-[collapsible=icon]:hidden">
                    <span className="truncate font-semibold">{user.displayName}</span>
                    <span className="truncate text-xs text-muted-foreground">{user.email}</span>
                  </div>
                  <Badge
                    variant={user.role === "admin" ? "default" : "secondary"}
                    className="ml-auto shrink-0 text-[11px] group-data-[collapsible=icon]:hidden"
                  >
                    {user.role === "admin" ? uiText("超级管理员") : uiText("普通用户")}
                  </Badge>
                </Link>
              </SidebarMenuButton>
            </SidebarMenuItem>
          </SidebarMenu>
          <Button
            variant="outline"
            size="sm"
            className="h-9 w-full text-sm group-data-[collapsible=icon]:size-8 group-data-[collapsible=icon]:p-0"
            onClick={logout}
          >
            <LogOut aria-hidden="true" />
            <span className="group-data-[collapsible=icon]:sr-only">{uiText("退出登录")}</span>
          </Button>
        </SidebarFooter>
        <SidebarRail />
      </Sidebar>
      <SidebarInset>
        <div className="flex min-h-svh flex-col bg-muted/20">
          <div className="flex h-14 shrink-0 items-center gap-2 border-b border-border/70 bg-card px-3 md:hidden">
            <SidebarTrigger aria-label={uiText("打开导航")} />
            <div className="min-w-0 flex-1 truncate text-lg font-semibold tracking-tight">
              {uiText(adminSectionLabels[section])}
            </div>
          </div>
          <div className="flex h-[calc(100svh-3.5rem)] flex-col md:h-svh">{children}</div>
        </div>
      </SidebarInset>
    </SidebarProvider>
  )
}

function AdminSectionItems({
  activeSection,
  sections,
}: {
  activeSection: AdminSection
  sections: AdminSection[]
}) {
  useUiLanguage()

  const { isMobile, setOpenMobile } = useSidebar()

  function closeMobile() {
    if (isMobile) setOpenMobile(false)
  }
  return sections.map((key) => (
    <SidebarMenuItem key={key}>
      <SidebarMenuButton
        asChild
        isActive={activeSection === key}
        tooltip={uiText(adminSectionLabels[key])}
        className="h-10 w-full gap-3 px-3 text-sm data-[active=true]:text-brand-strong md:h-9"
      >
        <Link
          to={`/admin?section=${key}`}
          aria-current={activeSection === key ? "page" : undefined}
          onClick={closeMobile}
        >
          {adminSectionIcons[key]}
          <span>{uiText(adminSectionLabels[key])}</span>
        </Link>
      </SidebarMenuButton>
    </SidebarMenuItem>
  ))
}
