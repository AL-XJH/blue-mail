import assert from "node:assert/strict"
import { test } from "node:test"
import { InfiniteQueryObserver, QueryClient, QueryObserver } from "@tanstack/react-query"
import { MailMutationRevisions } from "./mail-mutation-revisions"
import { mailPageSharing, probeMailPages } from "./mail-pagination"
import type { MailMessage, ScheduledSend, SendQueueItem } from "./api-types"
import {
  activeComposeDetail,
  usableComposeBody,
  applyOptimisticMailFlag,
  cancelMailRefreshes,
  mailDetailKey,
  readableMailData,
  mailShareScope,
  sharedAttachmentsAllowed,
  mailMessageKey,
  mailThreadKey,
  mailThreadForReader,
  matchesMailDetail,
  mailReadTarget,
  confirmMailRead,
  confirmMailStar,
  cachedMailMessage,
  checkedMailPage,
  checkedMailPages,
  checkedScheduledSends,
  checkedSendQueue,
  removeCachedExternalAccount,
  removeCachedMailLabel,
  addCachedMailLabel,
  rollbackAddedMailLabel,
  rollbackRemovedMailLabel,
  patchMailCache,
  reconcileMailFlag,
  refreshMailBatch,
  refreshMailDelivery,
  refreshMailLabels,
  refreshSyncedMail,
  hasMailSyncSnapshot,
  refreshSavedDraft,
} from "./mail-message-cache"

const rowFields = {
  folder: "Inbox",
  from: "test@example.org",
  subject: "",
  snippet: "",
  receivedAt: "2026-01-01T00:00:00Z",
  isRead: false,
  isStarred: false,
}

test("list reads and restored pages verify route IDs, cursor progress and account ownership", async () => {
  const row = {
    id: "uid",
    mailboxId: "mail",
    externalAccountId: "account",
    ...rowFields,
    folder: "INBOX",
  } as MailMessage
  const page = { items: [row], nextCursor: "next" }
  const signal = new AbortController().signal
  const source = checkedMailPages(async () => page, "mail", "account")
  assert.equal(await source.loadPage("", signal), page)
  const cached = { pages: [page], pageParams: [""] }
  assert.equal(source.select(cached), cached)
  await assert.rejects(source.loadPage("next", signal))
  for (const invalid of [
    { items: [row, row] },
    { items: [null] },
    { items: null },
    { items: [], totalCount: -1 },
    { items: [], nextCursor: 42 },
    ...[
      { id: "invalid/id" },
      { mailboxId: "other" },
      { externalAccountId: "other" },
      { from: null },
      { isRead: "false" },
      { cc: [null] },
      { to: "broken" },
      { mailboxAddress: {} },
      { bodyHtml: [] },
      { threadCount: -1 },
      { sendQueueId: "bad/id" },
      { labels: [null] },
    ].map((change) => ({ items: [{ ...row, ...change }] })),
  ]) {
    const bad = invalid as typeof page
    await assert.rejects(checkedMailPages(async () => bad, "mail", "account").loadPage("", signal))
    assert.throws(() => source.select({ pages: [bad], pageParams: [""] }))
  }
  const aggregate = checkedMailPages(async () => page)
  assert.throws(() => aggregate.select(cached))
  const local = { ...row, externalAccountId: undefined }
  const combined = {
    pages: [{ items: [local, { ...local, id: "second", mailboxId: "other" }] }],
    pageParams: [""],
  }
  assert.equal(aggregate.select(combined), combined)
  const scoped = (ids: string[]) => checkedMailPages(async () => combined.pages[0], new Set(ids))
  assert.equal(scoped(["mail", "other"]).select(combined), combined)
  for (const ids of [["mail"], ["other"], []]) {
    const narrowed = scoped(ids)
    assert.throws(() => narrowed.select(combined))
    await assert.rejects(narrowed.loadPage("", signal))
  }
})

test("single-message writes leave unrelated caches and pages untouched", () => {
  const client = new QueryClient()
  const first = { items: [{ id: "a", isRead: false }], nextCursor: "next" }
  const second = { items: [{ id: "b", isRead: false }] }
  const list = { pages: [first, second], pageParams: ["", "next"] }
  const key = ["messages", "box", "Inbox"]
  const other = ["messages", "box", "Sent"]
  const detail = ["message", "a", "folder", ""]
  client.setQueryData(key, list)
  client.setQueryData(other, { pages: [second], pageParams: [""] })
  client.setQueryData(detail, { ...first.items[0], bodyText: "original" })
  const unchanged = client.getQueryState(other)
  patchMailCache(client, (message) => ({ ...message, isRead: true }), "a")
  const next = client.getQueryData<typeof list>(key)!
  assert.equal(next.pages[0].items[0].isRead, true)
  assert.equal(first.items[0].isRead, false)
  assert.equal(next.pages[1], second)
  assert.equal(next.pageParams, list.pageParams)
  assert.equal(client.getQueryState(other), unchanged)
  assert.deepEqual(client.getQueryData(detail), { id: "a", isRead: true, bodyText: "original" })
  assert.equal(client.getQueryData(["message", "a"]), undefined)
})

test("bulk updates write once per affected list and rollback preserves concurrent edits", () => {
  const client = new QueryClient()
  const items = Array.from({ length: 100 }, (_, id) => ({
    id: String(id),
    labels: [{ id: "l", name: "Label", color: "blue" }],
  }))
  const keys = [
    ["messages", "box"],
    ["external-messages", "account"],
  ]
  for (const key of keys) client.setQueryData(key, { pages: [{ items }], pageParams: [""] })
  let writes = 0
  client.getQueryCache().subscribe((event) => {
    if (event.type === "updated") writes++
  })
  patchMailCache(client, (message) => ({ ...message, labels: [] }))
  patchMailCache(client, (message) => message)
  assert.equal(writes, 2)
  patchMailCache(client, (message) => ({ ...message, isStarred: true }), "5")
  patchMailCache(client, (message) => ({ ...message, labels: items[Number(message.id)].labels }))
  assert.equal(writes, 6)
  for (const key of keys) {
    const data = client.getQueryData<{ pages: { items: typeof items }[] }>(key)!
    assert.deepEqual(data.pages[0].items[5], { ...items[5], isStarred: true })
  }
})

test("auto-read keeps initial body loads and unrelated queries alive", async () => {
  const client = new QueryClient()
  let release!: () => void
  const gate = new Promise<void>((resolve) => {
    release = resolve
  })
  const body = ["message", "a", "folder", ""]
  const other = ["message", "b", "folder", ""]
  const inbox = ["messages", "box", "Inbox"]
  const search = ["messages", "box", "Search"]
  client.setQueryData(other, { id: "b" })
  client.setQueryData(inbox, { pages: [{ items: [{ id: "a" }] }], pageParams: [""] })
  const aborted: string[][] = []
  const requests = [body, other, inbox, search].map((queryKey) =>
    client.fetchQuery({
      queryKey,
      queryFn: async ({ signal }) => {
        signal.addEventListener("abort", () => aborted.push(queryKey))
        await gate
        return "loaded"
      },
    })
  )
  const results = Promise.allSettled(requests)
  await cancelMailRefreshes(client, "a")
  release()
  await results
  assert.deepEqual(aborted, [inbox])
  for (const key of [body, other, search]) assert.equal(client.getQueryData(key), "loaded")
})

test("read refreshes unread page membership and totals without refetching other filters", async () => {
  const client = new QueryClient({ defaultOptions: { queries: { staleTime: Infinity } } })
  const inbox = ["messages", "box", "folder", "Inbox", "", "", 50, "all"]
  const unread = [...inbox.slice(0, -1), "unread"]
  const external = ["external-messages", "account", "INBOX", "", 50, "unread"]
  const inactive = ["messages", "box", "label", "Inbox", "label-id", "", 50, "unread"]
  const data = { pages: [{ items: [{ id: "a", isRead: false }], totalCount: 1 }], pageParams: [""] }
  client.setQueryData(inactive, data)
  const calls: unknown[] = []
  const subscriptions = [inbox, unread, external].map((queryKey) => {
    client.setQueryData(queryKey, data)
    return new QueryObserver(client, {
      queryKey,
      queryFn: async () => {
        calls.push(queryKey)
        return { pages: [{ items: [], totalCount: 0 }], pageParams: [""] }
      },
    }).subscribe(() => {})
  })
  await confirmMailRead(client, "a", true, () => false)
  assert.deepEqual(calls, [])
  await confirmMailRead(client, "a", true, () => true)
  assert.deepEqual(calls, [unread, external])
  assert.equal(client.getQueryState(inactive)?.isInvalidated, true)
  assert.equal(client.getQueryData<typeof data>(unread)?.pages[0].totalCount, 0)
  assert.equal(client.getQueryData<typeof data>(inbox)?.pages[0].items[0].isRead, true)
  subscriptions.forEach((unsubscribe) => unsubscribe())
})

test("star refreshes only active star-dependent lists and the sidebar count", async () => {
  const client = new QueryClient({ defaultOptions: { queries: { staleTime: Infinity } } })
  const inbox = ["messages", "box", "folder", "Inbox", "", "", 50, "all"]
  const filtered = [...inbox.slice(0, -1), "starred"]
  const aggregate = ["messages", "__all_mailboxes__", "starred", "Inbox", "", "", 50, "all"]
  const external = ["external-messages", "account", "INBOX", "", 50, "starred"]
  const stats = ["mail-stats", "box"]
  const detail = ["message", "m", "folder", ""]
  const inactive = ["messages", "box", "starred", "Inbox", "", "", 50, "all"]
  const list = { pages: [{ items: [{ id: "m", isStarred: false }] }], pageParams: [""] }
  client.setQueryData(inactive, list)
  const calls: unknown[] = []
  const subscriptions = [
    inbox,
    filtered,
    aggregate,
    external,
    stats,
    detail,
    ["labels", "box"],
  ].map((queryKey) => {
    const data = queryKey === detail ? { id: "m", bodyText: "body" } : list
    client.setQueryData(queryKey, data)
    return new QueryObserver(client, {
      queryKey,
      queryFn: async () => {
        calls.push(queryKey)
        return data
      },
    }).subscribe(() => {})
  })
  await confirmMailStar(client, "m", true, () => true)
  assert.deepEqual(calls, [filtered, aggregate, external, stats])
  assert.equal(client.getQueryState(inactive)?.isInvalidated, true)
  assert.equal(client.getQueryData<typeof list>(inbox)?.pages[0].items[0].isStarred, true)
  assert.deepEqual(client.getQueryData(detail), { id: "m", bodyText: "body", isStarred: true })
  subscriptions.forEach((unsubscribe) => unsubscribe())
})

test("late detail loads respect the latest star intent and failed reads stay failed", async () => {
  const client = new QueryClient()
  const queryKey = ["message", "m", "folder", ""]
  for (const current of [true, false]) {
    client.clear()
    const detail = client.fetchQuery({
      queryKey,
      queryFn: async () => ({ id: "m", isStarred: false }),
    })
    await confirmMailStar(client, "m", true, () => current)
    await detail
    assert.deepEqual(client.getQueryData(queryKey), { id: "m", isStarred: current })
  }
  await assert.rejects(
    client.fetchQuery({
      queryKey,
      queryFn: async () => {
        throw new Error("denied")
      },
    })
  )
  await confirmMailStar(client, "m", true, () => true)
  assert.equal(client.getQueryState(queryKey)?.status, "error")
})

