import { useCallback } from "react"
import { useNavigate } from "react-router-dom"
import { useQueryClient } from "@tanstack/react-query"
import { toast } from "@/hooks/use-toast"
import { api } from "@/lib/api"
import { authSessionGeneration, clearAccountCache, expireAuthSession } from "@/lib/auth-session"
import { errorMessage } from "@/lib/ui-errors"
import { uiText } from "@/lib/language"

// 侧栏和个人中心各有一个退出入口，共享同一会话的在途请求。
let pendingGeneration: number | undefined

export function useLogout() {
  const qc = useQueryClient()
  const navigate = useNavigate()
  return useCallback(async () => {
    const generation = authSessionGeneration()
    if (pendingGeneration === generation) return
    pendingGeneration = generation
    try {
      await api.logout()
    } catch (error) {
      if (generation !== authSessionGeneration()) return
      // 服务端负责删除会话并让 cookie 失效。请求失败时若只清本地状态，
      // 刷新页面后会凭仍然有效的 cookie 恢复登录，必须让用户知道退出未完成。
      toast({
        title: uiText("退出失败"),
        description: errorMessage(error),
        variant: "destructive",
      })
      return
    } finally {
      if (pendingGeneration === generation) pendingGeneration = undefined
    }
    // 清缓存、跳转与失败提示都只能作用于发起退出时的会话。
    if (generation !== authSessionGeneration()) return
    // expireAuthSession 内部已清持久化快照，这里不要再重复清理。
    expireAuthSession(generation, () => clearAccountCache(qc))
    navigate("/login", { replace: true })
  }, [qc, navigate])
}
