import { after, test } from "node:test"
import assert from "node:assert/strict"
import { registerHooks } from "node:module"
import { setTimeout as delay } from "node:timers/promises"
import { button, click } from "./setup.mjs"
import { act, createElement as h, Profiler } from "react"
import { createRoot } from "react-dom/client"
import { MemoryRouter } from "react-router-dom"
import { QueryClient, QueryClientProvider } from "@tanstack/react-query"

window.matchMedia = () => Object.assign(new window.EventTarget(), { matches: true })
const { authApi } = await import("@/lib/auth-api")
const { adminApi } = await import("@/lib/admin-api")
const { AdminPage } = await import("@/pages/admin")
const { clientPageSize } = await import("@/components/admin-config")
after(() => window.close())

async function waitFor(predicate) {
  for (let i = 0; i < 60 && !predicate(); i++) await act(async () => delay(10))
  assert.ok(predicate())
}

test("the overview pages DNS locally and still evaluates setup across the entire directory", async (t) => {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: 10000, gcTime: Infinity } },
  })
  const root = createRoot(document.getElementById("root"))
  t.after(async () => {
    await act(async () => root.unmount())
    client.clear()
  })
  t.mock.method(authApi, "me", async () => ({
    user: { id: "admin", role: "admin", displayName: "Test", permissions: [] },
  }))
  t.mock.method(authApi, "publicSettings", async () => ({}))
  t.mock.method(adminApi, "adminOverview", async () => ({ domains: 1000 }))
  t.mock.method(adminApi, "systemSettings", async () => ({}))
  const directory = Promise.withResolvers()
  const list = t.mock.method(adminApi, "domains", () => directory.promise)
  const items = Array.from({ length: 1000 }, (_, index) => ({
    id: String(index),
    name: "domain-" + index + ".example.org",
    dnsStatus: index === clientPageSize ? "ok" : "unknown",
  }))
  let renderTime = 0
  await act(async () => {
    root.render(
      h(
        QueryClientProvider,
        { client },
        h(
          MemoryRouter,
          { initialEntries: ["/admin"] },
          h(
            Profiler,
            {
              id: "overview",
              onRender: (_, __, ms) => {
                renderTime += ms
              },
            },
            h(AdminPage)
          )
        )
      )
    )
  })
  const main = () => document.querySelector("main").textContent
  await waitFor(() => document.querySelector("main") && main().includes("运行提示"))
  renderTime = 0
  await act(async () => directory.resolve({ items }))
  await waitFor(() => main().includes(items[0].name))
  const visibleCount = () => main().split(".example.org").length - 1
  t.diagnostic("DNS rows " + visibleCount() + ", React render " + renderTime.toFixed(1) + " ms")
  assert.equal(visibleCount(), clientPageSize)
  assert.ok(main().includes("至少一个域名 DNS 正常"))
  assert.ok(!main().includes(items[clientPageSize].name))
  await click(button("下一页"))
  assert.ok(main().includes(items[clientPageSize].name))
  assert.ok(!main().includes(items[0].name))
  assert.equal(list.mock.callCount(), 1)
  await act(async () => client.setQueryData(["admin", "domains"], { items: items.slice(0, 1) }))
  await waitFor(() => visibleCount() === 1)
  assert.ok(main().includes(items[0].name))
  assert.equal(button("下一页"), undefined)
  assert.ok(!main().includes("至少一个域名 DNS 正常"))

  const mailboxes = t.mock.method(adminApi, "mailboxes", async () => ({ items: [] }))
  const aliases = t.mock.method(adminApi, "aliases", async () => ({ items: [] }))
  const users = t.mock.method(adminApi, "users", async () => ({ items: [] }))
  const navigate = (section) =>
    click(document.querySelector('a[href="/admin?section=' + section + '"]'))
  const imports = []
  const loader = registerHooks({
    resolve(specifier, context, next) {
      if (["@/components/admin-messages", "@/components/admin-send-audit"].includes(specifier)) {
        imports.push(specifier)
      }
      return next(specifier, context)
    },
  })
  t.after(() => loader.deregister())
  await navigate("domains")
  await waitFor(() => button("统一收件"))
  assert.equal(mailboxes.mock.callCount(), 0)
  assert.equal(aliases.mock.callCount(), 0)
  await navigate("mailboxes")
  await waitFor(() => main().includes("暂无邮箱"))
  assert.equal(mailboxes.mock.callCount(), 1)
  assert.equal(users.mock.callCount(), 0)
  await navigate("aliases")
  await waitFor(() => main().includes("暂无别名转发"))
  assert.equal(aliases.mock.callCount(), 1)
  assert.equal(list.mock.callCount(), 1)
  const active = client
    .getQueryCache()
    .findAll({ queryKey: ["admin"] })
    .filter((q) => q.getObserversCount() > 0)
  t.diagnostic("alias section observed admin queries=" + active.length)
  assert.deepEqual(active.map((q) => q.queryKey[1]).sort(), ["aliases", "domains"])
  await act(async () => client.invalidateQueries({ queryKey: ["admin", "mailboxes"] }))
  assert.equal(mailboxes.mock.callCount(), 1)
  await navigate("mailboxes")
  await waitFor(() => mailboxes.mock.callCount() === 2 && main().includes("暂无邮箱"))

  const messages = t.mock.method(adminApi, "adminMessages", async () => ({ items: [] }))
  const audit = t.mock.method(adminApi, "adminSendAudit", async () => ({ items: [] }))
  await navigate("messages")
  await waitFor(() => main().includes("暂无邮件"))
  assert.deepEqual(imports, ["@/components/admin-messages"])
  assert.equal(messages.mock.callCount(), 1)
  assert.equal(audit.mock.callCount(), 0)
  await navigate("sendAudit")
  await waitFor(() => main().includes("暂无发送审计"))
  assert.deepEqual(imports, ["@/components/admin-messages", "@/components/admin-send-audit"])
  assert.equal(messages.mock.callCount(), 1)
  assert.equal(audit.mock.callCount(), 1)
})

