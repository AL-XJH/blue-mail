import * as React from "react"
import { calendarTimeProblem } from "@/lib/compose-calendar"
import { CalendarDays, X } from "lucide-react"
import { cn, isComposing } from "@/lib/utils"
import { ActionLabel } from "@/components/action-label"
import { ComposerDialogHeading } from "@/components/mail-composer-parts"
import { mailReaderActionClassName } from "@/lib/mail-reader-styles"
import {
  type ScheduleDraft,
  durationLabel,
  normalizeSchedule,
  reminderLabel,
  repeatLabel,
  scheduleToFile,
  scheduleTimeLabel,
  defaultScheduleStartValue,
  scheduleDates,
} from "@/components/mail-schedule-utils"
import { Button } from "@/components/ui/button"
import { Checkbox } from "@/components/ui/checkbox"
import { Dialog, DialogContent, DialogFooter } from "@/components/ui/dialog"
import { Input, NativeSelect } from "@/components/ui/input"
import { Label } from "@/components/ui/label"
import { toast } from "@/hooks/use-toast"
import { type Language, uiText, useLanguage as useUiLanguage } from "@/lib/language"

function scheduleToNodeAttributes(schedule: ScheduleDraft, language: Language) {
  return {
    title: schedule.title,
    time: scheduleTimeLabel(schedule, language),
    duration: schedule.allDay
      ? uiText("全天", undefined, language)
      : uiText(durationLabel(schedule.durationMinutes), undefined, language),
    reminder: uiText(reminderLabel(schedule.reminderMinutes), undefined, language),
    repeat: uiText(repeatLabel(schedule.repeat), undefined, language),
    location: schedule.location,
    description: schedule.description,
  }
}

const durationOptions = [
  { value: "15", label: "15分钟" },
  { value: "30", label: "30分钟" },
  { value: "60", label: "1小时" },
  { value: "120", label: "2小时" },
  { value: "1440", label: "1天" },
]
const reminderOptions = [
  { value: "0", label: "准时" },
  { value: "5", label: "5分钟前" },
  { value: "15", label: "15分钟前" },
  { value: "30", label: "30分钟前" },
  { value: "60", label: "1小时前" },
  { value: "1440", label: "1天前" },
]
const repeatOptions = [
  { value: "none", label: "永不" },
  { value: "daily", label: "每天" },
  { value: "weekly", label: "每周" },
  { value: "monthly", label: "每月" },
  { value: "yearly", label: "每年" },
] as const

