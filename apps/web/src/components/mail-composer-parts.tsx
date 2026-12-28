import * as React from "react"
import { ChevronDown, Clock3, Pencil } from "lucide-react"

import { scheduledSendPresets, toDateTimeLocalValue } from "@/components/mail-schedule-utils"
import { Button } from "@/components/ui/button"
import {
  Dialog,
  DialogContent,
  DialogFooter,
  DialogHeader,
  DialogTitle,
  DialogTrigger,
} from "@/components/ui/dialog"
import { Input } from "@/components/ui/input"
import { Label } from "@/components/ui/label"
import { toast } from "@/hooks/use-toast"
import { uiText, useLanguage as useUiLanguage } from "@/lib/language"
import { draftFilenameError, filenameStemEnd } from "@/lib/draft-file-name"
import { cn } from "@/lib/utils"
import {
  filterReviewedRecipients,
  recipientKey,
  reviewRecipients,
  type RecipientRange,
  type ReviewedRecipient,
} from "@/lib/compose-recipients"
import { relativeScheduledTime, scheduledTimeFeedback } from "@/lib/compose-schedule"

// 输入框只精确到分钟，最小可选时间按分钟向上取整，
// 避免原生 min 允许的时间落在提交校验的拒绝区间里。
function minimumSendTime(now: number) {
  return new Date((Math.floor(now / 60_000) + 2) * 60_000)
}

export function ComposeField({
  label,
  children,
  action,
}: {
  label: string
  children: React.ReactNode
  action?: React.ReactNode
}) {
  useUiLanguage()

  return (
    <div className="group flex min-h-12 min-w-0 shrink-0 flex-col gap-1 border-b border-border/70 px-4 py-1.5 transition-colors focus-within:border-brand/35 sm:flex-row sm:items-center sm:gap-2 sm:px-6">
      <Label className="shrink-0 text-sm font-normal text-muted-foreground transition-colors group-focus-within:text-foreground sm:w-16">
        {uiText(label)}
      </Label>
      <div className="flex min-w-0 flex-col gap-1 sm:flex-1 sm:flex-row sm:items-center sm:gap-2">
        {children}
        {action}
      </div>
    </div>
  )
}

const recipientLabels = { to: "收件人", cc: "抄送", bcc: "密送" }

