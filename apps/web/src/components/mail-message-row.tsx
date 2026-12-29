import * as React from "react"
import { Check, Copy, Paperclip, Star } from "lucide-react"

import { Badge } from "@/components/ui/badge"
import { Button } from "@/components/ui/button"
import { Checkbox } from "@/components/ui/checkbox"
import { toast } from "@/hooks/use-toast"
import type { MailLabel, MailMessage } from "@/lib/api-types"
import { translateUiText, uiText, useLanguage as useUiLanguage } from "@/lib/language"
import { copyToClipboard } from "@/lib/clipboard"
import { labelDotColor, mailSizeLabel, senderDisplayName, senderTitle } from "@/lib/mail-format"
import { mailRowSelectionAction } from "@/lib/mail-selection"
import { type mailListPatterns, mailListPresentation, senderSearchQuery } from "@/lib/mail-search"
import { cn, formatDate, formatListDate } from "@/lib/utils"
import { extractVerificationCode } from "@/lib/verification-code"

let graphemes: Intl.Segmenter | undefined

// 摘要只有一行，把靠后的首次命中移到可见区域。按字素边界截取，避免拆开表情和组合字符。
function snippetPrefix(prefix: string) {
  if (prefix.length <= 16) return prefix
  if (!Intl.Segmenter) return "…" + Array.from(prefix).slice(-8).join("")
  graphemes ??= new Intl.Segmenter()
  const parts = graphemes.segment(prefix)
  let start = prefix.length
  for (let i = 0; i < 8 && start; i++) start = parts.containing(start - 1)!.index
  return start ? "…" + prefix.slice(start) : prefix
}

function highlightMatches(text: string, pattern?: RegExp, preview = false) {
  if (!text || !pattern) return text
  const parts: React.ReactNode[] = []
  let offset = 0
  for (const match of text.matchAll(pattern)) {
    parts.push(
      preview && !offset
        ? snippetPrefix(text.slice(0, match.index))
        : text.slice(offset, match.index),
      <mark
        key={match.index}
        className="rounded-sm bg-amber-200 text-amber-950 dark:bg-amber-400/30 dark:text-amber-100"
      >
        {match[0]}
      </mark>
    )
    offset = match.index + match[0].length
    // 单字符搜索也不能让一个超长邮件头生成大量节点。
    if (parts.length >= 40) break
  }
  if (!offset) return text
  parts.push(text.slice(offset))
  return parts
}

