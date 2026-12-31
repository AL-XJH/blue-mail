import * as React from "react"
import { CircleAlert, MailCheck, MailX, Trash2 } from "lucide-react"
import { ConfirmDialog } from "@/components/confirm-dialog"
import { MailStatistics } from "@/components/mail-statistics"
import { EmptyState } from "@/components/profile-fields"
import { StatsSummary } from "@/components/profile-stats-summary"
import { RefreshIcon } from "@/components/refresh-icon"
import { Button } from "@/components/ui/button"
import { Card, CardContent, CardHeader, CardTitle } from "@/components/ui/card"
import { DirectorySelect } from "@/components/ui/directory-select"
import { Skeleton } from "@/components/ui/skeleton"
import type { api, Mailbox, MailStats } from "@/lib/api"
import { uiText, useLanguage as useUiLanguage } from "@/lib/language"
import { folderLabel } from "@/lib/profile-helpers"
import { cn } from "@/lib/utils"

type CleanupConfirmation = {
  title: string
  description: string
  confirmText: string
  destructive: boolean
  onConfirm: () => void
}

export default function StatsSection({
  stats,
  mailbox,
  mailboxes,
  onMailboxChange,
  directoryLoading,
  directoryFailed,
  loading,
  failed,
  onRefresh,
  canCleanup,
  cleanupPending,
  onCleanup,
}: {
  stats?: MailStats
  mailbox?: Mailbox
  mailboxes: Mailbox[]
  onMailboxChange: (id: string) => void
  directoryLoading: boolean
  directoryFailed: boolean
  loading: boolean
  failed: boolean
  onRefresh: () => Promise<unknown>
  canCleanup: boolean
  cleanupPending: boolean
  onCleanup: (payload: Parameters<typeof api.cleanupMail>[0]) => void
}) {
  useUiLanguage()

  const [refreshing, setRefreshing] = React.useState(false)
  const canRefresh = !!mailbox || (directoryFailed && !directoryLoading)
  const directoryFailure =
    directoryFailed &&
    uiText(mailbox ? "邮箱列表刷新失败，当前显示上次加载的账号" : "邮箱账号加载失败，请刷新重试")
  const statsFailure =
    mailbox &&
    failed &&
    uiText(stats ? "统计刷新失败，当前显示上次结果" : "统计加载失败，请刷新重试")
  async function refresh() {
    if (refreshing || !canRefresh) return
    setRefreshing(true)
    try {
      await Promise.all([onRefresh(), new Promise((resolve) => window.setTimeout(resolve, 500))])
    } finally {
      setRefreshing(false)
    }
  }
  return (
    <div className="@container space-y-4" data-blue-mail-i18n-ignore>
      <div className="flex flex-wrap items-center gap-2">
        <DirectorySelect
          value={mailbox?.id || ""}
          onValueChange={onMailboxChange}
          items={mailboxes}
          itemLabel={(item) => item.address}
          placeholder={uiText("未选择邮箱")}
          disabled={mailboxes.length === 0}
          triggerClassName="min-w-0 grow basis-32 gap-2 @lg:max-w-md [&>span]:truncate [&>svg]:shrink-0"
          aria-label={uiText("选择邮箱")}
        />
        <Button
          variant="outline"
          className="ml-auto min-w-0 max-w-full"
          onClick={() => void refresh()}
          disabled={refreshing || !canRefresh}
        >
          <RefreshIcon active={refreshing} />
          <span className="truncate">{refreshing ? uiText("刷新中...") : uiText("刷新")}</span>
        </Button>
      </div>
      {(directoryFailure || statsFailure) && (
        <div
          role="alert"
          className={cn(
            "flex items-center gap-3 rounded-lg border p-4 text-sm",
            mailbox && (!failed || stats)
              ? "border-warning-border bg-warning-soft text-warning-strong"
              : "border-destructive/30 bg-destructive/5 text-destructive"
          )}
        >
          <CircleAlert aria-hidden="true" className="size-4 shrink-0" />
          <div>
            {directoryFailure && <p>{directoryFailure}</p>}
            {statsFailure && <p>{statsFailure}</p>}
          </div>
        </div>
      )}
      {!mailbox ? (
        directoryLoading ? (
          <p role="status" className="text-sm text-muted-foreground">
            {uiText("正在加载邮箱账号...")}
          </p>
        ) : directoryFailed ? null : (
          <EmptyState text="暂无邮箱账号" />
        )
      ) : failed && !stats ? null : loading || !stats ? (
        <div role="status" aria-busy="true" className="space-y-4">
          <span className="sr-only">{uiText("正在加载统计数据...")}</span>
          <StatsSummary loading />
          <Card aria-hidden="true">
            <CardHeader>
              <Skeleton className="h-5 w-24" />
            </CardHeader>
            <CardContent className="space-y-5">
              {["w-4/5", "w-1/2", "w-1/3"].map((width) => (
                <div key={width} className="space-y-2">
                  <Skeleton className="h-4 w-16" />
                  <Skeleton className={cn("h-2", width)} />
                </div>
              ))}
            </CardContent>
          </Card>
        </div>
      ) : (
        <>
          {stats.totalMessages > 0 && <StatsSummary stats={stats} />}
          <MailStatistics stats={stats} folderLabel={folderLabel} />
          {canCleanup && (
            <CleanupSection
              key={mailbox.id}
              mailbox={mailbox}
              stats={stats}
              pending={cleanupPending}
              disabled={failed}
              onCleanup={onCleanup}
            />
          )}
        </>
      )}
    </div>
  )
}

