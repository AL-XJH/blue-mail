import assert from "node:assert/strict"
import { test } from "node:test"
import { InfiniteQueryObserver, QueryClient } from "@tanstack/react-query"
import {
  availableMailFilters,
  externalMailFilter,
  loadNextMailPage,
  mailPageActionsReady,
  mailSearchPlaceholder,
  mailPagePosition,
  probeMailPages,
  samePageBoundaries,
  shouldProbeInboxNotifications,
  taskPageIndex,
} from "./mail-pagination"

test("only locally stored messages offer the attachment filter", () => {
  assert.deepEqual(availableMailFilters(false), ["all", "unread", "starred"])
  assert.deepEqual(availableMailFilters(true), ["all", "unread", "starred", "attachments"])
})

test("restored attachment filtering waits for metadata and resets only for direct IMAP", () => {
  assert.equal(externalMailFilter("attachments", undefined), "attachments")
  assert.equal(externalMailFilter("attachments", "local"), "attachments")
  assert.equal(externalMailFilter("attachments", "remote"), "all")
  for (const filter of availableMailFilters(false)) {
    assert.equal(externalMailFilter(filter, "remote"), filter)
  }
})

test("inbox notification probes only run when refresh can deliver notifications", () => {
  assert.equal(shouldProbeInboxNotifications("box", true, false, 30_000), true)
  assert.equal(shouldProbeInboxNotifications("box", true, false, false), false)
  assert.equal(shouldProbeInboxNotifications("box", true, true, 30_000), false)
  assert.equal(shouldProbeInboxNotifications("", true, false, 30_000), false)
  assert.equal(shouldProbeInboxNotifications("box", false, false, 30_000), false)
  assert.equal(shouldProbeInboxNotifications("box", true, false, 30_000, false), false)
})

test("folder actions cannot use stale search totals or placeholder member lists", () => {
  const list = { isPlaceholderData: false, isError: false, isFetchNextPageError: false }
  const page = { items: [], totalCount: 2 }
  assert.equal(mailPageActionsReady("", "old", page, list), false)
  assert.equal(mailPageActionsReady("", "", page, { ...list, isPlaceholderData: true }), false)
  assert.equal(mailPageActionsReady("", "", undefined, list), false)
  assert.equal(mailPageActionsReady("", "", page, { ...list, isError: true }), false)
  assert.equal(
    mailPageActionsReady("", "", page, { ...list, isError: true, isFetchNextPageError: true }),
    true
  )
  assert.equal(mailPageActionsReady("", "", page, list), true)
})

test("cursor navigation keeps the requested page until its total arrives", () => {
  const loading = taskPageIndex(2, 20, undefined)
  assert.equal(loading, 2)
  assert.equal(taskPageIndex(loading, 20, 41), 2)
  assert.equal(taskPageIndex(loading, 20, 40), 1)
  assert.equal(taskPageIndex(loading, 20, 0), 0)
})

test("removing the final scheduled task on the last page reveals the preceding page", () => {
  const tasks = Array.from({ length: 21 }, (_, index) => index)
  tasks.pop()
  const page = taskPageIndex(1, 20, tasks.length)
  assert.deepEqual(tasks.slice(page * 20, page * 20 + 20), tasks)
})

test("only stable cursor pages can reuse adjacent results after a refresh", () => {
  const a = { id: "a", receivedAt: "2026-01-01", isRead: false }
  const b = { ...a, id: "b" }
  const page = { items: [a, b], nextCursor: "next", totalCount: 10 }
  const changed = { ...a, isRead: true }
  assert.ok(samePageBoundaries(page, { ...page, items: [changed, b] }))
  assert.ok(!samePageBoundaries(page, { ...page, items: [b, a] }))
  assert.ok(!samePageBoundaries(page, { ...page, items: [{ ...a, receivedAt: "2026-01-02" }, b] }))
  assert.ok(!samePageBoundaries(page, { ...page, items: [a] }))
  assert.ok(!samePageBoundaries(page, { ...page, totalCount: 11 }))
  assert.ok(!samePageBoundaries(page, { ...page, nextCursor: "other" }))
})

