import { useQuery, type UseQueryOptions } from "@tanstack/react-query"
import { api } from "@/lib/api"
import type { User, UserPreferences } from "@/lib/api"
import { useAuthSession } from "@/lib/auth-session"
import { ApiError } from "@/lib/ui-errors"

type MeResponse = { user: User; preferences?: UserPreferences }

// 本次 SPA 加载开始的时间。localStorage 水合的 ["me"] 一定早于它，只可能是
// 上一个会话留下的；本轮 refetch 回来的数据一定晚于它。
// 不能用 query.isFetchedAfterMount 判这个：那是按 observer 算的，登录后新挂载
// 的组件（例如 ProtectedContent）即使查询早就取回数据，也会被当成「没取过」，
// me.data 变 undefined 后 me.data!.user 直接抛错 → 整页「页面加载失败」。
const pageLoadAt = Date.now()

export function useMe(
  options?: Omit<UseQueryOptions<MeResponse, Error, MeResponse, ["me"]>, "queryKey" | "queryFn">
) {
  const session = useAuthSession()
  const query = useQuery({
    queryKey: ["me"],
    queryFn: api.me,
    // 持久化缓存可能带着上一个账号的 me；每次挂载都必须向服务器校验一次，
    // 否则 AuthGuard 既不能相信缓存，也永远等不到 isFetchedAfterMount。
    refetchOnMount: "always",
    retry: (failures, error) =>
      !(error instanceof ApiError && error.status === 401) && failures < 1,
    ...options,
    enabled: !session.expired && options?.enabled,
  })
  // React Query retains successful data after a failed refetch; never expose it
  // to auth consumers after an error or a session-wide cache reset. 首屏在
  // refetch 之前也可能拿到 localStorage 水合的 ["me"]（最长 24h 前、可能是
  // 上一个账号），因此只有本页加载之后取回的数据才算数。
  const staleRestore =
    !query.isError && query.dataUpdatedAt < pageLoadAt && options?.enabled !== false
  return {
    ...query,
    data: query.isError || session.expired || staleRestore ? undefined : query.data,
    isUnauthorized: session.expired,
  }
}
