import type { QueryFunctionContext } from "@tanstack/react-query"
import { api, type Mailbox, type MailStats, type MailStatsSummary } from "./api"
import { authSessionGeneration } from "./auth-session"

// 单邮箱完整统计与轻量摘要共用同一组计数。只从新请求补齐摘要，避免把水合的
// 旧报告标为新鲜，也不能把文件夹明细或垃圾判定计数带到资料概览和邮件页。
export async function fetchProfileStats({
  client,
  queryKey: [, mailboxId],
  signal,
}: QueryFunctionContext<readonly ["mail-stats-full", string]>) {
  const generation = authSessionGeneration()
  const key = ["mail-stats", mailboxId]
  const before = client.getQueryState(key)
  const started = Date.now()
  const stats = await api.mailStats(mailboxId, signal)
  signal.throwIfAborted()
  if (
    !mailboxId ||
    !stats ||
    generation !== authSessionGeneration() ||
    before?.isInvalidated ||
    (before && before.fetchStatus !== "idle") ||
    before !== client.getQueryState(key)
  )
    return stats

  const { totalMessages, unreadMessages, starredMessages, storageBytes, quotaBytes, quotaUsedPct } =
    stats
  const summary: MailStatsSummary = {
    totalMessages,
    unreadMessages,
    starredMessages,
    storageBytes,
    quotaBytes,
    quotaUsedPct,
  }
  // 明细聚合可能耗时较长，摘要从请求开始时计龄，不延长缓存有效期。
  if (Object.values(summary).every((value) => Number.isFinite(value) && value >= 0)) {
    client.setQueryData(key, summary, { updatedAt: started })
  }
  return stats
}

export type CleanupPayload = Parameters<typeof api.cleanupMail>[0]

// 只比较清理目标，不让其它文件夹收信或更新已读状态打断确认。
export function cleanupScope(mailbox: Mailbox, stats: MailStats, target: CleanupPayload["target"]) {
  const role = target === "empty-trash" ? "trash" : target === "empty-spam" ? "spam" : "inbox"
  const folder = stats.byFolder.find((row) => row.role === role)
  return JSON.stringify([
    mailbox.id,
    mailbox.address,
    mailbox.userId,
    mailbox.access,
    mailbox.status,
    mailbox.createdAt,
    folder?.folder,
    folder?.count,
    folder?.bytes,
    role === "inbox" ? folder?.unread : undefined,
  ])
}
