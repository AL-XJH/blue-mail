import * as React from "react"
import { useQuery, useQueryClient } from "@tanstack/react-query"
import { RefreshCcw, TriangleAlert } from "lucide-react"
import { api, type BackupMaintenanceStatus, type BackupUploadJob } from "@/lib/api"
import { uiText, useLanguage } from "@/lib/language"
import { ApiError, errorMessage } from "@/lib/ui-errors"
import {
  backupMaintenanceElapsed,
  backupMaintenanceFinished as finished,
  backupMaintenanceMilestones,
  backupMaintenanceRequestId,
  backupMaintenanceStep,
} from "@/lib/backup-maintenance"
import { StatusBadge, type StatusTone } from "@/components/status-badge"
import { Button } from "@/components/ui/button"
import { Checkbox } from "@/components/ui/checkbox"
import {
  Dialog,
  DialogContent,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from "@/components/ui/dialog"
import { Input } from "@/components/ui/input"
import { Label } from "@/components/ui/label"
import { PasswordInput } from "@/components/ui/password-input"
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from "@/components/ui/select"

const MAINTENANCE_POLL_INTERVAL_MS = 3000
const MAINTENANCE_POLL_INTERVAL_SECONDS = MAINTENANCE_POLL_INTERVAL_MS / 1000
const MAINTENANCE_POLL_STOP_STATUSES = [401, 403, 404]

function maintenancePollingStopped(error: unknown) {
  return error instanceof ApiError && MAINTENANCE_POLL_STOP_STATUSES.includes(error.status)
}

function stateText(status?: BackupMaintenanceStatus) {
  switch (status?.state) {
    case "queued":
      return uiText("覆盖恢复已排队")
    case "preparing":
      return uiText("正在准备覆盖恢复")
    case "maintaining":
      return uiText("正在维护并覆盖恢复")
    case "succeeded":
      return uiText("覆盖恢复完成，请重新登录")
    case "failed":
      return uiText("覆盖恢复失败，请联系管理员检查")
    case "needsRecovery":
      return uiText("覆盖恢复需要人工恢复，请联系管理员")
    default:
      return uiText("覆盖恢复请求结果待确认")
  }
}

function stateTone(
  status: BackupMaintenanceStatus | undefined,
  disconnected: boolean,
  terminal: boolean
): StatusTone {
  if (disconnected && !terminal) return "warning"
  switch (status?.state) {
    case "succeeded":
      return "success"
    case "failed":
    case "needsRecovery":
      return "danger"
    case "queued":
    case "preparing":
    case "maintaining":
      return "info"
    default:
      return "muted"
  }
}

type MaintenanceAttempt = {
  requestId: string
  statusId: string
  sourceJobId: string
  planId: string
}
function pendingStorageKey(userId: string) {
  return `blue-mail:backup-maintenance-request:${userId}`
}

function savedAttempt(userId: string): MaintenanceAttempt | null {
  try {
    const value = JSON.parse(window.sessionStorage.getItem(pendingStorageKey(userId)) || "null")
    if (
      value &&
      /^[a-f0-9]{32}$/.test(value.statusId) &&
      /^[A-Za-z0-9_-]{16,80}$/.test(value.requestId) &&
      typeof value.sourceJobId === "string" &&
      value.sourceJobId.length <= 128 &&
      /^[A-Za-z0-9][A-Za-z0-9_-]{0,63}$/.test(value.planId)
    )
      return {
        requestId: value.requestId,
        statusId: value.statusId,
        sourceJobId: value.sourceJobId,
        planId: value.planId,
      }
  } catch {
    // A blocked or invalid storage entry must not prevent status queries in memory.
  }
  return null
}

export function BackupMaintenanceProgress({
  requestId,
  sourceJobId,
  status,
  disconnected,
  statusUnauthorized = false,
  receivedAt,
  fetching,
  submitting,
  polling = !finished(status),
  onRetry,
  onDismiss,
}: {
  requestId: string
  sourceJobId: string
  status?: BackupMaintenanceStatus
  disconnected: boolean
  statusUnauthorized?: boolean
  receivedAt?: number
  fetching: boolean
  submitting: boolean
  polling?: boolean
  onRetry: () => void
  onDismiss?: () => void
}) {
  const [language] = useLanguage()
  const [now, setNow] = React.useState(Date.now)
  const terminal = finished(status)
  React.useEffect(() => {
    if (terminal || disconnected) return
    const timer = window.setInterval(() => setNow(Date.now()), 1000)
    return () => window.clearInterval(timer)
  }, [terminal, disconnected])
  const step = backupMaintenanceStep(status)
  const updated = receivedAt || Date.parse(status?.updatedAt || "")
  const end = terminal ? Date.parse(status?.updatedAt || "") : disconnected ? updated : now
  const elapsed = backupMaintenanceElapsed(status?.createdAt, end)
  const stageElapsed = backupMaintenanceElapsed(status?.progress?.startedAt, end)
  const updatedText =
    Number.isFinite(updated) && updated > 0
      ? new Intl.DateTimeFormat(language, { dateStyle: "short", timeStyle: "medium" }).format(
          updated
        )
      : uiText("等待状态更新")
  return (
    <div className="space-y-3 rounded-md bg-muted/60 p-3" data-blue-mail-i18n-ignore>
      <div aria-live="polite" aria-atomic="true">
        <StatusBadge tone={stateTone(status, disconnected, terminal)}>
          {disconnected && !terminal ? uiText("状态连接已中断") : stateText(status)}
        </StatusBadge>
      </div>
      <dl className="grid gap-3 text-sm sm:grid-cols-2" aria-live="off">
        <div className="min-w-0 sm:col-span-2">
          <dt className="text-muted-foreground">
            {uiText(disconnected && !terminal ? "上次确认的阶段" : "当前阶段")}
          </dt>
          <dd className="font-medium">{uiText(step.label)}</dd>
        </div>
        <div>
          <dt className="text-muted-foreground">
            {uiText(disconnected && !terminal ? "上次确认时耗时" : "总耗时")}
          </dt>
          <dd className="font-mono tabular-nums">{elapsed || uiText("等待状态更新")}</dd>
        </div>
        <div>
          <dt className="text-muted-foreground">{uiText("最近查询成功")}</dt>
          <dd>{updatedText}</dd>
        </div>
        {stageElapsed && !terminal && (
          <div>
            <dt className="text-muted-foreground">
              {uiText(disconnected ? "上次确认的阶段耗时" : "当前阶段耗时")}
            </dt>
            <dd className="font-mono tabular-nums">{stageElapsed}</dd>
          </div>
        )}
      </dl>
      {step.milestone >= 0 && (
        <ol className="grid gap-2 text-sm sm:grid-cols-2" aria-label={uiText("恢复进度")}>
          {backupMaintenanceMilestones.map((label, index) => {
            const complete = status?.state === "succeeded" || index < step.milestone
            const current = status?.state !== "succeeded" && index === step.milestone
            return (
              <li
                key={label}
                aria-current={current ? "step" : undefined}
                className="flex items-start gap-2"
              >
                <span
                  aria-hidden="true"
                  className={`flex size-5 shrink-0 items-center justify-center rounded-full border text-xs ${complete || current ? "border-foreground bg-foreground text-background" : "text-muted-foreground"}`}
                >
                  {complete ? "✓" : index + 1}
                </span>
                <span className={current ? "font-medium" : complete ? "" : "text-muted-foreground"}>
                  {uiText(label)}
                  <span className="sr-only">
                    {uiText(
                      complete
                        ? "已完成"
                        : current
                          ? disconnected
                            ? "上次确认的阶段"
                            : "当前阶段"
                          : "尚未执行"
                    )}
                  </span>
                </span>
              </li>
            )
          })}
        </ol>
      )}
      <dl className="grid gap-2 text-sm sm:grid-cols-2">
        <div className="min-w-0">
          <dt>{uiText("覆盖恢复请求编号")}</dt>
          <dd className="break-all font-mono text-xs">{requestId}</dd>
        </div>
        <div className="min-w-0">
          <dt>{uiText("恢复验证任务")}</dt>
          <dd className="break-all font-mono text-xs">{sourceJobId}</dd>
        </div>
      </dl>
      {status?.errorCode && (
        <div role="alert" className="text-sm text-destructive">
          {uiText("覆盖恢复未完成，请保留请求编号并联系管理员检查；不要重复提交")}
        </div>
      )}
      {disconnected && !terminal && (
        <div role="status" className="rounded-md bg-muted/60 p-3 text-sm">
          {statusUnauthorized
            ? uiText(
                "登录会话已失效，请重新登录后回到备份页面查询此请求；请求编号已保留，请勿重复提交"
              )
            : polling
              ? uiText(
                  "与服务器连接暂时中断，以上为最后确认的进度。每 {0} 秒自动查询，恢复连接后会更新结果；请勿重复提交",
                  [MAINTENANCE_POLL_INTERVAL_SECONDS]
                )
              : uiText("与服务器连接中断，以上为最后确认的进度；自动查询已停止，请手动重新查询")}
        </div>
      )}
      {polling && !statusUnauthorized && !finished(status) && (
        <div role="note" className="text-sm">
          {uiText("每 {0} 秒自动查询；关闭弹窗仍会继续，请勿重复发起覆盖恢复", [
            MAINTENANCE_POLL_INTERVAL_SECONDS,
          ])}
        </div>
      )}
      <Button type="button" variant="outline" disabled={submitting || fetching} onClick={onRetry}>
        {uiText(fetching ? "正在查询维护状态" : "重新查询维护状态")}
      </Button>
      {onDismiss &&
        (status?.state === "succeeded" ||
          status?.state === "failed" ||
          status?.state === "needsRecovery") && (
          <Button type="button" variant="ghost" disabled={submitting} onClick={onDismiss}>
            {uiText("关闭此记录")}
          </Button>
        )}
    </div>
  )
}

export function BackupMaintenancePanel({
  userId,
  source,
}: {
  userId: string
  source?: BackupUploadJob
}) {
  useLanguage()
  const client = useQueryClient()
  const id = React.useId()
  const [open, setOpen] = React.useState(false)
  const [planId, setPlanId] = React.useState("")
  const [confirmed, setConfirmed] = React.useState(false)
  const [quarantineConfirmed, setQuarantineConfirmed] = React.useState(false)
  const [error, setError] = React.useState("")
  const [submitting, setSubmitting] = React.useState(false)
  const busy = React.useRef(false)
  const [attempt, setAttempt] = React.useState<MaintenanceAttempt | null>(() =>
    savedAttempt(userId)
  )
  // 这个面板挂在后台页里，换账号时不会被卸载。attempt 只在挂载时按当时的
  // userId 读了一次，换人后会继续带着上一个人的记录去轮询/取消，写回时还会
  // 存到新账号的 storage key 下。
  const attemptOwner = React.useRef(userId)
  if (attemptOwner.current !== userId) {
    attemptOwner.current = userId
    setAttempt(savedAttempt(userId))
  }
  React.useEffect(() => {
    try {
      if (attempt) window.sessionStorage.setItem(pendingStorageKey(userId), JSON.stringify(attempt))
      else window.sessionStorage.removeItem(pendingStorageKey(userId))
    } catch {
      // IDs remain in memory when browser storage is disabled. Never persist credentials.
    }
  }, [attempt, userId])
  React.useEffect(() => {
    setConfirmed(false)
    setQuarantineConfirmed(false)
  }, [source?.id])
  const ready =
    source?.kind === "restore" && source.status === "succeeded" && !!source.restore?.ready
  const plans = useQuery({
    queryKey: ["admin", "backup-maintenance-plans", userId],
    queryFn: api.backupMaintenancePlans,
    enabled: !!userId && ready,
    retry: false,
  })
  const choices = (plans.data?.available ? plans.data.items : []).filter(
    (plan) => plan.driver === source?.restore?.manifest?.driver
  )
  const selected = choices.find((plan) => plan.id === planId)
  const statusKey = ["admin", "backup-maintenance-status", userId, attempt?.requestId]
  const status = useQuery({
    queryKey: statusKey,
    queryFn: () => api.backupMaintenanceStatus(attempt!.statusId),
    enabled: !!userId && !!attempt && !submitting,
    retry: false,
    refetchInterval: (query) =>
      maintenancePollingStopped(query.state.error) || finished(query.state.data)
        ? false
        : MAINTENANCE_POLL_INTERVAL_MS,
    refetchIntervalInBackground: true,
  })
  const tracking = !!attempt && !finished(status.data)
  const polling = tracking && !maintenancePollingStopped(status.error)
  React.useEffect(() => {
    if (attempt && status.error instanceof ApiError && status.error.status === 404) {
      setAttempt(null)
      setError(uiText("覆盖恢复状态记录已不存在，已清除本地请求编号，可重新发起"))
    }
  }, [attempt, status.error])

  async function submit(event: React.FormEvent<HTMLFormElement>) {
    event.preventDefault()
    if (
      !ready ||
      !source ||
      !selected ||
      !confirmed ||
      (selected.queueQuarantine && !quarantineConfirmed) ||
      tracking ||
      busy.current
    )
      return
    const form = event.currentTarget
    const fields = new FormData(form)
    const password = String(fields.get("password") || "")
    const twoFactorCode = String(fields.get("twoFactorCode") || "").trim()
    if (!password) return
    if (
      typeof crypto === "undefined" ||
      typeof crypto.randomUUID !== "function" ||
      typeof crypto.subtle?.digest !== "function"
    ) {
      setError("当前浏览器环境不支持安全随机请求编号，请使用 HTTPS 或升级浏览器后重试")
      return
    }
    busy.current = true
    setSubmitting(true)
    setError("")
    setConfirmed(false)
    setQuarantineConfirmed(false)
    // Credentials are never put in query state or persistent browser storage.
    form.reset()
    let payload:
      | {
          sourceJobId: string
          planId: string
          templateSHA256: string
          requestId: string
          password: string
          twoFactorCode: string
          confirm: boolean
        }
      | undefined
    let requestSent = false
    try {
      payload = {
        sourceJobId: source.id,
        planId: selected.id,
        templateSHA256: selected.templateSHA256,
        requestId: crypto.randomUUID(),
        password,
        twoFactorCode,
        confirm: true,
      }
      // Match the server's opaque actor/nonce binding before sending the POST.
      const statusId = await backupMaintenanceRequestId(userId, payload.requestId)
      setAttempt({
        requestId: payload.requestId,
        statusId,
        sourceJobId: payload.sourceJobId,
        planId: payload.planId,
      })
      requestSent = true
      const result = await api.createBackupMaintenance(payload)
      client.setQueryData(["admin", "backup-maintenance-status", userId, payload.requestId], result)
    } catch (cause) {
      if (cause instanceof ApiError && [400, 401, 403, 404, 409, 429].includes(cause.status)) {
        setAttempt(null)
        setError(errorMessage(cause))
        if (cause.status === 409) void plans.refetch()
      } else if (!requestSent) {
        // The request ID could not be derived, so no POST was sent and retrying is safe.
        setError("覆盖恢复请求未发出，请重试")
      } else {
        // A lost response is ambiguous. Only GET may follow; never repeat this POST.
        setError("覆盖恢复请求结果待确认")
      }
    } finally {
      if (payload) payload.password = payload.twoFactorCode = ""
      fields.delete("password")
      fields.delete("twoFactorCode")
      busy.current = false
      setSubmitting(false)
    }
  }

  if (!ready && !attempt) return null

  const progress = attempt && (
    <BackupMaintenanceProgress
      requestId={attempt.statusId}
      sourceJobId={attempt.sourceJobId}
      status={status.data}
      disconnected={status.isError}
      statusUnauthorized={
        status.error instanceof ApiError && [401, 403].includes(status.error.status)
      }
      receivedAt={status.dataUpdatedAt}
      fetching={status.isFetching}
      submitting={submitting}
      polling={polling}
      onRetry={() => void status.refetch()}
      onDismiss={() => {
        setAttempt(null)
        setOpen(false)
        setError("")
      }}
    />
  )

  return (
    <section
      className="space-y-3 rounded-md border border-border/70 bg-muted/60 p-3"
      data-blue-mail-i18n-ignore
    >
      <div className="flex flex-wrap items-center justify-between gap-3">
        <Label>{uiText("覆盖恢复")}</Label>
        <Button
          variant="outline"
          disabled={!attempt && (!ready || !choices.length || plans.isFetching)}
          onClick={() => {
            if (!tracking) {
              setPlanId(choices[0]?.id || "")
              setConfirmed(false)
              setQuarantineConfirmed(false)
              setError("")
            }
            setOpen(true)
          }}
        >
          {uiText(attempt ? "查看覆盖恢复" : "覆盖恢复")}
        </Button>
      </div>
      {!attempt && ready && (
        <div className="break-all text-xs">
          {uiText("恢复验证任务")}: {source?.id}
        </div>
      )}
      {!attempt && plans.isPending && (
        <div role="status" className="flex items-center gap-2">
          <RefreshCcw className="h-4 w-4 animate-spin" />
          {uiText("正在读取主机恢复计划")}
        </div>
      )}
      {!attempt && !plans.isPending && !choices.length && (
        <div role="status" className="text-sm">
          {uiText(
            plans.isError
              ? "无法读取主机恢复计划，请稍后刷新"
              : "主机尚未配置与此备份匹配的覆盖恢复计划"
          )}
          <Button type="button" variant="ghost" onClick={() => void plans.refetch()}>
            {uiText("刷新")}
          </Button>
        </div>
      )}
      {!open && progress}
      <Dialog open={open} onOpenChange={setOpen}>
        <DialogContent
          aria-describedby={undefined}
          data-blue-mail-i18n-ignore
          className="max-h-[90svh] overflow-y-auto"
        >
          <DialogHeader>
            <DialogTitle>{uiText("覆盖恢复")}</DialogTitle>
          </DialogHeader>
          {attempt ? (
            progress
          ) : (
            <form className="space-y-4" onSubmit={submit} autoComplete="off">
              <div className="space-y-2">
                <Label htmlFor={`${id}-plan`}>{uiText("主机已批准的恢复计划")}</Label>
                <Select
                  value={planId}
                  onValueChange={(value) => {
                    setPlanId(value)
                    setConfirmed(false)
                    setQuarantineConfirmed(false)
                  }}
                  disabled={submitting}
                >
                  <SelectTrigger id={`${id}-plan`}>
                    <SelectValue />
                  </SelectTrigger>
                  <SelectContent data-blue-mail-i18n-ignore>
                    {choices.map((plan) => (
                      <SelectItem key={plan.id} value={plan.id}>
                        {plan.id}
                      </SelectItem>
                    ))}
                  </SelectContent>
                </Select>
              </div>
              <div className="space-y-2">
                <Label htmlFor={`${id}-password`}>{uiText("当前管理员密码")}</Label>
                <PasswordInput
                  id={`${id}-password`}
                  name="password"
                  required
                  maxLength={72}
                  autoComplete="off"
                  disabled={submitting}
                />
              </div>
              <div className="space-y-2">
                <Label htmlFor={`${id}-totp`}>{uiText("两步验证码（已启用时必填）")}</Label>
                <Input
                  id={`${id}-totp`}
                  name="twoFactorCode"
                  inputMode="numeric"
                  pattern="[0-9]{6}"
                  maxLength={6}
                  autoComplete="off"
                  disabled={submitting}
                />
              </div>
              <div
                role="note"
                className="flex items-start gap-2.5 rounded-md border border-amber-200 bg-amber-50/80 p-3 text-sm text-amber-950 dark:border-amber-900/60 dark:bg-amber-950/40 dark:text-amber-100"
              >
                <TriangleAlert className="mt-0.5 h-4 w-4 shrink-0" aria-hidden="true" />
                <span>
                  {uiText(
                    "此操作会停止邮件服务并以此备份覆盖当前数据。恢复后旧会话将撤销，需要重新登录"
                  )}
                </span>
              </div>
              {selected?.queueQuarantine && (
                <div className="flex items-start gap-3">
                  <Checkbox
                    id={`${id}-quarantine`}
                    checked={quarantineConfirmed}
                    disabled={submitting}
                    onCheckedChange={(value) => setQuarantineConfirmed(value === true)}
                  />
                  <Label htmlFor={`${id}-quarantine`} className="leading-normal">
                    {uiText(
                      "我同意加密保全并隔离尚未投递的队列邮件；它们不会自动重新投递，需要管理员另行处理"
                    )}
                  </Label>
                </div>
              )}
              <div className="flex items-start gap-3">
                <Checkbox
                  id={`${id}-confirm`}
                  checked={confirmed}
                  disabled={submitting}
                  onCheckedChange={(value) => setConfirmed(value === true)}
                />
                <Label htmlFor={`${id}-confirm`} className="leading-normal">
                  {uiText("我确认现在进入维护窗口，停止服务并覆盖当前邮件数据，且已准备重新登录")}
                </Label>
              </div>
              {error && (
                <div role="alert" className="text-sm text-destructive">
                  {uiText(error)}
                </div>
              )}
              <DialogFooter>
                <Button type="button" variant="outline" onClick={() => setOpen(false)}>
                  {uiText("取消")}
                </Button>
                <Button
                  type="submit"
                  variant="destructive"
                  disabled={
                    !selected ||
                    !confirmed ||
                    (selected.queueQuarantine && !quarantineConfirmed) ||
                    submitting
                  }
                >
                  {uiText(submitting ? "处理中..." : "停止服务并覆盖恢复")}
                </Button>
              </DialogFooter>
            </form>
          )}
        </DialogContent>
      </Dialog>
    </section>
  )
}
