import * as React from "react"
import {
  ChevronDown,
  ChevronUp,
  Copy,
  Download,
  Eye,
  File,
  FileArchive,
  FileImage,
  FileSpreadsheet,
  FileText,
  Maximize,
  RotateCw,
  ZoomIn,
  ZoomOut,
} from "lucide-react"
import { AttachmentPreviewError } from "@/lib/mail-attachment-download"
import {
  attachmentPreviewPolicy,
  prepareAttachmentPreview,
  type PreviewSource,
} from "@/lib/mail-attachment-preview"
import type { Attachment, MailMessage } from "@/lib/api-types"
import { attachmentHref, indexMailAttachments } from "@/lib/mail-format"
import {
  imagePreviewLayout,
  imageDoubleClick,
  imagePreviewShortcut,
} from "@/lib/mail-image-preview"
import { formatBytes } from "@/lib/utils"
import { copyToClipboard } from "@/lib/clipboard"
import { toast } from "@/hooks/use-toast"
import { Button } from "@/components/ui/button"
import { Input } from "@/components/ui/input"
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from "@/components/ui/select"
import { uiText, useLanguage } from "@/lib/language"
import {
  Dialog,
  DialogContent,
  DialogHeader,
  DialogTitle,
  DialogTrigger,
} from "@/components/ui/dialog"
import {
  decodeTextAttachment,
  textPreviewEncoding,
  textPreviewEncodings,
  type TextPreviewEncoding,
  textPreviewMatches,
} from "@/lib/mail-text-preview"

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
    <Button variant="outline" size="sm" asChild>
      <a href={href} download={filename}>
        {icon && <Download className="h-4 w-4" />}
        {label}
      </a>
    </Button>
  )
}

