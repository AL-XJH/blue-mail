// 列表、阅读器和草稿回填共用地址编解码。联系人索引、核对和分开发送随写信窗口加载。
// 地址输入框的分隔规则：不能按空白直接 split——`John Doe <john@example.com>`
// 会被拆成三段。中英文逗号/分号与中文顿号永远分隔；空白只在当前已是一整个
// 地址时才分隔。
export const recipientSeparators: ReadonlySet<string> = new Set([",", ";", "，", "；", "、"])

// 引号/尖括号/分隔符扫描只保留这一份：splitEmails 用它切分提交内容，
// currentRecipientSegment 用它定位联想边界。两者必须完全一致，否则联想会替换
// 错片段。引号内的反斜杠转义（replaceCurrentRecipient 生成的 `\"`）要整体
// 跳过，不能把被转义的引号当成收尾引号，否则后面的空格或逗号会被误判成
// 顶层分隔符。
export function scanRecipientSegments(s: string): { start: number; end: number }[] {
  const segments: { start: number; end: number }[] = []
  let start = 0
  let quote = false
  let angle = 0
  let hasAddressAt = false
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
    // 引号内的 @ 属于显示名；只有地址里的 @ 才能让后续空白分隔收件人。
    if (!quote && ch === "@") hasAddressAt = true
    if (!quote && angle === 0 && (recipientSeparators.has(ch) || (hasAddressAt && /\s/.test(ch)))) {
      segments.push({ start, end: i })
      start = i + 1
      hasAddressAt = false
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

// 草稿、回复和通讯录中的裸地址可能含有中文分隔符。尖括号能保留合法的本地部分，
// 例如「、sales@example.org」不能在重新打开时变成「sales@example.org」。
export function formatStoredRecipient(address: string) {
  return /[，；、]/.test(address) && !address.includes("<") && isPlausibleRecipient(address)
    ? "<" + address + ">"
    : address
}

export function storedRecipientInput(addresses: string[]) {
  const expected = addresses.map((address) => formatStoredRecipient(address.trim()))
  const value = expected.join(", ")
  const parsed = splitEmails(value)
  if (parsed.length !== expected.length || parsed.some((address, i) => address !== expected[i])) {
    return undefined
  }
  return value
}

export function draftRecipientInput(addresses: string[] | undefined) {
  const value = storedRecipientInput(addresses ?? [])
  if (value === undefined) {
    throw new Error("草稿收件人地址无法完整还原，请核对原始地址。")
  }
  return value
}

// 服务端用 Go strings.ToLower 逐码点生成去重键。JS 整串转小写会把词尾 Σ
// 变成 ς，并把 İ 展开成 i 加组合点，导致漏报密送重叠或误删不同地址。
export function mailboxAddressKey(value: string) {
  return value.trim().replaceAll("Σ", "σ").replaceAll("İ", "i").toLowerCase()
}

// 同一收件人可能在不同字段里写法不同（显示名、大小写、To/Cc 重复）。分别发送
// 必须按真实地址去重；否则同一个人会收到两封，而后端对单封内的重复地址是合并的。
export function recipientKey(address: string): string {
  const trimmed = address.trim()
  const open = trimmed.lastIndexOf("<")
  const close = trimmed.lastIndexOf(">")
  const inside = open >= 0 && close > open ? trimmed.slice(open + 1, close) : trimmed
  return mailboxAddressKey(inside)
}

// 方向控制符可以改变可见的地址顺序，孤立代理码元跨 JSON 边界后会变成
// 替换字符。整项提示用户修正，不能删掉字符后寄到另一个地址。
export function unsafeRecipientText(value: string) {
  return /[\p{Bidi_Control}\p{Cs}]|(?!\t)\p{Cc}/u.test(value)
}

// 分别发送要在发出第一封前校验整组。引号内的尖括号只属于显示名。
export function isPlausibleRecipient(raw: string): boolean {
  if (unsafeRecipientText(raw)) return false
  const value = raw.trim()
  const open = value.lastIndexOf("<")
  let address = value
  if (open >= 0) {
    const name = value.slice(0, open)
    if (!value.endsWith(">") || !/^(?:[^"<>@,;:[\]\\]|"(?:[^"\\]|\\.)*")*$/.test(name)) return false
    address = value.slice(open + 1, -1).trim()
  }
  if (utf8ByteLength(address) > 320) return false
  const at = address.indexOf("@")
  const local = address.slice(0, at)
  const domain = address.slice(at + 1)
  if (at <= 0 || local.startsWith(".") || local.endsWith(".") || local.includes("..")) return false
  if (/[\s"(),:;<>[\]\\\p{Cc}]/u.test(local)) return false
  return (
    domain.length <= 253 &&
    domain.includes(".") &&
    domain
      .split(".")
      .every((label) => label.length <= 63 && /^[a-z0-9](?:[a-z0-9-]*[a-z0-9])?$/i.test(label))
  )
}

export function utf8ByteLength(value: string): number {
  if (!/[\u0080-\uffff]/.test(value)) return value.length
  let bytes = 0
  for (const ch of value) {
    const code = ch.codePointAt(0) || 0
    bytes += code <= 0x7f ? 1 : code <= 0x7ff ? 2 : code <= 0xffff ? 3 : 4
  }
  return bytes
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
