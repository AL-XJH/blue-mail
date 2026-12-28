export type StorageDays = 7 | 30 | "all"
export type StorageMetric = "bytes" | "count"
export type StorageRow = {
  folder: string
  sender: string
  received: number
  bytes: number
}
export type StorageTotals = { count: number; bytes: number }
export type StorageGroup = StorageTotals & { key: string }

// The API interprets after: as UTC midnight. Round down for the query, then
// apply exact local calendar boundaries here (including 23/25-hour days).
export function storagePeriod(days: StorageDays, now: Date) {
  const year = now.getFullYear()
  const month = now.getMonth()
  const tomorrow = now.getDate() + 1
  const day = (offset: number) => new Date(year, month, tomorrow + offset).getTime()
  const monthly = days === "all"
  const start = monthly ? -Infinity : day(-days)
  const previous = monthly ? -Infinity : day(-2 * days)
  const buckets = Array.from({ length: monthly ? 12 : days }, (_, i) =>
    monthly ? new Date(year, month - 11 + i, 1).getTime() : day(i - days)
  )
  return {
    days,
    start,
    previous,
    end: day(0),
    buckets,
    query: monthly ? "" : "after:" + new Date(previous).toISOString().slice(0, 10),
  }
}
export type StoragePeriod = ReturnType<typeof storagePeriod>

function empty(): StorageTotals {
  return { count: 0, bytes: 0 }
}

function add(total: StorageTotals, bytes: number) {
  total.count++
  total.bytes += bytes
}

function group(groups: Map<string, StorageGroup>, key: string, bytes: number) {
  const entry = groups.get(key) ?? { key, ...empty() }
  add(entry, bytes)
  groups.set(key, entry)
}

export function rankStorage(groups: readonly StorageGroup[], metric: StorageMetric) {
  const secondary = metric === "bytes" ? "count" : "bytes"
  return [...groups].sort(
    (a, b) => b[metric] - a[metric] || b[secondary] - a[secondary] || a.key.localeCompare(b.key)
  )
}

// All views use the same population. A missing sender is distinct from both
// an unfiltered view and a literal address named like the UI placeholder.
export function analyzeStorage(
  rows: readonly StorageRow[],
  period: StoragePeriod,
  filter: { folder?: string; sender?: string } = {}
) {
  const total = empty()
  const previous = empty()
  const earlier = empty()
  const trend = period.buckets.map((start) => ({ start, ...empty() }))
  const folders = new Map<string, StorageGroup>()
  const senders = new Map<string, StorageGroup>()
  for (const { folder, sender, received, bytes } of rows) {
    if (
      (filter.folder !== undefined && folder !== filter.folder) ||
      (filter.sender !== undefined && sender !== filter.sender) ||
      !(received >= period.previous && received < period.end)
    )
      continue
    if (received < period.start) {
      add(previous, bytes)
      continue
    }
    add(total, bytes)
    group(folders, folder, bytes)
    group(senders, sender, bytes)
    let index = trend.length - 1
    while (index >= 0 && received < trend[index].start) index--
    add(trend[index] ?? earlier, bytes)
  }
  return {
    total,
    previous,
    earlier,
    trend,
    folders: [...folders.values()],
    senders: [...senders.values()],
  }
}

type StoragePage = {
  items: (StorageRow & { id: string })[]
  nextCursor?: string
  totalCount?: number
}

export const storagePageSize = 50
const pagesPerBatch = 12

// Keep one cursor per folder. Round-robin gives small folders a chance to
// finish in the first batch even if Inbox has thousands of messages.
export function createStorageScan(folders: readonly string[]) {
  const queue = [...new Set(folders)].map((folder) => ({
    folder,
    cursor: "",
    cursors: new Set<string>(),
    read: 0,
    expected: undefined as number | undefined,
  }))
  const total = queue.length
  const seen = new Set<string>()
  const rows: StorageRow[] = []
  let changed = false
  let active: AbortSignal | undefined
  const progress = () => ({ done: total - queue.length, total, scanned: rows.length })
  return {
    snapshot: () => ({ ...progress(), rows: rows.slice(), changed }),
    async readBatch(
      signal: AbortSignal,
      load: (folder: string, cursor: string) => Promise<StoragePage>,
      report: (value: ReturnType<typeof progress>) => void
    ) {
      signal.throwIfAborted()
      if (active && !active.aborted) throw new Error("邮件正在分析中")
      active = signal
      try {
        for (let i = 0; i < pagesPerBatch && queue.length; i++) {
          signal.throwIfAborted()
          const current = queue[0]
          const { items, nextCursor, totalCount } = await load(current.folder, current.cursor)
          signal.throwIfAborted()
          // Reject an entire bad page before committing any rows or advancing
          // its cursor. A retry can then resume at the failed request.
          if (
            items.length > storagePageSize ||
            (nextCursor && (!items.length || current.cursors.has(nextCursor))) ||
            items.some(
              (item) =>
                item.folder !== current.folder ||
                !Number.isSafeInteger(item.bytes) ||
                item.bytes < 0 ||
                !Number.isFinite(item.received)
            )
          ) {
            throw new Error("无法确认统计分页数据")
          }
          for (const { id, folder, sender, received, bytes } of items) {
            if (seen.has(id)) {
              changed = true
              continue
            }
            seen.add(id)
            rows.push({ folder, sender: sender.trim().toLowerCase(), received, bytes })
          }
          current.read += items.length
          current.expected ??= totalCount
          if (totalCount !== undefined && current.expected !== totalCount) changed = true
          queue.shift()
          if (nextCursor) {
            current.cursor = nextCursor
            current.cursors.add(nextCursor)
            queue.push(current)
          } else if (current.expected !== undefined && current.expected !== current.read) {
            changed = true
          }
          report(progress())
        }
      } finally {
        // A paused request may settle after its replacement already started.
        if (active === signal) active = undefined
      }
    },
  }
}
