import * as React from "react"
import { MailCheck, MailX, RefreshCcw, Trash2 } from "lucide-react"
import { ConfirmDialog } from "@/components/confirm-dialog"
import { MailStatistics } from "@/components/mail-statistics"
import { EmptyState } from "@/components/profile-fields"
import { StatsSummary } from "@/components/profile-stats-summary"
import { Button } from "@/components/ui/button"
import { Card, CardContent, CardHeader, CardTitle } from "@/components/ui/card"
import { DirectorySelect } from "@/components/ui/directory-select"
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
  loading: boolean
  failed: boolean
  onRefresh: () => Promise<unknown>
  canCleanup: boolean
  cleanupPending: boolean
  onCleanup: (payload: Parameters<typeof api.cleanupMail>[0]) => void
}) {
  useUiLanguage()

  const [refreshing, setRefreshing] = React.useState(false)
  async function refresh() {
    if (refreshing) return
    setRefreshing(true)
    try {
      await Promise.all([onRefresh(), new Promise((resolve) => window.setTimeout(resolve, 500))])
    } finally {
      setRefreshing(false)
    }
  }
  return (
    <div className="space-y-6" data-blue-mail-i18n-ignore>
      <div className="flex items-center gap-2">
        <DirectorySelect
          value={mailbox?.id || ""}
          onValueChange={onMailboxChange}
          items={mailboxes}
          itemLabel={(item) => item.address}
          placeholder={uiText("未选择邮箱")}
          disabled={mailboxes.length === 0}
          triggerClassName="min-w-0 flex-1 sm:w-72 sm:flex-none"
          aria-label={uiText("选择邮箱")}
        />
        <Button
          variant="outline"
          className="ml-auto shrink-0"
          onClick={() => void refresh()}
          disabled={refreshing || !mailbox}
        >
          <RefreshCcw className={cn("h-4 w-4", refreshing && "animate-spin")} />
          {refreshing ? uiText("刷新中...") : uiText("刷新")}
        </Button>
      </div>
      {!mailbox ? (
        <EmptyState text={uiText("请先选择一个本地邮箱")} />
      ) : failed ? (
        <div
          role="alert"
          className="rounded-lg border border-destructive/30 p-6 text-sm text-destructive"
        >
          {uiText("统计加载失败，请刷新重试")}
        </div>
      ) : loading || !stats ? (
        <div
          role="status"
          className="rounded-lg bg-muted/30 p-12 text-center text-sm text-muted-foreground"
        >
          {uiText("正在加载统计数据...")}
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
  onCleanup,
}: {
  mailbox?: Mailbox
  stats?: MailStats
  pending: boolean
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
    if (pending || !mailbox) return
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
        <CardHeader>
          <CardTitle>{uiText("清理当前邮箱")}</CardTitle>
        </CardHeader>
        <CardContent className="grid gap-3 md:grid-cols-3">
          <CleanupButton
            icon={<MailCheck className="h-4 w-4" />}
            title={uiText("归档已读收件箱")}
            detail={
              readInboxCount !== undefined ? uiText("{0} 封已读", [readInboxCount]) : undefined
            }
            disabled={!mailbox || pending}
            onClick={() => confirmCleanup("archive-read-inbox", "归档已读收件箱？")}
          />
          <CleanupButton
            icon={<MailX className="h-4 w-4" />}
            title={uiText("清空垃圾邮件")}
            detail={spamCount !== undefined ? uiText("{0} 封邮件", [spamCount]) : undefined}
            danger
            disabled={!mailbox || pending}
            onClick={() => confirmCleanup("empty-spam", "清空垃圾邮件？", true)}
          />
          <CleanupButton
            icon={<Trash2 className="h-4 w-4" />}
            title={uiText("清空回收站")}
            detail={trashCount !== undefined ? uiText("{0} 封邮件", [trashCount]) : undefined}
            danger
            disabled={!mailbox || pending}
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
        "h-auto items-start justify-start gap-3 p-4 text-left font-normal shadow-none",
        danger
          ? "border-destructive/25 bg-destructive/5 hover:border-destructive/40 hover:bg-destructive/10"
          : "border-border/70 bg-muted/20 hover:border-border hover:bg-muted/40"
      )}
      disabled={disabled}
      onClick={onClick}
    >
      <div
        className={cn(
          "mt-0.5 rounded-lg p-2",
          danger ? "bg-destructive/10 text-destructive" : "bg-muted text-muted-foreground"
        )}
      >
        {icon}
      </div>
      <div className="min-w-0">
        <div className={cn("text-sm font-medium", danger && "text-destructive")}>
          {uiText(title)}
        </div>
        {detail && <div className="mt-0.5 text-xs font-normal text-muted-foreground">{detail}</div>}
      </div>
    </Button>
  )
}
