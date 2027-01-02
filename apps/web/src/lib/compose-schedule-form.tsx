import * as React from "react"
import { Check, CircleAlert, Clock3, LoaderCircle } from "lucide-react"
import { Button } from "@/components/ui/button"
import { DialogFooter } from "@/components/ui/dialog"
import { Input } from "@/components/ui/input"
import { Label } from "@/components/ui/label"
import { toast } from "@/hooks/use-toast"
import { uiText } from "@/lib/language"
import { cn } from "@/lib/utils"
import {
  expiredScheduleRetryMessage,
  localMinute,
  relativeScheduledTime,
  scheduledSendPresets,
  scheduledTimeFeedback,
} from "@/lib/compose-schedule-time"

// 输入框只精确到分钟，最小可选时间按分钟向上取整，
// 避免原生 min 允许的时间落在提交校验的拒绝区间里。
function minimumSendTime(now: number) {
  return new Date((Math.floor(now / 60_000) + 2) * 60_000)
}

export default function ScheduleForm({
  pending,
  initialSendAt,
  onOpenChange,
  onConfirm,
}: {
  pending: boolean
  initialSendAt?: string
  onOpenChange: (open: boolean) => void
  onConfirm: (sendAt: string) => void
}) {
  const retrying = initialSendAt !== undefined
  const [now, setNow] = React.useState(Date.now)
  const [initial] = React.useState(() => {
    if (initialSendAt === undefined) return relativeScheduledTime(30, now, 5)
    // 重试必须保留原始时刻。夏令时回拨时，同一个本地时间可以对应两个时刻。
    const date = new Date(initialSendAt)
    return { value: localMinute(date), instant: date.getTime() }
  })
  const [value, setValue] = React.useState(initial.value)
  const [presetLabel, setPresetLabel] = React.useState("")
  const [presetInstant, setPresetInstant] = React.useState<number | undefined>(initial.instant)
  // 对话框可能长时间开着，预设与最小可选时间需要随当前时间刷新，
  // 否则「30 分钟后」会变成过去时间。
  React.useEffect(() => {
    const refresh = () => setNow(Date.now())
    const timer = window.setInterval(refresh, 30_000)
    window.addEventListener("focus", refresh)
    return () => {
      window.clearInterval(timer)
      window.removeEventListener("focus", refresh)
    }
  }, [])
  const minimumSendAt = minimumSendTime(now)
  const scheduledInstant = retrying ? initial.instant : presetInstant
  const scheduledValue =
    scheduledInstant === undefined ? value : localMinute(new Date(scheduledInstant))
  const feedback = scheduledTimeFeedback(scheduledValue, now, scheduledInstant)
  const selectedPreset = scheduledSendPresets.find((preset) => preset.label === presetLabel)
  // 日历预设跨日或跨周后可能已改变含义，只清除选中提示，保留原发送时间。
  const activePresetLabel =
    selectedPreset && (presetInstant !== undefined || selectedPreset.resolve(now).value === value)
      ? presetLabel
      : ""

  function submit(event: React.FormEvent<HTMLFormElement>) {
    event.preventDefault()
    if (pending) return
    const current = Date.now()
    const result = scheduledTimeFeedback(scheduledValue, current, scheduledInstant)
    if (!result.ok) {
      setNow(current)
      toast({ title: uiText(retrying ? expiredScheduleRetryMessage : result.message) })
      return
    }
    onConfirm(result.date.toISOString())
  }

  return (
    <form className="grid min-w-0 gap-4" onSubmit={submit}>
      {!retrying && (
        <div className="grid grid-cols-2 gap-2 @max-3xs:grid-cols-1">
          {scheduledSendPresets.map((preset) => (
            <Button
              type="button"
              key={preset.label}
              disabled={pending}
              aria-pressed={activePresetLabel === preset.label}
              variant={activePresetLabel === preset.label ? "secondary" : "outline"}
              size="lg"
              className="group min-w-0 justify-start px-2 tabular-nums aria-pressed:border-brand/40 aria-pressed:bg-brand-soft aria-pressed:text-brand-strong sm:px-3"
              onClick={() => {
                const current = Date.now()
                setNow(current)
                const next = preset.resolve(current)
                setValue(next.value)
                setPresetInstant(next.instant)
                setPresetLabel(preset.label)
              }}
            >
              {activePresetLabel === preset.label ? (
                <Check aria-hidden="true" className="text-icon-selected" />
              ) : (
                <Clock3
                  aria-hidden="true"
                  className="text-icon-muted transition-colors group-hover:text-icon-hover group-focus-visible:text-icon-hover"
                />
              )}
              <span className="truncate">{uiText(preset.label)}</span>
            </Button>
          ))}
        </div>
      )}
      <div className="grid gap-2">
        <Label htmlFor="schedule-send-at">{uiText("发送时间")}</Label>
        <Input
          id="schedule-send-at"
          className="min-w-0 bg-background tabular-nums read-only:bg-muted/40 aria-invalid:border-destructive/70 aria-invalid:focus-visible:ring-destructive/20"
          type="datetime-local"
          disabled={pending}
          aria-invalid={!feedback.ok}
          aria-describedby="schedule-send-feedback"
          readOnly={retrying}
          value={scheduledValue}
          min={presetInstant === undefined ? localMinute(minimumSendAt) : undefined}
          onChange={(event) => {
            if (retrying) return
            setNow(Date.now())
            setValue(event.target.value)
            setPresetInstant(undefined)
            setPresetLabel("")
          }}
        />
        <p
          id="schedule-send-feedback"
          role="status"
          className={cn(
            "flex items-start gap-2 rounded-lg border px-3 py-2.5 text-[13px] leading-5 tabular-nums",
            feedback.ok
              ? "border-border/70 bg-muted/40 text-muted-foreground"
              : "border-destructive/25 bg-destructive/5 text-destructive"
          )}
        >
          {feedback.ok ? (
            <Clock3 aria-hidden="true" className="mt-0.5 size-4 shrink-0" />
          ) : (
            <CircleAlert aria-hidden="true" className="mt-0.5 size-4 shrink-0" />
          )}
          {uiText(retrying && !feedback.ok ? expiredScheduleRetryMessage : feedback.message)}
        </p>
      </div>
      <DialogFooter className="grid grid-cols-2 justify-end border-t pt-3 sm:flex @max-3xs:grid-cols-1">
        <Button
          type="button"
          variant="outline"
          onClick={() => onOpenChange(false)}
          disabled={pending}
        >
          <span className="truncate">{uiText("取消")}</span>
        </Button>
        <Button type="submit" disabled={pending || !feedback.ok}>
          {pending && <LoaderCircle aria-hidden="true" className="motion-safe:animate-spin" />}
          <span className="truncate">
            {pending ? uiText("正在设置...") : uiText(retrying ? "重试原排期" : "确认定时")}
          </span>
        </Button>
      </DialogFooter>
    </form>
  )
}
