import type { Attachment, ExternalImapAccount, MailMessage } from "./api-types"
import { attachmentHref, duplicateAttachmentIds, matchesMailAttachment } from "./mail-format"
import { MAX_TOTAL_ATTACHMENT_BYTES } from "./mail-size"

const previewImageTypes = new Map([
  ["png", "image/png"],
  ["jpg", "image/jpeg"],
  ["jpeg", "image/jpeg"],
  ["gif", "image/gif"],
  ["webp", "image/webp"],
  ["bmp", "image/bmp"],
  ["avif", "image/avif"],
])
const previewImageMimes = new Set(previewImageTypes.values())

export function isPdfAttachment(filename: string, contentType: string): boolean {
  const mime = contentType.split(";")[0].trim().toLowerCase()
  if (mime && mime !== "application/octet-stream") return mime === "application/pdf"
  return /\.pdf$/i.test(filename)
}

// 部分客户端把图片作为通用二进制附件发送。只对缺失或通用类型回退，
// 明确声明的 HTML、SVG 等类型不能靠改文件名获得预览入口。
export function previewImageMime(filename: string, contentType: string): string {
  const mime = contentType.split(";")[0].trim().toLowerCase()
  if (mime && mime !== "application/octet-stream") return previewImageMimes.has(mime) ? mime : ""
  const extension = /\.([a-z]+)$/i.exec(filename)?.[1]
  return extension ? (previewImageTypes.get(extension.toLowerCase()) ?? "") : ""
}

// 预览、转发、草稿都需要完整的下载响应。拒绝登录页、分段内容和空响应。
export async function fetchMailAttachment(
  href: string,
  signal?: AbortSignal,
  request: typeof fetch = fetch
) {
  const response = await request(href, { credentials: "same-origin", redirect: "error", signal })
  if (
    response.status !== 200 ||
    response.headers.has("Content-Range") ||
    !/^attachment(?:\s*;|$)/i.test(response.headers.get("Content-Disposition") || "")
  ) {
    await response.body?.cancel().catch(() => undefined)
    throw new Error("attachment download failed (" + response.status + ")")
  }
  return response
}

// 只存带 {0} 的源文案，渲染时再插值，保证翻译词条能命中。
const PREVIEW_TOO_LARGE_ERROR = "附件超过 {0} MB，请下载后查看。"

export class AttachmentPreviewError extends Error {}

// 本地存储记录原始字节数。直连 IMAP 仅在 HTTP 未压缩时可以用响应长度核对。
export async function readPreviewBlob(
  response: Response,
  maxBytes: number,
  storedSize?: number,
  onProgress?: () => void
) {
  const length = response.headers.get("Content-Length")
  const declared =
    length !== null && !response.headers.has("Content-Encoding") ? Number(length) : undefined
  const expected = storedSize ?? declared
  const incomplete = "附件大小与记录不符，请重新加载邮件。"
  if (declared !== undefined && (declared > maxBytes || declared !== expected)) {
    await response.body?.cancel().catch(() => undefined)
    throw new AttachmentPreviewError(declared > maxBytes ? PREVIEW_TOO_LARGE_ERROR : incomplete)
  }
  const reader = response.body?.getReader()
  const chunks: BlobPart[] = []
  let total = 0
  if (reader) {
    try {
      for (;;) {
        const { done, value } = await reader.read()
        if (done) break
        total += value.byteLength
        if (total > maxBytes || (expected !== undefined && total > expected)) {
          await reader.cancel().catch(() => undefined)
          throw new AttachmentPreviewError(total > maxBytes ? PREVIEW_TOO_LARGE_ERROR : incomplete)
        }
        if (value.byteLength) onProgress?.()
        chunks.push(value)
      }
    } finally {
      reader.releaseLock()
    }
  }
  if (expected !== undefined && total !== expected) throw new AttachmentPreviewError(incomplete)
  return new Blob(chunks)
}

// fetch 在收到响应头时就会完成。读流也要有超时，单件卡住不能阻塞整个草稿。
// 只限制无进展时间，慢速下载仍可继续；用户切换邮件时沿用外层取消信号。
export async function loadAttachmentBlob(
  href: string,
  maxBytes: number,
  storedSize?: number,
  signal?: AbortSignal,
  request: typeof fetch = fetch
) {
  signal?.throwIfAborted()
  const controller = new AbortController()
  const abort = () => controller.abort(signal?.reason)
  signal?.addEventListener("abort", abort, { once: true })
  let timer: ReturnType<typeof setTimeout> | undefined
  let timedOut = false
  function resetTimeout() {
    clearTimeout(timer)
    timer = setTimeout(() => {
      timedOut = true
      controller.abort()
    }, 60_000)
  }
  try {
    resetTimeout()
    const response = await fetchMailAttachment(href, controller.signal, request)
    resetTimeout()
    const blob = await readPreviewBlob(response, maxBytes, storedSize, resetTimeout)
    controller.signal.throwIfAborted()
    return { blob, contentType: response.headers.get("Content-Type") }
  } catch (error) {
    if (timedOut) throw new AttachmentPreviewError("附件加载超时，请稍后重试。")
    throw error
  } finally {
    clearTimeout(timer)
    signal?.removeEventListener("abort", abort)
  }
}

