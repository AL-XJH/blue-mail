import { useLayoutEffect } from "react"
import { uiText } from "@/lib/language"

// Mount inside the destination's Suspense boundary. Redirects and fallbacks
// leave the initial shell in place.
export function StartupReady({ waiting = false }: { waiting?: boolean }) {
  useLayoutEffect(() => {
    if (waiting) return
    const shell = document.getElementById("bm-startup")
    if (!shell) return
    // Keep the HTML shell through one paint even when the route is cached.
    let nextFrame = 0
    let timer = 0
    const frame = requestAnimationFrame(() => {
      nextFrame = requestAnimationFrame(() => {
        const reveal = () => {
          document.getElementById("root")?.removeAttribute("inert")
          shell.remove()
        }
        const remaining = 120 - performance.now()
        if (remaining > 0) timer = window.setTimeout(reveal, remaining)
        else reveal()
      })
    })
    return () => {
      cancelAnimationFrame(frame)
      cancelAnimationFrame(nextFrame)
      window.clearTimeout(timer)
    }
  }, [waiting])
  return null
}

export function RouteLoading() {
  // The document shell already owns the initial loading state. Returning no
  // second overlay keeps the logo and progress bar visible until StartupReady
  // releases the destination in one transition.
  if (document.getElementById("bm-startup")) return null
  return (
    <div className="route-loading" role="status" aria-busy="true">
      {uiText("加载中…")}
    </div>
  )
}
