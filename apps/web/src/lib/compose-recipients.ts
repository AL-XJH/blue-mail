import type { Contact, ScheduleSendPayload, SendPayload } from "./api-types"

// 地址输入框的分隔规则：不能按空白直接 split——`John Doe <john@example.com>`
// 会被拆成三段。中英文逗号/分号与中文顿号永远分隔；空白只在当前已是一整个
// 地址时才分隔。
const recipientSeparators = new Set([",", ";", "，", "；", "、"])

// 完整地址后的空白也算分隔：与 splitEmails 共用这一判断，避免联想片段和
// 实际提交的收件人边界不一致（`a@b.com b` 两处必须都从 `b` 开始）。
function whitespaceEndsRecipient(current: string): boolean {
  return current.includes("@") && (current.includes(">") || !current.includes("<"))
}

// 引号/尖括号/分隔符扫描只保留这一份：splitEmails 用它切分提交内容，
// currentRecipientSegment 用它定位联想边界。两者必须完全一致，否则联想会替换
// 错片段。引号内的反斜杠转义（replaceCurrentRecipient 生成的 `\"`）要整体
// 跳过，不能把被转义的引号当成收尾引号，否则后面的空格或逗号会被误判成
// 顶层分隔符。
function scanRecipientSegments(s: string): { start: number; end: number }[] {
  const segments: { start: number; end: number }[] = []
  let start = 0
  let quote = false
  let angle = 0
  for (let i = 0; i < s.length; i += 1) {
    const ch = s[i]
    if (quote && ch === "\\" && i + 1 < s.length) {
      i += 1
      continue
    }
    if (ch === '"') {
      quote = !quote
      continue
    }
    if (!quote && ch === "<") angle += 1
    if (!quote && ch === ">" && angle > 0) angle -= 1
    if (!quote && angle === 0 && recipientSeparators.has(ch)) {
      segments.push({ start, end: i })
      start = i + 1
      continue
    }
    if (!quote && angle === 0 && /\s/.test(ch)) {
      if (whitespaceEndsRecipient(s.slice(start, i))) {
        segments.push({ start, end: i })
        start = i + 1
      }
    }
  }
  // 始终保留最后一段（可能为空），联想边界要用它定位行尾。
  segments.push({ start, end: s.length })
  return segments
}

export function splitEmails(s: string): string[] {
  const out: string[] = []
  for (const { start, end } of scanRecipientSegments(s)) {
    const value = s.slice(start, end).trim()
    if (value) out.push(value)
  }
  return out
}

// 同一收件人可能在不同字段里写法不同（显示名、大小写、To/Cc 重复）。分别发送
// 必须按真实地址去重；否则同一个人会收到两封，而后端对单封内的重复地址是合并的。
function recipientKey(address: string): string {
  const trimmed = address.trim()
  const open = trimmed.lastIndexOf("<")
  const close = trimmed.lastIndexOf(">")
  const inside = open >= 0 && close > open ? trimmed.slice(open + 1, close) : trimmed
  return inside.trim().toLowerCase()
}

// 服务端 Idempotency-Key 上限 128 字节。正常键保留可读的规范化地址；
// 超长时退回地址哈希，避免合法发送被 400 拒绝，同时保证重试键稳定。
function separatedClientToken(clientToken: string, address: string): string {
  const normalized = recipientKey(address).replace(/[\r\n]/g, "")
  const readable = `${clientToken}:${normalized}`
  if (utf8ByteLength(readable) <= 128) return readable
  // #59：两路不同种子的 FNV-1a 拼成 64 位，降低超长地址的键碰撞概率。
  let hash = 0x811c9dc5
  let hash2 = 0x01000193 ^ 0x9e3779b9
  for (let i = 0; i < normalized.length; i += 1) {
    const code = normalized.charCodeAt(i)
    hash = Math.imul(hash ^ code, 0x01000193) >>> 0
    hash2 = Math.imul(hash2 ^ code, 0x01000193) >>> 0
  }
  return `${clientToken}:${hash.toString(16).padStart(8, "0")}${hash2.toString(16).padStart(8, "0")}`
}

function utf8ByteLength(value: string): number {
  let bytes = 0
  for (const ch of value) {
    const code = ch.codePointAt(0) || 0
    bytes += code <= 0x7f ? 1 : code <= 0x7ff ? 2 : code <= 0xffff ? 3 : 4
  }
  return bytes
}

