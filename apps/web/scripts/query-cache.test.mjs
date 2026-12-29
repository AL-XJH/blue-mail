import assert from "node:assert/strict"
import { DatabaseSync } from "node:sqlite"
import { test } from "node:test"
import { dehydrate, InfiniteQueryObserver, QueryClient, QueryObserver } from "@tanstack/react-query"
import { registerHooks } from "node:module"

// Match Vite's extensionless TypeScript imports for the profile helpers.
const hook = registerHooks({
  resolve(specifier, context, nextResolve) {
    return nextResolve(
      specifier === "./query-cache" || specifier === "./auth-session" || specifier === "./verification-code"
        ? specifier + ".ts"
        : specifier,
      context
    )
  },
})
const { IndexedQueryCache, persistQueryCache, refreshAfterWrite, restoreQueryCache } = await import("../src/lib/query-cache.ts")
const { clearLeftMailbox, refreshExternalImap, resetMailAfterBulkWrite, resetRevokedCredentials, writeContact, writeSenderRule } = await import(
  "../src/lib/profile-cache.ts"
)
const { authSessionGeneration, startAuthSession } = await import("../src/lib/auth-session.ts")
const { aliasListState, cacheCreatedUser, domainListState, refreshAliases, refreshDomains } = await import("../src/lib/admin-cache.ts")
hook.deregister()

function watch(t, client, queryKey) {
  const requests = []
  const observer = new QueryObserver(client, {
    queryKey,
    staleTime: 60_000,
    queryFn: () => new Promise((resolve) => requests.push(resolve)),
  })
  const stop = observer.subscribe(() => {})
  t.after(stop)
  return { requests, stop }
}

test("a save supersedes initial reads and earlier refreshes even when fetch ignores abort", async (t) => {
  const client = new QueryClient()
  const key = ["contacts"]
  const { requests } = watch(t, client, key)
  const first = refreshAfterWrite(client, key)
  const second = refreshAfterWrite(client, key)
  assert.equal(requests.length, 3)
  requests[2](["new"])
  await second
  requests[1](["intermediate"])
  requests[0]([])
  await first
  assert.deepEqual(client.getQueryData(key), ["new"])
})

test("a late read cannot mark a hidden page fresh after a write to its collection", async (t) => {
  const client = new QueryClient()
  const key = ["admin", "users"]
  const { requests, stop } = watch(t, client, key)
  const other = watch(t, client, ["public-settings"])
  stop()
  await refreshAfterWrite(client, ["admin"])
  assert.equal(requests.length, 1)
  requests[0](["old"])
  other.requests[0]({ title: "Test" })
  await new Promise((resolve) => setImmediate(resolve))
  assert.equal(client.getQueryData(key), undefined)
  assert.deepEqual(client.getQueryData(["public-settings"]), { title: "Test" })
  const reopened = watch(t, client, key)
  assert.equal(reopened.requests.length, 1)
  reopened.requests[0](["new"])
})

test("leaving a share drops cached mail and supersedes old reads without touching owned mail", async (t) => {
  const client = new QueryClient()
  const mine = ["mailboxes", "mine"]
  const owner = { id: "owned", access: "owner" }
  const shared = { id: "shared", access: "read" }
  const mailboxRead = watch(t, client, mine)
  mailboxRead.stop()
  client.setQueryData(mine, { items: [owner, shared] })
  const pending = watch(t, client, ["message", "loading"])
  pending.stop()
  const removed = [
    ["messages", shared.id, "folder", "Inbox"],
    ["mail-notifications", shared.id],
    ["folders", shared.id],
    ["labels", shared.id],
    ["mail-stats", shared.id],
    ["message", "opened"],
    ["message-thread", "opened"],
  ]
  const message = { mailboxId: shared.id }
  for (const key of removed) client.setQueryData(key, { ...message, items: [message] })
  client.setQueryData(["messages", owner.id], ["mine"])
  client.setQueryData(["message", "owned"], { mailboxId: owner.id })
  clearLeftMailbox(client, shared.id, authSessionGeneration())
  mailboxRead.requests[0]({ items: [owner, shared] })
  pending.requests[0](message)
  await new Promise((resolve) => setImmediate(resolve))
  assert.deepEqual(client.getQueryData(mine), { items: [owner] })
  assert.equal(client.getQueryState(mine).isInvalidated, true)
  for (const key of [...removed, ["message", "loading"]])
    assert.equal(client.getQueryData(key), undefined)
  assert.deepEqual(client.getQueryData(["messages", owner.id]), ["mine"])
  assert.deepEqual(client.getQueryData(["message", "owned"]), { mailboxId: owner.id })
})

test("a leave from an earlier account cannot clear the current account mailbox cache", async () => {
  const client = new QueryClient()
  const previousGeneration = authSessionGeneration()
  startAuthSession(client)
  const currentGeneration = authSessionGeneration()
  assert.notEqual(currentGeneration, previousGeneration)
  const key = ["messages", "same-mailbox-id", "folder", "Inbox"]
  client.setQueryData(key, ["current-account-mail"])
  clearLeftMailbox(client, "same-mailbox-id", previousGeneration)
  await new Promise((resolve) => setImmediate(resolve))
  assert.deepEqual(client.getQueryData(key), ["current-account-mail"])
})

test("reconnecting an IMAP account drops old UIDs and supersedes pending reads only for that account", async (t) => {
  const client = new QueryClient()
  const keys = [
    ["mail-external-folders", "a"],
    ["external-imap-folder-settings", "a"],
    ["external-messages", "a", "Inbox"],
    ["message", "123", "external", "a"],
  ]
  for (const key of keys) client.setQueryData(key, ["old"])
  const other = ["message", "123", "external", "b"]
  client.setQueryData(other, ["keep"])
  const late = ["external-messages", "a", "Archive"]
  const read = watch(t, client, late)
  read.stop()
  refreshExternalImap(client, "a", "replace")
  read.requests[0](["stale"])
  await new Promise((resolve) => setImmediate(resolve))
  for (const key of [...keys, late]) assert.equal(client.getQueryData(key), undefined)
  assert.deepEqual(client.getQueryData(other), ["keep"])
})

test("IMAP status checks and syncs refresh the affected account and mailbox views", () => {
  const client = new QueryClient()
  const status = [
    ["external-imap-accounts"],
    ["mail-external-accounts"],
    ["mail-external-folders", "a"],
  ]
  const mail = [
    ["external-messages", "a", "Inbox"],
    ["folders-all"],
    ["folders", "box"],
    ["mail-stats-full", "box"],
  ]
  const other = ["external-messages", "b", "Inbox"]
  for (const key of [...status, ...mail, other]) client.setQueryData(key, [])
  refreshExternalImap(client, "a", "test")
  for (const key of status) assert.equal(client.getQueryState(key).isInvalidated, true)
  for (const key of mail) assert.equal(client.getQueryState(key).isInvalidated, false)
  refreshExternalImap(client, "a", "sync")
  for (const key of mail) assert.equal(client.getQueryState(key).isInvalidated, true)
  assert.equal(client.getQueryState(other).isInvalidated, false)
})

function mountStorage(t) {
  const entries = new Map()
  const sessionStorage = {
    getItem: (key) => entries.get(key) ?? null,
    removeItem: (key) => entries.delete(key),
    setItem: (key, value) => entries.set(key, value),
  }
  globalThis.window = Object.assign(new EventTarget(), { sessionStorage, setTimeout, clearTimeout })
  globalThis.document = new EventTarget()
  t.after(() => {
    delete globalThis.window
    delete globalThis.document
  })
  return sessionStorage
}

test("a failed snapshot replacement cannot restore deleted contacts on reload", (t) => {
  const storage = mountStorage(t)
  const client = new QueryClient()
  persistQueryCache(client)
  const key = ["contacts"]
  client.setQueryData(key, ["old"])
  window.dispatchEvent(new Event("pagehide"))
  const before = new QueryClient()
  restoreQueryCache(before)
  assert.deepEqual(before.getQueryData(key), ["old"])

  storage.setItem = () => {
    throw new DOMException("Full", "QuotaExceededError")
  }
  client.setQueryData(key, [])
  window.dispatchEvent(new Event("pagehide"))
  const after = new QueryClient()
  restoreQueryCache(after)
  assert.equal(after.getQueryData(key), undefined)
  assert.deepEqual(client.getQueryData(key), [])
})

