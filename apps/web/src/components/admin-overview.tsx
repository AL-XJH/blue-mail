import * as React from "react"
import { dnsStatusLabel } from "@/lib/diagnostic-messages"
import { uiText, useLanguage as useUiLanguage } from "@/lib/language"
import {
  ArrowRight,
  CircleCheck,
  Circle,
  ListChecks,
  Activity,
  LoaderCircle,
  Users,
  Globe2,
  Mailbox,
  HardDrive,
  UserCheck,
  MailCheck,
  Copy,
  Mail,
} from "lucide-react"
import type { AdminOverview, Domain, SystemSettings } from "@/lib/api-types"
import { cn, formatBytes } from "@/lib/utils"
import { Button } from "@/components/ui/button"
import { Card, CardContent, CardHeader, CardTitle } from "@/components/ui/card"
import { Skeleton } from "@/components/ui/skeleton"
import { dnsTone, paginateSlice, type AdminSection as Section } from "@/components/admin-config"
import { StatusBadge } from "@/components/status-badge"
import { Empty, InfoLine } from "@/components/admin-fields"
import { PaginationBar } from "@/components/ui/pagination-bar"

export default function OverviewSection({
  pending,
  loading,
  ...details
}: React.ComponentProps<typeof OverviewDetails> & { pending: boolean; loading: boolean }) {
  return (
    <>
      {loading && (
        <div role="status" aria-busy="true">
          {pending ? (
            <>
              <span className="sr-only">{uiText("正在加载概览…")}</span>
              <OverviewMetrics />
            </>
          ) : (
            <p className="mb-4 flex items-center gap-2 text-sm text-muted-foreground">
              <LoaderCircle aria-hidden="true" className="size-4 motion-safe:animate-spin" />
              {uiText("正在加载概览…")}
            </p>
          )}
        </div>
      )}
      {details.overview && <OverviewMetrics overview={details.overview} />}
      <OverviewDetails {...details} />
    </>
  )
}

