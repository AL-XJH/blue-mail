import { formatDateTime } from "@/lib/utils"
import { type Language } from "@/lib/language"

export type ScheduleDraft = {
  title: string
  start: string
  durationMinutes: number
  reminderMinutes: number | null
  repeat: "none" | "daily" | "weekly" | "monthly" | "yearly"
  allDay: boolean
  customDuration: boolean
  customReminder: boolean
  lunar: boolean
  location: string
  description: string
}

function pad(value: number) {
  return String(value).padStart(2, "0")
}

export function defaultScheduleStartValue() {
  const date = new Date()
  date.setSeconds(0, 0)
  // 下一个整点。原来的 `% 60 || 60` 在整点那一分钟会算出 0，
  // 默认开始时间就等于「现在」，日程一创建就已经是过去时间。
  date.setMinutes(date.getMinutes() + (60 - (date.getMinutes() % 60)))
  return toDateTimeLocalValue(date)
}

export function toDateTimeLocalValue(date: Date) {
  return `${String(date.getFullYear()).padStart(4, "0")}-${pad(date.getMonth() + 1)}-${pad(date.getDate())}T${pad(date.getHours())}:${pad(date.getMinutes())}`
}

export function normalizeSchedule(schedule: ScheduleDraft): ScheduleDraft {
  return {
    ...schedule,
    title: schedule.title.trim(),
    location: schedule.location.trim(),
    description: schedule.description.trim(),
  }
}

export function scheduleToFile(schedule: ScheduleDraft) {
  const ics = scheduleToIcs(schedule)
  const filename = `${safeFilename(schedule.title || "schedule")}.ics`
  return new File([ics], filename, { type: "text/calendar;charset=utf-8" })
}

function scheduleToIcs(schedule: ScheduleDraft) {
  const { start, end } = requireScheduleDates(schedule)
  const description = [schedule.description, schedule.lunar && lunarStartNote(schedule.start)]
    .filter(Boolean)
    .join("\n")
  const uid = `${Date.now()}-${Math.random().toString(36).slice(2)}@blue-mail`
  const lines = [
    "BEGIN:VCALENDAR",
    "VERSION:2.0",
    "PRODID:-//BlueMail Email//Webmail//CN",
    "CALSCALE:GREGORIAN",
    "METHOD:PUBLISH",
    "BEGIN:VEVENT",
    `UID:${uid}`,
    `DTSTAMP:${toIcsDateTime(new Date())}`,
    schedule.allDay ? `DTSTART;VALUE=DATE:${toIcsDate(start)}` : `DTSTART:${toIcsDateTime(start)}`,
    schedule.allDay ? `DTEND;VALUE=DATE:${toIcsDate(end)}` : `DTEND:${toIcsDateTime(end)}`,
    `SUMMARY:${escapeIcs(schedule.title)}`,
    schedule.location ? `LOCATION:${escapeIcs(schedule.location)}` : "",
    description ? `DESCRIPTION:${escapeIcs(description)}` : "",
    schedule.repeat !== "none" ? `RRULE:FREQ=${schedule.repeat.toUpperCase()}` : "",
  ].filter(Boolean)
  // null 表示不附带提醒。0 对应「准时」，需要显式的零偏移提醒。
  if (schedule.reminderMinutes !== null)
    lines.push(
      "BEGIN:VALARM",
      schedule.reminderMinutes === 0 ? "TRIGGER:PT0M" : `TRIGGER:-PT${schedule.reminderMinutes}M`,
      "ACTION:DISPLAY",
      `DESCRIPTION:${escapeIcs(schedule.title)}`,
      "END:VALARM"
    )
  lines.push("END:VEVENT", "END:VCALENDAR")
  return `${lines.map(foldIcsLine).join("\r\n")}\r\n`
}

// datetime-local 允许输入夏令时跳过的分钟，Date 会把它推到下一小时。
// 校验回显值和最终要写入日历的年份，避免导出与用户输入不一致的时间。
export function scheduleDates(schedule: ScheduleDraft) {
  const { start: value, durationMinutes, reminderMinutes, allDay } = schedule
  if (
    !/^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}$/.test(value) ||
    (reminderMinutes !== null && (!Number.isSafeInteger(reminderMinutes) || reminderMinutes < 0)) ||
    (!allDay && (!Number.isSafeInteger(durationMinutes) || durationMinutes < 1))
  )
    return
  const day = value.slice(0, 10)
  const start = new Date(allDay ? day + "T00:00" : value)
  const local = toDateTimeLocalValue(start)
  if (start.getFullYear() < 1 || (allDay ? local.slice(0, 10) !== day : local !== value)) return
  const end = new Date(start)
  // 全天事件按本地日历推进，跨夏令时的一天可能只有 23 小时或长达 25 小时。
  if (allDay) end.setDate(start.getDate() + 1)
  else end.setTime(start.getTime() + durationMinutes * 60_000)
  const year = (date: Date) => (allDay ? date.getFullYear() : date.getUTCFullYear())
  if (!(end > start && year(start) >= 1 && year(end) <= 9999)) return
  return { start, end }
}

