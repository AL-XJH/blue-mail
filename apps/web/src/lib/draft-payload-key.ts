import type { DraftPayload } from "./api-types"

// 自动保存用「上次保存的 payload」和当前 payload 的比较来判断脏。
// 以前两边的对象形状不一样（初始化只拼了 8 个字段，当前 payload 还带
// clientToken/inReplyTo/references），新打开的草稿或预填好收件人的回信第一帧
// 就被判成已修改，5 秒后无条件重写一次草稿；点「取消」也会先落一份草稿。
// 这里固定字段与顺序，两个路径必须都用它。
//
// 正文可能有几百 KB，逐键 JSON.stringify 全文会在每次输入时复制整封信，
// 还会为「上次保存」再保留一份完整 key。这里只序列化非正文字段与正文长度，
// 长度相同的场景再直接比较正文本身；判定结果不变，也不会为比较复制正文。
export type DraftPayloadSnapshot = {
  fingerprint: string
  payload: DraftPayload
  draftId: string
}

export function draftPayloadKey(payload: DraftPayload, draftId: string): DraftPayloadSnapshot {
  return {
    fingerprint: JSON.stringify({
      mailboxId: payload.mailboxId ?? "",
      to: payload.to,
      cc: payload.cc,
      bcc: payload.bcc,
      subject: payload.subject,
      textLength: payload.text.length,
      htmlLength: payload.html.length,
      // 只比较是否存在，不比较 token 实际值：草稿被删除后重建会轮换 token，
      // 正文没变时不应因此再触发一次自动保存。
      clientToken: Boolean(payload.clientToken),
      inReplyTo: payload.inReplyTo ?? "",
      references: payload.references ?? "",
      draftId,
    }),
    payload,
    draftId,
  }
}

// 指纹相同只说明非正文字段和正文长度一致，长度相同的不同正文会得到同一
// 指纹；此时再逐字段比较正文，避免哈希/长度碰撞导致漏存。
export function draftPayloadKeyEquals(
  current: DraftPayloadSnapshot,
  previous: DraftPayloadSnapshot | null
): boolean {
  if (!previous || current.fingerprint !== previous.fingerprint) return false
  return (
    current.payload.text === previous.payload.text && current.payload.html === previous.payload.html
  )
}
