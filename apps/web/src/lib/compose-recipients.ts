import type { Contact, ScheduleSendPayload, SendPayload } from "./api-types"
import { searchCaseFold } from "./text-matcher"
import {
  formatStoredRecipient,
  isPlausibleRecipient,
  mailboxAddressKey,
  recipientKey,
  recipientSeparators,
  scanRecipientSegments,
  splitEmails,
  storedRecipientInput,
  unsafeRecipientText,
  utf8ByteLength,
} from "./compose-address"

export { isPlausibleRecipient, mailboxAddressKey, recipientKey, splitEmails, storedRecipientInput }
export { draftRecipientInput } from "./compose-address"

// Dialog 在捕获阶段处理 Escape。让输入法、联系人列表和核对筛选先消费，
// 长按产生的重复事件也不能在列表收起后继续关闭写信窗口。
export function keepComposerOnEscape(
  event: Pick<KeyboardEvent, "isComposing" | "keyCode" | "repeat">,
  input?: Pick<HTMLInputElement, "getAttribute">
) {
  return (
    event.isComposing ||
    event.keyCode === 229 ||
    event.repeat ||
    input?.getAttribute("aria-expanded") === "true" ||
    input?.getAttribute("data-recipient-filter") === "active"
  )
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
  // 在核对面板展开时按整组地址建索引。排序、筛选不会改变原始出现顺序和次数。
  const groups = new Map<string, { count: number }>()
  const items = []
  for (const { address, range } of recipientRanges(fields)) {
    const valid = isPlausibleRecipient(address)
    const key = valid ? recipientKey(address) : ""
    let group = groups.get(key)
    const duplicate = !!group
    if (group) group.count++
    else if (valid) {
      group = { count: 1 }
      groups.set(key, group)
    }
    const searchText = valid && !address.includes("<") ? key : mailboxAddressKey(address)
    items.push({ address, range, valid, duplicate, group, searchText })
  }
  return items
}

export type ReviewedRecipient = ReturnType<typeof reviewRecipients>[number]

export function filterReviewedRecipients(
  items: ReviewedRecipient[],
  query: string,
  duplicatesOnly: boolean
) {
  const terms = mailboxAddressKey(query).split(/\s+/).filter(Boolean)
  if (!terms.length && !duplicatesOnly) return items
  return items.filter(({ group, searchText }) => {
    if (duplicatesOnly && (!group || group.count < 2)) return false
    return terms.every((term) => searchText.includes(term))
  })
}

