import { after, test } from "node:test"
import assert from "node:assert/strict"
import { setTimeout as delay } from "node:timers/promises"
import { click, button } from "./setup.mjs"
import { act, createElement as h } from "react"
import { createRoot } from "react-dom/client"
import { onlineManager, QueryClient, QueryClientProvider } from "@tanstack/react-query"
import { MemoryRouter } from "react-router-dom"

Object.defineProperty(globalThis, "localStorage", { value: window.localStorage })
window.matchMedia = () => Object.assign(new window.EventTarget(), { matches: true })
const { ProfilePage } = await import("@/pages/profile")
const { api } = await import("@/lib/api")

after(() => window.close())
async function mount(t) {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: 60000 } },
  })
  const root = createRoot(document.getElementById("root"))
  t.after(async () => {
    await act(async () => root.unmount())
    client.clear()
    onlineManager.setOnline(true)
  })
  const user = {
    id: "user",
    role: "user",
    email: "user@example.org",
    displayName: "Alice",
    permissions: ["mail.access", "mail.stats.view", "mail.messages.organize"],
  }
  const box = { id: "box", userId: user.id, address: "box@example.org", access: "owner" }
  const key = ["messages", box.id, "folder", "Trash"]
  t.mock.method(api, "me", async () => ({ user }))
  t.mock.method(api, "myOwnedMailboxes", async () => ({ items: [box] }))
  const reads = t.mock.method(api, "mailStats", async () => ({ totalMessages: 0, byFolder: [] }))
  const save = Promise.withResolvers()
  const request = t.mock.method(api, "cleanupMail", () => save.promise)
  const trash = () =>
    [...document.querySelectorAll("button")].find((node) => node.textContent.includes("清空回收站"))
  async function show(key) {
    await act(async () =>
      root.render(
        h(
          QueryClientProvider,
          { client },
          h(MemoryRouter, { key, initialEntries: ["/profile?tab=stats"] }, h(ProfilePage))
        )
      )
    )
    for (let i = 0; i < 40 && !trash(); i++) await act(async () => delay(10))
    assert.ok(trash())
  }
  await show("first")
  client.setQueryData(key, ["old"])
  return { client, box, key, request, reads, show, save, trash }
}

test("cleanup cannot be queued offline or run twice, and a lost response drops stale mail", async (t) => {
  const { client, box, key, request, reads, show, save, trash } = await mount(t)
  await click(trash())
  assert.ok(document.querySelector("[role=dialog]").textContent.includes(box.address))
  onlineManager.setOnline(false)
  await click(button("确认清空"))
  assert.equal(request.mock.callCount(), 1)
  assert.deepEqual(request.mock.calls[0].arguments[0], { mailboxId: box.id, target: "empty-trash" })
  await show("returned")
  assert.ok(trash().disabled)
  await act(async () => {
    onlineManager.setOnline(true)
    save.reject(new Error("lost receipt"))
    await delay(25)
  })
  assert.equal(request.mock.callCount(), 1)
  assert.equal(client.getQueryData(key), undefined)
  assert.equal(reads.mock.callCount(), 2)
  const { startAuthSession } = await import("@/lib/auth-session")
  await click(trash())
  await act(async () => {
    button("确认清空").click()
    startAuthSession(client)
  })
  assert.equal(request.mock.callCount(), 1)
})

const owned = ["mailboxes", "owned"]
const report = ["mail-stats-full", "box"]
const newStats = {
  totalMessages: 1,
  byFolder: [{ role: "trash", folder: "Trash", count: 1, unread: 1, bytes: 100 }],
}

for (const [change, replace] of [
  [
    "mailbox address",
    (client, box) =>
      client.setQueryData(owned, { items: [{ ...box, address: "other@example.org" }] }),
  ],
  ["trash count", (client) => client.setQueryData(report, newStats)],
  [
    "mailbox access",
    (client, box) => client.setQueryData(owned, { items: [{ ...box, access: "read" }] }),
  ],
]) {
  test("cleanup cannot use old consent after a change to the " + change, async (t) => {
    const { client, box, request, trash } = await mount(t)
    await click(trash())
    await act(async () => {
      replace(client, box)
      await delay(20)
    })
    assert.ok(!button("确认清空"))
    assert.equal(request.mock.callCount(), 0)
  })

  test("cleanup rechecks the " + change + " between confirmation and dispatch", async (t) => {
    const { client, box, request, trash, key } = await mount(t)
    await click(trash())
    await act(async () => {
      button("确认清空").click()
      assert.equal(client.isMutating(), 1)
      replace(client, box)
      await delay(20)
    })
    assert.equal(request.mock.callCount(), 0)
    assert.deepEqual(client.getQueryData(key), ["old"])
  })
}

test("activity outside Trash does not revoke confirmation or change the cleanup request", async (t) => {
  const { client, request, trash, save } = await mount(t)
  await click(trash())
  await act(async () => {
    client.setQueryData(report, {
      ...newStats,
      byFolder: [{ role: "inbox", folder: "Inbox", count: 1, unread: 1, bytes: 100 }],
    })
    await delay(20)
  })
  await click(button("确认清空"))
  assert.equal(request.mock.callCount(), 1)
  assert.deepEqual(request.mock.calls[0].arguments, [{ mailboxId: "box", target: "empty-trash" }])
  await act(async () => save.resolve({ ok: true, affected: 0 }))
})
