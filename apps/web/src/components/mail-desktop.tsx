import { StartupReady } from "@/components/route-startup"
import * as React from "react"
import type { PanelImperativeHandle } from "react-resizable-panels"
import { ResizableHandle, ResizablePanel, ResizablePanelGroup } from "@/components/ui/resizable"
import {
  getSidebarWidth,
  saveSidebarWidth,
  SIDEBAR_MAX_WIDTH,
  SIDEBAR_MIN_WIDTH,
} from "@/lib/sidebar-width"

export default function MailDesktop({
  sidebar,
  sidebarPanelRef,
  onCollapseChange,
  fallback,
  startupPending,
  split,
  children,
}: {
  sidebar: React.ReactNode
  sidebarPanelRef: React.RefObject<PanelImperativeHandle | null>
  onCollapseChange: (collapsed: boolean) => void
  fallback: React.ReactNode
  startupPending: boolean
  split?: { left: React.ReactNode; right: React.ReactNode }
  children: React.ReactNode
}) {
  // 分块到达、面板实际挂载后再校正像素宽度。勾选邮件时无需反复读取本地存储。
  const [initialWidth] = React.useState(getSidebarWidth)
  React.useEffect(() => {
    const frame = window.requestAnimationFrame(() => {
      const panel = sidebarPanelRef.current
      if (!panel || panel.isCollapsed()) return
      if (Math.abs(panel.getSize().inPixels - initialWidth) > 1) panel.resize(initialWidth)
    })
    return () => window.cancelAnimationFrame(frame)
  }, [initialWidth, sidebarPanelRef])

  return (
    <ResizablePanelGroup direction="horizontal" className="h-full min-h-0 w-full">
      <ResizablePanel
        panelRef={sidebarPanelRef}
        collapsible
        collapsedSize={56}
        defaultSize={initialWidth}
        minSize={SIDEBAR_MIN_WIDTH}
        maxSize={SIDEBAR_MAX_WIDTH}
        groupResizeBehavior="preserve-pixel-size"
        onResize={({ inPixels }) => {
          onCollapseChange(inPixels <= 60)
          if (inPixels > 60) saveSidebarWidth(inPixels)
        }}
      >
        {sidebar}
      </ResizablePanel>
      <ResizableHandle />
      <ResizablePanel defaultSize="85%" minSize="60%">
        <section className="flex h-full min-h-0 flex-col">
          <React.Suspense fallback={fallback}>
            <StartupReady waiting={startupPending} />
            {split ? (
              <ResizablePanelGroup direction="horizontal" className="min-h-0 flex-1">
                <ResizablePanel defaultSize="28%" minSize="22%" maxSize="38%">
                  {split.left}
                </ResizablePanel>
                <ResizableHandle />
                <ResizablePanel defaultSize="72%" minSize="44%">
                  <section data-mail-reader className="h-full min-h-0">
                    {split.right}
                  </section>
                </ResizablePanel>
              </ResizablePanelGroup>
            ) : (
              children
            )}
          </React.Suspense>
        </section>
      </ResizablePanel>
    </ResizablePanelGroup>
  )
}
