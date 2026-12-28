import { useEffect, useSyncExternalStore } from "react"
import type { createBrowserRouter } from "react-router-dom"

export type PwaSupportProps = { router: ReturnType<typeof createBrowserRouter> }

function canInstall({ state }: PwaSupportProps["router"]) {
  return (
    window.isSecureContext &&
    window.top === window &&
    state.location.pathname.split("/")[1].toLowerCase() !== "tg" &&
    !state.matches.some(({ route }) => route.path === "/tg")
  )
}

async function registerWorker(router: PwaSupportProps["router"], signal: AbortSignal) {
  try {
    const workers = navigator.serviceWorker
    if (!workers) return
    // 同域部署可能已经有其他应用管理根作用域，不能替换它的 worker。
    const registration = await workers.getRegistration("/")
    // 查询期间可能已切换到小程序，或本次挂载已被 StrictMode 清理。
    if (signal.aborted || !canInstall(router)) return
    const url = new URL("/service-worker.js", window.location.origin).href
    if (registration) {
      const { installing, waiting, active } = registration
      if ([installing, waiting, active].some((worker) => worker && worker.scriptURL !== url)) return
    }
    await workers.register(url, { scope: "/", updateViaCache: "none" })
  } catch {
    // 隐私模式、受限 WebView 或旧版静态资源不应影响正常收发邮件。
  }
}

export function PwaSupport({ router }: PwaSupportProps) {
  // 全局效果在 RouterProvider 外部，只订阅是否允许安装，普通路由切换无需重新注册。
  const enabled = useSyncExternalStore(router.subscribe, () => canInstall(router))
  useEffect(() => {
    if (!enabled) return
    const controller = new AbortController()
    const register = () => void registerWorker(router, controller.signal)
    if (document.readyState === "complete") register()
    else window.addEventListener("load", register, { once: true })
    return () => {
      controller.abort()
      window.removeEventListener("load", register)
    }
  }, [enabled, router])
  if (!enabled) return null
  return (
    <>
      <link rel="manifest" href="/manifest.webmanifest" />
      <link rel="apple-touch-icon" sizes="180x180" href="/apple-touch-icon.png" />
    </>
  )
}