test("invalid and future timestamps cannot bypass snapshot expiry", (t) => {
  const storage = mountStorage(t)
  const key = "blue-mail:query-cache"
  const client = new QueryClient()
  persistQueryCache(client)
  client.setQueryData(["contacts"], ["old"])
  window.dispatchEvent(new Event("pagehide"))
  const snapshot = JSON.parse(storage.getItem(key))
  for (const at of ["bad", Date.now() + 60_000, Date.now() - 86_400_001]) {
    storage.setItem(key, JSON.stringify({ ...snapshot, at }))
    const after = new QueryClient()
    restoreQueryCache(after)
    assert.equal(after.getQueryData(["contacts"]), undefined)
    assert.equal(storage.getItem(key), null)
  }
})

test("bulk mail changes replace in-flight stats and drop hidden lists, threads and aggregates", async (t) => {
  const client = new QueryClient()
  const stats = ["mail-stats-full", "a"]
  const active = watch(t, client, stats)
  const hidden = ["messages", "__all_mailboxes__", "folder", "Trash"]
  const old = watch(t, client, hidden)
  old.stop()
  const changed = [
    ["folders-all"], ["labels-all"], ["folders", "a"], ["labels", "a"],
    ["mail-notifications", "a"], ["messages", "a", "folder", "Trash"],
    ["message", "m", "folder"], ["message-thread", "m"],
  ]
  const message = { mailboxId: "a" }
  for (const key of changed) client.setQueryData(key, { ...message, items: [message] })
  const other = ["message", "other", "folder"]
  const external = ["message", "remote", "external", "account"]
  client.setQueryData(other, { mailboxId: "b" })
  client.setQueryData(external, message)
  resetMailAfterBulkWrite(client, "a")
  assert.equal(active.requests.length, 2)
  active.requests[1]({ total: 0 })
  active.requests[0]({ total: 5 })
  old.requests[0]([message])
  await new Promise((resolve) => setImmediate(resolve))
  assert.deepEqual(client.getQueryData(stats), { total: 0 })
  for (const key of [...changed, hidden]) assert.equal(client.getQueryData(key), undefined)
  assert.deepEqual(client.getQueryData(other), { mailboxId: "b" })
  active.stop()
  resetMailAfterBulkWrite(client, "")
  assert.equal(client.getQueryData(other), undefined)
  assert.equal(client.getQueryData(stats), undefined)
  assert.deepEqual(client.getQueryData(external), message)
})

test("creating a user reuses the full response without renewing other rows or reloading identity", (t) => {
  const client = new QueryClient()
  const key = ["admin", "users"]
  const previous = { id: "previous" }
  const created = { id: "new", permissionGroups: [{ id: "group" }] }
  const updatedAt = Date.now() - 1000
  client.setQueryData(key, { items: [previous] }, { updatedAt })
  const users = watch(t, client, key)
  const identity = watch(t, client, ["me"])
  const counts = [["admin", "overview"], ["admin", "permission-groups"], ["share-users", "new"]]
  for (const count of counts) client.setQueryData(count, {})
  cacheCreatedUser(client, created, authSessionGeneration())
  cacheCreatedUser(client, { ...created, permissionGroups: [] }, authSessionGeneration())
  assert.deepEqual(client.getQueryData(key), { items: [created, previous] })
  assert.equal(client.getQueryState(key).dataUpdatedAt, updatedAt)
  assert.equal(users.requests.length, 0)
  assert.equal(identity.requests.length, 1)
  for (const count of counts) assert.equal(client.getQueryState(count).isInvalidated, true)
})

test("creating a user supersedes an unfinished directory read and never patches another account", async (t) => {
  const client = new QueryClient()
  const key = ["admin", "users"]
  const generation = authSessionGeneration()
  const users = watch(t, client, key)
  const created = { id: "new" }
  cacheCreatedUser(client, created, generation)
  assert.equal(users.requests.length, 2)
  users.requests[1]({ items: [created] })
  users.requests[0]({ items: [] })
  await new Promise((resolve) => setImmediate(resolve))
  assert.deepEqual(client.getQueryData(key), { items: [created] })
  users.stop()
  startAuthSession(client)
  client.setQueryData(key, { items: [] })
  cacheCreatedUser(client, created, generation)
  assert.deepEqual(client.getQueryData(key), { items: [] })
})

test("domain status reuses an uncontested response and only refreshes active-domain consumers", (t) => {
  const client = new QueryClient()
  const key = ["admin", "domains"]
  const domain = { id: "a", status: "active" }
  const other = { id: "b" }
  client.setQueryData(key, { items: [{ ...domain, status: "disabled" }, other] })
  const list = watch(t, client, key)
  const dependent = [["public-settings"], ["mailboxes", "mine"], ["mailbox-apply-options"], ["domain-collection-targets"]]
  const unaffected = [["me"], ["admin", "users"], ["admin", "overview"], ["admin", "aliases"]]
  for (const key of [...dependent, ...unaffected]) client.setQueryData(key, {})
  const before = domainListState(client)
  refreshDomains(client, { domain, before })
  assert.deepEqual(client.getQueryData(key), { items: [domain, other] })
  assert.equal(list.requests.length, 0)
  for (const key of dependent) assert.equal(client.getQueryState(key).isInvalidated, true)
  for (const key of unaffected) assert.equal(client.getQueryState(key).isInvalidated, false)
  refreshDomains(client, { domain: { ...domain, status: "disabled" }, before })
  assert.equal(list.requests.length, 1)
  assert.deepEqual(client.getQueryData(key).items[0], domain)
  refreshDomains(client, "create")
  assert.equal(client.getQueryState(["admin", "overview"]).isInvalidated, true)
  assert.equal(client.getQueryState(["admin", "aliases"]).isInvalidated, false)
  refreshDomains(client, "delete")
  assert.equal(client.getQueryState(["admin", "aliases"]).isInvalidated, true)
})

test("contact upserts and deletes keep the shared list ordered without a directory read", async (t) => {
  const client = new QueryClient()
  const key = ["contacts"]
  const updatedAt = Date.now() - 1000
  const a = { id: "a", name: "Ada", email: "a@example.org" }
  const b = { id: "b", name: "Ada", email: "b@example.org" }
  const c = { id: "c", name: "😀", email: "c@example.org" }
  client.setQueryData(key, { items: [b, c] }, { updatedAt })
  const list = watch(t, client, key)
  await writeContact(client, async () => a)
  assert.deepEqual(client.getQueryData(key).items, [a, b, c])
  const renamed = { ...a, id: "replacement", name: "Ａ" }
  await writeContact(client, async () => renamed)
  assert.deepEqual(client.getQueryData(key).items, [b, renamed, c])
  await writeContact(client, async () => ({ deletedId: "b" }))
  assert.deepEqual(client.getQueryData(key).items, [renamed, c])
  assert.equal(client.getQueryState(key).dataUpdatedAt, updatedAt)
  assert.equal(list.requests.length, 0)
})

test("contact writes refresh after concurrent changes and never cross sessions", async (t) => {
  const client = new QueryClient()
  const key = ["contacts"]
  client.setQueryData(key, { items: [] })
  const list = watch(t, client, key)
  await writeContact(client, async () => {
    client.setQueryData(key, { items: [{ id: "new" }] })
    return { deletedId: "new" }
  })
  assert.equal(list.requests.length, 1)
  assert.deepEqual(client.getQueryData(key).items, [{ id: "new" }])
  list.requests[0]({ items: [] })
  list.stop()
  await writeContact(client, async () => {
    startAuthSession(client)
    client.setQueryData(key, { items: [{ id: "other" }] })
    return { deletedId: "other" }
  })
  assert.deepEqual(client.getQueryData(key).items, [{ id: "other" }])
  assert.equal(client.getQueryState(key).isInvalidated, false)
})

