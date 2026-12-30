import { useSyncExternalStore } from "react"

// 每种偏好共享一份快照，避免每行邮件都读存储、注册窗口事件。写入被拒时，
// 内存值跨路由保留；其它标签页显式更新该偏好时再以存储为准。
export function createDisplayPreference<T extends boolean | string>(
  key: string,
  eventName: string,
  parse: (raw: string | null) => T,
  removeWhen?: T
) {
  const listeners = new Set<() => void>()
  const emitted = new WeakSet<Event>()
  let value: T | undefined
  let unsaved = false
  let lastStored: string | null | undefined
  let needsRead = true

  function read() {
    try {
      const raw = window.localStorage.getItem(key)
      // 无订阅者或页面冻结时可能漏掉 storage 事件。只有原始值确实变了，
      // 才能用其他标签页的新选择覆盖本页未写入的值（含显式删除）。
      if (unsaved && value !== undefined && (lastStored === undefined || raw === lastStored)) {
        lastStored = raw
        return value
      }
      unsaved = false
      lastStored = raw
      return parse(raw)
    } catch {
      return value ?? parse(null)
    }
  }

  function notify(next: T) {
    if (value === next) return
    value = next
    listeners.forEach((listener) => listener())
  }

  function onStorage(event: StorageEvent) {
    if (event.key !== key && event.key !== null) return
    // 同源 iframe 清空 sessionStorage 也会发出 key=null，不能覆盖本页未保存的偏好。
    let next: T
    try {
      const storage = window.localStorage
      if (event.storageArea && event.storageArea !== storage) return
      const raw = storage.getItem(key)
      // 通知可能晚于本页的点击。写入失败时已记录当时的存储值，
      // 相同的原始值不能撤销较新的本地选择。
      if (unsaved && raw === lastStored) return
      lastStored = raw
      next = parse(raw)
    } catch {
      return
    }
    unsaved = false
    notify(next)
  }

  function onChange(event: Event) {
    // set 已同步通知本实例。前面的事件监听器可能再次 set，不能回放早先的值。
    if (emitted.has(event)) return
    const detail: unknown = (event as CustomEvent).detail
    if (typeof detail === "boolean" || typeof detail === "string") notify(parse(String(detail)))
  }

  function onPageShow(event: PageTransitionEvent) {
    // 从往返缓存恢复不会重新挂载订阅者。冻结期间可能错过其它标签页的更新。
    if (event.persisted) notify(read())
  }

  function subscribe(listener: () => void) {
    listeners.add(listener)
    if (listeners.size === 1) {
      window.addEventListener("storage", onStorage)
      window.addEventListener("pageshow", onPageShow)
      window.addEventListener(eventName, onChange)
      // 补上首次渲染到订阅之间的变化。
      value = read()
    }
    return () => {
      listeners.delete(listener)
      if (!listeners.size) {
        needsRead = true
        window.removeEventListener("storage", onStorage)
        window.removeEventListener("pageshow", onPageShow)
        window.removeEventListener(eventName, onChange)
      }
    }
  }

  function set(next: T) {
    try {
      const raw = next === removeWhen ? null : String(next)
      if (raw === null) window.localStorage.removeItem(key)
      else window.localStorage.setItem(key, raw)
      lastStored = raw
      unsaved = false
    } catch {
      try {
        lastStored = window.localStorage.getItem(key)
      } catch {
        // 读写均被拒时保留上次可读的基准。
      }
      unsaved = true
    }
    notify(next)
    const event = new CustomEvent(eventName, { detail: next })
    emitted.add(event)
    window.dispatchEvent(event)
  }

  function snapshot() {
    // 没有订阅者时会错过跨标签页更新。下一批邮件在首次渲染前共享一次读取，
    // 否则即使订阅后立即纠正，已关闭的头像也可能先发出图片请求。
    if (value === undefined || needsRead) value = read()
    needsRead = false
    return value
  }
  function useValue() {
    return useSyncExternalStore(subscribe, snapshot, () => parse(null))
  }
  return { useValue, set }
}
