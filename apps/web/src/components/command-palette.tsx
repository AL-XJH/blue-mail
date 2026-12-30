import * as React from "react"
import { Command } from "lucide-react"
import { RootErrorBoundary } from "@/components/route-error-page"
import type { MailMenuItem } from "@/components/mail-context-menus"
import { Button } from "@/components/ui/button"
import { SidebarMenuButton } from "@/components/ui/sidebar"
import { Dialog, DialogContent, DialogTitle } from "@/components/ui/dialog"
import {
  focusMailSearch,
  keyboardShortcut,
  saveSingleKeys,
  shortcutBlocked,
  useSingleKeys,
} from "@/lib/keyboard-shortcuts"
import { isComposing } from "@/lib/utils"

// 快捷键监听常驻，搜索列表和帮助开关仅在首次打开面板时下载。
const PaletteContent = React.lazy(() => import("./command-palette-content"))

export type MailCommands = {
  items: readonly MailMenuItem[]
  onOpen: (item: MailMenuItem) => void
  onCompose?: () => void
  searchInput?: React.RefObject<HTMLInputElement | null>
}

export function CommandPalette({
  mail,
  trigger,
  sidebarCollapsed = false,
  disabled = false,
}: {
  mail?: MailCommands
  trigger?: "icon" | "sidebar"
  sidebarCollapsed?: boolean
  disabled?: boolean
}) {
  const [view, setView] = React.useState<"commands" | "help" | null>(null)
  const singleKeys = useSingleKeys()
  const previous = React.useRef<HTMLElement | null>(null)
  const dialog = React.useRef<HTMLDivElement>(null)
  const onKey = React.useEffectEvent((event: KeyboardEvent) => {
    const shortcut = keyboardShortcut(event)
    if (disabled || !shortcut) return
    if (shortcut === "palette") {
      if (!view && shortcutBlocked(event)) return
      event.preventDefault()
      if (!event.repeat) setView(view === "commands" ? null : "commands")
      return
    }
    if (view || !singleKeys || shortcutBlocked(event)) return
    if (shortcut === "search") {
      // 邮件行只聚焦所属列表。首次进入或列表为空时，页面本身也能接收 /。
      if (event.target === document.body) focusMailSearch(event, mail?.searchInput?.current)
      return
    }
    if (shortcut === "compose" && !mail?.onCompose) return
    event.preventDefault()
    if (event.repeat) return
    if (shortcut === "help") setView("help")
    if (shortcut === "compose") mail?.onCompose?.()
  })
  if (disabled && view) setView(null)
  React.useEffect(() => {
    window.addEventListener("keydown", onKey)
    return () => window.removeEventListener("keydown", onKey)
  }, [])

  const Trigger = trigger === "sidebar" ? SidebarMenuButton : MobilePaletteButton

  return (
    <>
      {trigger && (
        <Trigger
          type="button"
          aria-label="命令面板"
          aria-haspopup="dialog"
          aria-keyshortcuts="Control+k Meta+k"
          title="命令面板 (Ctrl / ⌘ + K)"
          disabled={disabled}
          onClick={() => setView("commands")}
        >
          <Command />
          {trigger === "sidebar" && !sidebarCollapsed && (
            <>
              <span>命令面板</span>
              <kbd className="ml-auto shrink-0 text-xs text-muted-foreground">Ctrl / ⌘ K</kbd>
            </>
          )}
        </Trigger>
      )}
      {view && (
        <Dialog open onOpenChange={(open) => !open && setView(null)}>
          <DialogContent
            ref={dialog}
            aria-describedby={undefined}
            className="w-[calc(100%-2rem)] gap-3 p-3"
            onEscapeKeyDown={(event) => {
              if (isComposing(event)) event.preventDefault()
            }}
            onOpenAutoFocus={() => {
              if (document.activeElement instanceof HTMLElement)
                previous.current = document.activeElement
            }}
            onCloseAutoFocus={(event) => {
              event.preventDefault()
              if (document.activeElement === document.body)
                previous.current?.focus({ preventScroll: true })
            }}
          >
            <RootErrorBoundary
              fallback={<DialogTitle role="alert">命令面板加载失败，请重新加载页面</DialogTitle>}
            >
              <React.Suspense fallback={<DialogTitle aria-busy="true">命令面板</DialogTitle>}>
                <PaletteContent
                  dialog={dialog}
                  view={view}
                  setView={setView}
                  mail={mail}
                  singleKeys={singleKeys}
                  onSingleKeysChange={saveSingleKeys}
                />
              </React.Suspense>
            </RootErrorBoundary>
          </DialogContent>
        </Dialog>
      )}
    </>
  )
}

function MobilePaletteButton(props: React.ComponentProps<typeof Button>) {
  return <Button variant="ghost" size="icon" {...props} />
}
