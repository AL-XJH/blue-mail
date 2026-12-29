import { MAX_SEARCH_QUERY_LENGTH } from "./mail-pagination"
import { extractAddress, readerAddressInput } from "./mail-format"
import { parseRuleSizeBytes } from "./rule-size"

// 只用真实 From 地址，避免把姓名、Reply-To
// 或截断后的地址作为另一个人的搜索词。
export function senderSearchQuery(from: string) {
  const address = extractAddress(from)
  return address.length <= MAX_SEARCH_QUERY_LENGTH && readerAddressInput([address])
    ? address
    : undefined
}

// 本地列表和外部 IMAP 的 q 都经过 Go strings.TrimSpace。保持输入框和导航
// 的原文，只对请求和分页快照去掉首尾 Unicode 空白（不含 BOM）。
export function searchTerm(value: string) {
  return value.replace(/^\p{White_Space}+|\p{White_Space}+$/gu, "")
}

// 与服务端 messageSearchTokens 一样，只在双引号外按 Unicode 空白分词。
export function* searchTokens(query: string) {
  let quoted = false
  let token = ""
  for (const char of query) {
    if (char === '"') quoted = !quoted
    if (quoted || !/\p{White_Space}/u.test(char)) {
      token += char
      continue
    }
    if (token) yield token
    token = ""
  }
  if (token) yield token
}

function unquote(token: string) {
  return searchTerm(token.replaceAll('"', ""))
}

// 字段名必须裸写，值可带引号。排除条件也会因标志变化而增减匹配行。
export function mailSearchFlags(query: string) {
  const flags = { read: false, starred: false }
  for (const token of searchTokens(query)) {
    if (!/^-?is:/i.test(token)) continue
    const value = unquote(token.slice(token.indexOf(":") + 1)).toLowerCase()
    if (value === "read" || value === "unread") flags.read = true
    if (value === "starred" || value === "unstarred") flags.starred = true
    if (flags.read && flags.starred) break
  }
  return flags
}

function escapeLiteral(term: string) {
  return term.replace(/[.*+?^$()|{}[\]\\]/g, "\\$&")
}

// 正文查找框始终按连续的字面量匹配，不解释字段或引号。
export function mailSearchPattern(query: string) {
  const term = searchTerm(query)
  return term ? new RegExp(escapeLiteral(term), "giu") : undefined
}

export const mailSizeFields = [
  "larger",
  "smaller",
  "attachment-larger",
  "attachment-smaller",
] as const

// 大小与邮件规则共用 1024 进制和 int64 边界，但搜索词里的 BOM 不是空白。
export function mailSearchSizeBytes(value: string) {
  return value.includes("\uFEFF") ? null : parseRuleSizeBytes(value)
}