export function RecipientReview({
  to,
  cc,
  bcc,
  count,
  invalid,
  duplicates,
  onLocate,
  onMove,
  onRemove,
}: {
  to: string
  cc: string
  bcc: string
  count: number
  invalid: number
  duplicates: number
  onLocate: (range: RecipientRange) => void
  onMove: (item: ReviewedRecipient, target: RecipientRange["name"]) => void
  onRemove: (item: ReviewedRecipient) => void
}) {
  const [open, setOpen] = React.useState(false)
  const [moving, setMoving] = React.useState<ReviewedRecipient>()
  const [limit, setLimit] = React.useState(50)
  const [query, setQuery] = React.useState("")
  const [duplicatesOnly, setDuplicatesOnly] = React.useState(false)
  const searchRef = React.useRef<HTMLInputElement>(null)
  const resultsRef = React.useRef<HTMLDivElement>(null)
  // 筛选时回到顶部，保留仍可见的行和按钮。展开更多时保持滚动位置。
  React.useLayoutEffect(() => {
    if (resultsRef.current) resultsRef.current.scrollTop = 0
  }, [query, duplicatesOnly])
  function updateFilter(text: string, repeated: boolean) {
    setQuery(text)
    setDuplicatesOnly(repeated)
    setMoving(undefined)
    setLimit(50)
  }
  // 未展开时不重扫地址。展开后优先显示需核对的项，原输入和实际投递顺序不变。
  const items = React.useMemo(() => {
    if (!open) return []
    const rows = reviewRecipients({ to, cc, bcc })
    return rows.sort(
      (a, b) => Number(a.valid) - Number(b.valid) || Number(b.duplicate) - Number(a.duplicate)
    )
  }, [open, to, cc, bcc])
  const visible = React.useMemo(
    () => filterReviewedRecipients(items, query, duplicatesOnly),
    [items, query, duplicatesOnly]
  )
  const copies = React.useMemo(() => {
    if (!moving || !duplicates) return 0
    const key = recipientKey(moving.address)
    return items.filter((item) => recipientKey(item.address) === key).length
  }, [items, moving, duplicates])
  return (
    <div className="shrink-0 border-b border-border/70 px-4 py-1 text-xs sm:px-6">
      <Button
        type="button"
        variant="ghost"
        size="sm"
        className="h-auto max-w-full flex-wrap justify-start gap-x-2 px-1 py-1 text-xs"
        aria-expanded={open}
        onClick={() => {
          setOpen(!open)
          updateFilter("", false)
        }}
      >
        <ChevronDown className={cn("size-3.5", open && "rotate-180")} />
        {uiText("核对收件人 · {0} 个不同地址", [count])}
        {duplicates > 0 && <span>{uiText("{0} 项重复", [duplicates])}</span>}
        {invalid > 0 && (
          <span className="text-destructive">{uiText("{0} 项格式不完整", [invalid])}</span>
        )}
      </Button>
      {open && (items.length >= 6 || duplicates > 0 || query || duplicatesOnly) && (
        <div className="flex flex-wrap items-center gap-1 py-1">
          <Input
            ref={searchRef}
            className="h-8 min-w-0 flex-1 basis-36"
            role="searchbox"
            aria-label={uiText("筛选收件人姓名或邮箱")}
            placeholder={uiText("筛选姓名或邮箱")}
            autoComplete="off"
            spellCheck={false}
            maxLength={256}
            data-recipient-filter={query || duplicatesOnly ? "active" : "idle"}
            value={query}
            onChange={(event) => updateFilter(event.target.value, duplicatesOnly)}
            onKeyDown={(event) => {
              if (event.nativeEvent.isComposing || event.nativeEvent.keyCode === 229) return
              if (event.key === "Enter") event.preventDefault()
              if (event.key === "Escape" && (query || duplicatesOnly)) {
                event.preventDefault()
                event.stopPropagation()
                updateFilter("", false)
              }
            }}
          />
          {(duplicates > 0 || duplicatesOnly) && (
            <Button
              type="button"
              size="sm"
              className="h-8 px-2"
              variant={duplicatesOnly ? "secondary" : "outline"}
              aria-pressed={duplicatesOnly}
              onClick={() => updateFilter(query, !duplicatesOnly)}
            >
              {uiText("只看重复")}
            </Button>
          )}
          <span role="status" className="px-1 tabular-nums text-muted-foreground">
            {visible.length
              ? uiText("{0} / {1} 项", [visible.length, items.length])
              : uiText("无匹配")}
          </span>
          {(query || duplicatesOnly) && (
            <Button
              type="button"
              size="sm"
              variant="ghost"
              className="h-8 px-2"
              onClick={() => {
                updateFilter("", false)
                searchRef.current?.focus()
              }}
            >
              {uiText("清除筛选")}
            </Button>
          )}
        </div>
      )}
      {open && visible.length > 0 && (
        <div ref={resultsRef} className="max-h-44 overflow-y-auto py-1">
          <p className="mb-1 px-1 text-muted-foreground">
            {uiText(
              invalid ? "点击地址可定位并编辑，修正格式后可移动地址" : "点击地址可定位并编辑"
            )}
          </p>
          {visible.slice(0, limit).map((item) => (
            <RecipientReviewRow
              key={item.range.name + item.range.start}
              item={item}
              moving={moving === item}
              copies={moving === item ? copies : 0}
              canMove={!invalid}
              setMoving={setMoving}
              setOpen={setOpen}
              onLocate={onLocate}
              onMove={onMove}
              onRemove={onRemove}
            />
          ))}
          {visible.length > limit && (
            <Button type="button" variant="link" size="sm" onClick={() => setLimit(limit + 50)}>
              {uiText("显示更多（剩余 {0} 项）", [visible.length - limit])}
            </Button>
          )}
        </div>
      )}
    </div>
  )
}

