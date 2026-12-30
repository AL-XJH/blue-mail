import React, { useState } from "react"
import { HardDrive, Inbox } from "lucide-react"
import type { MailStats } from "@/lib/api"
import { uiText, useLanguage } from "@/lib/language"
import { cn, formatBytes } from "@/lib/utils"
import { Button } from "@/components/ui/button"
import { Card, CardContent, CardHeader, CardTitle } from "@/components/ui/card"
import { Badge } from "@/components/ui/badge"

export function MailStatistics({
  stats,
  folderLabel,
}: {
  stats: MailStats
  folderLabel: (folder: string) => string
}) {
  const [language] = useLanguage()
  const [metric, setMetric] = useState<"count" | "bytes">("count")
  // Intl formatters are expensive to construct; this panel formats ~9 values
  // per render and re-renders on every metric toggle.
  const numberFormat = React.useMemo(() => new Intl.NumberFormat(language), [language])
  const percentFormat = React.useMemo(
    () => new Intl.NumberFormat(language, { style: "percent", maximumFractionDigits: 1 }),
    [language]
  )
  const number = (value: number) => numberFormat.format(value)
  const percent = (value: number) => percentFormat.format(value)
  const folders = [...stats.byFolder]
    // 空文件夹不占「分布」的版面：生产上本地文件夹可能有一串 0 封 0 B
    // 的默认目录，会把左栏拉得很长，右侧两张卡之间留下大块空白。
    .filter((folder) => folder.count > 0 || folder.bytes > 0)
    .sort((a, b) => b[metric] - a[metric])
  const total = stats.totalMessages
  const read = Math.max(0, total - stats.unreadMessages)
  const readRatio = total > 0 ? read / total : 0
  const quotaRatio = stats.quotaBytes > 0 ? stats.storageBytes / stats.quotaBytes : 0
  const max = Math.max(1, ...folders.map((folder) => folder[metric]))
  const averageSize = total > 0 ? formatBytes(stats.storageBytes / total) : "—"
  // 空邮箱不画 0% 圆环和四条全 0 的图表：没有数据时只留一处说明，
  // 避免同一句「暂无邮件数据」在两张卡里重复出现。
  if (total === 0) {
    return (
      <Card className="overflow-hidden" data-stats-empty>
        <CardContent className="flex flex-col items-center justify-center gap-2 py-4 text-center">
          <span className="flex h-10 w-10 items-center justify-center rounded-lg border border-border/70 bg-muted/40 text-muted-foreground">
            <Inbox className="h-5 w-5" aria-hidden />
          </span>
          <p className="text-sm text-muted-foreground">{uiText("暂无邮件数据")}</p>
          {stats.quotaBytes > 0 && (
            <p className="text-xs tabular-nums text-muted-foreground">
              {uiText("存储用量")} {formatBytes(stats.storageBytes)} /{" "}
              {formatBytes(stats.quotaBytes)}
            </p>
          )}
        </CardContent>
      </Card>
    )
  }
  return (
    <div className="@container/stats" data-blue-mail-i18n-ignore>
      <div
        className="grid grid-cols-1 items-start gap-4 @[48rem]/stats:grid-cols-[minmax(0,1fr)_19rem]"
        data-stats-split
      >
        <Card className="@container/folders">
          <CardHeader className="flex-row flex-wrap items-center justify-between gap-2 space-y-0 p-4">
            <CardTitle>{uiText("文件夹分布")}</CardTitle>
            <div
              className="flex gap-0.5 rounded-lg border border-border/70 bg-muted/50 p-0.5"
              role="group"
              aria-label={uiText("统计指标")}
            >
              <Button
                size="sm"
                variant="ghost"
                aria-pressed={metric === "count"}
                onClick={() => setMetric("count")}
                className={cn(
                  "h-7 px-2",
                  metric === "count"
                    ? "border-stats/30 bg-stats-soft text-stats-strong hover:bg-stats-soft/80 hover:text-stats-strong"
                    : "text-muted-foreground hover:text-foreground"
                )}
              >
                {uiText("邮件数量")}
              </Button>
              <Button
                size="sm"
                variant="ghost"
                aria-pressed={metric === "bytes"}
                onClick={() => setMetric("bytes")}
                className={cn(
                  "h-7 px-2",
                  metric === "bytes"
                    ? "border-stats/30 bg-stats-soft text-stats-strong hover:bg-stats-soft/80 hover:text-stats-strong"
                    : "text-muted-foreground hover:text-foreground"
                )}
              >
                {uiText("存储用量")}
              </Button>
            </div>
          </CardHeader>
          <CardContent className="space-y-4 px-4 pb-4">
            {folders.length === 0 ? (
              <div className="py-12 text-center text-sm text-muted-foreground">
                {uiText("暂无邮件数据")}
              </div>
            ) : (
              folders.map((folder) => {
                const primary =
                  metric === "count"
                    ? uiText("{0} 封", [number(folder.count)])
                    : formatBytes(folder.bytes)
                const secondary =
                  metric === "count"
                    ? formatBytes(folder.bytes)
                    : uiText("{0} 封", [number(folder.count)])
                return (
                  <div key={folder.folder} className="space-y-2" data-folder-row>
                    <div className="flex items-baseline justify-between gap-3 text-sm">
                      <div className="flex min-w-0 flex-col gap-0.5 @[25rem]/folders:flex-row @[25rem]/folders:items-baseline @[25rem]/folders:gap-2">
                        <span className="truncate font-medium">{folderLabel(folder.folder)}</span>
                        {folder.unread > 0 && (
                          <span className="shrink-0 text-xs tabular-nums text-muted-foreground">
                            {uiText("未读 {0}", [number(folder.unread)])}
                          </span>
                        )}
                      </div>
                      <div className="flex shrink-0 flex-col items-end gap-0.5 tabular-nums @[25rem]/folders:flex-row @[25rem]/folders:items-baseline @[25rem]/folders:gap-2">
                        <span className="font-semibold">{primary}</span>
                        <span className="text-xs text-muted-foreground">{secondary}</span>
                      </div>
                    </div>
                    <div
                      className="h-2 overflow-hidden rounded-full bg-foreground/10 dark:bg-foreground/15"
                      aria-hidden
                    >
                      <div
                        key={`${folder.folder}:${metric}`}
                        className="stats-bar-grow h-full rounded-full bg-stats"
                        style={{ width: `${(folder[metric] / max) * 100}%` }}
                      />
                    </div>
                  </div>
                )
              })
            )}
          </CardContent>
        </Card>
        <div className="grid grid-cols-1 content-start gap-4 @[38rem]/stats:grid-cols-2 @[48rem]/stats:grid-cols-1">
          <Card className="@container/read" data-read-state-card>
            <CardHeader className="p-4 pb-3">
              <CardTitle>{uiText("阅读状态")}</CardTitle>
            </CardHeader>
            <CardContent className="px-4 pb-4">
              <div className="flex flex-wrap items-center justify-center gap-3">
                <div className="relative size-28 shrink-0 @[22rem]/read:size-32">
                  <svg viewBox="0 0 120 120" className="h-full w-full -rotate-90" aria-hidden>
                    <circle
                      cx="60"
                      cy="60"
                      r="50"
                      fill="none"
                      stroke="currentColor"
                      strokeWidth="10"
                      data-ring-track
                      className="text-foreground/25 dark:text-foreground/35"
                    />
                    <circle
                      cx="60"
                      cy="60"
                      r="50"
                      fill="none"
                      stroke="currentColor"
                      strokeWidth="10"
                      pathLength="100"
                      strokeDasharray={`${readRatio * 100} 100`}
                      data-stats-fill
                      className="text-stats transition-[stroke-dasharray] motion-reduce:transition-none"
                    />
                  </svg>
                  <div className="absolute inset-0 flex flex-col items-center justify-center">
                    <span className="text-xl font-semibold tabular-nums">{percent(readRatio)}</span>
                    <span className="mt-0.5 text-[11px] text-muted-foreground">
                      {uiText("已读比例")}
                    </span>
                  </div>
                </div>
                <dl className="flex-[1_1_8rem] space-y-2 whitespace-nowrap text-sm">
                  <div className="flex items-baseline justify-between gap-2">
                    <dt className="flex items-center gap-2 text-muted-foreground">
                      <span
                        data-stats-fill
                        className="h-1.5 w-1.5 rounded-full bg-stats"
                        aria-hidden
                      />
                      {uiText("已读")}
                    </dt>
                    <dd className="font-medium tabular-nums">{number(read)}</dd>
                  </div>
                  <div className="flex items-baseline justify-between gap-2">
                    <dt className="flex items-center gap-2 text-muted-foreground">
                      <span
                        className="h-1.5 w-1.5 rounded-full bg-foreground/25 dark:bg-foreground/35"
                        aria-hidden
                      />
                      {uiText("未读")}
                    </dt>
                    <dd className="font-medium tabular-nums">{number(stats.unreadMessages)}</dd>
                  </div>
                </dl>
              </div>
            </CardContent>
          </Card>
          <Card>
            <CardHeader className="flex-row items-center justify-between space-y-0 p-4 pb-3">
              <CardTitle>{uiText("存储用量")}</CardTitle>
              <HardDrive className="h-4 w-4 text-muted-foreground" aria-hidden />
            </CardHeader>
            <CardContent className="space-y-3 px-4 pb-4">
              <div className="flex flex-wrap items-baseline justify-between gap-2">
                <div className="text-xl font-semibold tabular-nums">
                  {formatBytes(stats.storageBytes)}
                  {stats.quotaBytes > 0 && (
                    <span className="ml-1.5 text-xs font-normal text-muted-foreground">
                      / {formatBytes(stats.quotaBytes)}
                    </span>
                  )}
                </div>
                <Badge
                  variant={quotaRatio >= 0.9 ? "destructive" : "secondary"}
                  className="tabular-nums"
                >
                  {stats.quotaBytes > 0 ? percent(quotaRatio) : uiText("未设置容量上限")}
                </Badge>
              </div>
              {stats.quotaBytes > 0 && (
                <div
                  className="h-2 overflow-hidden rounded-full bg-foreground/10 dark:bg-foreground/15"
                  aria-hidden
                >
                  <div
                    data-stats-fill
                    className={cn(
                      "h-full rounded-full transition-[width] motion-reduce:transition-none",
                      quotaRatio >= 0.9 ? "bg-destructive" : "bg-stats"
                    )}
                    style={{ width: `${Math.min(100, Math.max(0, quotaRatio * 100))}%` }}
                  />
                </div>
              )}
              <div className="text-xs tabular-nums text-muted-foreground">
                {uiText("平均邮件大小 {0}", [averageSize])}
              </div>
              <div className="flex flex-wrap items-center justify-between gap-2 border-t border-border/70 pt-3 text-sm">
                <span className="text-muted-foreground">{uiText("附件")}</span>
                <span className="tabular-nums">
                  {uiText("{0} 个 · {1}", [
                    number(stats.attachmentCount),
                    formatBytes(stats.attachmentBytes),
                  ])}
                </span>
              </div>
            </CardContent>
          </Card>
        </div>
      </div>
    </div>
  )
}
