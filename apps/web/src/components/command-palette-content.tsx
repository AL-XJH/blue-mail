import * as React from "react"
import { Keyboard, Mail, PencilLine, Search, Settings } from "lucide-react"
import { useMatch, useNavigate } from "react-router-dom"

import { KeyboardShortcuts } from "@/components/keyboard-shortcuts"
import type { MailCommands } from "./command-palette"
import { Button } from "@/components/ui/button"
import { DialogTitle } from "@/components/ui/dialog"
import { Input } from "@/components/ui/input"
import { createCommandSearch } from "@/lib/command-palette"
import { cn, isComposing } from "@/lib/utils"

type PaletteCommand = {
  id: string
  label: string
  aliases: string[]
  icon: React.ReactNode
  run: () => void
}

type PaletteView = "commands" | "help"

export default function PaletteContent({
  dialog,
  view,
  setView,
  mail,
  singleKeys,
  onSingleKeysChange,
}: {
  dialog: React.RefObject<HTMLDivElement | null>
  view: PaletteView
  setView: (view: PaletteView | null) => void
  mail?: MailCommands
  singleKeys: boolean
  onSingleKeysChange: (enabled: boolean) => void
}) {
  // 初次挂载时 Radix 负责聚焦。异步内容替换占位或切换视图后重新聚焦首个控件。
  React.useLayoutEffect(() => {
    const panel = dialog.current
    if (
      panel &&
      (panel.contains(document.activeElement) || document.activeElement === document.body)
    )
      panel.querySelector<HTMLElement>("input, button")?.focus()
  }, [dialog, view])
  return view === "help" ? (
    <KeyboardShortcuts
      canCompose={!!mail?.onCompose}
      canSearch={!!mail?.searchInput?.current}
      singleKeys={singleKeys}
      onSingleKeysChange={onSingleKeysChange}
      onBack={() => setView("commands")}
    />
  ) : (
    <CommandSearch
      mail={mail}
      singleKeys={singleKeys}
      onClose={() => setView(null)}
      onHelp={() => setView("help")}
    />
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
  const profile = useMatch("/profile") !== null
  const listId = React.useId()
  const [query, setQuery] = React.useState("")
  const [selection, setSelection] = React.useState<string>()
  const commands = React.useMemo(() => {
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
        id: item.type + ":" + (item.type === "folder" ? item.folderName : item.key),
        label: item.label,
        aliases: [item.type === "folder" ? item.folderName : item.type, "文件夹", "folder"],
        icon: item.icon,
        run: () => mail?.onOpen(item),
      })
    }
    return commands
  }, [mail, navigate, onHelp, profile])
  const search = React.useMemo(() => createCommandSearch(commands), [commands])
  const results = React.useMemo(() => search(query), [search, query])
  const selectedIndex = selection ? results.findIndex((entry) => entry.id === selection) : 0
  if (selectedIndex < 0) setSelection(undefined)
  const index = Math.max(0, selectedIndex)
  const active = results[index]
  const activeId = active ? listId + "-" + index : undefined
  React.useLayoutEffect(() => {
    if (activeId) document.getElementById(activeId)?.scrollIntoView?.({ block: "nearest" })
  }, [activeId, query])

  const execute = React.useCallback(
    (command: PaletteCommand) => {
      if (command.id !== "help") onClose()
      command.run()
    },
    [onClose]
  )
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
      <DialogTitle className="px-2 pt-1 text-sm">命令面板</DialogTitle>
      <div className="group/search relative">
        <Search
          aria-hidden="true"
          className="pointer-events-none absolute left-3 top-1/2 size-4 -translate-y-1/2 text-icon-muted transition-colors group-hover/search:text-icon-hover group-focus-within/search:text-icon-hover"
        />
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
          <CommandOption
            key={entry.id}
            id={listId + "-" + i}
            command={entry}
            selected={i === index}
            singleKeys={singleKeys}
            onExecute={execute}
          />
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

const CommandOption = React.memo(function CommandOption({
  id,
  command,
  selected,
  singleKeys,
  onExecute,
}: {
  id: string
  command: PaletteCommand
  selected: boolean
  singleKeys: boolean
  onExecute: (command: PaletteCommand) => void
}) {
  return (
    <Button
      id={id}
      type="button"
      variant="ghost"
      role="option"
      aria-selected={selected}
      tabIndex={-1}
      className={cn(
        "w-full justify-start gap-3 px-3 text-sm",
        selected && "bg-accent text-accent-foreground"
      )}
      onMouseDown={(event) => event.preventDefault()}
      onClick={() => onExecute(command)}
    >
      {command.icon}
      <span className="truncate">{command.label}</span>
      {singleKeys && (command.id === "compose" || command.id === "help") && (
        <kbd className="ml-auto text-xs text-muted-foreground">
          {command.id === "compose" ? "C" : "?"}
        </kbd>
      )}
    </Button>
  )
})