test("password changes drop revoked credentials including hydrated data and late reads", async (t) => {
  mountStorage(t)
  const previous = new QueryClient()
  persistQueryCache(previous)
  const keys = [["api-tokens"], ["linuxdo-identity"], ["telegram-settings"]]
  for (const key of [...keys, ["me"]]) previous.setQueryData(key, { id: "old" })
  window.dispatchEvent(new Event("pagehide"))
  const client = new QueryClient()
  restoreQueryCache(client)
  persistQueryCache(client)
  for (const key of keys) assert.deepEqual(client.getQueryData(key), { id: "old" })
  const active = watch(t, client, keys[1])
  const hidden = watch(t, client, keys[0])
  const reads = client.refetchQueries()
  hidden.stop()
  const generation = authSessionGeneration()
  resetRevokedCredentials(client, generation)
  assert.equal(active.requests.length, 2)
  assert.equal(hidden.requests.length, 1)
  const reload = new QueryClient()
  restoreQueryCache(reload)
  for (const key of keys) {
    assert.equal(client.getQueryData(key), undefined)
    assert.equal(reload.getQueryData(key), undefined)
  }
  active.requests[1]({ linked: false })
  active.requests[0]({ linked: true })
  hidden.requests[0]({ items: ["old"] })
  await reads
  await new Promise((resolve) => setImmediate(resolve))
  assert.deepEqual(client.getQueryData(keys[1]), { linked: false })
  assert.equal(client.getQueryData(keys[0]), undefined)
  assert.deepEqual(client.getQueryData(["me"]), { id: "old" })
  startAuthSession(client)
  client.setQueryData(keys[0], { items: ["new"] })
  resetRevokedCredentials(client, generation)
  assert.deepEqual(client.getQueryData(keys[0]), { items: ["new"] })
  window.dispatchEvent(new Event("pagehide"))
})

const aliasKey = ["admin", "aliases"]
const alias = { id: "a", source: "a@a.test", domainId: "d", destination: "b@a.test", enabled: true }

test("confirmed toggles and deletes reuse the complete alias list without extending its lifetime", (t) => {
  const client = new QueryClient()
  const updatedAt = Date.now() - 5000
  const second = { ...alias, id: "c", source: "c@a.test" }
  client.setQueryData(aliasKey, { items: [alias, second] }, { updatedAt })
  const list = watch(t, client, aliasKey)
  const overview = watch(t, client, ["admin", "overview"])
  const targets = watch(t, client, ["domain-collection-targets"])
  const result = { ...alias, enabled: false }
  assert.equal(refreshAliases(client, {
    kind: "toggle", before: aliasListState(client), alias, result: { ...result, unexpected: 1 },
  }), true)
  assert.deepEqual(client.getQueryData(aliasKey).items, [result, second])
  assert.equal(client.getQueryData(aliasKey).items[1], second)
  assert.equal(overview.requests.length, 1)
  assert.equal(targets.requests.length, 2)
  assert.equal(refreshAliases(client, {
    kind: "delete", before: aliasListState(client), alias: second, result: { ok: true },
  }), true)
  assert.deepEqual(client.getQueryData(aliasKey).items, [result])
  assert.equal(client.getQueryState(aliasKey).dataUpdatedAt, updatedAt)
  assert.equal(list.requests.length, 0)
  assert.equal(overview.requests.length, 2)
  assert.equal(targets.requests.length, 3)
})

test("alias writes reconcile competing reads, changed addresses and invalid receipts", (t) => {
  for (const scenario of ["racing", "destination", "wrong id", "empty delete", "partial"]) {
    const client = new QueryClient()
    client.setQueryData(aliasKey, { items: [alias], nextCursor: scenario === "partial" ? "more" : "" })
    const list = watch(t, client, aliasKey)
    const before = aliasListState(client)
    if (scenario === "racing") void client.refetchQueries({ queryKey: aliasKey })
    const result = { ...alias, enabled: false }
    if (scenario === "destination") result.destination = "changed@a.test"
    if (scenario === "wrong id") result.id = "another"
    const confirmed = refreshAliases(client, scenario === "empty delete"
      ? { kind: "delete", alias, before, result: undefined }
      : { kind: "toggle", alias, before, result })
    assert.equal(confirmed, scenario === "racing" || scenario === "partial")
    assert.equal(list.requests.length, scenario === "racing" ? 2 : 1)
    assert.equal(client.getQueryData(aliasKey).items[0], alias)
  }
})

test("an alias receipt from another session cannot update or invalidate the new list", (t) => {
  const client = new QueryClient()
  client.setQueryData(aliasKey, { items: [alias] })
  const before = aliasListState(client)
  startAuthSession(client)
  client.setQueryData(aliasKey, { items: [alias] })
  const list = watch(t, client, aliasKey)
  assert.equal(refreshAliases(client, { kind: "delete", alias, before, result: { ok: true } }), false)
  assert.equal(list.requests.length, 0)
  assert.equal(client.getQueryData(aliasKey).items[0], alias)
})

test("sender receipts update only their scope in server order without reloading the directory", async (t) => {
  for (const list of ["blocked-senders", "allowed-senders"]) {
    const client = new QueryClient()
    const key = [list]
    const updatedAt = Date.now() - 1000
    const global = { id: "g", mailboxId: "", email: "a@example.org", reason: "", createdAt: "2026-12-01T00:00:00.123456789Z" }
    const local = { ...global, id: "m", mailboxId: "m", createdAt: "2026-12-01T00:00:00.123456788Z" }
    client.setQueryData(key, { items: [global] }, { updatedAt })
    const observer = watch(t, client, key)
    const receipt = await writeSenderRule(client, list, async () => ({ ...local, removedOpposite: true, extra: 1 }))
    assert.equal(receipt.removedOpposite, true)
    assert.deepEqual(client.getQueryData(key).items, [global, local])
    const edited = { ...local, reason: "updated" }
    await writeSenderRule(client, list, async () => edited)
    assert.deepEqual(client.getQueryData(key).items, [global, edited])
    const replaced = { ...edited, id: "new", createdAt: "2026-12-02T00:00:00Z" }
    await writeSenderRule(client, list, async () => replaced)
    assert.deepEqual(client.getQueryData(key).items, [replaced, global])
    await writeSenderRule(client, list, async () => replaced.id)
    assert.deepEqual(client.getQueryData(key).items, [global])
    assert.equal(client.getQueryState(key).dataUpdatedAt, updatedAt)
    assert.equal(observer.requests.length, 0)
  }
})

test("sender writes reconcile incomplete, changed or malformed data and ignore a switched account", async (t) => {
  const list = "allowed-senders"
  const key = [list]
  for (const scenario of ["partial", "race", "missing date", "session"]) {
    const client = new QueryClient()
    const initial = { items: [{ id: "rule" }] }
    if (scenario === "partial") initial.nextCursor = "next"
    client.setQueryData(key, initial)
    const observer = watch(t, client, key)
    await writeSenderRule(client, list, async () => {
      if (scenario === "session") startAuthSession(client)
      if (scenario === "session" || scenario === "race") client.setQueryData(key, { ...initial })
      return scenario === "missing date" ? { id: "rule" } : "rule"
    })
    assert.deepEqual(client.getQueryData(key), initial)
    assert.equal(client.getQueryState(key).isInvalidated, scenario !== "session")
    assert.equal(observer.requests.length, scenario === "session" ? 0 : 1)
  }
})

test("contact insertion and renaming preserve the SQLite address book order", async (t) => {
  const client = new QueryClient()
  const db = new DatabaseSync(":memory:")
  t.after(() => db.close())
  db.exec("CREATE TABLE contacts (id TEXT PRIMARY KEY, name TEXT, email TEXT)")
  const save = db.prepare("INSERT OR REPLACE INTO contacts VALUES (?, ?, ?)")
  const list = db.prepare("SELECT id FROM contacts ORDER BY LOWER(name), LOWER(email), id")
  client.setQueryData(["contacts"], { items: [] })
  const changes = [["b", "alice"], ["a", "Bob"], ["c", "ALICE"], ["d", "é"], ["e", "É"], ["a", "aLice"]]
  for (const [id, name] of changes) {
    const email = id + "@example.org"
    save.run(id, name, email)
    await writeContact(client, async () => ({ id, name, email }))
    assert.deepEqual(
      client.getQueryData(["contacts"]).items.map((row) => row.id),
      list.all().map((row) => row.id)
    )
  }
})

