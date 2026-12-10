import type { BackupDestination } from "@/lib/api"
import { uiText } from "@/lib/language"

// 与 API 的密码归档收件人前缀保持一致，避免前后端各自硬编码后发生漂移。
const PASSWORD_RECIPIENT_PREFIX = "password:"

export function backupDestinationReady(destination: BackupDestination): boolean {
  return !destination.disabled && (destination.type !== "drive" || destination.credentialsSet)
}

export function backupRecipientUsesPassword(recipient?: string): boolean {
  return !!recipient?.startsWith(PASSWORD_RECIPIENT_PREFIX)
}

export function backupRecipientMode(recipient?: string): "password" | "key" | "unknown" {
  if (!recipient) return "unknown"
  return backupRecipientUsesPassword(recipient) ? "password" : "key"
}

// 备份相关请求的幂等随机串，避免各组件各自复制同一段生成逻辑后发生漂移。
export function newBackupRequestId(): string {
  const nonce = crypto.getRandomValues(new Uint8Array(16))
  return Array.from(nonce, (b) => b.toString(16).padStart(2, "0")).join("")
}

type BackupCapabilityState = {
  onlineBackupAvailable: boolean
  recipient?: string
  reason?: string
}

// 后端只回稳定原因码，这里统一翻成人话，避免每个按钮各写一套。
export function backupCapabilityText(reason?: string): string {
  if (reason === "database_unsupported") return uiText("当前数据库类型不支持在线备份")
  if (reason === "workspace_unavailable")
    return uiText("私有备份工作区不可用，请联系管理员检查配置")
  if (reason === "configuration_required")
    return uiText("请先设置备份密码，并确认服务器的私有工作区和归档目录可用")
  return uiText("在线备份暂不可用，请检查服务器配置")
}

// 备份按钮/计划开关为何不可用；返回空串表示可用。灰按钮旁边至少要有原因。
export function backupUnavailableText(
  destination: BackupDestination,
  capabilities?: BackupCapabilityState
): string {
  if (!backupDestinationReady(destination))
    return uiText("备份地点尚未就绪，请先完成授权或启用地点")
  if (!capabilities) return uiText("正在检查备份配置…")
  if (!capabilities.onlineBackupAvailable) return backupCapabilityText(capabilities.reason)
  if (!backupRecipientUsesPassword(capabilities.recipient))
    return uiText("请先在备份加密设置中设置备份密码")
  return ""
}
