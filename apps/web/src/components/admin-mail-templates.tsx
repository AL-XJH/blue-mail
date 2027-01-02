import { adminApi } from "@/lib/admin-api"
import * as React from "react"
import { RefreshCcw, RotateCcw, Save } from "lucide-react"
import { ActionLabel } from "@/components/action-label"
import { Button } from "@/components/ui/button"
import { Card, CardContent, CardHeader, CardTitle } from "@/components/ui/card"
import { uiMessage, uiText, useLanguage as useUiLanguage } from "@/lib/language"
import { toast } from "@/hooks/use-toast"
import { useIsMutating, useMutation, useQueryClient } from "@tanstack/react-query"
import type { MailTemplate } from "@/lib/api-types"
import { authSessionGeneration, credentialMutationOptions } from "@/lib/auth-session"
import { refreshAfterWrite } from "@/lib/query-cache"
import { ApiError, errorMessage } from "@/lib/ui-errors"
import {
  adminActionAlertClass,
  adminActionIconClassName,
  AdminRetryAlert,
  Empty,
} from "@/components/admin-fields"
import { SelectField } from "@/components/admin-form-fields"
import { ConfirmDialog } from "@/components/confirm-dialog"
import { Input } from "@/components/ui/input"
import { Label } from "@/components/ui/label"
import { Textarea } from "@/components/ui/textarea"
import { cn } from "@/lib/utils"

const templateKey = ["admin", "mail-templates"]
type TemplateList = Awaited<ReturnType<typeof adminApi.mailTemplates>>
type TemplateWrite = { kind: "save" | "reset"; template: MailTemplate }
type TemplateDraft = MailTemplate & { original: MailTemplate }

