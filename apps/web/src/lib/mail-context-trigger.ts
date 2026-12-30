import type { KeyboardEvent, MouseEvent } from "react"

export type MailContextTrigger = MouseEvent | KeyboardEvent

export function isContextMenuKey(event: KeyboardEvent) {
  return event.key === "ContextMenu" || (event.shiftKey && event.key === "F10")
}

export function isTouchContextMenu(event: MailContextTrigger, touchGesture: boolean) {
  if (!("clientX" in event)) return false
  const native = event.nativeEvent as {
    pointerType?: string
    sourceCapabilities?: { firesTouchEvents: boolean } | null
  }
  if (native.pointerType) return native.pointerType === "touch"
  return native.sourceCapabilities?.firesTouchEvents ?? touchGesture
}

export function contextMenuAnchorPoint(event: MailContextTrigger) {
  if ("clientX" in event && (event.clientX > 0 || event.clientY > 0)) {
    return { x: event.clientX, y: event.clientY }
  }
  const rect = event.currentTarget.getBoundingClientRect()
  return { x: Math.round(rect.left + rect.width / 2), y: Math.round(rect.bottom + 2) }
}
