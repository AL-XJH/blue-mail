import { test } from "node:test"
import assert from "node:assert/strict"
import { setTimeout as delay } from "node:timers/promises"
import { click, button } from "./setup.mjs"
import { act, createElement as h } from "react"
import { createRoot } from "react-dom/client"
import { QueryClient, QueryClientProvider } from "@tanstack/react-query"
import { MemoryRouter } from "react-router-dom"

Object.defineProperty(globalThis, "localStorage", { value: window.localStorage })
window.matchMedia = () => Object.assign(new window.EventTarget(), { matches: true })
const { authApi } = await import("@/lib/auth-api")
const { ProfilePage } = await import("@/pages/profile")
const { api } = await import("@/lib/api")

test("remote image changes stay locked across navigation and reconcile uncertain saves", async (t) => {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: 60000 } },
  })
  const root = createRoot(document.getElementById("root"))
  t.after(async () => {
    await act(async () => root.unmount())
    client.clear()
    window.close()
  })
  let reads = 0
  t.mock.method(authApi, "me", async () => ({
    user: {
      id: "user",
      role: "user",
      email: "user@example.org",
      displayName: "Alice",
      permissions: [],
    },
    preferences: { showRemoteImages: ++reads === 1 },
  }))
  t.mock.method(authApi, "publicSettings", async () => ({}))
  t.mock.method(api, "linuxDoIdentity", async () => ({ linked: false }))
  t.mock.method(api, "telegramSettings", async () => ({ available: false }))
  const save = Promise.withResolvers()
  const request = t.mock.method(api, "updatePreferences", () => save.promise)
  const toggle = () =>
    [...document.querySelectorAll("[role=switch]")].find((node) =>
      node.parentElement.textContent.includes("默认显示远程图片")
    )
  async function show(key) {
    await act(async () =>
      root.render(h(QueryClientProvider, { client }, h(MemoryRouter, { key }, h(ProfilePage))))
    )
    for (let i = 0; i < 30 && !toggle(); i++) await act(async () => delay(10))
    assert.ok(button("保存资料"))
  }
  await show("first")
  assert.equal(toggle().getAttribute("aria-checked"), "true")
  await click(toggle())
  await show("returned")
  assert.ok(toggle().disabled)
  assert.equal(request.mock.callCount(), 1)
  await act(async () => {
    save.reject(new Error("lost receipt"))
    await delay(20)
  })
  assert.equal(reads, 2)
  assert.equal(toggle().disabled, false)
  assert.equal(toggle().getAttribute("aria-checked"), "false")
})
