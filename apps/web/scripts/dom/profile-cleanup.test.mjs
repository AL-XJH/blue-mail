import { test } from "node:test"
import assert from "node:assert/strict"
import { setTimeout as delay } from "node:timers/promises"
import { click, button } from "./setup.mjs"
import { act, createElement as h } from "react"
import { createRoot } from "react-dom/client"
import { onlineManager, QueryClient, QueryClientProvider } from "@tanstack/react-query"
import { MemoryRouter } from "react-router-dom"

Object.defineProperty(globalThis, "localStorage", { value: window.localStorage })
window.matchMedia = () => Object.assign(new window.EventTarget(), { matches: true })
const { authApi } = await import("@/lib/auth-api")
const { ProfilePage } = await import("@/pages/profile")
const { api } = await import("@/lib/api")

test("cleanup cannot be queued offline or run twice, and a lost response drops stale mail", async (t) => {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: 60000 } },
  })
  const root = createRoot(document.getElementById("root"))
  t.after(async () => {
    await act(async () => root.unmount())
    client.clear()
    onlineManager.setOnline(true)
    window.close()
  })
  const user = {
    id: "user",
    role: "user",
    email: "user@example.org",
    displayName: "Alice",
    permissions: ["mail.access", "mail.stats.view", "mail.messages.organize"],
  }
  const box = { id: "box", address: "box@example.org", access: "owner" }
  const key = ["messages", box.id, "folder", "Trash"]
  client.setQueryData(key, ["old"])
  t.mock.method(authApi, "me", async () => ({ user }))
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
})
