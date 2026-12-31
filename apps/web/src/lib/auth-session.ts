import { useLayoutEffect, useState, useSyncExternalStore } from "react"
import type { QueryClient } from "@tanstack/react-query"
import { clearQueryCacheSnapshot, PENDING_REGISTRATION_KEY } from "./query-cache"

// 凭据与一次性验证码只在用户提交时尝试。离线时也让请求层立即反馈，
// 避免退出表单后网络恢复，后台自动发送旧密码、验证码或绑定请求。
export const credentialMutationOptions = {
  networkMode: "always",
  retry: false,
  gcTime: 0,
} as const

// 登录和注册都会设置同一个会话 Cookie。匿名 /me 的 401 会清空 mutation 缓存，
// 因此单独跟踪提交状态，直到原请求结束。这里不持有表单或凭据。
let submitting = false
const submissionListeners = new Set<() => void>()
function subscribeSubmission(listener: () => void) {
  submissionListeners.add(listener)
  return () => {
    submissionListeners.delete(listener)
  }
}
const submissionSnapshot = () => submitting
function beginSubmission() {
  if (submitting) return false
  submitting = true
  submissionListeners.forEach((listener) => listener())
  return true
}
function finishSubmission() {
  submitting = false
  submissionListeners.forEach((listener) => listener())
}
// 请求结束时原表单可能已经卸载。只通知当前的认证页，不向之后打开的页面重放跳转。
const completionListeners = new Set<(path: string) => void>()
function completeSubmission(client: QueryClient, path: string) {
  startAuthSession(client)
  completionListeners.forEach((listener) => listener(path))
}
export function useAuthSubmission() {
  const [destination, setDestination] = useState("")
  useLayoutEffect(() => {
    completionListeners.add(setDestination)
    return () => {
      completionListeners.delete(setDestination)
    }
  }, [])
  const pending = useSyncExternalStore(subscribeSubmission, submissionSnapshot, submissionSnapshot)
  return { pending, beginSubmission, finishSubmission, completeSubmission, destination }
}

// Authentication must survive removal of the query that discovered the 401.
let session = { generation: 0, expired: false }
const listeners = new Set<() => void>()
let unauthorizedHandler: (() => void) | null = null
const subscribe = (listener: () => void) => {
  listeners.add(listener)
  return () => listeners.delete(listener)
}
const snapshot = () => session
const notify = () => listeners.forEach((listener) => listener())

// Keep the callback registry in the small session module so the API layer can
// report a stale session before the deferred global-effects chunk is mounted.
export function setUnauthorizedHandler(handler: (() => void) | null) {
  unauthorizedHandler = handler
}

// 通知组件按需加载，登录入口不必提前导入整套通知状态。
let clearAccountNotices: (() => void) | undefined
export function setAccountNoticeCleaner(cleaner: () => void) {
  clearAccountNotices = cleaner
}

export function handleUnauthorized() {
  unauthorizedHandler?.()
}

export function useAuthSession() {
  return useSyncExternalStore(subscribe, snapshot)
}

export function authSessionGeneration() {
  return session.generation
}

// 只识别这一次会话的失效；重新登录同样递增 generation，不能向新账号发旧通知。
export function didAuthSessionExpire(generation: number) {
  return session.expired && session.generation === generation + 1
}

export function expireAuthSession(generation: number, clearInMemoryCache: () => void) {
  // A delayed response from a previous account must not expire the new session.
  if (generation !== session.generation || session.expired) return
  session = { generation: generation + 1, expired: true }
  // clearInMemoryCache 只负责丢弃内存态（QueryClient 或无权限回调），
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

// 只保留与身份无关的站点公开设置（含在途请求）。直接 clear 会让标题组件失去
// 正在观察的查询，匿名登录遇到 /me 401 时还会重复加载域名和验证码配置。
export function clearAccountCache(client: QueryClient, keep?: "me" | "registration") {
  // 匿名登录页首次 /me 返回 401 时仍要保留第三方登录的错误提示。
  const withdrawNotices = keep !== "registration" || !!client.getQueryData(["me"])
  try {
    client.removeQueries({
      predicate: (query) => {
        const { queryKey } = query
        if (queryKey.length !== 1) return true
        if (queryKey[0] === "public-settings") return false
        if (keep === "me" && queryKey[0] === "me") return false
        // 匿名 /me 的 401 与 Linux.do 注册凭据无关，不能中断已打开的表单。
        if (keep === "registration" && queryKey[0] === PENDING_REGISTRATION_KEY)
          return !query.isActive()
        return true
      },
    })
    client.getMutationCache().clear()
  } finally {
    if (withdrawNotices) clearAccountNotices?.()
  }
}

export function startAuthSession(client: QueryClient, source: "login" | "me" = "login") {
  session = { generation: session.generation + 1, expired: false }
  // 清理账号缓存抛错（例如某个 observer 回调异常）不能让登录失败，
  // 持久化快照仍在下面的 finally 里清理。
  try {
    // /me 自身发现换号时保留正在执行的身份查询，否则清缓存会取消这次验证。
    clearAccountCache(client, source === "me" ? "me" : undefined)
  } catch (error) {
    // 旧账号数据未清干净时，不能让 /me 放行新身份。
    if (source === "me") throw error
    console.warn("startAuthSession: clear in-memory cache failed", error)
  } finally {
    clearQueryCacheSnapshot()
    notify()
  }
}
