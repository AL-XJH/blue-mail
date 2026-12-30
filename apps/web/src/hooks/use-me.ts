import { authApi } from "@/lib/auth-api"
import {
  useQuery,
  useQueryClient,
  type QueryClient,
  type QueryFunctionContext,
  type UseQueryOptions,
} from "@tanstack/react-query"
import type { User, UserPreferences } from "@/lib/api"
import { authSessionGeneration, startAuthSession, useAuthSession } from "@/lib/auth-session"
import { clearQueryCacheSnapshot } from "@/lib/query-cache"
import { ApiError } from "@/lib/ui-errors"

type MeResponse = { user: User; preferences?: UserPreferences }

// 验证记录只驻留在内存，不能靠快照时间戳推断身份（系统时钟可能回拨）。
// 多个 observer 共用同一次验证，个人资料更新也不会丢掉已验证状态。
const verified = new WeakMap<QueryClient, { generation: number; userId: string }>()

function validIdentity(user?: User) {
  return (
    typeof user?.id === "string" &&
    !!user.id.trim() &&
    (user.role === "admin" || user.role === "user") &&
    !user.disabled &&
    Array.isArray(user.permissions) &&
    user.permissions.every((key) => typeof key === "string" && !!key.trim())
  )
}

// 角色降级或收回任一权限时，旧查询（即使 enabled 已为 false）仍可能提供受限数据。
// 比较有效权限，避免仅调整顺序或增加权限时中断正在进行的编辑。
function lostAccess(previous: User, current: User) {
  if (current.role === "admin") return false
  if (previous.role === "admin") return true
  const allowed = new Set(current.permissions ?? [])
  return (previous.permissions ?? []).some((permission) => !allowed.has(permission))
}

export async function fetchMe(context: QueryFunctionContext) {
  const { client } = context
  const generation = authSessionGeneration()
  const previous = client.getQueryData<MeResponse>(["me"])
  const data = await authApi.me(context.signal)
  context.signal.throwIfAborted()
  if (generation !== authSessionGeneration()) throw new ApiError(401, "unauthorized")
  if (!validIdentity(data?.user)) throw new ApiError(0, "响应内容格式错误")
  if (
    previous?.user?.id &&
    (!validIdentity(previous.user) ||
      previous.user.id !== data.user.id ||
      lostAccess(previous.user, data.user))
  ) {
    // 换号和降权都要丢弃旧快照，并隔离仍在途的响应。
    startAuthSession(client, "me")
  } else if (!previous?.user?.id) {
    // 没有旧身份时只清理未使用的快照，保留注册页正在加载的查询。
    client.removeQueries({
      type: "inactive",
      predicate: ({ queryKey }) =>
        queryKey.length !== 1 || (queryKey[0] !== "me" && queryKey[0] !== "public-settings"),
    })
    clearQueryCacheSnapshot()
  } else if (
    !verified.has(client) &&
    client.getQueriesData({ queryKey: ["admin", "message"] }).length
  ) {
    // 旧版本管理页正文使用了未排除持久化的键，避免水合后再次写回。
    client.removeQueries({ queryKey: ["admin", "message"] })
    clearQueryCacheSnapshot()
  }
  verified.set(client, { generation: authSessionGeneration(), userId: data.user.id })
  return data
}

// 各表单可以并行保存。只合并本次写入的字段，不能让迟到的完整快照覆盖其它操作。
export function patchMe(
  client: QueryClient,
  userId: string,
  patch: {
    user?: Partial<Pick<User, "displayName" | "twoFactorEnabled" | "avatarUrl">>
    preferences?: UserPreferences
  }
) {
  const filters = { queryKey: ["me"], exact: true }
  const state = client.getQueryState<MeResponse>(filters.queryKey)
  // setQueryData 会把失败的身份验证改回成功，迟到的资料回执不能放行旧权限。
  if (state?.status !== "success" || state.data?.user?.id !== userId) return
  // 局部写入不延长权限缓存的有效期，保留已有的身份刷新意图。
  const refreshing = state.fetchStatus !== "idle"
  if (refreshing) void client.cancelQueries(filters)
  client.setQueryData<MeResponse>(
    filters.queryKey,
    (current) => {
      if (current?.user.id !== userId) return undefined
      return {
        ...current,
        user: patch.user ? { ...current.user, ...patch.user } : current.user,
        preferences: patch.preferences ?? current.preferences,
      }
    },
    { updatedAt: state.dataUpdatedAt }
  )
  if (refreshing || state.isInvalidated) void client.invalidateQueries(filters)
}

export function useMe(
  options?: Omit<UseQueryOptions<MeResponse, Error, MeResponse, ["me"]>, "queryKey" | "queryFn">
) {
  const client = useQueryClient()
  const session = useAuthSession()
  const isVerified = (data: MeResponse | undefined) => {
    const identity = verified.get(client)
    return identity?.generation === session.generation && identity.userId === data?.user?.id
  }
  const query = useQuery({
    queryKey: ["me"],
    queryFn: fetchMe,
    refetchOnMount: (query) => (isVerified(query.state.data) ? true : "always"),
    retry: (failures, error) =>
      !(error instanceof ApiError && error.status === 401) && failures < 1,
    ...options,
    enabled: !session.expired && options?.enabled !== false,
  })
  // 展开 query 会订阅全部属性，包括调用方不使用的请求进度。
  return {
    get data() {
      if (query.isError || session.expired) return undefined
      if (isVerified(query.data)) return query.data
      // 水合数据可能与首次验证的响应完全相同，结构共享会保留 data 引用。
      // 等待验证时也追踪首次请求完成状态，确保相同数据可以放行。
      void query.isFetchedAfterMount
      return undefined
    },
    get error() {
      return query.error
    },
    get isError() {
      return query.isError
    },
    get isPaused() {
      return query.isPaused
    },
    get isLoading() {
      return query.isLoading
    },
    get isFetchedAfterMount() {
      return query.isFetchedAfterMount
    },
    refetch: query.refetch,
    generation: session.generation,
    isUnauthorized: session.expired,
  }
}