function ImageAttachmentPreview({
  url,
  filename,
  onError,
}: {
  url: string
  filename: string
  onError: () => void
}) {
  const viewport = React.useRef<HTMLDivElement>(null)
  const frame = React.useRef<HTMLDivElement>(null)
  const center = React.useRef<{ x: number; y: number } | null>(null)
  const drag = React.useRef<{ x: number; y: number } | null>(null)
  const [size, setSize] = React.useState({ width: 0, height: 0 })
  const [image, setImage] = React.useState({ width: 0, height: 0 })
  const [turns, setTurns] = React.useState(0)
  const [zoom, setZoom] = React.useState<number | null>(null)
  const layout = imagePreviewLayout(image, size, turns, zoom)

  React.useLayoutEffect(() => {
    const node = viewport.current
    if (!node) return
    const measure = () => setSize({ width: node.offsetWidth, height: node.offsetHeight })
    measure()
    if (!("ResizeObserver" in window)) {
      globalThis.addEventListener("resize", measure)
      return () => globalThis.removeEventListener("resize", measure)
    }
    const observer = new ResizeObserver(measure)
    observer.observe(node)
    return () => observer.disconnect()
  }, [])

  // 记录当前视口中心在图中的相对位置，旋转后仍能看到刚才读到的区域。
  function changeView(next: number | null | undefined, rotate = false) {
    const node = viewport.current
    if (!node || next === undefined || (!rotate && next === zoom)) return
    const x = (node.scrollLeft + node.clientWidth / 2) / node.scrollWidth
    const y = (node.scrollTop + node.clientHeight / 2) / node.scrollHeight
    center.current = rotate ? { x: 1 - y, y: x } : { x, y }
    setZoom(next)
    if (rotate) setTurns((value) => (value + 1) % 4)
  }
  React.useLayoutEffect(() => {
    const node = viewport.current
    const point = center.current
    center.current = null
    if (!node || !point) return
    node.scrollLeft = point.x * node.scrollWidth - node.clientWidth / 2
    node.scrollTop = point.y * node.scrollHeight - node.clientHeight / 2
  }, [turns, zoom])

  const controls = [
    {
      action: "zoomOut",
      shortcut: "-",
      label: "缩小图片",
      icon: <ZoomOut />,
      zoom: layout?.zoomOut,
    },
    { action: "zoomIn", shortcut: "+", label: "放大图片", icon: <ZoomIn />, zoom: layout?.zoomIn },
    { action: "actual", shortcut: "1", label: "原始大小", icon: "1:1", zoom: 1 },
    { action: "fit", shortcut: "0", label: "适应窗口", icon: <Maximize />, zoom: null },
    { action: "rotate", shortcut: "R", label: "顺时针旋转 90°", icon: <RotateCw />, zoom },
  ]
  const pannable = layout && (layout.width > size.width || layout.height > size.height)
  return (
    <div
      className="flex h-full min-w-0 flex-col"
      onKeyDown={(event) => {
        if (event.defaultPrevented || !layout) return
        const action = imagePreviewShortcut(event.nativeEvent)
        const item = controls.find((control) => control.action === action)
        if (!item) return
        event.preventDefault()
        event.stopPropagation()
        if (action !== "rotate" || !event.repeat) changeView(item.zoom, action === "rotate")
      }}
    >
      <div className="flex shrink-0 flex-wrap items-center justify-center gap-1 border-b p-1">
        {controls.map((item) => (
          <Button
            key={item.action}
            type="button"
            variant="ghost"
            size="icon"
            className="size-8 text-xs"
            title={uiText("{0} ({1})", [item.label, item.shortcut])}
            aria-keyshortcuts={item.shortcut === "+" ? "Plus =" : item.shortcut}
            aria-label={uiText(item.label)}
            disabled={!layout || item.zoom === undefined}
            onClick={() => changeView(item.zoom, item.action === "rotate")}
          >
            {item.icon}
          </Button>
        ))}
        <span role="status" className="w-12 text-center text-xs tabular-nums">
          {layout && (layout.scale < 0.01 ? "<1%" : Math.round(layout.scale * 100) + "%")}
        </span>
      </div>
      <div
        ref={viewport}
        tabIndex={0}
        role="region"
        aria-label={uiText("图片预览")}
        className="flex min-h-0 flex-1 overflow-auto overscroll-contain"
        title={uiText("双击放大或适应窗口，放大后可拖动查看")}
        style={{ cursor: pannable ? "grab" : undefined }}
        onDoubleClick={(event) => {
          if (!layout || !frame.current || event.button !== 0) return
          const point = imageDoubleClick(
            layout,
            frame.current.getBoundingClientRect(),
            event.clientX,
            event.clientY
          )
          if (!point) return
          center.current = point
          setZoom(point.zoom)
        }}
        onPointerDown={(event) => {
          if (!pannable || event.pointerType !== "mouse" || event.button !== 0) return
          const node = event.currentTarget
          node.setPointerCapture(event.pointerId)
          drag.current = { x: event.clientX + node.scrollLeft, y: event.clientY + node.scrollTop }
        }}
        onPointerMove={(event) => {
          if (!drag.current || !event.currentTarget.hasPointerCapture(event.pointerId)) return
          event.currentTarget.scrollLeft = drag.current.x - event.clientX
          event.currentTarget.scrollTop = drag.current.y - event.clientY
        }}
        onLostPointerCapture={() => {
          drag.current = null
        }}
      >
        <div
          ref={frame}
          className="relative m-auto shrink-0 overflow-hidden"
          style={{
            width: layout?.width ?? 0,
            height: layout?.height ?? 0,
            cursor: !pannable ? "zoom-in" : undefined,
          }}
        >
          <img
            src={url}
            alt={filename}
            draggable={false}
            className="absolute top-1/2 left-1/2 max-w-none select-none"
            style={{
              width: image.width * (layout?.scale ?? 1),
              height: image.height * (layout?.scale ?? 1),
              transform: "translate(-50%, -50%) rotate(" + turns * 90 + "deg)",
            }}
            onLoad={({ currentTarget }) => {
              setImage({ width: currentTarget.naturalWidth, height: currentTarget.naturalHeight })
            }}
            onError={onError}
          />
        </div>
      </div>
    </div>
  )
}

