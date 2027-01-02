import * as React from "react"
import type { UseQueryResult } from "@tanstack/react-query"
import { backupApi } from "@/lib/backup-api"
import type { BackupDestination, BackupDiscoveryEntry, BackupUploadJob } from "@/lib/api-types"
import { backupRecipientMode, newBackupRequestId } from "@/lib/backup-targets"
import { uiText, useLanguage } from "@/lib/language"
import { ApiError, errorMessage } from "@/lib/ui-errors"
import { formatBytes, formatDateTime } from "@/lib/utils"
import { Button } from "@/components/ui/button"
import { AdminRetryAlert } from "@/components/admin-fields"
import { Checkbox } from "@/components/ui/checkbox"
import {
  Dialog,
  DialogContent,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from "@/components/ui/dialog"
import { OneTimeCodeInput } from "@/components/ui/one-time-code-input"
import { Label } from "@/components/ui/label"
import { PasswordInput } from "@/components/ui/password-input"
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from "@/components/ui/select"

export type RestoreCapabilityStatus = Pick<UseQueryResult, "status" | "fetchStatus" | "refetch">

export function BackupRestoreDialog({
  source,
  destinations,
  revision,
  available,
  capability,
  discoveryEntry,
  maxBytes,
  onCreated,
}: {
  source: BackupUploadJob
  destinations: BackupDestination[]
  revision: string
  available: boolean
  capability?: RestoreCapabilityStatus
  discoveryEntry?: BackupDiscoveryEntry
  maxBytes?: number
  onCreated: (job: BackupUploadJob) => void
}) {
  useLanguage()
  const isRecoverableDestination = (destinationId: string) =>
    destinations.some((d) => d.id === destinationId && !d.disabled && d.credentialsSet)
  const choices =
    discoveryEntry && source.kind === "discover"
      ? source.locations
          .filter((location) => isRecoverableDestination(location.id))
          .map((location) => ({ destination_id: location.id }))
      : source.results.filter(
          (result) =>
            result.state === "succeeded" &&
            !!result.object_key &&
            !source.pruned?.[result.destination_id] &&
            isRecoverableDestination(result.destination_id)
        )
  // 恢复大小预检对所有入口生效：发现结果看索引记录，普通任务看归档本身。
  // 非正数视为未知并按失败关闭处理，避免 0 字节同时跳过上下限判断。
  const reportedBytes = discoveryEntry?.bytes ?? source.artifact.bytes
  const effectiveBytes =
    typeof reportedBytes === "number" && Number.isFinite(reportedBytes) && reportedBytes > 0
      ? reportedBytes
      : 0
  const effectiveSha256 = discoveryEntry?.sha256 || source.artifact.sha256
  const restoreLimitBytes =
    typeof maxBytes === "number" && Number.isFinite(maxBytes) && maxBytes > 0 ? maxBytes : undefined
  const sizeUnknown = effectiveBytes <= 0
  const exceedsLimit = restoreLimitBytes !== undefined && effectiveBytes > restoreLimitBytes
  const unknownLimit = effectiveBytes > 0 && restoreLimitBytes === undefined
  const limitLabel = restoreLimitBytes === undefined ? "" : formatBytes(restoreLimitBytes)
  const blockedMessage =
    capability?.status === "pending"
      ? uiText(
          capability.fetchStatus === "paused" ? "等待网络恢复后读取恢复能力" : "正在读取恢复能力…"
        )
      : capability?.status === "error"
        ? uiText(
            capability.fetchStatus === "paused"
              ? "等待网络恢复后读取恢复能力"
              : "恢复能力读取失败，请重试。"
          )
        : !available
          ? uiText("服务器尚未配置私有恢复工作区")
          : sizeUnknown
            ? uiText("无法确认此备份的大小，请刷新后重试")
            : exceedsLimit
              ? uiText("此备份超过本实例恢复上限 {0}；请使用独立 CLI", [limitLabel])
              : unknownLimit
                ? uiText("无法确认本实例恢复大小上限，请刷新后重试")
                : ""
  const restorable =
    source.kind !== "restore" &&
    (source.kind !== "discover" || (!!discoveryEntry && !!source.discovery?.ready)) &&
    (source.status === "succeeded" || source.status === "partial") &&
    choices.length > 0
  const selection = JSON.stringify([
    source.id,
    discoveryEntry?.id,
    effectiveSha256,
    effectiveBytes,
    revision,
  ])
  const [editor, setEditor] = React.useState<{
    selection: string
    destinationId: string
    requestId: string
    step: number
    encryptionMode?: "password" | "key"
  } | null>(null)
  const [pending, setPending] = React.useState(false)
  const [confirmed, setConfirmed] = React.useState(false)
  const [error, setError] = React.useState("")
  const [canRestartRequest, setCanRestartRequest] = React.useState(false)
  const busy = React.useRef(false)
  const id = React.useId()

  // 地点刷新、保留策略清理副本或归档改变后，不能沿用旧确认和已填的凭据。
  const stale =
    !!editor &&
    (!restorable ||
      !!blockedMessage ||
      editor.selection !== selection ||
      !choices.some((choice) => choice.destination_id === editor.destinationId))
  React.useEffect(() => {
    if (!stale || pending) return
    setEditor(null)
    setConfirmed(false)
    setError("")
    setCanRestartRequest(false)
  }, [stale, pending])

  async function submit(event: React.FormEvent<HTMLFormElement>) {
    event.preventDefault()
    if (!editor?.encryptionMode || busy.current || !confirmed || stale) return
    const form = event.currentTarget
    const fields = new FormData(form)
    const payload = {
      sourceJobId: source.id,
      ...(discoveryEntry && { discoveryEntryId: discoveryEntry.id }),
      destinationId: editor.destinationId,
      expectedSHA256: effectiveSha256,
      destinationsRevision: revision,
      requestId: editor.requestId,
      encryptionMode: editor.encryptionMode,
      identity: editor.encryptionMode === "key" ? String(fields.get("identity") || "").trim() : "",
      backupPassword:
        editor.encryptionMode === "password" ? String(fields.get("backupPassword") || "") : "",
      password: String(fields.get("password") || ""),
      twoFactorCode: String(fields.get("twoFactorCode") || "").trim(),
      confirm: true,
    }
    const clearSecrets = () => {
      payload.identity = payload.backupPassword = payload.password = payload.twoFactorCode = ""
      fields.delete("identity")
      fields.delete("backupPassword")
      fields.delete("password")
      fields.delete("twoFactorCode")
    }
    if (!(payload.identity || payload.backupPassword) || !payload.password) {
      setError("请填写备份密码或恢复私钥，以及当前管理员密码")
      clearSecrets()
      return
    }
    busy.current = true
    setPending(true)
    setError("")
    setConfirmed(false)
    // Secrets never enter React Query, persistent browser storage or a report.
    // Clear controls as soon as the request has been constructed, also on errors.
    form.reset()
    try {
      const job = await backupApi.createBackupRestore(payload)
      setEditor(null)
      setConfirmed(false)
      onCreated(job)
    } catch (e) {
      setError(errorMessage(e))
      // 同一个 requestId 只用于「上次结果不确定」时的幂等重放。服务端任务已落终态后
      // 会拒绝复用，因此 409 时提供显式的重新发起入口并生成新编号。
      setCanRestartRequest(e instanceof ApiError && e.status === 409)
    } finally {
      clearSecrets()
      busy.current = false
      setPending(false)
    }
  }

  if (!restorable) return null

  return (
    <div className="space-y-3">
      <Button
        variant="outline"
        disabled={blockedMessage !== "" || pending}
        onClick={() => {
          const encryptionMode = backupRecipientMode(source.recipient)
          setEditor({
            selection,
            destinationId: choices[0].destination_id,
            requestId: newBackupRequestId(),
            step: 1,
            encryptionMode: encryptionMode === "unknown" ? undefined : encryptionMode,
          })
          setError("")
          setCanRestartRequest(false)
          setConfirmed(false)
        }}
      >
        {uiText("恢复此备份")}
      </Button>
      {capability?.status === "error" ? (
        <AdminRetryAlert
          aria-busy={capability.fetchStatus === "fetching"}
          disabled={capability.fetchStatus !== "idle"}
          onClick={() => void capability.refetch({ cancelRefetch: false })}
        >
          {blockedMessage}
        </AdminRetryAlert>
      ) : (
        blockedMessage !== "" && (
          <div role="status" className="text-sm text-muted-foreground">
            {blockedMessage}
          </div>
        )
      )}
      <Dialog
        open={!!editor && (!stale || pending)}
        onOpenChange={(open) => {
          if (!open && !pending) {
            setEditor(null)
            setError("")
            setCanRestartRequest(false)
            setConfirmed(false)
          }
        }}
      >
        <DialogContent
          className="max-h-[90svh] overflow-y-auto"
          aria-describedby={undefined}
          data-blue-mail-i18n-ignore
        >
          <DialogHeader>
            <DialogTitle>
              {uiText(editor?.step === 1 ? "选择恢复副本" : "验证并暂存备份")}
            </DialogTitle>
          </DialogHeader>
          {editor?.step === 1 ? (
            <div className="space-y-4">
              <div className="space-y-2">
                <Label htmlFor={`${id}-destination`}>{uiText("备份地点")}</Label>
                <Select
                  value={editor.destinationId}
                  onValueChange={(destinationId) => {
                    const requestId = newBackupRequestId()
                    setConfirmed(false)
                    setEditor((current) => current && { ...current, destinationId, requestId })
                    setCanRestartRequest(false)
                  }}
                >
                  <SelectTrigger id={`${id}-destination`}>
                    <SelectValue />
                  </SelectTrigger>
                  <SelectContent data-blue-mail-i18n-ignore>
                    {choices.map((result) => (
                      <SelectItem key={result.destination_id} value={result.destination_id}>
                        {source.locations.find((l) => l.id === result.destination_id)?.name ||
                          result.destination_id}
                      </SelectItem>
                    ))}
                  </SelectContent>
                </Select>
              </div>
              <dl className="grid gap-3 text-sm tabular-nums sm:grid-cols-2">
                <div>
                  <dt>{uiText(discoveryEntry ? "索引记录完成时间" : "归档发布时间")}</dt>
                  <dd>
                    {formatDateTime(discoveryEntry?.completedAt || source.artifact.publishedAt)}
                  </dd>
                </div>
                <div>
                  <dt>{uiText("加密文件大小")}</dt>
                  <dd>{sizeUnknown ? uiText("未知") : formatBytes(effectiveBytes)}</dd>
                </div>
                <div className="min-w-0 sm:col-span-2">
                  <dt>{uiText("归档 SHA-256")}</dt>
                  <dd className="break-all font-mono text-xs">{effectiveSha256}</dd>
                </div>
              </dl>
              <div role="note" className="rounded-md bg-muted/60 p-3 text-sm">
                {uiText(
                  discoveryEntry
                    ? "按已认证的云端索引下载，再验证密文、解密和数据库；索引不保证数据仍存在，失败不会覆盖当前邮件"
                    : "使用本实例保存的成功上传收据下载，解密后检查格式、完整性和数据库；失败不会覆盖当前邮件"
                )}
              </div>
              <DialogFooter>
                <Button variant="outline" onClick={() => setEditor(null)}>
                  {uiText("取消")}
                </Button>
                <Button onClick={() => setEditor((current) => current && { ...current, step: 2 })}>
                  {uiText("下一步")}
                </Button>
              </DialogFooter>
            </div>
          ) : (
            <form
              key={editor?.encryptionMode}
              className="space-y-4"
              onSubmit={submit}
              autoComplete="off"
            >
              <div className="space-y-2">
                <Label htmlFor={`${id}-encryption-mode`}>
                  {uiText(editor?.encryptionMode ? "备份的加密方式" : "请选择备份的加密方式")}
                </Label>
                <Select
                  value={editor?.encryptionMode}
                  disabled={pending}
                  onValueChange={(value) => {
                    const requestId = newBackupRequestId()
                    setEditor(
                      (current) =>
                        current && {
                          ...current,
                          encryptionMode: value as "password" | "key",
                          requestId,
                        }
                    )
                    setCanRestartRequest(false)
                    setConfirmed(false)
                    setError("")
                  }}
                >
                  <SelectTrigger id={`${id}-encryption-mode`}>
                    <SelectValue placeholder={uiText("请选择")} />
                  </SelectTrigger>
                  <SelectContent data-blue-mail-i18n-ignore>
                    <SelectItem value="password">{uiText("管理员自设备份密码")}</SelectItem>
                    <SelectItem value="key">{uiText("历史私钥加密备份")}</SelectItem>
                  </SelectContent>
                </Select>
              </div>
              <div className="space-y-2">
                <Label htmlFor={`${id}-decryption`}>
                  {uiText(
                    editor?.encryptionMode === "password"
                      ? "创建此备份时的备份密码"
                      : editor?.encryptionMode === "key"
                        ? "历史备份的 age 恢复私钥"
                        : "备份的解密凭据"
                  )}
                </Label>
                <PasswordInput
                  id={`${id}-decryption`}
                  name={
                    editor?.encryptionMode === "password"
                      ? "backupPassword"
                      : editor?.encryptionMode === "key"
                        ? "identity"
                        : undefined
                  }
                  required
                  maxLength={editor?.encryptionMode === "password" ? 1024 : 256}
                  autoComplete="off"
                  spellCheck={false}
                  disabled={pending || !editor?.encryptionMode}
                />
              </div>
              <div className="space-y-2">
                <Label htmlFor={`${id}-password`}>{uiText("当前管理员密码")}</Label>
                <PasswordInput
                  id={`${id}-password`}
                  name="password"
                  required
                  maxLength={72}
                  autoComplete="off"
                  disabled={pending}
                />
              </div>
              <div className="space-y-2">
                <Label htmlFor={`${id}-totp`}>{uiText("两步验证码（已启用时必填）")}</Label>
                <OneTimeCodeInput
                  id={`${id}-totp`}
                  name="twoFactorCode"
                  autoComplete="off"
                  disabled={pending}
                />
              </div>
              <div role="note" className="rounded-md bg-muted/60 p-3 text-sm">
                {uiText(
                  "备份密码或私钥仅在此次恢复任务的内存中使用，不写入配置或任务记录，也不提交给云存储。隔离暂存成功不等于生产覆盖恢复，切换仍需维护窗口"
                )}
              </div>
              {blockedMessage !== "" && (
                <div role="alert" className="text-sm text-destructive">
                  {blockedMessage}
                </div>
              )}
              <div className="flex items-start gap-3">
                <Checkbox
                  id={`${id}-confirm`}
                  checked={confirmed}
                  disabled={pending}
                  onCheckedChange={(checked) => setConfirmed(checked === true)}
                />
                <Label htmlFor={`${id}-confirm`} className="leading-normal">
                  {uiText(
                    "我确认将备份密码或恢复私钥提交给当前邮件服务器，用于下载、解密和隔离验证此次备份"
                  )}
                </Label>
              </div>
              {error && (
                <div role="alert" className="text-sm text-destructive">
                  <p>{uiText(error)}</p>
                  {canRestartRequest && (
                    <Button
                      type="button"
                      variant="outline"
                      size="sm"
                      className="mt-2"
                      onClick={() => {
                        setEditor(
                          (current) => current && { ...current, requestId: newBackupRequestId() }
                        )
                        setCanRestartRequest(false)
                        setError("")
                        setConfirmed(false)
                      }}
                    >
                      {uiText("重新发起恢复")}
                    </Button>
                  )}
                </div>
              )}
              <DialogFooter>
                <Button
                  type="button"
                  variant="outline"
                  disabled={pending}
                  onClick={() => {
                    setConfirmed(false)
                    setEditor((current) => current && { ...current, step: 1 })
                    setCanRestartRequest(false)
                    setError("")
                  }}
                >
                  {uiText("上一步")}
                </Button>
                <Button
                  type="submit"
                  disabled={
                    pending || !editor?.encryptionMode || !confirmed || blockedMessage !== ""
                  }
                >
                  {uiText(pending ? "处理中..." : "开始恢复验证")}
                </Button>
              </DialogFooter>
            </form>
          )}
        </DialogContent>
      </Dialog>
    </div>
  )
}
