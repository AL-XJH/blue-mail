import type { BackupUploadJob } from "./api-types"
import { ApiError } from "./ui-errors"

type ExpectedJob =
  | { kind: "snapshot"; destinationIds: string[]; recipient: string }
  | { kind: "upload"; destinationIds: string[]; artifactId: string }
  | { kind: "discover"; destinationIds: string[]; sourceFolderId?: string }
  | {
      kind: "restore"
      destinationIds: string[]
      sourceJobId: string
      discoveryEntryId?: string
      sha256: string
    }

// 幂等重放可能返回已结束的任务。先核对来源和地点，再让调用方释放请求编号。
export function readBackupJob(job: BackupUploadJob, expected?: ExpectedJob | string) {
  const invalid = () => new ApiError(0, "响应内容格式错误")
  if (
    typeof job?.id !== "string" ||
    !/^bkj_[a-f0-9]{32}$/.test(job.id) ||
    !["queued", "running", "succeeded", "partial", "failed", "interrupted", "cancelled"].includes(
      job.status
    ) ||
    !job.kind ||
    !["snapshot", "upload", "restore", "discover"].includes(job.kind) ||
    !job.artifact ||
    typeof job.artifact.id !== "string" ||
    typeof job.artifact.sha256 !== "string" ||
    !Array.isArray(job.results) ||
    job.results.some(
      (result) => typeof result?.destination_id !== "string" || typeof result.state !== "string"
    ) ||
    !Array.isArray(job.locations) ||
    !job.locations.length ||
    !Array.isArray(job.destinationNames) ||
    job.destinationNames.length !== job.locations.length ||
    job.destinationNames.some((name) => typeof name !== "string") ||
    (job.kind === "restore" && typeof job.restore?.ready !== "boolean") ||
    (job.kind === "discover" && typeof job.discovery?.ready !== "boolean")
  )
    throw invalid()
  const ids = new Set<string>()
  for (const location of job.locations) {
    if (typeof location?.id !== "string" || !location.id.trim() || ids.has(location.id))
      throw invalid()
    ids.add(location.id)
  }
  if (typeof expected === "string") {
    if (job.id !== expected) throw invalid()
  } else if (expected) {
    if (
      job.kind !== expected.kind ||
      ids.size !== expected.destinationIds.length ||
      !expected.destinationIds.every((id) => ids.delete(id))
    )
      throw invalid()
    switch (expected.kind) {
      case "upload":
        if (job.artifact.id !== expected.artifactId) throw invalid()
        break
      case "snapshot":
        if (job.recipient !== expected.recipient) throw invalid()
        break
      case "discover":
        // 未指定时 Drive 返回当前地点的默认文件夹。
        if (expected.sourceFolderId && job.discovery?.sourceFolderId !== expected.sourceFolderId)
          throw invalid()
        break
      case "restore":
        if (
          job.restore?.sourceJobId !== expected.sourceJobId ||
          job.restore.destinationId !== expected.destinationIds[0] ||
          job.restore.discoveryEntryId !== expected.discoveryEntryId ||
          job.artifact.sha256.toLowerCase() !== expected.sha256.toLowerCase()
        )
          throw invalid()
    }
  }
  return job
}
