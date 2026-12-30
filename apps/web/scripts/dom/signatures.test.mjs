import { test } from "node:test"
import assert from "node:assert/strict"
import { setTimeout as delay } from "node:timers/promises"
import { click, button } from "./setup.mjs"
import { act, createElement as h } from "react"
import { createRoot } from "react-dom/client"
import { QueryClient, QueryClientProvider } from "@tanstack/react-query"
import { MemoryRouter } from "react-router-dom"

Object.defineProperty(globalThis, "localStorage", { value: window.localStorage })
window.matchMedia = () => ({ matches: true, addEventListener() {}, removeEventListener() {} })
globalThis.HTMLTextAreaElement = window.HTMLTextAreaElement
globalThis.FormData = window.FormData
const { authApi } = await import("@/lib/auth-api")
const { ProfilePage } = await import("@/pages/profile")
const { api } = await import("@/lib/api")

test("lost signature receipts preserve the form and refresh defaults without repeating writes", async (t) => {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, gcTime: Infinity } },
  })
  const root = createRoot(document.getElementById("root"))
  t.after(async () => {
    await act(async () => root.unmount())
    client.clear()
    window.close()
  })
  t.mock.method(authApi, "me", async () => ({
    user: { id: "u", role: "user", permissions: ["mail.signatures.manage"] },
  }))
  t.mock.method(authApi, "publicSettings", async () => ({}))
  t.mock.method(api, "myOwnedMailboxes", async () => ({ items: [] }))
  const list = t.mock.method(api, "signatures", async () => ({ items: [] }))
  const writes = t.mock.method(globalThis, "fetch", async () => new Response(null, { status: 204 }))
  const key = ["signature", "default", "box"]
  await act(async () =>
    root.render(
      h(
        QueryClientProvider,
        { client },
        h(MemoryRouter, { initialEntries: ["/profile?tab=signatures"] }, h(ProfilePage))
      )
    )
  )
  for (let i = 0; i < 30 && !button("创建签名"); i++) await act(async () => delay(10))
  client.setQueryData(key, { signature: null })
  const name = document.querySelector("input[name=name]")
  const content = document.querySelector("textarea[name=content]")
  name.value = "Work"
  content.value = "Saved locally"
  const before = list.mock.callCount()
  await click(button("创建签名"))
  await act(async () => delay(10))
  assert.equal(writes.mock.callCount(), 1)
  assert.equal(writes.mock.calls[0].arguments[0], "/api/me/signatures")
  assert.equal(list.mock.callCount(), before + 1)
  // A composer uses cached defaults immediately. A reset must remove the snapshot.
  assert.equal(client.getQueryData(key), undefined)
  assert.equal(client.getQueryState(key)?.status, "pending")
  assert.equal(name.value, "Work")
  assert.equal(content.value, "Saved locally")
})