export default function ScheduleDialog({
  open,
  onOpenChange,
  onConfirm,
}: {
  open: boolean
  onOpenChange: (open: boolean) => void
  onConfirm: (file: File, attrs: ReturnType<typeof scheduleToNodeAttributes>) => boolean
}) {
  const [language] = useUiLanguage()
  const fieldId = React.useId()
  const composing = React.useRef(false)

  const [duration, setDuration] = React.useState("60")
  const [reminder, setReminder] = React.useState("15")
  const [repeat, setRepeat] = React.useState<ScheduleDraft["repeat"]>("none")
  const [allDay, setAllDay] = React.useState(false)
  const [customDuration, setCustomDuration] = React.useState(false)
  const [customReminder, setCustomReminder] = React.useState(false)
  const [lunar, setLunar] = React.useState(false)
  const [startValue, setStartValue] = React.useState("")

  React.useEffect(() => {
    if (open) {
      composing.current = false
      setStartValue(defaultScheduleStartValue())
    }
  }, [open])

  function changeStart(value: string) {
    if (!allDay) {
      setStartValue(value)
      return
    }
    const time = startValue.includes("T") ? startValue.slice(11) : "00:00"
    setStartValue(value ? `${value}T${time}` : "")
  }

  function submit(event: React.FormEvent<HTMLFormElement>) {
    event.preventDefault()
    const form = new FormData(event.currentTarget)
    const title = String(form.get("title") || "").trim()
    if (!title) {
      toast({ title: uiText("请输入日程主题") })
      return
    }
    const time = {
      start: startValue,
      allDay,
      durationMinutes: customDuration ? Number(form.get("customDuration")) : Number(duration),
      reminderMinutes: customReminder
        ? Number(form.get("customReminder") || NaN)
        : Number(reminder),
    }
    const problem = calendarTimeProblem(time)
    if (problem) {
      toast({ title: uiText(problem) })
      return
    }
    const schedule = {
      title,
      ...time,
      repeat,
      customDuration,
      customReminder,
      lunar,
      location: String(form.get("location") || ""),
      description: String(form.get("description") || ""),
    }
    if (!scheduleDates(schedule)) {
      toast({ title: uiText("请检查日程的开始时间、持续时间和提醒时间。") })
      return
    }
    const normalized = normalizeSchedule(schedule)
    if (!onConfirm(scheduleToFile(normalized), scheduleToNodeAttributes(normalized, language)))
      return
    onOpenChange(false)
    event.currentTarget.reset()
    setDuration("60")
    setReminder("15")
    setRepeat("none")
    setAllDay(false)
    setCustomDuration(false)
    setCustomReminder(false)
    setLunar(false)
  }

  return (
    <Dialog open={open} onOpenChange={onOpenChange}>
      <DialogContent
        className="w-[min(94vw,36rem)] max-w-none gap-3 bg-card p-4 sm:gap-4 sm:p-5"
        onCompositionStartCapture={() => {
          composing.current = true
        }}
        onCompositionEndCapture={() => {
          composing.current = false
        }}
        onEscapeKeyDown={(event) => {
          if (composing.current || isComposing(event)) event.preventDefault()
        }}
      >
        <ComposerDialogHeading icon={<CalendarDays />}>{uiText("新建日程")}</ComposerDialogHeading>
        <form className="min-w-0 space-y-3 sm:space-y-4" onSubmit={submit}>
          <Input
            name="title"
            placeholder={uiText("输入日程主题")}
            autoFocus
            aria-label={uiText("日程主题")}
            className="h-10 bg-background font-medium placeholder:font-normal md:text-base"
          />
          <div className="grid gap-2 sm:gap-3">
            <ScheduleRow label={uiText("开始")} htmlFor={`${fieldId}-start`}>
              <Input
                id={`${fieldId}-start`}
                name="start"
                required
                type={allDay ? "date" : "datetime-local"}
                value={allDay ? startValue.slice(0, 10) : startValue}
                onChange={(event) => changeStart(event.currentTarget.value)}
              />
              <CheckLabel
                id={`${fieldId}-all-day`}
                label={uiText("全天")}
                checked={allDay}
                onCheckedChange={setAllDay}
              />
            </ScheduleRow>
            {/* 全天日程按日历日结束。保留切换前的时长输入，但不让它参与表单校验。 */}
            <fieldset hidden={allDay} disabled={allDay} className="min-w-0">
              <ScheduleRow label={uiText("持续")} htmlFor={`${fieldId}-duration`}>
                {customDuration ? (
                  <Input
                    id={`${fieldId}-duration`}
                    name="customDuration"
                    required
                    type="number"
                    min={1}
                    defaultValue="60"
                  />
                ) : (
                  <NativeSelect
                    id={`${fieldId}-duration`}
                    aria-label={uiText("持续")}
                    value={duration}
                    onChange={(event) => setDuration(event.currentTarget.value)}
                  >
                    {durationOptions.map((item) => (
                      <option key={item.value} value={item.value}>
                        {uiText(item.label)}
                      </option>
                    ))}
                  </NativeSelect>
                )}
                <CheckLabel
                  id={`${fieldId}-custom-duration`}
                  label={uiText("自定义")}
                  checked={customDuration}
                  onCheckedChange={setCustomDuration}
                />
              </ScheduleRow>
            </fieldset>
            <ScheduleRow label={uiText("提醒")} htmlFor={`${fieldId}-reminder`}>
              {customReminder ? (
                <Input
                  id={`${fieldId}-reminder`}
                  name="customReminder"
                  required
                  type="number"
                  min={0}
                  defaultValue="15"
                />
              ) : (
                <NativeSelect
                  id={`${fieldId}-reminder`}
                  aria-label={uiText("提醒")}
                  value={reminder}
                  onChange={(event) => setReminder(event.currentTarget.value)}
                >
                  {reminderOptions.map((item) => (
                    <option key={item.value} value={item.value}>
                      {uiText(item.label)}
                    </option>
                  ))}
                </NativeSelect>
              )}
              <CheckLabel
                id={`${fieldId}-custom-reminder`}
                label={uiText("自定义")}
                checked={customReminder}
                onCheckedChange={setCustomReminder}
              />
            </ScheduleRow>
            <ScheduleRow label={uiText("重复")} htmlFor={`${fieldId}-repeat`}>
              <NativeSelect
                id={`${fieldId}-repeat`}
                aria-label={uiText("重复")}
                value={repeat}
                onChange={(event) =>
                  setRepeat(event.currentTarget.value as ScheduleDraft["repeat"])
                }
              >
                {repeatOptions.map((item) => (
                  <option key={item.value} value={item.value}>
                    {uiText(item.label)}
                  </option>
                ))}
              </NativeSelect>
              <CheckLabel
                id={`${fieldId}-lunar`}
                label={uiText("农历")}
                checked={lunar}
                onCheckedChange={setLunar}
              />
            </ScheduleRow>
            <ScheduleRow label={uiText("位置")} htmlFor={`${fieldId}-location`}>
              <Input
                id={`${fieldId}-location`}
                name="location"
                placeholder={uiText("请输入位置")}
              />
            </ScheduleRow>
            <ScheduleRow label={uiText("描述")} htmlFor={`${fieldId}-description`}>
              <Input
                id={`${fieldId}-description`}
                name="description"
                placeholder={uiText("输入描述")}
              />
            </ScheduleRow>
          </div>
          <DialogFooter className="flex-row flex-wrap justify-end border-t pt-3 [&>button]:flex-1 sm:[&>button]:flex-none">
            <Button
              type="button"
              variant="outline"
              className={cn("min-w-0", mailReaderActionClassName)}
              onClick={() => onOpenChange(false)}
            >
              <ActionLabel icon={X}>{uiText("取消")}</ActionLabel>
            </Button>
            <Button type="submit" className="min-w-0">
              <ActionLabel icon={CalendarDays}>{uiText("确定")}</ActionLabel>
            </Button>
          </DialogFooter>
        </form>
      </DialogContent>
    </Dialog>
  )
}

