import * as React from "react"
import { Check, Copy, Paperclip, Star } from "lucide-react"

import { Badge } from "@/components/ui/badge"
import { Button } from "@/components/ui/button"
import { Checkbox } from "@/components/ui/checkbox"
import { toast } from "@/hooks/use-toast"
import { useLocalDateContext } from "@/hooks/use-local-date-context"
import type { MailLabel, MailMessage } from "@/lib/api-types"
import {
  focusMailSearch,
  keyboardShortcut,
  shortcutBlocked,
  useSingleKeys,
} from "@/lib/keyboard-shortcuts"
import { uiText, useLanguage as useUiLanguage } from "@/lib/language"
import { copyToClipboard } from "@/lib/clipboard"
import {
  isContextMenuKey,
  isTouchContextMenu,
  type MailContextTrigger,
} from "@/lib/mail-context-trigger"
import { labelDotColor, senderPresentation } from "@/lib/mail-format"
import { mailRowSelectionAction } from "@/lib/mail-selection"
import { mailListPatterns, senderSearchQuery } from "@/lib/mail-search"

import { cn, formatDate, formatDateTime, formatListDate } from "@/lib/utils"
import { extractVerificationCode } from "@/lib/verification-code"

let graphemes: Intl.Segmenter | undefined
const numericPatterns = new WeakMap<RegExp, string | null>()

// 摘要只有一行，把靠后的首次命中移到可见区域。按字素边界截取，避免拆开表情和组合字符。
function snippetPrefix(prefix: string) {
  if (prefix.length <= 16) return prefix
  if (/^[ -~]+$/.test(prefix)) return "…" + prefix.slice(-8)
  if (!Intl.Segmenter) return "…" + Array.from(prefix).slice(-8).join("")
  graphemes ??= new Intl.Segmenter()
  const parts = graphemes.segment(prefix)
  let start = prefix.length
  for (let i = 0; i < 8 && start; i++) start = parts.containing(start - 1)!.index
  return start ? "…" + prefix.slice(start) : prefix
}

function highlightMatches(text: string, pattern?: RegExp, preview = false) {
  if (!text || !pattern) return text
  let digits = numericPatterns.get(pattern)
  if (digits === undefined) {
    digits = pattern.flags === "giu" && /^[0-9]+$/.test(pattern.source) ? pattern.source : null
    numericPatterns.set(pattern, digits)
  }
  // 只有单个数字字面量可以跳过正则，非零起点仍沿用 matchAll 的语义。
  const literal = pattern.lastIndex === 0 ? digits : null
  const matches = literal ? undefined : text.matchAll(pattern)
  const parts: React.ReactNode[] = []
  let offset = 0
  for (;;) {
    const match = matches?.next().value
    const index = literal ? text.indexOf(literal, offset) : (match?.index ?? -1)
    if (index < 0) break
    const value = literal ?? match![0]
    parts.push(
      preview && !offset ? snippetPrefix(text.slice(0, index)) : text.slice(offset, index),
      <mark
        key={index}
        className="rounded-sm bg-amber-200 text-amber-950 dark:bg-amber-400/30 dark:text-amber-100"
      >
        {value}
      </mark>
    )
    offset = index + value.length
    // 单字符搜索也不能让一个超长邮件头生成大量节点。
    if (parts.length >= 40) break
  }
  if (!offset) return text
  parts.push(text.slice(offset))
  return parts
}

// 发送任务的首列展示收件人。这个标签仅用于列表，不属于邮件的 From 头。
export type MessageRowData = MailMessage & {
  recipientLabel?: string
  deliveryStatusLabel?: string
  scheduledSnippetAt?: string
}

type MessageRowProps = {
  patterns?: ReturnType<typeof mailListPatterns>
  message: MessageRowData
  active: boolean
  checked: boolean
  scheduled?: boolean
  onCheckedChange: (checked: boolean, extend: boolean) => void
  rangeEnabled?: boolean
  selectionDisabled?: boolean
  onClick: () => void
  onContextMenu: (event: MailContextTrigger) => void
  onStar?: () => void
  canOrganize: boolean
  onLongPress?: (x: number, y: number) => void
}