function mailRow(mailboxId, id, extra = {}) {
  return { id, mailboxId, folder: "Inbox", from: "test", subject: "Normal", isRead: false, isStarred: false, ...extra }
}

test("writing fresh settings does not extend the lifetime of old mail", (t) => {
  const storage = mountStorage(t)
  const client = new QueryClient()
  persistQueryCache(client)
  const expired = ["messages", "old"]
  const fresh = ["public-settings"]
  const page = { pages: [{ items: [mailRow("old", "one")] }], pageParams: [""] }
  client.setQueryData(expired, page, { updatedAt: Date.now() - 86_400_001 })
  client.setQueryData(fresh, { title: "current" })
  window.dispatchEvent(new Event("pagehide"))
  const snapshot = JSON.parse(storage.getItem("blue-mail:query-cache"))
  assert.deepEqual(snapshot.state.queries.map((q) => q.queryKey), [fresh])
  assert.deepEqual(client.getQueryData(expired), page)
  client.setQueryData(expired, page)
  window.dispatchEvent(new Event("pagehide"))
  const restored = new QueryClient()
  restoreQueryCache(restored)
  assert.deepEqual(restored.getQueryData(expired), page)
})

test("restore drops invalid entries without losing valid siblings", (t) => {
  const storage = mountStorage(t)
  const client = new QueryClient()
  persistQueryCache(client)
  const key = "blue-mail:query-cache"
  const fresh = ["public-settings"]
  const stale = ["contacts"]
  client.setQueryData(fresh, { title: "current" })
  client.setQueryData(stale, ["old"])
  window.dispatchEvent(new Event("pagehide"))
  const original = storage.getItem(key)
  for (const corrupt of [
    (query) => (query.state.dataUpdatedAt = Date.now() - 86_400_001),
    (query) => (query.state.dataUpdatedAt = Date.now() + 60_000),
    (query) => (query.state.dataUpdatedAt = "invalid"),
    (query) => (query.queryKey = ["folders"]),
    (query) => (query.queryKey = [{ toString: null }]),
    (query) => (query.promise = {}),
    (query) => (query.state = null),
  ]) {
    const snapshot = JSON.parse(original)
    corrupt(snapshot.state.queries[1])
    storage.setItem(key, JSON.stringify(snapshot))
    const after = new QueryClient()
    restoreQueryCache(after)
    assert.equal(after.getQueryData(stale), undefined)
    assert.deepEqual(after.getQueryData(fresh), { title: "current" })
    assert.equal(storage.getItem(key), null)
  }
})

test("invalid query namespaces cannot interrupt cache notifications or discard sibling snapshots", (t) => {
  const storage = mountStorage(t)
  const client = new QueryClient({ queryCache: new IndexedQueryCache() })
  persistQueryCache(client)
  client.setQueryData(["folders", "box"], ["Inbox"])
  for (const key of [[], [null], [{ toString: null }], [""], [["admin"], "other"]]) {
    client.setQueryData(key, ["unrecognized"])
    assert.deepEqual(client.getQueryData(key), ["unrecognized"])
  }
  window.dispatchEvent(new Event("pagehide"))
  const { state } = JSON.parse(storage.getItem("blue-mail:query-cache"))
  assert.deepEqual(state.queries.map((q) => q.queryKey), [["folders", "box"]])
})

test("message lists with extracted codes or full bodies stay in memory on write and restore", (t) => {
  const storage = mountStorage(t)
  const client = new QueryClient()
  persistQueryCache(client)
  const key = "blue-mail:query-cache"
  const ordinary = ["messages", "archive"]
  const summary = { items: [mailRow("archive", "one", { snippet: "Postal code: 123456" })] }
  const ordinaryData = { pages: [summary], pageParams: [""] }
  const code = mailRow("inbox", "two", { verificationCode: "example" })
  const sensitive = [
    ...[
      { subject: "登录验证码：０１２３４５" },
      { snippet: "Your login code is ٠١٢‑٣٤٥" },
      { snippet: "Your verification code: ۱۲۳ ۴۵۶" },
      { subject: "验证码 123 456" },
      { subject: "登录验证码", snippet: "012345" },
      { subject: "登录验证码", snippet: "A2B3C4" },
      { subject: "Your login code", snippet: "Welcome\n**ABC-123**\nExpires soon" },
      { subject: "确认码", snippet: "•０１２ ３４５•" },
      { subject: "验证码：12-34-56" },
    ].map((fields, index) => [
      ["mail-notifications", "inbox", index],
      { items: [mailRow("inbox", "localized", fields)] },
    ]),
    [["messages", "inbox", "subject"], {
      pages: [{ items: [mailRow("inbox", "subject", { subject: "登录验证码：123456" })] }],
      pageParams: [""],
    }],
    [["mail-notifications", "archive"], {
      items: [mailRow("archive", "snippet", { snippet: "Your confirmation code is 123-456" })],
    }],
    [["admin", "messages", "archive"], {
      pages: [{ items: [mailRow("archive", "legacy", { snippet: { text: "old format" } })] }],
      pageParams: [""],
    }],
    [["messages", "inbox"], {
      pages: [{ items: [mailRow("inbox", "one")], nextCursor: "next" }, { items: [code] }],
      pageParams: ["", "next"],
    }],
    [["mail-notifications", "inbox"], { items: [code] }],
    [["external-messages", "account"], {
      pages: [{ items: [mailRow("box", "one", { externalAccountId: "account", bodyHtml: "example" })] }],
      pageParams: [""],
    }],
    [["admin", "messages", "all"], {
      pages: [{ items: [mailRow("box", "one", { bodyText: "example" })] }], pageParams: [""],
    }],
  ]
  client.setQueryData(ordinary, ordinaryData)
  for (const [queryKey, data] of sensitive) client.setQueryData(queryKey, data)
  window.dispatchEvent(new Event("pagehide"))
  const saved = JSON.parse(storage.getItem(key))
  assert.deepEqual(saved.state.queries.map((query) => query.queryKey), [ordinary])
  for (const [queryKey, data] of sensitive) assert.deepEqual(client.getQueryData(queryKey), data)

  storage.setItem(key, JSON.stringify({ at: Date.now(), state: dehydrate(client) }))
  const restored = new QueryClient()
  restoreQueryCache(restored)
  assert.deepEqual(restored.getQueryData(ordinary), ordinaryData)
  for (const [queryKey] of sensitive) assert.equal(restored.getQueryData(queryKey), undefined)
  assert.equal(storage.getItem(key), null)
})

test("empty mail searches cannot persist verification codes in query keys or hashes", (t) => {
  const client = new QueryClient()
  let stop
  t.after(() => stop?.())
  const storage = mountStorage(t)
  stop = persistQueryCache(client)
  const empty = { pages: [{ items: [] }], pageParams: [""] }
  const ordinary = ["messages", "box", "folder", "Inbox", "", "Invoice 123456", 50, "all"]
  const sensitive = [
    ["messages", "box", "folder", "Inbox", "", "验证码：123456", 50, "all"],
    ["external-messages", "account", "Inbox", "１２３ ４５６", 50, "all", "direct"],
    ["admin", "messages", "all", "all", "Your login code: ABC-123"],
  ]
  for (const key of [ordinary, ...sensitive]) client.setQueryData(key, empty)
  window.dispatchEvent(new Event("pagehide"))
  const key = "blue-mail:query-cache"
  const saved = JSON.parse(storage.getItem(key))
  assert.deepEqual(saved.state.queries.map((query) => query.queryKey), [ordinary])
  storage.setItem(key, JSON.stringify({ at: Date.now(), state: dehydrate(client) }))
  const restored = new QueryClient()
  restoreQueryCache(restored)
  assert.deepEqual(restored.getQueryData(ordinary), empty)
  for (const queryKey of sensitive) assert.equal(restored.getQueryData(queryKey), undefined)
  assert.equal(storage.getItem(key), null)
})