function ScheduleRow({
  label,
  htmlFor,
  children,
}: {
  label: string
  htmlFor: string
  children: React.ReactNode
}) {
  useUiLanguage()

  return (
    <div
      className={cn(
        "group grid min-w-0 items-center gap-x-3 gap-y-1 [&>input]:min-w-0",
        React.Children.count(children) === 1
          ? "grid-cols-[3rem_minmax(0,1fr)]"
          : "grid-cols-[minmax(0,1fr)_auto] sm:grid-cols-[3rem_minmax(0,1fr)_5.5rem] [&>input]:tabular-nums max-sm:[&>input]:col-span-full max-sm:[&>button]:col-span-full"
      )}
    >
      <Label
        htmlFor={htmlFor}
        className="text-[13px] text-muted-foreground transition-colors group-focus-within:text-brand-strong sm:text-sm"
      >
        {uiText(label)}
      </Label>
      {children}
    </div>
  )
}

function CheckLabel({
  id,
  label,
  checked,
  onCheckedChange,
}: {
  id: string
  label: string
  checked: boolean
  onCheckedChange: (checked: boolean) => void
}) {
  useUiLanguage()

  return (
    <div className="col-start-2 row-start-1 flex min-h-6 items-center gap-2 sm:col-start-3">
      <Checkbox
        id={id}
        checked={checked}
        onCheckedChange={(value) => onCheckedChange(value === true)}
      />
      <Label htmlFor={id} className="cursor-pointer text-[13px] font-normal sm:text-sm">
        {uiText(label)}
      </Label>
    </div>
  )
}
