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
export function textPreviewMatches(text: string, query: string) {
  if (!query || query.length > text.length) return new Uint32Array()
  const literal = query.replace(/[.*+?^${}()|[\]\\]/g, "\\$&")
  const pattern = new RegExp(literal, "giu")
  if (!pattern.test(text)) return new Uint32Array()
  const offsets = new Uint32Array(Math.floor(text.length / query.length))
  let count = 0
  do {
    offsets[count++] = pattern.lastIndex - query.length
  } while (pattern.test(text))
  return offsets.subarray(0, count)
}
