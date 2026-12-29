// node --import ./scripts/dom/setup.mjs --test src/lib/mail-batch-cost.lane9.test.ts
import assert from "node:assert/strict"
import { after, test } from "node:test"
import { InfiniteQueryObserver, QueryClient, QueryObserver } from "@tanstack/react-query"
import { api } from "./api"
import { checkedMailPage, refreshMailBatch } from "./mail-message-cache"
import { markMailPageRead } from "./mail-selection"

after(() => window.close())

function summary(id: string) {
  return {
    id,
    mailboxId: "box",
    folder: "Inbox",
    subject: id,
    snippet: "",
    receivedAt: "2026-03-02T11:00:00Z",
    from: "sender@example.test",
    to: [],
    cc: [],
    isRead: false,
    isStarred: false,
  }
}

test("a partial page read cancels stale pagination and refreshes only the visible prefix and affected detail", async (t) => {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Infinity, gcTime: Infinity } },
  })
  const queryKey = ["messages", "box", "folder", "Inbox", "", "", 50, "unread"]
  const pages = Array.from({ length: 8 }, (_, i) => ({
    items: Array.from({ length: 50 }, (_, j) => summary("mail-" + (50 * i + j))),
    nextCursor: "old-" + (i + 1),
    totalCount: 450,
  }))
  client.setQueryData(queryKey, {
    pages,
    pageParams: ["", ...pages.slice(0, -1).map((p) => p.nextCursor)],
  })
  const ids = pages[1].items.map((m) => m.id)
  const writes: unknown[] = []
  const cursors: string[] = []
  const details: string[] = []
  let stale: AbortSignal | undefined
  let release!: () => void
  const gate = new Promise<void>((resolve) => {
    release = resolve
  })
  t.mock.method(globalThis, "fetch", async (path: string, init: RequestInit) => {
    const url = new URL(path, window.location.href)
    if (url.pathname === "/api/mail/messages/bulk" && init.method === "POST") {
      writes.push(JSON.parse(String(init.body)))
      return Response.json({ ok: false, updated: 48, failed: [ids[48]], missing: [ids[49]] })
    }
    if (url.pathname === "/api/mail/messages") {
      const cursor = url.searchParams.get("cursor")!
      cursors.push(cursor)
      assert.equal(url.searchParams.get("filter"), "unread")
      assert.equal(url.searchParams.get("limit"), "50")
      assert.equal(url.searchParams.get("mailboxId"), "box")
      if (cursor === "old-8") {
        stale = init.signal!
        // Let the HTTP response arrive after cancellation. It must never append
        // a ninth page or restart any part of the discarded cursor chain.
        await gate
        return Response.json({ items: [summary("stale")] })
      }
      const rows = cursor ? [pages[1].items[48], ...pages[2].items.slice(0, 49)] : pages[0].items
      return Response.json({
        items: rows,
        nextCursor: cursor ? "fresh-2" : "fresh-1",
        totalCount: 401,
      })
    }
    details.push(path)
    return Response.json({ ...summary(ids[0]), isRead: true })
  })
  const list = new InfiniteQueryObserver(client, {
    queryKey,
    meta: { mailPageIndex: 1 },
    initialPageParam: "",
    queryFn: async ({ pageParam, signal }) =>
      checkedMailPage(
        await api.messages("Inbox", "", pageParam, "box", 50, "unread", signal),
        pageParam,
        "box"
      ),
    getNextPageParam: (page) => page.nextCursor || undefined,
  })
  function detail(id: string) {
    const key = ["message", id, "owned", "box", "reader"]
    client.setQueryData(key, summary(id))
    return new QueryObserver(client, {
      queryKey: key,
      queryFn: ({ signal }) => api.message(id, { markRead: false, signal }),
    })
  }
  const selected = detail(ids[0])
  const other = detail("mail-0")
  const stops = [list.subscribe(() => {}), selected.subscribe(() => {}), other.subscribe(() => {})]
  t.after(() => {
    release()
    for (const stop of stops) stop()
    client.clear()
  })
  const pending = list.fetchNextPage()
  await t.waitFor(() => stale !== undefined, { timeout: 2000 })
  assert.deepEqual(await markMailPageRead(ids, api.bulkMessageAction), { count: 48, remaining: 2 })
  assert.deepEqual(writes, [{ ids, action: "read" }])
  const refresh = refreshMailBatch(client, "read", new Set(ids))
  assert.equal(stale?.aborted, true)
  release()
  await Promise.all([pending, refresh])
  assert.deepEqual(cursors, ["old-8", "", "fresh-1"])
  assert.deepEqual(details, ["/api/mail/messages/" + ids[0] + "?markRead=0"])
  assert.equal(selected.getCurrentResult().data?.isRead, true)
  assert.equal(other.getCurrentResult().data?.isRead, false)
  const result = list.getCurrentResult()
  assert.equal(result.isSuccess, true)
  assert.deepEqual(result.data?.pageParams, ["", "fresh-1"])
  assert.equal(result.data?.pages[1].nextCursor, "fresh-2")
  assert.deepEqual(
    result.data?.pages[1].items.map((row) => row.id),
    [ids[48], ...pages[2].items.slice(0, 49).map((row) => row.id)]
  )
})
