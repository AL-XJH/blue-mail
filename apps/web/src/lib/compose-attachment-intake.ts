import { MAX_ATTACHMENT_COUNT, MAX_TOTAL_ATTACHMENT_BYTES } from "./mail-size"

export function composeAttachmentProblem(
  size: number,
  maxFileBytes: number,
  count: number,
  remainingBytes: number
) {
  if (maxFileBytes > 0 && size > maxFileBytes) return "file-size"
  if (count >= MAX_ATTACHMENT_COUNT) return "count"
  if (size > remainingBytes) return "total-size"
}

export function planComposeAttachments(
  current: File[],
  incoming: File[],
  maxFileBytes: number,
  totalLimitBytes = MAX_TOTAL_ATTACHMENT_BYTES
) {
  let remaining = totalLimitBytes - current.reduce((sum, file) => sum + file.size, 0)
  const files = current.slice()
  const rejected: File[] = []
  const problems = new Set<NonNullable<ReturnType<typeof composeAttachmentProblem>>>()
  for (const file of incoming) {
    const problem = composeAttachmentProblem(file.size, maxFileBytes, files.length, remaining)
    if (problem) {
      problems.add(problem)
      rejected.push(file)
    } else {
      files.push(file)
      remaining -= file.size
    }
  }
  return { files, rejected, problems }
}