function CleanupSection({
  mailbox,
  stats,
  pending,
  disabled,
  onCleanup,
}: {
  mailbox?: Mailbox
  stats?: MailStats
  pending: boolean
  disabled: boolean
  onCleanup: (payload: Parameters<typeof api.cleanupMail>[0]) => void
}) {
  useUiLanguage()

  const folderStats = (role: string) => stats?.byFolder?.find((item) => item.role === role)
  const inboxStats = folderStats("inbox")
  const readInboxCount =
    inboxStats && inboxStats.count > inboxStats.unread
      ? inboxStats.count - inboxStats.unread
      : undefined
  const spamCount = folderStats("spam")?.count
  const trashCount = folderStats("trash")?.count
  const [pendingConfirm, setPendingConfirm] = React.useState<CleanupConfirmation | null>(null)
  function confirmCleanup(
    target: "empty-trash" | "empty-spam" | "archive-read-inbox",
    title: string,
    destructive = false,
    note?: string
  ) {
    if (pending || disabled || !mailbox) return
    setPendingConfirm({
      title,
      description: [uiText("将对 {0} 执行此清理操作。", [mailbox.address]), note]
        .filter(Boolean)
        .join(" "),
      confirmText: destructive ? "确认清空" : "确认处理",
      destructive,
      onConfirm: () => {
        if (pending) return
        onCleanup({ target, mailboxId: mailbox.id })
        setPendingConfirm(null)
      },
    })
  }
  return (
    <div className="space-y-6">
      <Card>
        <CardHeader className="p-4 @sm:p-6">
          <CardTitle>{uiText("清理当前邮箱")}</CardTitle>
        </CardHeader>
        <CardContent className="grid gap-3 px-4 pb-4 @sm:px-6 @sm:pb-6 @min-[42rem]:grid-cols-3">
          <CleanupButton
            icon={<MailCheck className="h-4 w-4" />}
            title={uiText("归档已读收件箱")}
            detail={
              readInboxCount !== undefined ? uiText("{0} 封已读", [readInboxCount]) : undefined
            }
            disabled={!mailbox || pending || disabled}
            onClick={() => confirmCleanup("archive-read-inbox", "归档已读收件箱？")}
          />
          <CleanupButton
            icon={<MailX className="h-4 w-4" />}
            title={uiText("清空垃圾邮件")}
            detail={spamCount !== undefined ? uiText("{0} 封邮件", [spamCount]) : undefined}
            danger
            disabled={!mailbox || pending || disabled}
            onClick={() => confirmCleanup("empty-spam", "清空垃圾邮件？", true)}
          />
          <CleanupButton
            icon={<Trash2 className="h-4 w-4" />}
            title={uiText("清空回收站")}
            detail={trashCount !== undefined ? uiText("{0} 封邮件", [trashCount]) : undefined}
            danger
            disabled={!mailbox || pending || disabled}
            onClick={() =>
              confirmCleanup(
                "empty-trash",
                "清空回收站？",
                true,
                uiText("外部导入的邮件只删除本地副本，原邮箱中的邮件不会被删除。")
              )
            }
          />
        </CardContent>
      </Card>
      <ConfirmDialog
        open={!!pendingConfirm}
        title={pendingConfirm?.title || ""}
        description={pendingConfirm?.description}
        confirmText={pendingConfirm?.confirmText || uiText("确认")}
        destructive={!!pendingConfirm?.destructive}
        pending={pending}
        confirmDisabled={disabled}
        onOpenChange={(open) => {
          if (!open) setPendingConfirm(null)
        }}
        onConfirm={() => pendingConfirm?.onConfirm()}
      />
    </div>
  )
}

function CleanupButton({
  icon,
  title,
  detail,
  danger,
  disabled,
  onClick,
}: {
  icon: React.ReactNode
  title: string
  detail?: string
  danger?: boolean
  disabled: boolean
  onClick: () => void
}) {
  useUiLanguage()

  return (
    <Button
      variant="outline"
      className={cn(
        "h-auto min-w-0 items-center justify-start gap-3 p-3 text-left font-normal whitespace-normal shadow-none @min-[42rem]:p-4",
        danger
          ? "border-destructive/25 bg-destructive/5 hover:border-destructive/40 hover:bg-destructive/10"
          : "border-stats/30 bg-stats-soft/50 hover:border-stats/60 hover:bg-stats-soft"
      )}
      disabled={disabled}
      onClick={onClick}
    >
      <div
        className={cn(
          "shrink-0 rounded-lg p-2",
          danger ? "bg-destructive/10 text-destructive" : "bg-stats-soft text-stats-strong"
        )}
      >
        {icon}
      </div>
      <div className="min-w-0">
        <div className={cn("text-sm font-medium", danger && "text-destructive")}>
          {uiText(title)}
        </div>
        {detail && (
          <div className="mt-0.5 text-xs font-normal tabular-nums text-muted-foreground">
            {detail}
          </div>
        )}
      </div>
    </Button>
  )
}