function missingAttachmentName(attachment: Attachment | null) {
  return typeof attachment?.filename === "string" && attachment.filename.trim()
    ? attachment.filename
    : "未命名附件"
}

// 缺附件不能拖垮整封邮件：草稿里只要有一个附件文件在服务器上丢了（恢复不完整、
// 磁盘清理），旧的 Promise.all 会让「打开草稿」直接失败——正文和其余附件都打不开，
// 用户也没法把坏附件去掉。这里逐个下载，成功的进编辑器，失败的只记名字，由编辑器
// 明确提示「发送时不会包含」。
export async function attachmentFilesFromMessage(
  message: Pick<MailMessage, "id" | "externalAccountId" | "attachments" | "hasAttachments">,
  allowed: boolean,
  request: typeof fetch = fetch,
  signal?: AbortSignal,
  account?: Pick<ExternalImapAccount, "id" | "storageMode">
) {
  signal?.throwIfAborted()
  const synced = account?.storageMode === "local" && account.id === message.externalAccountId
  // 外部邮件没有真实附件时，后端会合成一条 id="raw" 的 message/rfc822 供
  // 「下载原件」。它不是附件，转发时带上等于把整封原信再塞一遍（远端大信还会
  // 因 GetPart 上限 413 让转发直接失败）。
  if (message.attachments != null && !Array.isArray(message.attachments)) {
    return { files: [], missing: [], detailUnavailable: true }
  }
  // 保留异常项的原始位置，避免转发或保存时静默丢件。
  const attachments = (message.attachments ?? []).filter((attachment) => attachment?.id !== "raw")
  if (!attachments.length) {
    // 同步模式会为虚拟原件强制设 hasAttachments；直连模式则可能因分件查询
    // 失败只返回原件，此时仍要保留从正文解析得到的缺件警告。
    const originalOnly =
      synced &&
      message.attachments?.length === 1 &&
      message.attachments[0].messageId === message.id &&
      message.attachments[0].contentType === "message/rfc822"
    // has_attachments=1 但明细为空（共享未授权、详情刚同步）时不能当成「没有附件」：
    // 转发出去会静默少附件，收件人以为原信本来就没带。
    return {
      files: [] as File[],
      missing: [] as string[],
      detailUnavailable: Boolean(message.hasAttachments) && !originalOnly,
    }
  }
  if (!allowed) {
    return {
      files: [],
      missing: attachments.map(missingAttachmentName),
      detailUnavailable: false,
    }
  }
  // 每个远端附件都可能触发独立的 IMAP 取件。限制并发，取消后不再启动
  // 等待中的下载。按原始索引收集结果，同名附件和缺件提示都保持原顺序。
  const downloaded: (File | undefined)[] = []
  const duplicates = duplicateAttachmentIds(message, attachments)
  let next = 0
  async function worker() {
    while (!signal?.aborted && next < attachments.length) {
      const index = next++
      const attachment = attachments[index]
      if (
        !matchesMailAttachment(message, attachment) ||
        duplicates.has(attachment.id) ||
        typeof attachment.filename !== "string" ||
        !attachment.filename.trim() ||
        (attachment.contentType != null && typeof attachment.contentType !== "string")
      )
        continue
      // 只有本地大小是原始字节数。单件已超过整封上限时无须下载。
      const stored = !message.externalAccountId || synced
      if (
        stored &&
        (!Number.isSafeInteger(attachment.sizeBytes) ||
          attachment.sizeBytes < 0 ||
          attachment.sizeBytes > MAX_TOTAL_ATTACHMENT_BYTES)
      )
        continue
      try {
        // 直连 IMAP 的元数据可能是传输编码长度，按 HTTP 和实际解码字节核对。
        const { blob, contentType } = await loadAttachmentBlob(
          attachmentHref(message, attachment.id),
          MAX_TOTAL_ATTACHMENT_BYTES,
          stored ? attachment.sizeBytes : undefined,
          signal,
          request
        )
        downloaded[index] = new File([blob], attachment.filename, {
          type: attachment.contentType || contentType || "application/octet-stream",
        })
      } catch (reason) {
        if (signal?.aborted) return
        console.warn("attachment download failed", { filename: attachment.filename, reason })
      }
    }
  }
  await Promise.all(Array.from({ length: Math.min(4, attachments.length) }, worker))
  signal?.throwIfAborted()
  const files: File[] = []
  const missing: string[] = []
  attachments.forEach((attachment, index) => {
    const file = downloaded[index]
    if (file) files.push(file)
    else missing.push(missingAttachmentName(attachment))
  })
  return { files, missing, detailUnavailable: false }
}