// webmailSearchFilter 会把无效条件（含前导减号）当作普通搜索词。
// 仅对有效的元数据条件跳过高亮和正文查找，不改写传给服务端的查询。
export function metadataFilter(field: string, value: string) {
  switch (field) {
    case "is":
      return /^(?:read|unread|starred|unstarred|unlabeled)$/i.test(value)
    case "has":
      return /^(?:attachment|label|reply-to|inline-image|file|calendar|contact|eml)$/i.test(value)
    case "on":
      if (/^(?:today|yesterday)$/i.test(value)) return true
      if (value.startsWith("0000")) return false
      if (/^\d{4}(?:-(?:0[1-9]|1[0-2]))?$/.test(value)) return true
      return calendarDate(value)
    case "after":
    case "before":
      return calendarDate(value)
    case "newer_than":
    case "older_than": {
      if (!/^\d+[hdwmy]$/i.test(value)) return false
      const amount = Number(value.slice(0, -1))
      if (!amount) return false
      // Go 的 messageAgeCutoff 不接受回溯到公元 1 年之前的条件。
      const now = new Date()
      const unit = value.slice(-1).toLowerCase()
      if (unit === "m" || unit === "y") {
        const months = (now.getUTCFullYear() - 1) * 12 + now.getUTCMonth()
        return amount * (unit === "y" ? 12 : 1) <= months
      }
      const hours = amount * (unit === "w" ? 168 : unit === "d" ? 24 : 1)
      return hours * 3600000 <= now.getTime() - Date.parse("0001-01-01T00:00:00Z")
    }
    case "larger":
    case "smaller":
    case "attachment-larger":
    case "attachment-smaller":
      return mailSearchSizeBytes(value) !== null
    case "message-id": {
      const id = value.startsWith("<") && value.endsWith(">") ? value.slice(1, -1) : value
      return !/[<>,;\p{White_Space}\p{Cc}]/u.test(id) && /^[^@]+@[^@]+$/.test(id)
    }
    case "mime": {
      const [major, sub, extra] = value.split("/")
      const token = /^[a-zA-Z0-9!#$%&'+.^_`|~-]+$/
      return extra === undefined && !!sub && token.test(major) && (sub === "*" || token.test(sub))
    }
    case "filetype": {
      const ext = value.replace(/^\./, "")
      return (
        new TextEncoder().encode(ext).length < 200 &&
        ext.split(".").every((part) => /^[\p{L}\p{Nd}_+-]+$/u.test(part))
      )
    }
    default:
      return ["in", "label", "reply-to", "to", "cc", "bcc", "attachment", "filename"].includes(
        field
      )
  }
}

export function calendarDate(value: string) {
  if (!/^\d{4}-\d\d-\d\d$/.test(value)) return false
  const date = new Date(value)
  return Number.isFinite(date.getTime()) && date.toISOString().slice(0, 10) === value
}

function listTerms(query: string) {
  const terms = {
    showSize: false,
    plain: [] as string[],
    sender: [] as string[],
    to: [] as string[],
    cc: [] as string[],
    bcc: [] as string[],
    subject: [] as string[],
    body: [] as string[],
  }
  for (const token of searchTokens(query)) {
    const colon = token.indexOf(":")
    if (colon > 0) {
      const excluded = token.startsWith("-")
      const field = token.slice(excluded ? 1 : 0, colon).toLowerCase()
      const value = unquote(token.slice(colon + 1))
      if (value) {
        if (!excluded) {
          if (field === "participant" || field === "to") terms.to.push(value)
          if (field === "cc" || field === "bcc") terms[field].push(value)
        }
        if (metadataFilter(field, value)) {
          if (mailSizeFields.some((name) => name === field)) terms.showSize = true
          continue
        }
        if (field === "from" || field === "participant") {
          if (!excluded) terms.sender.push(value)
          continue
        }
        if (field === "subject" || field === "body") {
          if (!excluded) terms[field].push(value)
          continue
        }
      }
    }
    // 带引号的字段名、空值、未知前缀以及普通负数仍是字面搜索。
    const literal = unquote(token)
    if (literal) terms.plain.push(literal)
  }
  return terms
}

// 每次只查找一个字面量，优先列出明确的正文短语。直连 IMAP 保留完整原文。
export function mailBodyFindTerms(query: string, structured: boolean) {
  if (!structured) return query ? [query] : []
  const { body, plain } = listTerms(query)
  return [...new Set([...body, ...plain])]
}

export function mailBodyFindTerm(query: string, structured: boolean) {
  return mailBodyFindTerms(query, structured)[0] ?? ""
}

export function mailListPatterns(query: string, structured: boolean) {
  const { sender, subject, snippet } = mailListPresentation(query, structured)
  return { sender, subject, snippet }
}

function pattern(terms: string[]) {
  if (!terms.length) return
  // 同一起点优先完整短语，避免短词遮住长词。
  const literals = [...new Set(terms)].sort((a, b) => b.length - a.length)
  return new RegExp(literals.map(escapeLiteral).join("|"), "giu")
}

// 本地 to: 与 participant: 都覆盖抄送和密送，cc: 和 bcc: 只查各自的列。
export function mailRecipientPatterns(query: string) {
  const recipients = listTerms(query)
  const common = [...recipients.plain, ...recipients.to]
  const to = pattern(common)
  return {
    to,
    cc: recipients.cc.length ? pattern([...common, ...recipients.cc]) : to,
    bcc: recipients.bcc.length ? pattern([...common, ...recipients.bcc]) : to,
  }
}

export function mailListPresentation(query: string, structured: boolean) {
  // 直连 IMAP 不支持 Webmail 字段，保留空格和引号。
  if (!structured) {
    const literal = mailSearchPattern(query)
    return { sender: literal, subject: literal, snippet: literal, showSize: false }
  }
  const { plain, sender, subject, body, showSize } = listTerms(query)
  const common = pattern(plain)
  const combine = (terms: string[]) => (terms.length ? pattern([...plain, ...terms]) : common)
  return { sender: combine(sender), subject: combine(subject), snippet: combine(body), showSize }
}

// 每个邮件页持有自己的搜索框。输入框订阅完整文本，列表只需要知道请求词和
// 是否还在输入。切换布局或打开紧凑阅读器时输入框会卸载，防抖仍由页面持有。
export function createMailSearch(initial: string) {
  let input = initial.slice(0, MAX_SEARCH_QUERY_LENGTH)
  let term = searchTerm(input)
  let request = term
  // 未确认的候选词只显示在输入框，不写导航记录，也不发给服务器。
  let composition: string | undefined
  let timer: ReturnType<typeof setTimeout> | undefined
  const listeners = new Set<() => void>()
  const notify = () => listeners.forEach((listener) => listener())
  function schedule() {
    clearTimeout(timer)
    timer = undefined
    if (composition !== undefined || term === request || !listeners.size) return
    timer = setTimeout(() => {
      timer = undefined
      request = term
      notify()
    }, 300)
  }
  return {
    subscribe(listener: () => void) {
      listeners.add(listener)
      if (listeners.size === 1) schedule()
      return () => {
        listeners.delete(listener)
        if (!listeners.size) clearTimeout(timer)
      }
    },
    setComposition(value: string) {
      composition = value.slice(0, MAX_SEARCH_QUERY_LENGTH)
      clearTimeout(timer)
      notify()
    },
    cancelComposition() {
      if (composition === undefined) return
      composition = undefined
      schedule()
      notify()
    },
    setInput(value: string, immediate = false) {
      const next = value.slice(0, MAX_SEARCH_QUERY_LENGTH)
      if (composition === undefined && input === next && (!immediate || request === term)) return
      composition = undefined
      input = next
      term = searchTerm(input)
      if (immediate) request = term
      schedule()
      notify()
    },
    isComposing: () => composition !== undefined,
    getEditingInput: () => composition ?? input,
    getInput: () => input,
    getRequest: () => request,
    // undefined 与空搜索词不同，防抖期间不得操作旧列表的分页、勾选或整箱计数。
    getListInput: () => (composition === undefined && term === request ? term : undefined),
  }
}
