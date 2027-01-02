import * as React from "react"
import {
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
  X,
} from "lucide-react"
import { attachmentPreviewPolicy, prepareAttachmentPreview } from "@/lib/mail-attachment-preview"
import { AttachmentPreviewError, checkAttachmentSession } from "@/lib/mail-attachment-blob"
import type { Attachment, MailMessage } from "@/lib/api-types"
import { attachmentHref, indexMailAttachments } from "@/lib/mail-format"
import { cn, formatBytes } from "@/lib/utils"
import { ActionLabel } from "@/components/action-label"
import { Button } from "@/components/ui/button"
import { Input } from "@/components/ui/input"
import { uiText, useLanguage } from "@/lib/language"
import { Dialog, DialogContent, DialogHeader, DialogTitle } from "@/components/ui/dialog"
import { authSessionGeneration, useAuthSession } from "@/lib/auth-session"

const attachmentActionClassName =
  "min-w-0 max-w-full [&>svg]:text-icon-muted [&>svg]:transition-colors hover:[&>svg]:text-icon-hover focus-visible:[&>svg]:text-icon-hover aria-expanded:[&>svg]:text-icon-selected"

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
    <Button variant="outline" size="sm" className={attachmentActionClassName} asChild>
      <a href={href} download={filename}>
        {icon && <Download aria-hidden="true" />}
        <span className="truncate">{label}</span>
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

type AttachmentRowsProps = {
  rows: { attachment: Attachment; href: string; content: React.ReactNode }[]
  matches?: Attachment[]
}

const AttachmentRows = React.memo(
  function AttachmentRows({ rows, matches }: AttachmentRowsProps) {
    const visible = matches && new Set(matches)
    return rows.map(({ attachment, href, content }) => (
      <div key={href} hidden={visible && !visible.has(attachment)}>
        {content}
      </div>
    ))
  },
  (previous, next) =>
    previous.rows === next.rows &&
    (previous.matches === next.matches ||
      (previous.matches !== undefined &&
        next.matches !== undefined &&
        previous.matches.length === next.matches.length &&
        previous.matches.every((item, index) => item === next.matches![index])))
)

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
  const matches = canFilter && query ? match(query) : undefined
  const total = files.length
  const count = matches?.length ?? total
  function clearQuery() {
    setQuery("")
    inputRef.current?.focus()
  }
  return (
    <div className="@container flex min-w-0 flex-col gap-2">
      {canFilter && total > 0 && (
        <div className="flex flex-wrap items-center gap-x-2 gap-y-1.5">
          <div className="group/search relative min-w-0 flex-1 basis-full @md:basis-64">
            <Search
              aria-hidden="true"
              className="pointer-events-none absolute top-1/2 left-2.5 size-4 -translate-y-1/2 text-icon-muted transition-colors group-hover/search:text-icon-hover group-focus-within/search:text-icon-hover"
            />
            <Input
              ref={inputRef}
              className="bg-card pl-8 shadow-none placeholder:text-sm"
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
              variant="outline"
              aria-label={uiText("清除附件筛选")}
              className={cn("ml-auto", attachmentActionClassName)}
              onClick={clearQuery}
            >
              <ActionLabel icon={X}>{uiText("清除")}</ActionLabel>
            </Button>
          )}
        </div>
      )}
      {invalidCount > 0 && (
        <p className="flex items-center gap-2 rounded-lg border border-destructive/20 bg-destructive/5 px-3 py-2 text-sm text-destructive">
          <CircleAlert aria-hidden="true" className="size-4 shrink-0" />
          {uiText("{0} 个附件信息异常，无法加载。", [invalidCount])}
        </p>
      )}
      <AttachmentRows rows={rows} matches={matches} />
    </div>
  )
}

function previewOptions(filename: string, contentType: string) {
  const mime = contentType.split(";")[0].trim().toLowerCase()
  const {
    mime: previewMime,
    text: isText,
    previewable,
    maxBytes,
  } = attachmentPreviewPolicy({ name: filename, type: contentType })
  return { mime, isPdf: previewMime === "application/pdf", isText, previewable, maxBytes }
}