function OverviewDetails({
  overview,
  domains,
  settings,
  visibleSections,
  onSectionChange,
}: {
  overview?: AdminOverview
  domains?: Domain[]
  settings?: SystemSettings
  visibleSections: Section[]
  onSectionChange: (section: Section) => void
}) {
  useUiLanguage()

  const checklist = setupChecklist(overview, domains ?? [], settings).filter((item) => {
    if (!visibleSections.includes(item.section)) return false
    if (item.section === "domains") return !!domains
    if (item.section === "settings") return !!settings
    return !!overview
  })
  if (!domains && !settings && !checklist.length) return null
  return (
    <div className="grid grid-cols-[repeat(auto-fit,minmax(min(100%,24rem),1fr))] items-start gap-4 sm:gap-5">
      {(domains || settings) && (
        <Card className="min-w-0">
          <CardHeader className="border-b border-border/70 px-4 py-3 sm:px-5">
            <CardTitle className="flex items-center gap-2.5 leading-6">
              <Activity aria-hidden="true" className="size-5 text-brand-strong" />
              {uiText("系统状态")}
            </CardTitle>
          </CardHeader>
          <CardContent className="space-y-4 p-4 sm:p-5">
            {domains && <OverviewDomains domains={domains} />}
            {settings && (
              <div className="space-y-2 border-border/70 text-sm text-muted-foreground [&:not(:first-child)]:border-t [&:not(:first-child)]:pt-4">
                <div className="text-xs font-semibold tracking-wide text-muted-foreground">
                  {uiText("运行提示")}
                </div>
                <InfoLine label={uiText("公网地址")} value={settings?.publicBaseUrl || "-"} />
                <InfoLine
                  label="SMTP"
                  value={settings?.smtpHost ? `${settings.smtpHost}:${settings.smtpPort}` : "-"}
                />
                <InfoLine
                  label={uiText("注册")}
                  value={
                    settings?.openRegistration
                      ? "已开放"
                      : settings?.inviteRegistrationEnabled
                        ? "仅邀请码"
                        : "已关闭"
                  }
                />
                <InfoLine
                  label={uiText("用户自助申请")}
                  value={settings?.userMailboxApplyEnabled ? "已启用" : "已关闭"}
                />
              </div>
            )}
          </CardContent>
        </Card>
      )}
      {checklist.length > 0 && (
        <Card className="min-w-0">
          <CardHeader className="border-b border-border/70 px-4 py-3 sm:px-5">
            <CardTitle className="flex items-center gap-2.5 leading-6">
              <ListChecks aria-hidden="true" className="size-5 text-brand-strong" />
              {uiText("首次配置")}
            </CardTitle>
          </CardHeader>
          <CardContent className="space-y-2 p-4 sm:p-5">
            {checklist.map((item) => (
              <Button
                key={item.key}
                type="button"
                variant="ghost"
                className="group h-auto w-full min-w-0 justify-start gap-3 whitespace-normal border-border/80 bg-card px-3 py-2.5 text-left font-normal hover:border-brand/30 hover:bg-brand-soft/50 focus-visible:border-brand/50 focus-visible:bg-brand-soft/50"
                onClick={() => onSectionChange(item.section)}
              >
                {item.done ? (
                  <CircleCheck className="h-4 w-4 shrink-0 text-success-strong" />
                ) : (
                  <Circle className="h-4 w-4 shrink-0 text-muted-foreground" />
                )}
                <span className="min-w-0 flex-1">
                  <span className="block font-medium">{uiText(item.title)}</span>
                  <span className="mt-0.5 block text-xs leading-5 text-muted-foreground [overflow-wrap:anywhere]">
                    {uiText(item.detail)}
                  </span>
                </span>
                <ArrowRight
                  aria-hidden="true"
                  className="text-icon-muted transition-[color,translate] group-hover:text-icon-hover group-focus-visible:text-icon-hover motion-safe:group-hover:translate-x-0.5 motion-safe:group-focus-visible:translate-x-0.5"
                />
              </Button>
            ))}
          </CardContent>
        </Card>
      )}
    </div>
  )
}

function OverviewMetrics({ overview }: { overview?: AdminOverview }) {
  useUiLanguage()

  const {
    users = 0,
    domains = 0,
    mailboxes = 0,
    storageBytes = 0,
    activeUsers = 0,
    activeMailboxes = 0,
    aliases = 0,
    unreadMessages = 0,
  } = overview ?? {}
  const metrics = [
    { label: "用户", value: users, icon: Users },
    { label: "域名", value: domains, icon: Globe2 },
    { label: "邮箱账号", value: mailboxes, icon: Mailbox },
    { label: "存储", value: formatBytes(storageBytes), icon: HardDrive },
    { label: "活跃用户", value: activeUsers, icon: UserCheck },
    { label: "活跃邮箱", value: activeMailboxes, icon: MailCheck },
    { label: "别名转发", value: aliases, icon: Copy },
    { label: "未读邮件", value: unreadMessages, icon: Mail },
  ]
  return (
    <Card
      className="@container mb-4 overflow-hidden sm:mb-5"
      aria-hidden={!overview}
      data-overview-kpi
    >
      <div className="grid grid-cols-2 @min-[36rem]:grid-cols-4">
        {metrics.map((metric, index) => (
          <div
            key={metric.label}
            data-overview-metric
            className={cn(
              "min-w-0 border-border/80 px-3 py-2.5 @min-[36rem]:p-4 @min-[50rem]:px-5",
              index < 4 && "bg-stats-soft/50",
              index % 2 === 1 && "border-l",
              index % 4 !== 0 && "@min-[36rem]:border-l",
              index >= 2 && "border-t",
              index < 4 && "@min-[36rem]:border-t-0"
            )}
          >
            <div className="flex items-center justify-between gap-2 text-xs font-medium leading-5 text-muted-foreground @min-[50rem]:text-sm">
              {uiText(metric.label)}
              <metric.icon aria-hidden="true" className="size-4 shrink-0 text-stats-strong" />
            </div>
            {overview ? (
              <div className="mt-1 text-xl font-semibold tracking-tight tabular-nums wrap-anywhere @min-[50rem]:text-2xl">
                {typeof metric.value === "string" ? metric.value : uiText("{0}", [metric.value])}
              </div>
            ) : (
              <div className="mt-1 flex h-7 items-center @min-[50rem]:h-8">
                <Skeleton className="h-5 w-1/2 bg-border" />
              </div>
            )}
          </div>
        ))}
      </div>
    </Card>
  )
}

