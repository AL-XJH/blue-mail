import * as React from "react"
import {
  CheckCheck,
  ChevronRight,
  CircleAlert,
  Clock3,
  Copy,
  FileText,
  FolderOpen,
  ListChecks,
  LoaderCircle,
  Paperclip,
  RotateCcw,
  Search,
  SearchX,
  X,
} from "lucide-react"
import { useMe } from "@/hooks/use-me"
import { toast } from "@/hooks/use-toast"
import { api, type Mailbox } from "@/lib/api"
import { authSessionGeneration } from "@/lib/auth-session"
import { copyToClipboard } from "@/lib/clipboard"
import { singleLineSubject } from "@/lib/compose-subject"
import { templateText } from "@/lib/compose-template-text"
import { matchesDraft } from "@/lib/draft-identity"
import { checkedMailPage, matchesMailDetail, usableComposeBody } from "@/lib/mail-message-cache"
import { hasPermission } from "@/lib/permissions"
import { cn } from "@/lib/utils"
import { ConfirmDialog } from "@/components/confirm-dialog"
import { ComposerDialogHeading } from "@/components/mail-composer-parts"
import { Button } from "@/components/ui/button"
import { Checkbox } from "@/components/ui/checkbox"
import { Dialog, DialogContent, DialogFooter } from "@/components/ui/dialog"
import { Label } from "@/components/ui/label"
import { Input } from "@/components/ui/input"
import { Skeleton } from "@/components/ui/skeleton"
import { Textarea } from "@/components/ui/textarea"
import { uiText } from "@/lib/language"

const suggestions = [
  {
    icon: CheckCheck,
    title: "确认收悉",
    text: "您好，\n\n邮件已收到，谢谢。我会仔细阅读，如有疑问再与您联系。",
  },
  {
    icon: Clock3,
    title: "跟进进度",
    text: "您好，\n\n想了解一下上次沟通的事项目前进展如何，预计何时可以完成？如果有需要我配合的地方，请随时告诉我。\n\n谢谢！",
  },
  {
    icon: ListChecks,
    title: "会议纪要",
    text: "大家好，\n\n以下是本次会议纪要，请查收。\n\n讨论要点：\n\n已确认事项：\n\n后续行动（负责人、截止日期）：\n\n如有遗漏，欢迎补充。",
  },
  {
    icon: Paperclip,
    title: "提交材料",
    text: "您好，\n\n请查收附件中的材料。如需补充信息或调整内容，请告诉我。\n\n谢谢！",
  },
]

type Preview = { title: string; text: string; sourceId?: string }
type PreviewAction = "back" | "close" | "reset"

const errorNotice =
  "rounded-lg border border-destructive/25 bg-destructive/10 px-3 py-2 text-sm leading-5 text-destructive dark:text-rose-300"

type TemplateProps = {
  replacing: boolean
  currentDraftId?: string
  onFillSubject?: (subject: string) => void
  onInsert: (text: string) => boolean
  onClose: () => void
}

export default function ComposeTemplateDialog({
  mailbox,
  ...props
}: TemplateProps & { mailbox?: Mailbox }) {
  if (!mailbox || mailbox.status !== "active" || mailbox.access === "read")
    return <Templates {...props} />
  return <MailboxTemplates {...props} mailbox={mailbox} />
}

function MailboxTemplates({ mailbox, ...props }: TemplateProps & { mailbox: Mailbox }) {
  // 只订阅已验证的账号，不能凭本地快照或写信权限拉取草稿。
  const user = useMe({ enabled: false }).data?.user
  const allowed =
    user &&
    user.id === mailbox.userId &&
    hasPermission(user, "mail.access") &&
    hasPermission(user, "mail.messages.read") &&
    hasPermission(user, "mail.messages.drafts")
  const mailboxId = allowed ? mailbox.id : undefined
  return <Templates key={mailboxId ?? ""} {...props} mailboxId={mailboxId} />
}

