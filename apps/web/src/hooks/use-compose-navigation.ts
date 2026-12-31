import { useEffectEvent, useLayoutEffect } from "react"

export type CloseBeforeNavigation = (proceed: () => void, atOrigin?: () => boolean) => void

function historyEntry() {
  const state: { idx?: number } | null = window.history.state
  // BrowserRouter 给站内记录分配 idx。支持 Navigation API 时也能计入原生历史记录。
  const index = window.navigation?.currentEntry?.index ?? state?.idx
  return { index, state, pathname: window.location.pathname, href: window.location.href }
}

export function useComposeNavigation(
  open: boolean,
  needsProtection: () => boolean,
  requestClose: CloseBeforeNavigation
) {
  const protect = useEffectEvent(needsProtection)
  const close = useEffectEvent(requestClose)
  useLayoutEffect(() => {
    if (!open) return
    let origin = historyEntry()
    let restoring = 0

    function beforeUnload(event: BeforeUnloadEvent) {
      if (!protect()) return
      event.preventDefault()
      event.returnValue = ""
    }

    function leave(delta: number) {
      const start = historyEntry()
      close(
        () => {
          window.removeEventListener("popstate", onPopState, true)
          window.history.go(delta)
        },
        // 慢保存期间可能再次返回。旧请求不能从另一个历史位置重复跳转。
        () => {
          const current = historyEntry()
          return !restoring && current.href === start.href && current.index === start.index
        }
      )
    }

    function onPopState(event: PopStateEvent) {
      const target = historyEntry()
      if (target.pathname === origin.pathname) {
        // 同一路由内的阅读器返回仍交给邮件页，只有恢复写信位置时才接管。
        const delta = target.index === origin.index ? restoring : 0
        restoring = 0
        origin = target
        if (delta) {
          event.stopImmediatePropagation()
          leave(delta)
        }
        return
      }
      if (!restoring && !protect()) return
      // popstate 发生在地址已变化之后。在路由卸载编辑器前先回到原记录，
      // 保存成功或明确丢弃才重走这次导航，取消和继续输入都留在原处。
      event.stopImmediatePropagation()
      const delta =
        target.index !== undefined && origin.index !== undefined ? target.index - origin.index : 0
      if (Number.isSafeInteger(delta) && delta !== 0) {
        restoring = delta
        window.history.go(-delta)
      } else {
        // 旧浏览器中没有位置的历史记录，保留目标作为返回的上一项。
        restoring = 0
        window.history.pushState(origin.state, "", origin.href)
        leave(-1)
      }
    }

    window.addEventListener("beforeunload", beforeUnload)
    window.addEventListener("popstate", onPopState, true)
    return () => {
      window.removeEventListener("beforeunload", beforeUnload)
      window.removeEventListener("popstate", onPopState, true)
    }
  }, [open])
}
