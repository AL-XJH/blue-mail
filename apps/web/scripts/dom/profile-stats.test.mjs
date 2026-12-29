import { after, test } from "node:test"
import assert from "node:assert/strict"
import { setTimeout as delay } from "node:timers/promises"
import { click, button } from "./setup.mjs"
import { act, createElement as h } from "react"
import { createRoot } from "react-dom/client"
import { QueryClient, QueryClientProvider } from "@tanstack/react-query"
import { MemoryRouter } from "react-router-dom"

window.matchMedia = () => Object.assign(new window.EventTarget(), { matches: true })
Object.defineProperty(globalThis, "localStorage", { value: window.localStorage })
const { ProfilePage } = await import("@/pages/profile")
const { api } = await import("@/lib/api")
after(() => window.close())

const summary = {
  totalMessages: 67,
  unreadMessages: 13,
  starredMessages: 5,
  storageBytes: 128,
  quotaBytes: 1024,
  quotaUsedPct: 12.5,
}
const full = { ...summary, autoSpamCount: 9, attachmentBytes: 12, attachmentCount: 1, byFolder: [] }
const summaryKey = ["mail-stats", "box"]
const fullKey = ["mail-stats-full", "box"]
async function until(predicate) {
  for (let i = 0; i < 60 && !predicate(); i++) await act(async () => delay(10))
  assert.ok(predicate())
}
async function setup(t) {
  const client = new QueryClient({
    defaultOptions: { queries: { staleTime: 10000, retry: false, gcTime: Infinity } },
  })
  const root = createRoot(document.getElementById("root"))
  t.after(async () => {
    await act(async () => root.unmount())
    client.clear()
  })
  t.mock.method(api, "me", async () => ({
    user: {
      id: "user",
      role: "user",
      displayName: "Test",
      email: "test@example.org",
      permissions: ["mail.access", "mail.stats.view"],
    },
  }))
  t.mock.method(api, "myOwnedMailboxes", async () => ({
    items: [{ id: "box", address: "test@example.org", access: "owner" }],
  }))
  t.mock.method(api, "publicSettings", async () => ({}))
  t.mock.method(api, "linuxDoIdentity", async () => ({ linked: false }))
  const request = Promise.withResolvers()
  let readSummary = async () => Response.json(summary)
  const reads = t.mock.method(globalThis, "fetch", async (path) => {
    if (path === "/api/me/stats?mailboxId=box") return Response.json(await request.promise)
    assert.equal(path, "/api/me/stats/summary?mailboxId=box")
    return readSummary()
  })
  await act(async () =>
    root.render(
      h(
        QueryClientProvider,
        { client },
        h(MemoryRouter, { initialEntries: ["/profile?tab=stats"] }, h(ProfilePage))
      )
    )
  )
  await until(() => reads.mock.callCount())
  const complete = async (data = full) => {
    await act(async () => request.resolve(data))
    await until(() => client.getQueryData(fullKey))
  }
  return {
    client,
    reads,
    request,
    complete,
    setSummaryReader: (read) => {
      readSummary = read
    },
  }
}

test("stats to overview reuses only the six summary fields until invalidated", async (t) => {
  const { client, reads, complete } = await setup(t)
  await complete()
  await click(button("账户资料"))
  await until(() => document.querySelector("main")?.textContent.includes("未读邮件"))
  assert.equal(reads.mock.callCount(), 1)
  assert.deepEqual(client.getQueryData(summaryKey), summary)
  assert.equal(client.getQueryData(["mail-stats", ""]), undefined)
  await act(async () => client.invalidateQueries({ queryKey: summaryKey }))
  assert.equal(reads.mock.callCount(), 2)
  assert.equal(reads.mock.calls[1].arguments[0], "/api/me/stats/summary?mailboxId=box")
})

test("a slow full report cannot replace a concurrent summary update", async (t) => {
  const { client, complete } = await setup(t)
  const latest = { ...summary, starredMessages: 6 }
  client.setQueryData(summaryKey, latest)
  await complete()
  assert.deepEqual(client.getQueryData(summaryKey), latest)
})

test("cancelling the report aborts HTTP and prevents an obsolete summary", async (t) => {
  const { client, reads, request } = await setup(t)
  await act(async () => client.cancelQueries({ queryKey: fullKey }))
  await act(async () => request.resolve(full))
  assert.equal(reads.mock.calls[0].arguments[1].signal.aborted, true)
  assert.equal(client.getQueryData(summaryKey), undefined)
})

test("leaving the overview aborts the summary and returning loads it again", async (t) => {
  const { client, reads, setSummaryReader } = await setup(t)
  const pending = Promise.withResolvers()
  setSummaryReader(() => pending.promise)
  await click(button("账户资料"))
  await until(() => reads.mock.callCount() === 2)
  const signal = reads.mock.calls[1].arguments[1].signal
  assert.equal(signal.aborted, false)
  await click(button("数据统计"))
  assert.equal(signal.aborted, true)
  setSummaryReader(async () => Response.json(summary))
  await click(button("账户资料"))
  await until(() => client.getQueryData(summaryKey))
  assert.deepEqual(
    reads.mock.calls.map(({ arguments: [path] }) => path),
    [
      "/api/me/stats?mailboxId=box",
      "/api/me/stats/summary?mailboxId=box",
      "/api/me/stats?mailboxId=box",
      "/api/me/stats/summary?mailboxId=box",
    ]
  )
  await act(async () => pending.resolve(Response.json({ ...summary, unreadMessages: 99 })))
  assert.deepEqual(client.getQueryData(summaryKey), summary)
})

test("an incomplete report cannot suppress the overview request", async (t) => {
  const { client, request } = await setup(t)
  await act(async () => request.resolve({ ...full, quotaUsedPct: undefined }))
  await until(() => client.getQueryState(fullKey)?.status === "error")
  assert.equal(client.getQueryData(summaryKey), undefined)
})

test("summary invalidation during aggregation survives the late full response", async (t) => {
  const { client, complete } = await setup(t)
  await act(async () => client.invalidateQueries({ queryKey: summaryKey }))
  await complete()
  assert.equal(client.getQueryState(summaryKey).isInvalidated, true)
  assert.equal(client.getQueryData(summaryKey), undefined)
})

test("a malformed folder breakdown cannot enter the stats page or seed its summary", async (t) => {
  const { client, request } = await setup(t)
  await act(async () => {
    request.resolve({ ...full, byFolder: [{ folder: "Trash", role: "trash", count: 1, unread: 2, bytes: 0 }] })
    await delay(25)
  })
  assert.equal(client.getQueryState(fullKey).status, "error")
  assert.equal(client.getQueryData(summaryKey), undefined)
  await until(() => document.querySelector('[role="alert"]'))
  assert.ok(button("刷新"))
})
