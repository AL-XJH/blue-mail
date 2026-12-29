import { toDateTimeLocalValue, type ScheduleDraft } from "@/components/mail-schedule-utils"

// datetime-local 不核对本地时区。日期归一化或夏令时跳时会改变邀请的实际时间，
// 必须在生成正文和 ICS 之前按本地日期、时分回读。全天仅取日期。
export function calendarTimeProblem({
  start,
  allDay,
  durationMinutes,
  reminderMinutes,
}: Pick<ScheduleDraft, "start" | "allDay" | "durationMinutes" | "reminderMinutes">) {
  const value = allDay ? start.slice(0, 10) + "T00:00" : start
  const date = new Date(value)
  const local = toDateTimeLocalValue(date)
  if (
    !/^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}$/.test(value) ||
    (allDay ? local.slice(0, 10) !== value.slice(0, 10) : local !== value)
  )
    return "请选择有效的日程开始时间。"
  const end = allDay
    ? new Date(date.getFullYear(), date.getMonth(), date.getDate() + 1)
    : new Date(date.getTime() + durationMinutes * 60_000)
  const year = (d: Date) => (allDay ? d.getFullYear() : d.getUTCFullYear())
  if (
    (!allDay && (!Number.isSafeInteger(durationMinutes) || durationMinutes < 1)) ||
    !Number.isFinite(end.getTime()) ||
    year(date) < 1000 ||
    year(end) > 9999
  )
    return "请检查日程开始时间和持续时长。"
  if (reminderMinutes !== null && (!Number.isSafeInteger(reminderMinutes) || reminderMinutes < 0))
    return "请填写有效的提醒分钟数。"
}