function TextAttachmentPreview({
  bytes,
  contentType,
  searchRef,
}: {
  bytes: ArrayBuffer
  contentType: string
  searchRef: React.RefObject<HTMLInputElement | null>
}) {
  // 同一下载快照上切换解码方式，搜索和复制只使用当前预览文本。
  const [encoding, setEncoding] = React.useState(() => textPreviewEncoding(bytes, contentType))
  const text = React.useMemo(() => decodeTextAttachment(bytes, encoding), [bytes, encoding])
  const [wrap, setWrap] = React.useState(true)
  const [caseSensitive, setCaseSensitive] = React.useState(false)
  const [query, setQuery] = React.useState("")
  const [index, setIndex] = React.useState(0)
  const active = React.useRef<HTMLElement>(null)
  const selector = (
    <Select
      value={encoding}
      onValueChange={(value) => {
        setEncoding(value as TextPreviewEncoding)
        setIndex(0)
      }}
    >
      <SelectTrigger aria-label={uiText("文本编码")} className="h-8 w-auto gap-2 text-xs">
        <SelectValue />
      </SelectTrigger>
      <SelectContent>
        {textPreviewEncodings.map((name) => (
          <SelectItem key={name} value={name}>
            {name}
          </SelectItem>
        ))}
      </SelectContent>
    </Select>
  )
  const matches = React.useMemo(
    () => textPreviewMatches(text ?? "", query, caseSensitive),
    [text, query, caseSensitive]
  )
  const offset = matches[index]
  function advance(direction: number) {
    if (matches.length) setIndex((i) => (i + direction + matches.length) % matches.length)
  }
  React.useLayoutEffect(() => {
    active.current?.scrollIntoView({ block: "center", inline: "nearest" })
  }, [offset, query, wrap, encoding])
  if (!bytes.byteLength) return <p className="p-6 text-sm">{uiText("文件为空。")}</p>
  return (
    <div className="flex h-full min-w-0 flex-col">
      <div className="flex shrink-0 flex-wrap items-center gap-2 border-b border-border/70 px-3 py-2">
        <span className="mr-auto text-xs text-muted-foreground">{uiText("纯文本预览")}</span>
        {selector}
        {text && (
          <>
            <Button
              type="button"
              size="sm"
              variant={wrap ? "secondary" : "outline"}
              aria-pressed={wrap}
              onClick={() => setWrap((value) => !value)}
            >
              {uiText("自动换行")}
            </Button>
            <Button
              type="button"
              size="sm"
              variant="outline"
              onClick={async () => {
                const copied = await copyToClipboard(text)
                toast({ title: uiText(copied ? "附件文本已复制" : "复制失败，请手动选择文本") })
              }}
            >
              <Copy />
              {uiText("复制文本")}
            </Button>
          </>
        )}
      </div>
      {text === null ? (
        <p role="alert" className="p-6 text-sm">
          {uiText("无法按 {0} 读取文本，请切换编码或下载后查看。", [encoding])}
        </p>
      ) : !text ? (
        <p className="p-6 text-sm">{uiText("文件为空。")}</p>
      ) : (
        <>
          <div className="flex shrink-0 flex-wrap items-center gap-1 border-b border-border/70 px-3 py-2">
            <Input
              ref={searchRef}
              type="search"
              className="h-8 min-w-0 flex-1 basis-32"
              aria-label={uiText("在附件中查找")}
              aria-keyshortcuts="Control+F Meta+F"
              placeholder={uiText("在附件中查找")}
              autoComplete="off"
              spellCheck={false}
              maxLength={256}
              value={query}
              onChange={(event) => {
                setQuery(event.target.value)
                setIndex(0)
              }}
              onKeyDown={(event) => {
                if (event.nativeEvent.isComposing || event.nativeEvent.keyCode === 229) return
                if (event.key === "Escape" && query) {
                  event.preventDefault()
                  event.stopPropagation()
                  setQuery("")
                  setIndex(0)
                  return
                }
                if (event.key !== "Enter") return
                event.preventDefault()
                advance(event.shiftKey ? -1 : 1)
              }}
            />
            <Button
              type="button"
              size="sm"
              className="h-8 px-2"
              variant={caseSensitive ? "secondary" : "outline"}
              aria-label={uiText("区分大小写")}
              title={uiText("区分大小写")}
              aria-pressed={caseSensitive}
              onClick={() => {
                setCaseSensitive((value) => !value)
                setIndex(0)
                searchRef.current?.focus()
              }}
            >
              Aa
            </Button>
            <span role="status" className="px-1 text-xs tabular-nums text-muted-foreground">
              {query &&
                (matches.length
                  ? uiText("{0} / {1}", [index + 1, matches.length])
                  : uiText("无匹配"))}
            </span>
            <Button
              type="button"
              size="icon"
              variant="ghost"
              className="size-8"
              disabled={matches.length < 2}
              aria-label={uiText("上一个匹配项")}
              title={uiText("上一个匹配项 (Shift + Enter)")}
              onClick={() => advance(-1)}
            >
              <ChevronUp />
            </Button>
            <Button
              type="button"
              size="icon"
              variant="ghost"
              className="size-8"
              disabled={matches.length < 2}
              aria-label={uiText("下一个匹配项")}
              title={uiText("下一个匹配项 (Enter)")}
              onClick={() => advance(1)}
            >
              <ChevronDown />
            </Button>
          </div>
          <pre
            tabIndex={0}
            className="min-h-0 flex-1 overflow-auto p-4 text-sm sm:p-6"
            style={{
              whiteSpace: wrap ? "pre-wrap" : "pre",
              overflowWrap: wrap ? "anywhere" : "normal",
            }}
          >
            {offset === undefined ? (
              text
            ) : (
              <>
                {text.slice(0, offset)}
                <mark ref={active} className="bg-amber-300 text-black">
                  {text.slice(offset, offset + query.length)}
                </mark>
                {text.slice(offset + query.length)}
              </>
            )}
          </pre>
        </>
      )}
    </div>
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
  return <File className="h-4 w-4" />
}

export const MessageAttachments = React.memo(function MessageAttachments({
  id,
  externalAccountId,
  attachments,
  storedLocally,
  allowed,
}: Pick<MailMessage, "id" | "externalAccountId"> & {
  attachments: Attachment[]
  storedLocally: boolean
  allowed: boolean
}) {
  useLanguage()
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
  const visible = canFilter && query ? new Set(match(query)) : undefined
  const total = files.length
  const count = visible?.size ?? total
  function clearQuery() {
    setQuery("")
    inputRef.current?.focus()
  }
  return (
    <div className="flex flex-col gap-2">
      {canFilter && total > 0 && (
        <div className="flex flex-wrap items-center gap-2">
          <Input
            ref={inputRef}
            className="h-8 min-w-0 flex-1 basis-40"
            role="searchbox"
            aria-label={uiText("按文件名筛选附件")}
            placeholder={uiText("筛选附件，多个关键词用空格分隔")}
            autoComplete="off"
            value={query}
            onChange={(event) => setQuery(event.target.value)}
            onKeyDown={(event) => {
              if (event.key !== "Escape" || event.nativeEvent.isComposing || !query) return
              event.preventDefault()
              event.stopPropagation()
              clearQuery()
            }}
          />
          <span role="status" className="text-xs tabular-nums text-muted-foreground">
            {count ? uiText("{0} / {1} 个附件", [count, total]) : uiText("没有匹配的附件")}
          </span>
          {query && (
            <Button
              type="button"
              variant="ghost"
              size="sm"
              aria-label={uiText("清除附件筛选")}
              onClick={clearQuery}
            >
              {uiText("清除")}
            </Button>
          )}
        </div>
      )}
      {invalidCount > 0 && (
        <p className="text-sm text-destructive">
          {uiText("{0} 个附件信息异常，无法加载。", [invalidCount])}
        </p>
      )}
      {rows.map(({ attachment, href, content }) => (
        <div key={href} hidden={visible && !visible.has(attachment)}>
          {content}
        </div>
      ))}
    </div>
  )
})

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
  const [open, setOpen] = React.useState(false)
  const source = React.useMemo(
    () => ({
      href,
      name: filename,
      type: contentType,
      size: storedLocally ? sizeBytes : undefined,
    }),
    [href, filename, contentType, storedLocally, sizeBytes]
  )
  const { previewable, tooLarge, maxBytes } = attachmentPreviewPolicy(source)
  const mime = contentType.split(";")[0].trim().toLowerCase()
  const t = (value: string) => uiText(value, [maxBytes / (1024 * 1024)], language)
  const canPreview = allowed && previewable && !tooLarge

  React.useEffect(() => {
    if (!canPreview) setOpen(false)
  }, [canPreview])

  return (
    <Dialog open={open && canPreview} onOpenChange={setOpen}>
      <div
        data-blue-mail-i18n-ignore
        className="group flex flex-wrap items-center gap-3 rounded-xl bg-muted/40 p-3 text-sm transition-colors duration-200 ease-out-quart hover:bg-muted/60"
      >
        <span className="flex h-9 w-9 shrink-0 items-center justify-center rounded-lg border border-border/60 bg-card text-muted-foreground shadow-[var(--control-shadow)] transition-colors duration-200 group-hover:border-brand/30 group-hover:text-brand dark:bg-muted/70">
          {attachmentGlyph(filename, mime)}
        </span>
        <div className="min-w-0 flex-1">
          <div className="truncate font-medium" title={filename}>
            {filename}
          </div>
          <div className="text-xs tabular-nums text-muted-foreground">
            {formatBytes(sizeBytes)}
            {" · "}
            {t(previewStatusText(allowed, tooLarge, previewable))}
          </div>
        </div>
        {allowed && (
          <div className="flex shrink-0 gap-2">
            {previewable && !tooLarge && (
              <DialogTrigger asChild>
                <Button type="button" variant="outline" size="sm">
                  <Eye className="h-4 w-4" />
                  {t("预览")}
                </Button>
              </DialogTrigger>
            )}
            <AttachmentDownloadButton href={href} filename={filename} label={t("下载")} icon />
          </div>
        )}
      </div>
      {open && canPreview && <AttachmentPreviewContent source={source} />}
    </Dialog>
  )
})

