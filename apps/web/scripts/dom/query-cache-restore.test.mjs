import assert from "node:assert/strict"
import { test } from "node:test"
import "./setup.mjs"
import { QueryClient, QueryObserver } from "@tanstack/react-query"

const { fetchMe } = await import("@/hooks/use-me")
const { IndexedQueryCache, persistQueryCache } = await import("@/lib/query-cache")
const { authSessionGeneration } = await import("@/lib/auth-session")
const me = ["me"]
const identity = (id) => ({ user: { id, role: "user", permissions: [] } })
const show = (persisted) =>
  window.dispatchEvent(new window.PageTransitionEvent("pageshow", { persisted }))

function mount(t) {
  const client = new QueryClient({
    queryCache: new IndexedQueryCache(),
    defaultOptions: { queries: { gcTime: Infinity, retry: false, staleTime: 60_000 } },
  })
  const requests = []
  t.mock.method(globalThis, "fetch", (path, { signal }) => {
    assert.equal(path, "/api/me")
    const { promise, resolve } = Promise.withResolvers()
    requests.push({ signal, reply: (id) => resolve(Response.json(identity(id))) })
    return promise
  })
  const stop = persistQueryCache(client)
  const observer = new QueryObserver(client, { queryKey: me, queryFn: fetchMe })
  t.after(() => {
    observer.destroy()
    stop()
    client.clear()
    window.sessionStorage.clear()
  })
  const current = () => client.getQueryCache().find({ queryKey: me }).promise
  return { client, requests, observer, current, stop }
}

test("history restore checks even a fresh identity and drops prior account data after a switch", async (t) => {
  const { client, requests, observer, current } = mount(t)
  observer.subscribe(() => {})
  requests[0].reply("first")
  await current()
  const generation = authSessionGeneration()
  client.setQueryData(["contacts"], { items: [{ id: "first" }] })
  client.setQueryData(["public-settings"], { siteTitle: "Shared" })
  show(false)
  assert.equal(requests.length, 1)
  window.dispatchEvent(new window.PageTransitionEvent("pagehide", { persisted: true }))
  show(true)
  assert.equal(requests.length, 2)
  requests[1].reply("second")
  await current()
  assert.equal(authSessionGeneration(), generation + 1)
  assert.equal(client.getQueryData(me).user.id, "second")
  assert.equal(client.getQueryData(["contacts"]), undefined)
  assert.equal(client.getQueryData(["public-settings"]).siteTitle, "Shared")
})

test("restoring during initial verification supersedes the frozen request", async (t) => {
  const { client, requests, observer, current } = mount(t)
  observer.subscribe(() => {})
  show(true)
  assert.equal(requests[0].signal.aborted, true)
  assert.equal(requests.length, 2)
  requests[1].reply("current")
  await current()
  requests[0].reply("stale")
  await new Promise((resolve) => setImmediate(resolve))
  assert.equal(client.getQueryData(me).user.id, "current")
})

for (const staleFirst of [true, false]) {
  test(`history restore during an identity refresh ignores an old reply arriving ${staleFirst ? "first" : "last"}`, async (t) => {
    const { client, requests, observer, current } = mount(t)
    observer.subscribe(() => {})
    requests[0].reply("former")
    await current()
    const generation = authSessionGeneration()
    client.setQueryData(["contacts"], { items: [{ id: "former" }] })
    const refresh = observer.refetch()
    assert.equal(requests.length, 2)
    window.dispatchEvent(new window.PageTransitionEvent("pagehide", { persisted: true }))
    show(true)
    assert.equal(requests.length, 3)
    assert.equal(requests[1].signal.aborted, true)
    await refresh
    if (staleFirst) {
      requests[1].reply("obsolete")
      await new Promise((resolve) => setImmediate(resolve))
      assert.equal(client.getQueryData(me).user.id, "former")
      assert.equal(authSessionGeneration(), generation)
    }
    requests[2].reply("current")
    await current()
    if (!staleFirst) {
      requests[1].reply("obsolete")
      await new Promise((resolve) => setImmediate(resolve))
    }
    assert.equal(client.getQueryData(me).user.id, "current")
    assert.equal(authSessionGeneration(), generation + 1)
    assert.equal(client.getQueryData(["contacts"]), undefined)
  })
}

test("inactive views defer verification and a retired client cannot overwrite the next snapshot", (t) => {
  const { client, requests, stop } = mount(t)
  client.setQueryData(me, identity("former"))
  show(true)
  assert.equal(requests.length, 0)
  assert.equal(client.getQueryState(me).isInvalidated, true)
  stop()
  client.setQueryData(me, identity("former"))
  window.sessionStorage.setItem("blue-mail:query-cache", "newer")
  show(true)
  window.dispatchEvent(new Event("pagehide"))
  assert.equal(client.getQueryState(me).isInvalidated, false)
  assert.equal(window.sessionStorage.getItem("blue-mail:query-cache"), "newer")
})

const { applyOptimisticMailFlag } = await import("@/lib/mail-message-cache")
const { restoreQueryCache } = await import("@/lib/query-cache")

function reloadSnapshot() {
  window.dispatchEvent(new Event("pagehide"))
  const restored = new QueryClient({ defaultOptions: { queries: { gcTime: Infinity } } })
  restoreQueryCache(restored)
  return restored
}

const sampleMessage = {
  id: "m",
  mailboxId: "box",
  folder: "Inbox",
  from: "test",
  subject: "test",
  isRead: false,
  isStarred: false,
}

