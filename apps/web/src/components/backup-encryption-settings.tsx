import * as React from "react"
import { useQuery, useQueryClient } from "@tanstack/react-query"
import { backupApi } from "@/lib/backup-api"
import type { BackupEncryptionConfiguration } from "@/lib/api-types"
import { uiText, useLanguage } from "@/lib/language"
import { ApiError, errorMessage } from "@/lib/ui-errors"
import { refreshAfterWrite } from "@/lib/query-cache"
import { validNewBackupPassword } from "@/lib/backup-password"
import { StatusBadge } from "@/components/status-badge"
import { Button } from "@/components/ui/button"
import {
  Dialog,
  DialogContent,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from "@/components/ui/dialog"
import { Label } from "@/components/ui/label"
import { PasswordInput } from "@/components/ui/password-input"

export function BackupEncryptionSettings({
  userId,
  editable,
}: {
  userId: string
  editable: boolean
}) {
  useLanguage()
  const client = useQueryClient()
  const configuration = useQuery({
    queryKey: ["admin", "backup-encryption", userId],
    queryFn: backupApi.backupEncryptionConfiguration,
    enabled: !!userId,
    retry: false,
  })
  const [editor, setEditor] = React.useState<{
    snapshot: BackupEncryptionConfiguration
  } | null>(null)
  const [pending, setPending] = React.useState(false)
  const [error, setError] = React.useState("")
  const busy = React.useRef(false)
  const formId = React.useId()
  function refreshEncryption() {
    return Promise.all([
      refreshAfterWrite(client, ["admin", "backup-encryption", userId]),
      refreshAfterWrite(client, ["admin", "backup-capabilities", userId]),
      refreshAfterWrite(client, ["admin", "backup-schedules", userId]),
    ])
  }

  async function submit(event: React.FormEvent<HTMLFormElement>) {
    event.preventDefault()
    if (!editor || busy.current) return
    const form = event.currentTarget
    const fields = new FormData(form)
    const payload = {
      revision: editor.snapshot.revision,
      mode: "password" as const,
      currentPassword: String(fields.get("currentPassword") || ""),
      password: String(fields.get("backupPassword") || ""),
      confirmPassword: String(fields.get("confirmPassword") || ""),
    }
    // 不能用 input.maxLength：它按 UTF-16 码元截断粘贴，两次粘贴甚至会得到
    // 相同的短密码。保留完整输入，按接口要求校验 8–128 个 Unicode 码点。
    if (!validNewBackupPassword(payload.password) || payload.password !== payload.confirmPassword) {
      setError(
        uiText(
          "备份密码须为 8 至 128 个字符，不能只由空白或格式字符组成，不能包含控制字符，且两次输入必须相同"
        )
      )
      return
    }
    busy.current = true
    setPending(true)
    setError("")
    try {
      await backupApi.saveBackupEncryptionConfiguration(payload)
      form.reset()
      setEditor(null)
      await refreshEncryption()
    } catch (cause) {
      setError(errorMessage(cause))
      if (
        !(cause instanceof ApiError) ||
        [0, 408, 409].includes(cause.status) ||
        cause.status >= 500
      ) {
        // 版本冲突或回执丢失，密码可能已经改变。清掉旧凭据并回查依赖该版本的计划能力。
        form.reset()
        setEditor(null)
        await refreshEncryption()
      }
    } finally {
      busy.current = false
      setPending(false)
    }
  }
  return (
    <section
      className="space-y-3 rounded-lg border border-border/70 bg-muted/40 p-4"
      data-blue-mail-i18n-ignore
    >
      <header className="flex flex-wrap items-center justify-between gap-3">
        <div className="flex flex-wrap items-center gap-2">
          <Label>{uiText("备份加密")}</Label>
          {configuration.data && (
            <StatusBadge tone={configuration.data.passwordSet ? "success" : "muted"}>
              {uiText(configuration.data.passwordSet ? "备份密码已设置" : "尚未设置备份密码")}
            </StatusBadge>
          )}
        </div>
        <Button
          type="button"
          variant="outline"
          size="sm"
          disabled={
            !editable ||
            !configuration.data ||
            configuration.isError ||
            configuration.isFetching ||
            pending
          }
          onClick={() => {
            setError("")
            setEditor({ snapshot: configuration.data! })
          }}
        >
          {uiText(configuration.data?.passwordSet ? "更改备份密码" : "设置备份密码")}
        </Button>
      </header>
      {configuration.isPending && <div role="status">{uiText("加载中...")}</div>}
      {configuration.isError && (
        <div role="alert" className="text-sm text-destructive">
          {uiText(errorMessage(configuration.error))}
          <Button type="button" variant="ghost" onClick={() => void configuration.refetch()}>
            {uiText("重试")}
          </Button>
        </div>
      )}
      {error && !editor && (
        <div role="alert" className="text-sm text-destructive">
          {uiText(error)}
        </div>
      )}
      {configuration.data && (
        <div
          role={configuration.data.passwordSet ? "note" : "alert"}
          className={
            configuration.data.passwordSet ? "text-sm" : "rounded-md bg-muted/60 p-3 text-sm"
          }
        >
          {uiText(
            configuration.data.passwordSet
              ? "恢复时使用创建备份时的密码；请离线保存，丢失后无法找回"
              : "必须先由超级管理员设置备份密码，才能新建备份或启用计划；服务器不会自动生成备份密码"
          )}
        </div>
      )}
      <Dialog
        open={!!editor}
        onOpenChange={(open) => {
          if (!open && !pending) {
            setEditor(null)
            setError("")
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
              {uiText(editor?.snapshot.passwordSet ? "更改备份密码" : "设置备份密码")}
            </DialogTitle>
          </DialogHeader>
          <form className="space-y-4" autoComplete="off" onSubmit={submit}>
            {editor?.snapshot.passwordSet && (
              <div className="space-y-2">
                <Label htmlFor={`${formId}-current`}>{uiText("当前备份密码")}</Label>
                <PasswordInput
                  id={`${formId}-current`}
                  name="currentPassword"
                  required
                  maxLength={1024}
                  autoComplete="off"
                  disabled={pending}
                />
              </div>
            )}
            <>
              <div className="space-y-2">
                <Label htmlFor={`${formId}-new`}>{uiText("新的备份密码")}</Label>
                <PasswordInput
                  id={`${formId}-new`}
                  name="backupPassword"
                  required
                  autoComplete="new-password"
                  disabled={pending}
                />
              </div>
              <div className="space-y-2">
                <Label htmlFor={`${formId}-confirm`}>{uiText("确认新的备份密码")}</Label>
                <PasswordInput
                  id={`${formId}-confirm`}
                  name="confirmPassword"
                  required
                  autoComplete="new-password"
                  disabled={pending}
                />
              </div>
            </>
            <div role="note" className="rounded-md bg-muted/60 p-3 text-sm">
              {uiText("为执行无人值守的计划，服务器会加密保存备份密码；云端只收到加密归档")}
            </div>
            <div role="note" className="rounded-md bg-muted/60 p-3 text-sm">
              {uiText(
                "修改只影响之后的新备份，不会重新加密历史文件；旧备份仍需原密码或原私钥。已有计划需重新确认"
              )}
            </div>
            {error && (
              <div role="alert" className="text-sm text-destructive">
                {uiText(error)}
              </div>
            )}
            <DialogFooter>
              <Button
                type="button"
                variant="outline"
                disabled={pending}
                onClick={() => {
                  setEditor(null)
                  setError("")
                }}
              >
                {uiText("取消")}
              </Button>
              <Button type="submit" disabled={pending || !editor}>
                {uiText(pending ? "处理中..." : "保存加密设置")}
              </Button>
            </DialogFooter>
          </form>
        </DialogContent>
      </Dialog>
    </section>
  )
}
