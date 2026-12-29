import * as React from "react"
import {
  ChevronLeft,
  ChevronRight,
  CircleAlert,
  Download,
  Eye,
  File as FileIcon,
  FileArchive,
  FileImage,
  FileSpreadsheet,
  FileText,
  LoaderCircle,
  RotateCcw,
  Search,
} from "lucide-react"
import { AttachmentPreviewError } from "@/lib/mail-attachment-download"
import {
  AttachmentPreviewError,
  checkAttachmentSession,
  loadAttachmentBlob,
  isPdfAttachment,
  previewImageMime,
} from "@/lib/mail-attachment-blob"
import type { Attachment, MailMessage } from "@/lib/api-types"
import { attachmentHref, indexMailAttachments } from "@/lib/mail-format"
import { formatBytes } from "@/lib/utils"
import { Button } from "@/components/ui/button"
import { Input } from "@/components/ui/input"
import { uiText, useLanguage } from "@/lib/language"
import { Dialog, DialogContent, DialogHeader, DialogTitle } from "@/components/ui/dialog"
import { isPlainTextAttachment, MAX_TEXT_PREVIEW_BYTES } from "@/lib/mail-text-preview-type"
import { authSessionGeneration, useAuthSession } from "@/lib/auth-session"

const MAX_PREVIEW_BYTES = 25 * 1024 * 1024
const RECENT_TEXT_PREVIEWS = 3
function previewStatusText(allowed: boolean, tooLarge: boolean, previewable: boolean) {
  if (!allowed) return "无附件访问权限"
  if (tooLarge) return "超过 {0} MB，请下载查看"
  if (!previewable) return "此格式暂不支持在线预览"
  return "支持预览"
}

function AttachmentDownloadButton({
  href,
  filename,
  label,
  icon = false,
}: {
  href: string
  filename: string
  label: string
  icon?: boolean
}) {
  return (
    <Button variant="outline" size="sm" className="gap-1.5 px-2.5" asChild>
      <a href={href} download={filename}>
        {icon && <Download className="h-4 w-4" />}
        {label}
      </a>
    </Button>
  )
}

// 附件类型只做「图标提示」：视觉上安静，不引入彩色分类。
function attachmentGlyph(filename: string, mime: string) {
  const ext = filename.split(".").pop()?.toLowerCase() || ""
  if (mime.startsWith("image/") || /^(png|jpe?g|gif|webp|bmp|avif|heic|svg)$/.test(ext)) {
    return <FileImage className="h-4 w-4" />
  }
  if (
    mime === "application/pdf" ||
    /^(pdf|docx?|txt|md|markdown|log|json|rtf|odt|pages)$/.test(ext)
  ) {
    return <FileText className="h-4 w-4" />
  }
  if (/^(xlsx?|csv|tsv|ods|numbers)$/.test(ext)) return <FileSpreadsheet className="h-4 w-4" />
  if (/^(zip|rar|7z|gz|tgz|tar|bz2|xz)$/.test(ext)) return <FileArchive className="h-4 w-4" />
  return <FileIcon className="h-4 w-4" />
}

type MessageAttachmentProps = Pick<MailMessage, "id" | "externalAccountId"> & {
  attachments: Attachment[]
  storedLocally: boolean
  allowed: boolean
}

// 只有打开的预览订阅筛选结果。筛选时无需重渲染所有附件行。
const PreviewList = React.createContext<{
  rows: { attachment: Attachment; href: string }[]
  visible?: Set<Attachment>
  storedLocally: boolean
} | null>(null)

export const MessageAttachments = React.memo(function MessageAttachments(
  props: MessageAttachmentProps
) {
  // 不同外部账号可有相同的邮件 ID。筛选和预览只能跟随原邮件的刷新。
  return (
    <MessageAttachmentList key={JSON.stringify([props.externalAccountId, props.id])} {...props} />
  )
})

