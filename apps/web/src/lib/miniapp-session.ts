import type { QueryClient } from "@tanstack/react-query"
import { api } from "./api"
import { authSessionGeneration, startAuthSession } from "./auth-session"

// SDK 会从 sessionStorage 补齐缺失的启动参数。先读本次打开的 URL，
// 避免查询串中的新凭据被上一次已经消费的 initData 遮住。
export function readTelegramInitData(
  { hash, search }: Pick<Location, "hash" | "search">,
  fromSdk: () => string | undefined
) {
  const fragment = hash.slice(1)
  const queryStart = fragment.indexOf("?")
  for (const source of [fragment.slice(queryStart + 1), search]) {
    const value = new URLSearchParams(source).get("tgWebAppData")
    if (value?.trim()) return value.trim()
  }
  return fromSdk()?.trim() || ""
}

// 一次页面启动只允许兑换一次 initData。Strict Mode 重启 effect 可以共享在途请求，
// 但邮箱读取失败后只允许沿用同一代会话，不能用旧兑换响应恢复已失效的身份。
export function createMiniAppSession() {
  let authenticated: { initData: string; generation: number } | undefined
  let pending:
    | {
        initData: string
        generation: number
        promise: ReturnType<typeof api.miniAppSession>
      }
    | undefined

  return async (client: QueryClient, initData: string, cancelled: () => boolean) => {
    const generation = authSessionGeneration()
    const expired = () => new Error("登录会话已失效，请从机器人菜单重新打开。")
    if (authenticated?.initData === initData) {
      if (authenticated.generation !== generation) throw expired()
      return generation
    }
    if (pending && (pending.initData !== initData || pending.generation !== generation))
      throw expired()
    const exchange = (pending ??= { initData, generation, promise: api.miniAppSession(initData) })
    try {
      const session = await exchange.promise
      if (cancelled()) return
      if (session?.ok !== true || typeof session.user?.id !== "string" || !session.user.id.trim())
        throw new Error("Telegram 登录失败")
      if (
        authenticated?.initData === initData &&
        authenticated.generation === authSessionGeneration()
      )
        return authenticated.generation
      if (generation !== authSessionGeneration()) throw expired()
      startAuthSession(client)
      authenticated = { initData, generation: authSessionGeneration() }
      return authenticated.generation
    } finally {
      if (pending === exchange) pending = undefined
    }
  }
}
