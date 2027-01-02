import * as React from "react"
import { uiText } from "@/lib/language"
import { isComposing } from "@/lib/utils"
import {
  getSidebarWidth,
  saveSidebarWidth,
  SIDEBAR_MAX_WIDTH,
  SIDEBAR_MIN_WIDTH,
} from "@/lib/sidebar-width"

const collapsedWidth = 56
const collapseThreshold = (collapsedWidth + SIDEBAR_MIN_WIDTH) / 2

function dragWidth(width: number) {
  return width < collapseThreshold
    ? collapsedWidth
    : Math.max(SIDEBAR_MIN_WIDTH, Math.min(SIDEBAR_MAX_WIDTH, Math.round(width)))
}

// Only the sidebar and grip need to render during a drag. Persist the final
// pixel width once, keeping the last expanded width when collapsing.
export function DesktopSidebar({
  collapsed,
  onCollapseChange,
  children,
}: {
  collapsed: boolean
  onCollapseChange: (collapsed: boolean) => void
  children: React.ReactNode
}) {
  const [width, setWidth] = React.useState(getSidebarWidth)
  const [previewWidth, setPreviewWidth] = React.useState<number | null>(null)
  const drag = React.useRef<{
    id: number
    offset: number
    width: number
    frame: number | null
  } | null>(null)
  const size = previewWidth ?? (collapsed ? collapsedWidth : width)
  const dragging = previewWidth !== null
  React.useEffect(
    () => () => {
      const active = drag.current
      if (active?.frame != null) cancelAnimationFrame(active.frame)
    },
    []
  )

  function resize(next: number) {
    const fold = next === collapsedWidth
    if (collapsed !== fold) onCollapseChange(fold)
    if (!fold && next !== width) {
      setWidth(next)
      saveSidebarWidth(next)
    }
  }

  function finishDrag(event: React.PointerEvent, commit = false) {
    const active = drag.current
    if (active?.id !== event.pointerId) return
    if (active.frame !== null) cancelAnimationFrame(active.frame)
    drag.current = null
    setPreviewWidth(null)
    if (commit) resize(dragWidth(event.clientX - active.offset))
  }

  return (
    <>
      <div
        data-desktop-sidebar=""
        className={
          dragging
            ? "h-full shrink-0 overflow-hidden"
            : "h-full shrink-0 overflow-hidden transition-[width]"
        }
        style={{ width: size }}
      >
        {children}
      </div>
      <div
        role="separator"
        tabIndex={0}
        aria-label={uiText("切换侧栏")}
        aria-orientation="vertical"
        aria-valuemin={collapsedWidth}
        aria-valuemax={SIDEBAR_MAX_WIDTH}
        aria-valuenow={size}
        data-separator={dragging ? "active" : undefined}
        className="relative z-10 w-px shrink-0 cursor-col-resize touch-none bg-border select-none before:absolute before:inset-y-0 before:-inset-x-1 after:pointer-events-none after:absolute after:inset-y-0 after:left-1/2 after:w-1 after:-translate-x-1/2 after:transition-colors hover:after:bg-brand/60 focus-visible:outline-2 focus-visible:outline-ring data-[separator=active]:after:bg-brand"
        onKeyDown={(event) => {
          if (
            drag.current ||
            event.defaultPrevented ||
            isComposing(event.nativeEvent) ||
            event.altKey ||
            event.ctrlKey ||
            event.metaKey ||
            event.shiftKey
          )
            return
          if (event.key === "Enter") resize(collapsed ? width : collapsedWidth)
          else if (event.key === "Home") resize(SIDEBAR_MIN_WIDTH)
          else if (event.key === "End") resize(SIDEBAR_MAX_WIDTH)
          else if (event.key === "ArrowRight" || event.key === "ArrowLeft") {
            if (collapsed) {
              if (event.key === "ArrowRight") resize(width)
            } else if (event.key === "ArrowLeft") {
              resize(
                width === SIDEBAR_MIN_WIDTH
                  ? collapsedWidth
                  : Math.max(SIDEBAR_MIN_WIDTH, width - 10)
              )
            } else resize(Math.min(SIDEBAR_MAX_WIDTH, width + 10))
          } else return
          event.preventDefault()
        }}
        onPointerDown={(event) => {
          if (event.button !== 0 || drag.current) return
          event.currentTarget.setPointerCapture(event.pointerId)
          drag.current = {
            id: event.pointerId,
            offset: event.clientX - size,
            width: size,
            frame: null,
          }
          setPreviewWidth(size)
        }}
        onPointerMove={(event) => {
          const active = drag.current
          if (active?.id !== event.pointerId) return
          active.width = dragWidth(event.clientX - active.offset)
          if (active.frame !== null) return
          active.frame = requestAnimationFrame(() => {
            active.frame = null
            if (drag.current === active) setPreviewWidth(active.width)
          })
        }}
        onPointerUp={(event) => finishDrag(event, true)}
        onPointerCancel={(event) => finishDrag(event)}
        onLostPointerCapture={(event) => finishDrag(event)}
      />
    </>
  )
}
