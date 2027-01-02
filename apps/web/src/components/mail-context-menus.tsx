import * as React from "react"
import {
  Check,
  Forward,
  Inbox,
  Mail,
  MailCheck,
  PencilLine,
  Plus,
  RefreshCcw,
  Reply,
  ReplyAll,
  Search,
  Settings,
  ShieldCheck,
  Star,
  Tag,
  Trash2,
} from "lucide-react"
import { Button } from "@/components/ui/button"
import type { ExternalImapAccount, MailFolder, MailLabel, MailMessage } from "@/lib/api-types"
import { externalMirrorRole, externalMoveTargetAllowed } from "@/lib/external-organize"
import { uiText, useLanguage as useUiLanguage } from "@/lib/language"
import { labelDotColor, mailLabelMembership } from "@/lib/mail-format"
import { senderSearchQuery } from "@/lib/mail-search"
import { cn } from "@/lib/utils"

// 菜单和分组都可滚动，内描边可避免首末项的键盘焦点被裁掉。
const menuClass =
  "ui-popover-enter fixed z-[110] max-w-[calc(100vw-1rem)] overflow-y-auto rounded-xl border border-border bg-popover p-1 text-sm text-popover-foreground shadow-[var(--overlay-shadow)]"
const itemClass =
  "h-8 w-full justify-start gap-2.5 rounded-md px-2.5 py-1.5 text-left text-sm font-normal hover:bg-brand-soft hover:text-brand-strong focus-visible:bg-brand-soft focus-visible:text-brand-strong focus-visible:ring-1 focus-visible:ring-brand/60 focus-visible:ring-inset focus-visible:ring-offset-0 pointer-coarse:h-10"
const destructiveItemClass =
  "text-destructive hover:bg-destructive/10 hover:text-destructive focus-visible:bg-destructive/10 focus-visible:text-destructive focus-visible:ring-destructive/60"

export type MessageContextMenuState = { message: MailMessage; x: number; y: number }
export type SidebarContextMenuState = { item: MailMenuItem | null; x: number; y: number }

export type MailMenuItem =
  | {
      type: "starred"
      key: string
      label: string
      icon: React.ReactNode
      count: number
      order: number
    }
  | {
      type: "scheduled"
      key: string
      label: string
      icon: React.ReactNode
      count: number
      order: number
    }
  | {
      type: "sendQueue"
      key: string
      label: string
      icon: React.ReactNode
      count: number
      order: number
    }
  | {
      type: "folder"
      key: string
      folderId: string
      folderName: string
      label: string
      icon: React.ReactNode
      count: number
      custom: boolean
      order: number
    }

export function SidebarContextMenu({
  state,
  canOrganize,
  pending,
  onClose,
  onOpen,
  onRefresh,
  onRename,
  onCreateFolder,
  onDelete,
}: {
  state: SidebarContextMenuState
  canOrganize: boolean
  pending: boolean
  onClose: () => void
  onOpen: (item: MailMenuItem) => void
  onRefresh: () => void
  onRename: (item: MailMenuItem) => void
  onCreateFolder: () => void
  onDelete: (item: MailMenuItem) => void
}) {
  useUiLanguage()
  const menuRef = React.useRef<HTMLDivElement>(null)

  useContextMenuA11y(menuRef)
  const position = useContextMenuPosition(state.x, state.y, menuRef)

  const item = state.item
  const entries = sidebarMenuEntries(item, {
    canOrganize,
    pending,
    onOpen: () => item && onOpen(item),
    onRefresh,
    onRename: () => item && onRename(item),
    onCreateFolder,
    onDelete: () => item && onDelete(item),
  })
  return (
    <div
      ref={menuRef}
      className={cn(menuClass, "w-52")}
      style={{ left: position.x, top: position.y, maxHeight: `calc(100vh - ${position.y + 8}px)` }}
      onPointerDown={(event) => event.stopPropagation()}
      onContextMenu={(event) => event.preventDefault()}
      onKeyDown={(event) => handleContextMenuKeyDown(event, onClose)}
      role="menu"
      aria-label={uiText("文件夹操作")}
    >
      {entries.map((entry) => (
        <React.Fragment key={entry.key}>
          {entry.separatorBefore && (
            <div role="separator" className="mx-1 my-1 h-px bg-border/80" />
          )}
          <Button
            type="button"
            variant="ghost"
            role="menuitem"
            tabIndex={-1}
            disabled={entry.disabled}
            className={cn(itemClass, entry.destructive && destructiveItemClass)}
            onClick={entry.onSelect}
          >
            {entry.icon}
            {uiText(entry.label)}
          </Button>
        </React.Fragment>
      ))}
    </div>
  )
}

