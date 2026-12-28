// NODE_PATH=<jsdom dependencies> node --import ./scripts/dom/setup.mjs --test src/lib/share-leave.lane9.test.tsx
import assert from "node:assert/strict"
import { after, test } from "node:test"
import { setTimeout as delay } from "node:timers/promises"
import { QueryClient, QueryClientProvider } from "@tanstack/react-query"
import { act } from "react"
import { createRoot } from "react-dom/client"
import { MailboxSharingSection } from "../components/profile-sharing"
import { api, type MailboxShare } from "./api"
import { persistQueryCache, restoreQueryCache } from "./query-cache"

window.matchMedia = () =>
  Object.assign(new window.EventTarget(), { matches: true }) as MediaQueryList
after(() => window.close())

const stamp = "2026-04-01T10:00:00Z"
const grant: MailboxShare = {
  id: "review+desk",
  mailboxId: "shared",
  mailboxAddress: "reports@example.test",
  ownerUserId: "owner",
  ownerEmail: "owner@example.test",
  ownerName: "Owner",
  sharedWithUserId: "reader",
  sharedWithEmail: "reader@example.test",
  sharedWithName: "Reader",
  scope: "all",
  folderIds: [],
  folderNames: [],
  labelIds: [],
  labelNames: [],
  includeStarred: false,
  allowAttachments: true,
  status: "active",
  version: 1,
  createdAt: stamp,
}
function button(text: string) {
  return [...document.querySelectorAll("button")].find((b) => b.textContent === text)
}
const leaveIcon = () => document.querySelector<HTMLButtonElement>('button[title="退出共享"]')
async function click(b: HTMLButtonElement | null | undefined) {
  assert.ok(b && !b.disabled)
  await act(async () => b.click())
}
async function waitFor(label: string, ready: () => boolean) {
  const end = performance.now() + 4000
  while (!ready()) {
    if (performance.now() > end) assert.fail("Timed out waiting for " + label)
    await act(async () => delay(10))
  }
}

