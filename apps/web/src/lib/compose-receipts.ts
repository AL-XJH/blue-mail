import type {
  DraftPayload,
  MailMessage,
  ScheduledSend,
  ScheduleSendPayload,
  SendPayload,
} from "./api-types"
import { isMailRouteId } from "./mail-selection"
import { recipientKey } from "./compose-recipients"

// 通用请求层允许 204 和空响应。只有收到对应邮箱的实体才能推进保存或发送状态。
export function matchesComposeMailbox(
  result: Pick<MailMessage, "id" | "mailboxId"> | null | undefined,
  mailboxId: string | undefined
) {
  return (
    !!mailboxId &&
    result?.mailboxId === mailboxId &&
    typeof result.id === "string" &&
    isMailRouteId(result.id)
  )
}

export function matchesDraft(
  result: Pick<MailMessage, "id" | "mailboxId" | "folder" | "imapModseq"> | null | undefined,
  mailboxId: string | undefined,
  draftId?: string
) {
  return (
    !!result &&
    matchesComposeMailbox(result, mailboxId) &&
    (!draftId || result.id === draftId) &&
    typeof result.folder === "string" &&
    result.folder.toLowerCase() === "drafts" &&
    Number.isSafeInteger(result.imapModseq) &&
    result.imapModseq >= 0
  )
}

// 服务端按字段去重并去掉显示名。密送字段为空时可能省略，空数组也可能返回 null。
function matchesRecipients(actual: string[] | null | undefined, expected: string[]) {
  if (actual == null) return expected.length === 0
  if (!Array.isArray(actual)) return false
  const remaining = new Set(expected.map(recipientKey))
  return (
    actual.length === remaining.size &&
    actual.every(
      (address) => typeof address === "string" && remaining.delete(recipientKey(address))
    )
  )
}

export function matchesSentMessage(
  result: Pick<MailMessage, "id" | "mailboxId" | "to" | "cc" | "bcc"> | null | undefined,
  payload: Pick<SendPayload, "mailboxId" | "to" | "cc" | "bcc">
) {
  return (
    !!result &&
    matchesComposeMailbox(result, payload.mailboxId) &&
    matchesRecipients(result.to, payload.to) &&
    matchesRecipients(result.cc, payload.cc) &&
    matchesRecipients(result.bcc, payload.bcc)
  )
}

// 保存后服务端会重新查询草稿。只比较能还原的字段：HTML 会被净化，空白正文
// 会从 HTML 提取文本，MIME 编码的主题也可能在读取时解码。
export type SavedDraft = Pick<
  MailMessage,
  | "id"
  | "mailboxId"
  | "folder"
  | "imapModseq"
  | "to"
  | "cc"
  | "bcc"
  | "subject"
  | "bodyText"
  | "attachments"
>

// 与服务端 sanitizeAttachmentFilename 一致，按 UTF-8 字节截断并保留短扩展名。
function storedFilename(raw: string) {
  const cleaned = raw
    .replace(/[\p{Cc}\p{Bidi_Control}]/gu, "")
    .replace(/^\p{White_Space}+/u, "")
    .replaceAll("\\", "/")
  let end = cleaned.length
  while (end && /\p{White_Space}/u.test(cleaned[end - 1])) end--
  while (end && cleaned[end - 1] === "/") end--
  const name = cleaned.slice(cleaned.lastIndexOf("/", end - 1) + 1, end)
  if (!name || name === "." || name === "..") return "attachment.bin"
  const encoder = new TextEncoder()
  if (encoder.encode(name).length <= 200) return name
  const dot = name.lastIndexOf(".")
  const suffix = dot < 0 ? "" : name.slice(dot)
  const ext = encoder.encode(suffix).length <= 16 ? suffix : ""
  const { read } = encoder.encodeInto(name, new Uint8Array(200 - encoder.encode(ext).length))
  return name.slice(0, read) + ext
}

// 回读按文件名排序，同名文件也可以有不同大小。每项只能确认一次。
function matchesUploadedAttachments(saved: SavedDraft, uploads: SendPayload["attachments"]) {
  const attachments = saved.attachments ?? []
  if (!Array.isArray(attachments) || attachments.length !== uploads.length) return false
  const remaining = uploads.map(({ filename, contentBase64 }) => {
    const padding = contentBase64.endsWith("==") ? 2 : contentBase64.endsWith("=") ? 1 : 0
    return { name: storedFilename(filename), size: (contentBase64.length / 4) * 3 - padding }
  })
  const ids = new Set<string>()
  for (const item of attachments) {
    if (
      item?.messageId !== saved.id ||
      typeof item.id !== "string" ||
      !isMailRouteId(item.id) ||
      ids.has(item.id)
    )
      return false
    ids.add(item.id)
    const index = remaining.findIndex(
      ({ name, size }) => name === item.filename && size === item.sizeBytes
    )
    if (index < 0) return false
    remaining.splice(index, 1)
  }
  return true
}

export function matchesDraftContent(saved: SavedDraft, payload: DraftPayload) {
  if (!matchesSentMessage(saved, payload)) return false
  // 与 normalizeMailSubject 和 Go 的 strings.TrimSpace 一致。尾部空白从末尾扫描，
  // 避免长主题中间有大段空格时反复回溯。
  const normalized = payload.subject.replace(/\p{Cc}/gu, (ch) =>
    ch !== "\t" && ch <= "\x7f" ? " " : ch
  )
  let end = normalized.length
  while (end && /\p{White_Space}/u.test(normalized[end - 1])) end--
  const subject = normalized.slice(0, end).replace(/^\p{White_Space}+/u, "")
  if (!subject.includes("=?") && saved.subject !== (subject || "(无主题)")) return false
  if (/\P{White_Space}/u.test(payload.text)) {
    if (saved.bodyText !== payload.text) return false
  } else if (!payload.html && saved.bodyText) return false
  return !payload.attachments || matchesUploadedAttachments(saved, payload.attachments)
}

export function matchesSchedule(
  result:
    | Pick<ScheduledSend, "id" | "mailboxId" | "draftId" | "sendAt" | "status" | "to">
    | null
    | undefined,
  payload: Pick<ScheduleSendPayload, "mailboxId" | "draftId" | "sendAt" | "to">
) {
  return (
    !!result &&
    matchesComposeMailbox(result, payload.mailboxId) &&
    matchesRecipients(result.to, payload.to) &&
    result.draftId === payload.draftId &&
    (result.status === "pending" || result.status === "sending") &&
    typeof result.sendAt === "string" &&
    Date.parse(result.sendAt) === Date.parse(payload.sendAt)
  )
}
