import * as React from "react"
import { Wifi, WifiOff } from "lucide-react"
import { PwaInstall } from "./pwa-install"

function observeResume(refresh: () => void) {
  function onVisibilityChange() {
    if (!document.hidden) refresh()
  }
  document.addEventListener("visibilitychange", onVisibilityChange)
  window.addEventListener("pageshow", refresh)
  return () => {
    document.removeEventListener("visibilitychange", onVisibilityChange)
    window.removeEventListener("pageshow", refresh)
  }
}

function useOfflineShell(enabled: boolean) {
  React.useEffect(() => {
    if (!enabled || !("serviceWorker" in window.navigator)) return
    let stopped = false
    let pending = false
    let retry = false
    let worker: ServiceWorker | null = null

    function stop() {
      stopped = true
      worker?.removeEventListener("statechange", checkInstall)
      window.removeEventListener("online", register)
      stopObserving()
    }
    function failed() {
      worker?.removeEventListener("statechange", checkInstall)
      worker = null
      pending = false
      // 注册或预缓存尚未结束时收到的重连事件只补一次，避免失败后自行循环。
      if (retry) void register()
    }
    function checkInstall() {
      if (!worker || worker.state === "installing" || worker.state === "parsed") return
      if (worker.state === "redundant") failed()
      else stop()
    }
    async function register() {
      if (stopped || !window.navigator.onLine) return
      if (pending) {
        retry = true
        // 页面冻结期间可能错过 statechange，恢复时以当前安装状态为准。
        checkInstall()
        return
      }
      pending = true
      retry = false
      try {
        const registration = await window.navigator.serviceWorker.register("/service-worker.js", {
          updateViaCache: "none",
        })
        if (stopped) return
        // register() 可在 install 的 waitUntil 结束前返回，预缓存失败会变为 redundant。
        worker = registration.installing
        if (worker) {
          worker.addEventListener("statechange", checkInstall)
          checkInstall()
        } else if (registration.active || registration.waiting) stop()
        else failed()
      } catch {
        // 隐私模式可能禁用存储。页面仍可使用，下次联网时可重试。
        failed()
      }
    }
    // StrictMode 首次 effect 清理后再启动，避免重复注册。
    queueMicrotask(register)
    window.addEventListener("online", register)
    const stopObserving = observeResume(register)
    return stop
  }, [enabled])
}

function useConnection() {
  const [connection, setConnection] = React.useState<"online" | "offline" | "restored">(
    window.navigator.onLine ? "online" : "offline"
  )
  React.useEffect(() => {
    function update() {
      const online = window.navigator.onLine
      setConnection((previous) =>
        !online ? "offline" : previous === "offline" ? "restored" : previous
      )
    }
    update()
    window.addEventListener("offline", update)
    window.addEventListener("online", update)
    const stopObserving = observeResume(update)
    return () => {
      window.removeEventListener("offline", update)
      window.removeEventListener("online", update)
      stopObserving()
    }
  }, [])
  React.useEffect(() => {
    if (connection !== "restored") return
    const timer = window.setTimeout(() => setConnection("online"), 3000)
    return () => window.clearTimeout(timer)
  }, [connection])
  return connection
}

export function PwaStatus({ production, managed = false }: { production: boolean; managed?: boolean }) {
  const enabled = production && window.isSecureContext
  useOfflineShell(enabled && !managed)
  const connection = useConnection()
  const offline = connection === "offline"
  const Icon = offline ? WifiOff : Wifi
  return (
    <>
      {enabled && (
        <>
          {!managed && (
            <>
              <link rel="manifest" href="/manifest.webmanifest" />
              <link rel="apple-touch-icon" href="/pwa-192.png" />
              <meta name="theme-color" content="#176af9" />
            </>
          )}
          <PwaInstall online={!offline} />
        </>
      )}
      <div
        role="status"
        aria-atomic="true"
        className="pointer-events-none fixed inset-x-2 top-[max(0.5rem,env(safe-area-inset-top))] z-[60] flex justify-center"
      >
        {connection !== "online" && (
          <span className="flex items-center gap-2 rounded-md border bg-card px-3 py-2 text-xs font-medium text-foreground shadow-[var(--overlay-shadow)]">
            <Icon
              aria-hidden="true"
              className={offline ? "size-4 text-warning-strong" : "size-4 text-success-strong"}
            />
            {offline ? "已离线，收发邮件需要网络连接" : "网络已恢复"}
          </span>
        )}
      </div>
    </>
  )
}