// A renewal can reuse a share ID. A second tab can also leave the renewed grant
// before this tab's DELETE arrives, with old reads still in flight.
test("reconfirm a renewed share and discard stale notifications and mail after a concurrent leave", async (t) => {
  const client = new QueryClient({
    defaultOptions: {
      queries: { retry: false, gcTime: Infinity },
      mutations: { gcTime: Infinity },
    },
  })
  const root = createRoot(document.getElementById("root")!)
  let release!: () => void
  const hold = new Promise<void>((resolve) => {
    release = resolve
  })
  t.after(async () => {
    release()
    await act(async () => root.unmount())
    client.clear()
  })
  const shares = "/api/me/mailbox-shares"
  const notes = "/api/me/notifications"
  const received = ["mailbox-shares", "received"]
  const mine = ["mailboxes", "mine"]
  const list = ["messages", grant.mailboxId, "folder", "Inbox"]
  const thread = ["message-thread", "shared-note"]
  const own = { id: "mine", access: "owner" }
  const shared = { id: grant.mailboxId, access: "read" }
  const letter = { id: "shared-note", mailboxId: shared.id, subject: "Shared summary" }
  const update = {
    id: "change",
    type: "mailbox_share_updated",
    title: "Updated access",
    body: "Grant renewed",
    data: { shareId: grant.id },
    createdAt: stamp,
  }
  const otherNotice = {
    ...update,
    id: "different",
    title: "Another mailbox",
    body: "Separate notice",
    data: { shareId: "separate" },
  }
  let version = 1
  let polls = 0
  let reading = false
  let left = false
  const writes: string[] = []
  const unexpected: string[] = []
  t.mock.method(globalThis, "fetch", async (url: string, init: RequestInit) => {
    const method = init.method || "GET"
    if (method !== "GET") writes.push(method + " " + url)
    if (url === shares && method === "GET") return Response.json({ items: [] })
    if (url === shares + "/received" && method === "GET")
      return Response.json({
        items: left ? [] : [{ ...grant, version, allowAttachments: version === 1 }],
      })
    if (url === notes && method === "GET") {
      const poll = ++polls
      if (poll === 1) return Response.json({ items: [update], unreadCount: 1 })
      const read = { ...update, readAt: stamp }
      if (poll === 2) {
        await hold
        return Response.json({ items: [read], unreadCount: 0 })
      }
      return Response.json({ items: [otherNotice, read], unreadCount: 1 })
    }
    if (url === notes + "/change/read" && method === "POST")
      return Response.json({ ok: true, updated: 1, unreadCount: 0 })
    if (url === "/api/mail/messages/shared-note/thread") {
      reading = true
      await hold
      return Response.json({ items: [{ ...letter, bodyText: "Late body" }] })
    }
    if (method === "DELETE" && url === shares + "/review%2Bdesk/leave") {
      left = true
      return Response.json({ error: "already left" }, { status: 409 })
    }
    unexpected.push(method + " " + url)
    return Response.json({ error: "unexpected" }, { status: 404 })
  })
  persistQueryCache(client)
  client.setQueryData(mine, { items: [own, shared] })
  client.setQueryData(list, { items: [letter] })
  client.setQueryData(["message", "mine"], { mailboxId: own.id, subject: "Keep me" })
  const snapshot = () => {
    window.dispatchEvent(new window.Event("pagehide"))
    return window.sessionStorage.getItem("blue-mail:query-cache") || ""
  }
  assert.ok(snapshot().includes(letter.subject))
  await act(async () =>
    root.render(
      <QueryClientProvider client={client}>
        <MailboxSharingSection mailboxes={[]} />
      </QueryClientProvider>
    )
  )
  await click(button("共享给我"))
  await waitFor(
    "share and notice",
    () => !!leaveIcon() && !!document.body.textContent?.includes(update.title)
  )
  await click(leaveIcon())
  const confirm = button("退出共享")
  assert.ok(confirm && !confirm.disabled)
  // React Query updates its cache before notifying React. Even a click on the
  // old, still enabled DOM node must recheck the reviewed version.
  version++
  await act(async () => {
    client.setQueryData(received, { items: [{ ...grant, version, allowAttachments: false }] })
    confirm.click()
  })
  await waitFor("changed grant", () => button("退出共享")?.disabled === true)
  assert.deepEqual(writes, [])
  assert.ok(document.querySelector('[role="dialog"]')?.textContent?.includes("共享记录已变化"))
  await click(button("取消"))
  assert.ok(document.body.textContent?.includes("仅正文"))
  const notice = [...document.querySelectorAll("button")].find((b) =>
    b.textContent?.includes(update.title)
  )
  await click(notice)
  await waitFor("earlier notification refresh", () => polls === 2)
  const pending = client.prefetchQuery({
    queryKey: thread,
    queryFn: () => api.messageThread(letter.id),
  })
  await waitFor("thread request", () => reading)
  await click(leaveIcon())
  await click(button("退出共享"))
  await waitFor(
    "leave reconciliation",
    () =>
      left &&
      !leaveIcon() &&
      !document.querySelector('[role="dialog"]') &&
      !!document.body.textContent?.includes(otherNotice.title)
  )
  await act(async () => {
    release()
    await pending
    await delay(0)
  })
  assert.deepEqual(unexpected, [])
  assert.deepEqual(writes, [
    "POST " + notes + "/change/read",
    "DELETE " + shares + "/review%2Bdesk/leave",
  ])
  assert.equal(polls, 3)
  assert.ok(!document.body.textContent?.includes(update.title))
  assert.ok(document.body.textContent?.includes(otherNotice.title))
  assert.deepEqual(client.getQueryData(received), { items: [] })
  assert.deepEqual(client.getQueryData(["message", "mine"]), {
    mailboxId: own.id,
    subject: "Keep me",
  })
  assert.ok(!snapshot().includes(letter.subject))
  const reopened = new QueryClient()
  t.after(() => reopened.clear())
  restoreQueryCache(reopened)
  for (const cache of [client, reopened]) {
    assert.deepEqual(cache.getQueryData(mine), { items: [own] })
    assert.equal(cache.getQueryData(list), undefined)
    assert.equal(cache.getQueryData(thread), undefined)
  }
})
