import assert from "node:assert/strict"
import { test } from "node:test"
import { QueryClient, QueryObserver } from "@tanstack/react-query"
import { draftHasSchedule, loadDraftForEditing, refreshDraftSchedules } from "./draft-schedule"

const scheduled = {
  items: [
    {
      id: "s",
      mailboxId: "b",
      draftId: "d",
      subject: "",
      to: [],
      snippet: "",
      sendAt: "",
      status: "pending" as const,
      createdAt: "",
      updatedAt: "",
    },
  ],
}

function deferred<T>() {
  let resolve!: (value: T) => void
  const promise = new Promise<T>((settle) => {
    resolve = settle
  })
  return { promise, resolve }
}

test("aggregate draft opens check the owning mailbox and refresh stale schedules", async (t) => {
  const client = new QueryClient({ defaultOptions: { queries: { staleTime: Infinity } } })
  t.after(() => client.clear())
  client.setQueryData(["scheduled-sends", "a"], { items: [] })
  client.setQueryData(["scheduled-sends", "b"], { items: [] })
  assert.equal(
    await draftHasSchedule(client, "b", "d", async (id) => {
      assert.equal(id, "b")
      return scheduled
    }),
    true
  )
  assert.equal(await draftHasSchedule(client, "b", "d", async () => ({ items: [] })), false)
  await assert.rejects(
    draftHasSchedule(client, "b", "d", async () => {
      throw new Error("unavailable")
    }),
    /unavailable/
  )
})

test("a draft opened during initial load waits for the existing schedule request", async (t) => {
  const client = new QueryClient()
  t.after(() => client.clear())
  let calls = 0
  const load = async () => {
    calls++
    return scheduled
  }
  const pending = client.fetchQuery({ queryKey: ["scheduled-sends", "b"], queryFn: load })
  assert.equal(await draftHasSchedule(client, "b", "d", load), true)
  await pending
  assert.equal(calls, 1)
})

for (const created of [true, false]) {
  test(
    (created ? "creating" : "canceling") + " a schedule supersedes a stale sidebar load",
    async () => {
      const client = new QueryClient()
      let calls = 0
      let release!: () => void
      const gate = new Promise<void>((resolve) => {
        release = resolve
      })
      const load = async () => {
        const stale = ++calls === 1
        await gate
        return created !== stale ? scheduled : { items: [] }
      }
      const observer = new QueryObserver(client, {
        queryKey: ["scheduled-sends", "b"],
        queryFn: load,
      })
      const unsubscribe = observer.subscribe(() => {})
      try {
        client.setQueryData(["scheduled-sends", "a"], { items: [] })
        const refresh = refreshDraftSchedules(client, "b")
        const check = draftHasSchedule(client, "b", "d", load)
        release()
        await refresh
        assert.equal(await check, created)
        assert.equal(observer.getCurrentResult().data?.items.length, Number(created))
        assert.equal(calls, 2)
        assert.equal(client.getQueryState(["scheduled-sends", "a"])?.isInvalidated, false)
      } finally {
        unsubscribe()
        client.clear()
      }
    }
  )
}

test("a full active schedule window cannot prove that a draft is safe to edit", async (t) => {
  const client = new QueryClient()
  t.after(() => client.clear())
  const row = scheduled.items[0]
  const rows = Array.from({ length: 200 }, (_, i) => ({ ...row, id: String(i), draftId: "d" + i }))
  const check = (items: typeof scheduled.items) =>
    draftHasSchedule(client, "b", "d", async () => ({ items }))
  await assert.rejects(check(rows), /未完整显示/)
  assert.equal(await check(rows.slice(1)), false)
  assert.equal(await check([...rows.slice(1), row]), true)
  assert.equal(
    await draftHasSchedule(client, "b", "d", async () => ({
      items: [...rows.slice(1), { ...rows[0], status: "failed" }],
    })),
    false
  )
  await assert.rejects(check([{ ...row, mailboxId: "other" }]), /无法确认/)
})

test("draft detail loads during the schedule check, while editing waits for both", async () => {
  const schedule = deferred<boolean>()
  const detail = deferred<string>()
  const intent = new AbortController()
  let started = 0
  let opened = false
  const opening = loadDraftForEditing(
    intent.signal,
    () => {
      started++
      return detail.promise
    },
    () => schedule.promise
  ).then((draft) => {
    opened = true
    return draft
  })
  assert.equal(started, 1)
  detail.resolve("body")
  await Promise.resolve()
  assert.equal(opened, false)
  schedule.resolve(false)
  assert.deepEqual(await opening, { scheduled: false, detail: "body" })
})

