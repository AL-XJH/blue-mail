import * as React from "react"
import { CalendarDays } from "lucide-react"
import { cn } from "@/lib/utils"
import { ComposerDialogHeading } from "@/components/mail-composer-parts"
import {
  type ScheduleDraft,
  durationLabel,
  lunarStartNote,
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
import { Input } from "@/components/ui/input"
import { Label } from "@/components/ui/label"
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from "@/components/ui/select"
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
  { value: "none", label: "不提醒" },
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

  const [duration, setDuration] = React.useState("60")
  const [reminder, setReminder] = React.useState("15")
  const [repeat, setRepeat] = React.useState<ScheduleDraft["repeat"]>("none")
  const [allDay, setAllDay] = React.useState(false)
  const [customDuration, setCustomDuration] = React.useState(false)
  const [customReminder, setCustomReminder] = React.useState(false)
  const [durationInput, setDurationInput] = React.useState("60")
  const [reminderInput, setReminderInput] = React.useState("15")
  const [lunar, setLunar] = React.useState(false)
  const [startValue, setStartValue] = React.useState("")
  const lunarNote = React.useMemo(() => lunar && lunarStartNote(startValue), [lunar, startValue])

  React.useEffect(() => {
    if (open) setStartValue(defaultScheduleStartValue())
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
    event.stopPropagation()
    const form = new FormData(event.currentTarget)
    const title = String(form.get("title") || "").trim()
    if (!title) {
      toast({ title: uiText("请输入日程主题") })
      return
    }
    const durationMinutes = Number(customDuration ? durationInput : duration)
    const reminderMinutes = customReminder
      ? Number(reminderInput)
      : reminder === "none"
        ? null
        : Number(reminder)
    const schedule = {
      title,
      start: startValue,
      allDay,
      durationMinutes,
      reminderMinutes,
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
    if (lunar && !lunarNote) {
      toast({ title: uiText("无法显示农历，请取消勾选后重试。") })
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
    setDurationInput("60")
    setReminderInput("15")
    setLunar(false)
  }

  return (
    <Dialog open={open} onOpenChange={onOpenChange}>
      <DialogContent
        aria-describedby={undefined}
        className="w-[min(94vw,36rem)] max-w-none gap-3 bg-card p-4 sm:gap-4 sm:p-5"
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
            <ScheduleRow label={uiText("开始")}>
              <Input
                name="start"
                aria-label={uiText("开始")}
                required
                type={allDay ? "date" : "datetime-local"}
                value={allDay ? startValue.slice(0, 10) : startValue}
                onChange={(event) => changeStart(event.currentTarget.value)}
              />
              <CheckLabel
                id="schedule-all-day"
                label={uiText("全天")}
                checked={allDay}
                onCheckedChange={setAllDay}
              />
            </ScheduleRow>
            {/* 全天日程按日历日结束。保留切换前的时长输入，但不让它参与表单校验。 */}
            <fieldset hidden={allDay} disabled={allDay} className="min-w-0">
              <ScheduleRow label={uiText("持续")}>
                {customDuration ? (
                  <Input
                    name="customDuration"
                    required
                    type="number"
                    min={1}
                    aria-label={uiText("持续时间（分钟）")}
                    value={durationInput}
                    onChange={(event) => setDurationInput(event.target.value)}
                  />
                ) : (
                  <Select value={duration} onValueChange={setDuration}>
                    <SelectTrigger aria-label={uiText("持续")}>
                      <SelectValue />
                    </SelectTrigger>
                    <SelectContent>
                      {durationOptions.map((item) => (
                        <SelectItem key={item.value} value={item.value}>
                          {uiText(item.label)}
                        </SelectItem>
                      ))}
                    </SelectContent>
                  </Select>
                )}
                <CheckLabel
                  id="schedule-custom-duration"
                  label={uiText("自定义")}
                  checked={customDuration}
                  onCheckedChange={setCustomDuration}
                />
              </ScheduleRow>
            </fieldset>
            <ScheduleRow label={uiText("提醒")}>
              {customReminder ? (
                <Input
                  name="customReminder"
                  required
                  type="number"
                  min={0}
                  aria-label={uiText("提前提醒（分钟）")}
                  value={reminderInput}
                  onChange={(event) => setReminderInput(event.target.value)}
                />
              ) : (
                <Select value={reminder} onValueChange={setReminder}>
                  <SelectTrigger aria-label={uiText("提醒")}>
                    <SelectValue />
                  </SelectTrigger>
                  <SelectContent>
                    {reminderOptions.map((item) => (
                      <SelectItem key={item.value} value={item.value}>
                        {uiText(item.label)}
                      </SelectItem>
                    ))}
                  </SelectContent>
                </Select>
              )}
              <CheckLabel
                id="schedule-custom-reminder"
                label={uiText("自定义")}
                checked={customReminder}
                onCheckedChange={setCustomReminder}
              />
            </ScheduleRow>
            <ScheduleRow label={uiText("重复")}>
              <Select
                value={repeat}
                onValueChange={(value) => setRepeat(value as ScheduleDraft["repeat"])}
              >
                <SelectTrigger aria-label={uiText("重复")}>
                  <SelectValue />
                </SelectTrigger>
                <SelectContent>
                  {repeatOptions.map((item) => (
                    <SelectItem key={item.value} value={item.value}>
                      {uiText(item.label)}
                    </SelectItem>
                  ))}
                </SelectContent>
              </Select>
              <CheckLabel
                id="schedule-lunar"
                label={uiText("标注农历")}
                checked={lunar}
                onCheckedChange={setLunar}
              />
            </ScheduleRow>
            {lunar && (
              <p
                role="status"
                className="rounded-lg bg-muted px-3 py-2 text-xs leading-5 text-muted-foreground"
              >
                {lunarNote
                  ? uiText("{0}。标注将写入日程卡片和附件描述，重复仍按公历计算。", [lunarNote])
                  : uiText("无法显示农历，请检查开始日期或取消勾选。")}
              </p>
            )}
            <ScheduleRow label={uiText("位置")}>
              <Input
                name="location"
                aria-label={uiText("位置")}
                placeholder={uiText("请输入位置")}
              />
            </ScheduleRow>
            <ScheduleRow label={uiText("描述")}>
              <Input
                name="description"
                aria-label={uiText("描述")}
                placeholder={uiText("输入描述")}
              />
            </ScheduleRow>
          </div>
          <DialogFooter className="flex-row justify-end border-t pt-3 [&>button]:flex-1 sm:[&>button]:flex-none">
            <Button type="button" variant="outline" onClick={() => onOpenChange(false)}>
              {uiText("取消")}
            </Button>
            <Button
              type="submit"
              className="bg-brand-strong text-brand-foreground hover:bg-brand-strong/90 active:bg-brand-strong"
            >
              {uiText("确定")}
            </Button>
          </DialogFooter>
        </form>
      </DialogContent>
    </Dialog>
  )
}

function ScheduleRow({ label, children }: { label: string; children: React.ReactNode }) {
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
      <Label className="text-[13px] text-muted-foreground transition-colors group-focus-within:text-brand-strong sm:text-sm">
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