// 长按菜单：计时器到点后置 fired，由随后的合成 click 消费，避免长按松手
// 同时触发「打开邮件」。
function useLongPressMenu(message: MessageRowData, onLongPress?: (x: number, y: number) => void) {
  const timer = React.useRef<number | undefined>(undefined)
  const origin = React.useRef({ x: 0, y: 0 })
  const fired = React.useRef(false)
  const latest = React.useRef(onLongPress)
  const enabled = !!onLongPress
  React.useLayoutEffect(() => {
    latest.current = onLongPress
  }, [onLongPress])
  const clear = () => {
    if (timer.current !== undefined) window.clearTimeout(timer.current)
    timer.current = undefined
  }
  // 同一 ID 可能在刷新后移入另一个文件夹。旧手势不能对新行打开菜单，
  // 也不能让松手时的合成 click 打开刚替换的邮件。
  React.useLayoutEffect(
    () => () => {
      if (timer.current !== undefined) fired.current = true
      clear()
    },
    [
      message.id,
      message.mailboxId,
      message.externalAccountId,
      message.folderId,
      message.folder,
      enabled,
    ]
  )
  return {
    handlesContextMenu: (event: React.MouseEvent) =>
      enabled && isTouchContextMenu(event, timer.current !== undefined || fired.current),
    handlers: {
      onTouchStart: (event: React.TouchEvent) => {
        // 第二根手指落下（双指缩放/双指点击）要取消尚未触发的长按计时器，
        // 否则计时器到点仍然弹菜单。只清 timer，不动 fired：菜单已经打开时
        // 再落第二指不能把「消费这次 click」的保护也清掉。
        if (event.touches.length !== 1) {
          clear()
          return
        }
        if (!enabled) return
        const target = event.target instanceof Element ? event.target : null
        if (target?.closest("button,a,input,textarea,[role=menu]")) return
        clear()
        fired.current = false
        const row = event.currentTarget
        const touch = event.touches[0]
        origin.current = { x: touch.clientX, y: touch.clientY }
        timer.current = window.setTimeout(() => {
          timer.current = undefined
          fired.current = true
          // inert 阻止新手势，但不会取消搜索开始前已排队的计时器。
          if (!row.isConnected || row.closest("[inert]")) return
          latest.current?.(origin.current.x, origin.current.y)
        }, 500)
      },
      onTouchMove: (event: React.TouchEvent) => {
        if (event.touches.length !== 1) {
          clear()
          return
        }
        if (!timer.current) return
        const touch = event.touches[0]
        if (Math.hypot(touch.clientX - origin.current.x, touch.clientY - origin.current.y) > 14) {
          clear()
        }
      },
      onTouchEnd: (event: React.TouchEvent) => {
        clear()
        if (fired.current) {
          event.preventDefault()
          // 这里不能清 fired：合成 click 在 touchend 之后才派发，提前清零会让
          // consumeClick() 永远返回 false，长按松手仍会打开邮件。交给
          // consumeClick() 或下一次 onTouchStart 清除。
        }
      },
      onTouchCancel: () => {
        clear()
        fired.current = false
      },
    },
    consumeClick: () => {
      if (!fired.current) return false
      fired.current = false
      return true
    },
  }
}

function rowContact(message: MessageRowData, pattern?: RegExp) {
  if (message.recipientLabel) {
    return { name: message.recipientLabel, title: message.recipientLabel, unmatched: false }
  }
  const { name, title } = senderPresentation(message)
  const nameMissed = Boolean(pattern && name.search(pattern) < 0)
  const address = nameMissed ? senderSearchQuery(message.from) : undefined
  const matchingAddress = address && pattern && address.search(pattern) >= 0 ? address : undefined
  return {
    name: matchingAddress || name,
    title,
    unmatched: nameMissed && !matchingAddress,
  }
}

// 行组件的派生展示值，桌面 MessageRow 与手机 CompactMessageRow 共用。
function useRowDerived(message: MessageRowData, pattern?: RegExp) {
  useUiLanguage()
  const visibleLabels = (message.labels || []).slice(0, 2)
  const hiddenLabelCount = Math.max((message.labels?.length || 0) - visibleLabels.length, 0)
  const stateLabel =
    message.deliveryStatusLabel ?? (message.isRead ? uiText("已读") : uiText("未读"))
  const snippet =
    message.scheduledSnippetAt !== undefined
      ? uiText("计划发送：{0}", [formatDateTime(message.scheduledSnippetAt)])
      : message.snippet
  const verificationCode =
    message.verificationCode || extractVerificationCode(message.subject, snippet)
  return {
    snippet,
    visibleLabels,
    hiddenLabelCount,
    contact: rowContact(message, pattern),
    stateLabel,
    verificationCode,
  }
}