const RecipientReviewRow = React.memo(function RecipientReviewRow({
  item,
  moving,
  copies,
  canMove,
  setMoving,
  setOpen,
  onLocate,
  onMove,
  onRemove,
}: Pick<React.ComponentProps<typeof RecipientReview>, "onLocate" | "onMove" | "onRemove"> & {
  item: ReviewedRecipient
  moving: boolean
  copies: number
  canMove: boolean
  setMoving: (item?: ReviewedRecipient) => void
  setOpen: (open: boolean) => void
}) {
  useUiLanguage()
  const { address, range, valid, duplicate } = item
  return (
    <div>
      <div className="flex items-center gap-1">
        <Button
          type="button"
          variant="ghost"
          size="sm"
          className="h-auto min-h-8 min-w-0 flex-1 justify-start gap-2 px-1 text-left text-xs font-normal"
          onClick={() => {
            setOpen(false)
            setMoving(undefined)
            onLocate(range)
          }}
        >
          <span className="shrink-0 text-muted-foreground">
            {uiText(recipientLabels[range.name])}
          </span>
          <bdi className="min-w-0 flex-1 break-all whitespace-normal">{address}</bdi>
          {!valid && <span className="shrink-0 text-destructive">{uiText("格式不完整")}</span>}
          {duplicate && <span className="shrink-0 text-muted-foreground">{uiText("重复")}</span>}
        </Button>
        {canMove && (
          <Button
            type="button"
            variant="link"
            size="sm"
            className="h-8 shrink-0 px-2"
            aria-expanded={moving}
            aria-label={uiText("移动{0}中的 {1}", [uiText(recipientLabels[range.name]), address])}
            onClick={() => setMoving(moving ? undefined : item)}
          >
            {uiText(moving ? "取消" : "移动")}
          </Button>
        )}
        <Button
          type="button"
          variant="ghost"
          size="sm"
          className="h-8 shrink-0 px-2 text-muted-foreground hover:text-destructive"
          aria-label={uiText("从{0}移除 {1}", [uiText(recipientLabels[range.name]), address])}
          onClick={() => {
            setMoving(undefined)
            onRemove(item)
          }}
        >
          {uiText("移除")}
        </Button>
      </div>
      {moving && (
        <div className="rounded-lg bg-muted/60 px-2 py-1">
          {copies > 1 && <p>{uiText("同一邮箱的 {0} 项会合并为选中的地址。", [copies])}</p>}
          {range.name === "bcc" && <p>{uiText("移出密送后，普通群发时其他收件人可见此地址。")}</p>}
          {(["to", "cc", "bcc"] as const).map(
            (target) =>
              target !== range.name && (
                <Button
                  key={target}
                  type="button"
                  variant="ghost"
                  size="sm"
                  className="h-8 px-2 text-brand"
                  onClick={() => {
                    setMoving(undefined)
                    setOpen(false)
                    onMove(item, target)
                  }}
                >
                  {uiText("移至{0}", [uiText(recipientLabels[target])])}
                </Button>
              )
          )}
        </div>
      )}
    </div>
  )
})

