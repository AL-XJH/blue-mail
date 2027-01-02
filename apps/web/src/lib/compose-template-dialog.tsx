import * as React from "react"
import {
  ArrowLeft,
  ChevronLeft,
  ChevronRight,
  Copy,
  FileText,
  FolderOpen,
  RotateCcw,
  Search,
  X,
} from "lucide-react"
import { useMe } from "@/hooks/use-me"
import { toast } from "@/hooks/use-toast"
import { api, type Mailbox } from "@/lib/api"
import { authSessionGeneration } from "@/lib/auth-session"
import { copyToClipboard } from "@/lib/clipboard"
import { templateText } from "@/lib/compose-template-text"
import { matchesDraft } from "@/lib/draft-identity"
import { checkedMailPage, matchesMailDetail, usableComposeBody } from "@/lib/mail-message-cache"
import { hasPermission } from "@/lib/permissions"
import { cn, isComposing } from "@/lib/utils"
import { ActionLabel } from "@/components/action-label"
import { ComposerDialogHeading } from "@/components/mail-composer-parts"
import { Skeleton } from "@/components/ui/skeleton"
import { Button } from "@/components/ui/button"
import { Dialog, DialogContent, DialogFooter } from "@/components/ui/dialog"
import { Label } from "@/components/ui/label"
import { Input } from "@/components/ui/input"
import { Textarea } from "@/components/ui/textarea"
import { uiText } from "@/lib/language"

const suggestions = [
  { title: "确认收悉", text: "您好，\n\n邮件已收到，谢谢。我会仔细阅读，如有疑问再与您联系。" },
  {
    title: "跟进进度",
    text: "您好，\n\n想了解一下上次沟通的事项目前进展如何，预计何时可以完成？如果有需要我配合的地方，请随时告诉我。\n\n谢谢！",
  },
  {
    title: "会议纪要",
    text: "大家好，\n\n以下是本次会议纪要，请查收。\n\n讨论要点：\n\n已确认事项：\n\n后续行动（负责人、截止日期）：\n\n如有遗漏，欢迎补充。",
  },
  {
    title: "提交材料",
    text: "您好，\n\n请查收附件中的材料。如需补充信息或调整内容，请告诉我。\n\n谢谢！",
  },
]

type Preview = { title: string; text: string; sourceId?: string }

const errorNotice =
  "rounded-lg border border-destructive/25 bg-destructive/10 px-3 py-2 text-sm leading-5 text-destructive"