test("a changed first page replaces the stale cursor chain without replaying hidden pages", async () => {
  const client = new QueryClient()
  const queryKey = ["messages", "box", "folder", "Inbox"]
  const requests: string[] = []
  const page = (id: string) => ({
    items: [{ id, receivedAt: "2026-01-01" }],
    nextCursor: id + "-next",
  })
  const loadPage = async (cursor: string) => {
    requests.push(cursor)
    return page(cursor || "fresh")
  }
  client.setQueryData(queryKey, {
    pages: [page("old"), page("old-next")],
    pageParams: ["", "old-next"],
  })
  const observer = new InfiniteQueryObserver(client, {
    queryKey,
    initialPageParam: "",
    staleTime: Infinity,
    queryFn: ({ pageParam }) => loadPage(pageParam),
    getNextPageParam: (last) => last.nextCursor,
  })
  const stop = observer.subscribe(() => {})
  const probe = {
    queryKey,
    loadPage,
    signal: new AbortController().signal,
    onStart: () => {},
  }
  try {
    await probeMailPages(client, { ...probe, pageIndex: 0 })
    assert.deepEqual(requests, [""])
    assert.deepEqual(client.getQueryData(queryKey), { pages: [page("fresh")], pageParams: [""] })
    await observer.fetchNextPage()
    assert.deepEqual(requests, ["", "fresh-next"])
    requests.length = 0
    await probeMailPages(client, {
      ...probe,
      pageIndex: 1,
      loadPage: async (cursor) => {
        requests.push(cursor)
        return page(cursor || "changed")
      },
    })
    assert.deepEqual(requests, ["", "changed-next"])
    assert.deepEqual(observer.getCurrentResult().data?.pageParams, ["", "changed-next"])
  } finally {
    stop()
    client.clear()
  }
})

test("aggregate probes skip unchanged writes and discard responses after concurrent edits", async () => {
  const client = new QueryClient()
  const queryKey = ["messages", "all"]
  const page = (id: string) => ({ items: [{ id, receivedAt: "2026-01-01", isRead: false }] })
  const data = {
    pages: [page("first"), page("middle"), page("last")],
    pageParams: ["", "middle", "last"],
  }
  client.setQueryData(queryKey, data)
  const before = client.getQueryState(queryKey)
  const calls: string[] = []
  const probe = {
    queryKey,
    signal: new AbortController().signal,
    pageIndex: 2,
    onStart: () => {},
    loadPage: async (cursor: string) => {
      calls.push(cursor)
      return page(cursor || "first")
    },
  }
  await probeMailPages(client, probe)
  assert.deepEqual(calls, ["", "last"])
  assert.equal(client.getQueryState(queryKey), before)
  const pending = probeMailPages(client, {
    ...probe,
    pageIndex: 0,
    loadPage: async () => page("stale"),
  })
  client.setQueryData(queryKey, { ...data, pages: [page("edited"), ...data.pages.slice(1)] })
  const edited = client.getQueryState(queryKey)
  await pending
  assert.equal(client.getQueryState(queryKey), edited)
})

for (const recover of [false, true]) {
  test(
    "a failed cursor chain requires a full refresh before showing cached rows, recovery=" + recover,
    async () => {
      const client = new QueryClient()
      const queryKey = ["messages", "box", "folder", "Inbox"]
      const page = (id: string, nextCursor = "") => ({
        items: [{ id, receivedAt: "2026-01-01" }],
        nextCursor,
      })
      client.setQueryData(queryKey, {
        pages: [page("first", "next"), page("stale")],
        pageParams: ["", "next"],
      })
      let denied = true
      const requests: string[] = []
      const loadPage = async (cursor: string) => {
        requests.push(cursor)
        if (!cursor) return page("first", "next")
        if (denied) throw new Error("second page unavailable")
        return page("fresh")
      }
      const observer = new InfiniteQueryObserver(client, {
        queryKey,
        retry: false,
        staleTime: Infinity,
        initialPageParam: "",
        queryFn: ({ pageParam }) => loadPage(pageParam),
        getNextPageParam: (last) => last.nextCursor || undefined,
      })
      const stop = observer.subscribe(() => {})
      try {
        await observer.refetch()
        assert.equal(observer.getCurrentResult().isError, true)
        denied = !recover
        requests.length = 0
        await probeMailPages(client, {
          queryKey,
          loadPage,
          pageIndex: 1,
          signal: new AbortController().signal,
          onStart: () => {},
        })
        const result = observer.getCurrentResult()
        assert.equal(result.isSuccess, recover)
        if (recover) assert.deepEqual(result.data?.pages[1], page("fresh"))
        assert.deepEqual(requests, ["", "next"])
      } finally {
        stop()
        client.clear()
      }
    }
  )
}

