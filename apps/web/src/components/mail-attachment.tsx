import * as React from "react"
import {
  Download,
  Eye,
  File,
  FileArchive,
  FileImage,
  FileSpreadsheet,
  FileText,
} from "lucide-react"
import { Button } from "@/components/ui/button"
import { uiText, useLanguage } from "@/lib/language"
import { Dialog, DialogContent, DialogHeader, DialogTitle } from "@/components/ui/dialog"

const MAX_PREVIEW_BYTES = 25 * 1024 * 1024
const MAX_PREVIEW_MB = MAX_PREVIEW_BYTES / (1024 * 1024)
// 只存带 {0} 的源文案，渲染时再插值，保证翻译词条能命中。
const PREVIEW_TOO_LARGE_ERROR = "附件超过 {0} MB，请下载后查看。"

class AttachmentPreviewError extends Error {}

function previewStatusText(allowed: boolean, tooLarge: boolean, previewable: boolean) {
  if (!allowed) return "无附件访问权限"
  if (tooLarge) return "超过 {0} MB，请下载查看"
  if (!previewable) return "此格式暂不支持在线预览"
  return "支持预览"
}

async function readPreviewBlob(response: Response) {
  const declaredLength = Number(response.headers.get("Content-Length"))
  if (Number.isFinite(declaredLength) && declaredLength > MAX_PREVIEW_BYTES) {
    if (response.body) {
      await response.body.cancel().catch(() => undefined)
    }
    throw new AttachmentPreviewError(PREVIEW_TOO_LARGE_ERROR)
  }
  if (!response.body) {
    const blob = await response.blob()
    if (blob.size > MAX_PREVIEW_BYTES) {
      throw new AttachmentPreviewError(PREVIEW_TOO_LARGE_ERROR)
    }
    return blob
  }

  const reader = response.body.getReader()
  const chunks: BlobPart[] = []
  let totalBytes = 0
  try {
    for (;;) {
      const { done, value } = await reader.read()
      if (done) break
      totalBytes += value.byteLength
      if (totalBytes > MAX_PREVIEW_BYTES) {
        await reader.cancel().catch(() => undefined)
        throw new AttachmentPreviewError(PREVIEW_TOO_LARGE_ERROR)
      }
      chunks.push(value)
    }
  } finally {
    reader.releaseLock()
  }
  return new Blob(chunks)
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

// 附件类型只做「图标提示」：视觉上安静，不引入彩色分类。
function attachmentGlyph(filename: string, mime: string) {
  const ext = filename.split(".").pop()?.toLowerCase() || ""
  if (mime.startsWith("image/") || /^(png|jpe?g|gif|webp|bmp|avif|heic|svg)$/.test(ext)) {
    return <FileImage className="h-4 w-4" />
  }
  if (mime === "application/pdf" || /^(pdf|docx?|txt|md|rtf|odt|pages)$/.test(ext)) {
    return <FileText className="h-4 w-4" />
  }
  if (/^(xlsx?|csv|ods|numbers)$/.test(ext)) return <FileSpreadsheet className="h-4 w-4" />
  if (/^(zip|rar|7z|gz|tgz|tar|bz2|xz)$/.test(ext)) return <FileArchive className="h-4 w-4" />
  return <File className="h-4 w-4" />
}

export function MailAttachment({
  filename,
  contentType,
  sizeBytes,
  sizeLabel,
  href,
  allowed,
}: {
  filename: string
  contentType: string
  sizeBytes: number
  sizeLabel: string
  href: string
  allowed: boolean
}) {
  const [language] = useLanguage()
  // 统一以 MAX_PREVIEW_MB 作为 {0} 参数；不含占位符的文案不受影响。
  const t = (value: string) => uiText(value, [MAX_PREVIEW_MB], language)
  const [open, setOpen] = React.useState(false)
  const [url, setUrl] = React.useState("")
  const [error, setError] = React.useState("")
  const mime = contentType.split(";")[0].trim().toLowerCase()
  const isPdf = mime === "application/pdf" || /\.pdf$/i.test(filename)
  // 后端 inlineImageContentType 白名单和 cid 内嵌图都含 avif，预览白名单要一致。
  const imageMime = /^image\/(png|jpeg|gif|webp|bmp|avif)$/.test(mime) ? mime : ""
  const previewable = isPdf || !!imageMime
  const tooLarge = sizeBytes > MAX_PREVIEW_BYTES

  React.useEffect(() => {
    if (!allowed) setOpen(false)
  }, [allowed])

  React.useEffect(() => {
    if (!open || !allowed || !previewable || tooLarge) {
      setUrl("")
      setError("")
      return
    }
    const controller = new AbortController()
    let objectUrl = ""
    setUrl("")
    setError("")
    void (async () => {
      try {
        const response = await fetch(href, {
          credentials: "same-origin",
          signal: controller.signal,
        })
        if (!response.ok) {
          throw new AttachmentPreviewError("附件加载失败，请检查访问权限或稍后重试。")
        }
        const blob = await readPreviewBlob(response)
        // #56：PDF 规范允许文件头出现在前 1024 字节内（可带前导字节）。
        if (isPdf && !(await blob.slice(0, 1024).text()).includes("%PDF-")) {
          throw new AttachmentPreviewError("文件不是有效的 PDF，请下载后检查。")
        }
        if (controller.signal.aborted) return
        // Force an allow-listed MIME type; never render attachment HTML or SVG.
        objectUrl = URL.createObjectURL(
          new Blob([blob], { type: isPdf ? "application/pdf" : imageMime })
        )
        setUrl(objectUrl)
      } catch (cause) {
        if (!controller.signal.aborted) {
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
  }, [open, allowed, previewable, tooLarge, href, isPdf, imageMime])

  return (
    <>
      <div
        data-blue-mail-i18n-ignore
        className="group flex flex-wrap items-center gap-3 rounded-xl bg-muted/40 p-3 text-sm transition-colors duration-200 ease-out-quart hover:bg-muted/60"
      >
        <span className="flex h-9 w-9 shrink-0 items-center justify-center rounded-lg border border-border/60 bg-card text-muted-foreground shadow-[var(--control-shadow)] transition-colors duration-200 group-hover:border-brand/30 group-hover:text-brand dark:bg-muted/70">
          {attachmentGlyph(filename, mime)}
        </span>
        <div className="min-w-0 flex-1">
          {allowed && previewable && !tooLarge ? (
            <Button
              type="button"
              variant="link"
              className="block h-auto max-w-full truncate p-0 text-left font-medium"
              title={filename}
              onClick={() => setOpen(true)}
            >
              {filename}
            </Button>
          ) : (
            <div className="truncate font-medium" title={filename}>
              {filename}
            </div>
          )}
          <div className="text-xs tabular-nums text-muted-foreground">
            {sizeLabel}
            {" · "}
            {t(previewStatusText(allowed, tooLarge, previewable))}
          </div>
        </div>
        {allowed && (
          <div className="flex shrink-0 gap-2">
            {previewable && !tooLarge && (
              <Button variant="outline" size="sm" onClick={() => setOpen(true)}>
                <Eye className="h-4 w-4" />
                {t("预览")}
              </Button>
            )}
            <AttachmentDownloadButton href={href} filename={filename} label={t("下载")} icon />
          </div>
        )}
      </div>
      <Dialog open={open && allowed} onOpenChange={setOpen}>
        <DialogContent
          data-blue-mail-i18n-ignore
          aria-describedby={undefined}
          closeLabel={t("关闭")}
          className="flex h-[85dvh] w-[95vw] max-w-5xl flex-col"
        >
          <DialogHeader className="min-w-0 pr-6">
            <DialogTitle className="break-all">{filename}</DialogTitle>
          </DialogHeader>
          <div className="min-h-0 flex-1 overflow-auto rounded-lg border border-border/70 bg-muted/30">
            {error ? (
              <p role="alert" className="p-6 text-sm">
                {t(error)}
              </p>
            ) : !url ? (
              <p role="status" className="p-6 text-sm text-muted-foreground">
                {t("正在加载附件…")}
              </p>
            ) : isPdf ? (
              <iframe
                title={`${t("预览")} ${filename}`}
                src={url}
                className="h-full w-full border-0"
              />
            ) : (
              <img
                src={url}
                alt={filename}
                className="mx-auto max-h-full max-w-full object-contain"
                onError={() => setError("图片无法预览，请下载后查看。")}
              />
            )}
          </div>
          <div className="flex flex-wrap items-center justify-between gap-2">
            <p className="text-xs text-muted-foreground">
              {t("无法显示或浏览器不支持预览？可下载后查看。")}
            </p>
            <AttachmentDownloadButton href={href} filename={filename} label={t("下载附件")} />
          </div>
        </DialogContent>
      </Dialog>
    </>
  )
}
