import * as React from "react"
import { Check, Copy, Paperclip, Star } from "lucide-react"

import { Badge } from "@/components/ui/badge"
import { Button } from "@/components/ui/button"
import { Checkbox } from "@/components/ui/checkbox"
import { toast } from "@/hooks/use-toast"
import type { MailLabel, MailMessage } from "@/lib/api-types"
import { uiText, useLanguage as useUiLanguage } from "@/lib/language"
import { copyToClipboard } from "@/lib/clipboard"
import { labelDotColor, senderDisplayName, senderTitle } from "@/lib/mail-format"
import { mailRowSelectionAction } from "@/lib/mail-selection"
import { senderSearchQuery } from "@/lib/mail-search"
import { cn, formatDate, formatListDate } from "@/lib/utils"
import { extractVerificationCode } from "@/lib/verification-code"

type MessageRowProps = {
  message: MailMessage
  highlight?: RegExp
  active: boolean
  checked: boolean
  scheduled?: boolean
  onCheckedChange: (checked: boolean, extend: boolean) => void
  rangeEnabled?: boolean
  selectionDisabled?: boolean
  onClick: () => void
  onContextMenu: (event: React.MouseEvent) => void
  onStar?: () => void
  canOrganize: boolean
  onLongPress?: (x: number, y: number) => void
}

