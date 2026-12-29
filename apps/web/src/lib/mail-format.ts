import { uiText } from "@/lib/language"
import { isPlausibleRecipient, mailboxAddressKey, storedRecipientInput } from "./compose-address"

import type { AllowedSender, Attachment, MailMessage } from "@/lib/api-types"
import type { Language } from "@/lib/language"
import { decodeMimeHeader, formatBytes, generateLabelColor } from "@/lib/utils"

// 标签颜色优先用服务端存的值（seek.li 就是这么做的），缺失时才按名字哈希兜底。
export function labelDotColor(label: { name: string; color?: string | null }): string {
  return label.color || generateLabelColor(label.name).backgroundColor
}

// 聚合邮箱中的同名标签可能有不同 ID。菜单展开后只扫描一次已分配标签。
export function mailLabelMembership(labels: MailMessage["labels"]) {
  const ids = new Set<string>()
  const names = new Set<string>()
  for (const label of labels || []) {
    ids.add(label.id)
    names.add(label.name.trim().toLowerCase())
  }
  return (label: { id: string; name: string }) =>
    ids.has(label.id) || names.has(label.name.trim().toLowerCase())
}

// 格式化后可能恰好舍入到过滤边界，保留精确字节数供核对。
export function mailSizeLabel(bytes: number) {
  if (!Number.isSafeInteger(bytes) || bytes < 0) return
  return {
    text: uiText("邮件 {0}", [formatBytes(bytes)]),
    exact: uiText("邮件大小 {0} 字节", [bytes]),
  }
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
  if (name && !name.includes("@")) return name
  // 显示名解码后也可能包含尖括号地址。复杂邮件头只展示从原始 From
  // 提取的完整地址，避免把显示名里的地址误当成列表和通知中的发件人。
  const address = text.includes("<") || text.includes("(") ? extractAddress(value) : text
  if (address.includes("@") && address !== text) return address
  const localPart = address.split("@")[0]?.trim()
  return localPart || text || uiText("未知发件人")
}

export function senderTitle(message: MailMessage) {
  const name = decodeMimeHeader(message.fromName?.trim() || "")
  const from = decodeMimeHeader(message.from)
  return name ? `${name} <${from}>` : from
}

type AttachmentSource = Pick<MailMessage, "id" | "externalAccountId">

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

// 只筛选邮件自身的附件。异常项单独计数，不能因搜索而隐藏告警或参与命中数。
export function indexMailAttachments(
  message: AttachmentSource,
  attachments: readonly Attachment[]
) {
  const files: Attachment[] = []
  if (!Array.isArray(attachments)) return { files, invalidCount: 1, match: () => files }
  const duplicates = duplicateAttachmentIds(message, attachments)
  let invalidCount = 0
  for (const attachment of attachments) {
    if (
      !matchesMailAttachment(message, attachment) ||
      duplicates.has(attachment.id) ||
      typeof attachment.filename !== "string" ||
      !attachment.filename.trim() ||
      !Number.isSafeInteger(attachment.sizeBytes) ||
      attachment.sizeBytes < 0 ||
      typeof attachment.contentType !== "string"
    ) {
      invalidCount += 1
      continue
    }
    files.push(attachment)
  }
  // 列表随邮件和附件快照重建。输入首个关键词时才规范化文件名，之后只查已验证的文件。
  let names: string[] | undefined
  function match(query: string) {
    const terms = query.normalize("NFKC").toLowerCase().trim().split(/\s+/).filter(Boolean)
    if (!terms.length) return files
    const index = (names ??= files.map((file) => file.filename.normalize("NFKC").toLowerCase()))
    return files.filter((_, i) => terms.every((term) => index[i].includes(term)))
  }
  return { files, invalidCount, match }
}

