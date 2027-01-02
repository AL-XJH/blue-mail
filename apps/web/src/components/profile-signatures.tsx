import { uiText, useLanguage as useUiLanguage } from "@/lib/language"
import * as React from "react"
import { isComposing } from "@/lib/utils"
import { searchCaseFold } from "@/lib/text-matcher"
import { Check, Copy, PencilLine, Plus, Save, Trash2, X } from "lucide-react"
import type { Mailbox, MailSignature, SignaturePayload } from "@/lib/api"
import {
  signatureChanges,
  signatureCopy,
  signatureNameLimit,
  type SignatureEditor,
} from "@/lib/signature-copy"
import { ActionLabel } from "@/components/action-label"
import { Button } from "@/components/ui/button"
import { Input } from "@/components/ui/input"
import { Textarea } from "@/components/ui/textarea"
import { Badge } from "@/components/ui/badge"
import { Card, CardContent, CardHeader, CardTitle } from "@/components/ui/card"
import { Checkbox } from "@/components/ui/checkbox"
import {
  Dialog,
  DialogContent,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from "@/components/ui/dialog"
import { ConfirmDialog } from "@/components/confirm-dialog"
import {
  Field,
  EmptyState,
  ProfilePageControls,
  MailboxSelect,
  ProfileRetryAlert,
  profileActionIconClassName,
} from "@/components/profile-fields"

const pageSize = 20

function signatureForm(form: HTMLFormElement, mailboxId: string, isDefault: boolean) {
  // 服务端按去掉首尾空白后的 Unicode 码点数校验，原生 maxLength 会把一个 emoji 计成两个字符。
  for (const [name, label, limit] of [
    ["name", "签名名称", signatureNameLimit],
    ["content", "签名内容", 5000],
  ] as const) {
    const field = form.elements.namedItem(name)
    if (!(field instanceof HTMLInputElement || field instanceof HTMLTextAreaElement)) return
    const value = field.value.trim()
    if (!value || Array.from(value).length > limit) {
      field.setCustomValidity(
        value ? uiText("{0}最多 {1} 个字符", [label, limit]) : uiText("请输入{0}", [label])
      )
      field.reportValidity()
      return
    }
  }
  const data = new FormData(form)
  return {
    name: String(data.get("name") || ""),
    content: String(data.get("content") || ""),
    mailboxId: mailboxId === "all" ? "" : mailboxId,
    isDefault,
  }
}

function clearValidity(event: React.FormEvent<HTMLInputElement | HTMLTextAreaElement>) {
  event.currentTarget.setCustomValidity("")
}

export default function SignaturesSection({
  items,
  mailboxes,
  loading,
  failed,
  retrying,
  onRetry,
  pending,
  creating,
  pendingDefaultId,
  onCreate,
  onUpdate,
  onSetDefault,
  onDelete,
}: {
  items: MailSignature[]
  mailboxes: Mailbox[]
  loading: boolean
  failed: boolean
  retrying: boolean
  onRetry: () => void
  pending: boolean
  creating?: boolean
  pendingDefaultId?: string
  onCreate: (form: SignaturePayload) => Promise<boolean>
  onUpdate: (id: string, changes: Partial<SignaturePayload>) => Promise<boolean>
  onSetDefault: (id: string) => void
  onDelete: (id: string) => Promise<boolean>
}) {
  useUiLanguage()

  const [search, setSearch] = React.useState("")
  const [page, setPage] = React.useState(1)
  const searchInput = React.useRef<HTMLInputElement>(null)
  const editorTrigger = React.useRef<HTMLButtonElement | null>(null)
  const addresses = React.useMemo(
    () => new Map(mailboxes.map((m) => [m.id, m.address])),
    [mailboxes]
  )
  const rows = React.useMemo(
    () =>
      items.map((item) => {
        const mailbox = item.mailboxId
          ? addresses.get(item.mailboxId) || uiText("未知邮箱")
          : uiText("全局签名")
        return { item, mailbox, text: searchCaseFold([item.name, mailbox, item.content].join(" ")) }
      }),
    [items, addresses]
  )
  const matches = React.useMemo(() => {
    const query = searchCaseFold(search.trim())
    if (!query) return rows
    const terms = query.split(/\s+/)
    return rows.filter(({ text }) => terms.every((term) => text.includes(term)))
  }, [rows, search])
  const pages = Math.max(1, Math.ceil(matches.length / pageSize))
  const current = Math.min(page, pages)
  React.useEffect(() => setPage((value) => Math.min(value, pages)), [pages])
  const defaultFocus = React.useRef<{
    source: HTMLButtonElement
    target: HTMLButtonElement | null
  } | null>(null)
  React.useLayoutEffect(() => {
    const request = defaultFocus.current
    if (!request) return
    const active = document.activeElement
    if (active && active !== document.body && active !== request.source) {
      defaultFocus.current = null
      return
    }
    if (request.source.isConnected || pending) return
    defaultFocus.current = null
    if (request.target?.isConnected && !request.target.disabled)
      request.target.focus({ preventScroll: true })
  }, [items, pending])
  const saving = React.useRef(false)
  const composing = React.useRef(false)
  const [mailboxId, setMailboxId] = React.useState("all")
  const [isDefault, setIsDefault] = React.useState(false)
  const [editor, setEditor] = React.useState<{
    original: SignatureEditor
    mailboxId: string
    isDefault: boolean
  } | null>(null)
  function openEditor(original: SignatureEditor, trigger: HTMLButtonElement) {
    editorTrigger.current = trigger
    setEditor({ original, mailboxId: original.mailboxId, isDefault: original.isDefault })
  }
  const editing = editor?.original
  React.useEffect(() => {
    composing.current = false
  }, [editing])
  const copying = editing?.id === null
  // 设置默认签名会更新同范围所有签名的时间戳，只比较实际字段。副本独立于原记录。
  function hasChanged(original: SignatureEditor | null | undefined) {
    if (!original || original.id === null) return false
    const latest = items.find((item) => item.id === original.id)
    return !latest || Object.keys(signatureChanges(original, latest)).length > 0
  }
  const conflict = hasChanged(editing)
  const unavailable = loading || failed || retrying
  const editDisabled = conflict || ((!copying || !!editor?.isDefault) && unavailable)
  const [removal, setRemoval] = React.useState<MailSignature | null>(null)
  const removalWarning = failed
    ? uiText("签名列表刷新失败，请取消后重试。")
    : hasChanged(removal)
      ? uiText("签名已被修改或删除，请取消后重新核对。")
      : ""
  async function confirmRemove() {
    if (!removal || pending || saving.current || unavailable || removalWarning) return
    saving.current = true
    try {
      if (await onDelete(removal.id)) setRemoval(null)
    } catch {
      // 删除失败时保留确认框，待列表核对后再重试。
    } finally {
      saving.current = false
    }
  }
  const editingMailboxId = editor?.mailboxId || "all"
  const editingIsDefault = editor?.isDefault || false
  const missingMailbox = mailboxId !== "all" && !addresses.has(mailboxId)
  const missingEditingMailbox = editingMailboxId !== "all" && !addresses.has(editingMailboxId)
  function resetCreateForm(form: HTMLFormElement) {
    form.reset()
    setMailboxId("all")
    setIsDefault(false)
  }
  async function save(event: React.FormEvent<HTMLFormElement>, target?: SignatureEditor) {
    event.preventDefault()
    if (
      pending ||
      saving.current ||
      (target
        ? editDisabled || missingEditingMailbox
        : missingMailbox || (isDefault && unavailable))
    )
      return
    const element = event.currentTarget
    const form = signatureForm(
      element,
      target ? editingMailboxId : mailboxId,
      target ? editingIsDefault : isDefault
    )
    if (!form) return
    saving.current = true
    try {
      if (target && target.id !== null) {
        const changes = signatureChanges(target, form)
        if (Object.keys(changes).length && !(await onUpdate(target.id, changes))) return
        setEditor(null)
      } else if (await onCreate(form)) {
        // 副本在独立弹窗中编辑，保留上方新建表单里未保存的签名。
        if (target) setEditor(null)
        else resetCreateForm(element)
        setPage(1)
        setSearch("")
      }
    } catch {
      // 保留原输入，错误由 mutation 提示。
    } finally {
      saving.current = false
    }
  }
  return (
    <div className="space-y-6">
      <Card>
        <CardHeader>
          <div className="flex items-start justify-between gap-4">
            <div>
              <CardTitle>{uiText("签名管理")}</CardTitle>
              <p className="text-sm text-muted-foreground">
                {uiText("支持全局签名和按发件邮箱绑定的默认签名。")}
              </p>
            </div>
          </div>
        </CardHeader>
        <CardContent>
          <form
            className="space-y-4 rounded-lg border border-border/70 bg-muted/20 p-4"
            onSubmit={(event) => void save(event)}
          >
            <div className="grid gap-4 md:grid-cols-2">
              <Field label={uiText("签名名称")}>
                <Input
                  name="name"
                  onInput={clearValidity}
                  disabled={pending}
                  required
                  placeholder={uiText("例如：默认签名")}
                />
              </Field>
              <Field label={uiText("绑定邮箱")}>
                <MailboxSelect
                  disabled={pending}
                  value={mailboxId}
                  mailboxes={mailboxes}
                  onChange={setMailboxId}
                />
              </Field>
            </div>
            {missingMailbox && (
              <p role="alert" className="text-sm text-destructive">
                {uiText("绑定邮箱当前不可用，请重新选择或等待列表更新。")}
              </p>
            )}
            <Field label={uiText("签名内容")}>
              <Textarea
                disabled={pending}
                onInput={clearValidity}
                name="content"
                required
                className="min-h-40"
                placeholder={uiText("支持多行文本，写信时会自动转为 HTML")}
              />
            </Field>
            <label className="flex items-center gap-3 text-sm font-medium">
              <Checkbox
                disabled={pending}
                checked={isDefault}
                onCheckedChange={(value) => setIsDefault(value === true)}
              />
              <span>{uiText("设为当前范围默认签名")}</span>
            </label>
            <Button
              className="min-w-0 max-w-full"
              disabled={pending || missingMailbox || (isDefault && unavailable)}
            >
              <ActionLabel
                icon={Plus}
                pendingText={creating && !copying ? uiText("保存中...") : undefined}
              >
                {uiText("创建签名")}
              </ActionLabel>
            </Button>
          </form>
        </CardContent>
      </Card>

      <Card>
        <CardHeader>
          <div className="flex flex-wrap items-center justify-between gap-3">
            <CardTitle>{uiText("签名列表")}</CardTitle>
            <span role="status" className="text-xs tabular-nums text-muted-foreground">
              {loading
                ? uiText("加载中...")
                : !failed && uiText("{0} / {1} 个签名", [matches.length, items.length])}
            </span>
          </div>
          <Input
            ref={searchInput}
            type="search"
            value={search}
            aria-label={uiText("搜索签名")}
            placeholder={uiText("搜索名称、内容或绑定邮箱")}
            onChange={(event) => {
              setSearch(event.target.value)
              setPage(1)
            }}
          />
          {pages > 1 && (
            <div className="@container flex justify-end">
              <ProfilePageControls page={current} pages={pages} onPageChange={setPage} />
            </div>
          )}
        </CardHeader>
        <CardContent className="space-y-3">
          {failed && (
            <ProfileRetryAlert
              className="justify-start text-destructive"
              aria-busy={retrying}
              disabled={retrying}
              onRetry={onRetry}
            >
              {uiText(
                items.length ? "刷新失败，当前显示上次加载的签名。" : "签名列表加载失败，请重试。"
              )}
            </ProfileRetryAlert>
          )}
          {matches.slice((current - 1) * pageSize, current * pageSize).map(({ item, mailbox }) => {
            return (
              <div key={item.id} className="rounded-lg bg-muted/40 p-4">
                <div className="flex flex-wrap items-start justify-between gap-3">
                  <div className="min-w-0">
                    <div className="flex flex-wrap items-center gap-2">
                      <div className="break-all font-medium">{item.name}</div>
                      {item.isDefault && <Badge>{uiText("默认")}</Badge>}
                      <Badge variant="outline" className="max-w-full" title={mailbox}>
                        <span className="truncate">{mailbox}</span>
                      </Badge>
                    </div>
                    <div className="mt-2 break-words whitespace-pre-wrap text-sm text-muted-foreground [overflow-wrap:anywhere]">
                      {item.content}
                    </div>
                  </div>
                  <div className="flex min-w-0 max-w-full flex-wrap items-center gap-1">
                    {!item.isDefault && (
                      <Button
                        variant="outline"
                        size="sm"
                        className={"min-w-0 max-w-full " + profileActionIconClassName}
                        disabled={pending || unavailable}
                        onClick={(event) => {
                          const source = event.currentTarget
                          defaultFocus.current =
                            event.detail === 0 && document.activeElement === source
                              ? {
                                  source,
                                  target:
                                    source.parentElement?.querySelector<HTMLButtonElement>(
                                      "[data-signature-edit]"
                                    ) ?? null,
                                }
                              : null
                          onSetDefault(item.id)
                        }}
                        onBlur={(event) => {
                          if (
                            defaultFocus.current?.source === event.currentTarget &&
                            event.relatedTarget &&
                            event.relatedTarget !== document.body
                          )
                            defaultFocus.current = null
                        }}
                      >
                        <ActionLabel
                          icon={Check}
                          pendingText={
                            pendingDefaultId === item.id ? uiText("处理中...") : undefined
                          }
                        >
                          {uiText("设为默认")}
                        </ActionLabel>
                      </Button>
                    )}
                    <div className="flex min-w-0 flex-wrap gap-1">
                      <Button
                        type="button"
                        variant="ghost"
                        size="icon"
                        className="size-8"
                        disabled={pending}
                        aria-label={uiText("创建签名副本 {0}", [item.name])}
                        title={uiText("创建副本")}
                        onClick={(event) =>
                          openEditor(signatureCopy(item, items), event.currentTarget)
                        }
                      >
                        <Copy aria-hidden="true" />
                      </Button>
                      <Button
                        variant="ghost"
                        size="icon"
                        className="size-8"
                        disabled={pending}
                        aria-label={uiText("编辑签名 {0}", [item.name])}
                        data-signature-edit
                        onClick={(event) => openEditor(item, event.currentTarget)}
                      >
                        <PencilLine aria-hidden="true" />
                      </Button>
                      <Button
                        variant="destructive"
                        size="icon"
                        aria-label={uiText("删除签名 {0}", [item.name])}
                        className="size-8"
                        disabled={pending || unavailable}
                        onClick={() => setRemoval(item)}
                      >
                        <Trash2 aria-hidden="true" />
                      </Button>
                    </div>
                  </div>
                </div>
              </div>
            )
          })}
          {!loading && !failed && matches.length === 0 && (
            <EmptyState text={uiText(items.length ? "没有匹配的签名" : "暂无签名")} />
          )}
        </CardContent>
      </Card>
      <Dialog
        open={!!editing}
        onOpenChange={(open) => {
          if (!open && !saving.current && !pending) setEditor(null)
        }}
      >
        <DialogContent
          closeDisabled={pending}
          aria-describedby={undefined}
          onCloseAutoFocus={(event) => {
            event.preventDefault()
            const trigger = editorTrigger.current
            editorTrigger.current = null
            const target = trigger?.isConnected && !trigger.disabled ? trigger : searchInput.current
            target?.focus({ preventScroll: true })
          }}
          onCompositionStartCapture={() => {
            composing.current = true
          }}
          onCompositionEndCapture={() => {
            composing.current = false
          }}
          onEscapeKeyDown={(event) => {
            if (composing.current || isComposing(event)) event.preventDefault()
          }}
          className="max-h-[92dvh] grid-cols-[minmax(0,1fr)] overflow-y-auto sm:max-w-2xl"
        >
          <DialogHeader>
            <DialogTitle>{uiText(copying ? "创建签名副本" : "编辑签名")}</DialogTitle>
          </DialogHeader>
          {editing && (
            <form
              key={editing.id ?? "copy"}
              className="space-y-4"
              onSubmit={(event) => void save(event, editing)}
            >
              <div className="grid gap-4 md:grid-cols-2">
                <Field label={uiText("签名名称")}>
                  <Input
                    name="name"
                    onInput={clearValidity}
                    disabled={pending}
                    defaultValue={editing.name}
                    required
                  />
                </Field>
                <Field label={uiText("绑定邮箱")}>
                  <MailboxSelect
                    disabled={pending}
                    value={editingMailboxId}
                    mailboxes={mailboxes}
                    onChange={(value) =>
                      setEditor((current) =>
                        current ? { ...current, mailboxId: value === "all" ? "" : value } : current
                      )
                    }
                  />
                </Field>
              </div>
              {missingEditingMailbox && (
                <p role="alert" className="text-sm text-destructive">
                  {uiText("绑定邮箱当前不可用，请重新选择或等待列表更新。")}
                </p>
              )}
              <Field label={uiText("签名内容")}>
                <Textarea
                  disabled={pending}
                  onInput={clearValidity}
                  name="content"
                  required
                  className="min-h-44"
                  defaultValue={editing.content}
                />
              </Field>
              <label className="flex items-center gap-3 text-sm font-medium">
                <Checkbox
                  disabled={pending}
                  checked={editingIsDefault}
                  onCheckedChange={(value) =>
                    setEditor((current) =>
                      current ? { ...current, isDefault: value === true } : current
                    )
                  }
                />
                <span>{uiText("设为当前范围默认签名")}</span>
              </label>
              {(!copying || editingIsDefault) && failed && (
                <ProfileRetryAlert
                  className="justify-start text-destructive"
                  aria-busy={retrying}
                  disabled={retrying}
                  onRetry={onRetry}
                >
                  {uiText("签名列表加载失败，请重试。")}
                </ProfileRetryAlert>
              )}
              {conflict && (
                <p role="alert" className="text-sm text-destructive">
                  {uiText("签名已被修改或删除。请先复制要保留的内容，再关闭弹窗核对最新签名。")}
                </p>
              )}
              <DialogFooter className="[&>button]:w-full [&>button]:min-w-0 sm:[&>button]:w-auto">
                <Button
                  type="button"
                  variant="outline"
                  className={profileActionIconClassName}
                  disabled={pending}
                  onClick={() => setEditor(null)}
                >
                  <ActionLabel icon={X}>{uiText("取消")}</ActionLabel>
                </Button>
                <Button disabled={pending || editDisabled || missingEditingMailbox}>
                  <ActionLabel
                    icon={copying ? Copy : Save}
                    pendingText={pending ? uiText("保存中...") : undefined}
                  >
                    {uiText(copying ? "创建副本" : "保存修改")}
                  </ActionLabel>
                </Button>
              </DialogFooter>
            </form>
          )}
        </DialogContent>
      </Dialog>
      <ConfirmDialog
        open={!!removal}
        title={uiText("删除签名？")}
        description={
          removal
            ? [uiText("签名“{0}”将被删除。", [removal.name]), removalWarning]
                .filter(Boolean)
                .join("\n")
            : undefined
        }
        confirmText={uiText("删除签名")}
        destructive
        pending={pending}
        confirmDisabled={unavailable || !!removalWarning}
        onOpenChange={(open) => {
          if (!open && !saving.current) setRemoval(null)
        }}
        onConfirm={() => void confirmRemove()}
      />
    </div>
  )
}