function setupChecklist(
  overview: AdminOverview | undefined,
  domains: Domain[],
  settings?: SystemSettings
) {
  const hasDomain = domains.length > 0
  const dnsReady = domains.some((domain) => domain.dnsStatus === "ok")
  const hasMailbox = (overview?.activeMailboxes || 0) > 0
  const hasMail = (overview?.messages || 0) > 0
  return [
    {
      key: "domain",
      title: uiText("添加邮件域名"),
      detail: hasDomain
        ? uiText("{0} 个域名已添加", [domains.length])
        : "先添加 example.com 这样的邮件域名",
      done: hasDomain,
      section: "domains" as Section,
    },
    {
      key: "dns",
      title: uiText("完成 DNS 检测"),
      detail: dnsReady ? "至少一个域名 DNS 正常" : "配置 MX、SPF、DKIM、DMARC 后执行检测",
      done: dnsReady,
      section: "domains" as Section,
    },
    {
      key: "mailbox",
      title: uiText("添加邮箱"),
      detail: hasMailbox
        ? uiText("{0} 个活跃邮箱", [overview?.activeMailboxes || 0])
        : "给超级管理员或普通用户创建第一个邮箱",
      done: hasMailbox,
      section: "mailboxes" as Section,
    },
    {
      key: "smtp",
      title: uiText("确认发信链路"),
      detail: settings?.smtpHost
        ? uiText("内置 Postfix：{0}:{1}", [settings.smtpHost, settings.smtpPort])
        : "默认使用内置 Postfix",
      done: true,
      section: "settings" as Section,
    },
    {
      key: "mail",
      title: uiText("完成收发测试"),
      detail: hasMail
        ? uiText("{0} 封邮件已入库", [overview?.messages || 0])
        : "发送或接收一封测试邮件",
      done: hasMail,
      section: "messages" as Section,
    },
  ]
}

// 只分页展示 DNS。首次配置仍核对完整目录，其他概览请求完成时无需重绘整页域名。
const OverviewDomains = React.memo(function OverviewDomains({ domains }: { domains: Domain[] }) {
  useUiLanguage()
  const [page, setPage] = React.useState(1)
  const slice = paginateSlice(domains, page)
  React.useEffect(() => setPage(slice.page), [slice.page])
  return (
    <div className="space-y-2">
      <div className="text-xs font-semibold tracking-wide text-muted-foreground">
        {uiText("DNS 状态")}
      </div>
      {slice.rows.length > 0 && (
        <div className="divide-y divide-border/70 rounded-lg border border-border/80">
          {slice.rows.map((domain) => (
            <DomainBadgeRow key={domain.id} domain={domain} />
          ))}
        </div>
      )}
      {domains.length === 0 && <Empty text={uiText("暂无域名")} />}
      <PaginationBar
        page={slice.page}
        totalPages={slice.totalPages}
        totalItems={domains.length}
        onPageChange={setPage}
      />
    </div>
  )
})

function DomainBadgeRow({ domain }: { domain: Domain }) {
  return (
    <div className="flex flex-wrap items-center justify-between gap-x-2 gap-y-1.5 px-3 py-2.5 text-sm">
      <span className="min-w-0 max-w-full wrap-anywhere font-medium">{domain.name}</span>
      <StatusBadge tone={dnsTone(domain.dnsStatus)} className="shrink-0">
        {dnsStatusLabel(domain.dnsStatus)}
      </StatusBadge>
    </div>
  )
}