type TemplateProps = {
  replacing: boolean
  currentDraftId?: string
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
  onInsert,
  onClose,
  mailboxId,
}: TemplateProps & { mailboxId?: string }) {
  const [drafts, setDrafts] = React.useState(false)
  const [preview, setPreview] = React.useState<Preview>()
  const [failed, setFailed] = React.useState(false)
  const editor = React.useRef<HTMLTextAreaElement>(null)
  const composing = React.useRef(false)
  const draftEntry = React.useRef<HTMLButtonElement>(null)
  const menuButtons = React.useRef(new Map<string, HTMLButtonElement>())
  const lastSuggestion = React.useRef<string | null>(null)
  const returningToMenu = React.useRef(false)
  const backToTemplates = React.useCallback(() => {
    returningToMenu.current = true
    setDrafts(false)
  }, [])
  const reviewing = !!preview
  React.useLayoutEffect(() => {
    if (reviewing) editor.current?.focus()
    else if (returningToMenu.current && !drafts) {
      returningToMenu.current = false
      const title = lastSuggestion.current
      const button = title ? menuButtons.current.get(title) : draftEntry.current
      button?.focus()
    }
  }, [drafts, reviewing])
  // 列表可能先于新建草稿的回执到达。保留用户已经编辑的预览供复制，
  // 但不能再把当前草稿作为模板插回自身。
  const sameDraft = !!currentDraftId && currentDraftId === preview?.sourceId
  return (
    <Dialog
      open
      onOpenChange={(open) => {
        if (!open) onClose()
      }}
    >
      <DialogContent
        className="w-[min(94vw,34rem)] min-w-0 max-w-none rounded-2xl bg-card p-4 text-card-foreground sm:p-5 motion-reduce:animate-none"
        aria-describedby={undefined}
        onCompositionStartCapture={() => {
          composing.current = true
        }}
        onCompositionEndCapture={() => {
          composing.current = false
        }}
        onEscapeKeyDown={(event) => {
          // Radix 在捕获阶段先处理 Escape，给输入法和搜索框留出取消机会。
          if (composing.current || isComposing(event)) {
            event.preventDefault()
            return
          }
          const input = event.target
          if (
            input instanceof HTMLInputElement &&
            input.type === "search" &&
            (input.value || input.dataset.filtered)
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
            <div className="grid min-w-0 gap-2.5 rounded-xl border border-border/80 bg-muted/30 p-3">
              <Label
                htmlFor="compose-template-text"
                className="min-w-0 text-sm leading-5 [overflow-wrap:anywhere]"
              >
                {uiText("编辑插入内容 · {0}", [preview.title])}
              </Label>
              <Textarea
                id="compose-template-text"
                ref={editor}
                className="h-[min(36dvh,16rem)] bg-card leading-6"
                value={preview.text}
                onChange={(e) => setPreview({ ...preview, text: e.target.value })}
              />
              {drafts && (
                <p className="text-xs leading-5 text-muted-foreground">
                  {uiText("仅插入上方纯文本，不会修改来源草稿。请核对签名和引用内容。")}
                </p>
              )}
              {sameDraft && (
                <p role="alert" className={errorNotice}>
                  {uiText("这是正在编辑的草稿，请返回列表选择其他草稿。")}
                </p>
              )}
              {failed && (
                <p role="alert" className={errorNotice}>
                  {uiText("正文已变化，请关闭模板并重新选择插入位置。")}
                </p>
              )}
            </div>
            <DialogFooter className="border-t border-border/80 pt-3 [&>button]:min-w-0">
              <Button
                type="button"
                variant="outline"
                onClick={() => {
                  returningToMenu.current = !drafts
                  setPreview(undefined)
                }}
              >
                <ActionLabel icon={ArrowLeft}>{uiText("返回列表")}</ActionLabel>
              </Button>
              <Button
                type="button"
                variant="outline"
                disabled={!preview.text.trim()}
                onClick={async () => {
                  const generation = authSessionGeneration()
                  const copied = await copyToClipboard(preview.text)
                  if (generation === authSessionGeneration()) {
                    toast({ title: uiText(copied ? "已复制" : "复制失败，请手动选择文本") })
                  }
                }}
              >
                <ActionLabel icon={Copy}>{uiText("复制文本")}</ActionLabel>
              </Button>
              <Button
                type="button"
                disabled={sameDraft || failed || !preview.text.trim()}
                onClick={() => {
                  if (onInsert(preview.text)) onClose()
                  else setFailed(true)
                }}
              >
                <ActionLabel icon={FileText}>
                  {uiText(replacing ? "替换选中文本" : "插入正文")}
                </ActionLabel>
              </Button>
            </DialogFooter>
          </>
        ) : drafts ? null : (
          <div className="grid min-w-0 grid-cols-1 gap-2.5 sm:grid-cols-2">
            {mailboxId && (
              <Button
                ref={draftEntry}
                type="button"
                variant="outline"
                className="h-auto min-w-0 justify-start gap-3 px-3 py-2 text-left whitespace-normal sm:col-span-2"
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
            {suggestions.map(({ title, text }) => (
              <Button
                key={title}
                ref={(button) => {
                  if (button) menuButtons.current.set(title, button)
                  else menuButtons.current.delete(title)
                }}
                type="button"
                variant="outline"
                aria-label={uiText(title)}
                className="grid h-auto min-w-0 grid-cols-[1fr_auto] justify-stretch gap-x-2 gap-y-1 px-3 py-2.5 text-left"
                onClick={() => {
                  lastSuggestion.current = title
                  setPreview({ title, text })
                }}
              >
                <span className="min-w-0 truncate font-semibold">{uiText(title)}</span>
                <ChevronRight aria-hidden="true" className="text-muted-foreground" />
                <span className="col-span-2 min-w-0 truncate text-xs leading-5 font-normal text-muted-foreground">
                  {uiText(text)}
                </span>
              </Button>
            ))}
          </div>
        )}
      </DialogContent>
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
  const listViewport = React.useRef<HTMLDivElement>(null)
  const cursor = page.cursors.at(-1) ?? ""
  React.useLayoutEffect(() => {
    listViewport.current?.scrollTo(0, 0)
  }, [page.q, cursor])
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
    if (query !== undefined && search.current) search.current.value = q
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
      else onPreview({ sourceId: id, title: draft.subject || uiText("(无主题)"), text })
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
        className="flex min-w-0 flex-wrap gap-2"
        onSubmit={(event) => {
          event.preventDefault()
          event.stopPropagation()
          navigate([""], search.current?.value.trim() ?? "")
        }}
      >
        <div className="relative min-w-0 flex-1 basis-48">
          <Input
            type="search"
            className="peer min-w-0 bg-card pr-9 [&::-webkit-search-cancel-button]:hidden"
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
              "absolute top-1/2 right-1 size-8 -translate-y-1/2",
              !page.q && "peer-placeholder-shown:hidden"
            )}
            onClick={clearSearch}
          >
            <X aria-hidden="true" />
          </Button>
        </div>
        <Button type="submit" variant="outline" className="min-w-0 max-w-full shrink-0">
          <ActionLabel icon={Search}>{uiText("搜索")}</ActionLabel>
        </Button>
      </form>
      {error && (
        <p role="alert" className={errorNotice}>
          {uiText(error)}
        </p>
      )}
      {!rows && !error && (
        <div className="grid gap-3 rounded-xl border border-border/80 bg-muted/30 p-3">
          <p role="status" className="text-sm text-muted-foreground">
            {uiText("正在加载草稿…")}
          </p>
          <div aria-hidden="true" className="grid gap-2">
            <Skeleton className="h-2 w-2/5 rounded-full bg-border" />
            <Skeleton className="h-2 w-3/5 rounded-full bg-border" />
          </div>
        </div>
      )}
      {available?.length === 0 && (
        <p
          role="status"
          className="rounded-xl border border-dashed border-border bg-muted/30 px-3 py-5 text-center text-sm text-muted-foreground"
        >
          {uiText("本页没有其他草稿。")}
        </p>
      )}
      <div
        ref={listViewport}
        className="grid max-h-[45dvh] min-w-0 gap-1.5 overflow-y-auto p-1 empty:hidden"
      >
        {available?.map(({ id, subject, snippet }) => (
          <Button
            type="button"
            key={id}
            variant="outline"
            className="grid h-auto min-w-0 grid-cols-[1fr_auto] justify-stretch gap-x-2 gap-y-1 px-3 py-2 text-left aria-disabled:pointer-events-none aria-disabled:opacity-50"
            aria-label={uiText("预览草稿 {0}", [subject])}
            aria-disabled={loadingId === id}
            aria-busy={loadingId === id}
            onClick={(event) => {
              if (loadingId === id) return
              sourceButton.current = event.currentTarget
              void preview(id)
            }}
          >
            <bdi className="min-w-0 truncate font-semibold">{subject || uiText("(无主题)")}</bdi>
            <ChevronRight aria-hidden="true" className="text-muted-foreground" />
            <span className="col-span-2 min-w-0 truncate text-xs leading-5 font-normal text-muted-foreground">
              {loadingId === id ? uiText("正在加载正文…") : snippet}
            </span>
          </Button>
        ))}
      </div>
      <div className="flex min-w-0 flex-wrap items-center gap-2 border-t border-border/80 pt-3 [&>button]:min-w-0 [&>button]:max-w-full">
        <Button type="button" variant="ghost" size="sm" className="mr-auto" onClick={onBack}>
          <ActionLabel icon={ArrowLeft}>{uiText("返回模板")}</ActionLabel>
        </Button>
        {!rows && error && (
          <Button type="button" variant="outline" size="sm" onClick={() => navigate(page.cursors)}>
            <ActionLabel icon={RotateCcw}>{uiText("重试")}</ActionLabel>
          </Button>
        )}
        {page.cursors.length > 1 && (
          <Button
            type="button"
            variant="outline"
            size="sm"
            onClick={() => navigate(page.cursors.slice(0, -1))}
          >
            <ActionLabel icon={ChevronLeft}>{uiText("上一页")}</ActionLabel>
          </Button>
        )}
        {nextCursor && (
          <Button
            type="button"
            variant="outline"
            size="sm"
            onClick={() => navigate([...page.cursors, nextCursor])}
          >
            <ActionLabel icon={ChevronRight}>{uiText("下一页")}</ActionLabel>
          </Button>
        )}
      </div>
    </div>
  )
})