// 行交互（长按菜单、键盘打开）桌面与手机共用，避免两处守卫逻辑漂移。
function useRowInteraction(
  {
    message,
    checked,
    onCheckedChange,
    rangeEnabled,
    selectionDisabled,
    canOrganize,
    onClick,
    onContextMenu,
    onLongPress,
  }: MessageRowProps,
  ariaLabel: string,
  singleKeys: boolean
) {
  const selectable = canOrganize && rangeEnabled

  const longPress = useLongPressMenu(message, onLongPress)
  const navigationKeys = "ArrowUp ArrowDown Home End" + (singleKeys ? " /" : "")
  return {
    role: "button" as const,
    tabIndex: 0,
    "aria-label": selectable && checked ? uiText("已选择") + " " + ariaLabel : ariaLabel,
    "aria-keyshortcuts":
      selectable && !selectionDisabled
        ? navigationKeys + (singleKeys ? " X" : "") + " Shift+X Shift+Space"
        : navigationKeys,
    "aria-description":
      selectable && !selectionDisabled
        ? singleKeys
          ? uiText(checked ? "已选择，按 X 取消选择" : "按 X 选择，按 Shift+空格连续选择")
          : uiText("按住 Shift 连续选择邮件")
        : undefined,

    ...longPress.handlers,
    onClick: (event: React.MouseEvent<HTMLDivElement>) => {
      if (event.currentTarget.closest("[inert]") || longPress.consumeClick()) return
      if (event.target instanceof Element && event.target.closest('[role="checkbox"]')) return
      const action = selectable && mailRowSelectionAction(event)
      if (action) {
        event.preventDefault()
        if (!selectionDisabled) onCheckedChange(!checked, action === "range")
        return
      }
      onClick()
    },
    onKeyDown: (event: React.KeyboardEvent<HTMLDivElement>) => {
      // 事件从星标/验证码按钮冒泡上来时不能抢 Enter/Space，否则按钮点了没反应。
      if (event.target !== event.currentTarget || event.defaultPrevented) return
      if (event.nativeEvent.isComposing || event.nativeEvent.keyCode === 229) return
      if (event.currentTarget.closest("[inert]")) return
      if (isContextMenuKey(event)) {
        if (!event.repeat) onContextMenu(event)
        return
      }
      if (event.key === "/" && keyboardShortcut(event.nativeEvent) === "search") {
        if (!singleKeys || shortcutBlocked(event.nativeEvent)) return
        const search = event.currentTarget
          .closest("[data-mail-list]")
          ?.querySelector<HTMLInputElement>("[data-mail-search]")
        focusMailSearch(event.nativeEvent, search)
        return
      }
      const action = selectable && mailRowSelectionAction(event)
      if (action) {
        if (action === "toggle" && !singleKeys) return
        event.preventDefault()
        if (!event.repeat && !selectionDisabled) onCheckedChange(!checked, action === "range")
        return
      }
      if (event.key === " " && (event.altKey || event.ctrlKey || event.metaKey || event.shiftKey))
        return

      if (event.key === "Enter" || event.key === " ") {
        event.preventDefault()
        if (!event.repeat) onClick()
        return
      }
      // 方向键只移动焦点，不打开邮件或触发自动已读。
      if (event.altKey || event.ctrlKey || event.metaKey || event.shiftKey) return
      if (!["ArrowUp", "ArrowDown", "Home", "End"].includes(event.key)) return
      const row = event.currentTarget
      const rows = row.parentElement?.querySelectorAll<HTMLElement>(":scope > [data-mail-row-id]")
      if (!rows?.length) return
      event.preventDefault()
      const index = Array.prototype.indexOf.call(rows, row)
      if (event.key === "ArrowUp" && index === 0) {
        row
          .closest("[data-mail-list]")
          ?.querySelector<HTMLInputElement>("[data-mail-search]")
          ?.focus({ preventScroll: true })

        return
      }
      const target =
        event.key === "Home"
          ? rows[0]
          : event.key === "End"
            ? rows[rows.length - 1]
            : rows[index + (event.key === "ArrowDown" ? 1 : -1)]
      target?.focus({ preventScroll: true })
      target?.scrollIntoView({ block: "nearest" })
    },
    onContextMenu: (event: React.MouseEvent<HTMLDivElement>) => {
      if (event.currentTarget.closest("[inert]")) return
      if (longPress.handlesContextMenu(event)) {
        event.preventDefault()
        event.stopPropagation()
        return
      }
      onContextMenu(event)
    },
  }
}

