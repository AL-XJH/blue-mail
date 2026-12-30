import { getInitialLanguage, type Language } from "@/lib/language"
import { type ClassValue, clsx } from "clsx"
import { twMerge } from "tailwind-merge"

export function cn(...inputs: ClassValue[]) {
  return twMerge(clsx(inputs))
}

// 部分输入法在确认候选时已清除 isComposing，但仍会发送 229。
export function isComposing(event: KeyboardEvent) {
  return event.isComposing || event.keyCode === 229
}

// 固定格式各自按语言惰性缓存。翻页时不必为每一行重新创建和序列化选项。
function dateFormat(options: Intl.DateTimeFormatOptions) {
  const formatters = new Map<Language, Intl.DateTimeFormat>()
  return (date: Date, language: Language) => {
    let formatter = formatters.get(language)
    if (!formatter) {
      formatter = new Intl.DateTimeFormat(language, options)
      formatters.set(language, formatter)
    }
    return formatter.format(date)
  }
}

const monthDay = { month: "2-digit", day: "2-digit" } as const
const yearMonthDay = { year: "numeric", ...monthDay } as const
const hourMinute = { hour: "2-digit", minute: "2-digit" } as const
const listTime = dateFormat({ ...hourMinute, hour12: false })
const listDay = dateFormat(monthDay)
const listFullDate = dateFormat(yearMonthDay)
const shortDateTime = dateFormat({ ...monthDay, ...hourMinute })
const dateTime = dateFormat({ ...yearMonthDay, ...hourMinute })
const dateTimeFull = dateFormat({
  ...yearMonthDay,
  ...hourMinute,
  second: "2-digit",
  hourCycle: "h23",
})

const numberFormatters = new Map<string, Intl.NumberFormat>()

export function numberFormatter(language: Language, options: Intl.NumberFormatOptions = {}) {
  const key = `${language}|${JSON.stringify(options)}`
  let formatter = numberFormatters.get(key)
  if (!formatter) {
    formatter = new Intl.NumberFormat(language, options)
    numberFormatters.set(key, formatter)
  }
  return formatter
}

export function formatDate(value: string, language: Language = getInitialLanguage()) {
  const date = new Date(value)
  if (Number.isNaN(date.getTime())) return ""
  return shortDateTime(date, language)
}

function sameLocalDay(a: Date, b: Date) {
  return (
    a.getFullYear() === b.getFullYear() &&
    a.getMonth() === b.getMonth() &&
    a.getDate() === b.getDate()
  )
}

export function formatListDate(value: string, language: Language = getInitialLanguage()) {
  const date = new Date(value)
  if (Number.isNaN(date.getTime())) return ""
  const now = new Date()
  if (sameLocalDay(date, now)) return listTime(date, language)
  const sameYear = date.getFullYear() === now.getFullYear()
  // 按本地日历回退，跨年与夏令时切换时也能识别昨天。
  now.setDate(now.getDate() - 1)
  if (sameLocalDay(date, now)) return language === "en" ? "Yesterday" : "昨天"
  return sameYear ? listDay(date, language) : listFullDate(date, language)
}

export function formatDateTime(value: string, language: Language = getInitialLanguage()) {
  const date = new Date(value)
  if (Number.isNaN(date.getTime())) return ""
  return dateTime(date, language)
}

export function formatDateTimeFull(value: string, language: Language = getInitialLanguage()) {
  const date = new Date(value)
  if (Number.isNaN(date.getTime())) return ""
  return dateTimeFull(date, language)
}

export function formatBytes(bytes: number) {
  if (!bytes) return "0 B"
  const units = ["B", "KB", "MB", "GB"]
  let size = bytes
  let idx = 0
  while (size >= 1024 && idx < units.length - 1) {
    size /= 1024
    idx++
  }
  const formatter = numberFormatter(getInitialLanguage(), {
    minimumFractionDigits: idx === 0 ? 0 : 1,
    maximumFractionDigits: idx === 0 ? 0 : 1,
  })
  return `${formatter.format(size)} ${units[idx]}`
}

const charsetAliases: Record<string, string> = {
  gb2312: "gbk",
  cp936: "gbk",
  cp932: "shift_jis",
  cp950: "big5",
  cp65001: "utf-8",
  "x-gbk": "gbk",
  "euc-cn": "gbk",
  "shift-jis": "shift_jis",
  sjis: "shift_jis",
  "windows-31j": "shift_jis",
  "ks_c_5601-1987": "euc-kr",
  ksc5601: "euc-kr",
  "windows-949": "euc-kr",
  "iso-8859-1": "windows-1252",
}

// 仅以浏览器认可的标准编码名复用解码器，不保留来自邮件的任意标签、原文或结果。
const headerDecoders = new Map<string, TextDecoder>()

