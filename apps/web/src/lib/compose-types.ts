import type { UiText } from "@/lib/language"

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
  id?: string
  mailboxId?: string
  to?: string
  cc?: string
  bcc?: string
  subject?: string
  text?: string
  html?: string
  inReplyTo?: string
  references?: string
  // 打开草稿时服务端返回的 imapModseq，自动保存用它做 CAS 基线。
  imapModseq?: number
  files?: File[]
  // 从草稿/原邮件加载时下载失败的附件名。缺一个附件不应该让整封草稿打不开，
  // 但不能静默丢掉——编辑器里要明确提示「发送时不会包含」。
  missingAttachments?: ComposeMissingAttachments
  // 原邮件声明有附件，但明细尚未加载（共享未授权、详情刚同步）。这与真正下载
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
