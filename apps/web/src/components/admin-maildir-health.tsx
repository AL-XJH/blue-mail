import * as React from "react"
import { RefreshIcon } from "@/components/refresh-icon"
import { Button } from "@/components/ui/button"
import { Card, CardContent, CardHeader, CardTitle } from "@/components/ui/card"
import type { MaildirSyncHealth } from "@/lib/api"
import { uiText, useLanguage as useUiLanguage } from "@/lib/language"
import { errorMessage } from "@/lib/ui-errors"
import { formatDate } from "@/lib/utils"
import { StatusBadge } from "@/components/status-badge"
import { InfoLine, Empty } from "@/components/admin-fields"

export default function MaildirSyncHealthCard({
  health,
  loading,
  error,
  onRefresh,
  refreshing,
  updatedAt,
  fallbackRoot,
}: {
  health?: MaildirSyncHealth
  loading: boolean
  error: Error | null
  onRefresh: () => void
  refreshing: boolean
  updatedAt?: number
  fallbackRoot: string
}) {
  useUiLanguage()

  const root = health?.root || fallbackRoot
  const configured = health?.configured ?? !!root
  const currentRun = health?.currentRun
  const lastRun = health?.lastRun
  const counters = lastRun?.counts || health?.summary
  const recentErrors = health?.recentErrors || []
  const status = health?.running ? "running" : lastRun?.status || (configured ? "idle" : "disabled")
  return (
    <Card>
      <CardHeader>
        <div className="flex flex-col gap-3 sm:flex-row sm:flex-wrap sm:items-center sm:justify-between">
          <div className="min-w-0 space-y-1 sm:basis-48 sm:grow">
            <CardTitle>{uiText("Maildir 同步健康")}</CardTitle>
            <div className="break-all text-xs text-muted-foreground">
              {root || uiText("未配置 Maildir 根目录")}
            </div>
          </div>
          <div className="flex min-w-0 flex-wrap items-center gap-2 wrap-anywhere">
            <StatusBadge className="max-w-full" tone={configured ? "success" : "muted"}>
              {configured ? uiText("已配置") : uiText("未配置")}
            </StatusBadge>
            {health && !error && (
              <StatusBadge
                className="max-w-full"
                tone={health?.running ? "success" : health?.workerStarted ? "warning" : "muted"}
              >
                {health?.running
                  ? uiText("运行中")
                  : health?.workerStarted
                    ? uiText("worker 已启动")
                    : uiText("worker 未启动")}
              </StatusBadge>
            )}
            <Button
              type="button"
              variant="outline"
              size="sm"
              className="min-w-0 max-w-full"
              onClick={onRefresh}
              disabled={loading || refreshing}
            >
              <RefreshIcon active={refreshing} />
              <span className="truncate">{uiText("刷新")}</span>
            </Button>
          </div>
        </div>
      </CardHeader>
      <CardContent className="space-y-4">
        {error && (
          <div className="rounded-lg border border-destructive/30 bg-destructive/10 px-3 py-2 text-sm text-destructive">
            {queryErrorMessage(error)}
            {health && (
              <div className="mt-1">
                {updatedAt
                  ? uiText("当前显示上次读取结果：{0}", [
                      formatDate(new Date(updatedAt).toISOString()),
                    ])
                  : uiText("当前显示上次读取结果")}
              </div>
            )}
          </div>
        )}
        {health ? (
          <>
            <div className="grid gap-3 md:grid-cols-2 xl:grid-cols-4">
              <InfoLine
                label={uiText(error ? "上次状态" : "当前状态")}
                value={<MaildirStatusBadge status={status} />}
              />
              <InfoLine
                label={uiText("最近开始")}
                value={formatOptionalDate(currentRun?.startedAt || lastRun?.startedAt)}
              />
              <InfoLine
                label={uiText("最近结束")}
                value={
                  lastRun?.finishedAt
                    ? formatOptionalDate(lastRun.finishedAt)
                    : currentRun
                      ? "进行中"
                      : "-"
                }
              />
              <InfoLine
                label={uiText(error ? "上次读取时耗时" : "最近耗时")}
                value={formatRunDuration(currentRun, lastRun, error ? updatedAt || 0 : undefined)}
              />
              <InfoLine
                label={uiText("扫描间隔")}
                value={health?.scanSeconds ? uiText("{0} 秒", [health.scanSeconds]) : "-"}
              />
              <InfoLine label={uiText("下次运行")} value={formatOptionalDate(health?.nextRunAt)} />
              <InfoLine
                label={uiText("最后错误")}
                value={
                  lastRun?.error || health?.lastError
                    ? uiText(errorMessage(lastRun?.error || health?.lastError))
                    : "-"
                }
              />
              <InfoLine label={uiText("错误数")} value={counterValue(counters, "fileErrors")} />
            </div>
            <div className="grid gap-3 sm:grid-cols-2 lg:grid-cols-4">
              {maildirCounterRows(counters).map((item) => (
                <InfoBox key={item.key} label={uiText(item.label)} value={item.value} />
              ))}
            </div>
            <div className="space-y-2">
              <div className="text-sm font-medium">{uiText("最近错误")}</div>
              {recentErrors.length === 0 && (
                <Empty
                  state={loading ? "loading" : "empty"}
                  text={loading ? "正在读取同步状态..." : "暂无同步错误"}
                />
              )}
              {recentErrors.length > 0 && (
                <div className="space-y-2">
                  {recentErrors.slice(0, 5).map((item, index) => (
                    <div
                      key={`${item}-${index}`}
                      className="rounded-lg bg-destructive/5 px-3 py-2 text-sm"
                    >
                      <div className="break-words text-destructive">
                        {uiText(errorMessage(item))}
                      </div>
                    </div>
                  ))}
                </div>
              )}
            </div>
          </>
        ) : !error ? (
          <Empty
            state={loading || refreshing ? "loading" : "empty"}
            text={loading || refreshing ? "正在读取同步状态..." : "尚未读取同步状态"}
          />
        ) : null}
      </CardContent>
    </Card>
  )
}

