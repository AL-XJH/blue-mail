import type {
  DraftPayload,
  MailMessage,
  ScheduledSend,
  ScheduleSendPayload,
  SendPayload,
} from "./api-types"
import { recipientKey } from "./compose-address"
import { draftAttachmentIds, matchesComposeMailbox, type SavedDraft } from "./draft-identity"

export { draftAttachmentIds, matchesComposeMailbox, type SavedDraft }
export { matchesDraft } from "./draft-identity"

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
  if (!draftAttachmentIds(saved)) return false
  for (const item of attachments) {
    const index = remaining.findIndex(
      ({ name, size }) => name === item.filename && size === item.sizeBytes
    )
    if (index < 0) return false
    remaining.splice(index, 1)
  }
  return true
}

function normalizedSubject(subject: string) {
  // 与 normalizeMailSubject 和 Go 的 strings.TrimSpace 一致。尾部空白从末尾扫描，
  // 避免长主题中间有大段空格时反复回溯。
  const normalized = subject.replace(/\p{Cc}/gu, (ch) => (ch !== "\t" && ch <= "\x7f" ? " " : ch))
  let end = normalized.length
  while (end && /\p{White_Space}/u.test(normalized[end - 1])) end--
  return normalized.slice(0, end).replace(/^\p{White_Space}+/u, "")
}

export function matchesDraftContent(saved: SavedDraft, payload: DraftPayload) {
  if (!matchesSentMessage(saved, payload)) return false
  const subject = normalizedSubject(payload.subject)
  if (!subject.includes("=?") && saved.subject !== (subject || "(无主题)")) return false
  if (/\P{White_Space}/u.test(payload.text)) {
    if (saved.bodyText !== payload.text) return false
  } else if (!payload.html && saved.bodyText) return false
  return !payload.attachments || matchesUploadedAttachments(saved, payload.attachments)
}

// 服务端幂等重放返回当前排期，关联草稿可能已在别处改写。按 snippetFrom
// 合并空白并按码点截断，避免仅凭相同收件人和时间确认或撤销已改动的任务。
function matchesSchedulePreview(
  result: Pick<ScheduledSend, "subject" | "snippet">,
  payload: Pick<ScheduleSendPayload, "subject" | "text" | "html">
) {
  if (typeof result.subject !== "string" || typeof result.snippet !== "string") return false
  if (normalizedSubject(result.subject) !== (normalizedSubject(payload.subject) || "(no subject)"))
    return false
  let snippet = ""
  let count = 0
  let space = false
  for (const ch of payload.text) {
    if (/\p{White_Space}/u.test(ch)) {
      space = count > 0
      continue
    }
    if (space && count < 160) {
      snippet += " "
      count++
    }
    if (count === 160) return result.snippet === snippet + "…"
    snippet += ch
    count++
    space = false
  }
  // 纯 HTML 的摘要由后端净化和提取，不能用空白 text 与其比较。
  return (!count && !!payload.html) || result.snippet === snippet
}

export function matchesSchedule(
  result:
    | Pick<
        ScheduledSend,
        "id" | "mailboxId" | "draftId" | "sendAt" | "status" | "to" | "subject" | "snippet"
      >
    | null
    | undefined,
  payload: Pick<
    ScheduleSendPayload,
    "mailboxId" | "draftId" | "sendAt" | "to" | "subject" | "text" | "html"
  >
) {
  return (
    !!result &&
    matchesComposeMailbox(result, payload.mailboxId) &&
    matchesRecipients(result.to, payload.to) &&
    result.draftId === payload.draftId &&
    matchesSchedulePreview(result, payload) &&
    (result.status === "pending" || result.status === "sending") &&
    typeof result.sendAt === "string" &&
    Date.parse(result.sendAt) === Date.parse(payload.sendAt)
  )
}