export function RenameAttachmentDialog({
  file,
  onRename,
}: {
  file: File
  onRename: (name: string) => boolean
}) {
  const [editing, setEditing] = React.useState<File>()
  const [value, setValue] = React.useState("")
  const input = React.useRef<HTMLInputElement>(null)
  const id = React.useId()
  const open = editing === file
  const error = open ? draftFilenameError(file, value) : ""
  return (
    <Dialog
      open={open}
      onOpenChange={(next) => {
        setEditing(next ? file : undefined)
        if (next) setValue(file.name)
      }}
    >
      <DialogTrigger asChild>
        <Button
          type="button"
          variant="ghost"
          size="icon"
          className="size-6 shrink-0"
          title={uiText("重命名附件")}
          aria-label={uiText("重命名附件 {0}", [file.name])}
        >
          <Pencil />
        </Button>
      </DialogTrigger>
      {open && (
        <DialogContent
          className="sm:max-w-md"
          aria-describedby={undefined}
          onOpenAutoFocus={(event) => {
            event.preventDefault()
            input.current?.focus()
            input.current?.setSelectionRange(0, filenameStemEnd(file.name))
          }}
          onEscapeKeyDown={(event) => {
            if (event.isComposing || event.keyCode === 229 || event.repeat) event.preventDefault()
          }}
        >
          <form
            className="grid gap-4"
            onSubmit={(event) => {
              event.preventDefault()
              event.stopPropagation()
              if (!error && onRename(value)) setEditing(undefined)
            }}
          >
            <DialogHeader>
              <DialogTitle>{uiText("重命名附件")}</DialogTitle>
            </DialogHeader>
            <div className="grid gap-2">
              <Label htmlFor={id}>{uiText("文件名")}</Label>
              <Input
                id={id}
                ref={input}
                value={value}
                autoComplete="off"
                aria-describedby={id + "-hint"}
                aria-invalid={!!error}
                onChange={(event) => setValue(event.target.value)}
              />
              <p
                id={id + "-hint"}
                role="status"
                className={cn("text-sm", error ? "text-destructive" : "text-muted-foreground")}
              >
                {uiText(error || "仅更改这封邮件中的附件名称，本地文件不受影响。")}
              </p>
            </div>
            <DialogFooter>
              <Button type="button" variant="outline" onClick={() => setEditing(undefined)}>
                {uiText("取消")}
              </Button>
              <Button type="submit" disabled={!!error || value.trim() === file.name}>
                {uiText("重命名")}
              </Button>
            </DialogFooter>
          </form>
        </DialogContent>
      )}
    </Dialog>
  )
}

