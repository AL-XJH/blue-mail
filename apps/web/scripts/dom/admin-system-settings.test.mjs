import { after, test } from "node:test"
import assert from "node:assert/strict"
import { setTimeout as delay } from "node:timers/promises"
import { button, click } from "./setup.mjs"
import { act, createElement as h } from "react"
import { createRoot } from "react-dom/client"
import { onlineManager, QueryClient, QueryClientProvider } from "@tanstack/react-query"

const { authApi } = await import("@/lib/auth-api")
const { adminApi } = await import("@/lib/admin-api")
const { default: Settings } = await import("@/components/admin-system-settings")
const { fetchMe } = await import("@/hooks/use-me")
const { startAuthSession } = await import("@/lib/auth-session")
globalThis.FormData = window.FormData
after(() => window.close())
const remove = () => document.querySelector('[aria-label="移除网站图标"]')
const confirm = () => document.querySelector('[role="dialog"] button[type="submit"]')
async function waitFor(predicate) {
  for (let i = 0; i < 60 && !predicate(); i++) await act(async () => delay(10))
  assert.ok(predicate())
}

async function mount(t, handler) {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: 60000 } },
  })
  const root = createRoot(document.getElementById("root"))
  const icon = document.createElement("link")
  icon.rel = "icon"
  icon.href = "/original.ico"
  document.head.append(icon)
  t.after(async () => {
    await act(async () => root.unmount())
    client.clear()
    onlineManager.setOnline(true)
    icon.remove()
  })
  t.mock.method(authApi, "me", async () => ({ user: { id: "admin", role: "admin", permissions: [] } }))
  t.mock.method(adminApi, "senderLogoPack", async () => ({ files: 0 }))
  await client.fetchQuery({ queryKey: ["me"], queryFn: fetchMe })
  const fetch = t.mock.method(globalThis, "fetch", handler)
  const show = (key) =>
    act(async () =>
      root.render(
        h(
          QueryClientProvider,
          { client },
          h(Settings, { key, settings: { siteTitle: "Test", publicHostname: "example.org" } })
        )
      )
    )
  await show("initial")
  await waitFor(remove)
  return { client, fetch, icon, show, root }
}

test("offline icon removal is attempted once and never replayed on reconnect", async (t) => {
  const { client, fetch } = await mount(t, async () => {
    throw new TypeError("offline")
  })
  await click(remove())
  onlineManager.setOnline(false)
  await click(confirm())
  assert.equal(fetch.mock.callCount(), 1)
  assert.equal(client.isMutating(), 0)
  await act(async () => onlineManager.setOnline(true))
  assert.equal(fetch.mock.callCount(), 1)
})

test("favicon changes wait for an affirmative receipt and stay exclusive across remounts", async (t) => {
  const pending = Promise.withResolvers()
  const { icon, show, fetch } = await mount(t, () => pending.promise)
  await click(remove())
  await click(confirm())
  await show("again")
  assert.ok(remove().disabled && document.querySelector('input[type="file"]').disabled)
  await act(async () => pending.resolve(new Response(null, { status: 204 })))
  await waitFor(() => !remove().disabled)
  assert.equal(icon.getAttribute("href"), "/original.ico")
  fetch.mock.mockImplementation(async () => Response.json({ ok: true }))
  await click(remove())
  await click(confirm())
  await waitFor(() => icon.getAttribute("href") === "/favicon.ico")
  assert.equal(fetch.mock.callCount(), 2)
})

test("a session change during confirmation prevents the previous admin's icon write", async (t) => {
  const { client, fetch, root } = await mount(t, async () => Response.json({ ok: true }))
  await click(remove())
  await act(async () => {
    confirm().click()
    root.render(null)
    startAuthSession(client)
  })
  assert.equal(fetch.mock.callCount(), 0)
})

test("a pack update survives navigation and checks the final state on an uncertain response", async (t) => {
  const pending = Promise.withResolvers()
  const { show, fetch } = await mount(t, () => pending.promise)
  const reads = adminApi.senderLogoPack.mock.callCount()
  await click(button("从 GitHub 下载并应用"))
  await click(confirm())
  await show("new")
  assert.ok(button("正在下载并解压...").disabled)
  await act(async () => pending.resolve(Response.json({ ok: false })))
  await waitFor(() => button("从 GitHub 下载并应用"))
  assert.equal(adminApi.senderLogoPack.mock.callCount(), reads + 1)
  assert.equal(fetch.mock.callCount(), 1)
})

test("a decoded custom icon overrides all defaults and a stale probe cannot undo removal", async (t) => {
  const { watchSiteIcon, setSiteIcon } = await import("@/lib/site-icon")
  const ico = document.createElement("link")
  ico.rel = "icon"
  ico.href = "/api/favicon.ico"
  const svg = ico.cloneNode()
  svg.rel = ""
  svg.dataset.defaultIcon = ""
  svg.href = "/favicon-small.svg"
  document.head.append(ico, svg)
  const previous = globalThis.Image
  let probe
  globalThis.Image = class { constructor() { probe = this } }
  t.after(() => {
    ico.remove()
    svg.remove()
    globalThis.Image = previous
  })
  const cleanup = watchSiteIcon()
  assert.equal(svg.rel, "")
  assert.equal(ico.getAttribute("href"), "/api/favicon.ico")
  probe.onload()
  assert.equal(ico.getAttribute("href"), "/api/favicon.ico")
  assert.equal(svg.rel, "")
  cleanup()
  const stop = watchSiteIcon()
  setSiteIcon(false)
  probe.onload()
  assert.equal(ico.getAttribute("href"), "/favicon.ico")
  assert.equal(svg.rel, "icon")
  stop()
  const fallback = watchSiteIcon()
  probe.onerror()
  assert.equal(ico.getAttribute("href"), "/favicon.ico")
  assert.equal(svg.rel, "icon")
  fallback()
  const late = watchSiteIcon()
  setSiteIcon(true, "/api/favicon.ico?v=2")
  probe.onerror()
  assert.equal(ico.getAttribute("href"), "/api/favicon.ico?v=2")
  assert.equal(svg.rel, "")
  late()
})
