import { invalidateMailQueries } from "./mail-message-cache"
import { isCancelledError, type QueryClient } from "@tanstack/react-query"
import type { ListResponse, ScheduledSend } from "./api-types"

type ScheduleLink = Pick<ScheduledSend, "draftId" | "mailboxId" | "status">

// 保存草稿会改写关联排期，删除则会撤销排期。接口只返回前 200 条，
// 且所有活跃排期都在失败记录之前。满页全是活跃排期时，无法排除下一条就是目标。
export function checkDraftSchedules(
  items: ScheduleLink[] | undefined,
  mailboxId: string,
  draftId: string
) {
  if (
    !Array.isArray(items) ||
    items.some(
      (item) =>
        item?.mailboxId !== mailboxId ||
        !["pending", "sending", "failed"].includes(item.status) ||
        (item.draftId !== undefined && typeof item.draftId !== "string")
    )
  ) {
    throw new Error("无法确认草稿的定时发送状态，请刷新后重试。")
  }
  if (items.some((item) => item.draftId === draftId)) return true
  if (items.length >= 200 && !items.some((item) => item.status === "failed")) {
    throw new Error("定时发送列表未完整显示，请先处理部分待发送任务，再编辑草稿。")
  }
  return false
}

// 聚合列表没有当前邮箱，单邮箱视图也可能还在首载或持有过期的排期。
// 与侧栏共用同一邮箱的在途查询。查询失败时交给打开草稿的错误提示处理。
export async function draftHasSchedule(
  client: QueryClient,
  mailboxId: string,
  draftId: string,
  load: (mailboxId: string) => Promise<ListResponse<ScheduledSend>>
) {
  const queryKey = ["scheduled-sends", mailboxId]
  const before = client.getQueryState(queryKey)?.dataUpdateCount ?? 0
  const request = client.fetchQuery({
    queryKey,
    queryFn: () => load(mailboxId),
    staleTime: 0,
    retry: false,
  })
  const cache = client.getQueryCache()
  const query = cache.find<ListResponse<ScheduledSend>>({ queryKey, exact: true })
  try {
    await request
  } catch (error) {
    if (!isCancelledError(error)) throw error
  }
  // 有旧缓存时，取消 fetchQuery 也会正常返回取消前的快照。若新建或取消排期
  // 已经触发补查，跟随同一查询的新请求；没有新结果就不能凭旧列表放行。
  if (query?.state.fetchStatus === "fetching") await query.promise
  if (
    !query ||
    cache.get(query.queryHash) !== query ||
    query.state.fetchStatus !== "idle" ||
    query.state.status !== "success" ||
    query.state.isInvalidated ||
    query.state.dataUpdateCount <= before
  ) {
    throw new Error("无法确认草稿的定时发送状态，请刷新后重试。")
  }
  return checkDraftSchedules(query.state.data?.items, mailboxId, draftId)
}

// Checking a schedule and reading the draft are independent. Delay using the
// detail until the check passes, and stop reading if editing is blocked.
export async function loadDraftForEditing<T>(
  intent: AbortSignal,
  loadDetail: (signal: AbortSignal) => Promise<T>,
  hasSchedule?: () => Promise<boolean>
): Promise<{ scheduled: true } | { scheduled: false; detail: T }> {
  intent.throwIfAborted()
  const controller = new AbortController()
  // 排期查询与侧栏共享，不能取消底层查询。切换草稿时立即结束本次等待，
  // 即使离线排期尚未恢复，或详情请求忽略了取消信号。
  let abort!: () => void
  const canceled = new Promise<never>((_, reject) => {
    abort = () => {
      reject(intent.reason)
      controller.abort(intent.reason)
    }
    intent.addEventListener("abort", abort, { once: true })
  })
  try {
    // 两个请求并行，任一失败都要结束等待。详情先成功时仍须等排期检查通过。
    const request = loadDetail(controller.signal).then(
      (detail) => ({ ok: true as const, detail }),
      (error: unknown) => ({ ok: false as const, error })
    )
    if (hasSchedule) {
      const check = hasSchedule()
      const scheduled = await Promise.race([
        check,
        request.then((result) => {
          if (!result.ok) throw result.error
          return check
        }),
        canceled,
      ])
      intent.throwIfAborted()
      if (scheduled) return { scheduled: true }
    }
    const result = await Promise.race([request, canceled])
    intent.throwIfAborted()
    if (!result.ok) throw result.error
    return { scheduled: false, detail: result.detail }
  } finally {
    intent.removeEventListener("abort", abort)
    controller.abort()
  }
}

// 写入前启动的首载可能仍在飞行。若继续复用，紧接着打开草稿会漏掉新排期。
export function refreshDraftSchedules(client: QueryClient, mailboxId?: string) {
  return invalidateMailQueries(
    client,
    (key) => key[0] === "scheduled-sends" && (!mailboxId || key[1] === mailboxId)
  )
}