test("late read flags reconcile per response without rewriting fresher detail data", async () => {
  const client = new QueryClient()
  const detail = ["message", "m", "folder", ""]
  const list = ["external-messages", "account", "INBOX"]
  const old = { id: "m", isRead: false, isStarred: true }
  let finishList!: () => void
  const gate = new Promise<void>((resolve) => {
    finishList = resolve
  })
  const slowList = client.fetchQuery({
    queryKey: list,
    queryFn: async () => {
      await gate
      return { pages: [{ items: [old] }], pageParams: [""] }
    },
  })
  const body = client.fetchQuery({ queryKey: detail, queryFn: async () => old })
  const reconciliation = reconcileMailFlag(client, "m", "isRead", true, () => true)
  await body
  assert.deepEqual(client.getQueryData(detail), { ...old, isRead: true })
  client.setQueryData(detail, { ...old, bodyText: "newer" })
  finishList()
  await Promise.all([slowList, reconciliation])
  assert.deepEqual(client.getQueryData(detail), { ...old, bodyText: "newer" })
  assert.deepEqual(client.getQueryData(list), {
    pages: [{ items: [{ ...old, isRead: true }] }],
    pageParams: [""],
  })
})

test("a newer unread intent supersedes an earlier confirmation while the body loads", async () => {
  const client = new QueryClient()
  const queryKey = ["message", "m", "external", "account"]
  const body = client.fetchQuery({ queryKey, queryFn: async () => ({ id: "m", isRead: false }) })
  let revision = 1
  const reconciliation = reconcileMailFlag(client, "m", "isRead", true, () => revision === 1)
  revision++
  await Promise.all([body, reconciliation])
  assert.deepEqual(client.getQueryData(queryKey), { id: "m", isRead: false })
})

test("a refreshed page replaces its ID index and duplicate rows update across cursor boundaries", () => {
  const client = new QueryClient()
  const key = ["messages", "box", "folder", "Inbox"]
  const first = { items: [{ id: "a", isRead: false }] }
  const second = { items: [{ id: "b", isRead: false }] }
  client.setQueryData(key, { pages: [first, second], pageParams: ["", "next"] })
  patchMailCache(client, (row) => row, "b")
  const refreshed = { pages: [second, second], pageParams: ["", "next"] }
  client.setQueryData(key, refreshed)
  patchMailCache(client, (row) => ({ ...row, isRead: true }), "b")
  const result = client.getQueryData<typeof refreshed>(key)!
  assert.deepEqual(
    result.pages.map((page) => page.items[0].isRead),
    [true, true]
  )
  assert.equal(second.items[0].isRead, false)
})

test("a late response cannot patch a recreated query with the same key", () => {
  const client = new QueryClient()
  const queryKey = ["message", "a", "folder", ""]
  client.setQueryData(queryKey, { id: "a", isRead: false })
  const old = client.getQueryCache().find({ queryKey })!
  client.removeQueries({ queryKey })
  client.setQueryData(queryKey, { id: "a", isRead: false })
  const state = client.getQueryState(queryKey)
  patchMailCache(client, (row) => ({ ...row, isRead: true }), "a", old)
  assert.equal(client.getQueryState(queryKey), state)
})

for (const filter of ["unread", "starred"] as const) {
  test(filter + " confirmation refreshes membership after a stale initial fetch", async () => {
    const client = new QueryClient({ defaultOptions: { queries: { staleTime: Infinity } } })
    const queryKey =
      filter === "unread"
        ? ["external-messages", "account", "INBOX", "", 50, filter]
        : ["messages", "box", "folder", "Inbox", "", "", 50, filter]
    let release!: () => void
    const gate = new Promise<void>((resolve) => {
      release = resolve
    })
    let calls = 0
    const observer = new QueryObserver(client, {
      queryKey,
      queryFn: async () => {
        const stale = ++calls === 1
        if (stale) await gate
        const items = stale ? [{ id: "m", isRead: false, isStarred: true }] : []
        return { pages: [{ items, totalCount: items.length }], pageParams: [""] }
      },
    })
    const unsubscribe = observer.subscribe(() => {})
    try {
      const confirm = filter === "unread" ? confirmMailRead : confirmMailStar
      const pending = confirm(client, "m", filter === "unread", () => true)
      release()
      await pending
      assert.equal(calls, 2)
      assert.deepEqual(observer.getCurrentResult().data?.pages, [{ items: [], totalCount: 0 }])
    } finally {
      unsubscribe()
    }
  })
}

for (const field of ["isRead", "isStarred"] as const) {
  test(
    field + " stays in the originating IMAP account even with identical folder and UID",
    async () => {
      const client = new QueryClient()
      const id = "SU5CT1gANw"
      assert.notEqual(mailMessageKey(id, "a"), mailMessageKey(id, "b"))
      const detail = (account: string) => ["message", id, "external", account]
      const list = (account: string) => [
        "external-messages",
        account,
        "INBOX",
        "",
        50,
        field === "isRead" ? "unread" : "starred",
      ]
      const row = { id, [field]: false }
      const page = { pages: [{ items: [row] }], pageParams: [""] }
      for (const account of ["a", "b"]) client.setQueryData(list(account), page)
      const other = client.getQueryState(list("b"))
      patchMailCache(client, (message) => ({ ...message, [field]: true }), id, undefined, "a")
      assert.equal(client.getQueryState(list("b")), other)
      const loads = ["a", "b"].map((account) =>
        client.fetchQuery({ queryKey: detail(account), queryFn: async () => row })
      )
      const confirm = field === "isRead" ? confirmMailRead : confirmMailStar
      await confirm(client, id, true, () => true, "a")
      await Promise.all(loads)
      assert.deepEqual(client.getQueryData(detail("a")), { id, [field]: true })
      assert.deepEqual(client.getQueryData(detail("b")), row)
      assert.equal(client.getQueryState(list("a"))?.isInvalidated, true)
      assert.equal(client.getQueryState(list("b")), other)
    }
  )
}

test("canceling a refresh for one IMAP account leaves the other account loading", async () => {
  const client = new QueryClient()
  const aborted: string[] = []
  let release!: () => void
  const gate = new Promise<void>((resolve) => {
    release = resolve
  })
  const results = Promise.allSettled(
    ["a", "b"].map((account) => {
      const queryKey = ["message", "same", "external", account]
      client.setQueryData(queryKey, { id: "same" })
      return client.fetchQuery({
        queryKey,
        queryFn: async ({ signal }) => {
          signal.addEventListener("abort", () => aborted.push(account))
          await gate
          return { id: "same" }
        },
      })
    })
  )
  await cancelMailRefreshes(client, "same", "a")
  release()
  await results
  assert.deepEqual(aborted, ["a"])
})

test("editing a row does not make stale or invalidated search results fresh", async () => {
  const client = new QueryClient()
  const queryKey = ["messages", "box", "folder", "Inbox", "", "old search", 50, "all"]
  const detail = ["message", "m", "folder", ""]
  const row = { id: "m", isRead: false }
  client.setQueryData(queryKey, { pages: [{ items: [row] }], pageParams: [""] }, { updatedAt: 1 })
  client.setQueryData(detail, row, { updatedAt: 2 })
  await client.invalidateQueries({ queryKey })
  await confirmMailRead(client, "m", true, () => true)
  assert.equal(client.getQueryState(queryKey)?.isInvalidated, true)
  assert.equal(client.getQueryState(queryKey)?.dataUpdatedAt, 1)
  assert.equal(client.getQueryState(detail)?.dataUpdatedAt, 2)
  assert.deepEqual(client.getQueryData(detail), { ...row, isRead: true })
})

test("a background load of an inactive unread list cannot undo invalidation", async () => {
  const client = new QueryClient()
  const queryKey = ["messages", "box", "folder", "Inbox", "", "", 50, "unread"]
  const stale = {
    pages: [{ items: [{ id: "m", isRead: false }], totalCount: 1 }],
    pageParams: [""],
  }
  client.setQueryData(queryKey, stale)
  let release!: () => void
  const gate = new Promise<void>((resolve) => {
    release = resolve
  })
  const load = client.fetchQuery({
    queryKey,
    queryFn: async () => {
      await gate
      return stale
    },
  })
  const settled = Promise.allSettled([load])
  await confirmMailRead(client, "m", true, () => true)
  release()
  await settled
  assert.equal(client.getQueryState(queryKey)?.isInvalidated, true)
  assert.equal(client.getQueryData<typeof stale>(queryKey)?.pages[0].items[0].isRead, true)
})

test("imported IMAP mail shares local read state but remote mail waits for sync permission", async () => {
  const local = { id: "a", storageMode: "local" as const, syncReadState: false }
  const remote = { ...local, storageMode: "remote" as const }
  assert.equal(mailReadTarget(true), null)
  assert.equal(mailReadTarget(true, remote), null)
  assert.equal(mailReadTarget(true, { ...remote, syncReadState: true })?.accountId, "a")
  const target = mailReadTarget(true, local)!
  assert.equal(
    mailMessageKey("m", target.accountId),
    mailMessageKey("m", mailReadTarget(false)?.accountId)
  )
  const client = new QueryClient()
  const keys = [
    ["message", "m", "external", "a"],
    ["message", "m", "folder", ""],
  ]
  for (const key of keys) client.setQueryData(key, { id: "m", isRead: false })
  const counts = [
    ["folders", "box"],
    ["folders-all"],
    ["mail-stats", "box"],
    ["mail-external-folders", "a"],
  ]
  for (const key of counts) client.setQueryData(key, {})
  const other = ["mail-external-folders", "b"]
  client.setQueryData(other, {})
  await confirmMailRead(client, "m", true, () => true, target.accountId, target.folderAccountId)
  for (const key of keys) assert.deepEqual(client.getQueryData(key), { id: "m", isRead: true })
  for (const key of counts) assert.equal(client.getQueryState(key)?.isInvalidated, true)
  assert.equal(client.getQueryState(other)?.isInvalidated, false)
})

test("rollback snapshots reuse page rows and follow replacement, priority and account scope", () => {
  const client = new QueryClient()
  const remote = { id: "m", subject: "remote" }
  const local = { id: "m", subject: "local", isRead: false }
  const detail = { id: "m", subject: "detail" }
  const list = ["messages", "box", "folder", "Inbox"]
  client.setQueryData(["external-messages", "a"], { pages: [{ items: [remote] }] })
  client.setQueryData(list, {
    pages: [{ items: [] }, { items: [local, { ...local, isRead: true }] }],
  })
  assert.equal(cachedMailMessage(client, "m"), local)
  assert.equal(cachedMailMessage(client, "m", "a"), remote)
  assert.equal(cachedMailMessage(client, "m", "b"), undefined)
  patchMailCache(client, (row) => ({ ...row, isRead: true }), "m")
  assert.equal(cachedMailMessage(client, "m")?.isRead, true)
  client.setQueryData(["message", "m", "folder", ""], detail)
  assert.equal(cachedMailMessage(client, "m"), detail)
  assert.equal(cachedMailMessage(client, "m", "a")?.subject, "remote")
  client.clear()
  assert.equal(cachedMailMessage(client, "m"), undefined)
})

