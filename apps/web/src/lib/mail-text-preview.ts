export const MAX_TEXT_PREVIEW_BYTES = 1024 * 1024

// 这些格式只显示原始文本，不解析 Markdown、执行公式或加载链接。
const textPreviewMimes = new Set([
  "text/plain",
  "text/csv",
  "text/tab-separated-values",
  "text/markdown",
  "text/x-markdown",
  "application/json",
])

export function isPlainTextAttachment(filename: string, contentType: string) {
  const mime = contentType.split(";")[0].trim().toLowerCase()
  if (mime && mime !== "application/octet-stream") return textPreviewMimes.has(mime)
  return /\.(txt|csv|tsv|md|markdown|json|log)$/i.test(filename)
}

export function decodeTextAttachment(bytes: ArrayBuffer): string | null {
  const [first, second] = new Uint8Array(bytes)
  const encoding =
    first === 0xff && second === 0xfe
      ? "utf-16le"
      : first === 0xfe && second === 0xff
        ? "utf-16be"
        : "utf-8"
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
  // 区分大小写时直接按字面量查找。查询含孤立代理码元时仍使用 Unicode
  // 正则，避免把完整字符的一半标为匹配（例如搜索框在长度上限处截断）。
  const exact = caseSensitive && !/[\uD800-\uDFFF]/u.test(query)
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
