import type { APIToken } from "./api-types"

const week = 7 * 24 * 60 * 60 * 1000

export function apiTokenStatus(token: APIToken, now: number) {
  const expires = token.expiresAt ? Date.parse(token.expiresAt) : Infinity
  const expired = expires <= now
  const state = token.disabled ? "disabled" : expired ? "expired" : "active"
  const expiringSoon = state === "active" && expires <= now + week
  // 已禁用的 Token 到期后同样需要关闭启用按钮。
  const nextChangeAt =
    !Number.isFinite(expires) || expired
      ? Infinity
      : token.disabled || expiringSoon
        ? expires
        : expires - week
  return { state, expired, expiringSoon, nextChangeAt }
}
