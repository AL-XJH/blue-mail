import { getInitialLanguage, type Language } from "@/lib/language"
import { type ClassValue, clsx } from "clsx"
import { twMerge } from "tailwind-merge"

export function cn(...inputs: ClassValue[]) {
  return twMerge(clsx(inputs))
}

// Intl.DateTimeFormat 的构造本身就不便宜（要加载 locale 数据）。列表里每行
// 每次渲染都 new 一个，50 行翻页/勾选时就是几千次构造。按语言+配置缓存。
const dateFormatters = new Map<string, Intl.DateTimeFormat>()
const numberFormatters = new Map<string, Intl.NumberFormat>()

function dateFormatter(language: Language, options: Intl.DateTimeFormatOptions) {
  const key = `${language}|${JSON.stringify(options)}`
  let formatter = dateFormatters.get(key)
  if (!formatter) {
    formatter = new Intl.DateTimeFormat(language, options)
    dateFormatters.set(key, formatter)
  }
  return formatter
}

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
  return dateFormatter(language, {
    month: "2-digit",
    day: "2-digit",
    hour: "2-digit",
    minute: "2-digit",
  }).format(date)
}

export function formatListDate(value: string, language: Language = getInitialLanguage()) {
  const date = new Date(value)
  if (Number.isNaN(date.getTime())) return ""
  const now = new Date()
  if (date.toDateString() === now.toDateString()) {
    return dateFormatter(language, {
      hour: "2-digit",
      minute: "2-digit",
      hour12: false,
    }).format(date)
  }
  const yesterday = new Date(now)
  yesterday.setDate(now.getDate() - 1)
  if (date.toDateString() === yesterday.toDateString()) {
    return language.toLowerCase().startsWith("zh") ? "昨天" : "Yesterday"
  }
  if (date.getFullYear() === now.getFullYear()) {
    return dateFormatter(language, { month: "2-digit", day: "2-digit" }).format(date)
  }
  return dateFormatter(language, {
    year: "numeric",
    month: "2-digit",
    day: "2-digit",
  }).format(date)
}

export function formatDateTime(value: string, language: Language = getInitialLanguage()) {
  const date = new Date(value)
  if (Number.isNaN(date.getTime())) return ""
  return dateFormatter(language, {
    year: "numeric",
    month: "2-digit",
    day: "2-digit",
    hour: "2-digit",
    minute: "2-digit",
  }).format(date)
}

export function formatDateTimeFull(value: string, language: Language = getInitialLanguage()) {
  const date = new Date(value)
  if (Number.isNaN(date.getTime())) return ""
  return dateFormatter(language, {}).format(date)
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

/**
 * Normalize charset aliases to canonical names supported by the browser's TextDecoder.
 * Only contains aliases that differ from their canonical name — standard names like
 * "gb18030", "big5", "euc-kr" are passed through directly to TextDecoder.
 */
function normalizeCharset(charset: string): string {
  const c = charset.toLowerCase().trim()
  const aliases: Record<string, string> = {
    gb2312: "gbk",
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
  const mapped = aliases[c]
  if (mapped) return mapped
  // cpXXX / cpXXX windows code pages: cp936→windows-936, cp943→windows-943, etc.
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
  // RFC 2047 §6.2: ignore whitespace between adjacent encoded words.
  const collapsed = value.replace(/(\?=)\s+(=\?)/g, "$1$2")
  return collapsed.replace(
    /=\?([^?]+)\?([bBqQ])\?([^?]*)\?=/g,
    (_match, charset, encoding, encoded) => {
      try {
        const lowerEncoding = String(encoding).toLowerCase()
        let decoded: string
        if (lowerEncoding === "b") {
          const sanitized = encoded.replace(/\s+/g, "")
          const padded = sanitized + "=".repeat((4 - (sanitized.length % 4)) % 4)
          decoded = atob(padded)
        } else {
          decoded = encoded
            .replace(/_/g, " ")
            .replace(/=([0-9a-fA-F]{2})/g, (_m: string, hex: string) =>
              String.fromCharCode(parseInt(hex, 16))
            )
        }
        const bytes = new Uint8Array(Array.from(decoded, (ch) => ch.charCodeAt(0)))
        const normalized = normalizeCharset(charset) || "utf-8"
        // HZ is a 7-bit escape encoding (~{...~}); decoding it as GBK would leak
        // the markers into the text. TextDecoder maps this label to the
        // "replacement" encoding, so treat it as unsupported and keep the raw word.
        if (normalized === "hz-gb-2312") return _match
        const decoder = new TextDecoder(normalized)
        return decoder.decode(bytes)
      } catch {
        return _match
      }
    }
  )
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
