import { RouteLoading } from "@/components/route-startup"
import React from "react"
import { Navigate, useLocation } from "react-router-dom"
import { useMe } from "@/hooks/use-me"
import { hasAdminAccess } from "@/lib/permissions"
import { ApiError, errorMessage } from "@/lib/ui-errors"
import { AuthError } from "@/components/auth-states"

export function AdminOnly({ children }: { children: React.ReactNode }) {
  const me = useMe()
  const location = useLocation()
  // 与 AuthGuard 一致：/api/me 出错（5xx、网络）时给可重试的错误态，而不是跳登录页。
  if (
    me.isError &&
    !me.isUnauthorized &&
    !(me.error instanceof ApiError && me.error.status === 401)
  )
    return <AuthError message={errorMessage(me.error)} onRetry={() => void me.refetch()} />
  // data 为空即仍在等本次 /api/me（未登录时由外层 AuthGuard 处理）。
  if (!me.data && !me.isUnauthorized && !me.isError) return <RouteLoading />
  if (!me.data?.user)
    return (
      <Navigate
        to="/login"
        replace
        state={{ from: `${location.pathname}${location.search}${location.hash}` }}
      />
    )
  if (!hasAdminAccess(me.data.user)) return <Navigate to="/" replace />
  return <>{children}</>
}
