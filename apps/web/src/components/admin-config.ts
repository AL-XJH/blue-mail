import type { StatusTone } from "@/components/status-badge"
import { type UiText, getInitialLanguage, uiText } from "@/lib/language"
import type { PermissionInfo, PermissionLimits } from "@/lib/api"
import type { PermissionKey } from "@/lib/api-types"
import { numberFormatter } from "@/lib/utils"

export type AdminSection =
  | "overview"
  | "users"
  | "permissionGroups"
  | "domains"
  | "mailboxes"
  | "aliases"
  | "messages"
  | "sendAudit"
  | "deliveryQueue"
  | "backups"
  | "settings"
  | "domainCertificate"

export const adminSectionLabels: Record<AdminSection, string> = {
  overview: "概览",
  users: "用户",
  permissionGroups: "权限组",
  domains: "邮箱域名",
  domainCertificate: "域名证书",
  mailboxes: "邮箱账号",
  aliases: "别名转发",
  messages: "全部邮件",
  sendAudit: "发送审计",
  deliveryQueue: "投递队列",
  backups: "备份地点",
  settings: "系统设置",
}

export const adminSectionKeys = Object.keys(adminSectionLabels) as AdminSection[]

export const adminSectionPermissions: Record<AdminSection, PermissionKey[]> = {
  overview: ["admin.overview.view"],
  users: ["admin.users.view"],
  permissionGroups: ["admin.permission_groups.view"],
  domains: ["admin.domains.view", "admin.dns.view"],
  domainCertificate: ["admin.settings.view"],
  mailboxes: ["admin.mailboxes.view"],
  aliases: ["admin.aliases.view"],
  messages: ["admin.messages.view"],
  sendAudit: ["admin.messages.view"],
  deliveryQueue: ["admin.settings.view"],
  backups: [], // Additionally restricted to actual super administrators.
  settings: ["admin.settings.view", "admin.templates.view"],
}

// 后端默认配额以 apps/api/internal/app/permissions.go 的 defaultPermissionLimits()
// 为准，并通过 GET /api/admin/permission-limits/defaults 下发。这里仅作请求完成前
// 的回退展示；修改后端默认值时必须同步更新，避免权限组编辑器预填过期配额。
export const defaultPermissionLimits: PermissionLimits = {
  maxAttachmentMb: 25,
  smtpDailyLimit: 200,
  smtpMinuteLimit: 20,
  imapMinuteLimit: 200,
  pop3MinuteLimit: 150,
  maxMailboxes: 3,
  maxMailboxesPerDay: 1,
}

export function groupPermissionCatalog(catalog: PermissionInfo[]) {
  const order: string[] = []
  const grouped = new Map<string, PermissionInfo[]>()
  for (const item of catalog) {
    if (!grouped.has(item.category)) {
      grouped.set(item.category, [])
      order.push(item.category)
    }
    grouped.get(item.category)!.push(item)
  }
  return order.map((category) => ({ category, items: grouped.get(category)! }))
}

export function permissionLimitText(value: number, unit: string) {
  return value > 0
    ? `${numberFormatter(getInitialLanguage()).format(value)} ${unit}`
    : uiText("不限")
}

export const destructiveOutlineClass =
  "border-destructive/30 text-destructive hover:bg-destructive/10 hover:text-destructive"
export const clientPageSize = 50

export type PendingConfirm = {
  title: UiText
  description?: UiText
  confirmText: string
  requirePassword?: boolean
  action?: "update" | "remove"
  onConfirm: (password?: string) => void
}

export function paginateSlice<T>(items: T[], page: number) {
  const totalPages = Math.max(1, Math.ceil(items.length / clientPageSize))
  const safePage = Math.min(Math.max(1, page), totalPages)
  return {
    page: safePage,
    totalPages,
    rows: items.slice((safePage - 1) * clientPageSize, safePage * clientPageSize),
  }
}

export function dnsTone(status: string): StatusTone {
  if (status === "ok") return "success"
  if (status === "unknown") return "warning"
  if (status === "error") return "danger"
  return "muted"
}
