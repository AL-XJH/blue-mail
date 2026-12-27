import * as React from "react"
import { Button } from "@/components/ui/button"
import { Card, CardContent, CardHeader, CardTitle } from "@/components/ui/card"
import { uiMessage, uiText, useLanguage as useUiLanguage } from "@/lib/language"
import { toast } from "@/hooks/use-toast"
import { useMutation, useQueryClient } from "@tanstack/react-query"
import { api, type MailTemplate } from "@/lib/api"
import { errorMessage } from "@/lib/ui-errors"
import { Empty } from "@/components/admin-fields"
import { SelectField } from "@/components/admin-form-fields"
import { ConfirmDialog } from "@/components/confirm-dialog"
import { Input } from "@/components/ui/input"
import { Label } from "@/components/ui/label"
import { Textarea } from "@/components/ui/textarea"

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
  const [selectedKey, setSelectedKey] = React.useState("")
  const [confirmReset, setConfirmReset] = React.useState(false)
  const [pendingTemplateKey, setPendingTemplateKey] = React.useState<string | null>(null)
  const selected = templates.find((template) => template.key === selectedKey) || templates[0]
  React.useEffect(() => {
    if (selected) setSelectedKey(selected.key)
  }, [selected])
  // 只为实际编辑保留草稿。未编辑时直接展示查询中的服务端规范化结果。
  const [draft, setDraft] = React.useState<MailTemplate | null>(null)
  function applyTemplate(template: MailTemplate) {
    const queryKey = ["admin", "mail-templates"]
    void qc.cancelQueries({ queryKey, exact: true })
    qc.setQueryData<Awaited<ReturnType<typeof api.mailTemplates>>>(
      queryKey,
      (current) =>
        current && {
          ...current,
          items: current.items.map((item) => (item.key === template.key ? template : item)),
        }
    )
    setDraft((current) => (current?.key === template.key ? null : current))
  }
  const save = useMutation({
    mutationFn: ({ key, subject, bodyText, bodyHtml }: MailTemplate) =>
      api.updateMailTemplate(key, { subject, bodyText, bodyHtml }),
    onSuccess: (template) => {
      applyTemplate(template)
      toast({ title: uiText("模板已保存") })
    },
    onError: (e) => toast({ title: uiText("保存失败"), description: errorMessage(e) }),
  })
  const reset = useMutation({
    mutationFn: api.resetMailTemplate,
    onSuccess: (template) => {
      applyTemplate(template)
      toast({ title: uiText("模板已恢复") })
    },
    onError: (e) => toast({ title: uiText("恢复失败"), description: errorMessage(e) }),
  })
  const busy = save.isPending || reset.isPending
  if (error && templates.length === 0)
    return (
      <Card>
        <CardContent className="p-6" role="alert">
          <Empty text={uiText("无法加载模板，请刷新重试")} />
        </CardContent>
      </Card>
    )
  if (loading)
    return (
      <Card>
        <CardContent className="p-6">
          <Empty text={uiText("加载中...")} />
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
        <ConfirmDialog
          open={pendingTemplateKey !== null}
          title={uiText("放弃未保存的修改？")}
          description={uiText("切换模板会丢弃当前未保存的编辑内容。")}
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
          <Label>{uiText("主题")}</Label>
          <Input
            disabled={busy}
            value={subject}
            onChange={(event) => setDraft({ ...editor, subject: event.target.value })}
            onKeyDown={(event) => {
              if (event.key === "Enter") event.preventDefault()
            }}
          />
        </div>
        <div className="grid gap-4 lg:grid-cols-2">
          <div className="space-y-2">
            <Label>{uiText("纯文本")}</Label>
            <Textarea
              disabled={busy}
              value={bodyText}
              onChange={(event) => setDraft({ ...editor, bodyText: event.target.value })}
              className="min-h-64 font-mono text-sm"
            />
          </div>
          <div className="space-y-2">
            <Label>HTML</Label>
            <Textarea
              disabled={busy}
              value={bodyHtml}
              onChange={(event) => setDraft({ ...editor, bodyHtml: event.target.value })}
              className="min-h-64 font-mono text-sm"
            />
          </div>
        </div>
        {(canUpdate || canReset) && (
          <div className="flex justify-end gap-2">
            {canReset && (
              <Button
                type="button"
                variant="outline"
                disabled={busy}
                onClick={() => setConfirmReset(true)}
              >
                {reset.isPending ? uiText("恢复中...") : uiText("恢复默认")}
              </Button>
            )}
            {canUpdate && (
              <Button type="button" disabled={busy} onClick={() => save.mutate(editor)}>
                {save.isPending ? uiText("保存中...") : uiText("保存模板")}
              </Button>
            )}
          </div>
        )}
        <ConfirmDialog
          open={confirmReset}
          title={uiText("恢复默认模板？")}
          description={uiMessage("将覆盖「{0}」当前的主题与正文，恢复为内置内容，且无法撤销。", [
            selected.name,
          ])}
          confirmText={uiText("恢复默认")}
          destructive
          pending={reset.isPending}
          onOpenChange={setConfirmReset}
          onConfirm={() => {
            setConfirmReset(false)
            reset.mutate(selected.key)
          }}
        />
      </CardContent>
    </Card>
  )
})

export default MailTemplatesPanel
