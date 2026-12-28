import type { MailMessage } from "./api-types"
import { validMailRow } from "./mail-message-cache"

export type MailNotificationState = { latest: bigint | null; ids: Set<string> }

// Go 的 RFC3339Nano 会裁掉尾零。字符串比较会把整秒排在小数秒之后，
// 直接 Date.parse 又会丢掉毫秒以下的时间。先折算时区，再补回完整的小数部分。
function receivedInstant(value: string) {
  // Date.parse 也接受单独的年份、本地时间和 24:00，并会把不存在的日期
  // 滚到下个月。先检查原始日历日期，再换算时区，避免误判跨日的有效投递。
  const match =
    /^(\d{4}-\d\d-\d\d)(T(?:[01]\d|2[0-3]):[0-5]\d:[0-5]\d)(?:\.(\d{1,9}))?(Z|[+-](?:[01]\d|2[0-3]):[0-5]\d)$/.exec(
      value
    )
  if (!match) return null
  const [, date, time, fraction, zone] = match
  const second = Date.parse(date + time + zone)
  if (!Number.isFinite(second)) return null
  if (Number(date.slice(-2)) > 28 && new Date(date).toISOString().slice(0, 10) !== date) return null
  return BigInt(second) * 1_000_000n + BigInt((fraction ?? "").padEnd(9, "0"))
}

// 只记录最新时刻的 ID，允许同一时刻投递多封。首载建立基线，旧探针不能使基线倒退。
export function inboxArrivals<T extends MailMessage>(
  items: readonly T[],
  mailboxId: string,
  previous?: MailNotificationState
) {
  let latest = previous?.latest ?? null
  let ids = new Set(previous?.ids)
  const arrivals: T[] = []
  // 非收件箱视图使用独立探针，可能命中会话快照。先核对整行，避免错误数据
  // 进入通知点击回调，或把基准时间推到未来导致后续真实来信被忽略。
  const seen = new Set<string>()
  if (!Array.isArray(items)) return { state: { latest, ids }, arrivals }
  for (const item of items) {
    if (
      !validMailRow(item) ||
      item.mailboxId !== mailboxId ||
      item.externalAccountId ||
      item.folder !== "Inbox" ||
      seen.has(item.id)
    )
      continue
    const instant = receivedInstant(item.receivedAt)
    if (instant === null) continue
    seen.add(item.id)
    if (
      previous &&
      !previous.ids.has(item.id) &&
      (previous.latest === null || instant >= previous.latest)
    ) {
      arrivals.push(item)
    }
    if (latest === null || instant > latest) {
      latest = instant
      ids = new Set()
    }
    if (instant === latest) ids.add(item.id)
  }
  return { state: { latest, ids }, arrivals }
}