test("failed label additions preserve concurrent labels and remove only their own label", () => {
  const kept = { id: "kept", name: "Kept", color: "blue" }
  const added = { id: "added", name: "Added", color: "green" }
  assert.deepEqual(rollbackAddedMailLabel([kept, added], added), [kept])
  assert.deepEqual(rollbackAddedMailLabel([kept], added), [kept])
})

test("failed label removals restore their original labels without replacing concurrent edits", () => {
  const removed = { id: "removed", name: "Removed", color: "blue" }
  const concurrent = { id: "concurrent", name: "Concurrent", color: "green" }
  assert.deepEqual(rollbackRemovedMailLabel([concurrent], [removed]), [concurrent, removed])
  assert.deepEqual(rollbackRemovedMailLabel([removed, concurrent], [removed]), [
    removed,
    concurrent,
  ])
})

test("failed global label deletion only restores links removed from each original query", () => {
  const client = new QueryClient()
  const a = { id: "a", name: "A", color: "blue" }
  const b = { id: "b", name: "B", color: "green" }
  const c = { id: "c", name: "C", color: "red" }
  const list = ["messages", "box"]
  const detail = ["message", "m", "folder", ""]
  const untouched = ["message", "m", "search", ""]
  const replaced = ["message", "m", "label", ""]
  const row = { id: "m", labels: [a, b] }
  client.setQueryData(list, { pages: [{ items: [{ id: "m", labels: [b, a] }] }] })
  client.setQueryData(detail, row)
  client.setQueryData(untouched, { id: "m", labels: [c] })
  client.setQueryData(replaced, row)
  const before = client.getQueryState(untouched)
  const rollback = removeCachedMailLabel(client, a.id)!
  assert.deepEqual(client.getQueryData(detail), { id: "m", labels: [b] })
  client.setQueryData(detail, { id: "m", labels: [c], isStarred: true })
  client.removeQueries({ queryKey: replaced })
  client.setQueryData(replaced, { id: "m", labels: [] })
  rollback()
  assert.deepEqual(client.getQueryData(detail), { id: "m", labels: [a, c], isStarred: true })
  assert.deepEqual(client.getQueryData(list), { pages: [{ items: [{ id: "m", labels: [b, a] }] }] })
  assert.equal(client.getQueryState(untouched), before)
  assert.deepEqual(client.getQueryData(replaced), { id: "m", labels: [] })
})

test("a replacement label with the same name survives a late global deletion failure", () => {
  const client = new QueryClient()
  const key = ["message", "m"]
  client.setQueryData(key, { id: "m", labels: [{ id: "old", name: "Important" }] })
  const rollback = removeCachedMailLabel(client, "old")!
  client.setQueryData(key, { id: "m", labels: [{ id: "new", name: "important" }] })
  const before = client.getQueryState(key)
  rollback()
  assert.equal(client.getQueryState(key), before)
})

test("replies join the current reader and reuse only fresh matching detail", async () => {
  const client = new QueryClient()
  const key = ["message", "id", "external", "account"]
  const row = { id: "id", mailboxId: "box", externalAccountId: "account" }
  const full = { ...rowFields, ...row, bodyText: "The complete original" }
  let calls = 0
  const observer = new QueryObserver(client, {
    queryKey: key,
    staleTime: 10000,
    queryFn: async () => {
      calls++
      return full
    },
  })
  const stop = observer.subscribe(() => {})
  assert.deepEqual(await activeComposeDetail(client, key, row), full)
  assert.deepEqual(await activeComposeDetail(client, key, row), full)
  assert.equal(calls, 1)
  for (const changes of [{ id: "other" }, { externalAccountId: "other" }, { mailboxId: "other" }]) {
    assert.equal(await activeComposeDetail(client, key, { ...row, ...changes }), undefined)
  }
  client.setQueryData(key, { ...row, snippet: "only the first 160 characters…" })
  assert.equal(await activeComposeDetail(client, key, row), undefined)
  const empty = { ...rowFields, ...row, snippet: "", hasAttachments: true }
  client.setQueryData(key, empty)
  assert.deepEqual(await activeComposeDetail(client, key, row), empty)
  await client.invalidateQueries({ queryKey: key, refetchType: "none" })
  assert.equal(await activeComposeDetail(client, key, row), undefined)
  client.setQueryData(key, full)
  stop()
  assert.equal(await activeComposeDetail(client, key, row), undefined)
  client.clear()
})

test("drafts and quotes distinguish missing bodies from empty messages", () => {
  assert.equal(usableComposeBody({ snippet: "" }), true)
  assert.equal(usableComposeBody({ snippet: "preview", bodyText: "full text" }), true)
  assert.equal(usableComposeBody({ snippet: "preview", bodyHtml: "<p>full</p>" }), true)
  assert.equal(usableComposeBody({ snippet: "preview", bodyText: "  " }), false)
  assert.equal(usableComposeBody({ snippet: "", bodyHtml: {} as string }), false)
})

test("failed reader refresh never supplies cached body for forwarding", async () => {
  const client = new QueryClient()
  const key = ["message", "id", "folder", ""]
  const row = { id: "id", mailboxId: "box" }
  client.setQueryData(key, { ...row, bodyText: "old" })
  const observer = new QueryObserver(client, {
    queryKey: key,
    retry: false,
    queryFn: async () => {
      throw new Error("denied")
    },
  })
  const stop = observer.subscribe(() => {})
  await assert.rejects(activeComposeDetail(client, key, row), /denied/)
  assert.equal(await activeComposeDetail(client, key, row), undefined)
  stop()
  client.clear()
})

for (const action of ["read", "clear", "bulk"] as const) {
  test(action + " batch restarts pre-write detail, thread and list loads", async () => {
    const client = new QueryClient()
    const keys = [
      ["message", "m", "folder", ""],
      ["message-thread", "m"],
      ["messages", "box"],
    ]
    let release!: () => void
    const gate = new Promise<void>((resolve) => {
      release = resolve
    })
    let written = false
    const stops = keys.map((queryKey) =>
      new QueryObserver(client, {
        queryKey,
        queryFn: async () => {
          const stale = !written
          if (stale) await gate
          return stale ? "old" : "updated"
        },
      }).subscribe(() => {})
    )
    const other = ["message", "other", "folder", ""]
    const schedules = ["scheduled-sends", "box"]
    client.setQueryData(other, {})
    client.setQueryData(schedules, {})
    written = true
    const refresh = refreshMailBatch(
      client,
      action,
      action === "clear" ? undefined : new Set(["m"])
    )
    release()
    await refresh
    for (const key of keys) assert.equal(client.getQueryData(key), "updated")
    assert.equal(client.getQueryState(other)?.isInvalidated, action === "clear")
    assert.equal(client.getQueryState(schedules)?.isInvalidated, action !== "read")
    for (const stop of stops) stop()
    client.clear()
  })
}

test("label changes supersede in-flight detail, list and aggregate label counts", async () => {
  const client = new QueryClient()
  const keys = [
    ["labels-all"],
    ["labels", "box"],
    ["message", "m", "folder", ""],
    ["messages", "__all_mailboxes__", "label"],
  ]
  let release!: () => void
  const gate = new Promise<void>((resolve) => {
    release = resolve
  })
  let count = 0
  const stops = keys.map((queryKey) =>
    new QueryObserver(client, {
      queryKey,
      queryFn: async () => {
        const snapshot = count
        if (!snapshot) await gate
        return snapshot
      },
    }).subscribe(() => {})
  )
  const other = ["message", "other", "folder", ""]
  client.setQueryData(other, {})
  count = 1
  const refresh = refreshMailLabels(client, { messageId: "m" })
  release()
  await refresh
  for (const key of keys) assert.equal(client.getQueryData(key), 1)
  assert.equal(client.getQueryState(other)?.isInvalidated, false)
  for (const stop of stops) stop()
  client.clear()
})

test("mailbox label edits invalidate aggregate caches and preserve unrelated mailbox lists", async () => {
  const client = new QueryClient()
  const aggregate = ["messages", "__all_mailboxes__", "label"]
  const local = ["messages", "box", "folder"]
  const other = ["messages", "other", "folder"]
  for (const key of [aggregate, local, other, ["labels-all"], ["labels", "other"]]) {
    client.setQueryData(key, {})
  }
  await refreshMailLabels(client, { mailboxId: "box", sidebarOnly: true })
  assert.ok(client.getQueryState(["labels-all"])?.isInvalidated)
  assert.equal(client.getQueryState(aggregate)?.isInvalidated, false)
  await refreshMailLabels(client, { mailboxId: "box" })
  assert.ok(client.getQueryState(aggregate)?.isInvalidated)
  assert.ok(client.getQueryState(local)?.isInvalidated)
  assert.equal(client.getQueryState(other)?.isInvalidated, false)
  assert.equal(client.getQueryState(["labels", "other"])?.isInvalidated, false)
  client.clear()
})

test("reader and compose details must match the requested message and account", () => {
  const expected = { id: "m", mailboxId: "box" }
  const external = { ...expected, externalAccountId: "account" }
  assert.ok(matchesMailDetail(expected, { id: "m" }))
  assert.ok(matchesMailDetail(external, external))
  for (const detail of [
    null,
    undefined,
    { id: "m" },
    { ...expected, id: "other" },
    { ...expected, mailboxId: "other" },
    external,
  ]) {
    assert.equal(matchesMailDetail(detail, expected), false)
  }
  assert.equal(matchesMailDetail(expected, external), false)
  assert.equal(matchesMailDetail({ ...external, externalAccountId: "second" }, external), false)
})

for (const field of ["isRead", "isStarred"] as const) {
  test(field + " retains the confirmation until a slower initial detail load settles", async () => {
    const client = new QueryClient()
    const revisions = new MailMutationRevisions()
    const flag = revisions.beginFlag("m:" + field, false)
    flag.settle(true)
    const queryKey = ["message", "m", "folder", ""]
    let resolve!: (row: { id: string; isRead?: boolean; isStarred?: boolean }) => void
    const promise = new Promise<{ id: string; isRead?: boolean; isStarred?: boolean }>((done) => {
      resolve = done
    })
    const detail = client.fetchQuery({ queryKey, queryFn: () => promise })
    const confirm = field === "isRead" ? confirmMailRead : confirmMailStar
    const confirmation = confirm(client, "m", true, flag.isCurrent).finally(flag.release)
    try {
      // Let the filter invalidations finish while the original detail is still in flight.
      await new Promise((done) => setImmediate(done))
      resolve({ id: "m", [field]: false })
      await Promise.all([confirmation, detail])
      assert.deepEqual(client.getQueryData(queryKey), { id: "m", [field]: true })
      assert.equal(flag.isCurrent(), false)
    } finally {
      client.clear()
    }
  })
}

test("a save supersedes slow draft loads in the submitted mailbox and aggregate only", async () => {
  const client = new QueryClient()
  const drafts = ["messages", "a", "folder", "Drafts"]
  const others = [
    ["messages", "a", "folder", "Inbox"],
    ["messages", "b", "folder", "Drafts"],
    ["messages", "b", "starred"],
    ["folders", "b"],
    ["message", "other", "folder"],
  ]
  const affected = [
    ["messages", "__all_mailboxes__", "folder", "Drafts"],
    ["messages", "a", "label"],
    ["message", "draft", "starred"],
    ["folders-all"],
    ["folders", "a"],
    ["mail-stats", "a"],
  ]
  for (const key of [...affected, ...others]) client.setQueryData(key, "cached")
  let release!: (value: string) => void
  const pending = new Promise<string>((resolve) => {
    release = resolve
  })
  let calls = 0
  const observer = new QueryObserver(client, {
    queryKey: drafts,
    queryFn: async () => (++calls === 1 ? pending : "saved"),
  })
  const unsubscribe = observer.subscribe(() => {})
  try {
    const refresh = refreshSavedDraft(client, "a", "draft")
    release("stale")
    await refresh
    assert.equal(observer.getCurrentResult().data, "saved")
    for (const key of affected) assert.equal(client.getQueryState(key)?.isInvalidated, true)
    for (const key of others) assert.equal(client.getQueryState(key)?.isInvalidated, false)
  } finally {
    unsubscribe()
  }
})