function MessageCheckbox({
  checked,
  singleKeys,
  rangeEnabled,
  selectionDisabled,
  onCheckedChange,
  className,
}: Pick<MessageRowProps, "checked" | "rangeEnabled" | "selectionDisabled" | "onCheckedChange"> & {
  className: string
  singleKeys: boolean
}) {
  return (
    <Checkbox
      aria-label={uiText("选择邮件")}
      disabled={selectionDisabled}
      title={
        rangeEnabled
          ? uiText("选择邮件") +
            (singleKeys ? " (X)" : "") +
            " · " +
            uiText("按住 Shift 连续选择邮件")
          : undefined
      }

      aria-keyshortcuts={rangeEnabled ? "Shift+Space" : undefined}
      className={className}
      checked={checked}
      onCheckedChange={(value) => onCheckedChange(value === true, false)}
      onKeyDown={(event) => {
        if (rangeEnabled && event.shiftKey && event.key === " ") {
          event.preventDefault()
          if (!event.repeat) onCheckedChange(!checked, true)
        }
      }}
      onClick={(event) => {
        event.stopPropagation()
        if (rangeEnabled && event.shiftKey) {
          // 阻止 Radix 再执行一次单行切换，避免覆盖区间起点。
          event.preventDefault()
          onCheckedChange(!checked, true)
        }
      }}
    />
  )
}

const MessageStarButton = React.memo(function MessageStarButton({
  starred,
  onStar,
  compact = false,
}: {
  starred: boolean
  onStar: () => void
  compact?: boolean
}) {
  return (
    <Button
      type="button"
      variant="ghost"
      size="icon"
      aria-label={starred ? uiText("取消星标") : uiText("添加星标")}
      aria-pressed={starred}
      className={cn(
        "mail-star-hover size-8 transition focus-visible:ring-inset focus-visible:ring-offset-0",
        // 普通行的时间栏高 24px，按钮上下各伸出 4px，保持与骨架行对齐。
        !compact && "-my-1",
        !compact &&
          !starred &&
          "opacity-0 group-hover:opacity-100 pointer-coarse:opacity-100 focus-visible:opacity-100"
      )}
      onClick={(event) => {
        event.stopPropagation()
        onStar()
      }}
    >
      <Star aria-hidden="true" className={starred ? "mail-star-active" : undefined} />
    </Button>
  )
})

function rowSurface(active: boolean, checked: boolean) {
  if (active) return "bg-brand-soft"
  if (checked) return "bg-brand-soft/70 hover:bg-brand-soft"
  return "bg-card hover:bg-accent/70"
}

const unreadDotClass =
  "after:pointer-events-none after:absolute after:left-1/2 after:top-1/2 after:size-1.5 after:-translate-x-1/2 after:-translate-y-1/2 after:rounded-full after:transition-colors after:content-['']"