// 文件夹菜单的一份定义，同时喂给桌面右键的 fixed 菜单和触屏的 DropdownMenu，
// 避免「右键有删除、⋯里没有」这类两套菜单走偏。
type SidebarMenuEntry = {
  key: string
  label: string
  icon: React.ReactNode
  onSelect: () => void
  destructive?: boolean
  disabled?: boolean
  separatorBefore?: boolean
}

function sidebarMenuEntries(
  item: MailMenuItem | null,
  actions: {
    canOrganize: boolean
    pending: boolean
    onOpen: () => void
    onRefresh: () => void
    onRename: () => void
    onCreateFolder: () => void
    onDelete: () => void
  }
): SidebarMenuEntry[] {
  const entries: SidebarMenuEntry[] = item
    ? [
        {
          key: "open",
          label: "打开",
          icon: <Inbox className="h-4 w-4" />,
          onSelect: actions.onOpen,
        },
        {
          key: "refresh",
          label: "刷新",
          icon: <RefreshCcw className="h-4 w-4" />,
          onSelect: actions.onRefresh,
        },
      ]
    : []
  if (actions.canOrganize && item?.type === "folder" && item.custom) {
    entries.push({
      key: "rename",
      label: "重命名",
      icon: <PencilLine className="h-4 w-4" />,
      onSelect: actions.onRename,
      disabled: actions.pending,
    })
  }
  if (actions.canOrganize) {
    entries.push({
      key: "new-folder",
      label: "新建",
      icon: <Plus className="h-4 w-4" />,
      onSelect: actions.onCreateFolder,
    })
  }
  if (actions.canOrganize && item?.type === "folder" && item.custom) {
    entries.push({
      key: "delete",
      label: "删除",
      icon: <Trash2 className="h-4 w-4" />,
      onSelect: actions.onDelete,
      destructive: true,
      separatorBefore: true,
    })
  }
  return entries
}

export function LabelContextMenu({
  state,
  onClose,
  onCreate,
  onOpen,
  onRefresh,
  onRename,
  onDelete,
}: {
  state: { label: MailLabel | null; x: number; y: number }
  onClose: () => void
  onCreate: () => void
  onOpen: (label: MailLabel) => void
  onRefresh: () => void
  onRename: (label: MailLabel) => void
  onDelete: (label: MailLabel) => void
}) {
  useUiLanguage()
  const menuRef = React.useRef<HTMLDivElement>(null)

  useContextMenuA11y(menuRef)
  const position = useContextMenuPosition(state.x, state.y, menuRef)

  return (
    <div
      ref={menuRef}
      className={cn(menuClass, "w-48")}
      style={{ left: position.x, top: position.y, maxHeight: `calc(100vh - ${position.y + 8}px)` }}
      onPointerDown={(event) => event.stopPropagation()}
      onContextMenu={(event) => event.preventDefault()}
      onKeyDown={(event) => handleContextMenuKeyDown(event, onClose)}
      role="menu"
      aria-label={uiText("标签操作")}
    >
      {state.label && (
        <Button
          type="button"
          variant="ghost"
          role="menuitem"
          tabIndex={-1}
          className={itemClass}
          onClick={() => state.label && onOpen(state.label)}
        >
          <Tag className="h-4 w-4" />
          <span>{uiText("打开")}</span>
        </Button>
      )}
      {state.label && (
        <Button
          type="button"
          variant="ghost"
          role="menuitem"
          tabIndex={-1}
          className={itemClass}
          onClick={onRefresh}
        >
          <RefreshCcw className="h-4 w-4" />
          <span>{uiText("刷新")}</span>
        </Button>
      )}
      {state.label && (
        <Button
          type="button"
          variant="ghost"
          role="menuitem"
          tabIndex={-1}
          className={itemClass}
          onClick={() => state.label && onRename(state.label)}
        >
          <PencilLine className="h-4 w-4" />
          <span>{uiText("重命名")}</span>
        </Button>
      )}
      <Button
        type="button"
        variant="ghost"
        role="menuitem"
        tabIndex={-1}
        className={itemClass}
        onClick={onCreate}
      >
        <Plus className="h-4 w-4" />
        <span>{uiText("新建")}</span>
      </Button>
      {state.label && (
        <>
          <div role="separator" className="mx-1 my-1 h-px bg-border/80" />
          <Button
            type="button"
            variant="ghost"
            role="menuitem"
            tabIndex={-1}
            className={cn(itemClass, destructiveItemClass)}
            onClick={() => state.label && onDelete(state.label)}
          >
            <Trash2 className="h-4 w-4" />
            <span>{uiText("删除")}</span>
          </Button>
        </>
      )}
    </div>
  )
}