function MessageAttachmentList({
  id,
  externalAccountId,
  attachments,
  storedLocally,
  allowed,
}: MessageAttachmentProps) {
  useLanguage()
  const session = useAuthSession()
  const [owner] = React.useState(authSessionGeneration)
  const [query, setQuery] = React.useState("")
  const inputRef = React.useRef<HTMLInputElement>(null)
  const canFilter = allowed && attachments.length >= 4
  // 首次展示时所有合法附件已经挂载。筛选只切换可见性，清空输入时不必
  // 重新构造每一行的下载按钮和预览对话框。权限变化仍会传给所有行。
  const { files, invalidCount, match, rows } = React.useMemo(() => {
    const message = { id, externalAccountId }
    const { files, invalidCount, match } = indexMailAttachments(message, attachments)
    const rows = files.map((attachment) => {
      const href = attachmentHref(message, attachment.id)
      return {
        attachment,
        href,
        content: (
          <MailAttachment
            // 直连邮件的分件编号可复用。元数据变化时关闭旧预览，等待重新选择。
            key={JSON.stringify([
              attachment.filename,
              attachment.sizeBytes,
              attachment.contentType,
              storedLocally,
            ])}
            {...attachment}
            href={href}
            storedLocally={storedLocally}
            allowed={allowed}
          />
        ),
      }
    })
    return { files, invalidCount, match, rows }
  }, [id, externalAccountId, attachments, storedLocally, allowed])
  // 账号切换早于阅读器卸载时，立即卸载旧预览、释放对象 URL 并中断下载。
  if (session.expired || owner !== session.generation) return null
  if (!allowed && query) setQuery("")
  const visible = canFilter && query ? new Set(match(query)) : undefined
  const total = files.length
  const count = visible?.size ?? total
  function clearQuery() {
    setQuery("")
    inputRef.current?.focus()
  }
  return (
    <div className="@container flex min-w-0 flex-col gap-2">
      {canFilter && total > 0 && (
        <div className="flex flex-wrap items-center gap-x-2 gap-y-1.5">
          <div className="relative min-w-0 flex-1 basis-64">
            <Search
              aria-hidden="true"
              className="pointer-events-none absolute top-1/2 left-2.5 size-4 -translate-y-1/2 text-muted-foreground"
            />
            <Input
              ref={inputRef}
              className="h-9 bg-card pl-8 shadow-none placeholder:text-sm"
              role="searchbox"
              aria-label={uiText("按文件名筛选附件")}
              placeholder={uiText("筛选附件，多个关键词用空格分隔")}
              autoComplete="off"
              value={query}
              onChange={(event) => setQuery(event.target.value)}
              onKeyDown={(event) => {
                if (
                  event.key !== "Escape" ||
                  event.nativeEvent.isComposing ||
                  event.nativeEvent.keyCode === 229 ||
                  !query
                )
                  return
                event.preventDefault()
                event.stopPropagation()
                clearQuery()
              }}
            />
          </div>
          <span role="status" className="text-xs leading-5 tabular-nums text-muted-foreground">
            {count ? uiText("{0} / {1} 个附件", [count, total]) : uiText("没有匹配的附件")}
          </span>
          {query && (
            <Button
              type="button"
              variant="ghost"
              size="sm"
              aria-label={uiText("清除附件筛选")}
              className="ml-auto h-7 px-2 text-brand-strong"
              onClick={clearQuery}
            >
              {uiText("清除")}
            </Button>
          )}
        </div>
      )}
      {invalidCount > 0 && (
        <p className="flex items-center gap-2 rounded-lg border border-destructive/20 bg-destructive/5 px-3 py-2 text-sm text-destructive dark:text-rose-300">
          <CircleAlert aria-hidden="true" className="size-4 shrink-0" />
          {uiText("{0} 个附件信息异常，无法加载。", [invalidCount])}
        </p>
      )}
      <PreviewList.Provider value={{ rows, visible, storedLocally }}>
        {rows.map(({ attachment, href, content }) => (
          <div key={href} hidden={visible && !visible.has(attachment)}>
            {content}
          </div>
        ))}
      </PreviewList.Provider>
    </div>
  )
}

function previewOptions(filename: string, contentType: string) {
  const mime = contentType.split(";")[0].trim().toLowerCase()
  const isPdf = isPdfAttachment(filename, mime)
  // 后端 inlineImageContentType 白名单和 cid 内嵌图都含 avif，预览白名单要一致。
  const imageMime = previewImageMime(filename, mime)
  const isText = !isPdf && !imageMime && isPlainTextAttachment(filename, mime)
  const previewable = isPdf || !!imageMime || isText
  const maxBytes = isText ? MAX_TEXT_PREVIEW_BYTES : MAX_PREVIEW_BYTES
  return { mime, isPdf, imageMime, isText, previewable, maxBytes }
}

type PreviewItem = {
  source: string | File
  filename: string
  contentType: string
  sizeBytes: number
  storedSize?: number
  position?: number
}

function localItem(file: File, position: number): PreviewItem {
  return {
    source: file,
    position,
    filename: file.name,
    contentType: file.type || "",
    sizeBytes: file.size,
    storedSize: file.size,
  }
}