function requireScheduleDates(schedule: ScheduleDraft) {
  const dates = scheduleDates(schedule)
  if (!dates) throw new RangeError("请检查日程的开始时间、持续时间和提醒时间。")
  return dates
}

// 用所选本地日期核对农历。按日历日构造 UTC 正午，避免跨时区或夏令时改变日期。
export function lunarStartNote(start: string) {
  const day = start.slice(0, 10)
  const date = new Date(day + "T12:00:00Z")
  if (!Number.isFinite(date.getTime()) || date.toISOString().slice(0, 10) !== day) return ""
  try {
    const formatter = new Intl.DateTimeFormat("zh-CN-u-ca-chinese", {
      timeZone: "UTC",
      year: "numeric",
      month: "long",
      day: "numeric",
    })
    if (formatter.resolvedOptions().calendar !== "chinese") return ""
    return "首日农历 " + formatter.format(date) + "日"
  } catch {
    return ""
  }
}

export function scheduleTimeLabel(schedule: ScheduleDraft, language: Language = "zh-CN") {
  const label = gregorianTimeLabel(schedule, language)
  const note = schedule.lunar && lunarStartNote(schedule.start)
  return note ? label + "（" + note + "）" : label
}

function gregorianTimeLabel(schedule: ScheduleDraft, language: Language) {
  const { start, end } = requireScheduleDates(schedule)
  if (schedule.allDay) {
    return start.toLocaleDateString(language, {
      year: "numeric",
      month: "2-digit",
      day: "2-digit",
    })
  }
  const until =
    toIcsDate(start) === toIcsDate(end)
      ? formatTimeOnly(end, language)
      : formatDateTime(end.toISOString(), language)
  return formatDateTime(start.toISOString(), language) + " - " + until
}

function toIcsDateTime(date: Date) {
  return `${String(date.getUTCFullYear()).padStart(4, "0")}${pad(date.getUTCMonth() + 1)}${pad(date.getUTCDate())}T${pad(date.getUTCHours())}${pad(date.getUTCMinutes())}${pad(date.getUTCSeconds())}Z`
}

function toIcsDate(date: Date) {
  return `${String(date.getFullYear()).padStart(4, "0")}${pad(date.getMonth() + 1)}${pad(date.getDate())}`
}

function formatTimeOnly(date: Date, language: Language = "zh-CN") {
  return date.toLocaleTimeString(language, { hour: "2-digit", minute: "2-digit" })
}

export function durationLabel(minutes: number) {
  if (minutes % 1440 === 0) return `${minutes / 1440}天`
  if (minutes % 60 === 0) return `${minutes / 60}小时`
  return `${minutes}分钟`
}

export function reminderLabel(minutes: number | null) {
  if (minutes === null) return "不提醒"
  if (minutes <= 0) return "准时"
  return `${durationLabel(minutes)}前`
}

export function repeatLabel(repeat: ScheduleDraft["repeat"]) {
  return (
    { none: "永不", daily: "每天", weekly: "每周", monthly: "每月", yearly: "每年" } as Record<
      ScheduleDraft["repeat"],
      string
    >
  )[repeat]
}

function safeFilename(value: string) {
  // 与服务端一样去除方向控制符，避免扩展名显示错位。64 个 UTF-16 单元
  // 加上 .ics 最多 196 字节，截断后还要去掉落单的代理码元。
  return (
    value
      .replace(/[\p{Bidi_Control}\p{Cc}]/gu, "")
      .trim()
      .replace(/[\\/:*?"<>|]+/g, "-")
      .replace(/\s+/g, "-")
      .slice(0, 64)
      .replace(/\p{Cs}/gu, "") || "schedule"
  )
}

function escapeIcs(value: string) {
  return value
    .replace(/\\/g, "\\\\")
    .replace(/\r\n?|\n/g, "\\n")
    .replace(/,/g, "\\,")
    .replace(/;/g, "\\;")
}

// RFC 5545 §3.1：内容行按 75 字节折行，续行以一个空格开头。
// 按字符迭代，确保不会截断 UTF-8 多字节字符。
function foldIcsLine(line: string) {
  const encoder = new TextEncoder()
  const parts: string[] = []
  let current = ""
  let currentBytes = 0
  let limit = 75
  for (const char of line) {
    const charBytes = encoder.encode(char).length
    if (currentBytes + charBytes > limit) {
      parts.push(current)
      current = char
      currentBytes = charBytes
      limit = 74
    } else {
      current += char
      currentBytes += charBytes
    }
  }
  parts.push(current)
  return parts.join("\r\n ")
}
