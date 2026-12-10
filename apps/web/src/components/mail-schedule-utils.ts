import { formatDateTime } from "@/lib/utils"
import { type Language } from "@/lib/language"

export type ScheduleDraft = {
  title: string
  start: string
  durationMinutes: number
  reminderMinutes: number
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

export function defaultScheduledSendValue() {
  const date = new Date(Date.now() + 30 * 60 * 1000)
  // 秒归零再向上取整到 5 分钟，否则弹窗里显示的默认值会带秒级偏差，
  // 且用户不动它直接提交时，服务端读到的时间可能刚好早于当前时间。
  date.setSeconds(0, 0)
  const add = (5 - (date.getMinutes() % 5)) % 5
  date.setMinutes(date.getMinutes() + add)
  return toDateTimeLocalValue(date)
}

export function scheduledSendPresets() {
  return [
    { label: "30 分钟后", value: toDateTimeLocalValue(new Date(Date.now() + 30 * 60 * 1000)) },
    { label: "2 小时后", value: toDateTimeLocalValue(new Date(Date.now() + 2 * 60 * 60 * 1000)) },
    { label: "明早 9 点", value: toDateTimeLocalValue(nextMorningAtNine()) },
    { label: "下周一 9 点", value: toDateTimeLocalValue(nextMondayAtNine()) },
  ]
}

function nextMorningAtNine() {
  const date = new Date()
  date.setDate(date.getDate() + 1)
  date.setHours(9, 0, 0, 0)
  return date
}

function nextMondayAtNine() {
  const date = new Date()
  const day = date.getDay()
  const daysUntilMonday = (8 - day) % 7 || 7
  date.setDate(date.getDate() + daysUntilMonday)
  date.setHours(9, 0, 0, 0)
  return date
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
  return `${date.getFullYear()}-${pad(date.getMonth() + 1)}-${pad(date.getDate())}T${pad(date.getHours())}:${pad(date.getMinutes())}`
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
  const start = parseScheduleStart(schedule)
  const end = scheduleEndDate(schedule, start)
  const uid = `${Date.now()}-${Math.random().toString(36).slice(2)}@lanqin-email`
  const lines = [
    "BEGIN:VCALENDAR",
    "VERSION:2.0",
    "PRODID:-//LanQin Email//Webmail//CN",
    "CALSCALE:GREGORIAN",
    "METHOD:PUBLISH",
    "BEGIN:VEVENT",
    `UID:${uid}`,
    `DTSTAMP:${toIcsDateTime(new Date())}`,
    schedule.allDay ? `DTSTART;VALUE=DATE:${toIcsDate(start)}` : `DTSTART:${toIcsDateTime(start)}`,
    schedule.allDay ? `DTEND;VALUE=DATE:${toIcsDate(end)}` : `DTEND:${toIcsDateTime(end)}`,
    `SUMMARY:${escapeIcs(schedule.title)}`,
    schedule.location ? `LOCATION:${escapeIcs(schedule.location)}` : "",
    schedule.description ? `DESCRIPTION:${escapeIcs(schedule.description)}` : "",
    schedule.repeat !== "none" ? `RRULE:FREQ=${schedule.repeat.toUpperCase()}` : "",
  ].filter(Boolean)
  if (schedule.reminderMinutes > 0) {
    lines.push(
      "BEGIN:VALARM",
      `TRIGGER:-PT${schedule.reminderMinutes}M`,
      "ACTION:DISPLAY",
      `DESCRIPTION:${escapeIcs(schedule.title)}`,
      "END:VALARM"
    )
  }
  lines.push("END:VEVENT", "END:VCALENDAR")
  return `${lines.map(foldIcsLine).join("\r\n")}\r\n`
}

function scheduleEndDate(schedule: ScheduleDraft, start = parseScheduleStart(schedule)) {
  if (schedule.allDay) {
    // 全天事件按本地日历日期推进一天，避免 DST 切换日的 23/25 小时日长影响 DTEND。
    return new Date(start.getFullYear(), start.getMonth(), start.getDate() + 1)
  }
  return new Date(start.getTime() + schedule.durationMinutes * 60 * 1000)
}

export function scheduleTimeLabel(
  schedule: ScheduleDraft,
  language: Language = "zh-CN",
  start = parseScheduleStart(schedule)
) {
  if (schedule.allDay) {
    return start.toLocaleDateString(language, {
      year: "numeric",
      month: "2-digit",
      day: "2-digit",
    })
  }
  return `${formatDateTime(start.toISOString(), language)} - ${formatTimeOnly(scheduleEndDate(schedule, start), language)}`
}

function parseScheduleStart(schedule: ScheduleDraft) {
  const value = schedule.allDay ? `${schedule.start.slice(0, 10)}T00:00` : schedule.start
  const date = new Date(value)
  return Number.isNaN(date.getTime()) ? new Date() : date
}

function toIcsDateTime(date: Date) {
  return `${date.getUTCFullYear()}${pad(date.getUTCMonth() + 1)}${pad(date.getUTCDate())}T${pad(date.getUTCHours())}${pad(date.getUTCMinutes())}${pad(date.getUTCSeconds())}Z`
}

function toIcsDate(date: Date) {
  return `${date.getFullYear()}${pad(date.getMonth() + 1)}${pad(date.getDate())}`
}

function formatTimeOnly(date: Date, language: Language = "zh-CN") {
  return date.toLocaleTimeString(language, { hour: "2-digit", minute: "2-digit" })
}

export function durationLabel(minutes: number) {
  if (minutes % 1440 === 0) return `${minutes / 1440}天`
  if (minutes % 60 === 0) return `${minutes / 60}小时`
  return `${minutes}分钟`
}

export function reminderLabel(minutes: number) {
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
  return (
    value
      .trim()
      .replace(/[\\/:*?"<>|]+/g, "-")
      .replace(/\s+/g, "-")
      .slice(0, 64) || "schedule"
  )
}

function escapeIcs(value: string) {
  return value
    .replace(/\\/g, "\\\\")
    .replace(/\n/g, "\\n")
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
