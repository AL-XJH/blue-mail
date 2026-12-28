import type { ScheduledSend, SendQueueItem } from "./api-types"
import { authSessionGeneration } from "./auth-session"
import { isMailRouteId } from "./mail-selection"
import { ApiError } from "./ui-errors"

type Task =
  | Pick<SendQueueItem, "id" | "mailboxId" | "status" | "retryable">
  | Pick<ScheduledSend, "id" | "mailboxId" | "status">
export type DeliveryAction = "retry" | "cancel" | "cancelSchedule"

type DeliveryApi = {
  retrySendQueue: (id: string) => Promise<Task>
  cancelSendQueue: (id: string) => Promise<Task>
  cancelScheduledSend: (id: string) => Promise<{ ok: boolean }>
}

// 确认弹窗与离线队列会把筛选出的同一批数组交给 mutation。按批次记录
// 用户操作时的会话，避免直到恢复在线、真正开始请求时才读取当前账号。
const batchSessions = new WeakMap<Task[], number>()

export function canRunDeliveryTask(item: Task, action: DeliveryAction) {
  if (action === "retry")
    return item.status === "failed" && (!("retryable" in item) || item.retryable !== false)
  return item.status === "failed" || item.status === (action === "cancel" ? "queued" : "pending")
}

export function eligibleDeliveryTasks<T extends Task>(items: T[], action: DeliveryAction) {
  const eligible = items.filter((item) => canRunDeliveryTask(item, action))
  batchSessions.set(eligible, authSessionGeneration())
  return eligible
}

// 每批最多四个并发请求，单条失败不打断其它任务。重试接口在写入后重新查询，
// worker 可能已经取走或投递了该任务，不能把新状态强行改回 queued。
export async function runDeliveryTasks(items: Task[], action: DeliveryAction, api: DeliveryApi) {
  const generation = batchSessions.get(items) ?? authSessionGeneration()
  const completed = new Set<string>()
  let firstError: unknown
  let next = 0
  async function worker() {
    while (next < items.length && authSessionGeneration() === generation) {
      const item = items[next++]
      try {
        // 列表和排期回执里的 ID 会直接用作重试、撤销接口的单个路径段。
        if (typeof item.id !== "string" || !isMailRouteId(item.id)) {
          throw new Error("无法确认任务编号，请刷新后重试。")
        }
        if (action === "cancelSchedule") {
          const result = await api.cancelScheduledSend(item.id)
          if (result?.ok !== true) throw new Error("无法确认取消结果，请刷新定时发送列表。")
        } else {
          const result = await (action === "retry"
            ? api.retrySendQueue(item.id)
            : api.cancelSendQueue(item.id))
          if (
            result?.id !== item.id ||
            result.mailboxId !== item.mailboxId ||
            (action === "retry"
              ? !["queued", "sending", "delivered"].includes(result.status)
              : result.status !== "canceled")
          ) {
            throw new Error("无法确认操作结果，请刷新发送队列。")
          }
        }
        completed.add(item.id)
      } catch (error) {
        firstError ??= error
      }
    }
  }
  await Promise.all(Array.from({ length: Math.min(4, items.length) }, worker))
  if (authSessionGeneration() !== generation) {
    completed.clear()
    firstError = new ApiError(401, "unauthorized")
  }
  return { completed, failed: items.length - completed.size, firstError }
}

export function finishDeliverySelection(
  current: string[],
  submitted: string[] | undefined,
  completed: Set<string>
) {
  return current === submitted ? current.filter((id) => !completed.has(id)) : current
}