function Templates({
  replacing,
  currentDraftId,
  onFillSubject,
  onInsert,
  onClose,
  mailboxId,
}: TemplateProps & { mailboxId?: string }) {
  const [drafts, setDrafts] = React.useState(false)
  const [preview, setPreview] = React.useState<Preview>()
  const [edited, setEdited] = React.useState<string>()
  const [pending, setPending] = React.useState<PreviewAction>()
  const [includeSubject, setIncludeSubject] = React.useState(false)
  const subjectId = React.useId()
  const text = edited ?? preview?.text ?? ""
  const dirty = !!preview && text !== preview.text
  const [failed, setFailed] = React.useState(false)
  const editor = React.useRef<HTMLTextAreaElement>(null)
  const draftEntry = React.useRef<HTMLButtonElement>(null)
  const menuButtons = React.useRef(new Map<string, HTMLButtonElement>())
  const lastSuggestion = React.useRef<string | null>(null)
  const returningToMenu = React.useRef(false)
  const backToTemplates = React.useCallback(() => {
    returningToMenu.current = true
    setDrafts(false)
  }, [])
  const reviewing = !!preview
  // 预览的改动没有进入写信正文，主窗口的自动保存和离页提示都无法保护它。
  React.useEffect(() => {
    if (!dirty) return
    function protect(event: BeforeUnloadEvent) {
      event.preventDefault()
      event.returnValue = ""
    }
    window.addEventListener("beforeunload", protect)
    return () => window.removeEventListener("beforeunload", protect)
  }, [dirty])

  function finish(action: PreviewAction) {
    setPending(undefined)
    setEdited(undefined)
    if (action === "close") onClose()
    if (action === "back") {
      returningToMenu.current = !drafts
      setPreview(undefined)
    }
  }

  function request(action: PreviewAction) {
    if (dirty) setPending(action)
    else finish(action)
  }

  React.useLayoutEffect(() => {
    if (pending) return
    if (reviewing) editor.current?.focus()
    else if (returningToMenu.current && !drafts) {
      returningToMenu.current = false
      const title = lastSuggestion.current
      const button = title ? menuButtons.current.get(title) : draftEntry.current
      button?.focus()
    }
  }, [drafts, reviewing, pending])
  // 列表可能先于新建草稿的回执到达。保留用户已经编辑的预览供复制，
  // 但不能再把当前草稿作为模板插回自身。
  const sameDraft = !!currentDraftId && currentDraftId === preview?.sourceId
  const canIncludeSubject = !!(
    onFillSubject &&
    preview?.sourceId &&
    !sameDraft &&
    !failed &&
    preview.title !== uiText("(无主题)") &&
    preview.title !== "(no subject)" &&
    !/\p{Cc}/u.test(preview.title)
  )
  if (includeSubject && !canIncludeSubject) setIncludeSubject(false)
  return (
    <Dialog
      open
      onOpenChange={(open) => {
        if (!open) request("close")
      }}
    >
      <DialogContent
        className={cn(
          "w-[min(94vw,34rem)] min-w-0 max-w-none rounded-2xl bg-card p-4 text-card-foreground sm:p-5 motion-reduce:animate-none! [&>div.absolute>button]:grid [&>div.absolute>button]:size-8 [&>div.absolute>button]:place-items-center",
          reviewing && "grid-rows-[auto_minmax(8rem,1fr)_auto] gap-3"
        )}
        aria-describedby={undefined}
        onEscapeKeyDown={(event) => {
          // Radix 在捕获阶段先处理 Escape，给输入法和搜索框留出取消机会。
          const input = event.target
          if (
            event.isComposing ||
            event.keyCode === 229 ||
            (input instanceof HTMLInputElement &&
              input.type === "search" &&
              (input.value || input.dataset.filtered))
          )
            event.preventDefault()
        }}
      >
        <ComposerDialogHeading icon={<FileText />}>{uiText("正文模板")}</ComposerDialogHeading>
        {drafts && mailboxId && (
          <div hidden={reviewing} className="min-w-0">
            <DraftTemplates
              mailboxId={mailboxId}
              currentDraftId={currentDraftId}
              reviewing={reviewing}
              onPreview={setPreview}
              onBack={backToTemplates}
            />
          </div>
        )}
        {preview ? (
          <>
            <div className="flex min-h-0 min-w-0 flex-col gap-2.5 overflow-y-auto overscroll-contain rounded-xl border border-border/80 bg-muted/30 p-3">
              <div className="flex min-w-0 shrink-0 items-center gap-2">
                <Label
                  htmlFor="compose-template-text"
                  title={preview.title}
                  className={cn(
                    "min-w-0 flex-1 text-sm leading-5 [overflow-wrap:anywhere]",
                    includeSubject ? "max-h-24 overflow-auto" : "line-clamp-2"
                  )}
                >
                  {uiText("编辑插入内容 · {0}", [preview.title])}
                </Label>
                {dirty && (
                  <Button
                    type="button"
                    variant="ghost"
                    size="sm"
                    className="shrink-0 gap-1 px-2 text-brand-strong"
                    onClick={() => request("reset")}
                  >
                    <RotateCcw aria-hidden="true" />
                    {uiText("还原模板")}
                  </Button>
                )}
              </div>
              <Textarea
                id="compose-template-text"
                ref={editor}
                className="h-[min(36dvh,16rem)] min-h-20 min-w-0 bg-card leading-6 shadow-none motion-reduce:transition-none"
                value={text}
                onChange={(event) => {
                  setPending(undefined)
                  setEdited(event.target.value)
                }}
              />
              {drafts && (
                <p className="shrink-0 text-xs leading-5 text-muted-foreground">
                  {uiText("正文按纯文本插入，不会修改来源草稿。请核对签名和引用内容。")}
                </p>
              )}
              {canIncludeSubject && (
                <div className="flex min-w-0 shrink-0 items-start gap-2">
                  <Checkbox
                    id={subjectId}
                    className="mt-0.5"
                    aria-label={uiText("同时填入草稿主题")}
                    checked={includeSubject}
                    onCheckedChange={(value) => setIncludeSubject(value === true)}
                  />
                  <Label htmlFor={subjectId} className="min-w-0 cursor-pointer text-sm leading-5">
                    {uiText("同时填入草稿主题")}
                  </Label>
                </div>
              )}
              {sameDraft && (
                <p role="alert" className={cn(errorNotice, "shrink-0")}>
                  {uiText("这是正在编辑的草稿，请返回列表选择其他草稿。")}
                </p>
              )}
              {failed && (
                <p role="alert" className={cn(errorNotice, "shrink-0")}>
                  {uiText("正文已变化，请关闭模板并重新选择插入位置。")}
                </p>
              )}
            </div>
            <DialogFooter className="grid grid-cols-2 border-t border-border/80 pt-3 sm:flex">
              <Button
                type="button"
                variant="outline"
                className="sm:mr-auto"
                onClick={() => request("back")}
              >
                {uiText("返回列表")}
              </Button>
              <Button
                type="button"
                variant="outline"
                disabled={!text.trim()}
                onClick={async () => {
                  const generation = authSessionGeneration()
                  const copied = await copyToClipboard(text)
                  if (generation === authSessionGeneration()) {
                    toast({ title: uiText(copied ? "已复制" : "复制失败，请手动选择文本") })
                  }
                }}
              >
                <Copy aria-hidden="true" />
                {uiText("复制文本")}
              </Button>
              <Button
                type="button"
                className="col-span-2 bg-brand-strong text-brand-foreground hover:bg-brand-strong/90 active:bg-brand-strong"
                disabled={sameDraft || failed || !text.trim()}
                onClick={() => {
                  if (!onInsert(text)) {
                    setFailed(true)
                    return
                  }
                  if (canIncludeSubject && includeSubject) onFillSubject?.(preview.title)
                  onClose()
                }}
              >
                {uiText(replacing ? "替换选中文本" : "插入正文")}
              </Button>
            </DialogFooter>
          </>
        ) : drafts ? null : (
          <div className="grid min-w-0 grid-cols-1 gap-2.5 sm:grid-cols-2 [@media(max-height:32rem)]:gap-2">
            {mailboxId && (
              <Button
                ref={draftEntry}
                type="button"
                variant="secondary"
                className="h-auto min-w-0 justify-start gap-3 rounded-xl border-brand/20 bg-brand-soft px-3 py-2 text-left whitespace-normal text-foreground hover:bg-brand-soft/70 sm:col-span-2 motion-reduce:transition-none"
                onClick={() => {
                  lastSuggestion.current = null
                  setDrafts(true)
                }}
              >
                <span
                  aria-hidden="true"
                  className="grid size-8 shrink-0 place-items-center rounded-lg bg-card text-brand-strong"
                >
                  <FolderOpen />
                </span>
                <span className="min-w-0 flex-1">{uiText("从当前邮箱的草稿中选择")}</span>
                <ChevronRight aria-hidden="true" className="text-brand-strong" />
              </Button>
            )}
            {suggestions.map(({ icon: Icon, title, text }) => (
              <Button
                key={title}
                ref={(button) => {
                  if (button) menuButtons.current.set(title, button)
                  else menuButtons.current.delete(title)
                }}
                type="button"
                variant="outline"
                aria-label={uiText(title)}
                className="group grid h-auto min-w-0 grid-cols-[1fr_auto] content-start justify-stretch gap-x-2 gap-y-1.5 rounded-xl px-3 py-2.5 text-left hover:bg-brand-soft/50 motion-reduce:transition-none [@media(max-height:32rem)]:py-2"
                onClick={() => {
                  lastSuggestion.current = title
                  setPreview({ title, text })
                }}
              >
                <span className="flex min-w-0 items-center gap-2 font-semibold">
                  <Icon aria-hidden="true" className="text-brand-strong" />
                  {uiText(title)}
                </span>
                <ChevronRight
                  aria-hidden="true"
                  className="text-muted-foreground group-hover:text-brand-strong motion-safe:transition-transform motion-safe:group-hover:translate-x-0.5"
                />
                <span className="col-span-2 min-w-0 truncate text-[13px] leading-5 font-normal text-muted-foreground sm:line-clamp-2 sm:whitespace-normal">
                  {uiText(text)}
                </span>
              </Button>
            ))}
          </div>
        )}
      </DialogContent>
      {pending && (
        <ConfirmDialog
          open
          destructive
          title={pending === "reset" ? "还原模板原文？" : "放弃模板修改？"}
          description="修改尚未插入正文，放弃后将无法恢复。"
          cancelText="继续编辑"
          confirmText={pending === "reset" ? "确认还原" : "放弃修改"}
          onOpenChange={(open) => {
            if (!open) setPending(undefined)
          }}
          onConfirm={() => finish(pending)}
        />
      )}
    </Dialog>
  )
}