export function CompactMessageRow({
  message,
  patterns,
  active,
  checked,
  scheduled,
  onCheckedChange,
  rangeEnabled,
  onClick,
  onContextMenu,
  onStar,
  canOrganize,
  onLongPress,
  selectionDisabled,
}: MessageRowProps) {
  const {
    snippet: snippetText,
    visibleLabels,
    hiddenLabelCount,
    contact,
    stateLabel,
    verificationCode,
  } = useRowDerived(message, patterns?.sender)
  const receivedAtLabel = formatDate(message.receivedAt)
  const snippet = highlightMatches(snippetText, patterns?.snippet, true)
  const singleKeys = useSingleKeys()
  const rowInteraction = useRowInteraction(
    {
      message,
      active,
      checked,
      onCheckedChange,
      canOrganize,
      rangeEnabled,
      selectionDisabled,
      onClick,
      onContextMenu,
      onLongPress,
    },
    `${contact.name} ${message.subject} ${stateLabel}`.trim(),
    singleKeys
  )

  return (
    <div
      {...rowInteraction}
      data-mail-row-id={message.id}
      data-active={active ? "true" : undefined}
      className={cn(
        "mail-list-row mail-focus-row relative cursor-pointer select-none border-b border-border/70 px-3 py-2.5 text-sm transition-colors [-webkit-touch-callout:none] focus-visible:outline-none sm:px-4 @xl/mail:grid @xl/mail:grid-cols-[24px_min(20%,14rem)_minmax(0,1fr)_auto] @xl/mail:items-center @xl/mail:gap-3 @xl/mail:py-2",
        rowSurface(active, checked)
      )}
    >
      <div className="flex gap-3 @xl/mail:contents">
        <div
          className={cn(
            "relative flex min-h-4 w-4 shrink-0 flex-col items-center self-stretch @xl/mail:self-center",
            unreadDotClass,
            message.isRead
              ? "after:bg-transparent"
              : "after:bg-brand after:ring-2 after:ring-brand/10",
            canOrganize && "@xl/mail:after:left-[calc(100%+10px)]"
          )}
        >
          {canOrganize && (
            <MessageCheckbox
              checked={checked}
              singleKeys={singleKeys}
              rangeEnabled={rangeEnabled}
              selectionDisabled={selectionDisabled}
              onCheckedChange={onCheckedChange}
              className="mt-0.5 shrink-0 @xl/mail:mt-0"
            />
          )}
        </div>
        <div className="min-w-0 flex-1 @xl/mail:contents">
          <div className="flex min-w-0 items-center justify-between gap-2 @xl/mail:block">
            <div
              className={cn(
                "min-w-0 truncate",
                message.isRead ? "font-medium text-foreground/80" : "font-semibold text-foreground"
              )}
              title={contact.title}
            >
              {contact.unmatched ? contact.name : highlightMatches(contact.name, patterns?.sender)}
            </div>
            <div className="flex shrink-0 items-center gap-1 @xl/mail:hidden">
              <span
                className={cn(
                  "text-xs tabular-nums",
                  message.isRead ? "text-muted-foreground" : "font-medium text-brand-strong"
                )}
              >
                {receivedAtLabel}
              </span>
              {onStar && <MessageStarButton compact starred={message.isStarred} onStar={onStar} />}
            </div>
          </div>
          <div className="mt-1 flex min-w-0 flex-wrap items-center gap-x-2 gap-y-1 @xl/mail:mt-0">
            <span
              className={cn(
                "flex min-w-0 max-w-full flex-[1_1_8rem] items-center gap-1.5",
                verificationCode && "@xl/mail:grid @xl/mail:basis-64 @xl/mail:gap-y-0.5",
                verificationCode &&
                  (message.hasAttachments
                    ? "@xl/mail:grid-cols-[minmax(0,1fr)_auto_auto]"
                    : "@xl/mail:grid-cols-[minmax(0,1fr)_auto]")
              )}
            >
              <span className={cn("truncate", message.isRead ? "font-normal" : "font-semibold")}>
                {highlightMatches(message.subject, patterns?.subject)}
              </span>
              {message.hasAttachments && (
                <Paperclip className="size-3.5 shrink-0 text-icon-muted" />
              )}
              {verificationCode && (
                <VerificationCodeChip key={verificationCode} code={verificationCode} />
              )}
              {snippetText && (
                <span
                  className={cn(
                    "hidden min-w-0 flex-1 truncate text-[13px] text-muted-foreground @xl/mail:block",
                    verificationCode ? "col-span-full" : "has-[mark]:min-w-[40%]"
                  )}
                >
                  {snippet}
                </span>
              )}
            </span>
            {(!!message.mailboxAddress ||
              (message.threadCount || 0) > 1 ||
              scheduled ||
              visibleLabels.length > 0 ||
              hiddenLabelCount > 0) && (
              <div className="flex min-w-0 max-w-full flex-wrap items-center gap-1 empty:hidden">
                {message.mailboxAddress && (
                  <span
                    className="max-w-32 truncate rounded bg-muted px-1.5 py-0.5 text-[11px] text-muted-foreground"
                    title={message.mailboxAddress}
                  >
                    {message.mailboxAddress}
                  </span>
                )}
                {(message.threadCount || 0) > 1 && (
                  <Badge
                    variant="outline"
                    className="h-5 shrink-0 rounded-md px-1.5 text-[11px] font-normal text-muted-foreground"
                    title={uiText("会话邮件数")}
                  >
                    {uiText("会话 {0} 封", [message.threadCount || 0])}
                  </Badge>
                )}
                {scheduled && (
                  <Badge
                    variant="warning"
                    className="h-5 shrink-0 rounded-md px-1.5 text-[11px] font-normal"
                  >
                    {uiText("已定时")}
                  </Badge>
                )}
                {visibleLabels.map((label) => (
                  <MailLabelBadge key={label.id} label={label} />
                ))}
                {hiddenLabelCount > 0 && (
                  <Badge
                    variant="outline"
                    className="h-5 shrink-0 rounded-md px-1.5 text-[11px] font-normal text-muted-foreground"
                  >
                    +{uiText("{0}", [hiddenLabelCount])}
                  </Badge>
                )}
              </div>
            )}
          </div>
          <div className="mt-1.5 flex min-h-5 items-center gap-2 text-[13px] text-muted-foreground empty:hidden @xl/mail:hidden">
            {snippetText && <span className="min-w-0 flex-1 truncate">{snippet}</span>}
          </div>
        </div>
      </div>
      <div className="hidden items-center justify-end gap-2 @xl/mail:flex">
        <div
          className={cn(
            "shrink-0 text-right text-xs tabular-nums",
            message.isRead ? "text-muted-foreground" : "font-medium text-brand-strong"
          )}
        >
          {receivedAtLabel}
        </div>
        {onStar && <MessageStarButton compact starred={message.isStarred} onStar={onStar} />}
      </div>
    </div>
  )
}

