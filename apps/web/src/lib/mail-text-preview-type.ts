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