function canPreview(item: PreviewItem) {
  const { previewable, maxBytes } = previewOptions(item.filename, item.contentType)
  return previewable && (item.storedSize === undefined || item.storedSize <= maxBytes)
}

export function ComposeAttachmentName({
  file,
  files,
  index = 0,
}: {
  file: File
  files?: File[]
  index?: number
}) {
  const trigger = React.useRef<HTMLButtonElement>(null)
  const dialogId = React.useId()
  const [selected, setSelected] = React.useState<File | null>(null)
  const options = previewOptions(file.name, file.type || "")
  const name = (
    <bdi className="min-w-0 truncate text-[13px] font-medium" title={file.name}>
      {file.name}
    </bdi>
  )
  // 同名同大小的文件也可能不同。新文件即使不支持预览，也必须清除旧选择，
  // 否则撤销移除后会在没有点击的情况下重新展示旧文件。
  const open = selected === file
  if (selected && !open) setSelected(null)
  if (!options.previewable || file.size > options.maxBytes)
    return (
      <span className="flex min-w-0 flex-1 items-center gap-1.5">
        <span aria-hidden="true" className="shrink-0 text-muted-foreground">
          {attachmentGlyph(file.name, options.mime)}
        </span>
        {name}
      </span>
    )
  return (
    <>
      <Button
        ref={trigger}
        type="button"
        size="sm"
        variant="link"
        className="h-8 min-w-0 flex-1 justify-start gap-1.5 px-0 text-brand-strong"
        aria-haspopup="dialog"
        aria-label={uiText("预览附件 {0}", [file.name])}
        aria-expanded={open}
        aria-controls={open ? dialogId : undefined}
        onClick={() => setSelected(file)}
      >
        <Eye className="size-3.5" />
        {name}
      </Button>
      {open && (
        <Dialog
          open
          onOpenChange={(next) => {
            if (!next) setSelected(null)
          }}
        >
          <AttachmentPreview
            dialogId={dialogId}
            trigger={trigger}
            initial={localItem(file, index)}
            files={files}
            onInvalid={() => setSelected(null)}
          />
        </Dialog>
      )}
    </>
  )
}

export const MailAttachment = React.memo(function MailAttachment({
  filename,
  contentType,
  sizeBytes,
  storedLocally,
  href,
  allowed,
}: {
  filename: string
  contentType: string
  sizeBytes: number
  storedLocally: boolean
  href: string
  allowed: boolean
}) {
  const [language] = useLanguage()
  const trigger = React.useRef<HTMLButtonElement>(null)
  const dialogId = React.useId()
  const [open, setOpen] = React.useState(false)
  const options = previewOptions(filename, contentType)
  const { mime, previewable, maxBytes } = options
  // 直连 IMAP 的 BODYSTRUCTURE 可能是 Base64 编码后的长度，按实际下载字节限制预览。
  const storedSize = storedLocally ? sizeBytes : undefined
  const tooLarge = storedSize !== undefined && storedSize > maxBytes
  const t = (value: string) => uiText(value, [maxBytes / (1024 * 1024)], language)
  const canPreview = allowed && previewable && !tooLarge

  React.useEffect(() => {
    if (!allowed || !previewable || tooLarge) setOpen(false)
  }, [allowed, previewable, tooLarge])

  return (
    <>
      <div
        data-blue-mail-i18n-ignore
        className="flex flex-wrap items-center gap-2.5 rounded-lg border border-border/80 bg-card p-2.5 text-sm transition-colors hover:border-brand/30 focus-within:border-brand/50 @md:gap-3 @md:p-3"
      >
        <span
          aria-hidden="true"
          className="grid size-9 shrink-0 place-items-center rounded-lg bg-brand-soft text-brand-strong"
        >
          {attachmentGlyph(filename, mime)}
        </span>
        <div className="min-w-0 flex-1">
          <div className="line-clamp-2 font-medium break-all" title={filename}>
            {filename}
          </div>
          <div className="mt-0.5 text-xs leading-5 tabular-nums text-muted-foreground">
            {formatBytes(sizeBytes)}
            {" · "}
            {t(previewStatusText(allowed, tooLarge, previewable))}
          </div>
        </div>
        {allowed && (
          <div className="flex w-full shrink-0 gap-2 @md:w-auto [&>*]:flex-1 @md:[&>*]:flex-none">
            {previewable && !tooLarge && (
              <Button
                ref={trigger}
                type="button"
                variant="outline"
                size="sm"
                aria-haspopup="dialog"
                className="gap-1.5 border-brand/20 bg-brand-soft px-2.5 text-brand-strong hover:bg-brand-soft hover:text-brand-strong"
                aria-expanded={!!open}
                aria-controls={open ? dialogId : undefined}
                onClick={() => setOpen(true)}
              >
                <Eye className="h-4 w-4" />
                {t("预览")}
              </Button>
            )}
            <AttachmentDownloadButton href={href} filename={filename} label={t("下载")} icon />
          </div>
        )}
      </div>
      {open && allowed && previewable && !tooLarge && (
        <Dialog open={open} onOpenChange={setOpen}>
          <AttachmentPreview
            key={href}
            dialogId={dialogId}
            trigger={trigger}
            initial={{ source: href, filename, sizeBytes, storedSize, contentType }}
            onInvalid={() => setOpen(false)}
          />
        </Dialog>
      )}
    </>
  )
})

