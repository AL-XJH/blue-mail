import { REQUEST_TIMEOUT_MS } from "./api-request"
import { authSessionGeneration, expireAuthSession } from "./auth-session"
import { ApiError, TimeoutError } from "./ui-errors"

// api.clearSendQueue() 不带 mailboxId 会清空默认邮箱。确认时固定目标和会话，
// 即使等待确认期间切换邮箱，也不能把清理请求发给其他邮箱。
export function prepareQueueClear(mailboxId: string) {
  const generation = authSessionGeneration()
  return async (clearCache: () => void, request: typeof fetch = fetch) => {
    if (!mailboxId.trim()) throw new Error("请选择要清空的邮箱。")
    if (generation !== authSessionGeneration()) throw new ApiError(401, "unauthorized")
    const params = new URLSearchParams({ mailboxId })
    const controller = new AbortController()
    const timer = setTimeout(() => controller.abort(), REQUEST_TIMEOUT_MS)
    try {
      const response = await request("/api/mail/send-queue/clear?" + params, {
        method: "POST",
        credentials: "same-origin",
        redirect: "error",
        headers: { "Content-Type": "application/json" },
        signal: controller.signal,
      })
      if (!response.ok) {
        if (response.status === 401 && response.headers.get("X-BlueMail-Session") !== "valid") {
          expireAuthSession(generation, clearCache)
        }
        throw new ApiError(response.status, "failed to clear send queue")
      }
      const result = await response.json()
      if (generation !== authSessionGeneration()) throw new ApiError(401, "unauthorized")
      if (
        result?.ok !== true ||
        ![result.canceled, result.cleared, result.sending].every(
          (value) => Number.isSafeInteger(value) && value >= 0
        )
      )
        throw new Error("无法确认清空结果，请刷新发送队列。")
      return result as { canceled: number; cleared: number; sending: number }
    } catch (error) {
      if (controller.signal.aborted) throw new TimeoutError()
      throw error
    } finally {
      clearTimeout(timer)
    }
  }
}
