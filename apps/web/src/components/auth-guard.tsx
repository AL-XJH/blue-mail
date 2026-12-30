import { RouteLoading } from "@/components/route-startup"
import { REQUEST_TIMEOUT_MESSAGE, errorMessage } from "@/lib/ui-errors"
import React from "react"
import { Navigate, useLocation } from "react-router-dom"
import { useMe } from "@/hooks/use-me"
import { AuthError } from "@/components/auth-states"
import { REQUEST_TIMEOUT_MS } from "@/lib/api-request"

export function AuthGuard({ children }: { children: React.ReactNode }) {
  const me = useMe()
  const location = useLocation()
  // useMe 已经把本页尚未验证过的水合缓存挡成 undefined，所以 data 为空就等于
  // 「还在等这一次 /api/me」，不必再看 isFetchedAfterMount（那是按 observer 算的）。
  const waitingForMe = !me.isUnauthorized && !me.isError && !me.data
  const [waitTimedOut, setWaitTimedOut] = React.useState(false)

  React.useEffect(() => {
    if (!waitingForMe || waitTimedOut) return
    const timer = window.setTimeout(() => setWaitTimedOut(true), REQUEST_TIMEOUT_MS)
    return () => window.clearTimeout(timer)
  }, [waitingForMe, waitTimedOut])

  const retry = () => {
    setWaitTimedOut(false)
    void me.refetch()
  }

  const redirectToLogin = (
    <Navigate
      to="/login"
      replace
      state={{ from: `${location.pathname}${location.search}${location.hash}` }}
    />
  )

  // 持久化缓存里的 ["me"] 会让 isLoading=false；必须等本次挂载后的
  // /api/me 返回，否则上一个账号的邮箱/邮件会在鉴权前先渲染出来。
  if (waitingForMe && !waitTimedOut) return <RouteLoading />
  if (me.isUnauthorized) return redirectToLogin
  // 5xx、网络中断、JSON 解析失败等临时故障不能当成登出，给用户重试入口。
  if (me.isError || (waitTimedOut && !me.data))
    return (
      <AuthError
        message={me.isError ? errorMessage(me.error) : REQUEST_TIMEOUT_MESSAGE}
        onRetry={retry}
      />
    )
  if (!me.data?.user) return redirectToLogin

  // 同一账号降权后也要卸载旧页面，清除组件里保存的正文、表单与弹窗。
  return <React.Fragment key={me.generation}>{children}</React.Fragment>
}
