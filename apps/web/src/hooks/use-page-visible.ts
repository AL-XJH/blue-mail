import * as React from "react"

function isPageVisible() {
  return (
    typeof document === "undefined" || (document.visibilityState !== "hidden" && !document.hidden)
  )
}

// 后台暂停轮询。只有真正从隐藏切回可见时才补拉一次，避免重复事件反复触发请求。
export function usePageVisible(onVisible?: () => void, enabled = true) {
  const [visible, setVisible] = React.useState(isPageVisible)
  const lastVisible = React.useRef<boolean | undefined>(enabled ? visible : undefined)
  const onVisibleRef = React.useRef(onVisible)
  React.useLayoutEffect(() => {
    onVisibleRef.current = onVisible
  }, [onVisible])
  React.useLayoutEffect(() => {
    if (!enabled) {
      // 恢复订阅时只同步当前状态，停用期间的切换无需补拉。
      lastVisible.current = undefined
      return
    }
    const sync = () => {
      const next = isPageVisible()
      const previous = lastVisible.current
      if (next === previous) return
      lastVisible.current = next
      setVisible(next)
      if (previous === false && next) onVisibleRef.current?.()
    }
    document.addEventListener("visibilitychange", sync)
    sync()
    return () => document.removeEventListener("visibilitychange", sync)
  }, [enabled])
  return enabled && visible
}