test("partial delivery supersedes pending queue, thread, sent and aggregate loads", async () => {
  const client = new QueryClient()
  const keys = [
    ["send-queue", { mailboxId: "a", limit: 1 }],
    ["messages", "a", "folder", "Sent"],
    ["message-thread", "original"],
    ["folders-all"],
    ["labels-all"],
  ]
  const detail = ["message", "original", "folder", ""]
  client.setQueryData(detail, { id: "original" })
  let release!: () => void
  const gate = new Promise<void>((resolve) => {
    release = resolve
  })
  let delivered = false
  const stops = keys.map((queryKey) =>
    new QueryObserver(client, {
      queryKey,
      queryFn: async () => {
        const count = delivered ? 1 : 0
        await gate
        return count
      },
    }).subscribe(() => {})
  )
  try {
    delivered = true
    const refresh = refreshMailDelivery(client)
    release()
    await refresh
    for (const key of keys) assert.equal(client.getQueryData(key), 1)
    assert.equal(client.getQueryState(detail)?.isInvalidated, false)
  } finally {
    stops.forEach((stop) => stop())
  }
})

for (const field of ["isRead", "isStarred"] as const) {
  test(field + " survives a failed reversal while an older body is still loading", async () => {
    const client = new QueryClient()
    const revisions = new MailMutationRevisions()
    const key = "m:" + field
    const confirm = field === "isRead" ? confirmMailRead : confirmMailStar
    const queryKey = ["message", "m", "folder", ""]
    let release!: () => void
    const gate = new Promise<void>((resolve) => {
      release = resolve
    })
    const detail = client.fetchQuery({
      queryKey,
      queryFn: async () => {
        await gate
        return { id: "m", [field]: false }
      },
    })
    const first = revisions.beginFlag(key, false, true)
    first.settle(true)
    const pending = confirm(client, "m", true, first.isCurrent).finally(first.release)
    const reversal = revisions.beginFlag(key, true, revisions.toggleFlag(key, true))
    const rollback = reversal.settle()
    const retry = rollback?.confirmed
      ? confirm(client, "m", rollback.value!, reversal.isCurrent)
      : Promise.resolve()
    release()
    await Promise.all([detail, pending, retry.finally(reversal.release)])
    assert.deepEqual(client.getQueryData(queryKey), { id: "m", [field]: true })
    assert.equal(revisions.toggleFlag(key, false), true)
  })
}

test("a late bulk result cannot leave an inactive pre-move page fresh", async () => {
  const client = new QueryClient()
  const queryKey = ["messages", "box", "folder", "Inbox"]
  client.setQueryData(queryKey, ["m"])
  let release!: () => void
  const gate = new Promise<void>((resolve) => {
    release = resolve
  })
  const pending = client.fetchQuery({
    queryKey,
    queryFn: async () => {
      await gate
      return ["m"]
    },
  })
  const settled = Promise.allSettled([pending])
  const refresh = refreshMailBatch(client, "bulk", new Set(["m"]))
  release()
  await Promise.all([settled, refresh])
  assert.equal(client.getQueryState(queryKey)?.isInvalidated, true)
  assert.deepEqual(
    await client.fetchQuery({ queryKey, queryFn: async () => [], staleTime: Infinity }),
    []
  )
})

test("fresh details follow an owned message across lists until invalidation", async () => {
  const client = new QueryClient({ defaultOptions: { queries: { staleTime: 10_000 } } })
  const box = { id: "box", userId: "user", status: "active" } as const
  let calls = 0
  const load = (view: string) =>
    client.fetchQuery({
      queryKey: mailDetailKey("m", view, "", box, "user"),
      queryFn: async () => ++calls,
    })
  assert.deepEqual(await Promise.all([load("folder"), load("starred")]), [1, 1])
  assert.equal(await load("label"), 1)
  await refreshMailLabels(client, { messageId: "m" })
  assert.equal(await load("folder"), 2)
  client.removeQueries({ queryKey: ["message", "m"] })
  assert.equal(await load("starred"), 3)
  client.clear()
})

test("detail reuse keeps shared, aggregate, disabled and external scopes separate", () => {
  const box = { id: "box", userId: "user", status: "active" } as const
  const owned = mailDetailKey("m", "folder", "", box, "user")
  for (const mailbox of [
    undefined,
    { ...box, access: "read" as const },
    { ...box, userId: "other" },
    { ...box, status: "disabled" as const },
  ]) {
    const folder = mailDetailKey("m", "folder", "", mailbox, "user")
    assert.notDeepEqual(folder, owned)
    assert.notDeepEqual(folder, mailDetailKey("m", "label", "", mailbox, "user"))
  }
  assert.notDeepEqual(owned, mailDetailKey("m", "folder", "", { ...box, id: "other" }, "user"))
  assert.notDeepEqual(owned, mailDetailKey("m", "folder", "", box, undefined))
  assert.notDeepEqual(
    mailDetailKey("m", "external", "a", box, "user"),
    mailDetailKey("m", "external", "b", box, "user")
  )
})

test("thread loads are shared by mailbox and conversation until invalidated", async () => {
  const client = new QueryClient({ defaultOptions: { queries: { staleTime: 10_000 } } })
  const first = { id: "a", mailboxId: "one", threadId: "t" }
  const next = { ...first, id: "b" }
  let calls = 0
  const load = (message: typeof first, owned = true) =>
    client.fetchQuery({
      queryKey: mailThreadKey(message, owned),
      queryFn: async () => ++calls,
    })
  assert.deepEqual(await Promise.all([load(first), load(next)]), [1, 1])
  assert.equal(await load(next), 1)
  assert.equal(await load({ ...next, mailboxId: "two" }), 2)
  assert.equal(await load({ ...next, threadId: "other" }), 3)
  assert.equal(await load(first, false), 4)
  assert.equal(await load(next, false), 5)
  await refreshMailDelivery(client)
  assert.equal(await load(next), 6)
  assert.equal(await load(first), 6)
  assert.equal(mailThreadKey(first, true)[0], "message-thread")
  for (const changes of [{ mailboxId: "" }, { threadId: "" }, { externalAccountId: "remote" }]) {
    assert.notDeepEqual(
      mailThreadKey({ ...first, ...changes }, true),
      mailThreadKey({ ...next, ...changes }, true)
    )
  }
})

test("a failed next page keeps visible flags editable without hiding the pagination error", async () => {
  const client = new QueryClient()
  const queryKey = ["messages", "box", "folder", "Inbox"]
  const first = { items: [{ id: "m", isRead: false, isStarred: false }], nextCursor: "more" }
  client.setQueryData(queryKey, { pages: [first], pageParams: [""] })
  const observer = new InfiniteQueryObserver(client, {
    queryKey,
    staleTime: Infinity,
    retry: false,
    initialPageParam: "",
    getNextPageParam: (page) => page.nextCursor,
    queryFn: async (): Promise<typeof first> => {
      throw new Error("unavailable")
    },
  })
  const stop = observer.subscribe(() => {})
  try {
    const failed = await observer.fetchNextPage()
    assert.equal(failed.isFetchNextPageError, true)
    await confirmMailRead(client, "m", true, () => true)
    await confirmMailStar(client, "m", true, () => true)
    const result = observer.getCurrentResult()
    assert.deepEqual(result.data?.pages[0].items, [{ id: "m", isRead: true, isStarred: true }])
    assert.equal(result.error, failed.error)
    assert.equal(result.dataUpdatedAt, failed.dataUpdatedAt)
    assert.equal(result.isFetchNextPageError, true)
    assert.equal(result.hasNextPage, true)
    const denied = await observer.refetch()
    assert.equal(denied.isRefetchError, true)
    await confirmMailRead(client, "m", false, () => true)
    assert.equal(observer.getCurrentResult().isRefetchError, true)
    assert.equal(observer.getCurrentResult().data, denied.data)
  } finally {
    stop()
    client.clear()
  }
})

test("the first sync handshake needs a catch-up only for data or requests predating it", async () => {
  const client = new QueryClient()
  const key = ["messages", "box", "folder", "Inbox"]
  const observer = new QueryObserver(client, { queryKey: key, enabled: false })
  const stop = observer.subscribe(() => {})
  let release!: () => void
  const gate = new Promise<void>((resolve) => {
    release = resolve
  })
  try {
    client.setQueryData(["me"], { id: "me" })
    client.setQueryData(["mail-external-accounts"], { items: [] })
    assert.equal(hasMailSyncSnapshot(client), false)
    const fetch = client.fetchQuery({
      queryKey: key,
      queryFn: async () => {
        await gate
        return { pages: [{ items: [] }], pageParams: [""] }
      },
    })
    assert.equal(hasMailSyncSnapshot(client), true)
    release()
    await fetch
    assert.equal(hasMailSyncSnapshot(client), true)
  } finally {
    release()
    stop()
    client.clear()
  }
})

for (const manual of [false, true]) {
  test(
    "sync replaces pre-event loads including aggregate counts and owned threads, manual=" + manual,
    async () => {
      const client = new QueryClient()
      const keys = [
        ["messages", "box"],
        ["message", "m", "folder", ""],
        ["message-thread", "owned", "box", "t"],
        ["external-messages", "a"],
        ["folders-all"],
        ["labels-all"],
        ["mail-notifications", "box"],
      ]
      const queue = ["send-queue", "box"]
      client.setQueryData(queue, {})
      let release!: () => void
      const gate = new Promise<void>((resolve) => {
        release = resolve
      })
      let synced = false
      const stops = keys.map((queryKey) =>
        new QueryObserver(client, {
          queryKey,
          queryFn: async () => {
            if (synced) return "current"
            await gate
            return "old"
          },
        }).subscribe(() => {})
      )
      try {
        synced = true
        const refresh = refreshSyncedMail(client, manual)
        release()
        await refresh
        for (const key of keys) assert.equal(client.getQueryData(key), "current")
        assert.equal(client.getQueryState(queue)?.isInvalidated, manual)
      } finally {
        for (const stop of stops) stop()
        client.clear()
      }
    }
  )
}

