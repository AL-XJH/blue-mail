export type ScheduledTimeResult =
  { ok: true; date: Date } | { ok: false; reason: "invalid" | "past" | "too-far" }

export function localMinute(date: Date) {
  const pad = (value: number) => String(value).padStart(2, "0")
  return `${date.getFullYear()}-${pad(date.getMonth() + 1)}-${pad(date.getDate())}T${pad(date.getHours())}:${pad(date.getMinutes())}`
}

// 夏令时回拨时同一分钟会出现两次。相对预设必须保留计算出的时间点，
// 直接把 datetime-local 的显示值解析回 Date 会默认选中较早的一次。
export function relativeScheduledTime(minutes: number, now = Date.now(), step = 1) {
  const target = Math.ceil((now + minutes * 60_000) / 60_000) * 60_000
  const roundUp = (step - (new Date(target).getMinutes() % step)) % step
  const instant = target + roundUp * 60_000
  return { value: localMinute(new Date(instant)), instant }
}

function morningAtNine(now: number, monday: boolean) {
  const date = new Date(now)
  const days = monday ? (8 - date.getDay()) % 7 || 7 : 1
  date.setDate(date.getDate() + days)
  date.setHours(9, 0, 0, 0)
  return { value: localMinute(date), instant: undefined }
}

// 仅在点击时计算选中的时间。表单输入、时钟刷新无需反复生成四份预设。
export const scheduledSendPresets = [
  { label: "30 分钟后", resolve: (now: number) => relativeScheduledTime(30, now) },
  { label: "2 小时后", resolve: (now: number) => relativeScheduledTime(120, now) },
  { label: "明早 9 点", resolve: (now: number) => morningAtNine(now, false) },
  { label: "下周一 9 点", resolve: (now: number) => morningAtNine(now, true) },
] as const

export function validateScheduledLocalTime(
  value: string,
  now = Date.now(),
  presetInstant?: number
): ScheduledTimeResult {
  if (!/^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}$/.test(value)) return { ok: false, reason: "invalid" }
  const date = new Date(presetInstant ?? value)
  if (!Number.isFinite(date.getTime()) || localMinute(date) !== value)
    return { ok: false, reason: "invalid" }
  return validateScheduledInstant(date, now)
}

function validateScheduledInstant(date: Date, now: number): ScheduledTimeResult {
  if (!Number.isFinite(date.getTime())) return { ok: false, reason: "invalid" }
  if (date.getTime() <= now + 60_000) return { ok: false, reason: "past" }
  const latest = new Date(now)
  latest.setFullYear(latest.getFullYear() + 1)
  if (date.getTime() > latest.getTime()) return { ok: false, reason: "too-far" }
  return { ok: true, date }
}

const scheduledTimeErrors = {
  invalid: "请选择有效的本地发送时间。",
  past: "发送时间与当前时间的间隔需超过 1 分钟。",
  "too-far": "定时发送时间必须在一年内。",
}

export const expiredScheduleRetryMessage = "原排期已无法重试，请核对「定时发送」和「已发送」。"

// 确认之后使用原时间点复核，避免把夏令时回拨的时间再次解析为本地时间。
export function scheduledSubmissionError(sendAt: string, retrying: boolean) {
  const result = validateScheduledInstant(new Date(sendAt), Date.now())
  if (!result.ok) return retrying ? expiredScheduleRetryMessage : scheduledTimeErrors[result.reason]
}

// 预览和提交都以选中的时间点为准。跨夏令时后，发送时的偏移量可能与现在不同。
export function scheduledTimeFeedback(value: string, now: number, presetInstant?: number) {
  const result =
    presetInstant === undefined
      ? validateScheduledLocalTime(value, now)
      : validateScheduledInstant(new Date(presetInstant), now)
  if (!result.ok) return { ...result, message: scheduledTimeErrors[result.reason] }

  const { date } = result
  const offset = -date.getTimezoneOffset()
  const pad = (n: number) => String(n).padStart(2, "0")
  const hours = pad(Math.floor(Math.abs(offset) / 60))
  const minutes = pad(Math.abs(offset) % 60)
  const zone = `UTC${offset < 0 ? "-" : "+"}${hours}:${minutes}`
  const remaining = Math.ceil((date.getTime() - now) / 60_000)
  const duration = [
    [Math.floor(remaining / 1440), "天"],
    [Math.floor((remaining % 1440) / 60), "小时"],
    [remaining % 60, "分钟"],
  ]
    .filter(([count]) => count)
    .map(([count, unit]) => count + " " + unit)
    .join(" ")
  const weekday = "日一二三四五六"[date.getDay()]
  return { ...result, message: `周${weekday}（${zone}），约 ${duration}后发送。` }
}