test("reloading during a write refresh never brings back the invalidated directory", async (t) => {
  const storage = mountStorage(t)
  const client = new QueryClient()
  persistQueryCache(client)
  const key = ["contacts"]
  const settings = ["public-settings"]
  client.setQueryData(key, { items: [{ id: "removed" }] })
  client.setQueryData(settings, { title: "current" })
  const active = watch(t, client, key)
  const refresh = refreshAfterWrite(client, key)
  assert.equal(active.requests.length, 1)
  window.dispatchEvent(new Event("pagehide"))
  const saved = JSON.parse(storage.getItem("blue-mail:query-cache"))
  assert.deepEqual(saved.state.queries.map((q) => q.queryKey), [settings])
  storage.setItem("blue-mail:query-cache", JSON.stringify({ at: Date.now(), state: dehydrate(client) }))
  const restored = new QueryClient()
  restoreQueryCache(restored)
  assert.equal(restored.getQueryData(key), undefined)
  assert.deepEqual(restored.getQueryData(settings), { title: "current" })
  active.requests[0]({ items: [] })
  await refresh
  window.dispatchEvent(new Event("pagehide"))
  const fresh = new QueryClient()
  restoreQueryCache(fresh)
  assert.deepEqual(fresh.getQueryData(key), { items: [] })
})

test("a background refresh interrupted after a clean snapshot resumes on the next mount", async (t) => {
  const storage = mountStorage(t)
  const client = new QueryClient()
  persistQueryCache(client)
  const key = ["folders", "box"]
  const old = { items: [{ id: "before" }] }
  client.setQueryData(key, old)
  window.dispatchEvent(new Event("pagehide"))
  const active = watch(t, client, key)
  const refresh = client.refetchQueries({ queryKey: key })
  assert.equal(active.requests.length, 1)
  Object.assign(document, { visibilityState: "hidden" })
  document.dispatchEvent(new Event("visibilitychange"))
  const writes = t.mock.method(storage, "setItem")
  window.dispatchEvent(new Event("pagehide"))
  assert.equal(writes.mock.callCount(), 0)
  const after = new QueryClient()
  restoreQueryCache(after)
  assert.deepEqual(after.getQueryData(key), old)
  const reopened = watch(t, after, key)
  assert.equal(reopened.requests.length, 1)
  reopened.requests[0]({ items: [] })
  active.requests[0](old)
  await refresh
  window.dispatchEvent(new Event("pagehide"))
  assert.deepEqual(after.getQueryData(key), { items: [] })
})

test("retry progress is local to the live query and never copied to the next page", async (t) => {
  const storage = mountStorage(t)
  const client = new QueryClient()
  persistQueryCache(client)
  const key = ["labels", "box"]
  client.setQueryData(key, { items: [] })
  const retrying = Promise.withResolvers()
  const unsubscribe = client.getQueryCache().subscribe((event) => {
    if (event.type === "updated" && event.action.type === "failed") retrying.resolve()
  })
  t.after(unsubscribe)
  const read = client.fetchQuery({
    queryKey: key,
    queryFn: async () => { throw Object.assign(new Error("offline"), { context: "temporary" }) },
    retry: 1,
    retryDelay: 20,
  }).catch(() => {})
  await retrying.promise
  window.dispatchEvent(new Event("pagehide"))
  const raw = storage.getItem("blue-mail:query-cache")
  const saved = JSON.parse(raw).state.queries[0].state
  assert.equal(saved.fetchFailureReason, null)
  assert.equal(saved.fetchFailureCount, 0)
  assert.equal(client.getQueryState(key).fetchFailureCount, 1)
  storage.setItem("blue-mail:query-cache", JSON.stringify({ at: Date.now(), state: dehydrate(client) }))
  const after = new QueryClient()
  restoreQueryCache(after)
  assert.equal(after.getQueryState(key).fetchFailureReason, null)
  assert.equal(after.getQueryState(key).fetchFailureCount, 0)
  await client.cancelQueries({ queryKey: key })
  await read
  window.dispatchEvent(new Event("pagehide"))
})

test("hydrated mail pages must form a continuous cursor chain before an observer can resume", async (t) => {
  const storage = mountStorage(t)
  const client = new QueryClient()
  persistQueryCache(client)
  const key = ["messages", "current"]
  const first = { items: [mailRow("current", "one")], nextCursor: "second" }
  const second = { items: [mailRow("current", "two")], nextCursor: "third" }
  const valid = { pages: [first, second], pageParams: ["", "second"] }
  client.setQueryData(key, valid)
  const invalid = [
    [["messages", "legacy"], first],
    [["messages", "missing"], { pages: [first] }],
    [["external-messages", "short"], { ...valid, pageParams: [""] }],
    [["messages", "current", "gap"], { ...valid, pageParams: ["", "elsewhere"] }],
    [["admin", "messages", "current"], { ...valid, pages: [first, { ...second, nextCursor: "second" }] }],
    [["admin", "messages", "empty"], { pages: [], pageParams: [] }],
    [["mail-notifications", "wrong-shape"], valid],
    [["mail-notifications", "ambiguous"], { ...valid, items: [{ bodyText: "example" }] }],
  ]
  for (const [queryKey, data] of invalid) client.setQueryData(queryKey, data)
  window.dispatchEvent(new Event("pagehide"))
  const saved = JSON.parse(storage.getItem("blue-mail:query-cache"))
  assert.deepEqual(saved.state.queries.map((query) => query.queryKey), [key])
  storage.setItem("blue-mail:query-cache", JSON.stringify({ at: Date.now(), state: dehydrate(client) }))
  const after = new QueryClient()
  restoreQueryCache(after)
  for (const [queryKey] of invalid) assert.equal(after.getQueryData(queryKey), undefined)
  const calls = []
  const observer = new InfiniteQueryObserver(after, {
    queryKey: key,
    staleTime: 60_000,
    initialPageParam: "",
    queryFn: async ({ pageParam }) => {
      calls.push(pageParam)
      return { items: [] }
    },
    getNextPageParam: (lastPage) => lastPage.nextCursor || undefined,
  })
  t.after(observer.subscribe(() => {}))
  const result = await observer.fetchNextPage()
  assert.deepEqual(calls, ["third"])
  assert.deepEqual(result.data.pageParams, ["", "second", "third"])
})

test("unchanged polls defer timestamp-only snapshots until the tab is hidden", async (t) => {
  const storage = mountStorage(t)
  const client = new QueryClient()
  const schedule = t.mock.method(window, "setTimeout", () => 1)
  const writes = t.mock.method(storage, "setItem")
  persistQueryCache(client)
  const queryKey = ["mail-notifications", "box"]
  const poll = (id) => client.fetchQuery({ queryKey, queryFn: async () => ({ items: [mailRow("box", id)] }) })
  await poll("first")
  window.dispatchEvent(new Event("pagehide"))
  for (let i = 0; i < 5; i++) await poll("first")
  assert.equal(schedule.mock.callCount(), 1)
  assert.equal(writes.mock.callCount(), 1)
  Object.assign(document, { visibilityState: "hidden" })
  document.dispatchEvent(new Event("visibilitychange"))
  window.dispatchEvent(new Event("pagehide"))
  assert.equal(writes.mock.callCount(), 2)
  const restored = new QueryClient()
  restoreQueryCache(restored)
  assert.equal(restored.getQueryState(queryKey).dataUpdateCount, 6)
  assert.equal(restored.getQueryState(queryKey).isInvalidated, false)
  Object.assign(document, { visibilityState: "visible" })
  await poll("next")
  assert.equal(schedule.mock.callCount(), 2)
  window.dispatchEvent(new Event("pagehide"))
  const after = new QueryClient()
  restoreQueryCache(after)
  assert.deepEqual(after.getQueryData(queryKey), { items: [mailRow("box", "next")] })
})

test("equal results must replace an interrupted refresh or a previously invalidated snapshot", async (t) => {
  mountStorage(t)
  const client = new QueryClient()
  const schedule = t.mock.method(window, "setTimeout", () => 1)
  persistQueryCache(client)
  const queryKey = ["folders", "box"]
  client.setQueryData(queryKey, { items: [] })
  window.dispatchEvent(new Event("pagehide"))
  const active = watch(t, client, queryKey)
  const refresh = client.refetchQueries({ queryKey })
  window.dispatchEvent(new Event("pagehide"))
  active.requests[0]({ items: [] })
  await refresh
  assert.equal(schedule.mock.callCount(), 2)
  window.dispatchEvent(new Event("pagehide"))
  await client.invalidateQueries({ queryKey, refetchType: "none" })
  window.dispatchEvent(new Event("pagehide"))
  const reload = client.refetchQueries({ queryKey })
  active.requests[1]({ items: [] })
  await reload
  assert.equal(schedule.mock.callCount(), 4)
  window.dispatchEvent(new Event("pagehide"))
  const restored = new QueryClient()
  restoreQueryCache(restored)
  assert.deepEqual(restored.getQueryData(queryKey), { items: [] })
  assert.equal(restored.getQueryState(queryKey).isInvalidated, false)
})