test("a linked draft or failed schedule check aborts the pending detail", async () => {
  for (const blocked of [true, false]) {
    let detailSignal: AbortSignal | undefined
    const result = loadDraftForEditing(
      new AbortController().signal,
      (signal) => {
        detailSignal = signal
        return new Promise((_, reject) => {
          signal.addEventListener("abort", () => reject(signal.reason), { once: true })
        })
      },
      async () => {
        if (blocked) return true
        throw new Error("schedule unavailable")
      }
    )
    if (blocked) assert.deepEqual(await result, { scheduled: true })
    else await assert.rejects(result, /schedule unavailable/)
    assert.equal(detailSignal?.aborted, true)
  }
})

test("a superseded draft aborts the body request and cannot open", async () => {
  const intent = new AbortController()
  const schedule = deferred<boolean>()
  let detailSignal: AbortSignal | undefined
  const opening = loadDraftForEditing(
    intent.signal,
    async (signal) => {
      detailSignal = signal
      return "body"
    },
    () => schedule.promise
  )
  intent.abort()
  assert.equal(detailSignal?.aborted, true)
  schedule.resolve(false)
  await assert.rejects(opening, { name: "AbortError" })
})

test("a schedule check canceled by a new booking waits for the replacement sidebar response", async () => {
  const client = new QueryClient()
  const queryKey = ["scheduled-sends", "b"]
  client.setQueryData(queryKey, { items: [] })
  const stale = deferred<typeof scheduled>()
  const latest = deferred<typeof scheduled>()
  let calls = 0
  const load = () => (++calls === 1 ? stale.promise : latest.promise)
  const stop = new QueryObserver(client, {
    queryKey,
    queryFn: load,
    staleTime: Infinity,
  }).subscribe(() => {})
  try {
    const opening = loadDraftForEditing(
      new AbortController().signal,
      async () => "body",
      () => draftHasSchedule(client, "b", "d", load)
    )
    const refresh = refreshDraftSchedules(client, "b")
    stale.resolve({ items: [] })
    await new Promise<void>((resolve) => setImmediate(resolve))
    latest.resolve(scheduled)
    await refresh
    assert.deepEqual(await opening, { scheduled: true })
    assert.equal(calls, 2)
  } finally {
    stop()
    client.clear()
  }
})

test("canceling the only schedule check cannot authorize opening from restored cache", async () => {
  const client = new QueryClient()
  const queryKey = ["scheduled-sends", "b"]
  client.setQueryData(queryKey, { items: [] })
  const stale = deferred<typeof scheduled>()
  const check = draftHasSchedule(client, "b", "d", () => stale.promise)
  const rejected = assert.rejects(check, /无法确认/)
  await client.cancelQueries({ queryKey })
  stale.resolve(scheduled)
  await rejected
  client.clear()
})

for (const mode of ["detail", "schedule", "both"] as const) {
  test("a superseded draft stops waiting immediately during " + mode, async () => {
    const intent = new AbortController()
    const detail = deferred<string>()
    const schedule = deferred<boolean>()
    const opening = loadDraftForEditing(
      intent.signal,
      () => detail.promise,
      mode === "detail" ? undefined : () => schedule.promise
    )
    if (mode === "schedule") detail.resolve("old")
    if (mode === "both") schedule.resolve(false)
    await Promise.resolve()
    intent.abort()
    const outcome = await Promise.race([
      opening.catch((error: unknown) => error),
      new Promise<null>((resolve) => setImmediate(() => resolve(null))),
    ])
    schedule.resolve(false)
    detail.resolve("old")
    assert.equal(outcome, intent.signal.reason)
    await assert.rejects(opening, { name: "AbortError" })
  })
}

test("a failed draft read reports immediately even if the shared schedule query stalls", async () => {
  const schedule = deferred<boolean>()
  const failure = new Error("detail unavailable")
  const opening = loadDraftForEditing(
    new AbortController().signal,
    async () => {
      throw failure
    },
    () => schedule.promise
  )
  const outcome = await Promise.race([
    opening.catch((error: unknown) => error),
    new Promise<null>((resolve) => setImmediate(() => resolve(null))),
  ])
  schedule.resolve(false)
  assert.equal(outcome, failure)
  await assert.rejects(opening, failure)
})
