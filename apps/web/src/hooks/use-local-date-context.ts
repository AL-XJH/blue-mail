import * as React from "react"
import { localTimeZone } from "@/lib/date-format"
import { observeResume } from "@/lib/observe-resume"

function dateContext(date: Date) {
  return date.toDateString() + "|" + localTimeZone()
}

// 午夜、恢复页面和窗口重新聚焦时检查日期与时区，不依赖业务数据回查。
export function useLocalDateContext() {
  const [context, setContext] = React.useState(() => dateContext(new Date()))
  React.useEffect(() => {
    let timer: number | undefined
    function refreshDate() {
      window.clearTimeout(timer)
      const now = new Date()
      setContext(dateContext(now))
      const midnight = new Date(now)
      midnight.setHours(24, 0, 0, 0)
      timer = window.setTimeout(refreshDate, Math.max(1, midnight.getTime() - now.getTime()))
    }
    refreshDate()
    const stopObserving = observeResume(refreshDate)
    window.addEventListener("focus", refreshDate)
    return () => {
      window.clearTimeout(timer)
      window.removeEventListener("focus", refreshDate)
      stopObserving()
    }
  }, [])
  return context
}