type DraftPage = { q: string; cursors: string[]; rows?: DraftRows }
type DraftRows = { items: { id: string; subject: string; snippet: string }[]; nextCursor?: string }

// 列表与预览只在弹窗中保留，避免搜索词和草稿正文进入持久化查询快照。
const DraftTemplates = React.memo(function DraftTemplates({
  mailboxId,
  currentDraftId,
  reviewing,
  onPreview,
  onBack,
}: {
  mailboxId: string
  currentDraftId?: string
  reviewing: boolean
  onPreview: (preview: Preview) => void
  onBack: () => void
}) {
  const [generation] = React.useState(authSessionGeneration)
  const search = React.useRef<HTMLInputElement>(null)
  const sourceButton = React.useRef<HTMLButtonElement | null>(null)
  React.useLayoutEffect(() => {
    if (reviewing) return
    const source = sourceButton.current
    if (source?.isConnected && !source.disabled) source.focus()
    else search.current?.focus()
  }, [reviewing])
  const [page, setPage] = React.useState<DraftPage>({ q: "", cursors: [""] })
  const { rows } = page
  // 只缓存同一次搜索最近四页的已验证摘要。正文每次重新核验，显式搜索始终刷新。
  const recent = React.useRef(new Map<string, { rows: DraftRows; expires: number }>())
  const [error, setError] = React.useState("")
  const [loadingId, setLoadingId] = React.useState("")
  const list = React.useRef<AbortController | null>(null)
  const detail = React.useRef<AbortController | null>(null)
  React.useLayoutEffect(() => {
    if (loadingId && loadingId === currentDraftId) {
      detail.current?.abort()
      setLoadingId("")
    }
  }, [currentDraftId, loadingId])
  React.useEffect(() => {
    const controller = new AbortController()
    list.current = controller
    const { signal } = controller
    const cursor = page.cursors.at(-1) ?? ""
    async function load() {
      if (generation !== authSessionGeneration()) return
      try {
        const result = await api.messages("Drafts", page.q, cursor, mailboxId, 15, "all", signal)
        if (signal.aborted || generation !== authSessionGeneration()) return
        const { items, nextCursor } = checkedMailPage(result, cursor, mailboxId)
        if (
          (nextCursor && page.cursors.includes(nextCursor)) ||
          items.some((row) => row.folder !== "Drafts" || typeof row.snippet !== "string")
        )
          throw new Error("Invalid draft page")
        const rows = {
          items: items.map(({ id, subject, snippet }) => ({ id, subject, snippet })),
          nextCursor,
        }
        const pages = recent.current
        pages.set(cursor, { rows, expires: performance.now() + 30_000 })
        const oldest = pages.keys().next().value
        if (pages.size > 4 && oldest !== undefined) pages.delete(oldest)
        setPage({ ...page, rows })
      } catch {
        if (!signal.aborted && generation === authSessionGeneration())
          setError("无法加载草稿列表，请重试。")
      }
    }
    if (!page.rows) void load()
    return () => {
      controller.abort()
      detail.current?.abort()
    }
  }, [generation, mailboxId, page])

  function navigate(cursors: string[], query?: string) {
    if (generation !== authSessionGeneration()) return
    const q = query ?? page.q
    if (search.current) search.current.value = q
    if (query !== undefined && q === page.q && page.cursors.length === 1 && !rows && !error) return
    list.current?.abort()
    detail.current?.abort()
    setLoadingId("")
    setError("")
    const pages = recent.current
    if (query !== undefined) pages.clear()
    const cached = pages.get(cursors.at(-1) ?? "")
    if (cached && cached.expires > performance.now()) {
      setPage({ q, cursors, rows: cached.rows })
      return
    }
    // 回退到已淘汰的页时，重新建立后续游标链，避免混用不同批次。
    if (cached || cursors.length < page.cursors.length) pages.clear()
    setPage({ q, cursors })
  }

  function clearSearch() {
    const input = search.current
    if (!input) return
    input.value = ""
    input.focus()
    // 尚未提交的输入不影响当前页，也不应重新拉取列表。
    if (page.q) navigate([""], "")
  }

  async function preview(id: string) {
    if (generation !== authSessionGeneration() || id === currentDraftId) return
    detail.current?.abort()
    const controller = new AbortController()
    detail.current = controller
    const { signal } = controller
    setLoadingId(id)
    setError("")
    try {
      const draft = await api.message(id, { markRead: false, signal })
      if (signal.aborted || generation !== authSessionGeneration()) return
      if (
        !matchesMailDetail(draft, { id, mailboxId }) ||
        !matchesDraft(draft, mailboxId, id) ||
        !usableComposeBody(draft) ||
        typeof draft.subject !== "string"
      )
        throw new Error("Invalid draft detail")
      const text = templateText(draft.bodyHtml, draft.bodyText)
      if (!text.trim()) setError("这封草稿没有可插入的正文文字。")
      else
        onPreview({
          sourceId: id,
          title: singleLineSubject(draft.subject).trim() || uiText("(无主题)"),
          text,
        })
    } catch {
      if (!signal.aborted && generation === authSessionGeneration())
        setError("无法加载草稿正文，请重新选择。")
    } finally {
      if (!signal.aborted) setLoadingId("")
    }
  }

  const available = rows?.items.filter((row) => row.id !== currentDraftId)
  const nextCursor = rows?.nextCursor
  return (
    <div className="grid min-w-0 gap-3">
      <form
        className="flex min-w-0 gap-2"
        onSubmit={(event) => {
          event.preventDefault()
          event.stopPropagation()
          navigate([""], search.current?.value.trim() ?? "")
        }}
      >
        <div className="relative min-w-0 flex-1">
          <Input
            type="search"
            className="peer min-w-0 bg-card pr-9 shadow-none placeholder:text-sm [&::-webkit-search-cancel-button]:hidden"
            placeholder={uiText("搜索当前邮箱的草稿")}
            aria-label={uiText("搜索草稿")}
            data-filtered={page.q ? "true" : undefined}
            ref={search}
            onKeyDown={(event) => {
              if (event.key !== "Escape" || (!event.currentTarget.value && !page.q)) return
              if (event.nativeEvent.isComposing || event.nativeEvent.keyCode === 229) return
              event.preventDefault()
              event.stopPropagation()
              clearSearch()
            }}
          />
          <Button
            type="button"
            size="icon"
            variant="ghost"
            aria-label={uiText("清除草稿搜索")}
            className={cn(
              "absolute top-1/2 right-1 size-8 -translate-y-1/2 text-muted-foreground",
              !page.q && "peer-placeholder-shown:hidden"
            )}
            onClick={clearSearch}
          >
            <X aria-hidden="true" />
          </Button>
        </div>
        <Button
          type="submit"
          variant="outline"
          className="shrink-0 gap-1.5 px-2.5 text-brand-strong hover:text-brand-strong"
        >
          <Search aria-hidden="true" />
          {uiText("搜索")}
        </Button>
      </form>
      {rows && error && (
        <p role="alert" className={cn(errorNotice, "flex items-start gap-2")}>
          <CircleAlert aria-hidden="true" className="mt-0.5 size-4 shrink-0" />
          {uiText(error)}
        </p>
      )}
      <div
        className={cn(
          "grid h-[clamp(7rem,min(45dvh,90svh-13rem),24rem)] min-w-0 gap-1.5 p-1",
          available?.length ? "content-start overflow-y-auto overscroll-contain" : "overflow-hidden"
        )}
      >
        {!rows && !error && (
          <div className="grid content-start gap-1.5 motion-reduce:[&_.skeleton-shimmer]:animate-none!">
            <p
              role="status"
              className="flex h-12 items-center justify-center gap-2 text-sm text-brand-strong"
            >
              <LoaderCircle aria-hidden="true" className="size-4 motion-safe:animate-spin" />
              {uiText("正在加载草稿…")}
            </p>
            {["w-1/2", "w-2/3", "w-2/5", "w-3/5", "w-1/3"].map((width) => (
              <div
                aria-hidden="true"
                key={width}
                className="grid h-[62px] content-center gap-2.5 rounded-xl border border-border/80 px-3"
              >
                <Skeleton className={cn("h-3", width)} />
                <Skeleton className="h-2.5 w-4/5" />
              </div>
            ))}
          </div>
        )}
        {!rows && error && (
          <p
            role="alert"
            className="flex flex-col items-center justify-center gap-3 rounded-xl border border-destructive/20 bg-destructive/5 p-3 text-center text-sm text-destructive dark:text-rose-300"
          >
            <CircleAlert aria-hidden="true" className="size-6" />
            {uiText(error)}
          </p>
        )}
        {available?.length === 0 && (
          <p
            role="status"
            className="flex flex-col items-center justify-center gap-3 rounded-xl border border-dashed border-input bg-muted/30 p-3 text-center text-sm text-muted-foreground"
          >
            <span
              aria-hidden="true"
              className="grid size-11 place-items-center rounded-xl border border-border/80 bg-card text-brand-strong shadow-[var(--control-shadow)]"
            >
              {page.q ? <SearchX className="size-5" /> : <FolderOpen className="size-5" />}
            </span>
            {uiText("本页没有其他草稿。")}
          </p>
        )}
        {available?.map(({ id, subject, snippet }) => (
          <Button
            type="button"
            key={id}
            variant="outline"
            className="grid h-auto min-w-0 grid-cols-[1fr_auto] justify-stretch gap-x-2 gap-y-1 rounded-xl border-border/80 px-3 py-2 text-left shadow-none hover:shadow-none disabled:border-brand/30 disabled:bg-brand-soft disabled:opacity-100 motion-reduce:transition-none"
            aria-label={uiText("预览草稿 {0}", [subject])}
            disabled={loadingId === id}
            onClick={(event) => {
              sourceButton.current = event.currentTarget
              void preview(id)
            }}
          >
            <bdi title={subject} className="min-w-0 truncate font-semibold">
              {subject || uiText("(无主题)")}
            </bdi>
            {loadingId === id ? (
              <LoaderCircle
                aria-hidden="true"
                className="text-brand-strong motion-safe:animate-spin"
              />
            ) : (
              <ChevronRight aria-hidden="true" className="text-muted-foreground" />
            )}
            <span
              className={cn(
                "col-span-2 min-w-0 truncate text-[13px] leading-5 font-normal",
                loadingId === id ? "text-brand-strong" : "text-muted-foreground"
              )}
            >
              {loadingId === id ? uiText("正在加载正文…") : snippet}
            </span>
          </Button>
        ))}
      </div>
      <div className="flex flex-wrap items-center gap-2 border-t border-border/80 pt-3">
        <Button type="button" variant="ghost" size="sm" className="mr-auto" onClick={onBack}>
          {uiText("返回模板")}
        </Button>
        {!rows && error && (
          <Button type="button" variant="outline" size="sm" onClick={() => navigate(page.cursors)}>
            {uiText("重试")}
          </Button>
        )}
        {page.cursors.length > 1 && (
          <Button
            type="button"
            variant="outline"
            size="sm"
            onClick={() => navigate(page.cursors.slice(0, -1))}
          >
            {uiText("上一页")}
          </Button>
        )}
        {nextCursor && (
          <Button
            type="button"
            variant="outline"
            size="sm"
            onClick={() => navigate([...page.cursors, nextCursor])}
          >
            {uiText("下一页")}
          </Button>
        )}
      </div>
    </div>
  )
})