const MailTemplatesPanel = React.memo(function MailTemplatesPanel({
  templates,
  loading,
  error,
  canUpdate,
  canReset,
}: {
  templates: MailTemplate[]
  loading: boolean
  error?: boolean
  canUpdate: boolean
  canReset: boolean
}) {
  useUiLanguage()

  const qc = useQueryClient()
  const editorId = React.useId()
  const [selectedKey, setSelectedKey] = React.useState("")
  const [confirmReset, setConfirmReset] = React.useState<MailTemplate | null>(null)
  const [pendingTemplateKey, setPendingTemplateKey] = React.useState<string | null>(null)
  const selected = templates.find((template) => template.key === selectedKey) || templates[0]
  React.useEffect(() => {
    if (selected) setSelectedKey(selected.key)
  }, [selected])
  // 只为实际编辑保留草稿。未编辑时直接展示查询中的服务端规范化结果。
  const [draft, setDraft] = React.useState<TemplateDraft | null>(null)
  const busy = useIsMutating({ mutationKey: templateKey }) > 0
  const currentList = () => qc.getQueryState<TemplateList>(templateKey)
  const reload = () => void refreshAfterWrite(qc, templateKey)
  const write = useMutation({
    ...credentialMutationOptions,
    mutationKey: templateKey,
    onMutate: () => ({ generation: authSessionGeneration(), before: currentList() }),
    mutationFn: ({ kind, template }: TemplateWrite) => {
      const { key, revision, subject, bodyText, bodyHtml } = template
      return kind === "reset"
        ? adminApi.resetMailTemplate(key, revision)
        : adminApi.updateMailTemplate(key, { revision, subject, bodyText, bodyHtml })
    },
    onSettled: (saved, failure, { kind, template }, context) => {
      if (!context || context.generation !== authSessionGeneration()) return
      if (!saved) {
        if (
          !(failure instanceof ApiError) ||
          [0, 404, 408, 409].includes(failure.status) ||
          failure.status >= 500
        )
          reload()
        toast({
          title: uiText(kind === "reset" ? "恢复失败" : "保存失败"),
          description: errorMessage(failure),
          variant: "destructive",
        })
        return
      }
      const state = currentList()
      const unchanged =
        state === context.before &&
        state?.status === "success" &&
        state.fetchStatus === "idle" &&
        !state.isInvalidated
      // 先停止写入前的读取，避免它在成功回执之后重新放回旧版正文。
      if (!unchanged) void qc.cancelQueries({ queryKey: templateKey })
      const latest = currentList()
      if (
        latest?.data?.items.some(
          (item) => item.key === template.key && item.revision === template.revision
        )
      ) {
        qc.setQueryData(
          templateKey,
          {
            ...latest.data,
            items: latest.data.items.map((item) => (item.key === saved.key ? saved : item)),
          },
          { updatedAt: latest.dataUpdatedAt }
        )
      }
      // 仅替换仍对应提交版本的单项；列表其余数据继续按原来的新鲜度回查。
      if (!unchanged) void qc.invalidateQueries({ queryKey: templateKey })
      setDraft((current) =>
        current?.key === template.key && current.revision === template.revision ? null : current
      )
      toast({ title: uiText(kind === "reset" ? "模板已恢复" : "模板已保存") })
    },
  })
  function changeDraft(fields: Partial<Pick<MailTemplate, "subject" | "bodyText" | "bodyHtml">>) {
    if (!selected) return
    setDraft((current) => {
      const editor = current?.key === selected.key ? current : { ...selected, original: selected }
      const next = { ...editor, ...fields }
      const { original } = next
      return next.subject === original.subject &&
        next.bodyText === original.bodyText &&
        next.bodyHtml === original.bodyHtml
        ? null
        : next
    })
  }
  function submit(kind: TemplateWrite["kind"], template: MailTemplate) {
    if (qc.isMutating({ mutationKey: templateKey }) || (kind === "reset" ? !canReset : !canUpdate))
      return
    const state = currentList()
    const current = state?.data?.items.find((item) => item.key === template.key)
    if (
      state?.status !== "success" ||
      state.isInvalidated ||
      !template.revision ||
      current?.revision !== template.revision
    ) {
      toast({ title: uiText("邮件模板已更改，请核对最新版本"), variant: "destructive" })
      return
    }
    write.mutate({ kind, template })
  }
  React.useEffect(() => {
    if (
      confirmReset &&
      (!canReset ||
        error ||
        selected?.key !== confirmReset.key ||
        selected.revision !== confirmReset.revision)
    )
      setConfirmReset(null)
  }, [canReset, confirmReset, error, selected])
  if (error && templates.length === 0)
    return (
      <Card>
        <CardContent className="p-6" role="alert">
          <Empty state="error" text={uiText("无法加载模板，请刷新重试")} />
        </CardContent>
      </Card>
    )
  if (loading)
    return (
      <Card>
        <CardContent className="p-6">
          <Empty state="loading" text={uiText("加载中...")} />
        </CardContent>
      </Card>
    )
  if (!selected)
    return (
      <Card>
        <CardContent className="p-6">
          <Empty text={uiText("暂无模板")} />
        </CardContent>
      </Card>
    )
  const editor = draft?.key === selected.key ? draft : selected
  const { subject, bodyText, bodyHtml } = editor
  const unavailable = error || !selected.revision
  const conflict = editor.revision !== selected.revision
  const locked = busy || unavailable || conflict
  const pendingAction = write.isPending ? write.variables.kind : undefined
  return (
    <Card>
      <CardHeader>
        <CardTitle>{uiText("邮件模板")}</CardTitle>
      </CardHeader>
      <CardContent className="space-y-4">
        <SelectField
          label={uiText("模板")}
          value={selected.key}
          disabled={busy}
          onValueChange={(key) => {
            // #24：有未保存修改时先确认，避免静默丢弃编辑内容。
            const dirty =
              subject !== selected.subject ||
              bodyText !== selected.bodyText ||
              bodyHtml !== selected.bodyHtml
            if (dirty && key !== selected.key) setPendingTemplateKey(key)
            else if (key !== selected.key) {
              setDraft(null)
              setSelectedKey(key)
            }
          }}
          items={templates.map((template) => [template.key, template.name])}
        />
        {unavailable ? (
          <AdminRetryAlert disabled={busy} onClick={reload}>
            {uiText("无法加载模板，请刷新重试")}
          </AdminRetryAlert>
        ) : (
          conflict && (
            <div role="alert" className={adminActionAlertClass}>
              {uiText("邮件模板已更改。请先复制要保留的草稿，再载入最新模板。")}
              <Button
                type="button"
                variant="outline"
                size="sm"
                className={cn("min-w-0 max-w-full", adminActionIconClassName)}
                disabled={busy}
                onClick={() => setPendingTemplateKey(selected.key)}
              >
                <ActionLabel icon={RefreshCcw}>{uiText("载入最新模板")}</ActionLabel>
              </Button>
            </div>
          )
        )}
        <ConfirmDialog
          open={pendingTemplateKey !== null}
          title={uiText("放弃未保存的修改？")}
          description={uiText(
            pendingTemplateKey === selected.key
              ? "载入最新模板会丢弃当前未保存的编辑内容。"
              : "切换模板会丢弃当前未保存的编辑内容。"
          )}
          confirmText="放弃修改"
          destructive
          pending={false}
          onOpenChange={(next) => {
            if (!next) setPendingTemplateKey(null)
          }}
          onConfirm={() => {
            if (pendingTemplateKey) {
              setDraft(null)
              setSelectedKey(pendingTemplateKey)
            }
            setPendingTemplateKey(null)
          }}
        />
        <div className="space-y-2">
          <Label htmlFor={`${editorId}-subject`}>{uiText("主题")}</Label>
          <Input
            id={`${editorId}-subject`}
            disabled={busy}
            value={subject}
            onChange={(event) => changeDraft({ subject: event.target.value })}
            onKeyDown={(event) => {
              if (event.key === "Enter") event.preventDefault()
            }}
          />
        </div>
        <div className="grid gap-4 lg:grid-cols-2">
          <div className="space-y-2">
            <Label htmlFor={`${editorId}-text`}>{uiText("纯文本")}</Label>
            <Textarea
              id={`${editorId}-text`}
              disabled={busy}
              value={bodyText}
              onChange={(event) => changeDraft({ bodyText: event.target.value })}
              className="min-h-64 font-mono text-sm"
            />
          </div>
          <div className="space-y-2">
            <Label htmlFor={`${editorId}-html`}>HTML</Label>
            <Textarea
              id={`${editorId}-html`}
              disabled={busy}
              value={bodyHtml}
              onChange={(event) => changeDraft({ bodyHtml: event.target.value })}
              className="min-h-64 font-mono text-sm"
            />
          </div>
        </div>
        {(canUpdate || canReset) && (
          <div className="flex flex-wrap justify-end gap-2">
            {canReset && (
              <Button
                type="button"
                variant="outline"
                className={cn("min-w-0 max-w-full", adminActionIconClassName)}
                disabled={locked}
                onClick={() => setConfirmReset(selected)}
              >
                <ActionLabel
                  icon={RotateCcw}
                  pendingText={pendingAction === "reset" ? uiText("恢复中...") : undefined}
                >
                  {uiText("恢复默认")}
                </ActionLabel>
              </Button>
            )}
            {canUpdate && (
              <Button
                type="button"
                className="min-w-0 max-w-full"
                disabled={locked}
                onClick={() => submit("save", editor)}
              >
                <ActionLabel
                  icon={Save}
                  pendingText={pendingAction === "save" ? uiText("保存中...") : undefined}
                >
                  {uiText("保存模板")}
                </ActionLabel>
              </Button>
            )}
          </div>
        )}
        <ConfirmDialog
          open={!!confirmReset && canReset && !locked}
          title={uiText("恢复默认模板？")}
          description={uiMessage("将覆盖「{0}」当前的主题与正文，恢复为内置内容，且无法撤销。", [
            confirmReset?.name || "",
          ])}
          confirmText={uiText("恢复默认")}
          destructive
          pending={busy}
          onOpenChange={(open) => {
            if (!open) setConfirmReset(null)
          }}
          onConfirm={() => {
            setConfirmReset(null)
            if (confirmReset && !locked) submit("reset", confirmReset)
          }}
        />
      </CardContent>
    </Card>
  )
})

export default MailTemplatesPanel
