import { authSessionGeneration } from "./auth-session"
import type { ScheduledSend, ScheduleSendPayload } from "./api-types"
import { ComposeDeliveryInterrupted } from "./compose-delivery"
import { matchesSchedule } from "./compose-receipts"
import { ApiError, errorMessage } from "./ui-errors"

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
  renewBatch: () => void,
  previousUnconfirmed = 0
) {
  const generation = authSessionGeneration()
  const scheduled: ScheduledSend[] = []
  const confirmedIds = new Set<string>()
  try {
    for (const payload of payloads) {
      const row = await create(payload)
      if (
        generation !== authSessionGeneration() ||
        !matchesSchedule(row, payload) ||
        confirmedIds.has(row.id)
      )
        throw new Error("无法确认定时发送结果，请先检查定时发送列表。")
      confirmedIds.add(row.id)
      scheduled.push(row)
    }
    return scheduled
  } catch (error) {
    const rejected =
      generation === authSessionGeneration() &&
      (error instanceof ComposeDeliveryInterrupted ||
        (error instanceof ApiError && [400, 401, 403, 404, 413, 422, 429].includes(error.status)))
    // 已撤销的任务仍占用去重 ID，重放会在那一行收到 409。结果不明时保留整批，
    // 让原请求能逐条确认并补齐。重放收到明确拒绝也不能消除上次请求的不确定性。
    if (!rejected || previousUnconfirmed) {
      throw new ScheduleRollbackError(
        error,
        Math.max(previousUnconfirmed, scheduled.length + (rejected ? 0 : 1))
      )
    }
    const results = await Promise.allSettled(
      scheduled.map(async (item) => {
        if (generation !== authSessionGeneration()) throw new ApiError(401, "unauthorized")
        return cancel(item.id)
      })
    )
    const failed = results.filter(
      (result) => result.status === "rejected" || result.value?.ok !== true
    ).length
    if (failed) throw new ScheduleRollbackError(error, failed)
    // 已撤销的行仍占用由批次号、内容和时间算出的 ID。确认全部回滚后，重试必须换批次。
    if (scheduled.length && payloads[0].batchId) renewBatch()
    throw error
  }
}
