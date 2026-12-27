import type { ScheduledSend, ScheduleSendPayload } from "./api-types"
import { ComposeDeliveryInterrupted } from "./compose-delivery"
import { matchesSchedule } from "./compose-receipts"
import { ApiError, errorMessage } from "./ui-errors"

export type ScheduledTimeResult =
  { ok: true; date: Date } | { ok: false; reason: "invalid" | "past" | "too-far" }

function localMinute(date: Date) {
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

export function validateScheduledLocalTime(
  value: string,
  now = Date.now(),
  presetInstant?: number
): ScheduledTimeResult {
  if (!/^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}$/.test(value)) return { ok: false, reason: "invalid" }
  const date = new Date(presetInstant ?? value)
  if (!Number.isFinite(date.getTime()) || localMinute(date) !== value)
    return { ok: false, reason: "invalid" }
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

// 预览和提交都以选中的时间点为准。跨夏令时后，发送时的偏移量可能与现在不同。
export function scheduledTimeFeedback(value: string, now: number, presetInstant?: number) {
  const result = validateScheduledLocalTime(value, now, presetInstant)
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

export class ScheduleRollbackError extends Error {
  constructor(
    cause: unknown,
    readonly unconfirmed: number
  ) {
    super(errorMessage(cause), { cause })
  }
}

export async function submitScheduledBatch(
  payloads: ScheduleSendPayload[],
  create: (payload: ScheduleSendPayload) => Promise<ScheduledSend>,
  cancel: (id: string) => Promise<{ ok: boolean }>,
  renewBatch: () => void
) {
  const scheduled: ScheduledSend[] = []
  const confirmedIds = new Set<string>()
  try {
    for (const payload of payloads) {
      const row = await create(payload)
      if (!matchesSchedule(row, payload) || confirmedIds.has(row.id))
        throw new Error("无法确认定时发送结果，请先检查定时发送列表。")
      confirmedIds.add(row.id)
      scheduled.push(row)
    }
    return scheduled
  } catch (error) {
    const results = await Promise.allSettled(scheduled.map(async (item) => cancel(item.id)))
    const failed = results.filter(
      (result) => result.status === "rejected" || result.value?.ok !== true
    ).length
    // 超时或回执损坏时，最后一条也可能已经创建成功，不能换批次绕过服务端去重。
    const rejected =
      error instanceof ComposeDeliveryInterrupted ||
      (error instanceof ApiError && [400, 401, 403, 404, 413, 422, 429].includes(error.status))
    const unconfirmed = failed + (rejected ? 0 : 1)
    if (unconfirmed) throw new ScheduleRollbackError(error, unconfirmed)
    // 已撤销的行仍占用由批次号、内容和时间算出的 ID。确认全部回滚后，重试必须换批次。
    if (scheduled.length && payloads[0].batchId) renewBatch()
    throw error
  }
}
