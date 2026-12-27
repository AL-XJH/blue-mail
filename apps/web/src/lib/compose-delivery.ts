import { checkDraftSchedules } from "./draft-schedule"

export type ComposeDeliveryBlock =
  | "inactive"
  | "permission"
  | "sender"
  | "draft-conflict"
  | "draft-scheduled"

export function composeSendSubmission<T>(payloads: T[], separate: boolean) {
  return { payloads, separate }
}

type ComposeDeliveryState = {
  active: boolean
  canSend: boolean
  canSchedule: boolean
  senderId?: string
  draftConflict: boolean
  linkedSchedule?: boolean
}

export function composeDeliveryBlock(
  state: ComposeDeliveryState,
  mailboxId: string | undefined,
  scheduled: boolean
): ComposeDeliveryBlock | undefined {
  if (!state.active) return "inactive"
  if (!state.canSend || (scheduled && !state.canSchedule)) return "permission"
  if (!mailboxId || state.senderId !== mailboxId) return "sender"
  if (state.draftConflict) return "draft-conflict"
  if (state.linkedSchedule) return "draft-scheduled"
}

// A save can start a follow-up save. Resolve the draft identity only after both finish.
// Read the current intent and permissions again after each await.
export async function deliverAfterDraftSaves(
  currentBlock: () => ComposeDeliveryBlock | undefined,
  pendingSave: () => Promise<boolean> | null,
  deliver: () => void
): Promise<ComposeDeliveryBlock | undefined> {
  for (;;) {
    const blocked = currentBlock()
    if (blocked) return blocked
    const save = pendingSave()
    if (!save) {
      deliver()
      return
    }
    await save
  }
}

// 本地中断发生在发出请求之前。定时批次回滚时无需把这一条当成结果未知。
export class ComposeDeliveryInterrupted extends Error {}

// 未编辑的草稿不会触发保存检查。离线队列恢复后、第一条 POST 前再查一次，
// 不能复用打开草稿时的侧栏结果，也不能在分别发送的后续行拦住本批刚建的排期。
export async function verifyDraftDelivery(
  current: () => ComposeDeliveryState,
  mailboxId: string | undefined,
  draftId: string,
  scheduled: boolean,
  load: (id: string) => Promise<{ items: Parameters<typeof checkDraftSchedules>[0] }>,
  protect: () => void
) {
  const state = current()
  if (composeDeliveryBlock(state, mailboxId, scheduled) || !mailboxId) {
    throw new ComposeDeliveryInterrupted("写信窗口、发件邮箱或权限已变化，已停止提交。")
  }
  if (!draftId || !state.canSchedule) return
  const result = await load(mailboxId)
  const latest = current()
  if (!latest.canSchedule || composeDeliveryBlock(latest, mailboxId, scheduled)) {
    throw new ComposeDeliveryInterrupted("写信窗口、发件邮箱或权限已变化，已停止提交。")
  }
  if (checkDraftSchedules(result?.items, mailboxId, draftId)) {
    protect()
    throw new ComposeDeliveryInterrupted("原草稿已关联定时发送，请先核对排期并另存草稿。")
  }
}

// 离线恢复或分别发送时，后续请求可能比确认发送晚很久。每次 POST 前重新
// 核对当前写信窗口和权限，已收到的回执仍由原批次处理。
export function guardComposeDelivery<T extends { mailboxId?: string }, R>(
  current: () => ComposeDeliveryState,
  scheduled: boolean,
  submit: (payload: T) => Promise<R>
) {
  return (payload: T) => {
    const block = composeDeliveryBlock(current(), payload.mailboxId, scheduled)
    if (block) throw new ComposeDeliveryInterrupted("写信窗口、发件邮箱或权限已变化，已停止提交。")
    return submit(payload)
  }
}
