import * as React from "react"
import { prefersReducedMotion } from "@/lib/theme"

// 请求中的图标直接跟随 active，不为开始旋转和长请求结束再渲染一次整页。
// 只有请求过快时，才在绘制前补足动画剩余时长。
export function useMinSpin(active: boolean, minMs = 500) {
  const [holding, setHolding] = React.useState(false)
  const startedAt = React.useRef<number | null>(null)
  React.useLayoutEffect(() => {
    if (active) startedAt.current = performance.now()
  }, [active])
  React.useLayoutEffect(() => {
    if (active || startedAt.current === null) return
    const remaining = minMs - (performance.now() - startedAt.current)
    // 请求期间用户可能已开启减少动态效果，此时无需为静止的图标延时。
    if (remaining <= 0 || prefersReducedMotion()) {
      startedAt.current = null
      if (holding) setHolding(false)
      return
    }
    if (!holding) {
      setHolding(true)
      return
    }
    const timer = window.setTimeout(() => {
      startedAt.current = null
      setHolding(false)
    }, remaining)
    return () => window.clearTimeout(timer)
  }, [active, minMs, holding])
  return active || holding
}