test("a failed initial load can recover on the next refresh without cached pages", async () => {
  const client = new QueryClient()
  const queryKey = ["external-messages", "a", "INBOX"]
  const page = { items: [{ id: "m", receivedAt: "2026-01-01" }] }
  let offline = true
  const observer = new InfiniteQueryObserver(client, {
    queryKey,
    retry: false,
    initialPageParam: "",
    queryFn: async () => {
      if (offline) throw new Error("offline")
      return page
    },
    getNextPageParam: () => undefined,
  })
  const stop = observer.subscribe(() => {})
  try {
    await observer.refetch()
    assert.equal(observer.getCurrentResult().isError, true)
    offline = false
    await probeMailPages(client, {
      queryKey,
      loadPage: async () => assert.fail("the original query must rebuild the cache"),
      pageIndex: 0,
      signal: new AbortController().signal,
      onStart: () => {},
    })
    assert.deepEqual(observer.getCurrentResult().data?.pages, [page])
  } finally {
    stop()
    client.clear()
  }
})

test("an exhausted stale cursor cannot reopen an empty last page after the reader falls back", async () => {
  const client = new QueryClient()
  const first = { items: [{ id: "a", receivedAt: "2026-01-01" }], nextCursor: "older" }
  const last = { items: [{ id: "b", receivedAt: "2025-01-01" }], nextCursor: "end" }
  const empty = { items: [], nextCursor: "" }
  const observer = new InfiniteQueryObserver(client, {
    queryKey: ["messages", "box"],
    initialPageParam: "",
    queryFn: async ({ pageParam }) => (!pageParam ? first : pageParam === "older" ? last : empty),
    getNextPageParam: (page) => page.nextCursor || undefined,
  })
  try {
    await observer.refetch()
    const second = await observer.fetchNextPage()
    assert.deepEqual(mailPagePosition(second.data!.pages, 1), { index: 1, hasNext: true })
    const pages = (await observer.fetchNextPage()).data!.pages
    assert.equal(pages.length, 3)
    assert.deepEqual(mailPagePosition(pages, 2), { index: 1, hasNext: false })
    assert.deepEqual(mailPagePosition(pages, 1), { index: 1, hasNext: false })
    assert.deepEqual(mailPagePosition(pages, 0), { index: 0, hasNext: true })
    assert.deepEqual(mailPagePosition([first, last], 4), { index: 1, hasNext: true })
    assert.deepEqual(mailPagePosition([], 2), { index: 2, hasNext: false })
    assert.deepEqual(mailPagePosition([empty], 0), { index: 0, hasNext: false })
  } finally {
    client.clear()
  }
})

test("direct IMAP can revisit an empty page with a cursor but not an empty terminal page", () => {
  const first = { items: [{ id: "newer", receivedAt: "2026-01-01" }], nextCursor: "older" }
  const middle = { items: [], nextCursor: "end" }
  const last = { items: [], nextCursor: "" }
  assert.deepEqual(mailPagePosition([middle], 0, true), { index: 0, hasNext: true })
  assert.deepEqual(mailPagePosition([first, middle], 1, true), { index: 1, hasNext: true })
  assert.deepEqual(mailPagePosition([first, middle, last], 0, true), { index: 0, hasNext: true })
  assert.deepEqual(mailPagePosition([first, middle, last], 2, true), { index: 1, hasNext: false })
  assert.deepEqual(mailPagePosition([first, middle], 1), { index: 0, hasNext: false })
})