export function ExternalAccountContextMenu({
  state,
  onClose,
  onOpen,
  onRefresh,
  onSettings,
  onDelete,
}: {
  state: { account: ExternalImapAccount; x: number; y: number }
  onClose: () => void
  onOpen: () => void
  onRefresh: () => void
  onSettings: () => void
  onDelete: () => void
}) {
  useUiLanguage()
  const menuRef = React.useRef<HTMLDivElement>(null)

  useContextMenuA11y(menuRef)
  const position = useContextMenuPosition(state.x, state.y, menuRef)

  return (
    <div
      ref={menuRef}
      className={cn(menuClass, "w-52")}
      style={{ left: position.x, top: position.y, maxHeight: `calc(100vh - ${position.y + 8}px)` }}
      onPointerDown={(event) => event.stopPropagation()}
      onContextMenu={(event) => event.preventDefault()}
      onKeyDown={(event) => handleContextMenuKeyDown(event, onClose)}
      role="menu"
      aria-label={uiText("外部邮箱操作")}
    >
      <Button
        type="button"
        variant="ghost"
        role="menuitem"
        tabIndex={-1}
        className={itemClass}
        onClick={onOpen}
      >
        <Mail className="h-4 w-4" />
        <span>{uiText("打开收件箱")}</span>
      </Button>
      <Button
        type="button"
        variant="ghost"
        role="menuitem"
        tabIndex={-1}
        className={itemClass}
        onClick={onRefresh}
      >
        <RefreshCcw className="h-4 w-4" />
        <span>{uiText("刷新文件夹")}</span>
      </Button>
      <Button
        type="button"
        variant="ghost"
        role="menuitem"
        tabIndex={-1}
        className={itemClass}
        onClick={onSettings}
      >
        <Settings className="h-4 w-4" />
        <span>{uiText("在设置中管理")}</span>
      </Button>
      <div role="separator" className="mx-1 my-1 h-px bg-border/80" />
      <Button
        type="button"
        variant="ghost"
        role="menuitem"
        tabIndex={-1}
        className={cn(itemClass, destructiveItemClass)}
        onClick={onDelete}
      >
        <Trash2 className="h-4 w-4" />
        <span>{uiText("删除外部邮箱")}</span>
      </Button>
    </div>
  )
}