export function AttachmentPreviewContent({ source }: { source: PreviewSource }) {
  const [language] = useLanguage()
  const { name: filename, type: contentType } = source
  const { maxBytes } = attachmentPreviewPolicy(source)
  const t = (value: string) => uiText(value, [maxBytes / (1024 * 1024)], language)
  const searchRef = React.useRef<HTMLInputElement>(null)
  const [preview, setPreview] = React.useState<
    { kind: "text"; bytes: ArrayBuffer } | { kind: "image" | "pdf"; url: string }
  >()
  const [error, setError] = React.useState("")
  const [retryVersion, setRetryVersion] = React.useState(0)
  React.useEffect(() => {
    const controller = new AbortController()
    let objectUrl = ""
    setPreview(undefined)
    setError("")
    void prepareAttachmentPreview(source, controller.signal)
      .then((result) => {
        if (controller.signal.aborted) return
        if (result.kind === "text") {
          setPreview(result)
          return
        }
        objectUrl = URL.createObjectURL(result.blob)
        setPreview({ kind: result.kind, url: objectUrl })
      })
      .catch((cause) => {
        if (!controller.signal.aborted) {
          setError(
            cause instanceof AttachmentPreviewError ? cause.message : "附件加载失败，请稍后重试。"
          )
        }
      })
    return () => {
      controller.abort()
      if (objectUrl) URL.revokeObjectURL(objectUrl)
    }
  }, [source, retryVersion])
  return (
    <DialogContent
      data-blue-mail-i18n-ignore
      aria-describedby={undefined}
      closeLabel={t("关闭")}
      className="flex h-[85dvh] w-[95vw] max-w-5xl flex-col"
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
      <DialogHeader className="min-w-0 pr-6">
        <DialogTitle className="max-h-20 overflow-auto break-all">
          <bdi>{filename}</bdi>
        </DialogTitle>
      </DialogHeader>
      <div className="min-h-0 flex-1 overflow-auto rounded-lg border border-border/70 bg-muted/30">
        {error ? (
          <div role="alert" className="flex flex-col items-start gap-3 p-6 text-sm">
            <p>{t(error)}</p>
            <Button
              type="button"
              variant="outline"
              size="sm"
              onClick={() => setRetryVersion((version) => version + 1)}
            >
              {t("重试")}
            </Button>
          </div>
        ) : preview?.kind === "text" ? (
          <TextAttachmentPreview
            bytes={preview.bytes}
            contentType={contentType}
            searchRef={searchRef}
          />
        ) : !preview ? (
          <p role="status" className="p-6 text-sm text-muted-foreground">
            {t("正在加载附件…")}
          </p>
        ) : preview.kind === "pdf" ? (
          <iframe
            title={`${t("预览")} ${filename}`}
            src={preview.url}
            className="h-full w-full border-0"
          />
        ) : (
          <ImageAttachmentPreview
            key={preview.url}
            url={preview.url}
            filename={filename}
            onError={() => setError("图片无法预览，请下载后查看。")}
          />
        )}
      </div>
      {"href" in source && (
        <div className="flex flex-wrap items-center justify-between gap-2">
          <p className="text-xs text-muted-foreground">
            {t("无法显示或浏览器不支持预览？可下载后查看。")}
          </p>
          <AttachmentDownloadButton href={source.href} filename={filename} label={t("下载附件")} />
        </div>
      )}
    </DialogContent>
  )
}
