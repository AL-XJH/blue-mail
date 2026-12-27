import type { APIToken } from "./api-types"

// 旧 Token 未存储 scopes 时等同于全部权限。编辑中的空选择不能这样处理。
export function storedTokenScopes(token: APIToken) {
  return !token.scopes?.length || token.scopes.includes("*") ? ["*"] : token.scopes
}

export function apiTokenScopesEqual(a: string[], b: string[]) {
  if (a.length !== b.length) return false
  const sortedA = [...a].sort()
  const sortedB = [...b].sort()
  return sortedA.every((scope, index) => scope === sortedB[index])
}

// 对话框打开期间集成仍会使用 Token。最后使用时间不影响用户确认的授权内容。
export function tokenSnapshotChanged(original: APIToken, items: readonly APIToken[]) {
  const current = items.find((item) => item.id === original.id)
  return (
    !current ||
    current.name !== original.name ||
    current.disabled !== original.disabled ||
    current.expiresAt !== original.expiresAt ||
    !apiTokenScopesEqual(storedTokenScopes(original), storedTokenScopes(current))
  )
}
