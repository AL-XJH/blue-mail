import * as React from "react"

// 刷新请求在本地库上往往几十毫秒就结束，animate-spin 只闪一帧，看起来像
// 「点了没反应」。统一保证图标至少转 minMs 毫秒，所有刷新按钮的观感一致。
export function useMinSpin(active: boolean, minMs = 500) {
  const [spinning, setSpinning] = React.useState(active)
  const startedAt = React.useRef(0)
  React.useEffect(() => {
    if (active) {
      startedAt.current = performance.now()
      setSpinning(true)
      return
    }
    if (!spinning) return
    const remain = Math.max(0, minMs - (performance.now() - startedAt.current))
    const timer = window.setTimeout(() => setSpinning(false), remain)
    return () => window.clearTimeout(timer)
  }, [active, minMs, spinning])
  return spinning
}
