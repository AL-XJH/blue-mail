import { uiText } from "@/lib/language"
import DOMPurify from "dompurify"

import type { Attachment, MailMessage } from "@/lib/api-types"
import type { Language } from "@/lib/language"
import { decodeMimeHeader, generateLabelColor } from "@/lib/utils"

// 标签颜色优先用服务端存的值（seek.li 就是这么做的），缺失时才按名字哈希兜底。
export function labelDotColor(label: { name: string; color?: string | null }): string {
  return label.color || generateLabelColor(label.name).backgroundColor
}

export function senderDisplayName(message: MailMessage) {
  const fromName = decodeMimeHeader(message.fromName?.trim() || "")
  if (fromName) return fromName
  return displayNameFromAddress(message.from)
}

function displayNameFromAddress(value: string) {
  const text = decodeMimeHeader(value.trim())
  const namedAddress = text.match(/^"?([^"<]+?)"?\s*<[^>]+>$/)
  const name = namedAddress?.[1]?.trim()
  if (name) return name
  const address = text.match(/<([^>]+)>/)?.[1]?.trim() || text
  const localPart = address.split("@")[0]?.trim()
  return localPart || text || uiText("未知发件人")
}

export function senderTitle(message: MailMessage) {
  const name = decodeMimeHeader(message.fromName?.trim() || "")
  const from = decodeMimeHeader(message.from)
  return name ? `${name} <${from}>` : from
}