for (const queryKey of [
  ["messages", "box", "folder", "Inbox"],
  ["external-messages", "work", "INBOX"],
]) {
  test(queryKey[0] + " refreshes visible flags beyond an unchanged first page", async () => {
    const client = new QueryClient()
    const page = (id: string, nextCursor: string, isRead = false) => ({
      items: [{ id, receivedAt: "2026-01-01", isRead }],
      nextCursor,
    })
    const pages = [page("a", "b"), page("b", "c"), page("c", "d"), page("d", "")]
    const initial = { pages, pageParams: ["", "b", "c", "d"] }
    client.setQueryData(queryKey, initial)
    const calls: string[] = []
    const probe = {
      queryKey,
      pageIndex: 2,
      signal: new AbortController().signal,
      loadPage: async (cursor: string) => {
        calls.push(cursor)
        return cursor ? page("c", "d", true) : pages[0]
      },
      onStart: () => {},
    }
    await probeMailPages(client, probe)
    assert.deepEqual(calls, ["", "c"])
    const updated = client.getQueryData<typeof initial>(queryKey)!
    assert.equal(updated.pages[2].items[0].isRead, true)
    for (const index of [0, 1, 3]) assert.equal(updated.pages[index], pages[index])
    await probeMailPages(client, {
      ...probe,
      loadPage: async (cursor) => {
        if (cursor) client.setQueryData(queryKey, initial)
        return cursor ? page("c", "d", true) : pages[0]
      },
    })
    assert.deepEqual(client.getQueryData(queryKey), initial)
    client.clear()
  })
}

for (const redirected of [false, true]) {
  test(
    "a visible page probe is reusable only with the same rebuilt cursor, redirected=" + redirected,
    async () => {
      const client = new QueryClient()
      const queryKey = ["external-messages", "work", "INBOX"]
      const page = (id: string, nextCursor: string) => ({
        items: [{ id, receivedAt: "2026-10-01" }],
        nextCursor,
      })
      const first = page("a", "b")
      const initial = {
        pages: [first, page("b", "c"), page("c", "d"), page("d", "")],
        pageParams: ["", "b", "c", "d"],
      }
      client.setQueryData(queryKey, initial)
      const calls: string[] = []
      const target = redirected ? "new" : "c"
      await probeMailPages(client, {
        queryKey,
        pageIndex: 2,
        signal: new AbortController().signal,
        onStart: () => {},
        loadPage: async (cursor) => {
          calls.push(cursor)
          assert.deepEqual(client.getQueryData(queryKey), initial)
          if (!cursor) return first
          return cursor === "b" ? page("b", target) : page(cursor + " updated", "more")
        },
      })
      assert.deepEqual(calls, redirected ? ["", "c", "b", "new"] : ["", "c", "b"])
      assert.deepEqual(client.getQueryData(queryKey), {
        pages: [first, page("b", target), page(target + " updated", "more")],
        pageParams: ["", "b", target],
      })
      client.clear()
    }
  )
}

for (const action of ["abort", "edit", "shrink", "failure"]) {
  test("changed cursor chains publish atomically during " + action, async () => {
    const client = new QueryClient()
    const queryKey = ["messages", "box", "folder", "Inbox"]
    const initial = {
      pages: [{ nextCursor: "b" }, { nextCursor: "c" }, {}],
      pageParams: ["", "b", "c"],
    }
    client.setQueryData(queryKey, initial)
    const controller = new AbortController()
    const edited = { pages: [{ nextCursor: "local" }], pageParams: [""] }
    const calls: string[] = []
    const pending = probeMailPages(client, {
      queryKey,
      pageIndex: 2,
      signal: controller.signal,
      onStart: () => {},
      loadPage: async (cursor) => {
        calls.push(cursor)
        if (!cursor) return { nextCursor: "updated" }
        if (action === "edit") client.setQueryData(queryKey, edited)
        if (action === "abort") controller.abort()
        if (action === "failure") throw new Error("offline")
        return { nextCursor: action === "shrink" ? "" : "more" }
      },
    })
    if (action === "failure") await assert.rejects(pending, /offline/)
    else await pending
    assert.deepEqual(calls, ["", "updated"])
    assert.deepEqual(
      client.getQueryData(queryKey),
      action === "shrink"
        ? {
            pages: [{ nextCursor: "updated" }, { nextCursor: "" }],
            pageParams: ["", "updated"],
          }
        : action === "edit"
          ? edited
          : initial
    )
    client.clear()
  })
}

