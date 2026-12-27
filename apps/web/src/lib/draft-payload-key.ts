import type { DraftPayload } from "./api-types"

// 每次编辑都会检查自动保存。保留不可变字符串，浅拷贝三个地址列表，避免每次
// 都把整组收件人和引用头序列化。附件另由写信窗口跟踪，版本号不属于正文修改。
export function draftPayloadKey(payload: DraftPayload, draftId: string) {
  return {
    draftId,
    mailboxId: payload.mailboxId ?? "",
    from: payload.from ?? "",
    to: payload.to.slice(),
    cc: payload.cc.slice(),
    bcc: payload.bcc.slice(),
    subject: payload.subject,
    text: payload.text,
    html: payload.html,
    // 删除后重建会轮换令牌，令牌值本身不触发保存。
    hasClientToken: Boolean(payload.clientToken),
    inReplyTo: payload.inReplyTo ?? "",
    references: payload.references ?? "",
  }
}

export type DraftPayloadSnapshot = ReturnType<typeof draftPayloadKey>

function sameRecipients(a: string[], b: string[]) {
  return a.length === b.length && a.every((address, index) => address === b[index])
}

export function draftPayloadKeyEquals(
  current: DraftPayloadSnapshot,
  previous: DraftPayloadSnapshot | null
): boolean {
  return (
    previous !== null &&
    current.draftId === previous.draftId &&
    current.mailboxId === previous.mailboxId &&
    current.from === previous.from &&
    current.subject === previous.subject &&
    current.text.length === previous.text.length &&
    current.html.length === previous.html.length &&
    current.hasClientToken === previous.hasClientToken &&
    current.inReplyTo === previous.inReplyTo &&
    current.references === previous.references &&
    sameRecipients(current.to, previous.to) &&
    sameRecipients(current.cc, previous.cc) &&
    sameRecipients(current.bcc, previous.bcc) &&
    current.text === previous.text &&
    current.html === previous.html
  )
}
