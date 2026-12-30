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
  Mailbox,
  ScrollText,
  Settings,
  ShieldCheck,
  Users,
} from "lucide-react"
import type { User } from "@/lib/api"
import { AccountHeader } from "@/components/account-header"
import {
  SidebarCollapse,
  SidebarAccountActions,
  SidebarAppearance,
} from "@/components/sidebar-account-actions"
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

  return (
    <SidebarProvider className="h-svh">
      <Sidebar collapsible="icon">
        <AdminAccount user={user} />
        <SidebarContent>
          {sections.length > 0 && (
            <SidebarGroup>
              <SidebarGroupContent>
                <SidebarMenu>
                  <AdminSectionItems activeSection={section} sections={sections} />
                </SidebarMenu>
              </SidebarGroupContent>
            </SidebarGroup>
          )}
        </SidebarContent>
        <AdminSidebarFooter />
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

  const { isMobile, setOpenMobile, state } = useSidebar()
  const collapsed = !isMobile && state === "collapsed"

  function closeMobile() {
    if (isMobile) setOpenMobile(false)
  }
  return sections.map((key) => (
    <SidebarMenuItem key={key}>
      <SidebarMenuButton
        asChild
        isActive={activeSection === key}
        tooltip={uiText(adminSectionLabels[key])}
      >
        <Link
          to={`/admin?section=${key}`}
          aria-current={activeSection === key ? "page" : undefined}
          aria-label={collapsed ? uiText(adminSectionLabels[key]) : undefined}
          onClick={closeMobile}
        >
          {adminSectionIcons[key]}
          {!collapsed && <span>{uiText(adminSectionLabels[key])}</span>}
        </Link>
      </SidebarMenuButton>
    </SidebarMenuItem>
  ))
}

function AdminAccount({ user }: { user: User }) {
  const { state, isMobile } = useSidebar()
  const navigate = useNavigate()
  return (
    <SidebarHeader>
      <AccountHeader
        collapsed={!isMobile && state === "collapsed"}
        name={user.displayName}
        email={user.email}
        avatarUrl={user.avatarUrl}
        profileLink
        onAction={() => navigate("/")}
      />
    </SidebarHeader>
  )
}

function AdminSidebarFooter() {
  const { state, isMobile, toggleSidebar } = useSidebar()
  return (
    <SidebarFooter>
      <SidebarAppearance collapsed={!isMobile && state === "collapsed"} />
      {!isMobile && (
        <SidebarCollapse shortcut collapsed={state === "collapsed"} onClick={toggleSidebar} />
      )}
      <SidebarAccountActions collapsed={!isMobile && state === "collapsed"} />
    </SidebarFooter>
  )
}