test("prefix refresh avoids full scans and only refetches active matching queries", async (t) => {
  const cache = new IndexedQueryCache()
  const client = new QueryClient({ queryCache: cache })
  for (let i = 0; i < 100; i++) client.setQueryData(["message", i], { id: i })
  const first = ["messages", "box", { folder: "Inbox", unread: true }]
  const second = ["messages", "box", { folder: "Inbox", unread: false }]
  const other = ["messages", "box", { folder: "Archive" }]
  for (const key of [first, second, other]) client.setQueryData(key, [])
  const seen = watch(t, client, first)
  const untouched = watch(t, client, other)
  const scans = t.mock.method(cache, "getAll")
  const queryKey = ["messages", "box", { folder: "Inbox" }]
  const pending = refreshAfterWrite(client, queryKey)
  assert.equal(seen.requests.length, 1)
  assert.equal(untouched.requests.length, 0)
  seen.requests[0](["current"])
  await pending
  assert.deepEqual(client.getQueryData(first), ["current"])
  assert.equal(client.getQueryState(second).isInvalidated, true)
  assert.equal(client.getQueryState(other).isInvalidated, false)
  assert.deepEqual(cache.findAll({ queryKey, type: "inactive" }).map((q) => q.queryKey), [second])
  assert.equal(scans.mock.callCount(), 0)
})

test("the prefix index follows hydration, replacement, removal and account clearing", (t) => {
  mountStorage(t)
  const previous = new QueryClient()
  persistQueryCache(previous)
  previous.setQueryData(["folders", "a"], ["old"])
  previous.setQueryData(["folders", "b"], [])
  window.dispatchEvent(new Event("pagehide"))
  const cache = new IndexedQueryCache()
  const client = new QueryClient({ queryCache: cache })
  restoreQueryCache(client)
  const folders = () => cache.findAll({ queryKey: ["folders"] })
  const [old, sibling] = folders()
  assert.deepEqual(old.state.data, ["old"])
  client.removeQueries({ queryKey: ["folders", "a"], exact: true })
  client.setQueryData(["folders", "a"], ["new"])
  assert.equal(folders().length, 2)
  assert.equal(folders()[0], sibling)
  assert.deepEqual(folders()[1].state.data, ["new"])
  assert.deepEqual(cache.findAll({ queryKey: ["folders"], predicate: (q) => q === old }), [])
  client.setQueryData([{ group: 1, id: 2 }], true)
  assert.equal(cache.findAll({ queryKey: [{ group: 1 }] }).length, 1)
  assert.equal(cache.findAll({ queryKey: [] }).length, 3)
  client.clear()
  assert.deepEqual(folders(), [])
  assert.deepEqual(cache.findAll(), [])
})

test("exact cache reads, cancellations and invalidations bypass unrelated message details", async (t) => {
  const cache = new IndexedQueryCache()
  const client = new QueryClient({ queryCache: cache })
  for (let i = 0; i < 100; i++) client.setQueryData(["message", i], { id: i })
  const key = ["messages", "box", { folder: "Inbox", unread: true }]
  const sibling = [...key, "other"]
  client.setQueryData(key, [1])
  client.setQueryData(sibling, [2])
  const { requests } = watch(t, client, key)
  const scans = t.mock.method(cache, "getAll")
  const filters = { queryKey: ["messages", "box", { unread: true, folder: "Inbox" }] }
  const hit = cache.find(filters)
  assert.deepEqual(hit.state.data, [1])
  assert.equal(cache.find({ ...filters, type: "inactive" }), undefined)
  assert.equal(cache.find({ ...filters, predicate: () => false }), undefined)
  assert.deepEqual(cache.findAll({ ...filters, exact: true, stale: false }), [hit])
  assert.deepEqual(cache.findAll({ ...filters, exact: true, fetchStatus: "fetching" }), [])
  assert.equal(cache.find({ queryKey: ["message", -1] }), undefined)
  await client.cancelQueries({ ...filters, exact: true })
  const refreshing = client.invalidateQueries({ ...filters, exact: true })
  assert.equal(requests.length, 1)
  requests[0]([3])
  await refreshing
  assert.deepEqual(client.getQueryData(key), [3])
  assert.equal(client.getQueryState(sibling).isInvalidated, false)
  assert.equal(scans.mock.callCount(), 0)
  assert.equal(cache.find({ queryKey: ["messages"], exact: false }), hit)
})

test("exact filters retain insertion order and all matches with mixed hash functions", (t) => {
  const cache = new IndexedQueryCache()
  const client = new QueryClient({ queryCache: cache })
  const queryKey = ["folders", "a"]
  const custom = cache.build(client, {
    queryKey: ["folders", "A"],
    queryKeyHashFn: (key) => JSON.stringify(key).toLowerCase() + "-custom",
  })
  client.setQueryData(queryKey, ["inbox"])
  const standard = cache.find({ queryKey, predicate: (query) => query !== custom })
  assert.deepEqual(standard.state.data, ["inbox"])
  assert.equal(cache.find({ queryKey }), custom)
  assert.deepEqual(cache.findAll({ queryKey, exact: true }), [custom, standard])
  cache.remove(custom)
  const scans = t.mock.method(cache, "getAll")
  assert.equal(cache.find({ queryKey }), standard)
  assert.deepEqual(cache.findAll({ queryKey, exact: true }), [standard])
  assert.equal(scans.mock.callCount(), 0)
})

test("mail snapshots enforce mailbox and account scope and reject ambiguous rows on both paths", (t) => {
  const storage = mountStorage(t)
  const client = new QueryClient({ queryCache: new IndexedQueryCache() })
  persistQueryCache(client)
  const pages = (...items) => ({ pages: [{ items }], pageParams: [""] })
  const a = mailRow("a", "one")
  const b = mailRow("b", "two")
  const remote = { ...a, externalAccountId: "remote" }
  const valid = [
    [["messages", "__all_mailboxes__", "folder"], pages(a, b)],
    [["messages", "a", "labeled"], pages({
      ...a, fromName: "Sender", to: ["one@example.test"], labels: [{ id: "id", name: "Work" }],
    })],
    [["admin", "messages", "all"], pages(a, b)],
    [["mail-notifications", "a"], { items: [a] }],
    [["external-messages", "remote"], pages(remote)],
  ]
  const invalid = [
    [["messages", "a", "folder"], pages(a, b)],
    [["messages", "a", "starred"], pages(remote)],
    [["mail-notifications", "b"], { items: [a] }],
    [["external-messages", "other"], pages(remote)],
    [["admin", "messages", "a"], pages(b)],
    [["messages", "a", "duplicate"], pages(a, a)],
    [["messages", "a", "overlap"], {
      pages: [{ items: [a], nextCursor: "next" }, { items: [a] }], pageParams: ["", "next"],
    }],
    [["messages", "a", "missing"], pages({ ...a, mailboxId: undefined })],
    [["messages", "a", "invalid"], pages({ ...a, isRead: "false" })],
    [["messages", "a", "bad-name"], pages({ ...a, fromName: {} })],
    [["messages", "a", "bad-labels"], pages({ ...a, labels: [null] })],
    [["messages", "a", "bad-label-name"], pages({ ...a, labels: [{ id: "id", name: {} }] })],
    [["admin", "messages", "all", "bad-recipient"], pages({ ...a, recipientAddress: {} })],
    [["admin", "messages", "all", "bad-to"], pages({ ...a, to: "one@example.test" })],
  ]
  for (const [key, data] of [...valid, ...invalid]) client.setQueryData(key, data)
  window.dispatchEvent(new Event("pagehide"))
  const key = "blue-mail:query-cache"
  assert.deepEqual(JSON.parse(storage.getItem(key)).state.queries.map((q) => q.queryKey), valid.map(([k]) => k))
  storage.setItem(key, JSON.stringify({ at: Date.now(), state: dehydrate(client) }))
  const after = new QueryClient({ queryCache: new IndexedQueryCache() })
  restoreQueryCache(after)
  for (const [key] of invalid) assert.equal(after.getQueryData(key), undefined)
  for (const [key, data] of valid) assert.deepEqual(after.getQueryData(key), data)
})