export function attachmentHref(message: MailMessage, attachmentId: string) {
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

function inlineImageHref(message: MailMessage, attachmentId: string) {
  return `${attachmentHref(message, attachmentId)}?inline=1`
}

// 建立 Content-ID → 内嵌图 URL 映射。正文里的 cid: 引用在入库时保留，
// 由阅读器在构建 iframe 文档时替换成这里给出的地址。
export function inlineImageSources(
  message: MailMessage,
  hrefFor?: (attachment: Attachment) => string
): Record<string, string> {
  // 用无原型对象：Content-ID 是发件人可控的字符串，`constructor`、
  // `__proto__` 这类键在普通对象上会命中原型属性，把正文里的
  // cid:constructor 改写成 "function Object() { [native code] }" 之类的垃圾 src。
  const sources: Record<string, string> = Object.create(null)
  for (const attachment of message.attachments || []) {
    const contentID = (attachment.contentId || "").trim()
    if (!contentID) continue
    const mediaType = (attachment.contentType || "").split(";")[0].trim().toLowerCase()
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

export function normalizeTranslationLanguage(language: Language) {
  if (language === "zh-CN") return "zh-CN"
  if (language === "zh-TW") return "zh-TW"
  if (language === "en") return "en"
  return ""
}

export function translationTargetLabel(language: Language) {
  if (language === "zh-CN") return "简体中文"
  if (language === "zh-TW") return "繁體中文"
  return "English"
}

export function cleanAccountName(name: string, email?: string) {
  const value = name.trim()
  if (!value || (email && value.toLowerCase() === email.toLowerCase()))
    return email?.split("@")[0] || "用户"
  return value
}

export function accountInitial(name: string, email?: string) {
  const source = cleanAccountName(name, email)
  const first = Array.from(source.trim())[0]
  return (first || "蓝").toUpperCase()
}

export function stripHtml(html: string) {
  // Never parse untrusted mail HTML into a *detached div*: Chrome still fetches
  // <svg><image>, <video poster> and <picture><source> from an element that was
  // never attached to the document. Inert DOMParser documents do not.
  const doc = new DOMParser().parseFromString(DOMPurify.sanitize(html), "text/html")
  const body = doc.body
  if (!body) return ""
  // textContent 会把块级边界吃掉（<p>a</p><p>b</p> → "ab"），摘要里的
  // 词边界和段落关系都会粘连；按阅读顺序补回换行。
  body.querySelectorAll("br").forEach((node) => node.replaceWith("\n"))
  body
    .querySelectorAll("p, div, blockquote, pre, li, tr, h1, h2, h3, h4, h5, h6")
    .forEach((node) => {
      node.append("\n")
    })
  return (body.textContent || "").trim()
}

export function senderAddress(message: MailMessage) {
  return extractAddress(message.from) || extractAddress(message.fromName || "")
}

export function extractAddress(value?: string) {
  const text = decodeMimeHeader((value || "").trim())
  if (!text) return ""
  const bracketAddress = text.match(/<([^>]+)>/)?.[1]?.trim()
  return bracketAddress || text
}

// 回复时用来判断「收件人是不是自己」的地址集合。
// 外部账号导入件的 mailboxAddress 是本邮箱地址（local 模式）或显示名（remote
// 模式），都不等于外部账号本身的地址；只按 mailboxAddress 判断，回复「已发送」
// 里的信会把收件人填成自己。调用方要把账号用户名一起传进来。
export function replySelfAddresses(...values: (string | undefined)[]): Set<string> {
  const addresses = new Set<string>()
  for (const value of values) {
    const address = extractAddress(value).trim().toLowerCase()
    if (address.includes("@")) addresses.add(address)
  }
  return addresses
}

export function firstRecipientOutsideSelf(
  addresses: string[] | undefined,
  self: ReadonlySet<string>
) {
  for (const value of addresses || []) {
    const address = extractAddress(value) || (value || "").trim()
    if (address && !self.has(address.toLowerCase())) return address
  }
  return ""
}

// 外部账号的归档文件夹是「外部 · Gmail · 归档」这种镜像名，系统文件夹则是
// Archive/存档。判断「当前是否在归档」不能只跟字面量比，否则镜像归档里仍显示
// 「归档」、点下去移动目标等于当前文件夹，什么都不发生。
// 只认镜像名的最后一段；裸的「归档」「存档」可能是用户自建文件夹，不能按系统
// 归档处理（与后端 reservedSystemFolderName/isTrashFolderName 的口径一致）。
export const EXTERNAL_MIRROR_PREFIX = "外部 · "
// .134 之前写下的镜像名：「External <账号键> <远端文件夹哈希>」
const LEGACY_EXTERNAL_MIRROR = /^external [a-z0-9_-]+ [0-9a-f]{12}(\/|$)/

export function mailFolderParts(folder: string) {
  const name = (folder || "").trim()
  const lowered = name.toLowerCase()
  // 只有真正带「外部 · 」前缀（或 .134 之前的旧镜像名）才是镜像文件夹。
  // 光凭名字里有「·」会把用户自建的「账单 · 已删除」判成回收站，
  // 列表和批量菜单于是给出「彻底删除」（与后端 maildirFolderIsExternalMirror 同口径）。
  if (lowered.startsWith(EXTERNAL_MIRROR_PREFIX)) {
    const idx = lowered.lastIndexOf("·")
    return { mirrored: true, leaf: lowered.slice(idx + 1).trim() }
  }
  if (LEGACY_EXTERNAL_MIRROR.test(lowered)) {
    return { mirrored: true, leaf: lowered.split("/").pop()!.trim() }
  }
  return { mirrored: false, leaf: lowered }
}

export function isArchiveFolder(folder: string) {
  const { mirrored, leaf } = mailFolderParts(folder)
  if (!mirrored) return leaf === "archive" || leaf === "archives"
  return ["archive", "archives", "归档", "存档", "已归档"].includes(leaf)
}

// 外部账号的垃圾邮件/回收站同样是镜像名（「外部 · Gmail · 垃圾邮件」），
// 判断时只看最后一段。裸的「垃圾邮件」「垃圾箱」可能是用户自建文件夹，
// 不能当成系统垃圾箱（会影响批量菜单与「所有邮件」排除）。
export function isSpamFolder(folder: string) {
  const { mirrored, leaf } = mailFolderParts(folder)
  if (!mirrored) return leaf === "spam" || leaf === "junk"
  return ["spam", "junk", "junk email", "垃圾邮件", "垃圾箱", "广告邮件"].includes(leaf)
}

export function isTrashFolder(folder: string) {
  const { mirrored, leaf } = mailFolderParts(folder)
  if (!mirrored) return leaf === "trash"
  return [
    "trash",
    "deleted",
    "deleted messages",
    "deleted items",
    "bin",
    "已删除",
    "已删除邮件",
    "回收站",
  ].includes(leaf)
}