// 仅移除选中的那一次出现，不能按邮箱去重。按原分段切掉相邻分隔符，
// 保留其余输入的显示名、空白和未完成地址，不要求整栏已通过校验。
export function removeReviewedRecipient(fields: RecipientInputs, selected: ReviewedRecipient) {
  const { name, start, end } = selected.range
  const entries = Array.from(recipientRanges({ to: "", cc: "", bcc: "", [name]: fields[name] }))
  const index = entries.findIndex(
    ({ address, range }) =>
      range.start === start && range.end === end && address === selected.address
  )
  if (index < 0) return null
  const previous = entries[index - 1]
  const next = entries[index + 1]
  const value = fields[name]
  const left = previous ? value.slice(0, next ? start : previous.range.end) : ""
  const right = next ? value.slice(next.range.start) : ""
  return { ...fields, [name]: left + right }
}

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
    )
      found = true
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
  const multiline = /[\r\n\t]/.test(text)
  // 单行粘贴只在完整地址相邻时补分隔符。保留输入中的原始标点和空白，
  // 让普通粘贴及局部补全仍走浏览器原生编辑和撤销。
  if (!multiline && (!text.includes("@") || (!before && !after))) return text
  const singleLine = multiline ? text.replace(/[\r\n\t]+/g, " ") : text
  const pasted = splitEmails(singleLine)
  if (!pasted.length) return multiline ? "" : text
  // setRangeText 只替换选区。不能把首尾的完整地址拼到选区外的邮箱上，
  // 也不能在补全 a@ 或 Alice <...> 时强行把半个地址拆开。
  const leftSegment = currentRecipientSegment(before).text
  const left = leftSegment.trim()
  const rightSegment = after.slice(0, scanRecipientSegments(after)[0].end)
  const right = rightSegment.trim()
  if (multiline && pasted.length === 1 && !/[\r\n\t]/.test(text.trim())) {
    // 单个邮箱外围的表格换行不应拆开选区外的显示名和尖括号。
    const joined = leftSegment + pasted[0] + rightSegment
    if (
      isPlausibleRecipient(pasted[0]) &&
      isPlausibleRecipient(joined) &&
      recipientKey(joined) === recipientKey(pasted[0])
    )
      return pasted[0]
  }
  if (!multiline) {
    if (
      !pasted.every(isPlausibleRecipient) ||
      (left && !isPlausibleRecipient(left)) ||
      (right && !isPlausibleRecipient(right))
    ) {
      // 粘贴带 @ 的地址会让右侧残片后的空格变成分隔符，末项可能是另一个同址收件人。
      // 只核对跨过粘贴边界的地址，保留另一端的局部补全。
      const joined = leftSegment + text + rightSegment
      const segments = scanRecipientSegments(joined)
      const redirects = (original: string, boundary: number) => {
        const segment = segments.find(({ start, end }) => start < boundary && boundary < end)
        if (!segment || !isPlausibleRecipient(original)) return false
        const address = joined.slice(segment.start, segment.end)
        return isPlausibleRecipient(address) && recipientKey(address) !== recipientKey(original)
      }
      const prefix = left && redirects(pasted[0], leftSegment.length)
      const suffix = right && redirects(pasted[pasted.length - 1], leftSegment.length + text.length)
      return (prefix ? ", " : "") + text + (suffix ? ", " : "")
    }
    const prefix = left && !/^\s/.test(text) && !recipientSeparators.has(text[0])
    const suffix =
      right &&
      !/^\s/.test(after) &&
      !/\s$/.test(text) &&
      !recipientSeparators.has(text[text.length - 1])
    return (prefix ? ", " : "") + text + (suffix ? ", " : "")
  }
  // 多行粘贴会重建分隔符。完整地址不能与选区外的残片拼成另一个合法邮箱，
  // 仅允许已有显示名补上尖括号地址。粘贴域名等不完整片段仍可补齐原地址。
  const completesName = pasted[0].startsWith("<") && isPlausibleRecipient(left + pasted[0])
  const separateLeft =
    left &&
    (/^ *[\r\n\t,;，；、]/.test(text) || (!completesName && isPlausibleRecipient(pasted[0])))
  const separateRight =
    right &&
    !/^\s/.test(after) &&
    (/[\r\n\t,;，；、] *$/.test(text) || isPlausibleRecipient(pasted[pasted.length - 1]))
  return (separateLeft ? ", " : "") + pasted.join(", ") + (separateRight ? ", " : "")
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
  alreadySent?: Pick<ReadonlySet<string>, "has">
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

type RecipientSegment = { start: number; text: string }

// 光标落在分隔符前时属于前一段。跨段选择不能只替换其中一个地址。
export function selectedRecipientSegment(value: string, start: number, end = start) {
  if (start < 0 || end < start || end > value.length) return
  const segment = scanRecipientSegments(value).find((part) => part.end >= start)
  if (!segment || end > segment.end) return
  return { start: segment.start, text: value.slice(segment.start, segment.end) }
}

export function currentRecipientSegment(value: string): RecipientSegment {
  const segments = scanRecipientSegments(value)
  const { start } = segments[segments.length - 1]
  return { start, text: value.slice(start) }
}

