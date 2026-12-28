import assert from "node:assert/strict"
import { test } from "node:test"
import {
  analyzeStorage,
  createStorageScan,
  rankStorage,
  storagePeriod,
} from "../src/lib/mail-storage-analysis.ts"

const row = (received, bytes, sender = "a@example.org", folder = "Inbox") => ({
  received,
  bytes,
  sender,
  folder,
})

test("local calendar boundaries include today, fill empty days and compare the preceding week", () => {
  const period = storagePeriod(7, new Date(2026, 0, 3, 12))
  const { start, previous, end } = period
  assert.equal(start, +new Date(2025, 11, 28))
  assert.equal(previous, +new Date(2025, 11, 21))
  assert.equal(end, +new Date(2026, 0, 4))
  const result = analyzeStorage(
    [
      row(previous - 1, 1),
      row(previous, 2),
      row(start - 1, 4),
      row(start, 8),
      row(end - 1, 16),
      row(end, 32),
      row(NaN, 64),
    ],
    period
  )
  assert.deepEqual(result.total, { count: 2, bytes: 24 })
  assert.deepEqual(result.previous, { count: 2, bytes: 6 })
  assert.deepEqual(
    result.trend.map((d) => d.bytes),
    [8, 0, 0, 0, 0, 0, 16]
  )
})

test("UTC query covers local midnight and daylight saving does not shift buckets", (t) => {
  const original = process.env.TZ
  t.after(() => {
    if (original === undefined) delete process.env.TZ
    else process.env.TZ = original
  })
  process.env.TZ = "Asia/Shanghai"
  assert.equal(storagePeriod(7, new Date(2026, 0, 3)).query, "after:2025-12-20")
  process.env.TZ = "America/New_York"
  for (const [month, date, hours] of [
    [2, 8, 23],
    [10, 1, 25],
  ]) {
    const period = storagePeriod(30, new Date(2026, month, date + 1))
    const [a, b] = period.buckets.slice(-2)
    assert.equal(b - a, hours * 3600000)
    const { trend } = analyzeStorage([row(a, 10), row(b - 1, 20), row(b, 30)], period)
    assert.equal(trend.length, 30)
    assert.deepEqual(
      trend.slice(-2).map((d) => d.count),
      [2, 1]
    )
  }
})

test("all-time ranks include older messages and zero-byte mail, with twelve monthly buckets", () => {
  const period = storagePeriod("all", new Date(2024, 1, 29))
  assert.equal(period.query, "")
  const result = analyzeStorage(
    [
      row(+new Date(2023, 1, 28), 99, "", "__proto__"),
      row(+new Date(2023, 2, 1), 0),
      row(+new Date(2024, 1, 29), 1),
    ],
    period
  )
  assert.deepEqual(result.total, { count: 3, bytes: 100 })
  assert.deepEqual(result.earlier, { count: 1, bytes: 99 })
  assert.equal(result.trend.length, 12)
  assert.equal(result.trend[0].count, 1)
  assert.equal(result.trend[11].bytes, 1)
  assert.equal(rankStorage(result.senders, "bytes")[0].key, "")
  assert.equal(rankStorage(result.senders, "count")[0].key, "a@example.org")
  assert.equal(rankStorage(result.folders, "bytes")[0].key, "__proto__")
  assert.equal(result.senders[0].key, "")
})

test("folder and sender drill-down also scope the trend and comparison", () => {
  const period = storagePeriod(30, new Date(2026, 11, 20))
  const rows = [
    row(period.start, 3, ""),
    row(period.previous, 2, ""),
    row(period.start, 4, "", "Archive"),
    row(period.start, 1),
    row(period.previous, 8),
  ]
  const result = analyzeStorage(rows, period, { folder: "Inbox", sender: "" })
  assert.deepEqual(result.total, { count: 1, bytes: 3 })
  assert.equal(result.previous.bytes, 2)
  assert.equal(result.trend[0].bytes, 3)
  assert.deepEqual(result.folders, [{ key: "Inbox", count: 1, bytes: 3 }])
  assert.deepEqual(result.senders, [{ key: "", count: 1, bytes: 3 }])
  assert.equal(analyzeStorage(rows, period, { folder: "Trash" }).total.count, 0)
})

const item = (id, folder = "Inbox") => ({ id, ...row(1, 42, "  A@EXAMPLE.ORG ", folder) })
const noop = () => {}

