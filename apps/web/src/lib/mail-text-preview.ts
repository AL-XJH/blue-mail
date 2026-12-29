export { MAX_TEXT_PREVIEW_BYTES, isPlainTextAttachment } from "./mail-text-preview-type"

export const textPreviewEncodings = [
  "UTF-8",
  "GB18030",
  "Big5",
  "Shift_JIS",
  "Windows-1252",
  "UTF-16LE",
  "UTF-16BE",
] as const
export type TextPreviewEncoding = (typeof textPreviewEncodings)[number]

// 有 BOM 时优先采用实际字节序。未声明编码的文件仍严格按 UTF-8 读取，
// 不自动用单字节字符集把损坏文件或二进制数据猜成可读文本。
export function textPreviewEncoding(bytes: ArrayBuffer, contentType = ""): TextPreviewEncoding {
  const [first, second, third] = new Uint8Array(bytes)
  if (first === 0xff && second === 0xfe) return "UTF-16LE"
  if (first === 0xfe && second === 0xff) return "UTF-16BE"
  if (first === 0xef && second === 0xbb && third === 0xbf) return "UTF-8"
  // 分号可出现在带引号的文件名中，只检查独立的 charset 参数。
  let quoted = false
  let start = 0
  for (let i = 0; i <= contentType.length; i++) {
    const ch = contentType[i]
    if (quoted && ch === "\\") {
      i++
      continue
    }
    if (ch === '"') quoted = !quoted
    if (quoted || (ch !== ";" && i < contentType.length)) continue
    const part = contentType.slice(start, i)
    start = i + 1
    const match = /^charset\s*=\s*(?:"([^"]+)"|([^"\s]+))$/i.exec(part.trim())
    if (!match) continue
    const label = (match[1] || match[2]).trim().toLowerCase()
    if (["gbk", "gb2312", "cp936", "x-gbk"].includes(label)) return "GB18030"
    if (label === "shift-jis" || label === "sjis") return "Shift_JIS"
    if (label === "iso-8859-1") return "Windows-1252"
    return textPreviewEncodings.find((name) => name.toLowerCase() === label) ?? "UTF-8"
  }
  return "UTF-8"
}

export function decodeTextAttachment(
  bytes: ArrayBuffer,
  encoding = textPreviewEncoding(bytes)
): string | null {
  try {
    const text = new TextDecoder(encoding, { fatal: true }).decode(bytes)
    return text.includes("\0") ? null : text
  } catch {
    return null
  }
}

// 在原文上查找，避免先转小写导致 İ 等字符改变后续匹配的 UTF-16 偏移。
// 最坏情况 1 MiB 的单字符日志也只保留约 4 MiB 的位置索引，不创建逐项高亮节点。
export function textPreviewMatches(text: string, query: string, caseSensitive = false) {
  if (!query || query.length > text.length) return new Uint32Array()
  // 数字、中文等没有大小写的查询也可以直接按字面量查找。孤立代理码元
  // 仍使用 Unicode 正则，避免把完整字符的一半标为匹配。
  const exact = (caseSensitive || !/\p{Cased}/u.test(query)) && !/\p{Cs}/u.test(query)
  const pattern = exact
    ? null
    : new RegExp(query.replace(/[.*+?^{}$()|[\]\\]/g, "\\$&"), caseSensitive ? "gu" : "giu")
  function next(start: number) {
    if (!pattern) return text.indexOf(query, start)
    return pattern.test(text) ? pattern.lastIndex - query.length : -1
  }
  let offset = next(0)
  if (offset < 0) return new Uint32Array()
  // subarray 会保留整个底层缓冲区。先为少量结果分配，再按实际命中数增长。
  const capacity = Math.floor((text.length - offset) / query.length)
  let offsets = new Uint32Array(Math.min(64, capacity))
  let count = 0
  do {
    if (count === offsets.length) {
      const grown = new Uint32Array(Math.min(count * 2, capacity))
      grown.set(offsets)
      offsets = grown
    }
    offsets[count++] = offset
    offset = next(offset + query.length)
  } while (offset >= 0)
  return offsets.subarray(0, count)
}

// 仅为定位换行建立索引。保持 UTF-16 偏移不变，复制时从原文截取，保留缩进和制表符。
export function indexTextPreviewLines(text: string) {
  const breaks = textPreviewMatches(text.replace(/\r(?!\n)|[\u2028\u2029]/g, "\n"), "\n", true)
  return (offset: number) => {
    let low = 0
    let high = breaks.length
    while (low < high) {
      const mid = (low + high) >>> 1
      if (breaks[mid] < offset) low = mid + 1
      else high = mid
    }
    const start = low === 0 ? 0 : breaks[low - 1] + 1
    let end = breaks[low] ?? text.length
    if (text[end] === "\n" && text[end - 1] === "\r") end--
    return { number: low + 1, start, end }
  }
}
