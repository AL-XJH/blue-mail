import { test } from "node:test"
import assert from "node:assert/strict"
import { setTimeout as delay } from "node:timers/promises"
import { click, button } from "./setup.mjs"
import { act, createElement as h } from "react"
import { createRoot } from "react-dom/client"
import { QueryClient, QueryClientProvider } from "@tanstack/react-query"
import { MemoryRouter } from "react-router-dom"

Object.defineProperty(globalThis, "localStorage", { value: window.localStorage })
const desktop = new window.EventTarget()
desktop.matches = false
window.matchMedia = () => desktop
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
    defaultOptions: { queries: { retry: false, gcTime: Infinity } },
  })
  const root = createRoot(document.getElementById("root"))
  t.after(async () => {
    await act(async () => root.unmount())
    client.clear()
    window.close()
  })
  t.mock.method(api, "me", async () => ({
    user: {
      id: "u",
      role: "user",
      displayName: "Ada",
      email: "ada@example.org",
      permissions: ["mail.contacts.manage"],
    },
  }))
  t.mock.method(api, "contacts", async () => ({
    items: [{ id: "contact", email: "test@example.org", name: "Test", note: "" }],
  }))
  await act(async () => {
    root.render(
      h(
        QueryClientProvider,
        { client },
        h(MemoryRouter, { initialEntries: ["/profile?tab=contacts"] }, h(ProfilePage))
      )
    )
  })
  for (let i = 0; i < 20 && !document.querySelector("input[type=search]"); i++)
    await act(async () => delay(10))
  const drawer = () => document.querySelector("[role=dialog]")
  const search = document.querySelector("input[type=search]")
  assert.ok(search)
  assert.equal(await shortcut(search), false)
  assert.equal(drawer(), null)
  assert.equal(await shortcut(), true)
  assert.ok(drawer())
  assert.ok(button("联系人管理"))
  await shortcut(document.body, { repeat: true })
  assert.ok(drawer())
  await shortcut(document.body, { ctrlKey: false, metaKey: true })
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
})
