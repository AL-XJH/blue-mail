import * as React from "react"
import { defaultScheduleStartValue, type ScheduleDraft } from "@/components/mail-schedule-utils"
import { calendarTimeProblem } from "@/lib/compose-calendar"
import { Button } from "@/components/ui/button"
import { Checkbox } from "@/components/ui/checkbox"
import {
  Dialog,
  DialogContent,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from "@/components/ui/dialog"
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
import { uiText, useLanguage as useUiLanguage } from "@/lib/language"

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
  onConfirm: (schedule: ScheduleDraft) => void
}) {
  useUiLanguage()

  const [duration, setDuration] = React.useState("60")
  const [reminder, setReminder] = React.useState("15")
  const [repeat, setRepeat] = React.useState<ScheduleDraft["repeat"]>("none")
  const [allDay, setAllDay] = React.useState(false)
  const [customDuration, setCustomDuration] = React.useState(false)
  const [customReminder, setCustomReminder] = React.useState(false)
  const [lunar, setLunar] = React.useState(false)
  const [startValue, setStartValue] = React.useState("")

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
    onConfirm({
      title,
      ...time,
      repeat,
      customDuration,
      customReminder,
      lunar,
      location: String(form.get("location") || ""),
      description: String(form.get("description") || ""),
    })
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
      <DialogContent className="w-[min(92vw,36rem)] max-w-none">
        <DialogHeader>
          <DialogTitle>{uiText("新建日程")}</DialogTitle>
        </DialogHeader>
        <form className="space-y-5" onSubmit={submit}>
          <Input
            name="title"
            placeholder={uiText("输入日程主题")}
            autoFocus
            aria-label={uiText("日程主题")}
            className="text-sm"
          />
          <div className="grid gap-4">
            <ScheduleRow label={uiText("开始")}>
              <Input
                name="start"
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
            <ScheduleRow label={uiText("持续")}>
              {customDuration ? (
                <Input
                  name="customDuration"
                  type="number"
                  required={!allDay}
                  min={1}
                  defaultValue="60"
                />
              ) : (
                <Select value={duration} onValueChange={setDuration}>
                  <SelectTrigger>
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
            <ScheduleRow label={uiText("提醒")}>
              {customReminder ? (
                <Input name="customReminder" type="number" required min={0} defaultValue="15" />
              ) : (
                <Select value={reminder} onValueChange={setReminder}>
                  <SelectTrigger>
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
                <SelectTrigger>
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
                label={uiText("农历")}
                checked={lunar}
                onCheckedChange={setLunar}
              />
            </ScheduleRow>
            <ScheduleRow label={uiText("位置")}>
              <Input name="location" placeholder={uiText("请输入位置")} />
            </ScheduleRow>
            <ScheduleRow label={uiText("描述")}>
              <Input name="description" placeholder={uiText("输入描述")} />
            </ScheduleRow>
          </div>
          <DialogFooter>
            <Button type="button" variant="outline" onClick={() => onOpenChange(false)}>
              {uiText("取消")}
            </Button>
            <Button type="submit">{uiText("确定")}</Button>
          </DialogFooter>
        </form>
      </DialogContent>
    </Dialog>
  )
}

function ScheduleRow({ label, children }: { label: string; children: React.ReactNode }) {
  useUiLanguage()

  return (
    <div className="grid gap-2 sm:grid-cols-[3rem_minmax(0,1fr)_5.5rem] sm:items-center">
      <Label className="text-base font-normal">{uiText(label)}</Label>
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
    <div className="flex items-center gap-2">
      <Checkbox
        id={id}
        checked={checked}
        onCheckedChange={(value) => onCheckedChange(value === true)}
      />
      <Label htmlFor={id} className="cursor-pointer text-sm font-normal">
        {uiText(label)}
      </Label>
    </div>
  )
}
