import { ApiError, TimeoutError, errorMessage } from "./ui-errors"
import { authSessionGeneration, expireAuthSession, handleUnauthorized } from "./auth-session"

export const REQUEST_TIMEOUT_MS = 15_000
export const MINI_APP_SESSION_PATH = "/api/telegram/miniapp/session"
export const PUBLIC_SETTINGS_PATH = "/api/public/settings"
export const MAIL_DELIVERY_TIMEOUT_MS = 60_000
export const BULK_ACTION_TIMEOUT_MS = 120_000

export async function request<T>(
  path: string,
  init: RequestInit & { timeoutMs?: number } = {}
): Promise<T> {
  const { timeoutMs, ...requestInit } = init
  const generation = authSessionGeneration()
  function checkSession() {
    // 站点配置不含账号数据，登录页的 /me 401 不应丢掉它的在途响应。
    if (
      generation !== authSessionGeneration() &&
      !path.startsWith("/api/auth/") &&
      path !== PUBLIC_SETTINGS_PATH
    ) {
      throw new ApiError(401, "unauthorized")
    }
  }
  const controller = new AbortController()
  const timeout = window.setTimeout(
    () => controller.abort(new TimeoutError()),
    timeoutMs || REQUEST_TIMEOUT_MS
  )
  const externalSignal = requestInit.signal
  const abortFromExternalSignal = () => controller.abort()
  if (externalSignal) {
    if (externalSignal.aborted) controller.abort()
    else externalSignal.addEventListener("abort", abortFromExternalSignal, { once: true })
  }
  try {
    controller.signal.throwIfAborted()
    const res = await fetch(path, {
      credentials: "include",
      ...requestInit,
      headers: {
        ...(requestInit.body instanceof FormData ? {} : { "Content-Type": "application/json" }),
        ...(requestInit.headers || {}),
      },
      signal: controller.signal,
    })
    controller.signal.throwIfAborted()
    if (!res.ok) {
      // 会话没了：把本地缓存快照也清掉，别让下次打开先画出上一个会话的邮件。
      if (
        res.status === 401 &&
        // 兑换失败只说明 initData 无效，与已有 Cookie 无关。
        path !== MINI_APP_SESSION_PATH &&
        !path.startsWith("/api/auth/") &&
        res.headers.get("X-BlueMail-Session") !== "valid"
      ) {
        expireAuthSession(generation, handleUnauthorized)
      }
      let message = `${res.status} ${res.statusText}`
      try {
        const body = await res.json()
        message = body.error || message
      } catch {
        // Keep the HTTP status when the error response is not JSON.
      }
      controller.signal.throwIfAborted()
      // 404/409 会触发本地删除或冲突回查，旧账号的失败也不能操作新账号缓存。
      // 401 可能已经在上面使当前会话失效，保留原错误。
      if (res.status !== 401) checkSession()
      // 登录限流返回整秒。代理返回的无效值或过大数值不能锁死表单。
      const retryAfter = res.status === 429 ? res.headers.get("Retry-After") : null
      const seconds = retryAfter && /^\d+$/.test(retryAfter) ? Number(retryAfter) : 0
      throw new ApiError(res.status, message, seconds > 0 && seconds <= 86400 ? seconds : undefined)
    }
    // 204 No Content / 空 body 是合法响应（大量 DELETE 接口），不能当 JSON 解析失败。
    const text = await res.text()
    controller.signal.throwIfAborted()
    let data: T
    if (text.trim() === "") {
      data = undefined as T
    } else {
      try {
        data = JSON.parse(text) as T
      } catch {
        // 2xx 却不是 JSON（如反代 SPA fallback 命中 /api/*）：不能沿用成功状态码，
        // 用 0 表示「响应格式错误」，重试逻辑据此不重试。
        throw new ApiError(0, "响应内容格式错误")
      }
    }
    checkSession()
    return data
  } catch (error) {
    // 读取响应体期间也可能被取消。第一次中止的原因决定是主动取消还是超时。
    controller.signal.throwIfAborted()
    throw error instanceof ApiError
      ? error
      : new Error(error instanceof TypeError ? "网络请求失败" : errorMessage(error), {
          cause: error,
        })
  } finally {
    window.clearTimeout(timeout)
    externalSignal?.removeEventListener("abort", abortFromExternalSignal)
  }
}

// 写信页会在成功后清草稿，分别发送还会跳过已完成的收件人。只有拿到记录才算确认。
export function requireSavedItem<T extends { id: string }>(item: T, expectedId?: string): T {
  if (typeof item?.id !== "string" || !item.id.trim() || (expectedId && item.id !== expectedId))
    throw new ApiError(0, "响应内容格式错误")
  return item
}

// 数据库会重新排序共享范围和权限组，回执中的 ID 必须逐项匹配且不能重复。
export function sameIds(actual: string[], expected: string[]) {
  if (!Array.isArray(actual) || actual.length !== expected.length) return false
  const remaining = new Set(expected)
  return actual.every((id) => remaining.delete(id))
}

// 与 Go strings.TrimSpace 一致，包括 U+0085，不剥掉 U+FEFF。
export function trimServerText(value = "") {
  return value.replace(/^\p{White_Space}+|\p{White_Space}+$/gu, "")
}
