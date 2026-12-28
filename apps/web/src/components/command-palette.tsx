import * as React from "react"
import { Command, Keyboard, Mail, PencilLine, Search, Settings } from "lucide-react"
import { useMatch, useNavigate } from "react-router-dom"

import { KeyboardShortcuts } from "@/components/keyboard-shortcuts"
import type { MailMenuItem } from "@/components/mail-context-menus"
import { Button } from "@/components/ui/button"
import { Dialog, DialogContent, DialogTitle } from "@/components/ui/dialog"
import { Input } from "@/components/ui/input"
import { searchCommands } from "@/lib/command-palette"
import {
  isComposing,
  keyboardShortcut,
  readSingleKeys,
  saveSingleKeys,
  shortcutBlocked,
} from "@/lib/keyboard-shortcuts"
import { cn } from "@/lib/utils"

type MailCommands = {
  items: readonly MailMenuItem[]
  onOpen: (item: MailMenuItem) => void
  onCompose?: () => void
  searchInput?: React.RefObject<HTMLInputElement | null>
}

type PaletteCommand = {
  id: string
  label: string
  aliases: string[]
  icon: React.ReactNode
  run: () => void
}

export function CommandPalette({
  mail,
  trigger,
  disabled = false,
}: {
  mail?: MailCommands
  trigger?: "icon" | "sidebar"
  disabled?: boolean
}) {
  const [view, setView] = React.useState<"commands" | "help" | null>(null)
  const [singleKeys, setSingleKeys] = React.useState(readSingleKeys)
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
    const input = mail?.searchInput?.current
    if (shortcut === "compose" && !mail?.onCompose) return
    if (shortcut === "search" && (!input || event.repeat)) return
    event.preventDefault()
    if (event.repeat) return
    if (shortcut === "help") setView("help")
    if (shortcut === "compose") mail?.onCompose?.()
    if (shortcut === "search") {
      input?.focus()
      input?.select()
    }
  })
  // Radix handles initial focus. Switching views inside the same dialog
  // replaces the focused control, so focus the new view's first control.
  const previousView = React.useRef<typeof view>(null)
  if (disabled && view) setView(null)
  React.useLayoutEffect(() => {
    if (previousView.current && view && previousView.current !== view) {
      dialog.current?.querySelector<HTMLElement>("input, button")?.focus()
    }
    previousView.current = view
  }, [view])
  React.useEffect(() => {
    window.addEventListener("keydown", onKey)
    return () => window.removeEventListener("keydown", onKey)
  }, [])

  return (
    <>
      {trigger && (
        <Button
          type="button"
          variant="ghost"
          size={trigger === "icon" ? "icon" : "sm"}
          className={trigger === "sidebar" ? "w-full justify-start" : undefined}
          aria-label="命令面板"
          aria-haspopup="dialog"
          aria-keyshortcuts="Control+k Meta+k"
          title="命令面板 (Ctrl / ⌘ + K)"
          disabled={disabled}
          onClick={() => setView("commands")}
        >
          <Command />
          {trigger === "sidebar" && (
            <>
              命令面板
              <kbd className="ml-auto text-xs text-muted-foreground">Ctrl / ⌘ K</kbd>
            </>
          )}
        </Button>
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
            {view === "help" ? (
              <KeyboardShortcuts
                canCompose={!!mail?.onCompose}
                canSearch={!!mail?.searchInput?.current}
                singleKeys={singleKeys}
                onSingleKeysChange={(enabled) => {
                  setSingleKeys(enabled)
                  saveSingleKeys(enabled)
                }}
                onBack={() => setView("commands")}
              />
            ) : (
              <CommandSearch
                mail={mail}
                singleKeys={singleKeys}
                onClose={() => setView(null)}
                onHelp={() => setView("help")}
              />
            )}
          </DialogContent>
        </Dialog>
      )}
    </>
  )
}

