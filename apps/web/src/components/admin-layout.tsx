import { uiText, useLanguage as useUiLanguage } from "@/lib/language"
import * as React from "react"
import { Link, useNavigate } from "react-router-dom"
import {
  BarChart3,
  Copy,
  DatabaseBackup,
  Globe2,
  Inbox,
  ListOrdered,
  LockKeyhole,
  LogOut,
  Mailbox,
  ScrollText,
  Settings,
  ShieldCheck,
  Users,
} from "lucide-react"
import type { User } from "@/lib/api"
import { AccountHeader } from "@/components/ui/account-header"
import { useLogout } from "@/hooks/use-logout"
import { Button } from "@/components/ui/button"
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
  const logout = useLogout()

  return (
    <SidebarProvider>
      <Sidebar collapsible="icon" className="border-r border-border/70">
        <AdminAccount user={user} />
        <SidebarContent>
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
        <SidebarFooter className="border-t">
          <Button
            variant="ghost"
            size="sm"
            aria-label={uiText("退出登录")}
            title={uiText("退出登录")}
            className="justify-start text-muted-foreground group-data-[collapsible=icon]:size-8 group-data-[collapsible=icon]:justify-center group-data-[collapsible=icon]:p-0"
            onClick={logout}
          >
            <LogOut className="size-4" />
            <span className="group-data-[collapsible=icon]:hidden">{uiText("退出登录")}</span>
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

function AdminAccount({ user }: { user: User }) {
  const { isMobile, state } = useSidebar()
  const navigate = useNavigate()
  const collapsed = !isMobile && state === "collapsed"
  return (
    <SidebarHeader className="border-b border-border/70 px-3 py-3 group-data-[collapsible=icon]:px-2">
      <AccountHeader
        collapsed={collapsed}
        name={user.displayName || user.email || "BlueMail"}
        email={user.email}
        avatarUrl={user.avatarUrl}
        linkToProfile
        onBack={() => navigate("/")}
      />
    </SidebarHeader>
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
