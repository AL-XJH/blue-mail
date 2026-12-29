import { MAX_SEARCH_QUERY_LENGTH } from "./mail-pagination"
import {
  calendarDate,
  mailSearchSizeBytes,
  mailSizeFields,
  metadataFilter,
  searchTerm,
  searchTokens,
} from "./mail-search"

const textFields = [
  "from",
  "to",
  "cc",
  "bcc",
  "participant",
  "label",
  "subject",
  "body",
  "filename",
  "filetype",
] as const
export type MailSearchDraft = Record<
  (typeof textFields)[number] | (typeof mailSizeFields)[number] | "keywords" | "start" | "end",
  string
>

function shiftDay(day: string, offset: number) {
  const date = new Date(day)
  date.setUTCDate(date.getUTCDate() + offset)
  return date.toISOString().slice(0, 10)
}

// 只提取能在表单里无损表达的条件。保留排除项、重复条件、字面短语、
// 不能识别的语法和未闭合引号，让用户仍能在原始关键词中编辑它们。
export function parseMailSearchDraft(query: string): MailSearchDraft {
  const draft: MailSearchDraft = {
    keywords: "",
    from: "",
    to: "",
    cc: "",
    bcc: "",
    participant: "",
    label: "",
    subject: "",
    body: "",
    filename: "",
    filetype: "",
    larger: "",
    smaller: "",
    "attachment-larger": "",
    "attachment-smaller": "",
    start: "",
    end: "",
  }
  const remaining: string[] = []
  for (const token of searchTokens(query)) {
    const match = /^([a-z-]+):(?:"([^"]+)"|([^"\p{White_Space}]+))$/iu.exec(token)
    if (match) {
      const name = match[1].toLowerCase()
      const value = searchTerm(match[2] ?? match[3])
      const size = mailSizeFields.find((key) => key === name)
      if (size && !draft[size] && mailSearchSizeBytes(value) !== null) {
        draft[size] = value
        continue
      }
      const field = textFields.find((key) => key === name)
      if (
        field &&
        !draft[field] &&
        value &&
        (field !== "filetype" || metadataFilter(field, value))
      ) {
        draft[field] = value
        continue
      }
      if (calendarDate(value) && value >= "0001-01-01") {
        if (name === "after" && !draft.start) {
          draft.start = value
          continue
        }
        if (name === "before" && !draft.end && value > "0001-01-01") {
          draft.end = shiftDay(value, -1)
          continue
        }
        if (name === "on" && !draft.start && !draft.end) {
          draft.start = draft.end = value
          continue
        }
      }
    }
    remaining.push(token)
  }
  draft.keywords = remaining.join(" ")
  return draft
}

type MailSearchResult = { query: string } | { error: string; field: keyof MailSearchDraft }
const maxSearchSizeBytes = (1n << 63n) - 1n

function fieldToken(field: string, value: string) {
  return field + ":" + (/\p{White_Space}/u.test(value) ? '"' + value + '"' : value)
}

export function buildMailSearchQuery(draft: MailSearchDraft): MailSearchResult {
  const tokens: string[] = []
  for (const field of textFields) {
    const value = searchTerm(draft[field])
    if (!value) continue
    // q 不支持转义双引号，不能让字段值结束短语、注入其他条件或被静默改写。
    if (value.includes('"')) return { error: "字段内不能使用英文双引号，短语会自动加引号", field }
    if (field === "filetype" && !metadataFilter(field, value)) {
      return { error: "请输入文件扩展名，如 pdf 或 tar.gz", field }
    }
    tokens.push(fieldToken(field, value))
  }
  // 整封邮件只有一个字节数，两个开区间之间必须容得下整数。
  // 两个附件条件则可以分别由不同附件满足。
  let minimum = 0n
  for (const field of mailSizeFields) {
    const value = searchTerm(draft[field])
    if (!value) continue
    const bytes = mailSearchSizeBytes(value)
    if (bytes === null) {
      return { error: "请输入 0 至 2⁶³−1 字节范围内的整数，可用 B、KB、MB 或 GB", field }
    }
    if ((field === "larger" || field === "attachment-larger") && bytes === maxSearchSizeBytes) {
      return { error: "大小下限必须小于 2⁶³−1 字节", field }
    }
    if (field === "larger") minimum = bytes + 1n
    if (field === "smaller" && bytes <= minimum) {
      return { error: "该范围内没有可匹配的邮件大小，请提高上限", field }
    }
    if (field === "attachment-smaller" && bytes === 0n) {
      return { error: "附件大小上限必须大于 0", field }
    }
    tokens.push(fieldToken(field, value))
  }
  const { start, end } = draft
  for (const field of ["start", "end"] as const) {
    const date = draft[field]
    if (date && (!calendarDate(date) || date < "0001-01-01"))
      return { error: "请输入有效日期", field }
  }
  if (end && start > end) return { error: "结束日期不能早于开始日期", field: "end" }
  // UI 含首尾两天，服务端 before 是 UTC 当日零点的开区间。
  if (start && start === end) tokens.push("on:" + start)
  else {
    if (start) tokens.push("after:" + start)
    if (end === "9999-12-31") return { error: "结束日期超出可搜索范围", field: "end" }
    if (end) tokens.push("before:" + shiftDay(end, 1))
  }
  // 原始查询放在最后，未闭合的引号也不会吞掉表单条件。
  if (searchTerm(draft.keywords)) tokens.push(searchTerm(draft.keywords))
  const query = tokens.join(" ")
  if (query.length > MAX_SEARCH_QUERY_LENGTH) {
    return {
      error: "搜索条件过长，请缩短 " + (query.length - MAX_SEARCH_QUERY_LENGTH) + " 个字符",
      field: "keywords",
    }
  }
  const terms = new Set(
    [...searchTokens(query)].filter((token) => searchTerm(token.replaceAll('"', "")))
  )
  if (query && !terms.size) return { error: "请输入有效的搜索词", field: "keywords" }
  if (terms.size > 64) return { error: "最多可组合 64 个不同的搜索条件", field: "keywords" }
  return { query }
}
