import { StartupReady } from "@/components/route-startup"
import * as React from "react"
import { DesktopSidebar } from "@/components/desktop-sidebar"
import { ResizableHandle, ResizablePanel, ResizablePanelGroup } from "@/components/ui/resizable"

export default function MailDesktop({
  sidebar,
  collapsed,
  onCollapseChange,
  fallback,
  startupPending,
  split,
  panelLayout,
  onPanelLayoutChange,
  children,
}: {
  sidebar: React.ReactNode
  collapsed: boolean
  onCollapseChange: (collapsed: boolean) => void
  fallback: React.ReactNode
  startupPending: boolean
  split?: { left: React.ReactNode; right: React.ReactNode }
  panelLayout?: Record<string, number>
  onPanelLayoutChange: (layout: Record<string, number>) => void
  children: React.ReactNode
}) {
  return (
    <div className="flex h-full min-h-0 w-full">
      <DesktopSidebar collapsed={collapsed} onCollapseChange={onCollapseChange}>
        {sidebar}
      </DesktopSidebar>
      <section className="flex h-full min-h-0 min-w-0 flex-1 flex-col">
        <React.Suspense fallback={fallback}>
          <StartupReady waiting={startupPending} />
          {split ? (
            <ResizablePanelGroup
              direction="horizontal"
              className="min-h-0 flex-1"
              defaultLayout={panelLayout}
              onLayoutChanged={(layout, meta) => {
                if (meta.isUserInteraction) onPanelLayoutChange(layout)
              }}
            >
              <ResizablePanel id="mail-list" defaultSize="28%" minSize="22%" maxSize="38%">
                {split.left}
              </ResizablePanel>
              <ResizableHandle />
              <ResizablePanel id="mail-reader" defaultSize="72%" minSize="44%">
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
    </div>
  )
}
