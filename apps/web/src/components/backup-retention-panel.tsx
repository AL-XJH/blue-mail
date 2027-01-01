import * as React from "react"
import { Save, Settings } from "lucide-react"
import { backupApi } from "@/lib/backup-api"
import type { BackupDestination } from "@/lib/api-types"
import { type UiText, uiMessage, uiText, useLanguage } from "@/lib/language"
import { errorMessage } from "@/lib/ui-errors"
import { ActionLabel } from "@/components/action-label"
import { Badge } from "@/components/ui/badge"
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

function isValidKeepLast(value: string, maxKeepLast: number) {
  return /^\d+$/.test(value) && Number(value) <= maxKeepLast
}

function requiresConfirmation(value: string | number | undefined) {
  return Number(value) > 0
}

export function BackupRetentionPanel({
  destination,
  revision,
  maxKeepLast,
  editable,
  refreshPaused,
  onSaved,
}: {
  destination: BackupDestination
  revision: string
  maxKeepLast: number
  editable: boolean
  refreshPaused: boolean
  onSaved: () => Promise<unknown>
}) {
  useLanguage()
  const [editor, setEditor] = React.useState<{
    count: string
    destinationId: string
    revision: string
  } | null>(null)
  const [confirmed, setConfirmed] = React.useState(false)
  const [phase, setPhase] = React.useState<"idle" | "saving" | "refreshing">("idle")
  const saving = phase === "saving"
  const canEdit = editable && !refreshPaused && phase === "idle"
  const refreshNotice = refreshPaused && (
    <p role="status" className="text-sm text-muted-foreground">
      {uiText("网络恢复后将核对备份配置")}
    </p>
  )
  const [error, setError] = React.useState<UiText>("")
  const busy = React.useRef(false)
  const id = React.useId()
  // 确认清理只对打开弹窗时的地点和配置版本有效，后台刷新不能替用户重新确认。
  const stale =
    !!editor && (editor.destinationId !== destination.id || editor.revision !== revision)

  async function submit(event: React.FormEvent<HTMLFormElement>) {
    event.preventDefault()
    if (!editor || busy.current || !canEdit || stale) return
    const value = String(new FormData(event.currentTarget).get("keepLast") || "")
    if (!isValidKeepLast(value, maxKeepLast)) {
      setError(uiMessage("请填写 0 至 {0} 的整数", [maxKeepLast]))
      return
    }
    if (requiresConfirmation(value) && !confirmed) {
      setError(uiMessage("请确认自动清理远端旧备份"))
      return
    }
    busy.current = true
    setPhase("saving")
    setError("")
    try {
      await backupApi.updateBackupRetention(editor.destinationId, {
        revision: editor.revision,
        keepLast: Number(value),
        confirm: confirmed,
      })
      setEditor(null)
    } catch (e) {
      setError(errorMessage(e))
    } finally {
      // 离线时回查会暂停。等待版本核对期间允许关闭，仍禁止重复提交。
      setPhase("refreshing")
      await onSaved().catch(() => undefined)
      busy.current = false
      setPhase("idle")
    }
  }

  return (
    <section
      className="min-w-0 border-t border-border/70 pt-4"
      data-backup-subsection="retention"
      data-blue-mail-i18n-ignore
    >
      <header className="flex flex-wrap items-center justify-between gap-3">
        <h3 className="min-w-0 text-sm font-medium wrap-anywhere">{uiText("远端保留策略")}</h3>
        <div className="flex min-w-0 max-w-full flex-wrap items-center gap-2">
          <Badge variant="secondary" className="max-w-full wrap-anywhere">
            {destination.keepLast
              ? uiText("保留最近 {0} 份", [destination.keepLast])
              : uiText("自动清理已关闭")}
          </Badge>
          <Button
            variant="outline"
            size="sm"
            className="min-w-0 max-w-full"
            disabled={!canEdit}
            onClick={() => {
              setEditor({
                count: String(destination.keepLast || 0),
                destinationId: destination.id,
                revision,
              })
              setConfirmed(false)
              setError("")
            }}
          >
            <ActionLabel icon={Settings}>{uiText("设置保留策略")}</ActionLabel>
          </Button>
        </div>
      </header>
      {!editor && refreshNotice}
      <Dialog
        open={!!editor}
        onOpenChange={(open) => {
          if (!open && !saving) setEditor(null)
        }}
      >
        <DialogContent
          className="max-h-[90svh] overflow-y-auto"
          aria-describedby={undefined}
          data-blue-mail-i18n-ignore
        >
          <form onSubmit={submit} className="space-y-4">
            <DialogHeader>
              <DialogTitle>{uiText("设置保留策略")}</DialogTitle>
            </DialogHeader>
            <div className="break-words text-sm font-medium">{destination.name}</div>
            <div className="space-y-2">
              <Label htmlFor={id}>{uiText("保留份数（0 关闭，1 至 {0}）", [maxKeepLast])}</Label>
              <Input
                id={id}
                name="keepLast"
                type="number"
                min={0}
                max={maxKeepLast}
                step={1}
                required
                disabled={saving}
                value={editor?.count || ""}
                onChange={(e) => {
                  const count = e.currentTarget.value
                  setEditor((value) => value && { ...value, count })
                  setConfirmed(false)
                }}
              />
            </div>
            <div role="note" className="rounded-md bg-muted/60 p-3 text-sm">
              {uiText(
                "新备份成功并回读校验后，才清理此地点已确认的旧备份；失败时保留现有版本，不清理其他文件"
              )}
            </div>
            {requiresConfirmation(editor?.count) && (
              <div className="flex items-start gap-3">
                <Checkbox
                  id={`${id}-confirm`}
                  checked={confirmed}
                  disabled={saving}
                  onCheckedChange={(value) => setConfirmed(value === true)}
                />
                <Label htmlFor={`${id}-confirm`} className="leading-normal">
                  {uiText("我确认自动删除超出保留份数的远端旧备份，此操作不可撤销")}
                </Label>
              </div>
            )}
            {(stale || error) && (
              <div role="alert" className="text-sm text-destructive">
                {uiText(stale ? "备份配置已变化，请关闭弹窗并刷新后重试" : error)}
              </div>
            )}
            {refreshNotice}
            <DialogFooter>
              <Button
                type="button"
                variant="outline"
                className="min-w-0"
                disabled={saving}
                onClick={() => setEditor(null)}
              >
                <span className="truncate">{uiText("取消")}</span>
              </Button>
              <Button
                type="submit"
                className="min-w-0"
                disabled={!canEdit || stale || (requiresConfirmation(editor?.count) && !confirmed)}
              >
                <ActionLabel icon={Save} pendingText={saving ? uiText("处理中...") : undefined}>
                  {uiText("保存")}
                </ActionLabel>
              </Button>
            </DialogFooter>
          </form>
        </DialogContent>
      </Dialog>
    </section>
  )
}