// 验证码徽标：等宽数字和操作图标，宽窄布局均可直接复制。
const VerificationCodeChip = React.memo(function VerificationCodeChip({ code }: { code: string }) {
  useUiLanguage()
  const [copied, setCopied] = React.useState(false)
  const timer = React.useRef<number | undefined>(undefined)
  const attempt = React.useRef(0)
  React.useEffect(
    () => () => {
      attempt.current++
      window.clearTimeout(timer.current)
    },
    []
  )
  return (
    <Button
      type="button"
      variant="ghost"
      size="sm"
      data-copied={copied ? "true" : undefined}
      aria-label={copied ? uiText("已复制") : uiText("复制验证码")}
      className={cn(
        "verification-code-chip group/code relative h-[22px] min-w-0 max-w-full shrink-0 cursor-pointer touch-manipulation gap-1.5 rounded-md px-2 py-0 text-[13px] shadow-none hover:shadow-none active:bg-accent/70 [&_svg]:size-3",
        copied
          ? "border-success-border bg-success-soft text-success-strong hover:bg-success-soft hover:text-success-strong dark:text-success"
          : "border-brand/20 bg-brand-soft/70 text-brand-strong hover:border-brand/40 hover:bg-brand-soft hover:text-brand-strong"
      )}
      title={copied ? uiText("已复制") : uiText("点击复制验证码")}
      onClick={async (event) => {
        // 触屏滑动可能从验证码上开始。等实际点击后再写，键盘与指针共用一次操作。
        event.stopPropagation()
        const current = ++attempt.current
        window.clearTimeout(timer.current)
        setCopied(false)
        const ok = await copyToClipboard(code)
        if (attempt.current !== current) return
        if (!ok) {
          toast({ title: uiText("复制失败"), variant: "destructive" })
          return
        }
        setCopied(true)
        timer.current = window.setTimeout(() => setCopied(false), 1400)
      }}
    >
      <code className="block truncate font-mono text-[13px] font-semibold leading-5 tracking-wide tabular-nums">
        {code}
      </code>
      {copied ? (
        <Check aria-hidden="true" className="text-success-strong dark:text-success" />
      ) : (
        <Copy
          aria-hidden="true"
          className="text-icon-muted transition-colors group-hover/code:text-icon-hover group-focus-visible/code:text-icon-hover"
        />
      )}
    </Button>
  )
})