for (const newReply of [true, false]) {
  test(
    "draft saves refresh the owning thread and update singleton counts on creation, newReply=" +
      newReply,
    async () => {
      const client = new QueryClient()
      const thread = { id: "source", mailboxId: "box", threadId: "t" }
      const key = mailThreadKey(thread, true)
      const inbox = ["messages", "box", "folder", "Inbox"]
      const aggregate = ["messages", "__all_mailboxes__", "folder", "Inbox"]
      const unrelated = [
        mailThreadKey({ ...thread, threadId: "other" }, true),
        mailThreadKey({ ...thread, mailboxId: "other" }, true),
        ["messages", "other", "folder", "Inbox"],
      ]
      for (const list of [inbox, aggregate, ...unrelated]) client.setQueryData(list, {})
      let saved = false
      let release!: () => void
      const pending = new Promise<void>((resolve) => {
        release = resolve
      })
      const stop = new QueryObserver(client, {
        queryKey: key,
        queryFn: async () => {
          if (saved) return "new draft subject"
          await pending
          return "stale"
        },
      }).subscribe(() => {})
      try {
        saved = true
        const refresh = refreshSavedDraft(client, "box", "draft", { id: "t", newReply })
        release()
        await refresh
        assert.equal(client.getQueryData(key), "new draft subject")
        for (const list of [inbox, aggregate]) {
          assert.equal(client.getQueryState(list)?.isInvalidated, newReply)
        }
        for (const list of unrelated) assert.equal(client.getQueryState(list)?.isInvalidated, false)
      } finally {
        stop()
        client.clear()
      }
    }
  )
}

test("a reused thread must cover both readers and contain only unique local members of that mailbox", () => {
  const first = { ...rowFields, id: "a", mailboxId: "box", threadId: "thread" } as MailMessage
  const second = { ...first, id: "b" }
  const valid = { sourceId: first.id, items: [first, second] }
  assert.equal(mailThreadForReader(second, valid).items, valid.items)
  assert.equal(mailThreadForReader(second, valid).refetch, false)
  for (const items of [
    [first],
    [second],
    [first, second, first],
    [first, { ...second, mailboxId: "other" }],
    [first, { ...second, from: null as unknown as string }],
    [first, { ...second, externalAccountId: "remote" }],
    [first, { ...second, threadId: "other" }],
    [first, second, { ...first, id: " " }],
    [first, second, { ...first, id: "malformed/id" }],

    null,
  ]) {
    const result = { sourceId: first.id, items: items! }
    assert.deepEqual(mailThreadForReader(second, result), { items: [], refetch: true })
    if (items?.length === 1 && items[0] === first) continue
    assert.deepEqual(mailThreadForReader(first, result), { items: [], refetch: false })
  }
})

test("deleting an external account supersedes stale reads and preserves matching UIDs elsewhere", async () => {
  const client = new QueryClient()
  const lists = [["mail-external-accounts"], ["external-imap-accounts"]]
  const keys = (id: string) => [
    ["mail-external-folders", id],
    ["external-imap-folder-settings", id],
    ["external-messages", id, "INBOX"],
    mailDetailKey("uid", "external", id, undefined, undefined),
  ]
  const keep = [...keys("b"), ["message", "uid", "owned", "box", "user"]]
  const old = { items: [{ id: "a" }, { id: "b" }] }
  for (const key of [...lists, ...keys("a"), ...keep]) client.setQueryData(key, old)
  const before = keep.map((key) => client.getQueryState(key))
  const pending = Promise.allSettled(
    [...lists, ...keys("a")].map((queryKey) =>
      client.fetchQuery({ queryKey, queryFn: async () => old })
    )
  )
  removeCachedExternalAccount(client, "a")
  await pending
  for (const key of lists) assert.deepEqual(client.getQueryData(key), { items: [{ id: "b" }] })
  for (const key of keys("a")) assert.equal(client.getQueryState(key), undefined)
  keep.forEach((key, i) => assert.equal(client.getQueryState(key), before[i]))
  client.clear()
  removeCachedExternalAccount(client, "a")
  assert.equal(client.getQueryCache().getAll().length, 0)
})

test("revoking attachment access cannot reuse a shared detail with filenames or inline images", async () => {
  const client = new QueryClient({ defaultOptions: { queries: { staleTime: Infinity } } })
  const shared = {
    id: "box",
    userId: "owner",
    status: "active",
    access: "read",
    shareScope: "all",
  } as const
  const key = (box: typeof shared & { shareAllowsAttachments?: boolean }) =>
    mailDetailKey("m", "folder", "", box, "reader")
  const allowed = key({ ...shared, shareAllowsAttachments: true })
  const denied = key(shared)
  assert.equal(sharedAttachmentsAllowed(shared), false)
  assert.equal(sharedAttachmentsAllowed({ ...shared, shareAllowsAttachments: false }), false)
  assert.equal(sharedAttachmentsAllowed({ ...shared, shareAllowsAttachments: true }), true)
  assert.equal(sharedAttachmentsAllowed({ access: "owner" }), true)
  client.setQueryData(allowed, {
    id: "m",
    attachments: [{ filename: "private.png", contentId: "cid" }],
  })
  assert.deepEqual(denied, key({ ...shared, shareAllowsAttachments: false }))
  assert.equal(client.getQueryData(denied), undefined)
  const withoutFiles = await client.fetchQuery({
    queryKey: denied,
    queryFn: async () => ({ id: "m", attachments: [] }),
  })
  assert.deepEqual(withoutFiles.attachments, [])
  const restricted = { ...shared, shareScope: "custom" as const }
  assert.notDeepEqual(denied, mailDetailKey("m", "folder", "", restricted, "reader"))
  client.clear()
})

test("shared list and thread caches follow the current reader and share scope", () => {
  const client = new QueryClient()
  const mailbox = {
    id: "box",
    userId: "owner",
    status: "active",
    access: "read",
    shareScope: "all",
  } as const
  const message = { id: "m", mailboxId: "box", threadId: "t" }
  const scope = mailShareScope(mailbox, "reader")
  assert.ok(scope)
  assert.equal(mailShareScope({ ...mailbox, access: "owner" }, "owner"), undefined)
  const keys = (suffix: string | undefined) => [
    ["messages", "box", "folder", "Inbox", "", "", 20, "all", suffix],
    mailThreadKey(message, false, suffix),
    ["mail-notifications", "box", suffix],
  ]
  for (const key of keys(scope)) client.setQueryData(key, { items: [message] })
  for (const next of [
    mailShareScope(mailbox, "other"),
    mailShareScope({ ...mailbox, shareScope: "custom" }, "reader"),
    mailShareScope({ ...mailbox, shareIncludesStarred: true }, "reader"),
  ]) {
    for (const key of keys(next)) assert.equal(client.getQueryData(key), undefined)
  }
  for (const key of keys(mailShareScope({ ...mailbox }, "reader")))
    assert.ok(client.getQueryData(key))
  client.clear()
})

for (const prefix of ["messages", "external-messages"]) {
  test(prefix + " rebuilds cursors only through the visible page on sync", async () => {
    const client = new QueryClient()
    const queryKey = [prefix, "box"]
    const requests: string[] = []
    let version = "old"
    const observer = new InfiniteQueryObserver(client, {
      queryKey,
      initialPageParam: "",
      meta: { mailPageIndex: 1 },
      queryFn: async ({ pageParam }) => {
        requests.push(pageParam)
        const id = pageParam || version
        return { items: [{ id }], nextCursor: id + "+" }
      },
      getNextPageParam: (page) => page.nextCursor,
    })
    const stop = observer.subscribe(() => {})
    try {
      await observer.refetch()
      for (let i = 0; i < 7; i++) await observer.fetchNextPage()
      assert.equal(requests.length, 8)
      requests.length = 0
      version = "new"
      await refreshSyncedMail(client)
      assert.deepEqual(requests, ["", "new+"])
      assert.deepEqual(observer.getCurrentResult().data?.pageParams, ["", "new+"])
      const next = await observer.fetchNextPage()
      assert.deepEqual(next.data?.pages[2].items, [{ id: "new++" }])
      assert.deepEqual(requests, ["", "new+", "new++"])
      stop()
      await refreshSyncedMail(client)
      assert.equal(client.getQueryState(queryKey)?.isInvalidated, true)
      assert.deepEqual(client.getQueryData<typeof next.data>(queryKey)?.pageParams, [""])
      assert.equal(requests.length, 3)
    } finally {
      stop()
      client.clear()
    }
  })
}

test("single-message label rollbacks preserve different list and reader snapshots", () => {
  const client = new QueryClient()
  const a = { id: "a", name: "A", color: "red" }
  const b = { id: "b", name: "B", color: "green" }
  const c = { id: "c", name: "C", color: "blue" }
  const list = ["messages", "box"]
  const detail = ["message", "m", "owned"]
  const other = { id: "other", labels: [a] }
  const data = { pages: [{ items: [{ id: "m", labels: [b] }, other] }] }
  client.setQueryData(list, data)
  client.setQueryData(detail, { id: "m", labels: [a, b] })
  const before = client.getQueryState(detail)
  const undoAdd = addCachedMailLabel(client, "m", a)
  assert.deepEqual(client.getQueryData<typeof data>(list)?.pages[0].items[0].labels, [b, a])
  addCachedMailLabel(client, "m", c)
  undoAdd()
  assert.deepEqual(client.getQueryData<typeof data>(list)?.pages[0].items[0].labels, [b, c])
  assert.deepEqual(client.getQueryData(detail), { id: "m", labels: [a, b, c] })
  assert.equal(client.getQueryState(detail)?.dataUpdateCount, before!.dataUpdateCount + 1)
  const untouched = client.getQueryState(list)
  const undoRemove = removeCachedMailLabel(client, a.id, "m")!
  assert.deepEqual(client.getQueryData(detail), { id: "m", labels: [b, c] })
  undoRemove()
  assert.deepEqual(client.getQueryData(detail), { id: "m", labels: [a, b, c] })
  assert.equal(client.getQueryState(list), untouched)
  assert.equal(client.getQueryData<typeof data>(list)?.pages[0].items[1], other)
})

test("late add failure preserves replacement labels and rebuilt queries", () => {
  const client = new QueryClient()
  const key = ["message", "m"]
  const a = { id: "a", name: "A", color: "red" }
  client.setQueryData(key, { id: "m", labels: [] })
  const undo = addCachedMailLabel(client, "m", a)
  const replaced = { id: "m", labels: [{ ...a, id: "new" }] }
  client.setQueryData(key, replaced)
  undo()
  assert.deepEqual(client.getQueryData(key), replaced)
  client.removeQueries({ queryKey: key })
  const restored = { id: "m", labels: [a] }
  client.setQueryData(key, restored)
  undo()
  assert.deepEqual(client.getQueryData(key), restored)
})

test("rollback reads one cache snapshot and skips page indexing on a matching detail", () => {
  const client = new QueryClient()
  const cache = client.getQueryCache()
  const all = cache.getAll.bind(cache)
  let snapshots = 0
  cache.getAll = () => {
    snapshots++
    return all()
  }
  let pageReads = 0
  const row = { id: "m", subject: "summary" }
  client.setQueryData(["external-messages", "remote"], {
    pages: [
      {
        get items() {
          pageReads++
          return [row]
        },
      },
    ],
  })
  const detail = { id: "m", subject: "detail" }
  client.setQueryData(["message", "m", "external", "other"], { ...detail, subject: "other" })
  client.setQueryData(["message", "m", "external", "remote"], detail)
  snapshots = 0
  pageReads = 0
  assert.equal(cachedMailMessage(client, "m", "remote"), detail)
  assert.equal(pageReads, 0)
  assert.equal(snapshots, 1)
  assert.equal(cachedMailMessage(client, "absent"), undefined)
  assert.equal(snapshots, 2)
  assert.equal(pageReads, 1)
  client.clear()
})

