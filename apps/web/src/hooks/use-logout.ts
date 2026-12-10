import { useCallback } from "react"
import { useNavigate } from "react-router-dom"
import { useQueryClient } from "@tanstack/react-query"
import { toast } from "@/hooks/use-toast"
import { api } from "@/lib/api"
import { authSessionGeneration, expireAuthSession } from "@/lib/auth-session"
import { errorMessage } from "@/lib/ui-errors"
import { uiText } from "@/lib/language"

export function useLogout() {
  const qc = useQueryClient()
  const navigate = useNavigate()
  return useCallback(async () => {
    // 代际必须在 await 之前取：退出请求在途时另一个标签页可能已经建了新会话，
    // 事后读到的会是新代际，守卫放行，把刚登录账号的缓存清掉。
    const generation = authSessionGeneration()
    try {
      await api.logout()
    } catch (error) {
      // 服务端负责删除会话并让 cookie 失效。请求失败时若只清本地状态，
      // 刷新页面后会凭仍然有效的 cookie 恢复登录，必须让用户知道退出未完成。
      toast({
        title: uiText("退出失败"),
        description: errorMessage(error),
        variant: "destructive",
      })
      return
    }
    // expireAuthSession 内部已清持久化快照，这里不要再重复清理。
    expireAuthSession(generation, () => qc.clear())
    navigate("/login", { replace: true })
  }, [qc, navigate])
}