type MessageRowProps = {
  patterns?: ReturnType<typeof mailListPatterns> & { showSize?: boolean }
  message: MailMessage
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
  // 同一 ID 可能在刷新后移入另一个文件夹。旧手势不能对新行打开菜单，
  // 也不能让松手时的合成 click 打开刚替换的邮件。
  React.useLayoutEffect(
    () => () => {
      if (timer.current !== undefined) fired.current = true
      clear()
    },
    [onLongPress]
  )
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
        const row = event.currentTarget
        const touch = event.touches[0]
        origin.current = { x: touch.clientX, y: touch.clientY }
        timer.current = window.setTimeout(() => {
          timer.current = undefined
          fired.current = true
          // inert 阻止新手势，但不会取消搜索开始前已排队的计时器。
          if (!row.isConnected || row.closest("[inert]")) return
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

// 勾选和阅读位置切换会重绘行外观，复用发件人解码、验证码识别和高亮节点。
// 状态、日期与交互仍由行组件按当前属性和当天时间计算。
function useRowDerived(message: MailMessage, patterns: MessageRowProps["patterns"]) {
  const [language] = useUiLanguage()
  return React.useMemo(() => {
    const visibleLabels = (message.labels || []).slice(0, 2)
    const hiddenLabelCount = Math.max((message.labels?.length || 0) - visibleLabels.length, 0)
    const name = senderDisplayName(message)
    const pattern = patterns?.sender
    const address =
      pattern && name.search(pattern) < 0 ? senderSearchQuery(message.from) : undefined
    const senderName = address && pattern && address.search(pattern) >= 0 ? address : name
    const starLabel = message.isStarred ? translateUiText("已加星标", language) : undefined
    const size = patterns?.showSize ? mailSizeLabel(message.sizeBytes) : undefined
    return {
      sizeBadge: size && (
        <span
          className="max-w-full truncate rounded bg-brand-soft px-1.5 text-[11px] leading-5 tabular-nums text-brand-strong"
          title={size.exact}
        >
          {size.text}
        </span>
      ),
      visibleLabels,
      hiddenLabelCount,
      senderName,
      title: senderTitle(message),
      sender: highlightMatches(senderName, pattern),
      subject: highlightMatches(message.subject, patterns?.subject),
      snippet: highlightMatches(message.snippet, patterns?.snippet, true),
      statusLabel: [
        translateUiText(message.isRead ? "已读" : "未读", language),
        starLabel,
        size?.exact,
      ]
        .filter(Boolean)
        .join(" "),
      verificationCode:
        message.verificationCode || extractVerificationCode(message.subject, message.snippet),
    }
  }, [message, patterns, language])
}

// 行交互（长按菜单、键盘打开）桌面与手机共用，避免两处守卫逻辑漂移。
function useRowInteraction({
  ariaLabel,
  checked,
  onStar,
  onCheckedChange,
  selectionDisabled,
  onClick,
  onContextMenu,
  onLongPress,
}: {
  ariaLabel: string
  checked: boolean
  onStar?: MessageRowProps["onStar"]
  onCheckedChange?: MessageRowProps["onCheckedChange"]
  selectionDisabled?: boolean
  onClick: () => void
  onContextMenu: (event: React.MouseEvent) => void
  onLongPress?: (x: number, y: number) => void
}) {
  const longPress = useLongPressMenu(onLongPress)
  const navigationKeys = "ArrowUp ArrowDown Home End /" + (onStar ? " S" : "")
  return {
    role: "button" as const,
    tabIndex: 0,
    "aria-label": ariaLabel,
    "aria-keyshortcuts": onCheckedChange && !selectionDisabled
      ? navigationKeys + " X Shift+X Shift+Space"
      : navigationKeys,
    "aria-description": onCheckedChange && !selectionDisabled
      ? uiText(checked ? "已选择，按 X 取消选择" : "按 X 选择，按 Shift+空格连续选择")
      : undefined,
    ...longPress.handlers,
    onClick: (event: React.MouseEvent<HTMLDivElement>) => {
      if (longPress.consumeClick()) return
      if (event.target instanceof Element && event.target.closest('[role="checkbox"]')) return
      const action = mailRowSelectionAction(event)
      if (onCheckedChange && action) {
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
      if (event.key === "/") {
        if (event.altKey || event.ctrlKey || event.metaKey || event.repeat) return
        const search = event.currentTarget
          .closest("[data-mail-list]")
          ?.querySelector<HTMLInputElement>("[data-mail-search]")
        if (!search) return
        event.preventDefault()
        search.focus({ preventScroll: true })
        return
      }
      if (event.key.toLowerCase() === "s") {
        if (!onStar || event.altKey || event.ctrlKey || event.metaKey || event.shiftKey) return
        event.preventDefault()
        if (!event.repeat) onStar()
        return
      }
      // 行焦点下与复选框共用 Shift 区间选择，不能顺带打开邮件并标为已读。
      if (event.key.toLowerCase() === "x" || (event.shiftKey && event.key === " ")) {
        if (!onCheckedChange || event.altKey || event.ctrlKey || event.metaKey) return
        event.preventDefault()
        if (!event.repeat && !selectionDisabled) onCheckedChange(!checked, event.shiftKey)
        return
      }
      if (event.key === " " && (event.altKey || event.ctrlKey || event.metaKey)) return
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
      title={rangeEnabled ? uiText("聚焦邮件行后按 X 选择，按住 Shift 连续选择") : undefined}
      aria-keyshortcuts={rangeEnabled ? "Shift+Space" : undefined}
      className={className}
      checked={checked}
      disabled={selectionDisabled}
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

function rowSurface(active: boolean, checked: boolean) {
  if (active) return "bg-brand-soft"
  if (checked) return "bg-brand-soft/70 hover:bg-brand-soft"
  return "bg-card hover:bg-accent/70"
}

export function CompactMessageRow({
  message,
  patterns,
  active,
  checked,
  scheduled,
  onCheckedChange,
  rangeEnabled,
  selectionDisabled,
  onClick,
  onContextMenu,
  onStar,
  canOrganize,
  onLongPress,
}: MessageRowProps) {
  const {
    sizeBadge,
    visibleLabels,
    hiddenLabelCount,
    senderName,
    title,
    sender,
    subject,
    snippet,
    statusLabel,
    verificationCode,
  } = useRowDerived(message, patterns)
  const rowInteraction = useRowInteraction({
    ariaLabel: `${senderName} ${message.subject} ${statusLabel}`.trim(),
    checked,
    onStar,
    onCheckedChange: canOrganize && rangeEnabled ? onCheckedChange : undefined,
    selectionDisabled,
    onClick,
    onContextMenu,
    onLongPress,
  })
  // 命中摘要时 highlightMatches 返回带 mark 的节点数组。给它独立一行，
  // 避免长主题和右侧标签把命中位置挤出可见范围。
  const stackPreview = Boolean(verificationCode) || Array.isArray(snippet)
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
        <div className="relative flex min-h-4 w-4 shrink-0 flex-col items-center self-start @xl/mail:self-center">
          {canOrganize && (
            <MessageCheckbox
              checked={checked}
              rangeEnabled={rangeEnabled}
              selectionDisabled={selectionDisabled}
              onCheckedChange={onCheckedChange}
              className="mt-1.5 shrink-0 @xl/mail:mt-0"
            />
          )}
          <span
            className={cn(
              "pointer-events-none absolute left-1/2 top-full mt-3 flex h-4 w-4 -translate-x-1/2 items-center justify-center @xl/mail:top-1/2 @xl/mail:mt-0 @xl/mail:-translate-y-1/2",
              canOrganize && "@xl/mail:left-[calc(100%+10px)]"
            )}
            aria-hidden="true"
          >
            <span
              className={cn(
                "h-1.5 w-1.5 rounded-full transition-colors",
                message.isRead ? "bg-transparent" : "bg-brand ring-2 ring-brand/10"
              )}
            />
          </span>
        </div>
        <div className="min-w-0 flex-1 @xl/mail:contents">
          <div className="flex min-w-0 items-center justify-between gap-2 @xl/mail:block">
            <div
              className={cn(
                "min-w-0 truncate",
                message.isRead ? "font-medium text-foreground/80" : "font-semibold text-foreground"
              )}
              title={title}
            >
              {sender}
            </div>
            <div className="flex shrink-0 items-center gap-1 @xl/mail:hidden">
              <span
                className={cn(
                  "text-xs tabular-nums",
                  message.isRead ? "text-muted-foreground" : "font-medium text-brand-strong"
                )}
              >
                {formatDate(message.receivedAt)}
              </span>
              {onStar && (
                <Button
                  type="button"
                  variant="ghost"
                  size="icon"
                  aria-label={message.isStarred ? uiText("取消星标") : uiText("添加星标")}
                  title={uiText(
                    message.isStarred ? "聚焦邮件行后按 S 取消星标" : "聚焦邮件行后按 S 添加星标"
                  )}
                  className="h-7 w-7 text-muted-foreground mail-star-hover"
                  onClick={(event) => {
                    event.stopPropagation()
                    onStar()
                  }}
                >
                  <Star
                    className={cn(
                      "h-4 w-4",
                      message.isStarred &&
                        "mail-star-active stroke-warning-strong dark:stroke-current"
                    )}
                  />
                </Button>
              )}
            </div>
          </div>
          <div className="mt-1 flex min-w-0 flex-wrap items-center gap-x-2 gap-y-1 @xl/mail:mt-0">
            <span
              className={cn(
                "flex min-w-0 max-w-full flex-[1_1_8rem] items-center gap-1.5",
                verificationCode && "basis-64",
                stackPreview && "@xl/mail:grid @xl/mail:basis-64 @xl/mail:gap-y-0.5",
                stackPreview &&
                  (verificationCode && message.hasAttachments
                    ? "@xl/mail:grid-cols-[minmax(0,1fr)_auto_auto]"
                    : "@xl/mail:grid-cols-[minmax(0,1fr)_auto]")
              )}
            >
              <span className={cn("truncate", message.isRead ? "font-normal" : "font-semibold")}>
                {subject}
              </span>
              {message.hasAttachments && (
                <Paperclip className="size-3.5 shrink-0 text-muted-foreground" />
              )}
              {verificationCode && (
                <VerificationCodeChip key={verificationCode} code={verificationCode} />
              )}
              {message.snippet && (
                <span className="col-span-full hidden min-w-0 flex-1 truncate text-[13px] text-muted-foreground @xl/mail:block">
                  {snippet}
                </span>
              )}
            </span>
            <div className="flex min-w-0 max-w-full flex-wrap items-center gap-1 empty:hidden">
              {sizeBadge}
              {message.mailboxAddress && (
                <span
                  className="h-5 max-w-32 truncate rounded bg-muted px-1.5 text-[11px] leading-5 text-muted-foreground"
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
          </div>
          <div className="mt-1.5 flex min-h-5 items-center gap-2 text-[13px] text-muted-foreground empty:hidden @xl/mail:hidden">
            {message.snippet && <span className="min-w-0 flex-1 truncate">{snippet}</span>}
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
          {formatDate(message.receivedAt)}
        </div>
        {onStar && (
          <Button
            type="button"
            variant="ghost"
            size="icon"
            aria-label={message.isStarred ? uiText("取消星标") : uiText("添加星标")}
            title={uiText(
              message.isStarred ? "聚焦邮件行后按 S 取消星标" : "聚焦邮件行后按 S 添加星标"
            )}
            className="size-7 text-muted-foreground mail-star-hover"
            onClick={(event) => {
              event.stopPropagation()
              onStar()
            }}
          >
            <Star
              className={cn(
                "h-4 w-4",
                message.isStarred && "mail-star-active stroke-warning-strong dark:stroke-current"
              )}
            />
          </Button>
        )}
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
      data-copied={copied ? "true" : undefined}
      aria-label={copied ? uiText("已复制") : uiText("复制验证码")}
      className={cn(
        "verification-code-chip group/code inline-flex h-[22px] min-w-0 max-w-full shrink-0 cursor-pointer items-center justify-center gap-1.5 rounded-md border px-2 py-0 text-[13px]",
        "duration-75 ease-out [&_svg]:size-3",
        // 纯 CSS :active 伪类兜底：鼠标刚按下、React 还没重绘的那一刻就已经变绿底绿字，绝不闪灰底。
        "active:border-success-border active:bg-success-soft active:text-success-strong dark:active:text-success",
        "active:[&_svg]:opacity-100",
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
      <span className="flex size-3 shrink-0 items-center justify-center">
        {copied ? (
          <Check className="size-3 text-success-strong dark:text-success" />
        ) : (
          <Copy className="size-3 opacity-75 transition-opacity group-hover/code:opacity-100 group-focus-visible/code:opacity-100" />
        )}
      </span>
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
  selectionDisabled,
  onClick,
  onContextMenu,
  onStar,
  canOrganize,
  onLongPress,
}: MessageRowProps) {
  const {
    sizeBadge,
    visibleLabels,
    hiddenLabelCount,
    senderName,
    title,
    sender,
    subject,
    snippet,
    statusLabel,
    verificationCode,
  } = useRowDerived(message, patterns)
  const rowInteraction = useRowInteraction({
    ariaLabel: `${senderName} ${message.subject} ${statusLabel}`.trim(),
    checked,
    onStar,
    onCheckedChange: canOrganize && rangeEnabled ? onCheckedChange : undefined,
    selectionDisabled,
    onClick,
    onContextMenu,
    onLongPress,
  })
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
        <div className="relative flex min-h-4 w-4 shrink-0 flex-col items-center pt-0.5">
          {canOrganize && (
            <MessageCheckbox
              checked={checked}
              rangeEnabled={rangeEnabled}
              selectionDisabled={selectionDisabled}
              onCheckedChange={onCheckedChange}
              className={cn(
                "hidden h-4 w-4 transition-opacity duration-150 focus-visible:opacity-100 md:block",
                checked
                  ? "opacity-100"
                  : "opacity-0 group-hover:opacity-100 group-focus-within:opacity-100 pointer-coarse:opacity-100"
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
                message.isRead ? "bg-transparent" : "bg-brand ring-2 ring-brand/10"
              )}
            />
          </span>
        </div>
        <div className="min-w-0 flex-1">
          <div className="mb-1 flex flex-wrap items-center justify-between gap-x-1.5 gap-y-0.5">
            <div className="flex min-w-0 flex-[1_1_3.5rem] items-center gap-1.5">
              <span
                className={cn(
                  "truncate text-sm",
                  message.isRead
                    ? "font-medium text-foreground/80"
                    : "font-semibold text-foreground"
                )}
                title={title}
              >
                {sender}
              </span>
              {message.hasAttachments && (
                <Paperclip className="size-3.5 shrink-0 text-muted-foreground" />
              )}
            </div>
            <div className="ml-auto flex h-5 shrink-0 items-center justify-end gap-1">
              <span
                className={cn(
                  "shrink-0 text-right text-xs tabular-nums",
                  message.isRead ? "text-muted-foreground" : "font-medium text-brand-strong"
                )}
              >
                {formatListDate(message.receivedAt)}
              </span>
              {onStar && (
                <Button
                  type="button"
                  variant="ghost"
                  size="icon"
                  aria-label={message.isStarred ? uiText("取消星标") : uiText("添加星标")}
                  title={uiText(
                    message.isStarred ? "聚焦邮件行后按 S 取消星标" : "聚焦邮件行后按 S 添加星标"
                  )}
                  className={cn(
                    "size-5 shrink-0 text-muted-foreground mail-star-hover [&_svg]:size-3.5",
                    message.isStarred
                      ? "opacity-100"
                      : "opacity-0 group-hover:opacity-100 group-focus-within:opacity-100 pointer-coarse:opacity-100"
                  )}
                  onClick={(e) => {
                    e.stopPropagation()
                    onStar()
                  }}
                >
                  <Star
                    className={cn(
                      "h-3.5 w-3.5",
                      message.isStarred &&
                        "mail-star-active stroke-warning-strong dark:stroke-current"
                    )}
                  />
                </Button>
              )}
            </div>
          </div>
          <div className="mb-1 flex items-center gap-1.5 text-sm leading-5">
            <span className={cn("truncate", message.isRead ? "font-normal" : "font-semibold")}>
              {subject}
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
            <div
              className={cn(
                "mail-list-row-preview flex min-w-0 flex-[1_1_6rem] items-center gap-x-2 gap-y-1 text-[13px] leading-[18px] text-muted-foreground empty:hidden has-[mark]:basis-full",
                verificationCode && "flex-wrap basis-52"
              )}
            >
              {verificationCode && (
                <VerificationCodeChip key={verificationCode} code={verificationCode} />
              )}
              {message.snippet && (
                <span className="min-w-0 flex-1 truncate has-[mark]:basis-56 @max-xs/mail:has-[mark]:line-clamp-2 @max-xs/mail:has-[mark]:whitespace-normal @max-xs/mail:has-[mark]:break-all">
                  {snippet}
                </span>
              )}
            </div>
            <div className="flex min-w-0 max-w-full flex-wrap items-center gap-1 empty:hidden">
              {sizeBadge}
              {message.mailboxAddress && (
                <span
                  className="h-5 max-w-32 truncate rounded bg-muted px-1.5 text-[11px] leading-5 text-muted-foreground"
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
}

type RowActions = {
  onToggleSelected: (id: string, checked: boolean, extend: boolean) => void
  onSelect: (id: string) => void
  onContextMenu: (event: React.MouseEvent, message: MailMessage) => void
  onLongPressMenu: (x: number, y: number, message: MailMessage) => void
  onStar?: (message: MailMessage) => void
}

// 不忽略回调做自定义比较。列表共享一份最近提交的操作，切换邮箱和权限后
// 长按、右键及星标始终使用当前视图的处理函数。
export function MessageRows({
  messages,
  compact = false,
  searchQuery,
  searchTerm,
  structuredSearch = true,
  selectedId,
  selectedIds,
  scheduledDraftIds,
  canOrganize,
  selectionDisabled,
  ...actions
}: RowActions & {
  messages: MailMessage[]
  compact?: boolean
  searchQuery?: string
  searchTerm?: string
  structuredSearch?: boolean
  selectedId: string | null
  selectedIds: string[]
  scheduledDraftIds: ReadonlySet<string>
  canOrganize: boolean
  selectionDisabled?: boolean
}) {
  const patterns = React.useMemo(
    () => mailListPresentation(searchQuery ?? searchTerm ?? "", searchQuery === undefined ? false : structuredSearch),
    [searchQuery, searchTerm, structuredSearch]
  )
  const canStar = !!actions.onStar
  const handlers = React.useRef(actions)
  React.useLayoutEffect(() => {
    handlers.current = actions
  })
  // 跨天后需要重新计算“昨天”和当天时间。
  const today = new Date().toDateString()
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
        canStar={canStar}
        selectionDisabled={selectionDisabled}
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
    canStar,
    selectionDisabled,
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
  canStar,
  selectionDisabled,
}: Pick<
  MessageRowProps,
  "patterns" | "message" | "active" | "checked" | "scheduled" | "canOrganize" | "selectionDisabled"
> & {
  compact: boolean
  canStar: boolean
  today: string
  handlers: React.RefObject<RowActions>
}) {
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
      onLongPress={(x, y) => handlers.current.onLongPressMenu(x, y, message)}
      onStar={canStar ? () => handlers.current.onStar?.(message) : undefined}
    />
  )
})