export function ScheduleSendDialog({
  open,
  pending,
  onOpenChange,
  onConfirm,
}: {
  open: boolean
  pending: boolean
  onOpenChange: (open: boolean) => void
  onConfirm: (sendAt: string) => void
}) {
  useUiLanguage()

  const [value, setValue] = React.useState("")
  const [presetLabel, setPresetLabel] = React.useState("")
  const [presetInstant, setPresetInstant] = React.useState<number>()
  // 对话框可能长时间开着，预设与最小可选时间需要随当前时间刷新，
  // 否则「30 分钟后」会变成过去时间。
  const [now, setNow] = React.useState(Date.now)
  React.useEffect(() => {
    if (!open) return
    const refresh = () => setNow(Date.now())
    const timer = window.setInterval(refresh, 30_000)
    window.addEventListener("focus", refresh)
    return () => {
      window.clearInterval(timer)
      window.removeEventListener("focus", refresh)
    }
  }, [open])
  const presets = open ? scheduledSendPresets() : []
  const minimumSendAt = minimumSendTime(now)
  const feedback = scheduledTimeFeedback(value, now, presetInstant)

  React.useEffect(() => {
    if (open) {
      const current = Date.now()
      setNow(current)
      const initial = relativeScheduledTime(30, current, 5)
      setValue(initial.value)
      setPresetInstant(initial.instant)
      setPresetLabel("")
    }
  }, [open])

  function submit(event: React.FormEvent<HTMLFormElement>) {
    event.preventDefault()
    const current = Date.now()
    const result = scheduledTimeFeedback(value, current, presetInstant)
    if (!result.ok) {
      setNow(current)
      toast({ title: uiText(result.message) })
      return
    }
    onConfirm(result.date.toISOString())
  }

  return (
    <Dialog open={open} onOpenChange={onOpenChange}>
      <DialogContent className="sm:max-w-md">
        <form className="grid gap-4" onSubmit={submit}>
          <DialogHeader>
            <DialogTitle>{uiText("定时发送")}</DialogTitle>
          </DialogHeader>
          <div className="grid grid-cols-2 gap-2">
            {presets.map((preset) => (
              <Button
                type="button"
                key={preset.label}
                aria-pressed={presetLabel === preset.label}
                variant={presetLabel === preset.label ? "secondary" : "outline"}
                className="justify-start font-normal"
                onClick={() => {
                  const current = Date.now()
                  setNow(current)
                  const minutes =
                    preset.label === "30 分钟后" ? 30 : preset.label === "2 小时后" ? 120 : 0
                  if (minutes) {
                    const relative = relativeScheduledTime(minutes, current)
                    setValue(relative.value)
                    setPresetInstant(relative.instant)
                  } else {
                    const fresh = scheduledSendPresets().find((item) => item.label === preset.label)
                    setValue(fresh ? fresh.value : preset.value)
                    setPresetInstant(undefined)
                  }
                  setPresetLabel(preset.label)
                }}
              >
                <Clock3 className="h-4 w-4" />
                {uiText(preset.label)}
              </Button>
            ))}
          </div>
          <div className="grid gap-2">
            <Label htmlFor="schedule-send-at">{uiText("发送时间")}</Label>
            <Input
              id="schedule-send-at"
              type="datetime-local"
              aria-invalid={!feedback.ok}
              aria-describedby="schedule-send-feedback"
              value={value}
              min={presetInstant === undefined ? toDateTimeLocalValue(minimumSendAt) : undefined}
              onChange={(event) => {
                setNow(Date.now())
                setValue(event.target.value)
                setPresetInstant(undefined)
                setPresetLabel("")
              }}
            />
            <p
              id="schedule-send-feedback"
              role="status"
              className={cn("text-sm", feedback.ok ? "text-muted-foreground" : "text-destructive")}
            >
              {uiText(feedback.message)}
            </p>
          </div>
          <DialogFooter>
            <Button
              type="button"
              variant="outline"
              onClick={() => onOpenChange(false)}
              disabled={pending}
            >
              {uiText("取消")}
            </Button>
            <Button type="submit" disabled={pending || !feedback.ok}>
              {pending ? uiText("正在设置...") : uiText("确认定时")}
            </Button>
          </DialogFooter>
        </form>
      </DialogContent>
    </Dialog>
  )
}

export function ToolbarTextButton({
  label,
  icon,
  active,
  disabled,
  onClick,
}: {
  label: string
  icon: React.ReactNode
  active?: boolean
  disabled?: boolean
  onClick?: () => void
}) {
  useUiLanguage()

  return (
    <Button
      type="button"
      variant="ghost"
      size="sm"
      className={cn(
        "h-8 shrink-0 gap-1.5 rounded-lg px-2 font-normal transition-colors",
        active
          ? "border border-brand/30 bg-brand-soft text-brand shadow-[var(--control-shadow)] hover:bg-brand-soft/80 hover:text-brand"
          : "hover:bg-accent hover:text-foreground hover:shadow-[var(--control-shadow)]"
      )}
      title={uiText(label)}
      aria-label={uiText(label)}
      aria-pressed={active || undefined}
      onMouseDown={(event) => event.preventDefault()}
      onClick={onClick}
      disabled={disabled}
    >
      {icon}
      {/* 手机端只留图标，390px 下工具栏保持单行；桌面端保留文字 */}
      <span className="hidden sm:inline">{uiText(label)}</span>
    </Button>
  )
}

export type InsertDialogState = {
  kind: "link" | "image"
  selectedText: string
  url?: string
  alt?: string
  editing?: boolean
}
export type InsertDialogValue = { url: string; text: string; alt: string }