// 「分别发送」= 每个收件人单独一封、彼此看不到地址。立即发送与定时发送
// 必须共用同一套拆分：定时路径以前直接复用整封 payload，勾了「分别发送」
// 到点仍是一封把所有人放在 To 里的群发。
export function separateRecipientPayloads(
  payload: SendPayload,
  sendSeparately: boolean,
  clientToken: string
): SendPayload[] {
  const seen = new Set<string>()
  const recipients: string[] = []
  for (const address of [...payload.to, ...payload.cc, ...payload.bcc]) {
    const key = recipientKey(address)
    if (!key || seen.has(key)) continue
    seen.add(key)
    recipients.push(address)
  }
  if (!sendSeparately || recipients.length === 0) return [payload]
  return recipients.map((recipient) => ({
    ...payload,
    to: [recipient],
    cc: [],
    bcc: [],
    // 每个收件人独立幂等键，否则第二个人会被服务端当成重放。
    clientToken: separatedClientToken(clientToken, recipient),
  }))
}

// 分别发送 + 定时：每个收件人一条排期。draftId 只挂第一条——第一条发送会
// 把草稿移走，其余排期若也带 draftId 会被「草稿已不在」闸门取消。整批共享
// batchId，用户删草稿时后端才能把其余收件人的排期一起取消，否则只撤第一条，
// 剩下的人照常收到。
export function scheduledRecipientPayloads(
  payload: SendPayload,
  sendSeparately: boolean,
  clientToken: string,
  draftId: string | undefined,
  sendAt: string
): ScheduleSendPayload[] {
  const separated = separateRecipientPayloads(payload, sendSeparately, clientToken)
  return separated.map((item, index) => ({
    ...item,
    draftId: index === 0 ? draftId || undefined : undefined,
    batchId: separated.length > 1 ? clientToken : undefined,
    sendAt,
  }))
}

// 正在输入的那一段收件人：从上一个顶层分隔符之后到行尾。联想必须只替换这一段
// ——用整串替换会把已经填好的其他人一起吃掉。
export function currentRecipientSegment(value: string): { start: number; text: string } {
  const segments = scanRecipientSegments(value)
  const { start } = segments[segments.length - 1]
  return { start, text: value.slice(start) }
}

// 已经填在框里的收件人（不含正在输入的这段）不该再出现在联想里。
function completedRecipientKeys(value: string, before: number): Set<string> {
  const keys = new Set<string>()
  for (const part of splitEmails(value.slice(0, before))) {
    const key = recipientKey(part)
    if (key) keys.add(key)
  }
  return keys
}

// 联系人联想：姓名或地址匹配即可，前缀优先、姓名次之。空输入不出建议。
export function contactSuggestions(
  contacts: Contact[],
  value: string,
  limit = 6,
  segment: { start: number; text: string } = currentRecipientSegment(value)
): Contact[] {
  const query = segment.text.trim().toLowerCase()
  if (!query) return []
  const present = completedRecipientKeys(value, segment.start)
  const scored: { contact: Contact; score: number }[] = []
  for (const contact of contacts) {
    const email = (contact.email || "").trim().toLowerCase()
    if (!email || present.has(email)) continue
    const name = (contact.name || "").trim().toLowerCase()
    let score = -1
    if (email.startsWith(query) || (name && name.startsWith(query))) score = 0
    else if (name && name.includes(query)) score = 1
    else if (email.includes(query)) score = 2
    if (score >= 0) scored.push({ contact, score })
  }
  scored.sort((left, right) => {
    if (left.score !== right.score) return left.score - right.score
    return (left.contact.name || left.contact.email).localeCompare(
      right.contact.name || right.contact.email
    )
  })
  return scored.slice(0, limit).map((item) => item.contact)
}

// 选中联想项：把正在输入的那段换成「姓名 <地址>」，保留前面的收件人，末尾补
// 分隔符以便继续输入。姓名里有分隔符/引号/尖括号时必须加引号，否则后端解析
// 会把名字拆成两个人。
export function replaceCurrentRecipient(value: string, contact: Contact): string {
  const { start } = currentRecipientSegment(value)
  const prefix = value.slice(0, start)
  const email = (contact.email || "").trim()
  const name = (contact.name || "").trim()
  let address = email
  if (name && name.toLowerCase() !== email.toLowerCase()) {
    const quoted =
      /[",;<>\r\n]/.test(name) || [...name].some((ch) => recipientSeparators.has(ch))
        ? `"${name.replace(/\\/g, "\\\\").replace(/"/g, '\\"')}"`
        : name
    address = `${quoted} <${email}>`
  }
  return `${prefix}${address}, `
}
