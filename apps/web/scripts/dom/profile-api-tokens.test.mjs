import { after, test } from "node:test"
import assert from "node:assert/strict"
import { click, button, input } from "./setup.mjs"
import { act, createElement as h } from "react"
import { createRoot } from "react-dom/client"

const { default: ApiTokensSection } = await import("@/components/profile-api-tokens")
after(() => window.close())
async function mount(t, items) {
  const root = createRoot(document.getElementById("root"))
  t.after(async () => {
    await act(async () => root.unmount())
  })
  const onUpdate = t.mock.fn()
  await act(async () =>
    root.render(h(ApiTokensSection, { user: { role: "user", permissions: [] }, items, onUpdate }))
  )
  return onUpdate
}
const sample = {
  id: "entry",
  name: "Sample",
  disabled: true,
  revoked: false,
  scopes: ["messages:read"],
  expiresAt: "2099-01-01T00:00:00Z",
  createdAt: "2026-01-01T00:00:00Z",
}

test("scope searches and permission edits reuse off-page token metadata", async (t) => {
  let expiries = 0
  let scopes = 0
  const history = Array.from({ length: 2000 }, (_, index) => ({
    ...sample,
    id: String(index),
    name: "Service " + index,
    get expiresAt() {
      if (index > 50) expiries++
      return sample.expiresAt
    },
    get scopes() {
      if (index > 50) scopes++
      return sample.scopes
    },
  }))
  await mount(t, [sample, ...history])
  const search = document.querySelector('input[type="search"]')
  await input(search, "sample")
  expiries = scopes = 0
  const start = performance.now()
  for (const value of ["Sample 读取", "sample messages:read", "sample 发送", "sample"]) {
    await input(search, value)
    assert.equal(!!button("编辑权限"), value !== "sample 发送")
  }
  t.diagnostic("search ms=" + (performance.now() - start).toFixed(1))
  await click(button("编辑权限"))
  const password = document.querySelector('[role="dialog"] input[type="password"]')
  for (const value of ["a", "ab", "abc"]) await input(password, value)
  assert.deepEqual({ expiries, scopes }, { expiries: 0, scopes: 0 })
})

test("disabled tokens expire while editing and after a hidden tab resumes", async (t) => {
  const now = Date.parse("2026-01-01T00:00:00Z")
  t.mock.timers.enable({ apis: ["Date", "setTimeout"], now })
  t.mock.method(window, "setTimeout", globalThis.setTimeout)
  t.mock.method(window, "clearTimeout", globalThis.clearTimeout)
  const onUpdate = await mount(t, [
    { ...sample, expiresAt: new Date(now + 1000).toISOString() },
    { ...sample, id: "later", expiresAt: new Date(now + 3000).toISOString() },
  ])
  await click(button("启用"))
  await act(async () => t.mock.timers.tick(1000))
  assert.ok(document.querySelector('[role="alert"]').textContent.includes("过期"))
  await click(button("取消"))
  const disabled = () =>
    [...document.querySelectorAll("button")]
      .filter((node) => node.textContent === "启用")
      .map((node) => node.disabled)
  assert.deepEqual(disabled(), [true, false])
  async function hide(hidden) {
    await act(async () => {
      Object.defineProperty(document, "hidden", { value: hidden, configurable: true })
      document.dispatchEvent(new Event("visibilitychange"))
    })
  }
  await hide(true)
  await act(async () => t.mock.timers.tick(3000))
  await hide(false)
  assert.deepEqual(disabled(), [true, true])
  assert.equal(onUpdate.mock.callCount(), 0)
})

test("the token tab restores the write lock on remount and reconciles a late disable once", async (t) => {
  const { QueryClient, QueryClientProvider } = await import("@tanstack/react-query")
  const { default: ApiTokensTab } = await import("@/components/profile-api-tokens-tab")
  const { api } = await import("@/lib/api")
  const { setTimeout: delay } = await import("node:timers/promises")
  const client = new QueryClient({ defaultOptions: { queries: { gcTime: Infinity } } })
  const root = createRoot(document.getElementById("root"))
  t.after(async () => {
    await act(async () => root.unmount())
    client.clear()
  })
  const items = [{ ...sample, disabled: false }]
  client.setQueryData(["api-tokens"], { items })
  const pending = Promise.withResolvers()
  const update = t.mock.method(api, "updateApiToken", () => pending.promise)
  const show = (key) =>
    act(async () =>
      root.render(
        h(
          QueryClientProvider,
          { client },
          h(ApiTokensTab, { key, user: { role: "user", permissions: [] }, items })
        )
      )
    )
  await show("first")
  await click(button("禁用"))
  await show("second")
  assert.ok(button("禁用").disabled)
  await click(button("禁用"))
  await act(async () => {
    pending.resolve(sample)
  })
  // React Query batches the remounted observer's notification after the cache write.
  for (let i = 0; i < 100 && button("禁用").disabled; i++) {
    await act(async () => delay(5))
  }
  assert.equal(update.mock.callCount(), 1)
  assert.deepEqual(client.getQueryData(["api-tokens"]), { items: [sample] })
  assert.equal(button("禁用").disabled, false)
})