for (const field of ["isRead", "isStarred"] as const) {
  test(field + " rolls back each original query independently across a failed burst", () => {
    for (const targets of [[true], [true, false], [true, false, true]]) {
      const client = new QueryClient()
      const revisions = new MailMutationRevisions()
      const list = ["messages", "box"]
      const detail = ["message", "m", "owned", "box"]
      const other = ["message", "m", "folder", "box"]
      const row = { id: "m", [field]: false }
      client.setQueryData(list, { pages: [{ items: [row] }] })
      client.setQueryData(detail, { ...row, [field]: true })
      client.setQueryData(other, row)
      const writes = targets.map((target) => {
        const flag = revisions.beginFlag("m:" + field, true, target)
        const undo = applyOptimisticMailFlag(client, "m", field, target, flag.snapshots)
        return { flag, undo }
      })
      const latest = targets.at(-1)!
      assert.equal(cachedMailMessage(client, "m")?.[field], latest)
      patchMailCache(client, (message) => ({ ...message, subject: "edited" }), "m")
      client.removeQueries({ queryKey: other, exact: true })
      const replacement = { id: "m", [field]: latest, subject: "new" }
      client.setQueryData(other, replacement)
      for (const { flag, undo } of writes) {
        const result = flag.settle()
        if (result && !result.confirmed) undo()
      }
      assert.deepEqual(client.getQueryData(other), replacement)
      assert.deepEqual(client.getQueryData(detail), { id: "m", [field]: true, subject: "edited" })
      assert.deepEqual(client.getQueryData(list), {
        pages: [{ items: [{ ...row, subject: "edited" }] }],
      })
      client.clear()
    }
  })
}

test("disabled readers ignore late query successes even when the observer retains data", async () => {
  const client = new QueryClient()
  const row = { id: "m", isRead: false }
  const options = { queryKey: ["message", "m"], queryFn: async () => row }
  const observer = new QueryObserver(client, options)
  const stop = observer.subscribe(() => {})
  try {
    const pending = observer.refetch()
    observer.setOptions({ ...options, enabled: false })
    await pending
    const result = observer.getCurrentResult()
    assert.equal(result.status, "success")
    assert.equal(result.data, row)
    assert.equal(readableMailData(false, result), undefined)
    assert.equal(readableMailData(true, result), row)
    const failed = { ...result, isError: true }
    assert.equal(readableMailData(true, failed), undefined)
    const nextFailed = { ...failed, isFetchNextPageError: true }
    assert.equal(readableMailData(true, nextFailed), row)
    assert.equal(readableMailData(false, nextFailed), undefined)
  } finally {
    stop()
    client.clear()
  }
})

test("read changes follow local threads across readers and roll back independently", async () => {
  const client = new QueryClient()
  const first = { ...rowFields, id: "a", mailboxId: "box", threadId: "t", isRead: false }
  const second = { ...first, id: "b" }
  const key = mailThreadKey(first, true)
  const thread = { sourceId: "a", items: [first, second] }
  client.setQueryData(key, thread, { updatedAt: 42 })
  const sharedKey = mailThreadKey(second, false, "shared")
  const shared = { sourceId: "b", items: [{ ...first, isRead: true }, second] }
  client.setQueryData(sharedKey, shared)
  const read = () => client.getQueryData<typeof thread>(key)!
  const undo = applyOptimisticMailFlag(client, "a", "isRead", true, new WeakMap())
  assert.equal(
    mailThreadForReader(second as MailMessage, read() as { sourceId: string; items: MailMessage[] })
      .items[0].isRead,
    true
  )
  assert.equal(read().items[1], second)
  assert.equal(client.getQueryState(key)?.dataUpdatedAt, 42)
  undo()
  assert.equal(read().items[0].isRead, false)
  assert.equal(client.getQueryData(sharedKey), shared)
  await confirmMailRead(client, "a", true, () => true, "remote")
  assert.equal(read().items[0].isRead, false)
  await confirmMailRead(client, "a", true, () => true)
  assert.equal(read().items[0].isRead, true)
  assert.equal(read().sourceId, "a")
})

test("late conversation membership survives mark-read with the confirmed flag and fresh summary", async () => {
  const client = new QueryClient()
  const first = { ...rowFields, id: "a", mailboxId: "box", threadId: "t", isRead: false }
  const second = { ...first, id: "b" }
  const queryKey = mailThreadKey(first, true)
  const thread = { sourceId: "a", items: [first, second] }
  let release!: () => void
  const gate = new Promise<void>((resolve) => {
    release = resolve
  })
  const pending = client.fetchQuery({
    queryKey,
    queryFn: async () => {
      await gate
      return thread
    },
  })
  const confirmed = confirmMailRead(client, "a", true, () => true)
  release()
  await Promise.all([pending, confirmed])
  const result = client.getQueryData<typeof thread>(queryKey)!
  assert.deepEqual(result.items, [{ ...first, isRead: true }, second])
  await assert.rejects(
    client.fetchQuery({
      queryKey,
      queryFn: async () => {
        throw Error("denied")
      },
      retry: false,
    })
  )
  const rejected = client.getQueryState(queryKey)
  await confirmMailRead(client, "a", false, () => true)
  assert.equal(client.getQueryState(queryKey), rejected)
  assert.equal(rejected?.status, "error")
})

test("ordinary, aggregate and direct IMAP pages validate identities before enabling row actions", () => {
  const row = {
    ...rowFields,
    id: "mail_1",
    mailboxId: "box",
    folder: "Inbox",
    from: "",
    subject: "",
    isRead: false,
    isStarred: true,
  } as MailMessage
  const page = { items: [row], nextCursor: "next" }
  assert.equal(checkedMailPage(page, "", "box"), page)
  const aggregate = { items: [row, { ...row, id: "mail_2", mailboxId: "other" }] }
  assert.equal(checkedMailPage(aggregate, ""), aggregate)
  assert.throws(() => checkedMailPage(aggregate, "", "box"))
  const remote = { items: [{ ...row, externalAccountId: "imap" }] }
  assert.equal(checkedMailPage(remote, "", "box", "imap"), remote)
  assert.throws(() => checkedMailPage(remote, "", "box", "other"))
  assert.throws(() => checkedMailPage(remote, "", "box"))
  assert.throws(() => checkedMailPage(page, "", "box", "imap"))
  assert.throws(() => checkedMailPage(page, "next"))
  for (const bad of [
    null,
    row,
    { ...row, id: ".." },
    { ...row, id: "bad/path" },
    { ...row, id: "m?query" },
    { ...row, id: "b", mailboxId: "" },
    { ...row, id: "b", isRead: null },
  ]) {
    assert.throws(() => checkedMailPage({ items: [row, bad as typeof row] }, ""))
  }
})

test("thread unread state follows optimistic reads, rollback and late successful loads", async () => {
  const client = new QueryClient()
  const first = { ...rowFields, id: "a", mailboxId: "box", threadId: "t" } as MailMessage
  const second = { ...first, id: "b" }
  const initial = { sourceId: "a", items: [first, second] }
  const key = mailThreadKey(first, true)
  client.setQueryData(key, initial, { updatedAt: 123 })
  const current = () => client.getQueryData<typeof initial>(key)!
  const rollback = applyOptimisticMailFlag(client, "a", "isRead", true, new WeakMap())
  assert.equal(current().items[0].isRead, true)
  assert.equal(current().items[1], second)
  assert.equal(current().sourceId, "a")
  assert.equal(client.getQueryState(key)?.dataUpdatedAt, 123)
  rollback()
  assert.deepEqual(current(), initial)
  await confirmMailRead(client, "a", true, () => true, "remote")
  assert.deepEqual(current(), initial)
  let resolve!: (result: typeof initial) => void
  const load = client.fetchQuery({
    queryKey: key,
    queryFn: () =>
      new Promise<typeof initial>((done) => {
        resolve = done
      }),
  })
  const write = confirmMailRead(client, "b", true, () => true)
  resolve(initial)
  await Promise.all([write, load])
  assert.deepEqual(mailThreadForReader(second, current()).items, [
    first,
    { ...second, isRead: true },
  ])
  await assert.rejects(
    client.fetchQuery({
      queryKey: key,
      queryFn: async () => {
        throw new Error("access revoked")
      },
    })
  )
  await confirmMailRead(client, "a", true, () => true)
  assert.equal(client.getQueryState(key)?.status, "error")
  assert.equal(current().items[0].isRead, false)
  client.clear()
})

for (const [field, match, inverse, confirm] of [
  ["read", "read", "unread", confirmMailRead],
  ["star", "starred", "unstarred", confirmMailStar],
] as const) {
  test(field + " rechecks structured searches even when the changed row was absent", async () => {
    const client = new QueryClient({ defaultOptions: { queries: { staleTime: Infinity } } })
    const list = (q: string) => ["messages", "box", "folder", "Inbox", "", q, 30, "all"]
    const imported = ["external-messages", "account", "INBOX", "is:" + inverse, 30, "all", "local"]
    const direct = [...imported.slice(0, -1), "remote"]
    const active = list('from:team　-IS:" ' + inverse.toUpperCase() + ' "')
    const inactive = [
      "messages",
      "__all_mailboxes__",
      "label",
      "",
      "all:team",
      "is:" + match,
      30,
      "all",
    ]
    const unchanged = [
      direct,
      list('"is:' + match + '"'),
      list('subject:"x is:' + match + ' y"'),
      list("is:" + match + "ing"),
      list(field === "read" ? "is:starred" : "is:unread"),
    ]
    const empty = { pages: [{ items: [], totalCount: 0 }], pageParams: [""] }
    const result = { pages: [{ items: [{ id: "new" }], totalCount: 1 }], pageParams: [""] }
    for (const key of [imported, inactive, ...unchanged]) client.setQueryData(key, empty)
    let requests = 0
    const stop = new QueryObserver(client, {
      queryKey: active,
      initialData: empty,
      queryFn: async () => {
        requests++
        return result
      },
    }).subscribe(() => {})
    try {
      await confirm(client, "new", true, () => true)
      assert.equal(requests, 1)
      assert.deepEqual(client.getQueryData(active), result)
      for (const key of [imported, inactive])
        assert.equal(client.getQueryState(key)?.isInvalidated, true)
      for (const key of unchanged) assert.equal(client.getQueryState(key)?.isInvalidated, false)
    } finally {
      stop()
      client.clear()
    }
  })
}

for (const field of ["isRead", "isStarred"] as const) {
  test(
    field + " confirmation preserves the flag and other changes from overlapping probes",
    async () => {
      const client = new QueryClient()
      const key = (account: string) => [
        "external-messages",
        account,
        "INBOX",
        "",
        30,
        "all",
        "remote",
      ]
      const row = { id: "uid", receivedAt: "2026-01-01", [field]: false }
      const page = { items: [row] }
      const data = { pages: [page], pageParams: [""] }
      const visible = (account: string) => client.getQueryData<typeof data>(key(account))!.pages[0]
      for (const id of ["a", "b"]) client.setQueryData(key(id), data)
      applyOptimisticMailFlag(client, "uid", field, true, new WeakMap(), "a")
      assert.equal(visible("a").items[0][field], true)
      let release!: () => void
      const gate = new Promise<void>((resolve) => {
        release = resolve
      })
      const probe = (id: string) =>
        probeMailPages(client, {
          queryKey: key(id),
          signal: new AbortController().signal,
          pageIndex: 0,
          onStart: () => {},
          loadPage: async () => {
            await gate
            return { ...page, totalCount: 1 }
          },
        })
      const overlapping = [probe("a"), probe("b")]
      const confirm = field === "isRead" ? confirmMailRead : confirmMailStar
      await confirm(client, "uid", true, () => true, "a")
      release()
      await Promise.all(overlapping)
      assert.deepEqual(visible("b"), { ...page, totalCount: 1 })
      assert.deepEqual(visible("a"), { items: [{ ...row, [field]: true }], totalCount: 1 })
      await probe("a")
      assert.deepEqual(visible("a"), { ...page, totalCount: 1 })
      client.clear()
    }
  )
}

