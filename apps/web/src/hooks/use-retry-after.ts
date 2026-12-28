import * as React from "react"
import { ApiError } from "@/lib/ui-errors"
import { usePageVisible } from "@/hooks/use-page-visible"

// 按绝对时间计算，后台标签页暂停计时也不会延长等待。只提示用户，不自动重发凭据。
export function useRetryAfter() {
  const [deadline, setDeadline] = React.useState(0)
  const [now, setNow] = React.useState(Date.now)
  const remaining = Math.max(0, Math.ceil((deadline - now) / 1000))
  const visible = usePageVisible(() => setNow(Date.now()), remaining > 0)
  React.useEffect(() => {
    if (!visible || !remaining) return
    const timer = window.setTimeout(
      () => setNow(Date.now()),
      deadline - Date.now() - (remaining - 1) * 1000
    )
    return () => window.clearTimeout(timer)
  }, [visible, deadline, remaining, now])

  function waitUntil(end: number) {
    setNow(Date.now())
    setDeadline(end)
  }

  function waitForRetry(error: unknown) {
    if (!(error instanceof ApiError) || !error.retryAfterSeconds) return
    waitUntil(Date.now() + error.retryAfterSeconds * 1000)
  }
  return { remaining, waitForRetry, waitUntil, resetWait: () => setDeadline(0) }
}
