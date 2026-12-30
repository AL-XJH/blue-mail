import type { Attachment, MailMessage } from "./api-types"

export type AttachmentSource = Pick<MailMessage, "id" | "externalAccountId">

// 本地下载接口仅凭附件 ID 定位文件。先核对所属邮件，避免误用其他邮件的附件。
// 点路径段会改变请求目标，孤立的 UTF-16 代理码元会导致 encodeURIComponent 抛错。
function validAttachmentSegment(value: string) {
  return (
    typeof value === "string" &&
    !!value.trim() &&
    value !== "." &&
    value !== ".." &&
    !/[\uD800-\uDFFF]/u.test(value)
  )
}

export function matchesMailAttachment(message: AttachmentSource, attachment: Attachment) {
  return (
    validAttachmentSegment(message.id) &&
    (!message.externalAccountId || validAttachmentSegment(message.externalAccountId)) &&
    attachment?.messageId === message.id &&
    validAttachmentSegment(attachment.id)
  )
}

// 下载地址只含 ID，不含文件名。重复 ID 的两项无法区分，不能用同一份内容
// 冒充两个不同的附件。其他邮件的错误条目不影响本信的有效附件。
export function duplicateAttachmentIds(
  message: AttachmentSource,
  attachments: readonly Attachment[]
) {
  const seen = new Set<string>()
  const duplicates = new Set<string>()
  for (const item of attachments) {
    if (item?.messageId !== message.id || typeof item.id !== "string") continue
    if (seen.has(item.id)) duplicates.add(item.id)
    seen.add(item.id)
  }
  return duplicates
}

export function attachmentHref(message: AttachmentSource, attachmentId: string) {
  if (message.externalAccountId) {
    return `/api/mail/external-accounts/${encodeURIComponent(message.externalAccountId)}/attachments/${encodeURIComponent(message.id)}/${encodeURIComponent(attachmentId)}`
  }
  return `/api/mail/attachments/${encodeURIComponent(attachmentId)}`
}

// 内嵌图只能以 <img> 子资源形式渲染：附件接口带 ?inline=1 时只放行位图，
// SVG/HTML 一律 404，避免把附件变成同源页面执行。contentType 可能带参数。
const inlineImageTypes = new Set([
  "image/jpeg",
  "image/png",
  "image/gif",
  "image/webp",
  "image/bmp",
  "image/avif",
])

function inlineImageHref(message: AttachmentSource, attachmentId: string) {
  return `${attachmentHref(message, attachmentId)}?inline=1`
}

// 建立 Content-ID → 内嵌图 URL 映射。正文里的 cid: 引用在入库时保留，
// 由阅读器在构建 iframe 文档时替换成这里给出的地址。
export function inlineImageSources(
  message: AttachmentSource & Pick<MailMessage, "attachments">,
  hrefFor?: (attachment: Attachment) => string
): Record<string, string> {
  // 用无原型对象：Content-ID 是发件人可控的字符串，`constructor`、
  // `__proto__` 这类键在普通对象上会命中原型属性，把正文里的
  // cid:constructor 改写成 "function Object() { [native code] }" 之类的垃圾 src。
  const sources: Record<string, string> = Object.create(null)
  if (!Array.isArray(message.attachments)) return sources
  const duplicates = duplicateAttachmentIds(message, message.attachments)
  for (const attachment of message.attachments) {
    if (
      !matchesMailAttachment(message, attachment) ||
      duplicates.has(attachment.id) ||
      typeof attachment.contentId !== "string" ||
      typeof attachment.contentType !== "string"
    )
      continue
    const contentID = attachment.contentId.trim()
    if (!contentID) continue
    const mediaType = attachment.contentType.split(";")[0].trim().toLowerCase()
    if (!inlineImageTypes.has(mediaType)) continue
    const href = hrefFor ? hrefFor(attachment) : inlineImageHref(message, attachment.id)
    sources[contentID] = href
    // RFC 里 Content-ID 区分大小写，但邮件客户端生成的 id 混用大小写很常见，
    // 正文里写小写、头部是大写时会匹配不到，补一份小写别名。
    const lower = contentID.toLowerCase()
    if (!sources[lower]) sources[lower] = href
  }
  return sources
}
