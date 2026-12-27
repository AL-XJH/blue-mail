import type { MailSignature, SignaturePayload } from "./api-types"

export const signatureNameLimit = 80

export type SignatureEditor = SignaturePayload & { id: string | null }

// 更新接口允许省略字段。用打开弹窗时的原值对比，避免把他人刚改过的默认状态等写回。
export function signatureChanges(original: SignaturePayload, draft: SignaturePayload) {
  const changes: Partial<SignaturePayload> = {}
  if (original.mailboxId !== draft.mailboxId) changes.mailboxId = draft.mailboxId
  if (original.isDefault !== draft.isDefault) changes.isDefault = draft.isDefault
  if (original.name !== draft.name) changes.name = draft.name
  // textarea 读取时会把 CRLF 归一化为 LF。
  if (original.content.replace(/\r\n?/g, "\n") !== draft.content.replace(/\r\n?/g, "\n")) {
    changes.content = draft.content
  }
  return changes
}

// 副本只继承内容和绑定范围。不要把原签名的 ID 或默认状态带进创建请求。
export function signatureCopy(
  source: MailSignature,
  items: readonly MailSignature[]
): SignatureEditor {
  const names = new Set(items.map((item) => item.name.trim().toLowerCase()))
  const base = Array.from(source.name.trim())
  for (let n = 1; ; n++) {
    const suffix = n === 1 ? "（副本）" : "（副本 " + n + "）"
    // 后端按 Unicode 码点计数，给编号留出空间，避免截断代理对。
    const name =
      base
        .slice(0, signatureNameLimit - suffix.length)
        .join("")
        .trimEnd() + suffix
    if (!names.has(name.toLowerCase())) {
      return {
        id: null,
        name,
        mailboxId: source.mailboxId,
        content: source.content,
        isDefault: false,
      }
    }
  }
}