test("admin navigation aborts unused requests and preserves a shared directory request", async (t) => {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: 10000, gcTime: Infinity } },
  })
  const root = createRoot(document.getElementById("root"))
  t.after(async () => {
    await act(async () => root.unmount())
    client.clear()
  })
  t.mock.method(authApi, "me", async () => ({
    user: { id: "admin", role: "admin", displayName: "Test", permissions: [] },
  }))
  t.mock.method(authApi, "publicSettings", async () => ({}))
  const reads = new Map()
  t.mock.method(globalThis, "fetch", (path, { signal }) => {
    const pending = Promise.withResolvers()
    const calls = reads.get(path) || []
    reads.set(path, [...calls, { signal, resolve: pending.resolve }])
    return pending.promise
  })
  const requests = (endpoint) => reads.get("/api/admin/" + endpoint) || []
  await act(async () => {
    root.render(
      h(
        QueryClientProvider,
        { client },
        h(MemoryRouter, { initialEntries: ["/admin"] }, h(AdminPage))
      )
    )
  })
  await waitFor(() =>
    ["overview", "settings", "domains"].every((key) => requests(key).length === 1)
  )
  const navigate = (section) =>
    click(document.querySelector('a[href="/admin?section=' + section + '"]'))
  const start = performance.now()
  await navigate("domains")
  await waitFor(() => document.querySelector('[aria-current="page"][href$="=domains"]'))
  const cancelled = ["overview", "settings"].filter((key) => requests(key)[0].signal.aborted)
  t.diagnostic(
    "cancelled requests=" +
      cancelled.length +
      "/2, navigation=" +
      (performance.now() - start).toFixed(1) +
      " ms"
  )
  assert.deepEqual(cancelled, ["overview", "settings"])
  assert.equal(requests("domains").length, 1)
  assert.equal(requests("domains")[0].signal.aborted, false)
  await act(async () => requests("domains")[0].resolve(Response.json({ items: [] })))
  await navigate("overview")
  await waitFor(() => ["overview", "settings"].every((key) => requests(key).length === 2))
  await act(async () => {
    requests("overview")[1].resolve(Response.json({ domains: 3 }))
    requests("settings")[1].resolve(Response.json({}))
    // Simulate a transport that still completes after receiving the abort signal.
    requests("overview")[0].resolve(Response.json({ domains: 99 }))
    requests("settings")[0].resolve(new Response(null, { status: 401 }))
  })
  await waitFor(() => client.getQueryData(["admin", "overview"])?.domains === 3)
  assert.equal(requests("domains").length, 1)
})