export function MessageRow({
  message,
  patterns,
  active,
  checked,
  scheduled,
  onCheckedChange,
  rangeEnabled,
  onClick,
  onContextMenu,
  onStar,
  canOrganize,
  onLongPress,
  selectionDisabled,
}: MessageRowProps) {
  const { snippet, visibleLabels, hiddenLabelCount, contact, stateLabel, verificationCode } =
    useRowDerived(message, patterns?.sender)
  const singleKeys = useSingleKeys()
  const rowInteraction = useRowInteraction(
    {
      message,
      active,
      checked,
      onCheckedChange,
      canOrganize,
      rangeEnabled,
      selectionDisabled,
      onClick,
      onContextMenu,
      onLongPress,
    },
    `${contact.name} ${message.subject} ${stateLabel}`.trim(),
    singleKeys
  )

  return (
    <div
      {...rowInteraction}
      data-mail-row-id={message.id}
      aria-current={active || undefined}
      data-active={active ? "true" : undefined}
      className={cn(
        "mail-list-row group relative w-full cursor-pointer select-none border-b border-border/70 px-2 py-2.5 transition-colors mail-focus-row [-webkit-touch-callout:none] focus-visible:outline-none @xs/mail:px-3 @sm/mail:px-4",
        rowSurface(active, checked)
      )}
    >
      <div className="relative z-10 flex items-start gap-2 @xs/mail:gap-3">
        <div
          className={cn(
            "relative flex min-h-4 w-4 shrink-0 flex-col items-center self-stretch pt-0.5",
            unreadDotClass,
            message.isRead
              ? "after:bg-transparent"
              : "after:bg-brand after:ring-2 after:ring-brand/10"
          )}
        >
          {canOrganize && (
            <MessageCheckbox
              checked={checked}
              singleKeys={singleKeys}
              rangeEnabled={rangeEnabled}
              selectionDisabled={selectionDisabled}
              onCheckedChange={onCheckedChange}
              className={cn(
                "hidden h-4 w-4 transition-opacity focus-visible:opacity-100 md:block",
                checked
                  ? "opacity-100"
                  : "opacity-0 group-hover:opacity-100 pointer-coarse:opacity-100"
              )}
            />
          )}
        </div>
        <div className="min-w-0 flex-1">
          <div className="mb-1 flex flex-wrap items-center justify-between gap-x-1.5 gap-y-1">
            <div className="flex min-w-0 flex-[1_1_3.5rem] items-center gap-1.5">
              <span
                className={cn(
                  "truncate text-sm",
                  message.isRead
                    ? "font-medium text-foreground/80"
                    : "font-semibold text-foreground"
                )}
                title={contact.title}
              >
                {contact.unmatched
                  ? contact.name
                  : highlightMatches(contact.name, patterns?.sender)}
              </span>
              {message.hasAttachments && (
                <Paperclip className="size-3.5 shrink-0 text-icon-muted" />
              )}
            </div>
            <div className="ml-auto flex min-h-6 max-w-full shrink-0 items-center justify-end gap-1">
              <span
                className={cn(
                  "truncate text-right text-xs tabular-nums",
                  message.isRead ? "text-muted-foreground" : "font-medium text-brand-strong"
                )}
              >
                {formatListDate(message.receivedAt)}
              </span>
              {onStar && <MessageStarButton starred={message.isStarred} onStar={onStar} />}
            </div>
          </div>
          <div className="mb-1 flex items-center gap-1.5 text-sm leading-5">
            <span className={cn("truncate", message.isRead ? "font-normal" : "font-semibold")}>
              {highlightMatches(message.subject, patterns?.subject)}
            </span>
            {scheduled && (
              <Badge
                variant="warning"
                className="h-5 shrink-0 rounded px-1.5 text-[11px] font-normal"
              >
                {uiText("已定时")}
              </Badge>
            )}
          </div>
          <div className="flex flex-wrap items-center gap-x-2 gap-y-1">
            <div className="mail-list-row-preview flex min-w-0 flex-[1_1_6rem] items-center gap-2 text-[13px] leading-[18px] text-muted-foreground empty:hidden">
              {verificationCode && (
                <VerificationCodeChip key={verificationCode} code={verificationCode} />
              )}
              {snippet && (
                <span className="min-w-0 truncate">
                  {highlightMatches(snippet, patterns?.snippet, true)}
                </span>
              )}
            </div>
            {(!!message.mailboxAddress || visibleLabels.length > 0 || hiddenLabelCount > 0) && (
              <div className="flex min-w-0 max-w-full flex-wrap items-center gap-1 empty:hidden">
                {message.mailboxAddress && (
                  <span
                    className="max-w-32 truncate rounded bg-muted px-1.5 py-0.5 text-[11px] text-muted-foreground"
                    title={message.mailboxAddress}
                  >
                    {message.mailboxAddress}
                  </span>
                )}
                {visibleLabels.map((label) => (
                  <MailLabelBadge key={label.id} label={label} />
                ))}
                {hiddenLabelCount > 0 && (
                  <span className="text-[11px] text-muted-foreground">
                    +{uiText("{0}", [hiddenLabelCount])}
                  </span>
                )}
              </div>
            )}
          </div>
        </div>
      </div>
    </div>
  )
}

