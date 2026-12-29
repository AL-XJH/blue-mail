import type { BackupMaintenanceStatus } from "./api-types"
import type { MaintenanceAttempt } from "./backup-maintenance-attempt"
import { ApiError } from "./ui-errors"

// Stable opaque ID shared with the host handoff protocol; it is not authorization.
// 跨语言协议：apps/api/internal/app/backup_maintenance.go 的
// backupMaintenanceRequestID 同样计算 sha256(actor + ":" + nonce) 并取前 16 字节转 hex，
// apps/api/internal/app/backup_maintenance_test.go 用固定摘要锁定该契约。
// 修改分隔符、编码或截断长度会静默破坏交接且没有编译期信号。
// 注意 ":" 分隔在 actor/nonce 含冒号时有歧义（actor "a:b" + nonce "c" 与
// actor "a" + nonce "b:c" 摘要相同）；新协议版本应改用结构化或长度前缀输入。
// crypto.subtle 仅在安全上下文可用；不可用时由调用方提示通用错误。
export async function backupMaintenanceRequestId(actorId: string, nonce: string) {
  const digest = await crypto.subtle.digest(
    "SHA-256",
    new TextEncoder().encode(`${actorId}:${nonce}`)
  )
  return Array.from(new Uint8Array(digest).slice(0, 16), (byte) =>
    byte.toString(16).padStart(2, "0")
  ).join("")
}

export function backupMaintenanceFinished(status?: BackupMaintenanceStatus) {
  return !!status && ["succeeded", "failed", "needsRecovery"].includes(status.state)
}

export const backupMaintenanceMilestones = [
  "准备恢复文件",
  "准备恢复数据",
  "执行恢复预检查",
  "停止邮件服务",
  "切换并校验数据",
  "启动并检查服务",
  "恢复完成",
] as const

const lastMilestone = backupMaintenanceMilestones.length - 1
const completedStep = {
  label: backupMaintenanceMilestones[lastMilestone],
  milestone: lastMilestone,
}

type MaintenanceStep = NonNullable<NonNullable<BackupMaintenanceStatus["progress"]>["step"]>

const maintenanceSteps: Record<MaintenanceStep, { label: string; milestone: number }> = {
  queued: { label: "等待执行覆盖恢复", milestone: -1 },
  "checking-source": { label: "检查已验证的备份", milestone: 0 },
  copying: { label: "复制恢复文件到维护工作区", milestone: 0 },
  "checking-copy": { label: "校验维护工作区文件", milestone: 0 },
  importing: { label: "导入恢复数据", milestone: 1 },
  preflight: { label: "执行恢复预检查", milestone: 2 },
  stopping: { label: "停止邮件服务", milestone: 3 },
  installing: { label: "替换数据库及邮件文件", milestone: 4 },
  validating: { label: "校验切换后的数据", milestone: 4 },
  committing: { label: "确认恢复数据切换", milestone: 4 },
  starting: { label: "启动邮件服务", milestone: 5 },
  "health-check": { label: "检查邮件服务健康状态", milestone: 5 },
  "rolling-back": { label: "回退尚未提交的数据切换", milestone: -1 },
  "recovering-original": { label: "恢复原有邮件服务", milestone: -1 },
  completed: completedStep,
}

const maintenancePhases: Record<BackupMaintenanceStatus["state"], string[]> = {
  queued: ["queued"],
  preparing: ["preparing", "importing"],
  maintaining: ["maintenance"],
  succeeded: ["completed"],
  failed: ["completed"],
  needsRecovery: ["completed", "interrupted"],
}

function timestamp(value: string) {
  return typeof value === "string" ? Date.parse(value) : NaN
}

// POST 回执和后续 GET 都必须属于同一次交接，才能停止轮询并允许清除记录。
export function readMaintenanceStatus(
  status: BackupMaintenanceStatus,
  attempt: MaintenanceAttempt
) {
  const invalid = () => new ApiError(0, "响应内容格式错误")
  if (
    status?.version !== 1 ||
    status.id !== attempt.statusId ||
    status.webJob !== attempt.sourceJobId ||
    status.planId !== attempt.planId ||
    typeof status.state !== "string" ||
    !Object.hasOwn(maintenancePhases, status.state) ||
    !maintenancePhases[status.state].includes(status.phase) ||
    (status.errorCode !== undefined &&
      (typeof status.errorCode !== "string" ||
        (status.errorCode !== "" && status.state !== "failed" && status.state !== "needsRecovery")))
  )
    throw invalid()
  const created = timestamp(status.createdAt)
  const updated = timestamp(status.updatedAt)
  if (!(created <= updated)) throw invalid()
  const { progress } = status
  if (progress !== undefined) {
    if (typeof progress?.step !== "string" || !Object.hasOwn(maintenanceSteps, progress.step))
      throw invalid()
    const started = timestamp(progress.startedAt)
    if (!(created <= started && started <= updated)) throw invalid()
  }
  return status
}

export function backupMaintenanceStep(status?: BackupMaintenanceStatus) {
  if (status?.state === "succeeded") return completedStep
  if (status?.state === "failed") return { label: "覆盖恢复失败", milestone: -1 }
  if (status?.state === "needsRecovery") return { label: "需要人工恢复", milestone: -1 }
  const step = status?.progress?.step
  if (step && Object.prototype.hasOwnProperty.call(maintenanceSteps, step)) {
    return maintenanceSteps[step]
  }
  switch (status?.phase) {
    case "queued":
      return maintenanceSteps.queued
    case "preparing":
      return { label: "正在准备恢复文件", milestone: -1 }
    case "importing":
      return { label: "导入恢复数据", milestone: -1 }
    case "maintenance":
      return { label: "正在执行维护恢复", milestone: -1 }
    default:
      return { label: "等待状态更新", milestone: -1 }
  }
}

export function backupMaintenanceElapsed(start: string | undefined, end: number) {
  const began = start ? Date.parse(start) : NaN
  if (!Number.isFinite(began) || !Number.isFinite(end)) return undefined
  const seconds = Math.max(0, Math.floor((end - began) / 1000))
  const hours = Math.floor(seconds / 3600)
  const minutes = Math.floor((seconds % 3600) / 60)
  return `${String(hours).padStart(2, "0")}:${String(minutes).padStart(2, "0")}:${String(seconds % 60).padStart(2, "0")}`
}
