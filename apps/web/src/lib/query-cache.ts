import { dehydrate, hydrate, type QueryClient } from "@tanstack/react-query"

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

// 邮件正文查询的 key 前缀。查询定义与持久化过滤共用这份清单，
// 避免正文查询改名或新增后绕过 sessionStorage 的明文排除。
export const MESSAGE_DETAIL_QUERY_KEY = "message"
export const MESSAGE_THREAD_QUERY_KEY = "message-thread"
const MESSAGE_BODY_QUERY_KEY_PREFIXES = new Set<string>([
  MESSAGE_DETAIL_QUERY_KEY,
  MESSAGE_THREAD_QUERY_KEY,
])

function shouldPersistQueryKey(queryKey: readonly unknown[]) {
  return !MESSAGE_BODY_QUERY_KEY_PREFIXES.has(String(queryKey[0]))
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
    if (!snapshot?.at || Date.now() - snapshot.at > MAX_AGE_MS) {
      window.sessionStorage.removeItem(QUERY_CACHE_KEY)
      return
    }
    hydrate(client, snapshot.state)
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
    try {
      const state = dehydrate(client, {
        // 只持久化列表/侧栏这类「首屏骨架」数据；整封正文与整个会话
        // 留在内存里，不往存储里落明文。dehydrate 默认只处理成功查询。
        shouldDehydrateQuery: (query) => shouldPersistQueryKey(query.queryKey),
      })
      window.sessionStorage.setItem(QUERY_CACHE_KEY, JSON.stringify({ at: Date.now(), state }))
    } catch {
      // 隐私模式 / 配额满：放弃持久化，功能不受影响
    }
  }
  const schedule = () => {
    window.clearTimeout(timer)
    timer = window.setTimeout(write, 800)
  }
  client.getQueryCache().subscribe(schedule)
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
