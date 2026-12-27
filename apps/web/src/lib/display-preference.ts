import { useSyncExternalStore } from "react"

// 每种偏好共享一份快照，避免每行邮件都读存储、注册窗口事件。写入被拒时，
// 内存值跨路由保留；其它标签页显式更新该偏好时再以存储为准。
export function createDisplayPreference<T extends boolean | string>(
  key: string,
  eventName: string,
  parse: (raw: string | null) => T
) {
  const listeners = new Set<() => void>()
  let value: T | undefined
  let unsaved = false

  function read() {
    try {
      return parse(window.localStorage.getItem(key))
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
    unsaved = false
    notify(read())
  }

  function onChange(event: Event) {
    const detail: unknown = (event as CustomEvent).detail
    if (typeof detail === "boolean" || typeof detail === "string") notify(parse(String(detail)))
  }

  function subscribe(listener: () => void) {
    listeners.add(listener)
    if (listeners.size === 1) {
      window.addEventListener("storage", onStorage)
      window.addEventListener(eventName, onChange)
      // 无订阅者时可能错过跨标签页更新，挂载后 useSyncExternalStore 会重新核对。
      if (!unsaved) value = read()
    }
    return () => {
      listeners.delete(listener)
      if (!listeners.size) {
        window.removeEventListener("storage", onStorage)
        window.removeEventListener(eventName, onChange)
      }
    }
  }

  function set(next: T) {
    try {
      window.localStorage.setItem(key, String(next))
      unsaved = false
    } catch {
      unsaved = true
    }
    notify(next)
    window.dispatchEvent(new CustomEvent(eventName, { detail: next }))
  }

  const snapshot = () => (value ??= read())
  function useValue() {
    return useSyncExternalStore(subscribe, snapshot, () => parse(null))
  }
  return { useValue, set }
}
