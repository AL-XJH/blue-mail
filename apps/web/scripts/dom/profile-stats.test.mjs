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
const { authApi } = await import("@/lib/auth-api")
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
  t.mock.method(authApi, "me", async () => ({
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
  t.mock.method(authApi, "publicSettings", async () => ({}))
  t.mock.method(api, "linuxDoIdentity", async () => ({ linked: false }))
  const request = Promise.withResolvers()
  const reads = t.mock.method(globalThis, "fetch", async (path) => {
    if (path === "/api/me/stats?mailboxId=box") return Response.json(await request.promise)
    assert.fail("unexpected request " + path)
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
  }
}

const mainText = () => document.querySelector("main")?.textContent ?? ""

test("only the report shows mailbox totals, while the inbox can reuse its six fields", async (t) => {
  const { client, reads, complete } = await setup(t)
  await complete()
  await until(() => mainText().includes("垃圾判定"))
  for (const label of ["总邮件", "星标", "未读", "垃圾判定"]) {
    assert.equal(mainText().split(label).length - 1, 1, label)
  }
  await click(button("账户资料"))
  await until(() => mainText().includes("账户信息"))
  assert.doesNotMatch(mainText(), /总邮件|星标|未读|垃圾判定/)
  assert.deepEqual(client.getQueryData(summaryKey), summary)
  assert.equal(client.getQueryData(["mail-stats", ""]), undefined)
  await act(async () => client.invalidateQueries({ queryKey: summaryKey }))
  assert.equal(reads.mock.callCount(), 1)
})

test("an empty mailbox without a quota keeps a single compact empty state", async (t) => {
  const { complete, reads } = await setup(t)
  await complete({ ...Object.fromEntries(Object.keys(full).map((key) => [key, 0])), byFolder: [] })
  await until(() => document.querySelector("[data-stats-empty]"))
  assert.equal(document.querySelector("[data-stats-empty]").textContent, "暂无邮件数据")
  assert.equal(reads.mock.callCount(), 1)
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

test("leaving a pending report for account details issues no summary request", async (t) => {
  const { client, reads } = await setup(t)
  await click(button("账户资料"))
  await until(() => mainText().includes("账户信息"))
  assert.equal(reads.mock.calls[0].arguments[1].signal.aborted, true)
  assert.equal(reads.mock.callCount(), 1)
  assert.equal(client.getQueryData(summaryKey), undefined)
})

test("an incomplete report cannot suppress an inbox summary request", async (t) => {
  const { client, complete } = await setup(t)
  await complete({ ...full, quotaUsedPct: undefined })
  assert.equal(client.getQueryData(summaryKey), undefined)
})

test("summary invalidation during aggregation survives the late full response", async (t) => {
  const { client, complete } = await setup(t)
  client.setQueryDefaults(summaryKey, { staleTime: 10000 })
  client.getQueryCache().build(client, client.defaultQueryOptions({ queryKey: summaryKey }))
  await act(async () => client.invalidateQueries({ queryKey: summaryKey }))
  await complete()
  assert.equal(client.getQueryState(summaryKey).isInvalidated, true)
  assert.equal(client.getQueryData(summaryKey), undefined)
})
