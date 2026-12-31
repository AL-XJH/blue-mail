import type { UiText } from "@/lib/language"
import type { ExternalImapAccount, MailMessage, MailSignature } from "./api-types"

// 禁用查询或重取失败后仍可能有缓存。默认签名只能来自当前发件邮箱或全局设置。
export function composeSignatureText(
  mailboxId: string | undefined,
  allowed: boolean,
  signature: Pick<MailSignature, "mailboxId" | "isDefault" | "content"> | null | undefined
) {
  if (!allowed || !mailboxId || !signature?.isDefault) return ""
  if (signature.mailboxId !== "" && signature.mailboxId !== mailboxId) return ""
  return typeof signature.content === "string" ? signature.content : ""
}

// 聚合视图优先使用原邮件所属的可发邮箱。
export function resolveComposeMailboxId(
  mailboxes: readonly { id: string }[],
  currentId?: string,
  sourceId?: string
) {
  const available = (candidate?: string) => mailboxes.find(({ id }) => id === candidate)?.id
  return available(currentId) ?? available(sourceId) ?? mailboxes[0]?.id
}

// 侧栏可直接打开另一邮箱绑定的外部账号。回复和转发必须选该账号的本地发件邮箱，
// 不能把上次浏览的邮箱、签名或列表第一项带入当前邮件。
export function messageComposeMailboxId(
  mailboxes: readonly { id: string }[],
  currentId: string,
  message: Pick<MailMessage, "mailboxId" | "externalAccountId">,
  external: Pick<ExternalImapAccount, "id" | "mailboxId"> | null | undefined
) {
  if (external === null && !message.externalAccountId) {
    return resolveComposeMailboxId(mailboxes, currentId, message.mailboxId)
  }
  if (
    !external?.id ||
    external.id !== message.externalAccountId ||
    !external.mailboxId ||
    external.mailboxId !== message.mailboxId ||
    !mailboxes.some((mailbox) => mailbox.id === external.mailboxId)
  )
    throw new Error("无法确认外部账号的发件邮箱，请刷新后重试。")
  return external.mailboxId
}

// 缺件按「条目」保存，同名附件会在数组里重复出现；不能把它当成名字集合去重。
type ComposeMissingAttachments = string[]

// 新增文件只能逐个抵消同名缺件：同名附件里坏了一个、或只补回其中一个时，
// 另一个已成功下载的同名文件不能把整组缺件告警一起清掉。
export function resolveMissingAttachments(
  missing: ReadonlyArray<string>,
  replacementNames: ReadonlyArray<string>
): ComposeMissingAttachments {
  const available = new Map<string, number>()
  for (const name of replacementNames) {
    available.set(name, (available.get(name) || 0) + 1)
  }
  return missing.filter((name) => {
    const count = available.get(name) || 0
    if (count <= 0) return true
    available.set(name, count - 1)
    return false
  })
}

export type ComposeDraft = {
  key: string
  focusSubject?: boolean
  id?: string
  mailboxId?: string
  to?: string
  cc?: string
  bcc?: string
  subject?: string
  text?: string
  html?: string
  // 新建回复和转发时保留原信的纯文本版本，仅供写信窗口拆分引用。
  quotedText?: string
  inReplyTo?: string
  references?: string
  // 打开草稿时服务端返回的 imapModseq，自动保存用它做 CAS 基线。
  imapModseq?: number
  attachmentIds?: string[] | null
  files?: File[]
  // 从草稿/原邮件加载时下载失败的附件名。缺一个附件不应该让整封草稿打不开，
  // 但不能静默丢掉——编辑器里要明确提示「发送时不会包含」。
  missingAttachments?: ComposeMissingAttachments
  // 原邮件声明有附件，但明细尚未加载（共享无权限、详情刚同步）。这与真正下载
  // 失败不同，不能把提示文案混进 missingAttachments 当文件名展示。
  attachmentsDetailUnavailable?: boolean
  isDraft?: boolean
}

export type ComposeSendIntent = {
  title: string
  description: UiText
  confirmText: string
  onConfirm: () => void
}