export function InsertContentDialog({
  state,
  onOpenChange,
  onConfirm,
}: {
  state: InsertDialogState | null
  onOpenChange: (open: boolean) => void
  onConfirm: (value: InsertDialogValue) => boolean
}) {
  useUiLanguage()

  const kind = state?.kind || "link"
  const [url, setUrl] = React.useState("")
  const [text, setText] = React.useState("")
  const [alt, setAlt] = React.useState("")

  React.useEffect(() => {
    if (!state) return
    setUrl(state.url || "")
    setText(state.kind === "link" ? state.selectedText : "")
    setAlt(state.alt || "")
  }, [state])

  function submit(event: React.FormEvent<HTMLFormElement>) {
    event.preventDefault()
    if (!url.trim()) {
      toast({ title: uiText(kind === "link" ? "请输入链接地址" : "请输入图片地址") })
      return
    }
    if (!onConfirm({ url, text, alt })) {
      toast({
        title: uiText(
          kind === "link" ? "无法插入链接，请检查地址。" : "无法插入图片，请检查地址。"
        ),
      })
      return
    }
    onOpenChange(false)
  }

  return (
    <Dialog open={!!state} onOpenChange={onOpenChange}>
      <DialogContent className="sm:max-w-md">
        <form className="grid gap-4" onSubmit={submit}>
          <DialogHeader>
            <DialogTitle>
              {kind === "link"
                ? state?.editing
                  ? uiText("编辑链接")
                  : uiText("插入链接")
                : state?.editing
                  ? uiText("编辑图片")
                  : uiText("插入图片")}
            </DialogTitle>
          </DialogHeader>
          <div className="grid gap-2">
            <Label htmlFor="composer-insert-url">
              {kind === "link" ? uiText("链接地址") : uiText("图片地址")}
            </Label>
            <Input
              id="composer-insert-url"
              value={url}
              onChange={(event) => setUrl(event.target.value)}
              placeholder={
                kind === "link" ? "https://example.com" : "https://example.com/image.png"
              }
              autoFocus
            />
          </div>
          {kind === "link" ? (
            <div className="grid gap-2">
              <Label htmlFor="composer-insert-text">{uiText("显示文字")}</Label>
              <Input
                id="composer-insert-text"
                value={text}
                onChange={(event) => setText(event.target.value)}
                placeholder={uiText("默认使用链接地址")}
              />
            </div>
          ) : (
            <div className="grid gap-2">
              <Label htmlFor="composer-insert-alt">{uiText("替代文字")}</Label>
              <Input
                id="composer-insert-alt"
                value={alt}
                onChange={(event) => setAlt(event.target.value)}
                placeholder={uiText("图片说明")}
              />
            </div>
          )}
          <DialogFooter>
            <Button type="button" variant="outline" onClick={() => onOpenChange(false)}>
              {uiText("取消")}
            </Button>
            <Button type="submit">{state?.editing ? uiText("更新") : uiText("插入")}</Button>
          </DialogFooter>
        </form>
      </DialogContent>
    </Dialog>
  )
}

export function ToolbarButton({
  label,
  children,
  active,
  onClick,
  disabled,
}: {
  label: string
  children: React.ReactNode
  active?: boolean
  onClick?: () => void
  disabled?: boolean
}) {
  useUiLanguage()

  return (
    <Button
      type="button"
      variant="ghost"
      size="icon"
      className={cn(
        "h-8 w-8 shrink-0 rounded-lg border transition-colors",
        active
          ? "border-brand/30 bg-brand-soft text-brand shadow-[var(--control-shadow)] hover:bg-brand-soft/80 hover:text-brand"
          : "border-transparent hover:border-border hover:bg-accent hover:text-foreground hover:shadow-[var(--control-shadow)]"
      )}
      title={uiText(label)}
      aria-label={uiText(label)}
      aria-pressed={active || undefined}
      onMouseDown={(event) => event.preventDefault()}
      onClick={onClick}
      disabled={disabled}
    >
      {children}
    </Button>
  )
}