test("a second reader joining during refresh keeps later pages without fetching the prefix twice", async () => {
  const client = new QueryClient()
  const queryKey = ["messages", "box", "folder", "Inbox"]
  const requests: string[] = []
  const pages = [{ nextCursor: "b" }, { nextCursor: "c" }, { nextCursor: "" }]
  client.setQueryData(queryKey, { pages, pageParams: ["", "b", "c"] })
  const loadPage = async (cursor: string) => {
    requests.push(cursor)
    return { nextCursor: cursor === "" ? "new-b" : cursor === "new-b" ? "new-c" : "" }
  }
  const createReader = () =>
    new InfiniteQueryObserver(client, {
      queryKey,
      initialPageParam: "",
      staleTime: Infinity,
      queryFn: ({ pageParam }) => loadPage(pageParam),
      getNextPageParam: (page) => page.nextCursor || undefined,
    })
  const first = createReader()
  const second = createReader()
  const stopFirst = first.subscribe(() => {})
  let stopSecond: (() => void) | undefined
  try {
    await probeMailPages(client, {
      queryKey,
      pageIndex: 1,
      signal: new AbortController().signal,
      onStart: () => {},
      loadPage: (cursor) => {
        if (cursor === "new-b") stopSecond = second.subscribe(() => {})
        return loadPage(cursor)
      },
    })
    assert.deepEqual(requests, ["", "new-b", "new-c"])
    assert.deepEqual(second.getCurrentResult().data?.pageParams, requests)
    assert.equal(first.getCurrentResult().data, second.getCurrentResult().data)
  } finally {
    stopSecond?.()
    stopFirst()
    client.clear()
  }
})

test("local refresh starts both reads before the head returns and publishes together", async () => {
  const client = new QueryClient()
  const queryKey = ["messages", "box"]
  const first = { items: [{ id: "a", receivedAt: "2026-01-02" }], nextCursor: "b" }
  const last = { items: [{ id: "b", receivedAt: "2026-01-01" }] }
  const updated = { items: [{ ...last.items[0], isRead: true }] }
  const initial = { pages: [first, last], pageParams: ["", "b"] }
  client.setQueryData(queryKey, initial)
  const requests: string[] = []
  let release!: (page: typeof first) => void
  const head = new Promise<typeof first>((resolve) => {
    release = resolve
  })
  try {
    const pending = probeMailPages(client, {
      queryKey,
      pageIndex: 1,
      parallel: true,
      signal: new AbortController().signal,
      onStart: () => {},
      loadPage: async (cursor) => {
        requests.push(cursor)
        return cursor ? updated : head
      },
    })
    assert.deepEqual(requests, ["", "b"])
    assert.equal(client.getQueryData(queryKey), initial)
    release(first)
    await pending
    assert.deepEqual(client.getQueryData(queryKey), { ...initial, pages: [first, updated] })
  } finally {
    release(first)
    client.clear()
  }
})

for (const redirected of [false, true]) {
  test("local refresh handles a denied speculative cursor, redirected=" + redirected, async () => {
    const client = new QueryClient()
    const queryKey = ["messages", "box"]
    const first = { nextCursor: "old" }
    const initial = { pages: [first, {}], pageParams: ["", "old"] }
    client.setQueryData(queryKey, initial)
    const denied = new Error("denied")
    const requests: string[] = []
    try {
      const pending = probeMailPages(client, {
        queryKey,
        pageIndex: 1,
        parallel: true,
        signal: new AbortController().signal,
        onStart: () => {},
        loadPage: async (cursor) => {
          requests.push(cursor)
          if (cursor === "old") throw denied
          return cursor ? {} : { nextCursor: redirected ? "new" : "old" }
        },
      })
      if (redirected) {
        await pending
        assert.deepEqual(client.getQueryData(queryKey), {
          pages: [{ nextCursor: "new" }, {}],
          pageParams: ["", "new"],
        })
        assert.deepEqual(requests, ["", "old", "new"])
      } else {
        await assert.rejects(pending, denied)
        assert.equal(client.getQueryData(queryKey), initial)
        assert.deepEqual(requests, ["", "old"])
      }
    } finally {
      client.clear()
    }
  })
}