export function MessageContextMenu({
  state,
  folderLabel,
  folderIcons,
  labels,
  folders,
  externalRoles,
  canSend,
  canEditDrafts,
  canOrganize,
  canManageBlocked,
  canManageLabels,
  labelPending,
  onClose,
  onAction,
  onSearchSender,
  onMoveToFolder,
  onToggleLabel,
  onAllowSender,
}: {
  state: MessageContextMenuState
  onSearchSender: (query: string) => void
  folderLabel: (folder: MailFolder) => string
  folderIcons: Record<string, React.ReactNode>
  labels: MailLabel[]
  folders: MailFolder[]
  externalRoles: ReadonlySet<string>
  canSend: boolean
  canEditDrafts: boolean
  canOrganize: boolean
  canManageBlocked: boolean
  canManageLabels: boolean
  labelPending: boolean
  onClose: () => void
  onAction: (
    action:
      | "open"
      | "reply"
      | "replyAll"
      | "forward"
      | "read"
      | "star"
      | "archive"
      | "trash"
      | "spam"
      | "notspam"
      | "untrash"
      | "delete",
    message: MailMessage
  ) => void
  onMoveToFolder: (message: MailMessage, folderName: string) => void
  onToggleLabel: (message: MailMessage, label: MailLabel) => void
  onAllowSender: (message: MailMessage) => void
}) {
  useUiLanguage()
  const menuRef = React.useRef<HTMLDivElement>(null)

  useContextMenuA11y(menuRef)
  const position = useContextMenuPosition(state.x, state.y, menuRef)

  const { message } = state
  const draft = message.folder === "Drafts"
  const editDraft = draft && canEditDrafts
  const senderQuery = !draft && senderSearchQuery(message.from)
  const external = Boolean(message.externalAccountId)

  function item(
    label: string,
    icon: React.ReactNode,
    action: Parameters<typeof onAction>[0],
    destructive = false
  ) {
    return (
      <Button
        type="button"
        variant="ghost"
        role="menuitem"
        tabIndex={-1}
        className={cn(itemClass, destructive && destructiveItemClass)}
        onClick={() => onAction(action, message)}
      >
        {icon}
        <span>{uiText(label)}</span>
      </Button>
    )
  }
  function toggleLabel(label: MailLabel) {
    onToggleLabel(message, label)
    onClose()
  }
  function moveToFolder(folderName: string) {
    onMoveToFolder(message, folderName)
    onClose()
  }
  const hasLabel =
    canManageLabels && labels.length ? mailLabelMembership(message.labels, false) : null
  // 外部导入件的整理动作由后端按镜像角色解析；「移动到」会按实际角色过滤目标。
  const movableFolders = folders.filter((folder) => {
    if (folder.name === message.folder || folder.name === "Drafts") return false
    if (external)
      return externalMoveTargetAllowed(
        folder.role,
        externalRoles,
        externalMirrorRole(message.folder)
      )
    return true
  })

  return (
    <div
      ref={menuRef}
      className={cn(menuClass, "w-56")}
      style={{ left: position.x, top: position.y, maxHeight: `calc(100vh - ${position.y + 8}px)` }}
      onClick={(event) => event.stopPropagation()}
      onContextMenu={(event) => event.preventDefault()}
      onPointerDown={(event) => event.stopPropagation()}
      onKeyDown={(event) => handleContextMenuKeyDown(event, onClose)}
      role="menu"
      aria-label={uiText("邮件操作")}
    >
      {item(
        editDraft ? uiText("编辑草稿") : uiText("打开邮件"),
        editDraft ? <PencilLine className="h-4 w-4" /> : <Mail className="h-4 w-4" />,
        "open"
      )}
      {!draft && canSend && (
        <>
          {item(uiText("回复"), <Reply className="h-4 w-4" />, "reply")}
          {item(uiText("全部回复"), <ReplyAll className="h-4 w-4" />, "replyAll")}
          {item(uiText("转发"), <Forward className="h-4 w-4" />, "forward")}
        </>
      )}
      {senderQuery && (
        <Button
          type="button"
          variant="ghost"
          role="menuitem"
          tabIndex={-1}
          className={itemClass}
          title={senderQuery}
          onClick={() => {
            onClose()
            onSearchSender(senderQuery)
          }}
        >
          <Search className="h-4 w-4" />
          {uiText("搜索发件人地址")}
        </Button>
      )}
      {!draft && canOrganize && (
        <>
          <div role="separator" className="mx-1 my-1 h-px bg-border/80" />
          {item(
            message.isRead ? uiText("标为未读") : uiText("标为已读"),
            message.isRead ? <Mail /> : <MailCheck />,
            "read"
          )}
          {item(
            message.isStarred ? uiText("取消星标") : uiText("添加星标"),
            <Star className={cn("h-4 w-4", message.isStarred && "mail-star-active")} />,
            "star"
          )}
          {canManageBlocked && (
            <Button
              type="button"
              variant="ghost"
              role="menuitem"
              tabIndex={-1}
              className={itemClass}
              onClick={() => {
                onAllowSender(message)
                onClose()
              }}
            >
              <ShieldCheck className="h-4 w-4" />
              <span>{uiText("加入白名单")}</span>
            </Button>
          )}
        </>
      )}
      {!draft && canOrganize && movableFolders.length > 0 && (
        <>
          <div role="separator" className="mx-1 my-1 h-px bg-border/80" />
          <div role="group" aria-label={uiText("移动到")}>
            <div
              aria-hidden="true"
              className="px-2.5 pt-1 pb-1.5 text-xs font-semibold text-muted-foreground"
            >
              {uiText("移动到")}
            </div>
            <div className="max-h-44 overflow-y-auto">
              {movableFolders.map((folder) => (
                <Button
                  key={folder.id}
                  type="button"
                  variant="ghost"
                  role="menuitem"
                  tabIndex={-1}
                  className={itemClass}
                  onClick={() => moveToFolder(folder.name)}
                >
                  {folderIcons[(folder.role || "").toLowerCase()] || <Inbox className="h-4 w-4" />}
                  <span className="min-w-0 flex-1 truncate text-left">{folderLabel(folder)}</span>
                  {folder.totalCount > 0 && (
                    <span className="shrink-0 rounded bg-muted px-1.5 py-0.5 text-xs text-muted-foreground tabular-nums">
                      {uiText("{0}", [folder.totalCount])}
                    </span>
                  )}
                </Button>
              ))}
            </div>
          </div>
        </>
      )}
      {hasLabel && (
        <>
          <div role="separator" className="mx-1 my-1 h-px bg-border/80" />
          <div role="group" aria-label={uiText("标签")}>
            <div
              aria-hidden="true"
              className="px-2.5 pt-1 pb-1.5 text-xs font-semibold text-muted-foreground"
            >
              {uiText("标签")}
            </div>
            <div className="max-h-44 overflow-y-auto">
              {labels.map((label) => {
                const active = hasLabel(label)
                const colors = { backgroundColor: labelDotColor(label) }
                return (
                  <Button
                    key={label.id}
                    type="button"
                    variant="ghost"
                    role="menuitem"
                    tabIndex={-1}
                    className={cn(
                      itemClass,
                      active && "bg-brand-soft/60 font-medium text-brand-strong"
                    )}
                    disabled={labelPending}
                    onClick={() => toggleLabel(label)}
                  >
                    <span className="flex h-4 w-4 shrink-0 items-center justify-center">
                      <span
                        className="size-2.5 rounded-[2px] ring-1 ring-foreground/10 ring-inset"
                        style={{ backgroundColor: colors.backgroundColor }}
                      />
                    </span>
                    <span className="min-w-0 flex-1 truncate text-left">
                      {active ? uiText("移除 {0}", [label.name]) : label.name}
                    </span>
                    {active ? <Check className="ml-auto shrink-0 text-icon-selected" /> : null}
                  </Button>
                )
              })}
            </div>
          </div>
        </>
      )}
      {canOrganize && (
        <>
          <div role="separator" className="mx-1 my-1 h-px bg-border/80" />
          {item(uiText("删除"), <Trash2 className="h-4 w-4" />, "delete", true)}
        </>
      )}
    </div>
  )
}

