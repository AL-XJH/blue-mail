import { useSyncExternalStore } from "react"
import type { QueryClient } from "@tanstack/react-query"
import { clearQueryCacheSnapshot } from "./query-cache"

// Authentication must survive removal of the query that discovered the 401.
let session = { generation: 0, expired: false }
const listeners = new Set<() => void>()
const subscribe = (listener: () => void) => {
  listeners.add(listener)
  return () => listeners.delete(listener)
}
const snapshot = () => session
const notify = () => listeners.forEach((listener) => listener())

export function useAuthSession() {
  return useSyncExternalStore(subscribe, snapshot)
}

export function authSessionGeneration() {
  return session.generation
}

export function expireAuthSession(generation: number, clearInMemoryCache: () => void) {
  // A delayed response from a previous account must not expire the new session.
  if (generation !== session.generation || session.expired) return
  session = { generation: generation + 1, expired: true }
  // clearInMemoryCache 只负责丢弃内存态（QueryClient 或未授权回调），
  // 持久化快照由下面的 clearQueryCacheSnapshot() 统一清理；调用方不要自己再清一次。
  // 清缓存失败不能回滚会话状态，否则过期会话会重新被视为有效。
  try {
    clearInMemoryCache()
  } catch (error) {
    console.warn("expireAuthSession: clear in-memory cache failed", error)
  } finally {
    clearQueryCacheSnapshot()
    notify()
  }
}

export function startAuthSession(client: QueryClient) {
  // Remove both persisted and in-flight data before observing the new account.
  session = { generation: session.generation + 1, expired: false }
  // client.clear() 抛错（例如某个 observer 回调异常）不能让登录失败，
  // 持久化快照仍在下面的 finally 里清理。
  try {
    client.clear()
  } catch (error) {
    console.warn("startAuthSession: clear in-memory cache failed", error)
  } finally {
    clearQueryCacheSnapshot()
    notify()
  }
}
