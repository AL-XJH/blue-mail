import type { MailMessage } from "./api-types"

export type MailNotificationState = { latest: bigint | null; ids: Set<string> }

// Go 的 RFC3339Nano 会裁掉尾零。字符串比较会把整秒排在小数秒之后，
// 直接 Date.parse 又会丢掉毫秒以下的时间。先折算时区，再补回完整的小数部分。
function receivedInstant(value: string) {
  const fraction = /\.(\d{1,9})(?:Z|[+-]\d\d:\d\d)$/.exec(value)?.[1]
  const second = Date.parse(fraction ? value.replace("." + fraction, "") : value)
  if (!Number.isFinite(second)) return null
  return BigInt(second) * 1_000_000n + BigInt((fraction ?? "").padEnd(9, "0"))
}

// 只记录最新时刻的 ID，允许同一时刻投递多封。首载建立基线，旧探针不能使基线倒退。
export function inboxArrivals<T extends Pick<MailMessage, "id" | "mailboxId" | "receivedAt">>(
  items: readonly T[],
  mailboxId: string,
  previous?: MailNotificationState
) {
  let latest = previous?.latest ?? null
  let ids = new Set(previous?.ids)
  const arrivals: T[] = []
  for (const item of items) {
    if (item.mailboxId !== mailboxId) continue
    const instant = receivedInstant(item.receivedAt)
    if (instant === null) continue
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
