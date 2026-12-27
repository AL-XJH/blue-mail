import type { Contact, ScheduleSendPayload, SendPayload } from "./api-types"

// 地址输入框的分隔规则：不能按空白直接 split——`John Doe <john@example.com>`
// 会被拆成三段。中英文逗号/分号与中文顿号永远分隔；空白只在当前已是一整个
// 地址时才分隔。
const recipientSeparators = new Set([",", ";", "，", "；", "、"])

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
function formatStoredRecipient(address: string) {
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

type RecipientInputs = Record<"to" | "cc" | "bcc", string>
export type RecipientRange = { name: keyof RecipientInputs; start: number; end: number }

// 核对面板和发送前校验共用提交时的分段规则，保留原始偏移以区分重复地址。
function* recipientRanges(fields: RecipientInputs) {
  for (const name of ["to", "cc", "bcc"] as const) {
    const value = fields[name]
    for (const { start, end } of scanRecipientSegments(value)) {
      const segment = value.slice(start, end)
      const address = segment.trim()
      if (!address) continue
      const offset = start + segment.length - segment.trimStart().length
      yield { address, range: { name, start: offset, end: offset + address.length } }
    }
  }
}

export function recipientSelectionRange(fields: RecipientInputs, invalid: string) {
  for (const { address, range } of recipientRanges(fields)) {
    if (address === invalid) return range
  }
}

export function reviewRecipients(fields: RecipientInputs) {
  const seen = new Set<string>()
  const items = []
  for (const { address, range } of recipientRanges(fields)) {
    const valid = isPlausibleRecipient(address)
    const key = valid ? recipientKey(address) : ""
    const duplicate = valid && seen.has(key)
    if (valid) seen.add(key)
    items.push({ address, range, valid, duplicate })
  }
  return items
}

export type ReviewedRecipient = ReturnType<typeof reviewRecipients>[number]

// 移至密送时不能把同一邮箱的另一个写法留在公开栏。保留用户选中的显示名，
// 只重排涉及该邮箱的栏，未受影响的原始输入（包括分隔符和空格）保持不变。
export function moveReviewedRecipient(
  fields: RecipientInputs,
  selected: ReviewedRecipient,
  target: RecipientRange["name"]
) {
  if (target === selected.range.name) return null
  const key = recipientKey(selected.address)
  const kept: Record<keyof RecipientInputs, string[]> = { to: [], cc: [], bcc: [] }
  const changed = new Set([target])
  let found = false
  for (const { address, range } of recipientRanges(fields)) {
    if (!isPlausibleRecipient(address)) return null
    if (recipientKey(address) !== key) {
      kept[range.name].push(address)
      continue
    }
    changed.add(range.name)
    if (
      address === selected.address &&
      range.name === selected.range.name &&
      range.start === selected.range.start &&
      range.end === selected.range.end
    ) found = true
  }
  if (!found) return null
  kept[target].push(selected.address)
  const next = { ...fields }
  for (const name of changed) {
    const value = storedRecipientInput(kept[name])
    if (value === undefined) return null
    next[name] = value
  }
  const end = next[target].length
  return { fields: next, range: { name: target, start: end - selected.address.length, end } }
}

// 单行 input 的原生粘贴会直接删除换行，导致上下两行邮箱粘在一起。
// 先保留空白边界，再复用地址扫描规则，以免拆开引号内的姓名或折行的显示名。
export function normalizeRecipientPaste(text: string, before = "", after = ""): string {
  const singleLine = text.replace(/[\r\n\t]+/g, " ")
  const pasted = splitEmails(singleLine)
  if (!pasted.length) return ""
  // setRangeText 只替换选区。不能把首尾的完整地址拼到选区外的邮箱上，
  // 也不能在补全 a@ 或 Alice <...> 时强行把半个地址拆开。
  const left = currentRecipientSegment(before).text.trim()
  const right = after.slice(0, scanRecipientSegments(after)[0].end).trim()
  const separateLeft =
    left &&
    (/^ *[\r\n\t,;，；、]/.test(text) ||
      (isPlausibleRecipient(left) && isPlausibleRecipient(pasted[0])))
  const separateRight =
    right &&
    !/^\s/.test(after) &&
    (/[\r\n\t,;，；、] *$/.test(text) ||
      (isPlausibleRecipient(right) && isPlausibleRecipient(pasted[pasted.length - 1])))
  return (separateLeft ? ", " : "") + pasted.join(", ") + (separateRight ? ", " : "")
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

// 分别发送要在发出第一封前校验整组。引号内的尖括号只属于显示名。
export function isPlausibleRecipient(raw: string): boolean {
  if (/[\r\n]/.test(raw)) return false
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

// 草稿允许先存正文。保留第一个被跳过的地址，发送和关闭时都能提示。
export function prepareDraftRecipients(payload: Pick<SendPayload, "to" | "cc" | "bcc">) {
  let invalid: string | undefined
  function keep(address: string) {
    if (isPlausibleRecipient(address)) return true
    invalid ??= address
    return false
  }
  const fields = {
    to: payload.to.filter(keep),
    cc: payload.cc.filter(keep),
    bcc: payload.bcc.filter(keep),
  }
  return { fields, invalid }
}

// 按 To、Cc 的顺序保留首次出现的显示名。未完成的输入可能暂时与其他地址
// 共用 recipientKey，等两栏都通过校验后才允许改写。密送独立处理。
export function deduplicateVisibleRecipients({ to, cc }: Pick<SendPayload, "to" | "cc">) {
  if (to.length + cc.length < 2) return null
  const seen = new Set<string>()
  function first(address: string) {
    const key = recipientKey(address)
    if (seen.has(key)) return false
    seen.add(key)
    return true
  }
  const nextTo = to.filter(first)
  const nextCc = cc.filter(first)
  const removed = to.length + cc.length - seen.size
  if (!removed || !to.every(isPlausibleRecipient) || !cc.every(isPlausibleRecipient)) return null
  return { to: nextTo, cc: nextCc, removed }
}

// 密送与可见地址交叉时，收件人仍能看到 To/Cc 头里的地址。
// 仅作提醒，不替用户决定删掉哪个字段，也不改变草稿与重试的收件人顺序。
export function visibleBccAddresses(payload: Pick<SendPayload, "to" | "cc" | "bcc">): string[] {
  if (!payload.bcc.length) return []
  const visible = new Set([...payload.to, ...payload.cc].map(recipientKey))
  return [...new Set(payload.bcc.map(recipientKey))].filter((key) => key && visible.has(key))
}

// 只在用户明确选择「仅保留密送」时修改公开栏。未完成的输入即使能提取出
// 相同的尖括号地址也必须保留，交给原有校验流程处理。
export function removeVisibleBccCopies(value: string, exposed: readonly string[]): string {
  const keys = new Set(exposed)
  const addresses = splitEmails(value)
  const kept = addresses.filter(
    (address) => !keys.has(recipientKey(address)) || !isPlausibleRecipient(address)
  )
  return kept.length === addresses.length ? value : kept.join(", ")
}

// 服务端逐字段去重后相加。分别发送时每封只有一个收件人。
export const MAX_RECIPIENTS_PER_MESSAGE = 100
export function messageRecipientCount(payload: Pick<SendPayload, "to" | "cc" | "bcc">): number {
  return [payload.to, payload.cc, payload.bcc].reduce(
    (count, field) => count + new Set(field.map(recipientKey)).size,
    0
  )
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

// 与服务端 maxScheduledBatchRows 一致。仅分别定时发送按排期行数限制。
export const MAX_SCHEDULED_BATCH_ROWS = 50

function uniqueAddresses(addresses: string[]): string[] {
  const seen = new Set<string>()
  const recipients: string[] = []
  for (const address of addresses) {
    const key = recipientKey(address)
    if (!key || seen.has(key)) continue
    seen.add(key)
    recipients.push(address)
  }
  return recipients
}

export function uniqueRecipients(payload: Pick<SendPayload, "to" | "cc" | "bcc">): string[] {
  return uniqueAddresses([...payload.to, ...payload.cc, ...payload.bcc])
}

// 仅为有多个公开地址的群发提供转换。已有密送优先保留原显示名，
// 任一栏仍有未完成的输入或无法无损回填时，都不能清空公开栏。
export function groupBccInput({ fields, invalid }: ReturnType<typeof prepareDraftRecipients>) {
  const { to, cc, bcc } = fields
  if (invalid !== undefined || to.length + cc.length < 2) return null
  const visible = uniqueAddresses([...to, ...cc])
  if (visible.length < 2) return null
  const value = storedRecipientInput(uniqueAddresses([...bcc, ...visible]))
  return value ? { value, visibleCount: visible.length } : null
}

// 立即发送和定时发送共用拆分逻辑，每个收件人单独一封、彼此看不到地址。
export function separateRecipientPayloads(
  payload: SendPayload,
  sendSeparately: boolean,
  clientToken: string,
  alreadySent?: ReadonlySet<string>
): SendPayload[] {
  // 重试只跳过分别发送成功的地址，普通群发必须保留完整的 To/Cc/Bcc。
  if (!sendSeparately) return [payload]
  const recipients = uniqueRecipients(payload)
  if (recipients.length === 0) return [payload]
  return recipients
    .filter((recipient) => !alreadySent?.has(recipientKey(recipient)))
    .map((recipient) => ({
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

type ContactEntry = {
  contact: Contact
  name: string
  position: number
}

type ContactGroup = ContactEntry & { email: string; duplicates?: ContactEntry[] }

// 通讯录由查询缓存按不可变数组提供。三个收件框共享同一份索引，换表后旧索引可回收。
type ContactIndex = {
  groups: ContactGroup[]
  previous?: { query: string; matches: ContactGroup[] }
}
const contactIndexes = new WeakMap<Contact[], ContactIndex>()

function contactIndex(contacts: Contact[]) {
  const cached = contactIndexes.get(contacts)
  if (cached) return cached
  const byEmail = new Map<string, ContactGroup>()
  contacts.forEach((contact, position) => {
    const email = mailboxAddressKey(contact.email || "")
    if (!email) return
    const name = mailboxAddressKey(contact.name || "")
    const group = byEmail.get(email)
    if (!group) byEmail.set(email, { contact, name, position, email })
    else (group.duplicates ??= []).push({ contact, name, position })
  })
  const index: ContactIndex = { groups: [...byEmail.values()] }
  contactIndexes.set(contacts, index)
  return index
}

function compareContactNames(a: Contact, b: Contact) {
  return (a.name || a.email).localeCompare(b.name || b.email)
}

function nameScore(name: string, query: string, emailScore: number) {
  if (emailScore === 0 || name.startsWith(query)) return 0
  return name.includes(query) ? 1 : emailScore
}

// 联系人联想：姓名或地址匹配即可，前缀优先、姓名次之。空输入不出建议。
export function contactSuggestions(
  contacts: Contact[],
  value: string,
  limit = 6,
  segment: { start: number; text: string } = currentRecipientSegment(value)
): Contact[] {
  const query = mailboxAddressKey(segment.text)
  if (!query || limit <= 0) return []
  const present = completedRecipientKeys(value, segment.start)
  const scored: { contact: Contact; score: number; position: number }[] = []
  // 追加字符只会缩小子串匹配范围。保留上一轮的全部匹配组，包括被排除的
  // 已填地址和未进入前六名的候选。切换收件框或变更别名时重新排分。
  const index = contactIndex(contacts)
  const previous = index.previous
  const groups = previous && query.startsWith(previous.query) ? previous.matches : index.groups
  const matches: ContactGroup[] = []
  for (const group of groups) {
    const email = group.email
    const emailScore = email.startsWith(query) ? 0 : email.includes(query) ? 2 : Infinity
    let score = nameScore(group.name, query, emailScore)
    let contact = group.contact
    // 同一地址取最佳显示名。同分同名时按该地址第一次命中的位置稳定排序，
    // 不能让排在前面但没命中的别名把整个组提前。
    let position = group.position
    if (group.duplicates) {
      for (const alias of group.duplicates) {
        const next = nameScore(alias.name, query, emailScore)
        if (next === Infinity) continue
        if (score === Infinity) position = alias.position
        if (next < score || (next === score && compareContactNames(alias.contact, contact) < 0)) {
          score = next
          contact = alias.contact
        }
      }
    }
    if (score === Infinity) continue
    matches.push(group)
    if (present.size && present.has(email)) continue
    const compare = (item: (typeof scored)[number]) =>
      score - item.score || compareContactNames(contact, item.contact) || position - item.position
    if (scored.length === limit && compare(scored[limit - 1]) >= 0) continue
    let low = 0
    let high = scored.length
    while (low < high) {
      const mid = (low + high) >>> 1
      if (compare(scored[mid]) < 0) high = mid
      else low = mid + 1
    }
    scored.splice(low, 0, { contact, score, position })
    if (scored.length > limit) scored.pop()
  }
  // 每本通讯录最多保留一组候选，不缓存无关输入或无筛选效果的全表副本。
  index.previous =
    matches.length && matches.length < index.groups.length ? { query, matches } : undefined
  return scored.map((item) => item.contact)
}

// 选中联想项：把正在输入的那段换成「姓名 <地址>」，保留前面的收件人，末尾补
// 分隔符以便继续输入。姓名里有分隔符/引号/尖括号时必须加引号，否则后端解析
// 会把名字拆成两个人。
export function replaceCurrentRecipient(value: string, contact: Contact): string {
  const { start } = currentRecipientSegment(value)
  const prefix = value.slice(0, start)
  const email = (contact.email || "").trim()
  const name = (contact.name || "").trim()
  let address = formatStoredRecipient(email)
  if (name && name.toLowerCase() !== email.toLowerCase()) {
    const quoted =
      /["@():[\]\\,;<>\r\n]/.test(name) || [...name].some((ch) => recipientSeparators.has(ch))
        ? `"${name.replace(/\\/g, "\\\\").replace(/"/g, '\\"')}"`
        : name
    address = `${quoted} <${email}>`
  }
  return `${prefix}${address}, `
}