function MaildirStatusBadge({ status }: { status: string }) {
  useUiLanguage()

  const normalized = status.toLowerCase()
  if (normalized === "running") return <StatusBadge tone="info">{uiText("运行中")}</StatusBadge>
  if (["ok", "success", "succeeded"].includes(normalized))
    return <StatusBadge tone="success">{uiText("正常")}</StatusBadge>
  if (normalized === "idle") return <StatusBadge tone="muted">{uiText("等待下次扫描")}</StatusBadge>
  if (normalized === "partial")
    return <StatusBadge tone="warning">{uiText("部分成功")}</StatusBadge>
  if (["error", "failed", "failure"].includes(normalized))
    return <StatusBadge tone="danger">{uiText("失败")}</StatusBadge>
  if (["disabled", "not_configured"].includes(normalized))
    return <StatusBadge tone="muted">{uiText("未启用")}</StatusBadge>
  return <StatusBadge tone="muted">{status || "-"}</StatusBadge>
}

function maildirCounterRows(counters?: Record<string, number | undefined>) {
  return [
    {
      key: "directoriesChecked",
      label: "检查目录",
      value: counterValue(counters, "directoriesChecked"),
    },
    {
      key: "directoriesScanned",
      label: "扫描目录",
      value: counterValue(counters, "directoriesScanned"),
    },
    { key: "filesScanned", label: "扫描文件", value: counterValue(counters, "filesScanned") },
    { key: "imported", label: "导入", value: counterValue(counters, "imported") },
    { key: "backfilled", label: "回填", value: counterValue(counters, "backfilled") },
    { key: "cleaned", label: "清理", value: counterValue(counters, "cleaned") },
    { key: "fileErrors", label: "文件错误", value: counterValue(counters, "fileErrors") },
  ]
}

function counterValue(counters: Record<string, number | undefined> | undefined, key: string) {
  return Number(counters?.[key] || 0)
}

function formatOptionalDate(value?: string) {
  return value ? formatDate(value) || "-" : "-"
}

function formatDuration(value?: number) {
  if (value == null || !Number.isFinite(value)) return "-"
  if (value < 1000) return `${value} ms`
  return uiText("{0} 秒", [(value / 1000).toFixed(value < 10_000 ? 1 : 0)])
}

function formatRunDuration(
  currentRun?: MaildirSyncHealth["currentRun"],
  lastRun?: MaildirSyncHealth["lastRun"],
  snapshotTime?: number
) {
  if (currentRun) {
    const startedAt = Date.parse(currentRun.startedAt)
    if (snapshotTime !== undefined)
      return formatDuration(
        snapshotTime > 0 && Number.isFinite(startedAt)
          ? Math.max(0, snapshotTime - startedAt)
          : currentRun.durationMs
      )
    if (Number.isFinite(startedAt)) {
      return uiText("进行中 {0}", [formatDuration(Math.max(0, Date.now() - startedAt))])
    }
  }
  return formatDuration(lastRun?.durationMs)
}

// 渲染时翻译；不透传原始异常信息，未知错误交给 errorMessage 降级为通用提示。
function queryErrorMessage(error: unknown) {
  return error instanceof Error ? errorMessage(error) : uiText("读取 Maildir 同步健康失败")
}

function InfoBox({ label, value }: { label: string; value: React.ReactNode }) {
  useUiLanguage()

  return (
    <div className="rounded-lg bg-muted/30 p-4">
      <div className="text-xl font-semibold tracking-tight tabular-nums sm:text-2xl">{value}</div>
      <div className="mt-1 text-xs text-muted-foreground">{uiText(label)}</div>
    </div>
  )
}
