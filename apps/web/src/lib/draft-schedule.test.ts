import assert from "node:assert/strict"
import { test } from "node:test"
import { QueryClient, QueryObserver } from "@tanstack/react-query"
import { draftHasSchedule, refreshDraftSchedules } from "./draft-schedule"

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

test("aggregate draft opens check the owning mailbox and refresh stale schedules", async () => {
  const client = new QueryClient({ defaultOptions: { queries: { staleTime: Infinity } } })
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

test("a draft opened during initial load waits for the existing schedule request", async () => {
  const client = new QueryClient()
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
      }
    }
  )
}

test("a full active schedule window cannot prove that a draft is safe to edit", async () => {
  const client = new QueryClient()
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
  client.clear()
})