for (const prefix of ["messages", "external-messages"]) {
  test(prefix + " keeps a failed flag rollback when a later page arrives", async () => {
    const client = new QueryClient()
    const queryKey = [prefix, "box"]
    const row = { id: "first", receivedAt: "2026-02-02", isStarred: false, isRead: false }
    let release!: () => void
    const gate = new Promise<void>((resolve) => {
      release = resolve
    })
    let first = row
    const observer = new InfiniteQueryObserver(client, {
      queryKey,
      structuralSharing: mailPageSharing(client, queryKey),
      initialPageParam: "",
      getNextPageParam: (page: { items: (typeof row)[]; nextCursor: string }) =>
        page.nextCursor || undefined,
      queryFn: async ({ pageParam }) => {
        if (!pageParam) return { items: [first], nextCursor: "more" }
        await gate
        return { items: [{ ...row, id: "second" }], nextCursor: "" }
      },
    })
    const stop = observer.subscribe(() => {})
    try {
      await observer.refetch()
      const rollback = applyOptimisticMailFlag(client, row.id, "isStarred", true, new WeakMap())
      assert.equal(observer.getCurrentResult().data?.pages[0].items[0].isStarred, true)
      const next = observer.fetchNextPage()
      rollback()
      patchMailCache(client, (item) => ({ ...item, isRead: true }), row.id)
      const current = observer.getCurrentResult().data!.pages[0]
      assert.deepEqual(current.items, [{ ...row, isRead: true }])
      release()
      const result = await next
      assert.deepEqual(result.data?.pageParams, ["", "more"])
      assert.equal(result.data?.pages[1].items[0].id, "second")
      assert.equal(result.data?.pages[0], current)
      first = { ...row, isStarred: true }
      const refreshed = await observer.refetch()
      assert.deepEqual(refreshed.data?.pages[0].items, [first])
    } finally {
      release()
      stop()
      client.clear()
    }
  })
}

test("restored tasks require unique mailbox-scoped IDs, valid recipients and advancing cursors", () => {
  const time = "2026-01-01T00:00:00Z"
  const common = {
    id: "task",
    mailboxId: "box",
    status: "failed",
    subject: "Invoice",
    createdAt: time,
    updatedAt: time,
  } as const
  const queued: SendQueueItem = {
    ...common,
    source: "webmail",
    recipients: [],
    attemptCount: 1,
    maxAttempts: 3,
  }
  const scheduled: ScheduledSend = { ...common, to: [], snippet: "", sendAt: time }
  const queue = { items: [queued], nextCursor: "more" }
  const schedules = { items: [scheduled] }
  assert.equal(checkedSendQueue(queue, "box", ["first"]), queue)
  assert.equal(checkedScheduledSends(schedules, "box"), schedules)
  for (const change of [
    { mailboxId: "other" },
    { id: "wrong/id" },
    { id: ".." },
    { status: "unknown" },
  ]) {
    assert.throws(() =>
      checkedSendQueue({ items: [{ ...queued, ...change } as SendQueueItem] }, "box", [])
    )
    assert.throws(() =>
      checkedScheduledSends({ items: [{ ...scheduled, ...change } as ScheduledSend] }, "box")
    )
  }
  assert.throws(() => checkedSendQueue({ items: [queued, queued] }, "box", []))
  assert.throws(() => checkedScheduledSends({ items: [scheduled, scheduled] }, "box"))
  assert.throws(() =>
    checkedScheduledSends({ items: [{ ...scheduled, to: [null as unknown as string] }] }, "box")
  )
  assert.throws(() => checkedSendQueue(queue, "box", ["more", "other"]))
  assert.throws(() => checkedSendQueue({ ...queue, total: -1 }, "box", []))
  assert.throws(() =>
    checkedSendQueue(
      { items: [{ ...queued, retryable: "false" as unknown as boolean }] },
      "box",
      []
    )
  )
})

test("a broken inactive list cannot block reads, flag rollbacks or label edits elsewhere", async () => {
  const client = new QueryClient()
  const active = ["messages", "box", "folder", "Inbox"]
  const row = { ...rowFields, id: "m", mailboxId: "box" }
  const broken = [
    { pages: [{ items: [null] }] },
    { pages: [null] },
    { pages: [{ items: "not an array" }] },
    { pages: {} },
    { pages: [{ items: [{ ...row, labels: [null] }] }] },
  ]
  const keys = broken.map((_, i) => ["messages", "box", "folder", "cached-" + i])
  keys.forEach((key, i) => client.setQueryData(key, broken[i]))
  const page = { pages: [{ items: [row] }], pageParams: [""] }
  client.setQueryData(active, page)
  assert.equal(cachedMailMessage(client, "m"), row)
  const rollback = applyOptimisticMailFlag(client, "m", "isRead", true, new WeakMap())
  assert.equal(cachedMailMessage(client, "m")?.isRead, true)
  const undoLabel = addCachedMailLabel(client, "m", { id: "label", name: "Work", color: "" })
  assert.equal(cachedMailMessage(client, "m")?.labels?.length, 1)
  rollback()
  undoLabel()
  assert.equal(cachedMailMessage(client, "m")?.isRead, false)
  assert.equal(cachedMailMessage(client, "m")?.labels?.length, 0)
  removeCachedMailLabel(client, "label")
  keys.forEach((key, i) => assert.equal(client.getQueryData(key), broken[i]))
  client.clear()
})

test("a cursor cycle during append cannot reactivate the observer's previous search result", async () => {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  const queryKey = ["messages", "box", "folder", "Inbox"]
  let cycle = true
  const page = (id: string, nextCursor: string) => ({
    items: [{ ...rowFields, id, mailboxId: "box" } as MailMessage],
    nextCursor,
  })
  const source = checkedMailPages(async (cursor) => {
    if (!cursor) return page("first", "A")
    if (cursor === "A") return page("second", "B")
    return page("third", cycle ? "A" : "")
  }, "box")
  const observer = new InfiniteQueryObserver(client, {
    queryKey,
    initialPageParam: "",
    select: source.select,
    queryFn: ({ pageParam, signal }) => source.loadPage(pageParam, signal),
    getNextPageParam: source.nextPageParam,
  })
  const stop = observer.subscribe(() => {})
  try {
    await observer.refetch()
    const second = await observer.fetchNextPage()
    assert.equal(readableMailData(true, second)?.pages.length, 2)
    const invalid = await observer.fetchNextPage()
    assert.equal(invalid.isError, true)
    assert.equal(invalid.hasNextPage, false)
    assert.equal(readableMailData(true, invalid), undefined)
    cycle = false
    const recovered = await observer.refetch()
    assert.equal(readableMailData(true, recovered)?.pages.length, 3)
    const pages = recovered.data!.pages
    for (const pageParams of [
      ["", "A"],
      ["", "B", "A"],
      ["", "A", "A"],
    ]) {
      assert.throws(() => source.select({ pages, pageParams }))
    }
  } finally {
    stop()
    client.clear()
  }
})

for (const saved of [false, true]) {
  test("a concurrent star cannot cancel unread search reconciliation, saved=" + saved, async () => {
    const client = new QueryClient()
    const queryKey = ["messages", "box", "folder", "Inbox", "", "is:unread", 30, "all"]
    const rows = ["opened", "other"].map((id) => ({ id, isRead: false, isStarred: false }))
    const initial = { pages: [{ items: rows, totalCount: 2 }], pageParams: [""] }
    let resolve!: () => void
    const promise = new Promise<void>((done) => {
      resolve = done
    })
    const observer = new QueryObserver(client, {
      queryKey,
      initialData: initial,
      staleTime: Infinity,
      queryFn: async () => {
        await promise
        return { pages: [{ items: [rows[1]], totalCount: 1 }], pageParams: [""] }
      },
    })
    const stop = observer.subscribe(() => {})
    try {
      const read = confirmMailRead(client, "opened", true, () => true)
      assert.ok(observer.getCurrentResult().isFetching)
      await cancelMailRefreshes(client, "other")
      const rollback = applyOptimisticMailFlag(client, "other", "isStarred", true, new WeakMap())
      const star = saved ? confirmMailStar(client, "other", true, () => true) : rollback()
      resolve()
      await Promise.all([read, star])
      assert.deepEqual(observer.getCurrentResult().data?.pages, [
        { items: [{ ...rows[1], isStarred: saved }], totalCount: 1 },
      ])
      assert.equal(client.getQueryState(queryKey)?.isInvalidated, false)
    } finally {
      resolve()
      stop()
      client.clear()
    }
  })
}

for (const [filter, field, confirm] of [
  ["unread", "isRead", confirmMailRead],
  ["starred", "isStarred", confirmMailStar],
] as const) {
  test("local writes leave an in-flight direct IMAP " + filter + " search alone", async () => {
    const client = new QueryClient()
    const key = ["external-messages", "a", "INBOX", "invoice", 30, filter, "remote", "scope"]
    const detail = mailDetailKey("m", "external", "a", undefined, "user", "scope", "remote")
    const row = { id: "m", isRead: false, isStarred: false }
    const page = { pages: [{ items: [row] }], pageParams: [""] }
    client.setQueryData(detail, row)
    client.setQueryData(key, page)
    let release!: () => void
    const gate = new Promise<void>((done) => {
      release = done
    })
    let aborted = false
    const load = client.fetchQuery({
      queryKey: key,
      queryFn: async ({ signal }) => {
        signal.addEventListener("abort", () => {
          aborted = true
        })
        await gate
        return page
      },
    })
    const settled = Promise.allSettled([load])
    try {
      const write = confirm(client, "different-local-id", true, () => true)
      release()
      await Promise.all([write, settled])
      assert.equal(aborted, false)
      assert.equal(client.getQueryState(key)?.isInvalidated, false)
      assert.equal(cachedMailMessage(client, "m"), undefined)
      applyOptimisticMailFlag(client, "m", field, true, new WeakMap())
      await confirm(client, "m", true, () => true)
      assert.equal(client.getQueryData(key), page)
      assert.equal(client.getQueryData(detail), row)
      await confirm(client, "m", true, () => true, { id: "a", scope: "scope" })
      assert.equal(client.getQueryState(key)?.isInvalidated, true)
      assert.deepEqual(client.getQueryData(detail), { ...row, [field]: true })
    } finally {
      release()
      client.clear()
    }
  })
}

