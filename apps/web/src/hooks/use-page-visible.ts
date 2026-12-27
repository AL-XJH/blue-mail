import * as React from "react"

function isPageVisible() {
  return (
    typeof document === "undefined" || (document.visibilityState !== "hidden" && !document.hidden)
  )
}

// 后台暂停轮询。只有真正从隐藏切回可见时才补拉一次，避免重复事件反复触发请求。
export function usePageVisible(onVisible?: () => void) {
  const [visible, setVisible] = React.useState(isPageVisible)
  const lastVisible = React.useRef(visible)
  const onVisibleRef = React.useRef(onVisible)
  React.useLayoutEffect(() => {
    onVisibleRef.current = onVisible
  }, [onVisible])
  React.useEffect(() => {
    const sync = () => {
      const next = isPageVisible()
      if (next === lastVisible.current) return
      lastVisible.current = next
      setVisible(next)
      if (next) onVisibleRef.current?.()
    }
    document.addEventListener("visibilitychange", sync)
    // 挂载与订阅之间也可能切换标签页。
    sync()
    return () => document.removeEventListener("visibilitychange", sync)
  }, [])
  return visible
}