export function ComposeAttachmentName({ file }: { file: File }) {
  const trigger = React.useRef<HTMLButtonElement>(null)
  const dialogId = React.useId()
  const [selected, setSelected] = React.useState<File | null>(null)
  const options = previewOptions(file.name, file.type || "")
  const name = (
    <bdi className="min-w-0 max-w-48 truncate" title={file.name}>
      {file.name}
    </bdi>
  )
  // 同名同大小的文件也可能不同。新文件即使不支持预览，也必须清除旧选择，
  // 否则撤销移除后会在没有点击的情况下重新展示旧文件。
  const open = selected === file
  if (selected && !open) setSelected(null)
  if (!options.previewable || file.size > options.maxBytes) return name
  return (
    <>
      <Button
        ref={trigger}
        type="button"
        size="sm"
        variant="outline"
        className={cn(attachmentActionClassName, "shrink")}
        aria-haspopup="dialog"
        aria-label={uiText("预览附件 {0}", [file.name])}
        aria-expanded={open}
        aria-controls={open ? dialogId : undefined}
        onClick={() => setSelected(file)}
      >
        <Eye aria-hidden="true" />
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
            open
            trigger={trigger}
            filename={file.name}
            source={file}
            options={options}
            contentType={file.type}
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
  // 首次点击才挂载弹窗。关闭时让 Radix 完成退场动画和焦点恢复。
  const [open, setOpen] = React.useState<boolean | null>(null)
  const options = previewOptions(filename, contentType)
  const { mime, previewable, maxBytes } = options
  // 直连 IMAP 的 BODYSTRUCTURE 可能是 Base64 编码后的长度，按实际下载字节限制预览。
  const storedSize = storedLocally ? sizeBytes : undefined
  const tooLarge = storedSize !== undefined && storedSize > maxBytes
  const t = (value: string) => uiText(value, [maxBytes / (1024 * 1024)], language)

  React.useEffect(() => {
    if (!allowed || !previewable || tooLarge) setOpen(null)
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
          <div className="flex w-full max-w-full flex-wrap gap-2 @md:w-auto @max-md:[&>*]:flex-[1_1_7rem]">
            {previewable && !tooLarge && (
              <Button
                ref={trigger}
                type="button"
                variant="outline"
                size="sm"
                aria-haspopup="dialog"
                className={attachmentActionClassName}
                aria-expanded={!!open}
                aria-controls={open ? dialogId : undefined}
                onClick={() => setOpen(true)}
              >
                <ActionLabel icon={Eye}>{t("预览")}</ActionLabel>
              </Button>
            )}
            <AttachmentDownloadButton href={href} filename={filename} label={t("下载")} icon />
          </div>
        )}
      </div>
      {open !== null && allowed && previewable && !tooLarge && (
        <Dialog open={open} onOpenChange={setOpen}>
          <AttachmentPreview
            key={href}
            dialogId={dialogId}
            open={open}
            trigger={trigger}
            filename={filename}
            source={href}
            storedSize={storedSize}
            options={options}
            contentType={contentType}
          />
        </Dialog>
      )}
    </>
  )
})

function AttachmentPreview({
  dialogId,
  open,
  trigger,
  filename,
  source,
  storedSize,
  options,
  contentType,
}: {
  dialogId: string
  open: boolean
  trigger: React.RefObject<HTMLButtonElement | null>
  filename: string
  source: string | File
  storedSize?: number
  options: ReturnType<typeof previewOptions>
  contentType: string
}) {
  const { maxBytes, isPdf, isText } = options
  const [language] = useLanguage()
  const t = (value: string) => uiText(value, [maxBytes / (1024 * 1024)], language)
  const [preview, setPreview] = React.useState<React.ReactNode>(null)
  const searchRef = React.useRef<HTMLInputElement>(null)
  const [error, setError] = React.useState("")
  const [retryVersion, setRetryVersion] = React.useState(0)
  React.useEffect(() => {
    setPreview(null)
    setError("")
    if (!open) return
    const controller = new AbortController()
    const generation = authSessionGeneration()
    function checkActive() {
      controller.signal.throwIfAborted()
      checkAttachmentSession(generation)
    }
    let objectUrl = ""
    void (async () => {
      try {
        // 非 PDF 文件的预览控件与附件并行下载，模块加载失败也可通过重试恢复。
        const [result, viewer] = await Promise.all([
          prepareAttachmentPreview(
            typeof source === "string"
              ? { href: source, name: filename, type: contentType, size: storedSize }
              : source,
            controller.signal
          ),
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
        if (result.kind === "text") {
          if (!viewer || !("TextAttachmentPreview" in viewer)) throw new Error("无法加载文本预览")
          setPreview(
            <viewer.TextAttachmentPreview
              bytes={result.bytes}
              contentType={contentType}
              fallbackContentType={result.contentType}
              searchRef={searchRef}
            />
          )
          return
        }
        objectUrl = URL.createObjectURL(result.blob)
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
    open,
    filename,
    contentType,
    language,
    source,
    isPdf,
    isText,
    maxBytes,
    storedSize,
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
      closeLabel={t("关闭")}
      className="flex h-[85dvh] w-[95vw] max-w-5xl flex-col gap-3 rounded-2xl bg-card p-3 text-card-foreground sm:p-5 motion-reduce:animate-none"
      onKeyDown={(event) => {
        const input = searchRef.current
        if (
          !input ||
          event.defaultPrevented ||
          event.nativeEvent.isComposing ||
          event.nativeEvent.keyCode === 229 ||
          !(event.ctrlKey || event.metaKey) ||
          event.altKey ||
          event.shiftKey ||
          event.key.toLowerCase() !== "f"
        )
          return
        event.preventDefault()
        event.stopPropagation()
        input.focus()
        input.select()
      }}
      onEscapeKeyDown={(event) => {
        const input = searchRef.current
        if (
          event.isComposing ||
          event.keyCode === 229 ||
          event.repeat ||
          (input?.value && event.target === input)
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
      <div className="min-h-0 flex-1 overflow-auto rounded-xl border border-border/80 bg-muted/30">
        {error ? (
          <div
            role="alert"
            className="flex min-h-full flex-col items-center justify-center gap-3 p-5 text-center text-sm leading-6"
          >
            <span
              aria-hidden="true"
              className="grid size-11 place-items-center rounded-xl border border-destructive/25 bg-destructive/10 text-destructive"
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
              className={attachmentActionClassName}
              onClick={() => setRetryVersion((version) => version + 1)}
            >
              <ActionLabel icon={RotateCcw}>{t("重试")}</ActionLabel>
            </Button>
          </div>
        ) : (
          (preview ?? loading)
        )}
      </div>
      {typeof source === "string" && (
        <div className="flex flex-wrap items-center justify-between gap-2 border-t border-border/80 pt-3">
          <p className="min-w-0 flex-1 text-xs leading-5 text-muted-foreground">
            {t("无法显示或浏览器不支持预览？可下载后查看。")}
          </p>
          <AttachmentDownloadButton href={source} filename={filename} label={t("下载附件")} icon />
        </div>
      )}
    </DialogContent>
  )
}
