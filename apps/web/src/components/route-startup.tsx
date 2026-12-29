import { useLayoutEffect } from "react"
import { uiText } from "@/lib/language"

// Mount inside the destination's Suspense boundary. Redirects and fallbacks
// leave the initial shell in place.
export function StartupReady({ waiting = false }: { waiting?: boolean }) {
  useLayoutEffect(() => {
    if (waiting) return
    const shell = document.getElementById("bm-startup")
    if (!shell) return
    document.getElementById("root")?.removeAttribute("inert")
    shell.remove()
  }, [waiting])
  return null
}

export function RouteLoading() {
  return (
    <div className="route-loading" role="status" aria-busy="true">
      {uiText("加载中…")}
    </div>
  )
}