function useContextMenuPosition(
  x: number,
  y: number,
  menuRef: React.RefObject<HTMLDivElement | null>
) {
  const padding = 8
  const [position, setPosition] = React.useState(() => ({
    x: Math.max(padding, x),
    y: Math.max(padding, y),
  }))
  const update = React.useCallback(() => {
    const menu = menuRef.current
    if (!menu) return
    // 不同菜单宽度和内容高度差异很大，按实际尺寸夹取，避免菜单超出右边缘，
    // 也避免较高的菜单被 312px 的固定估算压扁。
    const style = window.getComputedStyle(menu)
    const borderY =
      (Number.parseFloat(style.borderTopWidth) || 0) +
      (Number.parseFloat(style.borderBottomWidth) || 0)
    const width = menu.offsetWidth
    const height = Math.max(menu.offsetHeight, menu.scrollHeight + borderY)
    const maxX = Math.max(padding, window.innerWidth - width - padding)
    const maxY = Math.max(padding, window.innerHeight - height - padding)
    const next = {
      x: Math.min(Math.max(x, padding), maxX),
      y: Math.min(Math.max(y, padding), maxY),
    }
    setPosition((current) => (current.x === next.x && current.y === next.y ? current : next))
  }, [menuRef, x, y])
  React.useLayoutEffect(() => {
    update()
    const menu = menuRef.current
    if (!menu || typeof ResizeObserver === "undefined") return
    const observer = new ResizeObserver(update)
    observer.observe(menu)
    return () => observer.disconnect()
  }, [menuRef, update])
  return position
}

