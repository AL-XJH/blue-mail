import type { MailMessage } from "./api-types"
import { isMailRouteId } from "./mail-validation"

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
> & { hasAttachments?: boolean }

// 只改正文时，服务端保留原附件 ID。即使文件名和大小相同，整组替换也会生成新 ID。
// 明细缺失时没有可信基线，仍由写信窗口的缺件保护处理。
export function draftAttachmentIds(
  draft: Pick<SavedDraft, "id" | "attachments" | "hasAttachments">
) {
  const files = draft.attachments ?? []
  if (!Array.isArray(files) || (draft.hasAttachments && !files.length)) return null
  const ids = new Set<string>()
  for (const item of files) {
    if (
      item?.messageId !== draft.id ||
      typeof item.id !== "string" ||
      !isMailRouteId(item.id) ||
      ids.has(item.id)
    )
      return null
    ids.add(item.id)
  }
  return [...ids].sort()
}
