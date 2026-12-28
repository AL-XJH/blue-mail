import {
  attachmentLimitProblem,
  estimatedMIMEBytes,
  MAX_ATTACHMENT_COUNT,
  MAX_TOTAL_ATTACHMENT_BYTES,
} from "./mail-size"

// 转发、草稿及权限变化都可能绕过添加文件时的检查。发送和附件区使用相同的优先级。
export function composeSizeProblem(
  files: readonly Pick<File, "size">[],
  body: { text: string; html: string },
  maxFileBytes: number,
  maxMessageBytes: number
) {
  const problem = attachmentLimitProblem(files, {
    maxCount: MAX_ATTACHMENT_COUNT,
    maxFileBytes,
    maxTotalBytes: MAX_TOTAL_ATTACHMENT_BYTES,
  })
  switch (problem) {
    case "count":
      return { kind: problem, excess: files.length - MAX_ATTACHMENT_COUNT }
    case "file-size":
      return { kind: problem, excess: files.filter((file) => file.size > maxFileBytes).length }
    case "total-size":
      return {
        kind: problem,
        excess: files.reduce((total, file) => total + file.size, 0) - MAX_TOTAL_ATTACHMENT_BYTES,
      }
  }
  const excess = estimatedMIMEBytes(files, body.text, body.html) - maxMessageBytes
  return excess > 0 ? { kind: "message-size" as const, excess } : null
}