function decodeHeaderBytes(charset: string, decoded: string) {
  let decoder = headerDecoders.get(charset)
  if (!decoder) {
    decoder = new TextDecoder(charset, { fatal: true })
    headerDecoders.set(decoder.encoding, decoder)
  }
  const bytes = new Uint8Array(decoded.length)
  for (let i = 0; i < decoded.length; i++) bytes[i] = decoded.charCodeAt(i)
  // 每个编码词独立解码，不在相邻词或不同邮件间续接多字节字符。
  return decoder.decode(bytes)
}

/**
 * Normalize charset aliases to canonical names supported by the browser's TextDecoder.
 * Only contains aliases that differ from their canonical name — standard names like
 * "gb18030", "big5", "euc-kr" are passed through directly to TextDecoder.
 */
function normalizeCharset(charset: string): string {
  // 带语言标识的编码词形如 UTF-8*zh，TextDecoder 只接受字符集部分。
  const c = charset.split("*", 1)[0].toLowerCase().trim()
  if (Object.hasOwn(charsetAliases, c)) return charsetAliases[c]
  if (/^cp\d+$/.test(c)) return "windows-" + c.slice(2)
  return c
}

/**
 * Decode RFC 2047 encoded words in mail headers (e.g. =?UTF-8?B?5byA5ZSu?=).
 * Handles Base64 (B) and Quoted-Printable (Q) encoding.
 * Supports non-UTF-8 charsets (e.g. GBK, GB2312, Shift_JIS) via charset alias normalization.
 * Per RFC 2047 §6.2, linear whitespace between adjacent encoded words is stripped.
 * Returns the original string unchanged if no encoded words are found or on error.
 */
export function decodeMimeHeader(value: string): string {
  if (!value || !value.includes("=?")) return value
  let result = ""
  let cursor = 0
  for (const match of value.matchAll(/=\?([^?\s]+)\?([bBqQ])\?([^?]+)\?=/g)) {
    const [word, charset, encoding, encoded] = match
    let text: string
    try {
      let decoded: string
      if (encoding.toLowerCase() === "b") {
        const sanitized = encoded.replace(/\s+/g, "")
        decoded = atob(sanitized + "=".repeat((4 - (sanitized.length % 4)) % 4))
      } else {
        if (/=(?![0-9a-f]{2})|[^\x20-\x7e]/i.test(encoded)) continue
        decoded = encoded
          .replace(/_/g, " ")
          .replace(/=([0-9a-f]{2})/gi, (_, hex) => String.fromCharCode(parseInt(hex, 16)))
      }
      const normalized = normalizeCharset(charset)
      if (normalized === "hz-gb-2312") continue
      text = decodeHeaderBytes(normalized, decoded)
    } catch {
      // 保留原始编码词与两侧的分隔符，继续尝试后面的合法部分。
      continue
    }
    // 仅在相邻的两个编码词都成功解码时忽略折行空白。
    const gap = value.slice(cursor, match.index)
    if (cursor === 0 || !/^[ \t\r\n]*$/.test(gap)) result += gap
    result += text
    cursor = match.index + word.length
  }
  return result + value.slice(cursor)
}

interface LabelColorStyle {
  /** CSS background-color value (HSL string) */
  backgroundColor: string
  /** CSS color value for text — always high contrast against the background */
  color: string
}

/**
 * 按标签创建顺序分配颜色。取 NIPPON COLORS 里低饱和、区分度足够的一组；
 * 与后端 labelPalette 保持同一顺序，服务端返回后不会跳色。
 */
const LABEL_PALETTE = [
  "#8E354A", // 蘇芳
  "#CA7A2C", // 琥珀
  "#42602D", // 松葉
  "#0D5661", // 藍
  "#66327C", // 菫
  "#B5495B", // 苺
  "#BA9132", // 黄橡
  "#1B813E", // 常磐
  "#33A6B8", // 浅葱
  "#C1328E", // 牡丹
  "#6C6A2D", // 鶯
  "#8B81C3", // 藤
] as const

export function labelColorForIndex(index: number): string {
  const normalized = Math.abs(Math.trunc(index))
  return LABEL_PALETTE[normalized % LABEL_PALETTE.length]
}

export function generateLabelColor(name: string): LabelColorStyle {
  // FNV-1a with 32-bit offset basis and prime
  let h = 0x811c9dc5
  for (let i = 0; i < name.length; i++) {
    h ^= name.charCodeAt(i) + i * 0x01000193 // position-dependent seed
    h = Math.imul(h, 0x01000193)
    h ^= h >>> 16
  }
  const color = LABEL_PALETTE[(h >>> 0) % LABEL_PALETTE.length]
  return { backgroundColor: color, color: "#ffffff" }
}
