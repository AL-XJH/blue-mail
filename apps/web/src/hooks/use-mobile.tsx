import * as React from "react"

// 与 Tailwind 的 md: 一致。用桌面条件的反集覆盖小数宽度和自定义浏览器字号。
const DESKTOP_QUERY = "(min-width: 48rem)"
const subscribers = new Set<() => void>()
let mediaQuery: MediaQueryList | undefined

function getMediaQuery() {
  if (!mediaQuery && typeof window !== "undefined") mediaQuery = window.matchMedia(DESKTOP_QUERY)
  return mediaQuery
}

function getSnapshot() {
  return !(getMediaQuery()?.matches ?? false)
}

function subscribe(listener: () => void) {
  subscribers.add(listener)
  const mql = getMediaQuery()
  if (subscribers.size === 1 && mql) {
    if (typeof mql.addEventListener === "function") {
      mql.addEventListener("change", notifySubscribers)
    } else {
      // Safari 13 and older expose MediaQueryList.addListener only.
      mql.addListener(notifySubscribers)
    }
  }
  return () => {
    subscribers.delete(listener)
    if (subscribers.size !== 0 || !mql) return
    if (typeof mql.removeEventListener === "function") {
      mql.removeEventListener("change", notifySubscribers)
    } else {
      mql.removeListener(notifySubscribers)
    }
  }
}

function notifySubscribers() {
  subscribers.forEach((listener) => listener())
}

export function useIsMobile() {
  return React.useSyncExternalStore(subscribe, getSnapshot, () => true)
}
