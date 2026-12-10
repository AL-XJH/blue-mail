import type { PermissionKey, User } from "@/lib/api-types"

export function hasPermission(user: User | undefined | null, permission: PermissionKey) {
  if (!user) return false
  if (user.role === "admin") return true
  return (user.permissions || []).includes(permission)
}

export function hasAnyPermission(user: User | undefined | null, permissions: PermissionKey[]) {
  if (!user) return false
  if (user.role === "admin") return true
  return permissions.some((permission) => (user.permissions || []).includes(permission))
}

export function hasAdminAccess(user: User | undefined | null) {
  if (!user) return false
  if (user.role === "admin") return true
  // 与后端 adminPermissionKeys() 保持一致：按 admin. 前缀动态判断，
  // 避免新增 admin 权限时前端清单未同步而误拒绝。
  return (user.permissions || []).some((permission) => permission.startsWith("admin."))
}