async function startFlag(client, field) {
  const started = Promise.withResolvers()
  const receipt = Promise.withResolvers()
  const mutation = client.getMutationCache().build(client, {
    gcTime: Infinity,
    onMutate: () => applyOptimisticMailFlag(client, "m", field, true, new WeakMap()),
    mutationFn: () => {
      started.resolve()
      return receipt.promise
    },
    onError: (_error, _input, rollback) => rollback(),
  })
  const result = mutation.execute()
  await started.promise
  return { receipt, result }
}

test("a reload between concurrent optimistic writes never treats unconfirmed flags as settled", async (t) => {
  const { client } = mount(t)
  const key = ["messages", "box"]
  const other = ["folders", "other"]
  const row = sampleMessage
  const first = (qc) => qc.getQueryData(key)?.pages[0].items[0]
  client.setQueryData(key, { pages: [{ items: [row] }], pageParams: [""] })
  client.setQueryData(other, { items: [] })
  const read = await startFlag(client, "isRead")
  const star = await startFlag(client, "isStarred")
  assert.deepEqual(first(client), { ...row, isRead: true, isStarred: true })
  const pending = reloadSnapshot()
  assert.equal(first(pending), undefined)
  assert.deepEqual(pending.getQueryData(other), { items: [] })
  read.receipt.resolve()
  await read.result
  assert.equal(first(reloadSnapshot()), undefined)
  star.receipt.reject(new Error("not saved"))
  await assert.rejects(star.result, /not saved/)
  assert.deepEqual(first(reloadSnapshot()), { ...row, isRead: true })
})

test("a confirmed optimistic update becomes persistable without another query event", async (t) => {
  const { client } = mount(t)
  const key = ["messages", "box"]
  client.setQueryData(key, { pages: [{ items: [sampleMessage] }], pageParams: [""] })
  reloadSnapshot()
  const read = await startFlag(client, "isRead")
  assert.equal(reloadSnapshot().getQueryData(key), undefined)
  read.receipt.resolve()
  await read.result
  assert.equal(reloadSnapshot().getQueryData(key).pages[0].items[0].isRead, true)
})

test("an oversized directory preserves fresh sidebar data while identity still requires verification", async (t) => {
  const { client, requests } = mount(t)
  client.setQueryData(me, identity("first"))
  const keys = [["public-settings"], ["mailboxes", "mine"], ["labels", "box"], ["folders", "box"]]
  for (const key of keys) client.setQueryData(key, { items: [] })
  client.setQueryData(["labels", "old"], { items: [] })
  await client.invalidateQueries({ queryKey: ["labels", "old"] })
  client.setQueryData(["admin", "users"], { items: ["x".repeat(5_000_000)] })
  const restored = reloadSnapshot()
  t.after(() => restored.clear())
  assert.equal(restored.getQueryData(["admin", "users"]), undefined)
  assert.equal(restored.getQueryData(["labels", "old"]), undefined)
  assert.deepEqual(restored.getQueryData(me), identity("first"))
  let calls = 0
  for (const queryKey of keys) {
    const observer = new QueryObserver(restored, {
      queryKey,
      staleTime: 10_000,
      queryFn: async () => { calls++; return { items: [] } },
    })
    t.after(observer.subscribe(() => {}))
    assert.deepEqual(observer.getCurrentResult().data, { items: [] })
  }
  assert.equal(calls, 0)
  const verification = restored.fetchQuery({ queryKey: me, queryFn: fetchMe })
  assert.equal(requests.length, 1)
  requests[0].reply("second")
  await verification
  assert.equal(restored.getQueryData(["mailboxes", "mine"]), undefined)
  assert.deepEqual(restored.getQueryData(["public-settings"]), { items: [] })
})

test("a restored document cannot overwrite a newer account snapshot while revalidation is pending or failed", async (t) => {
  const { client, requests, observer, current } = mount(t)
  observer.subscribe(() => {})
  requests[0].reply("former")
  await current()
  const key = "blue-mail:query-cache"
  const contacts = ["contacts"]
  client.setQueryData(contacts, { items: [{ id: "former" }] })
  window.dispatchEvent(new window.PageTransitionEvent("pagehide", { persisted: true }))
  // Another document in this tab signed in and wrote its own session snapshot.
  const newer = new QueryClient({ defaultOptions: { queries: { gcTime: Infinity } } })
  const release = persistQueryCache(newer)
  newer.setQueryData(me, identity("current"))
  newer.setQueryData(contacts, { items: [{ id: "current" }] })
  window.dispatchEvent(new Event("pagehide"))
  release()
  newer.clear()
  const saved = window.sessionStorage.getItem(key)
  assert.ok(saved)
  const check = () => {
    window.dispatchEvent(new Event("pagehide"))
    assert.ok(window.sessionStorage.getItem(key) === saved)
  }
  client.setQueryData(["labels", "former"], { items: [] })
  check()
  show(true)
  assert.equal(requests.length, 2)
  check()
  client.setQueryData(me, identity("former"))
  check()
  client.setQueryData(["folders", "former"], { items: [] })
  check()
  const failed = current()
  requests[1].reply("")
  await assert.rejects(failed)
  check()
  const retry = observer.refetch()
  requests[2].reply("current")
  await retry
  const after = reloadSnapshot()
  t.after(() => after.clear())
  assert.deepEqual(after.getQueryData(me), identity("current"))
  assert.equal(after.getQueryData(contacts), undefined)
  assert.equal(after.getQueryData(["folders", "former"]), undefined)
})