function CommandSearch({
  mail,
  singleKeys,
  onClose,
  onHelp,
}: {
  mail?: MailCommands
  singleKeys: boolean
  onClose: () => void
  onHelp: () => void
}) {
  const navigate = useNavigate()
  const profile = useMatch("/profile")
  const listId = React.useId()
  const [query, setQuery] = React.useState("")
  const [selection, setSelection] = React.useState<string>()
  const commands: PaletteCommand[] = []
  if (mail?.onCompose) {
    commands.push({
      id: "compose",
      label: "写邮件",
      aliases: ["写信", "新建邮件", "compose", "new mail"],
      icon: <PencilLine />,
      run: mail.onCompose,
    })
  }
  if (!mail) {
    commands.push({
      id: "mail",
      label: "返回邮箱",
      aliases: ["mail", "inbox", "邮件"],
      icon: <Mail />,
      run: () => navigate("/"),
    })
  }
  if (!profile) {
    commands.push({
      id: "settings",
      label: "个人设置",
      aliases: ["个人中心", "settings", "profile"],
      icon: <Settings />,
      run: () => navigate("/profile"),
    })
  }
  commands.push({
    id: "help",
    label: "快捷键帮助",
    aliases: ["keyboard", "shortcuts", "help", "?", "键盘"],
    icon: <Keyboard />,
    run: onHelp,
  })
  for (const item of mail?.items ?? []) {
    commands.push({
      id: item.type + ":" + item.key,
      label: item.label,
      aliases: [item.type === "folder" ? item.folderName : item.type, "文件夹", "folder"],
      icon: item.icon,
      run: () => mail?.onOpen(item),
    })
  }

  const results = searchCommands(commands, query)
  const index = selection ? results.findIndex((entry) => entry.id === selection) : 0
  const active = results[index]
  const activeId = active ? listId + "-" + index : undefined
  React.useLayoutEffect(() => {
    if (activeId) document.getElementById(activeId)?.scrollIntoView?.({ block: "nearest" })
  }, [activeId, query])

  function execute(command: PaletteCommand) {
    if (command.id !== "help") onClose()
    command.run()
  }
  function handleKey(event: React.KeyboardEvent<HTMLInputElement>) {
    if (
      event.defaultPrevented ||
      isComposing(event.nativeEvent) ||
      event.altKey ||
      event.ctrlKey ||
      event.metaKey ||
      event.shiftKey
    )
      return
    if (event.key === "Enter") {
      event.preventDefault()
      if (!event.repeat && active) execute(active)
    } else if (event.key === "ArrowDown" || event.key === "ArrowUp") {
      event.preventDefault()
      if (!results.length) return
      const next =
        event.key === "ArrowDown" ? index + 1 : index < 1 ? results.length - 1 : index - 1
      setSelection(results[next % results.length].id)
    }
  }

  return (
    <>
      <DialogTitle className="px-2 pt-1 text-base">命令面板</DialogTitle>
      <div className="relative">
        <Search className="absolute left-3 top-1/2 size-4 -translate-y-1/2 text-muted-foreground" />
        <Input
          role="combobox"
          aria-label="搜索命令"
          aria-autocomplete="list"
          aria-expanded
          aria-controls={listId}
          aria-activedescendant={activeId}
          autoComplete="off"
          placeholder="搜索命令或文件夹…"
          className="pl-9"
          value={query}
          onChange={(event) => {
            setQuery(event.target.value)
            setSelection(undefined)
          }}
          onKeyDown={handleKey}
        />
      </div>
      <div role="listbox" aria-label="命令" id={listId} className="max-h-[45dvh] overflow-y-auto">
        {results.map((entry, i) => (
          <Button
            key={entry.id}
            id={listId + "-" + i}
            type="button"
            variant="ghost"
            role="option"
            aria-selected={i === index}
            tabIndex={-1}
            className={cn(
              "w-full justify-start",
              i === index && "bg-accent text-accent-foreground"
            )}
            onMouseDown={(event) => event.preventDefault()}
            onClick={() => execute(entry)}
          >
            {entry.icon}
            <span className="truncate">{entry.label}</span>
            {singleKeys && (entry.id === "compose" || entry.id === "help") && (
              <kbd className="ml-auto text-xs text-muted-foreground">
                {entry.id === "compose" ? "C" : "?"}
              </kbd>
            )}
            {entry.id.startsWith("folder:") && (
              <span className="ml-auto text-xs text-muted-foreground">文件夹</span>
            )}
          </Button>
        ))}
      </div>
      {!results.length && (
        <div role="status" className="p-4 text-center text-sm text-muted-foreground">
          没有匹配的命令
        </div>
      )}
      <div className="flex flex-wrap items-center gap-3 border-t px-2 pt-2 text-xs text-muted-foreground">
        <span>↑ ↓ 选择</span>
        <span>Enter 执行</span>
        <span>Esc 关闭</span>
        <Button type="button" variant="ghost" size="sm" className="ml-auto px-1" onClick={onHelp}>
          <Keyboard /> 快捷键
        </Button>
      </div>
    </>
  )
}