// 编辑中间一项时，光标前后的已填地址都应排除。
function completedRecipientKeys(value: string, segment: RecipientSegment): Set<string> {
  const keys = new Set<string>()
  const end = segment.start + segment.text.length
  for (const part of [value.slice(0, segment.start), value.slice(end + 1)]) {
    for (const address of splitEmails(part)) {
      const key = recipientKey(address)
      if (key) keys.add(key)
    }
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
const suggestionLimit = 6
const rankingLimit = 2 * suggestionLimit
type RankedContact = { contact: Contact; email: string; score: number; position: number }
type ContactIndex = {
  groups: ContactGroup[]
  recent: Map<string, RankedContact[]>
  missing: Set<string>
  previous?: { query: string; matches: ContactGroup[]; emailMatched: boolean }
  completed?: { prefix: string; suffix: string; keys: Set<string> }
}
const contactIndexes = new WeakMap<Contact[], ContactIndex>()

function contactIndex(contacts: Contact[]) {
  const cached = contactIndexes.get(contacts)
  if (cached) return cached
  const byEmail = new Map<string, ContactGroup>()
  contacts.forEach((contact, position) => {
    // 通讯录每项只能提供一个裸地址，异常行不应中断整本联想或改变收件人数。
    if (
      typeof contact?.email !== "string" ||
      (contact.name != null && typeof contact.name !== "string") ||
      unsafeRecipientText((contact.name || "").replace(/[\r\n]/g, " ")) ||
      contact.email.includes("<") ||
      !isPlausibleRecipient(contact.email)
    )
      return
    const email = mailboxAddressKey(contact.email)
    const name = searchCaseFold(mailboxAddressKey(contact.name || ""))
    const group = byEmail.get(email)
    if (!group) byEmail.set(email, { contact, name, position, email })
    else (group.duplicates ??= []).push({ contact, name, position })
  })
  const index: ContactIndex = {
    groups: [...byEmail.values()],
    recent: new Map(),
    missing: new Set(),
  }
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
  limit = suggestionLimit,
  segment: RecipientSegment = currentRecipientSegment(value)
): Contact[] {
  const query = mailboxAddressKey(segment.text)
  if (!query || limit <= 0 || !Array.isArray(contacts)) return []
  // 姓名统一文本大小写，邮箱匹配和排除仍使用原地址键。
  const nameQuery = searchCaseFold(query)
  const index = contactIndex(contacts)
  if (index.missing.has(query)) return []
  const previous = index.previous
  // 已经没有匹配时，继续输入不可能重新命中。保留最短的未命中前缀，
  // 退格和改写后缀也无需重扫通讯录或解析前面已填的地址。
  const narrowed = previous && query.startsWith(previous.query) ? previous.matches : undefined
  if (narrowed?.length === 0) return []
  const prefix = value.slice(0, segment.start)
  const suffix = value.slice(segment.start + segment.text.length)
  // 只在当前段以外的地址都没变化时复用排除列表。
  let completed = index.completed
  if (completed?.prefix !== prefix || completed.suffix !== suffix) {
    completed = { prefix, suffix, keys: completedRecipientKeys(value, segment) }
    if (prefix.length + suffix.length <= 16_384) index.completed = completed
  }
  const present = completed.keys
  // 退格、切换收件栏和继续添加联系人时，已选地址集合会变化。缓存排好序的
  // 短名单，读取时再排除当前栏的地址；候选不足时仍从匹配组重新选取。
  const cached = index.recent.get(query)
  if (cached) {
    const available = cached.filter((item) => !present.has(item.email))
    // 未填满短名单时已经包含全部匹配，即使排除已选地址后不足一页也不用补查。
    if (cached.length < rankingLimit || available.length >= limit)
      return available.slice(0, limit).map((item) => item.contact)
  }
  const cacheable =
    query.length <= 32 && limit <= suggestionLimit && present.size <= suggestionLimit
  const capacity = cacheable ? rankingLimit : limit
  const scored: RankedContact[] = []
  // 追加字符只会缩小子串匹配范围。保留上一轮的全部匹配组，包括被排除的
  // 已填地址和未进入前六名的候选。切换收件框或变更别名时重新排分。
  const groups = narrowed ?? index.groups
  const matches: ContactGroup[] = []
  const emailCannotMatch =
    !!narrowed && previous?.emailMatched === false && query.length > previous.query.length
  let emailMatched = false
  for (const group of groups) {
    const email = group.email
    const emailScore = emailCannotMatch
      ? Infinity
      : email.startsWith(query)
        ? 0
        : email.includes(query)
          ? 2
          : Infinity
    if (emailScore !== Infinity) emailMatched = true
    let score = nameScore(group.name, nameQuery, emailScore)
    let contact = group.contact
    // 同一地址取最佳显示名。同分同名时按该地址第一次命中的位置稳定排序，
    // 不能让排在前面但没命中的别名把整个组提前。
    let position = group.position
    if (group.duplicates) {
      for (const alias of group.duplicates) {
        const next = nameScore(alias.name, nameQuery, emailScore)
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
    if (!cacheable && present.has(email)) continue
    const compare = (item: (typeof scored)[number]) =>
      score - item.score || compareContactNames(contact, item.contact) || position - item.position
    if (scored.length === capacity && compare(scored[capacity - 1]) >= 0) continue
    let low = 0
    let high = scored.length
    while (low < high) {
      const mid = (low + high) >>> 1
      if (compare(scored[mid]) < 0) high = mid
      else low = mid + 1
    }
    scored.splice(low, 0, { contact, email, score, position })
    if (scored.length > capacity) scored.pop()
  }
  // 只有上一轮查询保留完整匹配组，不保留无筛选效果的全表副本。
  index.previous =
    matches.length < index.groups.length && query.length <= 320
      ? { query, matches, emailMatched }
      : undefined
  // 完整匹配为空与已填地址无关。换收件段再回来时仍可复用，换目录自动隔离。
  if (!matches.length && query.length <= 32) {
    if (index.missing.size >= 6) {
      const oldest = index.missing.values().next().value
      if (oldest !== undefined) index.missing.delete(oldest)
    }
    index.missing.add(query)
  }
  if (!cacheable) return scored.map((item) => item.contact)
  if (scored.length) {
    // 每个不可变通讯录快照最多保留 16 个命中词，每词至多 12 项。
    if (index.recent.size >= 16 && !index.recent.has(query)) {
      const oldest = index.recent.keys().next().value
      if (oldest !== undefined) index.recent.delete(oldest)
    }
    index.recent.set(query, scored)
  }
  return scored
    .filter((item) => !present.has(item.email))
    .slice(0, limit)
    .map((item) => item.contact)
}

// 只在末尾补分隔符，中间项保留原来的分隔符、空白及后续收件人。
export function insertSuggestedRecipient(
  value: string,
  contact: Contact,
  segment: RecipientSegment
) {
  const prefix =
    value.slice(0, segment.start) +
    segment.text.slice(0, segment.text.length - segment.text.trimStart().length)
  const end = segment.start + segment.text.length
  const suffix =
    end === value.length ? "" : value.slice(segment.start + segment.text.trimEnd().length)
  const email = (contact.email || "").trim()
  // 单行输入框会去掉姓名中的换行，但 React 状态仍会保留并导致发送失败。
  const name = (contact.name || "").replace(/\p{Cc}+/gu, " ").trim()
  let address = formatStoredRecipient(email)
  if (name && name.toLowerCase() !== email.toLowerCase()) {
    const quoted =
      /["@():[\]\\,;<>\r\n]/.test(name) || [...name].some((ch) => recipientSeparators.has(ch))
        ? `"${name.replace(/\\/g, "\\\\").replace(/"/g, '\\"')}"`
        : name
    address = `${quoted} <${email}>`
  }
  const inserted = prefix + address + (suffix ? "" : ", ")
  return { value: inserted + suffix, caret: inserted.length }
}

export function replaceCurrentRecipient(value: string, contact: Contact): string {
  return insertSuggestedRecipient(value, contact, currentRecipientSegment(value)).value
}
