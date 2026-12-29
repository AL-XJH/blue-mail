import { useEffect, useSyncExternalStore } from "react"
import { PwaStatus } from "./pwa-status"
import type { createBrowserRouter } from "react-router-dom"

export type PwaSupportProps = { router: ReturnType<typeof createBrowserRouter> }

function canInstall({ state }: PwaSupportProps["router"]) {
  if (window.top !== window) return false
  if (state.matches.some(({ route }) => route.path === "/tg")) return false
  // 子路径可能只匹配兜底路由，按路由规则单独解码首段再判断小程序范围。
  try {
    return decodeURIComponent(state.location.pathname.split("/", 2)[1]).toLowerCase() !== "tg"
  } catch {
    return false
  }
}

async function registerWorker(router: PwaSupportProps["router"], signal: AbortSignal) {
  try {
    const workers = navigator.serviceWorker
    if (!workers) return
    // 同域部署可能已经有其他应用管理根作用域，不能替换它的 worker。
    const registration = await workers.getRegistration("/")
    // 查询期间可能已切换到小程序，或本次挂载已被 StrictMode 清理。
    if (signal.aborted || !window.isSecureContext || !canInstall(router)) return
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

// 背景过渡时 body 仍是旧颜色，直接读取根元素上的目标色。只管理本页创建的标签。
function syncToolbarColor() {
  if (document.head.querySelector('meta[name="theme-color"]')) return
  const root = document.documentElement
  const meta = document.createElement("meta")
  meta.name = "theme-color"
  meta.media = "(forced-colors: none)"
  const update = () => {
    const background = getComputedStyle(root).getPropertyValue("--background").trim()
    if (!background) return
    const color = `hsl(${background})`
    if (meta.content !== color) meta.content = color
    if (!meta.isConnected) document.head.append(meta)
  }
  update()
  const observer = new MutationObserver(update)
  observer.observe(root, { attributeFilter: ["class", "data-palette"] })
  return () => {
    observer.disconnect()
    meta.remove()
  }
}

export function PwaSupport({ router, production = true }: PwaSupportProps & { production?: boolean }) {
  // 全局效果在 RouterProvider 外部，只订阅是否允许安装，普通路由切换无需重新注册。
  const visible = useSyncExternalStore(router.subscribe, () => canInstall(router))
  const enabled = visible && production && window.isSecureContext
  useEffect(() => {
    if (enabled) return syncToolbarColor()
  }, [enabled])
  useEffect(() => {
    if (!enabled) return
    const controller = new AbortController()
    const register = () => void registerWorker(router, controller.signal)
    if (document.readyState === "complete") register()
    else window.addEventListener("load", register, { once: true })
    window.addEventListener("online", register)
    return () => {
      controller.abort()
      window.removeEventListener("load", register)
      window.removeEventListener("online", register)
    }
  }, [enabled, router])
  if (!visible) return null
  return (
    <>
      {enabled && (
        <>
          <link rel="manifest" href="/manifest.webmanifest" />
          <link rel="apple-touch-icon" sizes="180x180" href="/apple-touch-icon.png" />
        </>
      )}
      <PwaStatus production={production} managed />
    </>
  )
}
