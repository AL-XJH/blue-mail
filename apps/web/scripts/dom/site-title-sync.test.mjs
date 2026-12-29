import assert from "node:assert/strict"
import { test } from "node:test"
import "./setup.mjs"
import { act, createElement as h, Profiler } from "react"
import { createRoot } from "react-dom/client"
import { QueryClient, QueryClientProvider, QueryObserver } from "@tanstack/react-query"
const { SiteTitleSync } = await import("@/components/site-title-sync")
const { DEFAULT_SITE_TITLE } = await import("@/lib/constants")
const { api } = await import("@/lib/api")
const queryKey = ["public-settings"]

function mount(t, router) {
  const client = new QueryClient({
    defaultOptions: { queries: { gcTime: Infinity, staleTime: 10_000, retry: false } },
  })
  const root = createRoot(document.getElementById("root"))
  let renders = 0
  const fetch = t.mock.method(globalThis, "fetch", async () => Response.json({ siteTitle: "Next" }))
  t.after(async () => {
    await act(() => root.unmount())
    client.clear()
  })
  const render = () => act(() => root.render(h(QueryClientProvider, { client },
    h(Profiler, { id: "title", onRender: () => renders++ }, h(SiteTitleSync, { router })))))
  return { client, render, renders: () => renders, requests: () => fetch.mock.callCount() }
}

const flush = () => new Promise((resolve) => setTimeout(resolve, 0))

test("the title reuses recent mail settings while stricter observers still refresh", async (t) => {
  const page = mount(t)
  page.client.setQueryData(queryKey, { siteTitle: "Recent" }, { updatedAt: Date.now() - 60_000 })
  await page.render()
  assert.equal(page.requests(), 0)
  assert.equal(document.title, "Recent")
  const login = new QueryObserver(page.client, { queryKey, queryFn: api.publicSettings })
  await act(async () => {
    t.after(login.subscribe(() => {}))
await page.client.getQueryCache().find({ queryKey }).promise
    await flush()
  })
  assert.equal(page.requests(), 1)
  assert.equal(document.title, "Next")
})

test("unrelated public settings do not rerender the title and invalidation still refetches", async (t) => {
  const page = mount(t)
  page.client.setQueryData(queryKey, { siteTitle: "", mailAutoRefresh: false })
  await page.render()
  assert.equal(document.title, DEFAULT_SITE_TITLE)
  const before = page.renders()
  await act(async () => {
    page.client.setQueryData(queryKey, { siteTitle: "", mailAutoRefresh: true })
    await flush()
  })
  assert.equal(page.renders(), before)
  await act(async () => {
    await page.client.invalidateQueries({ queryKey })
    await flush()
  })
  assert.equal(page.requests(), 1)
  assert.equal(document.title, "Next")
})

test("the offline title follows renames and history restores without refetching settings", async (t) => {
  let online = false
  t.mock.getter(window.navigator, "onLine", () => online)
  const page = mount(t)
  page.client.setQueryData(queryKey, { siteTitle: "Inbox" })
  await page.render()
  assert.equal(document.title, "[离线] Inbox")
  await act(async () => {
    page.client.setQueryData(queryKey, { siteTitle: "Mail" })
    await flush()
  })
  assert.equal(document.title, "[离线] Mail")
  online = true
  await act(() => window.dispatchEvent(new Event("pageshow")))
  assert.equal(document.title, "Mail")
  online = false
  await act(() => window.dispatchEvent(new Event("offline")))
  assert.equal(document.title, "[离线] Mail")
  online = true
  await act(() => window.dispatchEvent(new Event("online")))
  assert.equal(document.title, "Mail")
  assert.equal(page.requests(), 0)
})

test("tab labels follow matched routes, never reflecting URL data or refetching on navigation", async (t) => {
  const { createBrowserRouter } = await import("react-router-dom")
  const router = createBrowserRouter([
    { path: "/login" }, { path: "/register" }, { path: "/tg" },
    { path: "/", children: [{ index: true }, { path: "admin" }, { path: "profile" }] },
    { path: "*" },
  ], { window })
  t.after(() => {
    router.dispose()
    window.history.replaceState({}, "", "/")
  })
  const page = mount(t, router)
  page.client.setQueryData(queryKey, { siteTitle: "Inbox" })
  await page.render()
  const go = (path) => act(async () => router.navigate(path))
  assert.equal(document.title, "Inbox")
  await go("/ADMIN/?section=users#details")
  assert.equal(document.title, "管理后台 · Inbox")
  const before = page.renders()
  await go("/admin?section=settings")
  assert.equal(page.renders(), before)
  await go("/profile")
  assert.equal(document.title, "个人设置 · Inbox")
  t.mock.getter(window.navigator, "onLine", () => false)
  await act(() => window.dispatchEvent(new Event("offline")))
  await go("/login?next=/profile")
  assert.equal(document.title, "[离线] 登录 · Inbox")
  await go("/register")
  assert.equal(document.title, "[离线] 注册 · Inbox")
  await go("/unknown-page")
  assert.equal(document.title, "[离线] 页面不存在 · Inbox")
  await go("/tg#example")
  assert.equal(document.title, "[离线] Inbox")
  assert.equal(page.requests(), 0)
})

test("malformed cached site titles fall back without breaking global effects and recover on update", async (t) => {
  const page = mount(t)
  page.client.setQueryData(queryKey, { siteTitle: { toString: null } })
  await page.render()
  assert.equal(document.title, DEFAULT_SITE_TITLE)
  for (const [siteTitle, expected] of [["   ", DEFAULT_SITE_TITLE], [42, DEFAULT_SITE_TITLE], ["  Demo   ", "Demo"]]) {
    await act(async () => {
      page.client.setQueryData(queryKey, { siteTitle })
      await flush()
    })
    assert.equal(document.title, expected)
  }
  assert.equal(page.requests(), 0)
})