for (const superseded of [false, true]) {
  test(
    "a failed head stops speculative reads and surfaces only current errors, superseded=" +
      superseded,
    async () => {
      const client = new QueryClient()
      const queryKey = ["messages", "all"]
      const row = { id: "old", receivedAt: "2026-01-01" }
      const initial = {
        pages: [{ items: [row], nextCursor: "older" }, { items: [row] }],
        pageParams: ["", "older"],
      }
      client.setQueryData(queryKey, initial)
      let rejectHead!: (error: Error) => void
      const head = new Promise<never>((_, reject) => {
        rejectHead = reject
      })
      const controller = new AbortController()
      let visibleAborts = 0
      const probe = probeMailPages(client, {
        queryKey,
        pageIndex: 1,
        parallel: true,
        signal: controller.signal,
        onStart: () => {},
        loadPage: (cursor, signal) => {
          if (!cursor) return head
          return new Promise((_, reject) => {
            signal.addEventListener(
              "abort",
              () => {
                visibleAborts++
                reject(signal.reason)
              },
              { once: true }
            )
          })
        },
      })
      if (superseded) client.setQueryData(queryKey, { ...initial, pages: [{ items: [] }] })
      const latest = client.getQueryState(queryKey)
      rejectHead(new Error("head unavailable"))
      try {
        if (superseded) await probe
        else await assert.rejects(probe, /head unavailable/)
        assert.equal(visibleAborts, 1)
        assert.equal(controller.signal.aborted, false)
        assert.equal(client.getQueryState(queryKey), latest)
      } finally {
        controller.abort()
        client.clear()
      }
    }
  )
}

test("search placeholders cannot revive a denied list during a new request", async () => {
  const client = new QueryClient()
  const key = ["messages", "box", "folder", "Inbox", "", "", 30, "all", "share"]
  const snapshot = { pages: [{ items: [{ id: "m" }] }], pageParams: [""] }
  client.setQueryData(key, snapshot)
  const options = {
    queryKey: key,
    initialPageParam: "",
    retry: false,
    staleTime: Infinity,
    queryFn: async (): Promise<(typeof snapshot.pages)[number]> => {
      throw new Error("denied")
    },
    getNextPageParam: () => undefined,
  }
  const observer = new InfiniteQueryObserver(client, options)
  const stop = observer.subscribe(() => {})
  try {
    const query = client.getQueryCache().find({ queryKey: key })!
    const search = [...key]
    search[5] = "new"
    assert.equal(mailSearchPlaceholder(snapshot, query, search), snapshot)
    for (const index of [1, 2, 3, 4, 6, 7, 8]) {
      const other = [...search]
      other[index] = "changed"
      assert.equal(mailSearchPlaceholder(snapshot, query, other), undefined)
    }
    assert.equal(mailSearchPlaceholder(snapshot, query, search.slice(0, -1)), undefined)
    query.invalidate()
    assert.equal(mailSearchPlaceholder(snapshot, query, search), undefined)
    await observer.refetch()
    assert.equal(observer.getCurrentResult().status, "error")
    assert.deepEqual(query.state.data, snapshot)
    observer.setOptions({
      ...options,
      queryKey: search,
      placeholderData: (data, source) => mailSearchPlaceholder(data, source, search),
    })
    assert.equal(observer.getCurrentResult().status, "pending")
    assert.equal(observer.getCurrentResult().data, undefined)
  } finally {
    stop()
    client.clear()
  }
})

test("a poll between optimistic edits and their receipts cannot undo confirmed flags", async () => {
  const { applyOptimisticMailFlag, confirmMailRead, confirmMailStar } =
    await import("./mail-message-cache")
  const client = new QueryClient()
  const row = { id: "uid", receivedAt: "2026-01-01", isRead: false, isStarred: false }
  const key = (account: string) => ["external-messages", account, "INBOX", "", 20, "all", "remote"]
  const data = { pages: [{ items: [row] }], pageParams: [""] }
  for (const account of ["a", "b"]) client.setQueryData(key(account), data)
  applyOptimisticMailFlag(client, row.id, "isRead", true, new WeakMap(), "a")
  applyOptimisticMailFlag(client, row.id, "isStarred", true, new WeakMap(), "a")
  let release!: () => void
  const gate = new Promise<void>((resolve) => {
    release = resolve
  })
  const poll = (account: string) =>
    probeMailPages(client, {
      queryKey: key(account),
      pageIndex: 0,
      signal: new AbortController().signal,
      onStart() {},
      loadPage: async () => {
        await gate
        return { items: [row, { ...row, id: "new" }] }
      },
    })
  const pending = Promise.all([poll("a"), poll("b")])
  await confirmMailRead(client, row.id, true, () => true, "a")
  await confirmMailStar(client, row.id, true, () => true, "a")
  release()
  await pending
  const items = (id: string) => client.getQueryData<typeof data>(key(id))!.pages[0].items
  assert.deepEqual(items("a"), [
    { ...row, isRead: true, isStarred: true },
    { ...row, id: "new" },
  ])
  assert.deepEqual(items("b"), [row, { ...row, id: "new" }])
  await poll("a")
  assert.deepEqual(items("a"), items("b"))
})

