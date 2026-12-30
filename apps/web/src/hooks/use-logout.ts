import { authApi } from "@/lib/auth-api"
import { useCallback } from "react"
import { useNavigate } from "react-router-dom"
import { useQueryClient } from "@tanstack/react-query"
import { toast } from "@/hooks/use-toast"
import { fetchMe } from "@/hooks/use-me"
import {
  authSessionGeneration,
  clearAccountCache,
  didAuthSessionExpire,
  expireAuthSession,
  useAuthSession,
} from "@/lib/auth-session"
import { ApiError, errorMessage } from "@/lib/ui-errors"
import { uiText } from "@/lib/language"

// 侧栏和个人中心各有一个退出入口，共享同一会话的在途请求。
let pendingGeneration: number | undefined

export function useLogout() {
  const qc = useQueryClient()
  const navigate = useNavigate()
  const { generation, expired } = useAuthSession()
  return useCallback(async () => {
    if (expired || generation !== authSessionGeneration() || pendingGeneration === generation)
      return
    pendingGeneration = generation
    try {
      await authApi.logout()
    } catch (error) {
      if (generation !== authSessionGeneration()) return
      // 服务端先清 Cookie 再撤销会话，即便返回 500，浏览器也可能已经退出。
      // 取消退出前发出的身份读取，只重新核验身份，不重发退出请求。
      const status = error instanceof ApiError ? error.status : 0
      if (!status || status === 401 || status === 408 || status >= 500) {
        const queryKey = ["me"]
        await qc.cancelQueries({ queryKey, exact: true })
        if (generation !== authSessionGeneration()) return
        try {
          await qc.fetchQuery({
            queryKey,
            queryFn: fetchMe,
            staleTime: 0,
            retry: false,
            networkMode: "always",
          })
        } catch {
          // 401 由请求层清理会话。其余读取失败由 AuthGuard 提供重试入口。
          if (didAuthSessionExpire(generation)) {
            toast({
              title: uiText("当前浏览器已退出，未能确认服务器已撤销会话"),
              variant: "destructive",
            })
          }
        }
        if (generation !== authSessionGeneration()) return
      }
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
  }, [qc, navigate, generation, expired])
}
