import { onlineManager } from "@tanstack/react-query"
import { useSyncExternalStore } from "react"

function subscribe(notify: () => void) {
  function onPageShow() {
    onlineManager.setOnline(readOnline())
    notify()
  }
  window.addEventListener("online", notify)
  window.addEventListener("offline", notify)
  // 从历史缓存恢复可能错过网络切换事件。
  window.addEventListener("pageshow", onPageShow)
  return () => {
    window.removeEventListener("online", notify)
    window.removeEventListener("offline", notify)
    window.removeEventListener("pageshow", onPageShow)
  }
}

// 仅用作提示。浏览器的网络状态不能判断邮件服务是否可达。
function readOnline() {
  return window.navigator.onLine !== false
}

export function useOnline() {
  return useSyncExternalStore(subscribe, readOnline)
}

export function isMailOffline() {
  return !onlineManager.isOnline() || !readOnline()
}

function subscribeMailNetwork(notify: () => void) {
  const unsubscribeBrowser = subscribe(notify)
  const unsubscribeQuery = onlineManager.subscribe(notify)
  return () => {
    unsubscribeBrowser()
    unsubscribeQuery()
  }
}

export function useMailOffline() {
  return useSyncExternalStore(subscribeMailNetwork, isMailOffline)
}