for (const switched of [false, true]) {
  test("next page waits for the new cursor during invalidation, switched=" + switched, async () => {
    const client = new QueryClient()
    const queryKey = ["messages", "box", "folder", "Inbox", "", "", 20, "unread"]
    const page = (id: string, nextCursor = "") => ({
      items: [{ id, receivedAt: "2026-01-01" }],
      nextCursor,
    })
    client.setQueryData(queryKey, { pages: [page("read", "old")], pageParams: [""] })
    let release!: () => void
    const gate = new Promise<void>((resolve) => {
      release = resolve
    })
    const requests: string[] = []
    const observer = new InfiniteQueryObserver(client, {
      queryKey,
      staleTime: Infinity,
      initialPageParam: "",
      queryFn: async ({ pageParam, signal }) => {
        requests.push(pageParam)
        if (pageParam) return page(pageParam)
        await gate
        signal.throwIfAborted()
        return page("unread", "fresh")
      },
      getNextPageParam: (last) => last.nextCursor || undefined,
    })
    const stop = observer.subscribe(() => {})
    try {
      const refresh = client.invalidateQueries({ queryKey })
      let active = true
      const next = loadNextMailPage(client, queryKey, 1, () => active, observer.fetchNextPage)
      active = !switched
      release()
      await refresh
      assert.deepEqual(await next, switched ? undefined : page("fresh"))
      assert.deepEqual(requests, switched ? [""] : ["", "fresh"])
      assert.deepEqual(observer.getCurrentResult().data?.pages[0], page("unread", "fresh"))
    } finally {
      release()
      stop()
      client.clear()
    }
  })
}

test("a failed page can be retried but a denied list cannot append to the old cursor", async () => {
  const client = new QueryClient()
  const queryKey = ["messages", "box"]
  const first = { items: [{ id: "a", receivedAt: "2026-01-01" }], nextCursor: "next" }
  const last = { items: [{ id: "b", receivedAt: "2025-01-01" }], nextCursor: "" }
  client.setQueryData(queryKey, { pages: [first], pageParams: [""] })
  let requests = 0
  const observer = new InfiniteQueryObserver(client, {
    queryKey,
    retry: false,
    staleTime: Infinity,
    initialPageParam: "",
    queryFn: async ({ pageParam }) => {
      if (++requests === 1 || !pageParam) throw new Error("denied")
      return last
    },
    getNextPageParam: (page) => page.nextCursor || undefined,
  })
  const stop = observer.subscribe(() => {})
  const next = () => loadNextMailPage(client, queryKey, 1, () => true, observer.fetchNextPage)
  try {
    await assert.rejects(next(), /denied/)
    assert.deepEqual(await next(), last)
    assert.deepEqual(await next(), last)
    await observer.refetch()
    assert.equal(await next(), undefined)
    assert.equal(requests, 3)
  } finally {
    stop()
    client.clear()
  }
})
for (const pageIndex of [2, 4]) {
  test(
    "a cyclic refresh never publishes or follows a repeated cursor at page " + pageIndex,
    async () => {
      const client = new QueryClient()
      const queryKey = ["messages", "box", "folder", "Inbox"]
      const pageParams = ["", "one", "two", "three", "four"]
      const pages = pageParams.map((_, index) => ({ nextCursor: pageParams[index + 1] || "" }))
      const original = { pages, pageParams }
      client.setQueryData(queryKey, original)
      const before = client.getQueryState(queryKey)
      const calls: string[] = []
      try {
        await probeMailPages(client, {
          queryKey,
          pageIndex,
          signal: new AbortController().signal,
          onStart: () => {},
          loadPage: async (cursor) => {
            calls.push(cursor)
            return { nextCursor: cursor === "a" ? "b" : "a" }
          },
        })
        assert.deepEqual(calls, ["", "a", "b"])
        assert.equal(client.getQueryState(queryKey), before)
      } finally {
        client.clear()
      }
    }
  )
}
