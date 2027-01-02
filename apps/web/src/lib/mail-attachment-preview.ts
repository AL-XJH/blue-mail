import {
  AttachmentPreviewError,
  isPdfAttachment,
  loadAttachmentBlob,
  previewImageMime,
} from "./mail-attachment-blob"
import { isPlainTextAttachment, MAX_TEXT_PREVIEW_BYTES } from "./mail-text-preview-type"

// 直连 IMAP 的 size 可能是传输编码长度，只有本地附件传入已知的字节数。
export type PreviewSource = File | { href: string; name: string; type: string; size?: number }

export function attachmentPreviewPolicy({
  name,
  type,
  size,
}: Pick<PreviewSource, "name" | "type" | "size">) {
  const mime = isPdfAttachment(name, type) ? "application/pdf" : previewImageMime(name, type)
  const text = !mime && isPlainTextAttachment(name, type)
  const maxBytes = text ? MAX_TEXT_PREVIEW_BYTES : 25 * 1024 * 1024
  return {
    mime,
    text,
    maxBytes,
    previewable: text || !!mime,
    tooLarge: size !== undefined && size > maxBytes,
  }
}

// 写信窗口直接读取所选 File。两种来源共用格式白名单、大小限制及 PDF 文件头检查。
// 文本仅交给纯文本查看器，绝不直接在 iframe 打开原文件。
export async function prepareAttachmentPreview(
  source: PreviewSource,
  signal: AbortSignal,
  request: typeof fetch = fetch
) {
  signal.throwIfAborted()
  const { mime, text, maxBytes, previewable, tooLarge } = attachmentPreviewPolicy(source)
  if (!previewable || tooLarge) throw new AttachmentPreviewError("此附件暂不支持预览。")
  const { blob, contentType } =
    "href" in source
      ? await loadAttachmentBlob(source.href, maxBytes, source.size, signal, request)
      : { blob: source, contentType: source.type }
  signal.throwIfAborted()
  if (text) {
    const bytes = await blob.arrayBuffer()
    signal.throwIfAborted()
    return { kind: "text" as const, bytes, contentType: contentType ?? source.type }
  }
  // PDF 文件头允许出现在前 1024 字节内。
  const pdf = mime === "application/pdf"
  if (pdf && !(await blob.slice(0, 1024).text()).includes("%PDF-")) {
    throw new AttachmentPreviewError("文件不是有效的 PDF，请检查文件。")
  }
  signal.throwIfAborted()
  return { kind: pdf ? ("pdf" as const) : ("image" as const), blob: blob.slice(0, blob.size, mime) }
}
