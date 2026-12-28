import assert from "node:assert/strict"
import { test } from "node:test"
import { InfiniteQueryObserver, QueryClient, QueryObserver } from "@tanstack/react-query"
import { MailMutationRevisions } from "./mail-mutation-revisions"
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
  const full = { ...row, bodyText: "The complete original" }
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
  const empty = { ...row, snippet: "", hasAttachments: true }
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
  const first = { id: "a", mailboxId: "box", threadId: "thread" }
  const second = { ...first, id: "b" }
  const valid = { sourceId: first.id, items: [first, second] }
  assert.equal(mailThreadForReader(second, valid).items, valid.items)
  assert.equal(mailThreadForReader(second, valid).refetch, false)
  for (const items of [
    [first],
    [second],
    [first, second, first],
    [first, { ...second, mailboxId: "other" }],
    [first, { ...second, externalAccountId: "remote" }],
    [first, { ...second, threadId: "other" }],
    [first, second, { ...first, id: " " }],
    [first, second, { ...first, id: "../other" }],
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
  const first = { id: "a", mailboxId: "box", threadId: "t", isRead: false }
  const second = { ...first, id: "b" }
  const key = mailThreadKey(first, true)
  const thread = { sourceId: "a", items: [first, second] }
  client.setQueryData(key, thread, { updatedAt: 42 })
  const sharedKey = mailThreadKey(second, false, "shared")
  const shared = { sourceId: "b", items: [{ ...first, isRead: true }, second] }
  client.setQueryData(sharedKey, shared)
  const read = () => client.getQueryData<typeof thread>(key)!
  const undo = applyOptimisticMailFlag(client, "a", "isRead", true, new WeakMap())
  assert.equal(mailThreadForReader(second, read()).items[0].isRead, true)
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
  const first = { id: "a", mailboxId: "box", threadId: "t", isRead: false }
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
    id: "mail_1",
    mailboxId: "box",
    folder: "Inbox",
    from: "",
    subject: "",
    isRead: false,
    isStarred: true,
  }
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
