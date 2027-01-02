import type { ScheduledSend, SendQueueItem } from "./api-types"
import { authSessionGeneration } from "./auth-session"
import { isMailRouteId } from "./mail-selection"
import { ApiError } from "./ui-errors"

type Task =
  | Pick<SendQueueItem, "id" | "mailboxId" | "status" | "retryable" | "payloadAvailable">
  | Pick<ScheduledSend, "id" | "mailboxId" | "status">
export type DeliveryAction = "retry" | "cancel" | "cancelSchedule"

type DeliveryApi = {
  retrySendQueue: (id: string) => Promise<Task>
  cancelSendQueue: (id: string) => Promise<Task>
  cancelScheduledSend: (id: string) => Promise<{ ok: boolean }>
}

// 确认弹窗将筛选后的同一批数组交给 mutation。记录发起操作时的会话，
// 避免等待确认或分批请求期间切换账号后，继续提交旧账号的任务。
const batchSessions = new WeakMap<Task[], number>()

export function canRunDeliveryTask(item: Task, action: DeliveryAction) {
  if (action === "retry")
    return (
      item.status === "failed" &&
      (!("retryable" in item) || item.retryable !== false) &&
      (!("payloadAvailable" in item) || item.payloadAvailable !== false)
    )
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

// 轮询会剔除离开当前页的任务。只要某项一直勾选，就沿用它的标识；
// 取消再选、切页后再选同一 ID 时，旧批次的回执不能清掉新勾选。
type DeliverySelection = { ids: string[]; marks: ReadonlyMap<string, symbol> }

export function deliverySelection(ids: string[], previous?: DeliverySelection): DeliverySelection {
  if (ids === previous?.ids) return previous
  const marks = new Map<string, symbol>()
  for (const id of ids) marks.set(id, previous?.marks.get(id) ?? Symbol())
  return { ids, marks }
}

export function finishDeliverySelection(
  current: string[],
  submitted: string[] | undefined,
  completed: Set<string>,
  stillChecked: (id: string) => boolean = () => current === submitted
) {
  if (!submitted || !completed.size) return current
  const remaining = current.filter((id) => !completed.has(id) || !stillChecked(id))
  return remaining.length === current.length ? current : remaining
}
