import { after, test } from "node:test"
import assert from "node:assert/strict"
import { setTimeout as delay } from "node:timers/promises"
import { button, click, input } from "./setup.mjs"
import { act, createElement as h } from "react"
import { createRoot } from "react-dom/client"
import { onlineManager, QueryClient, QueryClientProvider } from "@tanstack/react-query"
import { MemoryRouter } from "react-router-dom"

Object.defineProperty(globalThis, "localStorage", { value: window.localStorage })
globalThis.FormData = window.FormData
window.matchMedia = () => Object.assign(new window.EventTarget(), { matches: true })
const { authApi } = await import("@/lib/auth-api")
const { ProfilePage } = await import("@/pages/profile")
const { api } = await import("@/lib/api")

after(() => window.close())

test("an offline mailbox application fails immediately and is never replayed on reconnect", async (t) => {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: 60000 } },
  })
  const root = createRoot(document.getElementById("root"))
  t.after(async () => {
    await act(async () => root.unmount())
    client.clear()
    onlineManager.setOnline(true)
  })
  t.mock.method(authApi, "me", async () => ({
    user: {
      id: "u",
      role: "user",
      email: "user@example.org",
      displayName: "User",
      permissions: ["mail.mailboxes.apply"],
      limits: {},
    },
  }))
  t.mock.method(authApi, "publicSettings", async () => ({}))
  t.mock.method(api, "mailboxApplyOptions", async () => ({
    enabled: true,
    domains: [{ id: "domain", name: "example.org" }],
  }))
  const request = t.mock.method(api, "applyMailbox", async () => {
    throw new Error("offline")
  })

  await act(async () =>
    root.render(
      h(
        QueryClientProvider,
        { client },
        h(MemoryRouter, { initialEntries: ["/profile?tab=mailboxes"] }, h(ProfilePage))
      )
    )
  )
  for (let i = 0; i < 100 && !button("申请邮箱"); i++) await act(async () => delay(10))
  assert.ok(button("申请邮箱"))
  await click(button("申请邮箱"))
  await input(document.querySelector("[role=dialog] input[name=localPart]"), "newbox")
  onlineManager.setOnline(false)
  await click(button("申请"))
  for (let i = 0; i < 40 && request.mock.callCount() === 0; i++) await act(async () => delay(10))
  assert.equal(request.mock.callCount(), 1)
  assert.deepEqual(request.mock.calls[0].arguments[0], {
    domainId: "domain",
    localPart: "newbox",
    displayName: "",
  })
  onlineManager.setOnline(true)
  await act(async () => delay(30))
  assert.equal(request.mock.callCount(), 1)
})