function PreviewBody({
  item,
  searchRef,
  recentText,
}: {
  item: PreviewItem
  searchRef: React.RefObject<HTMLInputElement | null>
  recentText: Map<string, ArrayBuffer>
}) {
  const { source, filename, contentType, storedSize } = item
  const options = previewOptions(filename, contentType)
  const { maxBytes, isPdf, imageMime, isText } = options
  const [language] = useLanguage()
  const t = (value: string) => uiText(value, [maxBytes / (1024 * 1024)], language)
  const [preview, setPreview] = React.useState<React.ReactNode>(null)
  const [error, setError] = React.useState("")
  const [retryVersion, setRetryVersion] = React.useState(0)
  React.useEffect(() => {
    setPreview(null)
    setError("")
    const controller = new AbortController()
    const generation = authSessionGeneration()
    function checkActive() {
      controller.signal.throwIfAborted()
      checkAttachmentSession(generation)
    }
    let objectUrl = ""
    void (async () => {
      try {
        // 只复用当前弹窗中已核对大小的本地存储文本，最多 3 MiB。
        // 直连 IMAP 可能复用分件号，返回上一件时仍需重新下载。
        const cacheKey =
          isText && typeof source === "string" && storedSize !== undefined
            ? JSON.stringify([source, filename, contentType, storedSize])
            : undefined
        const cached = cacheKey ? recentText.get(cacheKey) : undefined
        // 非 PDF 文件的预览控件与附件并行下载，模块加载失败也可通过重试恢复。
        const [data, viewer] = await Promise.all([
          cached
            ? null
            : typeof source === "string"
              ? loadAttachmentBlob(source, maxBytes, storedSize, controller.signal)
              : { blob: source },
          isPdf
            ? null
            : isText
              ? import("@/lib/mail-text-preview-viewer").then(({ TextAttachmentPreview }) => ({
                  TextAttachmentPreview,
                }))
              : import("@/lib/mail-image-preview-viewer").then(({ ImageAttachmentPreview }) => ({
                  ImageAttachmentPreview,
                })),
        ])
        checkActive()
        if (viewer && "TextAttachmentPreview" in viewer) {
          const bytes = cached ?? (await data?.blob.arrayBuffer())
          checkActive()
          if (!bytes) return
          if (cacheKey) {
            recentText.delete(cacheKey)
            recentText.set(cacheKey, bytes)
            if (recentText.size > RECENT_TEXT_PREVIEWS) {
              const oldest = recentText.keys().next().value
              if (oldest !== undefined) recentText.delete(oldest)
            }
          }
          setPreview(
            <viewer.TextAttachmentPreview
              bytes={bytes}
              contentType={contentType}
              searchRef={searchRef}
            />
          )
          return
        }
        if (!data) return
        const { blob } = data
        // PDF 规范允许文件头出现在前 1024 字节内（可带前导字节）。
        if (isPdf && !(await blob.slice(0, 1024).text()).includes("%PDF-")) {
          throw new AttachmentPreviewError("文件不是有效的 PDF，请下载后检查。")
        }
        checkActive()
        // 只使用白名单内的 MIME，禁止渲染附件自带的 HTML 或 SVG。
        objectUrl = URL.createObjectURL(
          new Blob([blob], { type: isPdf ? "application/pdf" : imageMime })
        )
        setPreview(
          viewer && "ImageAttachmentPreview" in viewer ? (
            <viewer.ImageAttachmentPreview
              key={objectUrl}
              url={objectUrl}
              filename={filename}
              onError={() => setError("图片无法预览，请下载后查看。")}
            />
          ) : (
            <iframe
              title={uiText("预览", [], language) + " " + filename}
              src={objectUrl}
              className="h-full w-full border-0"
            />
          )
        )
      } catch (cause) {
        if (!controller.signal.aborted) {
          controller.abort()
          setError(
            cause instanceof AttachmentPreviewError ? cause.message : "附件加载失败，请稍后重试。"
          )
        }
      }
    })()
    return () => {
      controller.abort()
      if (objectUrl) URL.revokeObjectURL(objectUrl)
    }
  }, [
    filename,
    contentType,
    language,
    source,
    isPdf,
    imageMime,
    isText,
    maxBytes,
    storedSize,
    searchRef,
    recentText,
    retryVersion,
  ])

  const loading = (
    <p
      role="status"
      className="flex min-h-full flex-col items-center justify-center gap-3 p-5 text-center text-sm leading-5 text-muted-foreground"
    >
      <span
        aria-hidden="true"
        className="grid size-11 place-items-center rounded-xl border border-brand/20 bg-brand-soft text-brand-strong"
      >
        <LoaderCircle className="size-5 motion-safe:animate-spin" />
      </span>
      {t("正在加载附件…")}
    </p>
  )
  return (
    <div className="min-h-0 flex-1 overflow-auto rounded-xl border border-border/80 bg-muted/30">
      {error ? (
        <div
          role="alert"
          className="flex min-h-full flex-col items-center justify-center gap-3 p-5 text-center text-sm leading-6"
        >
          <span
            aria-hidden="true"
            className="grid size-11 place-items-center rounded-xl border border-destructive/25 bg-destructive/10 text-destructive dark:text-rose-300"
          >
            <CircleAlert className="size-5" />
          </span>
          <p className="max-w-sm text-muted-foreground">
            {typeof source === "string"
              ? t(error)
              : t("无法预览此附件，请检查文件内容或重新添加。")}
          </p>
          <Button
            type="button"
            variant="outline"
            size="sm"
            onClick={() => setRetryVersion((version) => version + 1)}
          >
            <RotateCcw aria-hidden="true" />
            {t("重试")}
          </Button>
        </div>
      ) : (
        (preview ?? loading)
      )}
    </div>
  )
}

