import * as React from "react"
import { Maximize, RotateCw, ZoomIn, ZoomOut } from "lucide-react"
import { Button } from "@/components/ui/button"
import { uiText } from "@/lib/language"
import {
  imagePreviewLayout,
  imagePreviewShortcut,
  imageDoubleClick,
} from "@/lib/mail-image-preview"
import { cn } from "@/lib/utils"

export function ImageAttachmentPreview({
  url,
  filename,
  onError,
}: {
  url: string
  filename: string
  onError: () => void
}) {
  const viewport = React.useRef<HTMLDivElement>(null)
  const frame = React.useRef<HTMLDivElement>(null)
  const center = React.useRef<{ x: number; y: number } | null>(null)
  const drag = React.useRef<{ x: number; y: number } | null>(null)
  const [size, setSize] = React.useState({ width: 0, height: 0 })
  const [image, setImage] = React.useState({ width: 0, height: 0 })
  const [turns, setTurns] = React.useState(0)
  const [zoom, setZoom] = React.useState<number | null>(null)
  const layout = imagePreviewLayout(image, size, turns, zoom)

  React.useLayoutEffect(() => {
    const node = viewport.current
    if (!node) return
    const measure = () => setSize({ width: node.offsetWidth, height: node.offsetHeight })
    measure()
    if (!("ResizeObserver" in window)) {
      globalThis.addEventListener("resize", measure)
      return () => globalThis.removeEventListener("resize", measure)
    }
    const observer = new ResizeObserver(measure)
    observer.observe(node)
    return () => observer.disconnect()
  }, [])

  // 记录当前视口中心在图中的相对位置，旋转后仍能看到刚才读到的区域。
  function changeView(next: number | null | undefined, rotate = false) {
    const node = viewport.current
    if (!node || next === undefined || (!rotate && next === zoom)) return
    const x = (node.scrollLeft + node.clientWidth / 2) / node.scrollWidth
    const y = (node.scrollTop + node.clientHeight / 2) / node.scrollHeight
    center.current = rotate ? { x: 1 - y, y: x } : { x, y }
    setZoom(next)
    if (rotate) setTurns((value) => (value + 1) % 4)
  }
  React.useLayoutEffect(() => {
    const node = viewport.current
    const point = center.current
    center.current = null
    if (!node || !point) return
    node.scrollLeft = point.x * node.scrollWidth - node.clientWidth / 2
    node.scrollTop = point.y * node.scrollHeight - node.clientHeight / 2
  }, [turns, zoom])

  const controls = [
    {
      action: "zoomOut",
      shortcut: "-",
      label: "缩小图片",
      icon: <ZoomOut />,
      zoom: layout?.zoomOut,
    },
    { action: "zoomIn", shortcut: "+", label: "放大图片", icon: <ZoomIn />, zoom: layout?.zoomIn },
    {
      action: "actual",
      shortcut: "1",
      label: "原始大小",
      icon: "1:1",
      zoom: 1,
      active: zoom === 1,
    },
    {
      action: "fit",
      shortcut: "0",
      label: "适应窗口",
      icon: <Maximize />,
      zoom: null,
      active: zoom === null,
    },
    { action: "rotate", shortcut: "R", label: "顺时针旋转 90°", icon: <RotateCw />, zoom },
  ]
  const pannable = layout && (layout.width > size.width || layout.height > size.height)
  return (
    <div
      className="flex h-full min-w-0 flex-col"
      onKeyDown={(event) => {
        if (event.defaultPrevented || !layout) return
        const action = imagePreviewShortcut(event.nativeEvent)
        const item = controls.find((control) => control.action === action)
        if (!item) return
        event.preventDefault()
        event.stopPropagation()
        if (action !== "rotate" || !event.repeat) changeView(item.zoom, action === "rotate")
      }}
    >
      <div className="flex shrink-0 flex-wrap items-center justify-center gap-1 border-b bg-card p-1.5">
        {controls.map((item) => (
          <Button
            key={item.label}
            type="button"
            variant="ghost"
            size="icon"
            className={cn(
              "size-8 text-xs forced-colors:aria-pressed:border-[ButtonText] forced-colors:aria-pressed:underline",
              layout &&
                item.active &&
                "border-brand/30 bg-brand-soft text-icon-selected hover:bg-brand-soft"
            )}
            title={uiText("{0} ({1})", [item.label, item.shortcut])}
            aria-keyshortcuts={item.shortcut === "+" ? "Plus =" : item.shortcut}

            aria-label={uiText(item.label)}
            aria-pressed={layout ? item.active : undefined}
            disabled={!layout || item.zoom === undefined}
            onClick={() => changeView(item.zoom, item.action === "rotate")}
          >
            {item.icon}
          </Button>
        ))}
        <span
          role="status"
          className="w-12 rounded-md bg-muted py-1 text-center text-xs font-semibold tabular-nums text-foreground empty:invisible"
        >
          {layout && (layout.scale < 0.01 ? "<1%" : Math.round(layout.scale * 100) + "%")}
        </span>
      </div>
      <div
        ref={viewport}
        tabIndex={0}
        role="region"
        aria-label={uiText("图片预览")}
        className="flex min-h-0 flex-1 overflow-auto overscroll-contain bg-muted/60 focus-visible:outline-2 focus-visible:-outline-offset-2 focus-visible:outline-brand"
        title={uiText("双击放大或适应窗口，放大后可拖动查看")}
        style={{ cursor: pannable ? "grab" : undefined }}
        onDoubleClick={(event) => {
          if (!layout || !frame.current || event.button !== 0) return
          const point = imageDoubleClick(
            layout,
            frame.current.getBoundingClientRect(),
            event.clientX,
            event.clientY
          )
          if (!point) return
          center.current = point
          setZoom(point.zoom)
        }}
        onPointerDown={(event) => {
          if (!pannable || event.pointerType !== "mouse" || event.button !== 0) return
          const node = event.currentTarget
          node.setPointerCapture(event.pointerId)
          drag.current = { x: event.clientX + node.scrollLeft, y: event.clientY + node.scrollTop }
        }}
        onPointerMove={(event) => {
          if (!drag.current || !event.currentTarget.hasPointerCapture(event.pointerId)) return
          event.currentTarget.scrollLeft = drag.current.x - event.clientX
          event.currentTarget.scrollTop = drag.current.y - event.clientY
        }}
        onLostPointerCapture={() => {
          drag.current = null
        }}
      >
        <div
          ref={frame}
          className="relative m-auto shrink-0 overflow-hidden bg-card bg-[repeating-conic-gradient(hsl(var(--foreground)/0.08)_0_25%,transparent_0_50%)] bg-size-[16px_16px] shadow-[var(--panel-shadow)] ring-1 ring-foreground/10"
          style={{
            width: layout?.width ?? 0,
            height: layout?.height ?? 0,
            cursor: !pannable ? "zoom-in" : undefined,
          }}
        >
          <img
            src={url}
            alt={filename}
            draggable={false}
            className="absolute top-1/2 left-1/2 max-w-none select-none"
            style={{
              width: image.width * (layout?.scale ?? 1),
              height: image.height * (layout?.scale ?? 1),
              transform: "translate(-50%, -50%) rotate(" + turns * 90 + "deg)",
            }}
            onLoad={({ currentTarget }) => {
              setImage({ width: currentTarget.naturalWidth, height: currentTarget.naturalHeight })
            }}
            onError={onError}
          />
        </div>
      </div>
    </div>
  )
}