test("mixed search flags share one invalidation scan when no results are mounted", async (t) => {
  const client = new QueryClient()
  const cache = client.getQueryCache()
  const getAll = t.mock.method(cache, "getAll")
  const term = 'subject:"is:read" -IS:"unread" is:starred'
  const local = ["messages", "box", "folder", "Inbox", "", term, 30, "all"]
  const imported = ["external-messages", "imap", "INBOX", term, 30, "all", "local"]
  const direct = [...imported.slice(0, -1), "remote"]
  const quoted = [...local.slice(0, 5), 'subject:"is:read is:starred"', 30, "all"]
  try {
    for (const confirm of [confirmMailRead, confirmMailStar]) {
      for (const key of [local, imported, direct, quoted]) {
        client.setQueryData(key, { pages: [{ items: [] }], pageParams: [""] })
      }
      getAll.mock.resetCalls()
      await confirm(client, "absent", true, () => true)
      // 行补丁、在途请求和失效处理各取一次快照。
      assert.equal(getAll.mock.callCount(), 3)
      for (const key of [local, imported])
        assert.equal(client.getQueryState(key)?.isInvalidated, true)
      for (const key of [direct, quoted])
        assert.equal(client.getQueryState(key)?.isInvalidated, false)
    }
  } finally {
    client.clear()
  }
})

test("a verified thread index still checks reader, origin and ownership on every hit", () => {
  const first = { ...rowFields, id: "first", mailboxId: "box", threadId: "t" } as MailMessage
  let checks = 0
  const second = {
    ...first,
    id: "second",
    get from() {
      checks++
      return first.from
    },
  }
  const items = [first, second]
  const thread = { sourceId: first.id, items }
  const client = new QueryClient()
  const key = mailThreadKey(first, true)
  client.setQueryData(key, thread)
  try {
    // A patch-only lookup must not bypass the first full validation.
    patchMailCache(client, () => assert.fail(), "missing")
    checks = 0
    assert.equal(mailThreadForReader(first, thread).items, items)
    assert.equal(checks, 1)
    assert.equal(mailThreadForReader(second, thread).items, items)
    for (const changes of [
      { mailboxId: "other" },
      { threadId: "different" },
      { id: "unknown" },
      { externalAccountId: "remote" },
    ]) {
      assert.deepEqual(mailThreadForReader({ ...first, ...changes }, thread).items, [])
    }
    assert.deepEqual(mailThreadForReader(second, { sourceId: "absent", items }), {
      items: [],
      refetch: true,
    })
    assert.equal(checks, 1)
    const replaced = [first, { ...second, mailboxId: "other" }]
    assert.deepEqual(mailThreadForReader(first, { sourceId: first.id, items: replaced }).items, [])
    patchMailCache(client, (row) => ({ ...row, isRead: true }), second.id)
    const updated = client.getQueryData<typeof thread>(key)!
    assert.equal(updated.items[0], first)
    assert.equal(updated.items[1].isRead, true)
    assert.equal(second.isRead, false)
    assert.equal(mailThreadForReader(second, updated).items, updated.items)
  } finally {
    client.clear()
  }
})

test("a partial ID index patches both duplicate rows and leaves missing thread members alone", () => {
  const client = new QueryClient()
  const list = ["messages", "box"]
  const thread = ["message-thread", "m"]
  const row = { id: "m", isRead: false }
  const page = { pages: [{ items: [row, { ...row }] }], pageParams: [""] }
  const broken = { items: [row, null] }
  client.setQueryData(list, page)
  client.setQueryData(thread, broken)
  patchMailCache(client, (message) => ({ ...message, isRead: true }), "m")
  assert.deepEqual(
    client.getQueryData<typeof page>(list)?.pages[0].items.map((item) => item.isRead),
    [true, true]
  )
  assert.equal(client.getQueryData(thread), broken)
  client.clear()
})

test("message label changes refetch the originating mailbox and aggregate, even after navigation", async () => {
  const client = new QueryClient({ defaultOptions: { queries: { staleTime: Infinity } } })
  const affected = [
    ["labels", "box"],
    ["labels-all"],
    ["messages", "box", "folder"],
    ["messages", "__all_mailboxes__", "label"],
    ["external-messages", "imported", "inbox", "has:label", 30, "all", "local"],
    ["message", "m", "owned", "box"],
  ]
  const unrelated = [
    ["labels", "other"],
    ["messages", "other", "starred"],
    ["message", "other", "owned", "box"],
    ["external-messages", "imap", "INBOX", "", 30, "all", "remote"],
    ["message", "m", "external", "imap", "scope", "remote"],
  ]
  const calls: unknown[] = []
  const stops = [...affected, ...unrelated].map((queryKey) =>
    new QueryObserver(client, {
      queryKey,
      initialData: 1,
      queryFn: async () => {
        calls.push(queryKey)
        return 2
      },
    }).subscribe(() => {})
  )
  try {
    await refreshMailLabels(client, { messageId: "m", mailboxId: "box" })
    assert.equal(calls.length, affected.length)
    assert.deepEqual(calls, affected)
    for (const key of unrelated) assert.equal(client.getQueryData(key), 1)
  } finally {
    stops.forEach((stop) => stop())
    client.clear()
  }
})

test("a label receipt supersedes conversation reads started from other members", async (t) => {
  const client = new QueryClient({ defaultOptions: { queries: { staleTime: Infinity } } })
  const owned = ["message-thread", "owned", "box", "thread"]
  const shared = ["message-thread", "neighbor", "share-scope"]
  const unrelated = ["message-thread", "owned", "other", "thread"]
  const label = { id: "work", name: "Work", color: "blue" }
  const before = { sourceId: "neighbor", items: [{ id: "changed", labels: [] }] }
  const after = { ...before, items: [{ id: "changed", labels: [label] }] }
  let finishOld!: () => void
  const oldRequest = new Promise<void>((resolve) => {
    finishOld = resolve
  })
  let saved = false
  let otherReads = 0
  client.setQueryData(unrelated, before)
  const watches = [owned, shared, unrelated].map((queryKey) =>
    new QueryObserver(client, {
      queryKey,
      queryFn: async () => {
        if (queryKey === unrelated) otherReads++
        const snapshot = saved ? after : before
        if (!saved) await oldRequest
        return snapshot
      },
    }).subscribe(() => {})
  )
  t.after(() => {
    finishOld()
    watches.forEach((stop) => stop())
    client.clear()
  })
  const stale = client.getQueryCache().find({ queryKey: owned })?.promise
  const sharedStale = client.getQueryCache().find({ queryKey: shared })?.promise
  assert.ok(stale && sharedStale)
  const settled = Promise.allSettled([stale, sharedStale])
  saved = true
  await refreshMailLabels(client, { mailboxId: "box", sidebarOnly: true })
  assert.equal(client.getQueryCache().find({ queryKey: owned })?.promise, stale)
  assert.equal(client.getQueryCache().find({ queryKey: shared })?.promise, sharedStale)
  await refreshMailLabels(client, { messageId: "changed", mailboxId: "box" })
  finishOld()
  await settled
  assert.deepEqual(client.getQueryData(owned), after)
  assert.deepEqual(client.getQueryData(shared), after)
  assert.equal(client.getQueryData(unrelated), before)
  assert.equal(otherReads, 0)
})

test("leaving a refreshing unread search after a star edit cannot make the old list fresh", async () => {
  const client = new QueryClient()
  const queryKey = ["messages", "box", "folder", "Inbox", "", "is:unread", 30, "all"]
  const row = { id: "other", isRead: false, isStarred: false }
  const oldPage = { items: [{ ...row, id: "opened" }, row], totalCount: 2 }
  const freshPage = { items: [{ ...row, isStarred: true }], totalCount: 1 }

  let release!: () => void
  const gate = new Promise<void>((resolve) => {
    release = resolve
  })
  let requests = 0
  const observer = new QueryObserver(client, {
    queryKey,
    staleTime: Infinity,
    initialData: { pages: [oldPage], pageParams: [""] },
    queryFn: async ({ signal }) => {
      requests++
      await gate
      signal.throwIfAborted()
      return { pages: [freshPage], pageParams: [""] }
    },
  })
  let stop = observer.subscribe(() => {})
  try {
    const read = confirmMailRead(client, "opened", true, () => true)
    assert.equal(requests, 1)
    applyOptimisticMailFlag(client, row.id, "isStarred", true, new WeakMap())
    assert.equal(observer.getCurrentResult().data?.pages[0].items[1].isStarred, true)
    stop() // Unmount consumes the abort signal and reverts the interrupted fetch.
    release()
    await read
    assert.equal(client.getQueryState(queryKey)?.isInvalidated, true)
    stop = observer.subscribe(() => {})
    await observer.getCurrentQuery().promise
    assert.equal(requests, 2)
    assert.deepEqual(observer.getCurrentResult().data?.pages, [freshPage])
  } finally {
    release()
    stop()
    client.clear()
  }
})

test("leaving an invalidated unread list after a star edit still refreshes totals on return", async () => {
  const client = new QueryClient()
  const queryKey = ["messages", "box", "folder", "Inbox", "", "", 50, "unread"]
  const a = { id: "a", isRead: false, isStarred: false }
  const b = { ...a, id: "b" }
  const page = (items: (typeof a)[]) => ({
    pages: [{ items, totalCount: items.length }],
    pageParams: [""],
  })
  client.setQueryData(queryKey, page([a, b]))
  let requests = 0
  const observer = new QueryObserver(client, {
    queryKey,
    staleTime: 10_000,
    queryFn: async ({ signal }) => {
      if (++requests === 1) {
        await new Promise<void>((resolve) => signal.addEventListener("abort", () => resolve()))
      }
      return page([{ ...b, isStarred: true }])
    },
  })
  const stop = observer.subscribe(() => {})
  const read = confirmMailRead(client, "a", true, () => true)
  applyOptimisticMailFlag(client, "b", "isStarred", true, new WeakMap())
  const star = confirmMailStar(client, "b", true, () => true)
  stop()
  await Promise.all([read, star])
  assert.equal(client.getQueryState(queryKey)?.isInvalidated, true)
  assert.equal(
    client.getQueryData<ReturnType<typeof page>>(queryKey)?.pages[0].items[1].isStarred,
    true
  )
  const leave = observer.subscribe(() => {})
  try {
    assert.equal(requests, 2)
    await client.getQueryCache().find({ queryKey })?.promise
    assert.deepEqual(observer.getCurrentResult().data, page([{ ...b, isStarred: true }]))
  } finally {
    leave()
    client.clear()
  }
})

test("starring a row during an unread refetch preserves both membership and the confirmed star", async () => {
  const client = new QueryClient()
  const queryKey = ["messages", "box", "folder", "Inbox", "", "", 50, "unread"]
  const a = { id: "a", isRead: false, isStarred: false }
  const b = { ...a, id: "b" }
  const page = (items: (typeof a)[]) => ({
    pages: [{ items, totalCount: items.length }],
    pageParams: [""],
  })
  client.setQueryData(queryKey, page([a, b]))
  let release!: () => void
  const gate = new Promise<void>((resolve) => {
    release = resolve
  })
  const stop = new QueryObserver(client, {
    queryKey,
    staleTime: Infinity,
    queryFn: async () => {
      await gate
      return page([b])
    },
  }).subscribe(() => {})
  try {
    const read = confirmMailRead(client, "a", true, () => true)
    assert.equal(client.getQueryState(queryKey)?.fetchStatus, "fetching")
    await cancelMailRefreshes(client, "b")
    applyOptimisticMailFlag(client, "b", "isStarred", true, new WeakMap())
    const star = confirmMailStar(client, "b", true, () => true)
    release()
    await Promise.all([read, star])
    assert.deepEqual(client.getQueryData(queryKey), page([{ ...b, isStarred: true }]))
    assert.equal(client.getQueryState(queryKey)?.isInvalidated, false)
  } finally {
    release()
    stop()
    client.clear()
  }
})