// 长按菜单：计时器到点后置 fired，由随后的合成 click 消费，避免长按松手
// 同时触发「打开邮件」。
function useLongPressMenu(onLongPress?: (x: number, y: number) => void) {
  const timer = React.useRef<number | undefined>(undefined)
  const origin = React.useRef({ x: 0, y: 0 })
  const fired = React.useRef(false)
  const clear = () => {
    if (timer.current !== undefined) window.clearTimeout(timer.current)
    timer.current = undefined
  }
  React.useEffect(() => () => clear(), [])
  return {
    handlers: {
      onTouchStart: (event: React.TouchEvent) => {
        // 第二根手指落下（双指缩放/双指点击）要取消尚未触发的长按计时器，
        // 否则计时器到点仍然弹菜单。只清 timer，不动 fired：菜单已经打开时
        // 再落第二指不能把「消费这次 click」的保护也清掉。
        if (event.touches.length !== 1) {
          clear()
          return
        }
        if (!onLongPress) return
        const target = event.target instanceof Element ? event.target : null
        if (target?.closest("button,a,input,textarea,[role=menu]")) return
        clear()
        fired.current = false
        const touch = event.touches[0]
        origin.current = { x: touch.clientX, y: touch.clientY }
        timer.current = window.setTimeout(() => {
          fired.current = true
          onLongPress(origin.current.x, origin.current.y)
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

// 行组件的派生展示值，桌面 MessageRow 与手机 CompactMessageRow 共用。
function useRowDerived(message: MailMessage, highlight?: RegExp) {
  useUiLanguage()
  const visibleLabels = (message.labels || []).slice(0, 2)
  const hiddenLabelCount = Math.max((message.labels?.length || 0) - visibleLabels.length, 0)
  const name = senderDisplayName(message)
  const address =
    highlight && name.search(highlight) < 0 ? senderSearchQuery(message.from) : undefined
  const senderName = address && highlight && address.search(highlight) >= 0 ? address : name
  const subject = message.subject || uiText("(无主题)")
  const readStateLabel = message.isRead ? uiText("已读") : uiText("未读")
  const verificationCode =
    message.verificationCode || extractVerificationCode(message.subject, message.snippet)
  return {
    visibleLabels,
    hiddenLabelCount,
    sender: highlightedText(senderName, highlight),
    title: message.subject ? highlightedText(subject, highlight) : subject,
    preview: highlightedText(message.snippet, highlight, true),
    ariaLabel: [senderName, subject, readStateLabel].join(" "),
    verificationCode,
  }
}

// 只标注原文中的字面量，不根据本地匹配结果删行。服务器还可能命中正文或附件。
function highlightedText(text: string, pattern?: RegExp, preview = false) {
  if (!pattern || !text) return text
  const parts: React.ReactNode[] = []
  let end = 0
  let count = 0
  for (const match of text.matchAll(pattern)) {
    const start = match.index
    // 摘要较长时，把第一处命中移到截断线之前，避免拆开代理对。
    if (preview && !end && start > 24) {
      end = start - 10
      if (/[\uDC00-\uDFFF]/.test(text[end])) end--
      parts.push("…")
    }
    if (start > end) parts.push(text.slice(end, start))
    parts.push(
      <mark key={start} className="rounded-sm bg-amber-200/80 text-inherit dark:bg-amber-500/35">
        {match[0]}
      </mark>
    )
    end = start + match[0].length
    // 超长主题或重复字符不能为每个命中创建节点。
    if (++count === 12) break
  }
  if (!parts.length) return text
  parts.push(text.slice(end))
  return parts
}

// 行交互（长按菜单、键盘打开）桌面与手机共用，避免两处守卫逻辑漂移。
function useRowInteraction(
  {
    checked,
    onCheckedChange,
    rangeEnabled,
    selectionDisabled,
    canOrganize,
    onClick,
    onContextMenu,
    onLongPress,
  }: MessageRowProps,
  ariaLabel: string
) {
  const selectable = canOrganize && rangeEnabled
  const longPress = useLongPressMenu(onLongPress)
  return {
    role: "button" as const,
    tabIndex: 0,
    "aria-label": selectable && checked ? uiText("已选择") + " " + ariaLabel : ariaLabel,
    "aria-keyshortcuts":
      selectable && !selectionDisabled
        ? "ArrowUp ArrowDown Home End / X Shift+Space"
        : "ArrowUp ArrowDown Home End /",
    ...longPress.handlers,
    onClick: (event: React.MouseEvent<HTMLDivElement>) => {
      if (longPress.consumeClick()) return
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
      const action = selectable && mailRowSelectionAction(event)
      if (action) {
        event.preventDefault()
        if (!event.repeat && !selectionDisabled) onCheckedChange(!checked, action === "range")
        return
      }
      if (event.key === "Enter" || event.key === " ") {
        event.preventDefault()
        if (!event.repeat) onClick()
        return
      }
      // 方向键只移动焦点，不打开邮件或触发自动已读。
      if (event.altKey || event.ctrlKey || event.metaKey || event.shiftKey) return
      if (!["ArrowUp", "ArrowDown", "Home", "End", "/"].includes(event.key)) return
      const row = event.currentTarget
      const rows = row.parentElement?.querySelectorAll<HTMLElement>(":scope > [data-mail-row-id]")
      if (!rows?.length) return
      event.preventDefault()
      const index = Array.prototype.indexOf.call(rows, row)
      if (event.key === "/" || (event.key === "ArrowUp" && index === 0)) {
        const search = row
          .closest("[data-mail-list]")
          ?.querySelector<HTMLInputElement>("[data-mail-list-search]")
        search?.focus({ preventScroll: true })
        if (event.key === "/") search?.select()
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
    onContextMenu,
  }
}

function MessageCheckbox({
  checked,
  rangeEnabled,
  selectionDisabled,
  onCheckedChange,
  className,
}: Pick<MessageRowProps, "checked" | "rangeEnabled" | "selectionDisabled" | "onCheckedChange"> & {
  className: string
}) {
  return (
    <Checkbox
      aria-label={uiText("选择邮件")}
      disabled={selectionDisabled}
      title={
        rangeEnabled
          ? uiText("选择邮件") + " (X) · " + uiText("按住 Shift 连续选择邮件")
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

export function CompactMessageRow(props: MessageRowProps) {
  const {
    message,
    active,
    checked,
    scheduled,
    onCheckedChange,
    rangeEnabled,
    selectionDisabled,
    onStar,
    canOrganize,
  } = props
  const { visibleLabels, hiddenLabelCount, sender, title, preview, ariaLabel, verificationCode } =
    useRowDerived(message, props.highlight)
  const rowInteraction = useRowInteraction(props, ariaLabel)
  return (
    <div
      {...rowInteraction}
      data-mail-row-id={message.id}
      className={cn(
        "cursor-pointer select-none border-b border-border/60 px-2 py-3 text-sm transition-colors mail-focus-row [-webkit-touch-callout:none] focus-visible:outline-none sm:grid sm:items-center sm:gap-2 sm:px-4 sm:py-2",
        canOrganize && onStar
          ? "sm:grid-cols-[32px_minmax(140px,220px)_minmax(0,1fr)_104px_36px]"
          : "sm:grid-cols-[28px_minmax(140px,220px)_minmax(0,1fr)_104px]",
        active
          ? "bg-accent"
          : checked
            ? "bg-brand-soft/70 hover:bg-brand-soft"
            : "hover:bg-accent/40"
      )}
    >
      <div className="flex gap-2 sm:contents">
        <div className="relative flex min-h-4 w-4 shrink-0 flex-col items-center self-start sm:self-center sm:w-full">
          {canOrganize && (
            <MessageCheckbox
              checked={checked}
              rangeEnabled={rangeEnabled}
              selectionDisabled={selectionDisabled}
              onCheckedChange={onCheckedChange}
              className="mt-1.5 shrink-0 sm:mt-0"
            />
          )}
          <span
            className={cn(
              "pointer-events-none absolute left-1/2 top-full mt-3 flex h-4 w-4 -translate-x-1/2 items-center justify-center sm:top-1/2 sm:mt-0 sm:-translate-y-1/2",
              canOrganize && "sm:left-full"
            )}
            aria-hidden="true"
          >
            <span
              className={cn(
                "h-1.5 w-1.5 rounded-full transition-colors",
                message.isRead ? "bg-transparent" : "bg-brand"
              )}
            />
          </span>
        </div>
        <div className="min-w-0 flex-1 sm:contents">
          <div className="flex min-w-0 items-center justify-between gap-2 sm:block">
            <div
              className={cn(
                "min-w-0 truncate",
                message.isRead ? "font-normal text-foreground/75" : "font-semibold text-foreground"
              )}
              title={senderTitle(message)}
            >
              {sender}
            </div>
            <div className="flex shrink-0 items-center gap-1 sm:hidden">
              <span
                className={cn(
                  "text-xs tabular-nums",
                  message.isRead ? "text-muted-foreground" : "text-foreground/75"
                )}
              >
                {formatDate(message.receivedAt)}
              </span>
              {canOrganize && onStar && (
                <Button
                  type="button"
                  variant="ghost"
                  size="icon"
                  aria-label={message.isStarred ? uiText("取消星标") : uiText("添加星标")}
                  className="h-7 w-7 text-muted-foreground mail-star-hover"
                  onClick={(event) => {
                    event.stopPropagation()
                    onStar()
                  }}
                >
                  <Star className={cn("h-4 w-4", message.isStarred && "mail-star-active")} />
                </Button>
              )}
            </div>
          </div>
          <div className="mt-1 flex min-w-0 items-center gap-2 sm:mt-0">
            <span className={cn("truncate", message.isRead ? "font-normal" : "font-semibold")}>
              {title}
            </span>
            {message.mailboxAddress && (
              <span
                className="shrink-0 max-w-[110px] truncate rounded bg-muted px-1 py-px text-[10px] text-muted-foreground"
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
            <span className="hidden min-w-0 truncate text-muted-foreground sm:block">
              {preview}
            </span>
            {scheduled && (
              <Badge
                variant="secondary"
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
            {message.hasAttachments && (
              <Paperclip className="h-3 w-3 shrink-0 text-muted-foreground" />
            )}
          </div>
          <div className="mt-1.5 flex min-h-5 items-center gap-2 text-xs text-muted-foreground sm:hidden">
            {verificationCode && (
              <VerificationCodeChip key={verificationCode} code={verificationCode} />
            )}
            {message.snippet && <span className="min-w-0 flex-1 truncate">{preview}</span>}
          </div>
        </div>
      </div>
      <div
        className={cn(
          "hidden shrink-0 text-right text-xs tabular-nums sm:block",
          message.isRead ? "text-muted-foreground" : "text-foreground/75"
        )}
      >
        {formatDate(message.receivedAt)}
      </div>
      {canOrganize && onStar && (
        <Button
          type="button"
          variant="ghost"
          size="icon"
          aria-label={message.isStarred ? uiText("取消星标") : uiText("添加星标")}
          className="hidden h-7 w-7 text-muted-foreground mail-star-hover sm:inline-flex"
          onClick={(event) => {
            event.stopPropagation()
            onStar()
          }}
        >
          <Star className={cn("h-4 w-4", message.isStarred && "mail-star-active")} />
        </Button>
      )}
    </div>
  )
}

// 验证码徽标：极简终端码样式（细描边浅灰框 + 等宽粗体数字），位置固定在摘要行最左侧。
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
      data-copied={copied ? "true" : undefined}
      aria-label={copied ? uiText("已复制") : uiText("复制验证码")}
      className={cn(
        "verification-code-chip group/code inline-flex h-[22px] shrink-0 cursor-pointer items-center justify-center gap-1.5 rounded-md border px-2 py-0 text-[13px]",
        "duration-75 ease-out",
        "active:bg-accent/70",
        copied
          ? "border-success-border bg-success-soft text-success-strong hover:bg-success-soft hover:text-success-strong dark:text-success"
          : "border-border/70 bg-muted/50 text-foreground hover:border-border hover:bg-accent hover:text-foreground"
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
      <code className="block font-mono text-[13px] font-semibold leading-5 tracking-wide tabular-nums">
        {code}
      </code>
      <span className="flex size-3 shrink-0 items-center justify-center">
        {copied ? (
          <Check className="size-3 text-success-strong dark:text-success" />
        ) : (
          <Copy className="size-3 opacity-40 transition-opacity group-hover/code:opacity-80" />
        )}
      </span>
    </Button>
  )
})

export function MessageRow(props: MessageRowProps) {
  const {
    message,
    active,
    checked,
    scheduled,
    onCheckedChange,
    rangeEnabled,
    selectionDisabled,
    onStar,
    canOrganize,
  } = props
  const { visibleLabels, hiddenLabelCount, sender, title, preview, ariaLabel, verificationCode } =
    useRowDerived(message, props.highlight)
  const rowInteraction = useRowInteraction(props, ariaLabel)
  return (
    <div
      {...rowInteraction}
      data-mail-row-id={message.id}
      aria-current={active || undefined}
      data-active={active ? "true" : undefined}
      className={cn(
        "mail-list-row group relative w-full cursor-pointer select-none border-b border-border/60 px-3 py-1.5 transition-colors mail-focus-row [-webkit-touch-callout:none] focus-visible:outline-none sm:px-4",
        active
          ? "bg-accent"
          : checked
            ? "bg-brand-soft/70 hover:bg-brand-soft"
            : "hover:bg-accent/40"
      )}
    >
      <div className="relative z-10 flex items-start gap-3">
        <div className="relative flex min-h-4 w-5 shrink-0 flex-col items-center pt-0.5">
          {canOrganize && (
            <MessageCheckbox
              checked={checked}
              rangeEnabled={rangeEnabled}
              selectionDisabled={selectionDisabled}
              onCheckedChange={onCheckedChange}
              className={cn(
                "hidden h-4 w-4 transition-opacity duration-150 focus-visible:opacity-100 md:block",
                checked ? "opacity-100" : "opacity-0 group-hover:opacity-100"
              )}
            />
          )}
          <span
            className="absolute left-1/2 top-full mt-[5px] flex h-4 w-4 -translate-x-1/2 items-center justify-center"
            aria-hidden="true"
          >
            <span
              className={cn(
                "h-1.5 w-1.5 rounded-full transition-colors",
                message.isRead ? "bg-transparent" : "bg-brand"
              )}
            />
          </span>
        </div>
        <div className="min-w-0 flex-1">
          <div className="mb-0.5 flex items-center justify-between gap-2">
            <div className="flex min-w-0 flex-1 items-center gap-2 overflow-hidden">
              <span
                className={cn(
                  "max-w-[140px] truncate text-sm md:max-w-[180px]",
                  message.isRead
                    ? "font-normal text-foreground/75"
                    : "font-semibold text-foreground"
                )}
                title={senderTitle(message)}
              >
                {sender}
              </span>
              {message.hasAttachments && (
                <Paperclip className="h-3 w-3 shrink-0 text-muted-foreground" />
              )}
              {message.mailboxAddress && (
                <span
                  className="max-w-[120px] shrink-0 truncate rounded bg-muted px-1 py-px text-[10px] text-muted-foreground"
                  title={message.mailboxAddress}
                >
                  {message.mailboxAddress}
                </span>
              )}
            </div>
            <div className="flex h-5 flex-shrink-0 items-center justify-end gap-0.5">
              <span
                className={cn(
                  "w-[68px] shrink-0 text-right text-xs tabular-nums",
                  message.isRead ? "text-muted-foreground" : "text-foreground/75"
                )}
              >
                {formatListDate(message.receivedAt)}
              </span>
              {canOrganize && onStar && (
                <Button
                  type="button"
                  variant="ghost"
                  size="icon"
                  aria-label={message.isStarred ? uiText("取消星标") : uiText("添加星标")}
                  className={cn(
                    "h-5 w-5 shrink-0 text-muted-foreground mail-star-hover",
                    message.isStarred
                      ? "opacity-100"
                      : "opacity-0 group-hover:opacity-100 focus-visible:opacity-100"
                  )}
                  onClick={(e) => {
                    e.stopPropagation()
                    onStar()
                  }}
                >
                  <Star className={cn("h-3.5 w-3.5", message.isStarred && "mail-star-active")} />
                </Button>
              )}
            </div>
          </div>
          <div className="mb-0.5 flex items-center gap-1.5 truncate text-sm leading-[18px]">
            <span className={cn("truncate", message.isRead ? "font-normal" : "font-semibold")}>
              {title}
            </span>
            {scheduled && (
              <Badge
                variant="secondary"
                className="h-4 shrink-0 rounded px-1 text-[10px] font-normal"
              >
                {uiText("已定时")}
              </Badge>
            )}
          </div>
          <div className="flex items-center justify-between">
            <div className="mail-list-row-preview flex min-w-0 flex-1 items-center gap-2 text-[13px] leading-[18px] text-muted-foreground">
              {verificationCode && (
                <VerificationCodeChip key={verificationCode} code={verificationCode} />
              )}
              {message.snippet && <span className="min-w-0 truncate">{preview}</span>}
            </div>
            {(visibleLabels.length > 0 || hiddenLabelCount > 0) && (
              <div className="ml-2 flex flex-shrink-0 items-center gap-1">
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

function MailLabelBadge({ label }: { label: MailLabel }) {
  useUiLanguage()

  return (
    <Badge
      variant="outline"
      className="h-5 shrink-0 gap-1 rounded-md px-1.5 text-[11px] font-normal"
    >
      <span
        className="h-2 w-2 shrink-0 rounded-[2px]"
        style={{ backgroundColor: labelDotColor(label) }}
      />
      {label.name}
    </Badge>
  )
}

type RowActions = {
  onToggleSelected: (id: string, checked: boolean, extend: boolean) => void
  onSelect: (id: string) => void
  onContextMenu: (event: React.MouseEvent, message: MailMessage) => void
  onLongPressMenu: (x: number, y: number, message: MailMessage) => void
  onStar: (message: MailMessage) => void
}

// 不忽略回调做自定义比较。列表共享一份最近提交的操作，切换邮箱和权限后
// 长按、右键及星标始终使用当前视图的处理函数。
export function MessageRows({
  messages,
  compact = false,
  searchTerm,
  selectedId,
  selectedIds,
  scheduledDraftIds,
  canOrganize,
  selectionDisabled,
  ...actions
}: RowActions & {
  messages: MailMessage[]
  compact?: boolean
  searchTerm?: string
  selectedId: string | null
  selectedIds: string[]
  scheduledDraftIds: ReadonlySet<string>
  canOrganize: boolean
  selectionDisabled?: boolean
}) {
  const handlers = React.useRef(actions)
  React.useLayoutEffect(() => {
    handlers.current = actions
  })
  const highlight = React.useMemo(
    () =>
      searchTerm ? new RegExp(searchTerm.replace(/[.*+?^{}$()|[\]\\]/g, "\\$&"), "giu") : undefined,
    [searchTerm]
  )
  // 跨天后需要重新计算“昨天”和当天时间。
  const today = new Date().toDateString()
  return React.useMemo(() => {
    const checked = new Set(selectedIds)
    return messages.map((message) => (
      <ListMessageRow
        key={message.id}
        today={today}
        highlight={highlight}
        message={message}
        compact={compact}
        active={selectedId === message.id}
        checked={checked.has(message.id)}
        scheduled={scheduledDraftIds.has(message.id)}
        canOrganize={canOrganize}
        selectionDisabled={selectionDisabled}
        handlers={handlers}
      />
    ))
  }, [
    messages,
    highlight,
    selectedIds,
    selectedId,
    scheduledDraftIds,
    compact,
    canOrganize,
    selectionDisabled,
    today,
  ])
}

const ListMessageRow = React.memo(function ListMessageRow({
  compact,
  message,
  highlight,
  handlers,
  active,
  checked,
  scheduled,
  canOrganize,
  selectionDisabled,
}: Pick<
  MessageRowProps,
  "message" | "highlight" | "active" | "checked" | "scheduled" | "canOrganize" | "selectionDisabled"
> & {
  compact: boolean
  today: string
  handlers: React.RefObject<RowActions>
}) {
  const Row = compact ? CompactMessageRow : MessageRow
  return (
    <Row
      message={message}
      highlight={highlight}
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
      onLongPress={(x, y) => handlers.current.onLongPressMenu(x, y, message)}
      onStar={() => handlers.current.onStar(message)}
    />
  )
})