test("scan rotates folders, deduplicates moves and retains only analysis fields", async () => {
  const scan = createStorageScan(["Inbox", "Sent", "Inbox"])
  const calls = []
  const progress = []
  await scan.readBatch(
    new AbortController().signal,
    async (folder, cursor) => {
      calls.push([folder, cursor])
      if (folder === "Sent") return { items: [item("1", folder), item("2", folder)] }
      if (cursor) return { items: [item("3")] }
      return { items: [{ ...item("1"), subject: "discard" }], nextCursor: "more" }
    },
    (p) => progress.push(p)
  )
  assert.deepEqual(calls, [
    ["Inbox", ""],
    ["Sent", ""],
    ["Inbox", "more"],
  ])
  assert.deepEqual(
    progress.map((p) => p.done),
    [0, 1, 2]
  )
  assert.deepEqual(scan.snapshot(), {
    done: 2,
    total: 2,
    scanned: 3,
    changed: true,
    rows: [row(1, 42), row(1, 42, "a@example.org", "Sent"), row(1, 42)],
  })
})

test("scan has a per-action page budget and resumes without replaying earlier pages", async () => {
  const scan = createStorageScan(["Inbox"])
  const signal = new AbortController().signal
  const load = async (_, cursor) => {
    const n = Number(cursor) + 1
    return { items: [item(String(n))], nextCursor: n < 14 ? String(n) : "", totalCount: 14 }
  }
  await scan.readBatch(signal, load, noop)
  const partial = scan.snapshot()
  assert.equal(partial.scanned, 12)
  assert.equal(partial.done, 0)
  await scan.readBatch(signal, load, noop)
  assert.equal(scan.snapshot().scanned, 14)
  assert.equal(scan.snapshot().done, 1)
  assert.equal(scan.snapshot().changed, false)
  assert.equal(partial.rows.length, 12)
})

test("aborted and failed reads leave the uncommitted page available for retry", async () => {
  const scan = createStorageScan(["Inbox"])
  const controller = new AbortController()
  await assert.rejects(
    scan.readBatch(
      controller.signal,
      async (_, cursor) => {
        if (!cursor) return { items: [item("1")], nextCursor: "retry", totalCount: 3 }
        controller.abort()
        return { items: [item("2")] }
      },
      noop
    ),
    { name: "AbortError" }
  )
  const signal = new AbortController().signal
  await assert.rejects(
    scan.readBatch(
      signal,
      async () => {
        throw new Error("offline")
      },
      noop
    ),
    /offline/
  )
  assert.equal(scan.snapshot().scanned, 1)
  await scan.readBatch(
    signal,
    async (_, cursor) => {
      assert.equal(cursor, "retry")
      return { items: [item("2")], totalCount: 2 }
    },
    noop
  )
  assert.equal(scan.snapshot().scanned, 2)
  assert.equal(scan.snapshot().changed, true)
})

test("cyclic cursors, invalid sizes, times and wrong-folder pages cannot corrupt a scan", async () => {
  const scan = createStorageScan(["Inbox"])
  const signal = new AbortController().signal
  await assert.rejects(
    scan.readBatch(
      signal,
      async (_, cursor) => ({
        items: [item(cursor || "first")],
        nextCursor: cursor === "A" ? "B" : "A",
      }),
      noop
    )
  )
  for (const invalid of [{ bytes: -1 }, { bytes: NaN }, { received: NaN }, { folder: "Sent" }]) {
    await assert.rejects(
      scan.readBatch(
        signal,
        async (_, cursor) => {
          assert.equal(cursor, "B")
          return { items: [item("3"), { ...item("4"), ...invalid }] }
        },
        noop
      ),
      /分页/
    )
    assert.equal(scan.snapshot().scanned, 2)
  }
})

test("an overlapping batch cannot consume another folder or commit a stale page", async () => {
  const scan = createStorageScan(["Inbox", "Sent"])
  const signal = new AbortController().signal
  const pending = Promise.withResolvers()
  const requests = []
  const load = async (folder) => {
    requests.push(folder)
    return folder === "Inbox" ? pending.promise : { items: [item("sent", folder)] }
  }
  const first = scan.readBatch(signal, load, noop)
  await assert.rejects(
    scan.readBatch(signal, async () => ({ items: [item("duplicate")] }), noop),
    /分析中/
  )
  pending.resolve({ items: [item("first")] })
  await first
  assert.deepEqual(requests, ["Inbox", "Sent"])
  assert.deepEqual(
    scan.snapshot().rows.map((r) => r.folder),
    ["Inbox", "Sent"]
  )
})

test("a paused batch can resume before the aborted transport settles", async () => {
  const scan = createStorageScan(["Inbox"])
  const old = new AbortController()
  const stale = Promise.withResolvers()
  const first = scan.readBatch(old.signal, () => stale.promise, noop)
  old.abort()
  const current = Promise.withResolvers()
  const next = scan.readBatch(new AbortController().signal, () => current.promise, noop)
  stale.resolve({ items: [item("stale")] })
  await assert.rejects(first, { name: "AbortError" })
  await assert.rejects(
    scan.readBatch(new AbortController().signal, async () => ({ items: [] }), noop),
    /分析中/
  )
  current.resolve({ items: [item("new")] })
  await next
  assert.equal(scan.snapshot().scanned, 1)
  assert.equal(scan.snapshot().changed, false)
})