function AttachmentPreview({
  dialogId,
  trigger,
  initial,
  files,
  onInvalid,
}: {
  dialogId: string
  trigger: React.RefObject<HTMLButtonElement | null>
  initial: PreviewItem
  files?: File[]
  onInvalid: () => void
}) {
  const list = React.useContext(PreviewList)
  const searchRef = React.useRef<HTMLInputElement>(null)
  const previous = React.useRef<HTMLButtonElement>(null)
  const next = React.useRef<HTMLButtonElement>(null)
  const [recentText] = React.useState(() => new Map<string, ArrayBuffer>())
  const [selected, setSelected] = React.useState(initial)
  const items = React.useMemo(() => {
    if (files) return files.map(localItem).filter(canPreview)
    if (!list || typeof initial.source !== "string") return [initial]
    const result: PreviewItem[] = []
    for (const { attachment, href } of list.rows) {
      if (list.visible && !list.visible.has(attachment)) continue
      const { filename, contentType, sizeBytes } = attachment
      const item = {
        source: href,
        filename,
        contentType,
        sizeBytes,
        storedSize: list.storedLocally ? sizeBytes : undefined,
      }
      if (canPreview(item)) result.push(item)
    }
    return result
  }, [files, list, initial])
  // 列表刷新后只允许继续查看同一个附件。远程分件号可能复用，本地同名文件按对象和位置区分。
  const index = items.findIndex(
    (item) =>
      item.source === selected.source &&
      item.position === selected.position &&
      item.filename === selected.filename &&
      item.contentType === selected.contentType &&
      item.sizeBytes === selected.sizeBytes &&
      item.storedSize === selected.storedSize
  )
  React.useLayoutEffect(() => {
    if (index < 0) onInvalid()
  }, [index, onInvalid])
  if (index < 0) return null
  const { filename, source, contentType } = selected
  const options = previewOptions(filename, contentType)
  const multiple = items.length > 1
  function step(direction: number) {
    setSelected(items[(index + direction + items.length) % items.length])
  }
  return (
    <DialogContent
      id={dialogId}
      onCloseAutoFocus={(event) => {
        if (trigger.current) {
          event.preventDefault()
          trigger.current.focus()
        }
      }}
      data-blue-mail-i18n-ignore
      aria-describedby={undefined}
      closeLabel={uiText("关闭")}
      className="flex h-[85dvh] w-[95vw] max-w-5xl flex-col gap-3 rounded-2xl bg-card p-3 text-card-foreground sm:p-5 motion-reduce:animate-none [&>div.absolute>button]:grid [&>div.absolute>button]:size-8 [&>div.absolute>button]:place-items-center"
      onKeyDown={(event) => {
        const input = searchRef.current
        if (
          event.defaultPrevented ||
          event.nativeEvent.isComposing ||
          event.nativeEvent.keyCode === 229 ||
          event.altKey ||
          event.shiftKey
        )
          return
        // 给查找框、文本和可滚动图片保留方向键。
        if (
          multiple &&
          !event.ctrlKey &&
          !event.metaKey &&
          (event.key === "ArrowLeft" || event.key === "ArrowRight") &&
          (event.target === event.currentTarget ||
            (event.target instanceof Element &&
              event.target.closest("button:not([role=combobox])")))
        ) {
          event.preventDefault()
          event.stopPropagation()
          if (!event.repeat) {
            const backward = event.key === "ArrowLeft"
            // 切换会卸载当前文件的工具栏，先移交键盘焦点。
            const target = backward ? previous : next
            target.current?.focus({ preventScroll: true })
            step(backward ? -1 : 1)
          }
          return
        }
        if (!input || !(event.ctrlKey || event.metaKey) || event.key.toLowerCase() !== "f") return
        event.preventDefault()
        event.stopPropagation()
        input.focus()
        input.select()
      }}
      onEscapeKeyDown={(event) => {
        const input = searchRef.current
        if (
          input &&
          event.target === input &&
          (input.value || event.isComposing || event.keyCode === 229)
        )
          event.preventDefault()
      }}
    >
      <DialogHeader className="min-w-0 pr-9 text-left">
        <DialogTitle className="flex min-h-8 items-center gap-2 text-base leading-5 tracking-normal">
          <span
            aria-hidden="true"
            className="grid size-8 shrink-0 place-items-center rounded-lg bg-brand-soft text-brand-strong"
          >
            {attachmentGlyph(filename, options.mime)}
          </span>
          <bdi title={filename} className="line-clamp-2 min-w-0 break-all">
            {filename}
          </bdi>
        </DialogTitle>
      </DialogHeader>
      <PreviewBody
        key={typeof source === "string" ? source : selected.position}
        item={selected}
        searchRef={searchRef}
        recentText={recentText}
      />
      {(multiple || typeof source === "string") && (
        <div className="flex flex-wrap items-center justify-center gap-2 border-t border-border/80 pt-3">
          {multiple && (
            <div role="group" aria-label={uiText("切换附件")} className="flex items-center gap-1">
              <Button
                ref={previous}
                type="button"
                variant="outline"
                size="icon"
                className="size-8"
                aria-keyshortcuts="ArrowLeft"
                title={uiText("上一个附件 (←)")}
                aria-label={uiText("上一个附件")}
                onClick={() => step(-1)}
              >
                <ChevronLeft aria-hidden="true" />
              </Button>
              <span role="status" className="min-w-12 text-center text-xs font-medium tabular-nums">
                {uiText("{0} / {1}", [index + 1, items.length])}
                <span className="sr-only"> {filename}</span>
              </span>
              <Button
                ref={next}
                type="button"
                variant="outline"
                size="icon"
                className="size-8"
                aria-keyshortcuts="ArrowRight"
                title={uiText("下一个附件 (→)")}
                aria-label={uiText("下一个附件")}
                onClick={() => step(1)}
              >
                <ChevronRight aria-hidden="true" />
              </Button>
            </div>
          )}
          {typeof source === "string" && (
            <>
              <p
                className={
                  multiple
                    ? "sr-only sm:not-sr-only sm:flex-1 sm:text-center sm:text-xs sm:text-muted-foreground"
                    : "min-w-0 flex-1 text-xs leading-5 text-muted-foreground"
                }
              >
                {uiText("无法显示或浏览器不支持预览？可下载后查看。")}
              </p>
              <div className="ml-auto">
                <AttachmentDownloadButton
                  href={source}
                  filename={filename}
                  label={uiText("下载附件")}
                  icon
                />
              </div>
            </>
          )}
        </div>
      )}
    </DialogContent>
  )
}
