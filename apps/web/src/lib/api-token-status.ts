import type { APIToken } from "./api-types"

const week = 7 * 24 * 60 * 60 * 1000

export function apiTokenStatus(token: APIToken, now: number) {
  // 与服务端鉴权一致，缺失或不可解析的到期时间不能视为永久有效。
  const expires = Date.parse(token.expiresAt ?? "")
  const expired = !Number.isFinite(expires) || expires <= now
  const state = token.revoked
    ? "revoked"
    : token.disabled
      ? "disabled"
      : expired
        ? "expired"
        : "active"
  const expiringSoon = state === "active" && expires <= now + week
  // 已禁用的 Token 到期后同样需要关闭启用按钮。
  const nextChangeAt =
    token.revoked || expired ? Infinity : token.disabled || expiringSoon ? expires : expires - week
  return { state, expired, expiringSoon, nextChangeAt }
}
