import * as React from "react"
import { Clock3 } from "lucide-react"

import {
  defaultScheduledSendValue,
  scheduledSendPresets,
  toDateTimeLocalValue,
} from "@/components/mail-schedule-utils"
import { Button } from "@/components/ui/button"
import {
  Dialog,
  DialogContent,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from "@/components/ui/dialog"
import { Input } from "@/components/ui/input"
import { Label } from "@/components/ui/label"
import { useToast } from "@/hooks/use-toast"
import { uiText, useLanguage as useUiLanguage } from "@/lib/language"
import { cn } from "@/lib/utils"

// 输入框只精确到分钟，最小可选时间按分钟向上取整，
// 避免原生 min 允许的时间落在提交校验的拒绝区间里。
function minimumSendTime() {
  const date = new Date(Date.now() + 60_000)
  date.setSeconds(0, 0)
  date.setMinutes(date.getMinutes() + 1)
  return date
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
  const { toast } = useToast()
  // 对话框可能长时间开着，预设与最小可选时间需要随当前时间刷新，
  // 否则「30 分钟后」会变成过去时间。
  const [, setNow] = React.useState(Date.now)
  React.useEffect(() => {
    if (!open) return
    const timer = window.setInterval(() => setNow(Date.now()), 30_000)
    return () => window.clearInterval(timer)
  }, [open])
  const presets = open ? scheduledSendPresets() : []
  const minimumSendAt = minimumSendTime()

  React.useEffect(() => {
    if (open) {
      setValue(defaultScheduledSendValue())
      setPresetLabel("")
    }
  }, [open])

  function submit(event: React.FormEvent<HTMLFormElement>) {
    event.preventDefault()
    const date = new Date(value)
    if (!value || Number.isNaN(date.getTime()) || !date.getTime()) {
      toast({ title: uiText("请选择发送时间") })
      return
    }
    if (date.getTime() < minimumSendAt.getTime() || date.getTime() <= Date.now()) {
      toast({ title: uiText("发送时间需要晚于当前时间") })
      return
    }
    onConfirm(date.toISOString())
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
                variant={presetLabel === preset.label ? "secondary" : "outline"}
                className="justify-start font-normal"
                onClick={() => {
                  const fresh = scheduledSendPresets().find((item) => item.label === preset.label)
                  setValue(fresh ? fresh.value : preset.value)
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
              value={value}
              min={toDateTimeLocalValue(minimumSendAt)}
              onChange={(event) => {
                setValue(event.target.value)
                setPresetLabel("")
              }}
            />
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
            <Button type="submit" disabled={pending}>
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
  onConfirm: (value: InsertDialogValue) => void
}) {
  useUiLanguage()

  const kind = state?.kind || "link"
  const [url, setUrl] = React.useState("")
  const [text, setText] = React.useState("")
  const [alt, setAlt] = React.useState("")
  const { toast } = useToast()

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
    onConfirm({ url, text, alt })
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
