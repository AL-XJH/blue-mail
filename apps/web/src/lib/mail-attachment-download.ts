import type { Attachment, ExternalImapAccount, MailMessage } from "./api-types"
import { attachmentHref, duplicateAttachmentIds, matchesMailAttachment } from "./mail-format"
import { authSessionGeneration } from "./auth-session"
import { MAX_TOTAL_ATTACHMENT_BYTES } from "./mail-size"
import { checkAttachmentSession, loadAttachmentBlob } from "./mail-attachment-blob"

// 转发和草稿恢复仍使用原入口。附件列表只引用读取单件所需的代码。
export {
  AttachmentPreviewError,
  fetchMailAttachment,
  isPdfAttachment,
  loadAttachmentBlob,
  previewImageMime,
  readPreviewBlob,
} from "./mail-attachment-blob"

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
    // has_attachments=1 但明细为空（共享无权限、详情刚同步）时不能当成「没有附件」：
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
  const generation = authSessionGeneration()
  const downloaded: (File | undefined)[] = []
  const duplicates = duplicateAttachmentIds(message, attachments)
  let next = 0
  async function worker() {
    while (!signal?.aborted && next < attachments.length) {
      checkAttachmentSession(generation)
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
      } catch {
        if (signal?.aborted) return
        checkAttachmentSession(generation)
        // 缺件由调用方展示，不在控制台记录文件名和网络异常。
      }
    }
  }
  await Promise.all(Array.from({ length: Math.min(4, attachments.length) }, worker))
  signal?.throwIfAborted()
  checkAttachmentSession(generation)
  const files: File[] = []
  const missing: string[] = []
  attachments.forEach((attachment, index) => {
    const file = downloaded[index]
    if (file) files.push(file)
    else missing.push(missingAttachmentName(attachment))
  })
  return { files, missing, detailUnavailable: false }
}