const MailLabelBadge = React.memo(function MailLabelBadge({ label }: { label: MailLabel }) {
  useUiLanguage()

  return (
    <Badge
      variant="outline"
      title={label.name}
      className="h-5 min-w-0 max-w-full gap-1 rounded-md bg-muted/40 px-1.5 text-[11px] font-normal"
    >
      <span
        className="size-2 shrink-0 rounded-[2px] ring-1 ring-foreground/10 ring-inset"
        style={{ backgroundColor: labelDotColor(label) }}
      />
      <span className="max-w-20 truncate">{label.name}</span>
    </Badge>
  )
})

type RowActions = {
  onToggleSelected: (id: string, checked: boolean, extend: boolean) => void
  onSelect: (id: string) => void
  onContextMenu: (event: MailContextTrigger, message: MailMessage) => void
  onLongPressMenu?: (x: number, y: number, message: MailMessage) => void
  onStar?: (message: MailMessage) => void
}

// 不忽略回调做自定义比较。列表共享一份最近提交的操作，切换邮箱和权限后
// 长按、右键及星标始终使用当前视图的处理函数。
export function MessageRows({
  messages,
  compact = false,
  searchQuery = "",
  structuredSearch = true,

  selectedId,
  selectedIds,
  scheduledDraftIds,
  canOrganize,
  selectionDisabled,
  ...actions
}: RowActions & {
  messages: MessageRowData[]
  compact?: boolean
  searchQuery?: string
  structuredSearch?: boolean

  selectedId: string | null
  selectedIds: string[]
  scheduledDraftIds: ReadonlySet<string>
  canOrganize: boolean
  selectionDisabled?: boolean
}) {
  const patterns = React.useMemo(
    () => mailListPatterns(searchQuery, structuredSearch),
    [searchQuery, structuredSearch]
  )
  const canStar = !!actions.onStar
  const canLongPress = !!actions.onLongPressMenu
  const handlers = React.useRef(actions)
  React.useLayoutEffect(() => {
    handlers.current = actions
  })
  const today = useLocalDateContext()
  return React.useMemo(() => {
    const checked = new Set(selectedIds)
    return messages.map((message) => (
      <ListMessageRow
        key={message.id}
        today={today}
        patterns={patterns}

        message={message}
        compact={compact}
        active={selectedId === message.id}
        checked={checked.has(message.id)}
        scheduled={scheduledDraftIds.has(message.id)}
        canOrganize={canOrganize}
        selectionDisabled={selectionDisabled}
        canStar={canStar}
        canLongPress={canLongPress}

        handlers={handlers}
      />
    ))
  }, [
    messages,
    patterns,

    selectedIds,
    selectedId,
    scheduledDraftIds,
    compact,
    canOrganize,
    selectionDisabled,
    canStar,
    canLongPress,

    today,
  ])
}

const ListMessageRow = React.memo(function ListMessageRow({
  compact,
  message,
  patterns,

  handlers,
  active,
  checked,
  scheduled,
  canOrganize,
  selectionDisabled,
  canStar,
  canLongPress,
}: Pick<
  MessageRowProps,
  "patterns" | "message" | "active" | "checked" | "scheduled" | "canOrganize" | "selectionDisabled"
> & {
  compact: boolean
  canStar: boolean
  canLongPress: boolean
  today: string
  handlers: React.RefObject<RowActions>
}) {
  const onStar = React.useCallback(() => handlers.current.onStar?.(message), [handlers, message])
  const Row = compact ? CompactMessageRow : MessageRow
  return (
    <Row
      patterns={patterns}
      message={message}
      active={active}
      checked={checked}
      scheduled={scheduled}
      canOrganize={canOrganize}
      rangeEnabled
      selectionDisabled={selectionDisabled}
      onCheckedChange={(value, extend) =>
        handlers.current.onToggleSelected(message.id, value, extend)
      }
      onClick={() => handlers.current.onSelect(message.id)}
      onContextMenu={(event) => handlers.current.onContextMenu(event, message)}
      onLongPress={
        canLongPress ? (x, y) => handlers.current.onLongPressMenu?.(x, y, message) : undefined
      }
      onStar={canStar ? onStar : undefined}
    />
  )
})