export function filterMailAttachments(
  message: AttachmentSource,
  attachments: readonly Attachment[],
  query: string
) {
  const { files, invalidCount, match } = indexMailAttachments(message, attachments)
  return { matches: match(query), invalidCount, total: files.length }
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

export function senderAddress(message: MailMessage) {
  return extractAddress(message.from)
}

// 空 mailboxId 在名单接口表示全局规则。仅使用邮件自身的归属和 From 地址，
// 不把展示姓名、Reply-To 或侧栏邮箱当成授权依据。
export async function allowMessageSender(
  message: Pick<MailMessage, "from" | "mailboxId">,
  owned: readonly { id: string }[],
  create: (rule: Pick<AllowedSender, "mailboxId" | "email" | "reason">) => Promise<AllowedSender>
) {
  const mailboxId = message.mailboxId
  if (!mailboxId?.trim() || !owned.some((item) => item.id === mailboxId)) {
    throw new Error(uiText("无法确认邮件所属邮箱，请刷新后重试。"))
  }
  const email = extractAddress(message.from)
  if (!isPlausibleRecipient(email) || email.includes("<")) {
    throw new Error(uiText("无法识别发件人地址"))
  }
  const rule = await create({ mailboxId, email, reason: "" })
  if (
    rule?.mailboxId !== mailboxId ||
    typeof rule.id !== "string" ||
    !rule.id.trim() ||
    typeof rule.email !== "string" ||
    !sameEmailAddress(rule.email, email)
  )
    throw new Error(uiText("无法确认白名单操作结果，请刷新后核对。"))
  return rule
}

export function extractAddress(value?: string) {
  // 先解析原始头，再由展示层解码姓名。显示名中的编码词、引号和注释都可能
  // 含有另一组 <地址>，不能把它当成回复目标或白名单地址。
  const text = (value || "").trim()
  let quoted = false
  let commentDepth = 0
  let bare = ""
  for (let i = 0; i < text.length; i++) {
    const ch = text[i]
    if (ch === "\\" && (quoted || commentDepth)) {
      if (quoted) bare += text.slice(i, i + 2)
      i++
      continue
    }
    if (!quoted && ch === "(") {
      commentDepth++
      continue
    }
    if (commentDepth) {
      if (ch === ")") commentDepth--
      continue
    }
    if (ch === '"') quoted = !quoted
    if (!quoted && ch === "<") {
      const end = text.indexOf(">", i + 1)
      return end === -1 ? "" : text.slice(i + 1, end).trim()
    }
    if (!quoted && (ch === "," || ch === ";")) break
    bare += ch
  }
  return bare.trim()
}

export function sameEmailAddress(left: string, right: string) {
  return mailboxAddressKey(left) === mailboxAddressKey(right)
}

// 复制出的地址也可能直接粘贴进写信框。每个已解析的地址只允许占一个收件人位置。
export function readerAddressInput(addresses: string[]) {
  if (
    !addresses.length ||
    addresses.some((item) => item.includes("<") || !isPlausibleRecipient(item))
  )
    return undefined
  return storedRecipientInput(addresses)
}

// 只按当前勾选行的 From 写新邮件。密送地址按页面顺序去重，不能把两个
// 不同发件身份下的通信混在一起，也不能在遇到异常行时默默跳过其中一人。
export function selectedSenderDraft(
  rows: readonly Pick<MailMessage, "id" | "mailboxId" | "externalAccountId" | "from">[],
  selectedIds: readonly string[]
) {
  const selected = new Set(selectedIds)
  const seen = new Set<string>()
  const addresses = new Map<string, string>()
  let source: { mailboxId: string; externalAccountId?: string } | undefined
  for (const row of rows) {
    if (!selected.has(row.id)) continue
    if (!row.mailboxId || seen.has(row.id)) return
    seen.add(row.id)
    if (!source) source = { mailboxId: row.mailboxId, externalAccountId: row.externalAccountId }
    if (source.mailboxId !== row.mailboxId || source.externalAccountId !== row.externalAccountId)
      throw new Error(uiText("请选择同一邮箱、同一账号中的邮件。"))
    if (typeof row.from !== "string" || !isPlausibleRecipient(row.from)) {
      throw new Error(uiText("部分发件人地址无法识别，请核对所选邮件。"))
    }
    const address = extractAddress(row.from)
    const key = mailboxAddressKey(address)
    if (!addresses.has(key)) addresses.set(key, address)
  }
  if (!source || seen.size !== selected.size) return
  const bcc = readerAddressInput([...addresses.values()])
  if (!bcc) throw new Error(uiText("部分发件人地址无法识别，请核对所选邮件。"))
  return { ...source, bcc }
}

// 展示 Reply-To 头中的首选地址。与写信框使用相同的解析和转义规则，
// 避免复制后将含中文分隔符的地址拆成多项。回复自己时仍由 replyRecipients 选人。
export function distinctReplyTo(replyTo: string | undefined, sender: string) {
  const address = extractAddress(replyTo)
  if (!address || sameEmailAddress(address, sender)) return undefined
  return readerAddressInput([address])
}

// 回复时用来判断「收件人是不是自己」的地址集合。
// 外部账号导入件的 mailboxAddress 是本邮箱地址（local 模式）或显示名（remote
// 模式），都不等于外部账号本身的地址；只按 mailboxAddress 判断，回复「已发送」
// 里的信会把收件人填成自己。调用方要把账号用户名一起传进来。
export function replySelfAddresses(...values: (string | undefined)[]): Set<string> {
  const addresses = new Set<string>()
  for (const value of values) {
    const address = mailboxAddressKey(extractAddress(value))
    if (address.includes("@")) addresses.add(address)
  }
  return addresses
}

// 回复自己发出的邮件时优先选原收件人，其次是抄送人。密送地址不能展开。
export function replyRecipients(
  message: Pick<MailMessage, "from" | "replyTo" | "to" | "cc">,
  self: ReadonlySet<string>,
  replyAll: boolean
) {
  const sender = extractAddress(message.from)
  const primary = message.replyTo?.trim() ? extractAddress(message.replyTo) : sender
  if (primary.includes("<") || !isPlausibleRecipient(primary)) {
    throw new Error(uiText("无法识别回复地址，请核对后手动填写收件人。"))
  }
  const seen = new Set(self)
  function take(values: string[], result: string[]) {
    // 普通回复找到第一个非自身地址就结束，群发邮件无需解析其余 To/Cc。
    for (const value of values) {
      const address = extractAddress(value)
      const key = mailboxAddressKey(address)
      if (!key || seen.has(key)) continue
      seen.add(key)
      result.push(address)
      if (!replyAll) break
    }
  }
  const to: string[] = []
  const cc: string[] = []
  const primaryKey = mailboxAddressKey(primary)
  // 只有自己发出的邮件才可把原 To/Cc 提升为普通回复目标。来信的 Reply-To
  // 即使是本人的别名，也不能把私信转给同收件人或邮件列表。
  if (!seen.has(primaryKey) || (!replyAll && !self.has(mailboxAddressKey(sender)))) {
    seen.add(primaryKey)
    to.push(primary)
  }
  if (replyAll || !to.length) take(message.to || [], to)
  if (replyAll || !to.length) take(message.cc || [], cc)
  // 只有抄送人时提一位作为主收件人。全是自己时才回退到原发件人。
  if (!to.length) {
    const fallback = cc.shift() || primary
    if (fallback) to.push(fallback)
  }
  // Reply-To 可能是未经解析的原始头。去掉尖括号后，原本的一项可能在写信框
  // 变成多个收件人。逐项核对实际提交边界，避免把私信发给额外的地址。
  function joinAddresses(addresses: string[]) {
    const value = storedRecipientInput(addresses)
    if (value === undefined) {
      throw new Error(uiText("回复地址包含无法识别的分隔符，请核对后手动填写收件人。"))
    }
    return value
  }
  return {
    to: joinAddresses(to),
    cc: replyAll ? joinAddresses(cc) : "",
  }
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

// 跨文件夹列表中，只有选中行都属于同一系统角色时才提供对应的移出操作。
export function selectedBulkFolder(
  rows: readonly Pick<MailMessage, "id" | "folder">[],
  ids: readonly string[]
) {
  if (!ids.length) return ""
  const selected = new Set(ids)
  const folders = rows.filter((row) => selected.has(row.id)).map((row) => row.folder)
  if (folders.length !== selected.size) return ""
  if (folders.every(isArchiveFolder)) return "Archive"
  if (folders.every(isTrashFolder)) return "Trash"
  if (folders.every(isSpamFolder)) return "Spam"
  return ""
}

// 星标和标签列表可能跨文件夹，服务端按每封的实际位置决定是否永久删除。
export function planMailDeletion(
  rows: readonly Pick<MailMessage, "id" | "folder">[],
  ids: readonly string[]
) {
  const remaining = new Set(ids)
  const permanent: string[] = []
  const move: string[] = []
  for (const row of rows) {
    if (!remaining.delete(row.id)) continue
    if (isTrashFolder(row.folder)) permanent.push(row.id)
    else move.push(row.id)
  }
  return { permanent, move }
}