test("scoped refresh skips unrelated accounts and tracks replacements after a cold lookup", async (t) => {
  const cache = new IndexedQueryCache()
  const client = new QueryClient({ queryCache: cache })
  const prefix = ["external-messages", "a"]
  const active = [...prefix, { folder: "Inbox", unread: true }]
  const hidden = [...prefix, { folder: "Inbox", unread: false }]
  const other = ["external-messages", "b", { folder: "Inbox" }]
  client.setQueryData(other, [0])
  client.setQueryData(active, [1])
  // Build the secondary index on a miss, then append to an existing scope.
  assert.deepEqual(cache.findAll({ queryKey: [prefix[0], "missing"] }), [])
  client.setQueryData(hidden, [2])
  const { requests } = watch(t, client, active)
  const unrelated = cache.find({ queryKey: other })
  let reads = 0
  Object.defineProperty(unrelated, "queryKey", { get() { reads++; return other } })
  const scans = t.mock.method(cache, "getAll")
  const filter = { queryKey: [...prefix, { folder: "Inbox" }], exact: false }
  const pending = refreshAfterWrite(client, filter.queryKey)
  assert.equal(requests.length, 1)
  requests[0]([3])
  await pending
  assert.equal(cache.find(filter).queryKey, active)
  assert.equal(client.getQueryState(hidden).isInvalidated, true)
  assert.equal(unrelated.state.isInvalidated, false)
  assert.equal(reads, 0)
  assert.equal(scans.mock.callCount(), 0)
  client.removeQueries({ queryKey: active, exact: true })
  client.setQueryData(active, [4])
  assert.deepEqual(cache.findAll(filter).map((q) => q.queryKey), [hidden, active])
  client.removeQueries({ queryKey: prefix })
  assert.equal(cache.find(filter), undefined)
  client.setQueryData(hidden, [5])
  assert.deepEqual(cache.find(filter).state.data, [5])
  client.clear()
  assert.deepEqual(cache.findAll(filter), [])
})

test("mixed second key types preserve native partial matching and insertion order", () => {
  const cache = new IndexedQueryCache()
  const client = new QueryClient({ queryCache: cache })
  const keys = [["admin"], ["admin", ""], ["admin", 0], ["admin", "0"], ["admin", { id: 0, page: 3 }]]
  for (const key of keys) client.setQueryData(key, true)
  const matches = (queryKey) => cache.findAll({ queryKey }).map((q) => q.queryKey)
  assert.deepEqual(matches(["admin", "0"]), [keys[3]])
  assert.deepEqual(matches(["admin", ""]), [keys[1]])
  assert.deepEqual(matches(["admin", 0]), [keys[2]])
  assert.deepEqual(matches(["admin", { id: 0 }]), [keys[4]])
  assert.deepEqual(matches(["admin"]), keys)
})

test("a failed quota retry clears stale data and a later smaller snapshot can recover", (t) => {
  const storage = mountStorage(t)
  const client = new QueryClient()
  persistQueryCache(client)
  const key = ["folders", "box"]
  const flush = () => window.dispatchEvent(new Event("pagehide"))
  client.setQueryData(key, ["old"])
  flush()
  const fail = t.mock.method(storage, "setItem", () => {
    throw new DOMException("Full", "QuotaExceededError")
  })
  client.setQueryData(key, ["new"])
  client.setQueryData(["contacts"], [])
  flush()
  assert.equal(fail.mock.callCount(), 2)
  assert.equal(storage.getItem("blue-mail:query-cache"), null)
  fail.mock.restore()
  client.setQueryData(["contacts"], ["new"])
  flush()
  const next = new QueryClient()
  restoreQueryCache(next)
  assert.deepEqual(next.getQueryData(key), ["new"])
  assert.deepEqual(next.getQueryData(["contacts"]), ["new"])
})

test("folder snapshots reuse only unchanged safe previews and recheck modified rows", async (t) => {
  // Count calls to the real extractor without changing the application API.
  const target = new URL("../src/lib/verification-code.ts", import.meta.url)
  const counted = "data:text/javascript," + encodeURIComponent(
    `import { extractVerificationCode as extract } from "${target.href}";
     export let calls = 0;
     export function extractVerificationCode(...args) { calls++; return extract(...args) }`
  )
  const counter = await import(counted)
  const hooks = registerHooks({
    resolve(name, context, next) {
      return next(name === "./verification-code" ? counted : name, context)
    },
  })
  const cache = await import("../src/lib/query-cache.ts?preview-counts").finally(() => hooks.deregister())
  const client = new QueryClient({ queryCache: new cache.IndexedQueryCache() })
  let stop
  t.after(() => stop?.())
  const storage = mountStorage(t)
  stop = cache.persistQueryCache(client)
  const key = ["messages", "box", "folder"]
  const items = Array.from({ length: 50 }, (_, i) => mailRow("box", "id-" + i, {
    subject: "Project update " + i, snippet: "Review 42 items before Monday",
  }))
  client.setQueryData(key, { pages: [{ items }], pageParams: [""] })
  let count = 0
  function flush() {
    client.setQueryData(["folders", "box"], { count: ++count })
    window.dispatchEvent(new Event("pagehide"))
    const { state } = JSON.parse(storage.getItem("blue-mail:query-cache"))
    assert.equal(state.queries.find((q) => q.queryKey[0] === "folders").state.data.count, count)
    return state.queries.find((q) => q.queryKey[0] === "messages")?.state.data.pages[0].items
  }
  assert.deepEqual(flush(), items)
  assert.equal(counter.calls, 50)
  assert.deepEqual(flush(), items)
  assert.equal(counter.calls, 50)
  items[3].snippet = "Updated schedule 12:00"
  assert.deepEqual(flush(), items)
  assert.equal(counter.calls, 51)
  for (const patch of [
    { subject: "登录验证码：123456" }, { snippet: "Your login code is 123456" },
    { bodyText: "private" }, { verificationCode: "example" }, { mailboxId: "other" },
  ]) {
    const row = items[3]
    const previous = { ...row }
    Object.assign(row, patch)
    assert.equal(flush(), undefined)
    for (const field of Object.keys(patch)) delete row[field]
    Object.assign(row, previous)
  }
  assert.deepEqual(flush(), items)
})

test("a backup refresh only inspects the selected user's cached pages and refetches active matches", async (t) => {
  const cache = new IndexedQueryCache()
  const client = new QueryClient({ queryCache: cache })
  const jobs = ["admin", "backup-jobs"]
  const scope = [...jobs, "selected"]
  const activeKey = [...scope, ""]
  const hiddenKey = [...scope, "after-first"]
  const unrelated = []
  for (let user = 0; user < 80; user++) {
    for (let page = 0; page < 5; page++) {
      const queryKey = [...jobs, "user-" + user, String(page)]
      client.setQueryData(queryKey, [])
      unrelated.push(cache.find({ queryKey }))
    }
  }
  client.setQueryData(activeKey, [1])
  client.setQueryData(hiddenKey, [2])
  const active = watch(t, client, activeKey)
  const other = watch(t, client, unrelated.at(-1).queryKey)
  const filter = { queryKey: scope, exact: false }
  // Warm the index, as subsequent receipts refresh the same prefix.
  assert.deepEqual(cache.findAll(filter).map((query) => query.queryKey), [activeKey, hiddenKey])
  const reads = unrelated.map((query) => {
    const key = query.queryKey
    const read = t.mock.fn(() => key)
    Object.defineProperty(query, "queryKey", { get: read })
    return read
  })
  const fetch = refreshAfterWrite(client, scope)
  assert.equal(active.requests.length, 1)
  assert.equal(other.requests.length, 0)
  active.requests[0]([3])
  await fetch
  assert.deepEqual(cache.find(filter).state.data, [3])
  assert.equal(client.getQueryState(hiddenKey).isInvalidated, true)
  assert.equal(unrelated.at(-1).state.isInvalidated, false)
  assert.equal(reads.reduce((count, read) => count + read.mock.callCount(), 0), 0)

  client.removeQueries({ queryKey: activeKey, exact: true })
  client.setQueryData(activeKey, [4])
  assert.deepEqual(cache.findAll(filter).map((query) => query.queryKey), [hiddenKey, activeKey])
  client.removeQueries(filter)
  assert.equal(cache.find(filter), undefined)
  assert.equal(cache.findAll({ queryKey: jobs }).length, unrelated.length)
})