const contextMenuItemSelector = '[role="menuitem"]:not([disabled])'

// 自绘上下文菜单的键盘可达性：打开后焦点移进第一项，方向键/Home/End 在项之间
// 移动，Tab/Esc 关闭并把焦点还给打开它的元素。鼠标打开同样生效。
function useContextMenuA11y(menuRef: React.RefObject<HTMLDivElement | null>) {
  const focused = React.useRef<HTMLElement | null>(null)
  const previousItems = React.useRef<HTMLElement[]>([])
  React.useLayoutEffect(() => {
    const menu = menuRef.current
    if (!menu) return
    const items = Array.from(menu.querySelectorAll<HTMLElement>(contextMenuItemSelector))
    const previous = focused.current
    const active = document.activeElement
    // 目录更新可移除或禁用当前项；只接回丢失的焦点，不打断已移到别处的操作。
    if (
      previous &&
      !items.includes(previous) &&
      (active === null ||
        active === document.body ||
        active === document.documentElement ||
        active === previous)
    ) {
      const index = Math.max(0, previousItems.current.indexOf(previous))
      items[Math.min(index, items.length - 1)]?.focus({ preventScroll: true })
    }
    previousItems.current = items
  })
  React.useEffect(() => {
    const menu = menuRef.current
    if (!menu) return
    const previous = document.activeElement instanceof HTMLElement ? document.activeElement : null
    const items = () => Array.from(menu.querySelectorAll<HTMLElement>(contextMenuItemSelector))
    const rememberFocus = (event: FocusEvent) => {
      const target =
        event.target instanceof Element
          ? event.target.closest<HTMLElement>(contextMenuItemSelector)
          : null
      if (target && menu.contains(target)) focused.current = target
    }
    menu.addEventListener("focusin", rememberFocus)
    items()[0]?.focus({ preventScroll: true })
    return () => {
      menu.removeEventListener("focusin", rememberFocus)
      const active = document.activeElement
      const focusLost =
        active === null || active === document.body || active === document.documentElement
      if (previous && previous.isConnected && (focusLost || menu.contains(active))) {
        previous.focus({ preventScroll: true })
      }
    }
  }, [menuRef])
}

function handleContextMenuKeyDown(event: React.KeyboardEvent<HTMLDivElement>, onClose: () => void) {
  const items = Array.from(
    event.currentTarget.querySelectorAll<HTMLElement>(contextMenuItemSelector)
  )
  if (items.length === 0) return
  const activeIndex = items.indexOf(document.activeElement as HTMLElement)
  const focusAt = (next: number) => items[(next + items.length) % items.length]?.focus()
  switch (event.key) {
    case "ArrowDown":
      event.preventDefault()
      focusAt(activeIndex < 0 ? 0 : activeIndex + 1)
      break
    case "ArrowUp":
      event.preventDefault()
      focusAt(activeIndex < 0 ? items.length - 1 : activeIndex - 1)
      break
    case "Home":
      event.preventDefault()
      focusAt(0)
      break
    case "End":
      event.preventDefault()
      focusAt(items.length - 1)
      break
    case "Tab":
    case "Escape":
      event.preventDefault()
      onClose()
      break
  }
}
