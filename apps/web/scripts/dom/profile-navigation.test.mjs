import { test } from "node:test"
import assert from "node:assert/strict"
import { setTimeout as delay } from "node:timers/promises"
import { click, button } from "./setup.mjs"
import { act, createElement as h, Profiler } from "react"
import { createRoot } from "react-dom/client"
import { QueryClient, QueryClientProvider } from "@tanstack/react-query"
import { MemoryRouter } from "react-router-dom"

Object.defineProperty(globalThis, "localStorage", { value: window.localStorage })
const desktop = new window.EventTarget()
desktop.matches = false
window.matchMedia = () => desktop
const { authApi } = await import("@/lib/auth-api")
const { ProfilePage } = await import("@/pages/profile")
const { api } = await import("@/lib/api")

async function shortcut(target = document.body, options = {}) {
  const event = new window.KeyboardEvent("keydown", {
    key: "b",
    ctrlKey: true,
    bubbles: true,
    cancelable: true,
    ...options,
  })
  await act(async () => {
    target.dispatchEvent(event)
  })
  return event.defaultPrevented
}

async function resize(matches) {
  await act(async () => {
    desktop.matches = matches
    desktop.dispatchEvent(new Event("change"))
  })
}

test("profile shortcuts operate the visible drawer and panel without changing other sidebar preferences", async (t) => {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, gcTime: Infinity, staleTime: 60000 } },
  })
  const root = createRoot(document.getElementById("root"))
  t.after(async () => {
    await act(async () => root.unmount())
    client.clear()
    window.close()
  })
  t.mock.method(authApi, "me", async () => ({
    user: {
      id: "u",
      role: "user",
      displayName: "Ada",
      email: "ada@example.org",
      permissions: ["mail.contacts.manage"],
    },
  }))
  const settings = t.mock.method(authApi, "publicSettings", async () => ({}))
  const tokens = t.mock.method(api, "apiTokens", async () => ({ items: [] }))
  const contacts = t.mock.method(api, "contacts", async () => ({
    items: [{ id: "contact", email: "test@example.org", name: "Test", note: "" }],
  }))
  const renders = t.mock.fn()
  await act(async () => {
    root.render(
      h(
        QueryClientProvider,
        { client },
        h(
          MemoryRouter,
          { initialEntries: ["/profile?tab=contacts"] },
          h(Profiler, { id: "profile", onRender: renders }, h(ProfilePage))
        )
      )
    )
  })
  for (let i = 0; i < 20 && !document.querySelector("input[type=search]"); i++)
    await act(async () => delay(10))
  const drawer = () => document.querySelector("[role=dialog]")
  const search = document.querySelector("input[type=search]")
  assert.ok(search)
  await act(async () => delay(20))
  const idle = renders.mock.callCount()
  for (const value of [true, false]) {
    await act(async () => {
      Object.defineProperty(document, "hidden", { value, configurable: true })
      document.dispatchEvent(new Event("visibilitychange"))
    })
  }
  assert.equal(renders.mock.callCount() - idle, 0)
  // A write started before navigation may still settle while the contact list is visible.
  for (const mutationKey of [
    ["profile-signature"],
    ["profile-credential", "api-tokens"],
    ["profile-rule", "forward-address"],
    ["profile-credential", "telegram"],
  ]) {
    const pending = Promise.withResolvers()
    const mutation = client
      .getMutationCache()
      .build(client, { mutationKey, mutationFn: () => pending.promise })
    let done
    await act(async () => {
      done = mutation.execute()
      await delay(15)
    })
    await act(async () => {
      pending.resolve()
      await done
      await delay(15)
    })
  }
  t.diagnostic(
    "inactive writes triggered " + (renders.mock.callCount() - idle) + " contact commits"
  )
  assert.equal(renders.mock.callCount() - idle, 0)
  assert.equal(await shortcut(search), false)
  assert.equal(drawer(), null)
  assert.equal(await shortcut(), true)
  assert.ok(drawer())
  assert.ok(button("联系人管理"))
  await shortcut(document.body, { repeat: true })
  assert.ok(drawer())
  await click(button("主题外观"))
  for (let i = 0; i < 20 && !button("完成"); i++) await act(async () => delay(10))
  assert.ok(button("完成"))
  assert.equal(await shortcut(button("完成")), false)
  assert.ok(button("完成"))
  await click(button("完成"))
  const contactNav = button("联系人管理")
  assert.ok(drawer().contains(contactNav))
  await act(() => contactNav.focus())
  assert.equal(await shortcut(document.activeElement, { ctrlKey: false, metaKey: true }), true)
  assert.equal(drawer(), null)
  await click(document.querySelector('[aria-label="打开导航"]'))
  await resize(true)
  assert.ok(button("收起侧栏"))
  await shortcut()
  assert.ok(document.querySelector('[aria-label="展开侧栏"]'))
  assert.equal(
    document.querySelector("[aria-current=page]").getAttribute("aria-label"),
    "联系人管理"
  )
  assert.equal(document.cookie, "")
  await resize(false)
  assert.equal(drawer(), null)
  await shortcut()
  assert.ok(button("联系人管理"))
  await click(button("联系人管理"))
  assert.equal(drawer(), null)
  await resize(true)
  assert.ok(button("收起侧栏"))
  await click(button("导出"))
  await shortcut(button("取消"))
  assert.ok(button("收起侧栏"))
  await click(button("取消"))
  await click(button("API Token"))
  for (let i = 0; i < 50 && !button("创建 Token"); i++) await act(async () => delay(10))
  assert.ok(button("创建 Token"))
  await act(async () => delay(30))
  const observers = client
    .getQueryCache()
    .getAll()
    .filter((q) => q.getObserversCount() > 0)
  const start = renders.mock.callCount()
  await act(async () => {
    client.setQueryData(["contacts"], {
      items: [{ id: "contact", email: "new@example.org", name: "Updated", note: "" }],
    })
    await delay(20)
  })
  t.diagnostic(
    "token tab observed queries=" +
      observers.length +
      ", renders from hidden contact refresh=" +
      (renders.mock.callCount() - start) +
      ", public settings reads=" +
      settings.mock.callCount()
  )
  assert.equal(renders.mock.callCount(), start)
  assert.equal(
    client
      .getQueryCache()
      .find({ queryKey: ["contacts"] })
      .getObserversCount(),
    0
  )
  assert.equal(settings.mock.callCount(), 0)
  await click(button("联系人管理"))
  assert.ok(document.querySelector("main").textContent.includes("new@example.org"))
  assert.equal(contacts.mock.callCount(), 1)
  assert.equal(tokens.mock.callCount(), 1)
})
