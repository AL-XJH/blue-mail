import { dehydrate, hydrate, type QueryClient, type QueryKey } from "@tanstack/react-query"

// 刷新页面时，React Query 的内存缓存会清空，于是一瞬间全是骨架屏：
// 侧栏的文件夹/标签变成灰条、邮件列表变成灰行，等接口回来才填上。
// 这里把成功过的查询存进 sessionStorage，下次启动先 hydrate 回内存，
// 页面立刻有内容，接口回来再静默替换。
//
// 只能用 sessionStorage：快照里有文件夹、标签和邮件列表（含主题与摘要），
// 都是账号数据。写进 localStorage 会跨浏览器会话长期留存，崩溃或硬关页面时
// 来不及清理，同一浏览器的下一位使用者打开 devtools 就能读到上一个账号的邮箱。
const QUERY_CACHE_KEY = "blue-mail:query-cache"
const MAX_AGE_MS = 24 * 60 * 60 * 1000

export const PENDING_REGISTRATION_KEY = "linuxdo-pending-registration"

// 邮件正文查询的 key 前缀。查询定义与持久化过滤共用这份清单，
// 避免正文查询改名或新增后绕过 sessionStorage 的明文排除。
export const MESSAGE_DETAIL_QUERY_KEY = "message"
export const MESSAGE_THREAD_QUERY_KEY = "message-thread"
const MESSAGE_BODY_QUERY_KEY_PREFIXES = new Set<string>([
  MESSAGE_DETAIL_QUERY_KEY,
  MESSAGE_THREAD_QUERY_KEY,
])

function shouldPersistQueryKey(queryKey: readonly unknown[]) {
  return (
    // 补全注册的身份由短期 Cookie 决定，旧快照不能代表本次授权。
    queryKey[0] !== PENDING_REGISTRATION_KEY &&
    !MESSAGE_BODY_QUERY_KEY_PREFIXES.has(String(queryKey[0])) &&
    // 邀请码可直接用于注册并授予指定的权限组，不能把明文随查询快照落盘。
    !(
      queryKey[0] === "admin" &&
      (queryKey[1] === "message" || queryKey[1] === "registration-invites")
    )
  )
}

type Snapshot = { at: number; state: ReturnType<typeof dehydrate> }

export function restoreQueryCache(client: QueryClient) {
  try {
    // 旧版本把快照写进 localStorage，明文跨会话残留：升级后首次启动顺手清掉。
    try {
      window.localStorage.removeItem(QUERY_CACHE_KEY)
    } catch {
      /* ignore */
    }
    const raw = window.sessionStorage.getItem(QUERY_CACHE_KEY)
    if (!raw) return
    const snapshot = JSON.parse(raw) as Snapshot
    const now = Date.now()
    if (!Number.isFinite(snapshot?.at) || snapshot.at > now || now - snapshot.at > MAX_AGE_MS) {
      window.sessionStorage.removeItem(QUERY_CACHE_KEY)
      return
    }
    // 老快照可能带有未完成的请求、旧管理页正文或含表单数据的暂停写入。
    const { queries, mutations } = snapshot.state
    const safeQueries = queries.filter(
      (query) => query.state.status === "success" && shouldPersistQueryKey(query.queryKey)
    )
    if (safeQueries.length !== queries.length || mutations.length) clearQueryCacheSnapshot()
    hydrate(client, { queries: safeQueries, mutations: [] })
  } catch {
    // 缓存坏了就当没有，别让启动挂掉
    try {
      window.sessionStorage.removeItem(QUERY_CACHE_KEY)
    } catch {
      /* ignore */
    }
  }
}

export function persistQueryCache(client: QueryClient) {
  let timer: number | undefined
  const write = () => {
    // visibilitychange、pagehide 和定时器可能连续触发，同一批变更只写一次。
    if (timer === undefined) return
    window.clearTimeout(timer)
    timer = undefined
    try {
      const state = dehydrate(client, {
        // 自定义过滤会覆盖 React Query 默认的成功状态检查。
        shouldDehydrateQuery: (query) =>
          query.state.status === "success" && shouldPersistQueryKey(query.queryKey),
        shouldDehydrateMutation: () => false,
      })
      if (!state.queries.length) return clearQueryCacheSnapshot()
      window.sessionStorage.setItem(QUERY_CACHE_KEY, JSON.stringify({ at: Date.now(), state }))
    } catch {
      // 写入失败会保留旧值，不能让刷新后的页面恢复已经删除的数据。
      clearQueryCacheSnapshot()
    }
  }
  client.getQueryCache().subscribe((event) => {
    // 订阅者挂载、选项变化和请求进度不改变快照。连续更新共用一个定时器，
    // 保留失效和删除事件，避免刷新后重新使用过期数据。
    if (timer !== undefined || !shouldPersistQueryKey(event.query.queryKey)) return
    if (event.type === "updated") {
      const action = event.action.type
      if (
        action !== "success" &&
        action !== "error" &&
        action !== "invalidate" &&
        action !== "setState"
      )
        return
    } else if (
      event.type !== "removed" &&
      !(event.type === "added" && event.query.state.status === "success")
    ) {
      return
    }
    timer = window.setTimeout(write, 800)
  })
  window.addEventListener("pagehide", write)
  document.addEventListener("visibilitychange", () => {
    if (document.visibilityState === "hidden") write()
  })
}

export function clearQueryCacheSnapshot() {
  try {
    window.sessionStorage.removeItem(QUERY_CACHE_KEY)
  } catch {
    /* ignore */
  }
}

// invalidateQueries 会复用没有数据的首次请求，而且不会重拉已离开的页面。
// 先同步取消写入前的读取，再让活跃列表重查，其他列表保持失效直到下次打开。
export function refreshAfterWrite(client: QueryClient, queryKey: QueryKey) {
  void client.cancelQueries({ queryKey })
  return client.invalidateQueries({ queryKey })
}