test("refreshing 400 pages in one indexed scope only reads keys needed for the live request", async (t) => {
  const cache = new IndexedQueryCache()
  const client = new QueryClient({ queryCache: cache })
  const scope = ["admin", "backup-jobs", "selected"]
  const activeKey = [...scope, "active"]
  const hiddenKey = [...scope, "hidden"]
  const active = watch(t, client, activeKey)
  const hidden = watch(t, client, hiddenKey)
  hidden.stop()
  for (let i = 2; i < 400; i++) client.setQueryData([...scope, String(i)], [i])
  const pages = cache.findAll({ queryKey: scope })
  assert.equal(pages.length, 400)
  let reads = 0
  for (const query of pages) {
    const key = query.queryKey
    Object.defineProperty(query, "queryKey", { get() { reads++; return key } })
  }
  const pending = refreshAfterWrite(client, scope)
  const synchronousReads = reads
  t.diagnostic("synchronous queryKey reads: " + synchronousReads)
  assert.equal(active.requests.length, 2)
  assert.equal(hidden.requests.length, 1)
  active.requests[1](["new"])
  await pending
  active.requests[0](["old"])
  hidden.requests[0](["old"])
  await new Promise((resolve) => setImmediate(resolve))
  assert.deepEqual(client.getQueryData(activeKey), ["new"])
  assert.equal(client.getQueryData(hiddenKey), undefined)
  assert.equal(client.getQueryState(hiddenKey).isInvalidated, true)
  assert.deepEqual(cache.findAll({ queryKey: scope, type: "active", stale: false }), [pages[0]])
  const filter = { queryKey: scope, exact: false, type: "inactive", stale: true,
    fetchStatus: "idle", predicate: (query) => query === pages.at(-1) }
  assert.deepEqual(cache.findAll(filter), [pages.at(-1)])
  assert.equal(cache.find(filter), pages.at(-1))
  assert.ok(synchronousReads < 10, "the three prefix lookups must not reread every page key")
})

test("a single candidate still checks any prefix segments beyond the index", () => {
  const cache = new IndexedQueryCache()
  const client = new QueryClient({ queryCache: cache })
  client.setQueryData(["messages", "box", "inbox"], [])
  for (const queryKey of [["messages", "other"], ["messages", "box", "sent"]]) {
    assert.deepEqual(cache.findAll({ queryKey }), [])
    assert.equal(cache.find({ queryKey, exact: false }), undefined)
  }
})

for (const warm of [false, true]) {
  test("write between network settlement and cache publication supersedes " + (warm ? "background reads" : "initial reads"), async (t) => {
    const client = new QueryClient({ queryCache: new IndexedQueryCache() })
    const prefix = ["folders"]
    const activeKey = [...prefix, "active"]
    const hiddenKey = [...prefix, "hidden"]
    const previous = warm ? ["cached"] : undefined
    if (warm) {
      client.setQueryData(activeKey, previous)
      client.setQueryData(hiddenKey, previous)
    }
    const active = watch(t, client, activeKey)
    const hidden = watch(t, client, hiddenKey)
    if (warm) void client.refetchQueries({ queryKey: prefix })
    hidden.stop()
    active.requests[0](["obsolete"])
    hidden.requests[0](["obsolete"])
    // Both transports have settled, but Query has not yet committed either result.
    await Promise.resolve()
    assert.equal(client.getQueryState(activeKey).fetchStatus, "fetching")
    const refreshing = refreshAfterWrite(client, prefix)
    await new Promise((resolve) => setImmediate(resolve))
    assert.equal(active.requests.length, 2)
    assert.equal(hidden.requests.length, 1)
    for (const key of [activeKey, hiddenKey]) {
      assert.deepEqual(client.getQueryData(key), previous)
      assert.equal(client.getQueryState(key).isInvalidated, true)
    }
    assert.equal(client.getQueryState(activeKey).fetchStatus, "fetching")
    active.requests[1](["current"])
    await refreshing
    assert.deepEqual(client.getQueryData(activeKey), ["current"])
    assert.equal(client.getQueryState(hiddenKey).isInvalidated, true)
  })
}

test("a deferred refresh cannot invalidate a replacement query after a session switch", async (t) => {
  const client = new QueryClient({ queryCache: new IndexedQueryCache() })
  const key = ["contacts"]
  const old = watch(t, client, key)
  old.requests[0](["previous"])
  await Promise.resolve()
  const refreshing = refreshAfterWrite(client, key)
  startAuthSession(client)
  client.setQueryData(key, ["current"])
  const next = watch(t, client, key)
  await refreshing
  assert.equal(next.requests.length, 0)
  assert.deepEqual(client.getQueryData(key), ["current"])
  assert.equal(client.getQueryState(key).isInvalidated, false)
})

test("a second receipt during a settled read keeps the latest local patch and starts one replacement", async (t) => {
  const client = new QueryClient({ queryCache: new IndexedQueryCache() })
  const key = ["contacts"]
  const active = watch(t, client, key)
  active.requests[0](["obsolete"])
  await Promise.resolve()
  const first = refreshAfterWrite(client, key)
  client.setQueryData(key, ["confirmed"])
  const second = refreshAfterWrite(client, key)
  await new Promise((resolve) => setImmediate(resolve))
  assert.equal(active.requests.length, 2)
  assert.deepEqual(client.getQueryData(key), ["confirmed"])
  active.requests[1](["current"])
  await Promise.all([first, second])
  assert.deepEqual(client.getQueryData(key), ["current"])
})

test("outgoing mail filters, subjects and scheduled previews follow the same snapshot rules on save and reload", (t) => {
  const storage = mountStorage(t)
  const client = new QueryClient({ queryCache: new IndexedQueryCache() })
  const stop = persistQueryCache(client)
  const queue = (mailboxId, q) => ["send-queue", { mailboxId, q, limit: 30, cursor: "" }]
  const scheduled = (id) => ["scheduled-sends", id]
  const row = (mailboxId, fields = {}) => ({ id: "sample", mailboxId, subject: "Meeting", ...fields })
  const safe = [
    [["send-queue", { mailboxId: "a", limit: 1 }], { items: [row("a")], activeCount: 2 }],
    [queue("a", "Invoice 123456"), { items: [], total: 0 }],
    [scheduled("a"), { items: [row("a", { snippet: "Postal code: 123456" })] }],
  ]
  const skipped = [
    [queue("a", "１２３ ４５６"), { items: [] }],
    [queue("a", "Login code: ABC-123"), { items: [] }],
    [queue("a", ""), { items: [row("a", { subject: "验证码：１２３ ４５６" })] }],
    [scheduled("b"), { items: [row("b", { subject: "Your login code", snippet: "ABC-123" })] }],
    [scheduled("c"), { items: [row("c", { bodyText: "not a preview" })] }],
    [scheduled("d"), { items: [row("other")] }],
    [queue("b", ""), { items: [row("other")] }],
  ]
  for (const [key, data] of [...safe, ...skipped]) client.setQueryData(key, data)
  window.dispatchEvent(new Event("pagehide"))
  stop()
  const key = "blue-mail:query-cache"
  const saved = JSON.parse(storage.getItem(key))
  assert.deepEqual(saved.state.queries.map((q) => q.queryKey), safe.map(([key]) => key))
  storage.setItem(key, JSON.stringify({ at: Date.now(), state: dehydrate(client) }))
  const after = new QueryClient()
  restoreQueryCache(after)
  for (const [key, data] of safe) assert.deepEqual(after.getQueryData(key), data)
  for (const [key, data] of skipped) {
    assert.deepEqual(client.getQueryData(key), data)
    assert.equal(after.getQueryData(key), undefined)
  }
  assert.equal(storage.getItem(key), null)
})
