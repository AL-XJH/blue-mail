// node --import ./scripts/dom/setup.mjs --test src/lib/admin-queue-refresh.lane9.test.tsx
import assert from "node:assert/strict"
import { after, test, type TestContext } from "node:test"
import { setTimeout as delay } from "node:timers/promises"
import { act } from "react"
import { MemoryRouter } from "react-router-dom"
import { createRoot } from "react-dom/client"
import { QueryClient, QueryClientProvider } from "@tanstack/react-query"
import AdminDeliveryQueueSection from "../components/admin-delivery-queue"
import { Toaster } from "../components/ui/toaster"
import { clearAccountCache } from "./auth-session"
import type { AdminDeliveryQueueItem } from "./api-types"

const viewport = Object.assign(new window.EventTarget(), { matches: true })
window.matchMedia = () => viewport as MediaQueryList
after(() => window.close())
const queue = "/api/admin/delivery-queue"
const failed = queue + "?status=failed&page=1&limit=50"
const stamp = "2026-06-15T07:00:00Z"
const job: AdminDeliveryQueueItem = {
  id: "shared+id",
  queueType: "send",
  status: "failed",
  retryState: "terminal",
  retryable: true,
  cancelable: true,
  attemptCount: 2,
  maxAttempts: 2,
  createdAt: stamp,
  updatedAt: stamp,
}
function page(...items: AdminDeliveryQueueItem[]) {
  return Response.json({ items, page: 1, limit: 50, totalCount: items.length, hasMore: false })
}
function button(text: string) {
  return [...document.querySelectorAll("button")].find((node) => node.textContent === text)
}
async function click(text: string) {
  const b = button(text)
  assert.ok(b && !b.disabled, text)
  await act(async () => b.click())
}
async function waitFor(label: string, ready: () => boolean) {
  const end = performance.now() + 4000
  while (!ready()) {
    if (performance.now() > end) assert.fail("Timed out waiting for " + label)
    await act(async () => delay(10))
  }
}
async function mount(t: TestContext, desktop: boolean) {
  viewport.matches = desktop
  const client = new QueryClient({
    defaultOptions: {
      queries: { retry: false, gcTime: Infinity },
      mutations: { gcTime: Infinity },
    },
  })
  const root = createRoot(document.getElementById("root")!)
  t.after(async () => {
    await act(async () => root.unmount())
    clearAccountCache(client)
  })
  await act(async () =>
    root.render(
      <QueryClientProvider client={client}>
        <MemoryRouter initialEntries={["/admin?section=deliveryQueue"]}>
          <AdminDeliveryQueueSection canUpdate enabled />
        </MemoryRouter>
        <Toaster />
      </QueryClientProvider>
    )
  )
  await waitFor("initial failure", () => !!button(job.id))
}

// The confirmation is rendered in a portal. A visibility refresh can replace
// its row while the dialog is still open, even with the same textual ID.
test("cancel confirmation follows the queue type and disables on a background refresh failure", async (t) => {
  const calls: string[] = []
  let rows = [job]
  let unavailable = false
  t.mock.method(globalThis, "fetch", async (url: string, init: RequestInit) => {
    const method = init.method || "GET"
    calls.push(method + " " + url)
    if (method === "DELETE") {
      rows = []
      return Response.json({ ok: true })
    }
    return unavailable ? Response.json({ error: "busy" }, { status: 503 }) : page(...rows)
  })
  await mount(t, true)
  async function returnToPage() {
    for (const hidden of [true, false, false]) {
      await act(async () => {
        Object.defineProperty(document, "hidden", { configurable: true, value: hidden })
        document.dispatchEvent(new Event("visibilitychange"))
      })
    }
  }
  t.after(() => {
    Reflect.deleteProperty(document, "hidden")
  })
  await click("取消")
  assert.equal(button("取消任务")?.disabled, false)
  rows = [{ ...job, queueType: "telegram" }]
  await returnToPage()
  await waitFor(
    "replacement task",
    () => !!document.querySelector("tbody")?.textContent?.includes("Telegram")
  )
  assert.equal(button("取消任务")?.disabled, true)
  assert.ok(document.querySelector('[role="dialog"]')?.textContent?.includes("任务状态已变化"))
  await click("返回")
  await click("取消")
  assert.equal(button("取消任务")?.disabled, false)
  unavailable = true
  await returnToPage()
  await waitFor("stale results warning", () => !!document.querySelector('[role="alert"]'))
  assert.equal(button("取消任务")?.disabled, true)
  assert.equal(button("重试")?.disabled, true)
  assert.deepEqual(calls, Array(3).fill("GET " + failed))
  unavailable = false
  await returnToPage()
  await waitFor("successful revalidation", () => button("取消任务")?.disabled === false)
  await click("取消任务")
  await waitFor(
    "cancelled",
    () => !!document.body.textContent?.includes("任务已取消") && !button(job.id)
  )
  assert.equal(document.querySelector('[role="dialog"]'), null)
  assert.deepEqual(calls, [
    ...Array(4).fill("GET " + failed),
    "DELETE " + queue + "/telegram/shared%2Bid",
    "GET " + failed,
  ])
})

// A manual refresh starts while a retry is waiting for its receipt. A 409
// must replace that read and keep row actions locked until the new GET settles.
test("mobile retry conflict replaces the pending list and ignores its late success", async (t) => {
  const calls: string[] = []
  let sendConflict!: () => void
  const conflict = new Promise<Response>((resolve) => {
    sendConflict = () =>
      resolve(Response.json({ error: "delivery queue item changed" }, { status: 409 }))
  })
  let oldSignal: AbortSignal | null | undefined
  let oldList!: (response: Response) => void
  let freshList!: (response: Response) => void
  const stale = new Promise<Response>((resolve) => {
    oldList = resolve
  })
  const fresh = new Promise<Response>((resolve) => {
    freshList = resolve
  })
  t.after(() => {
    sendConflict()
    oldList(page())
    freshList(page())
  })
  t.mock.method(globalThis, "fetch", async (url: string, init: RequestInit) => {
    const method = init.method || "GET"
    calls.push(method + " " + url)
    if (method === "POST") return conflict
    if (calls.length === 1) return page(job)
    if (calls.length === 3) {
      oldSignal = init.signal
      return stale
    }
    return fresh
  })
  await mount(t, false)
  assert.equal(document.querySelector("table"), null)
  await click("重试")
  await click("刷新")
  assert.equal(oldSignal?.aborted, false)
  assert.equal(button("重试")?.disabled, true)
  await act(async () => {
    sendConflict()
  })
  await waitFor(
    "conflict and next read",
    () => calls.length === 4 && !!document.body.textContent?.includes("重试失败")
  )
  assert.equal(oldSignal?.aborted, true)
  assert.equal(button("重试")?.disabled, true)
  assert.equal(button("取消")?.disabled, true)
  await act(async () => freshList(page({ ...job, id: "other", retryable: false })))
  await waitFor("current queue", () => !!button("other") && button("取消")?.disabled === false)
  await act(async () => oldList(page(job)))
  assert.equal(button(job.id), undefined)
  assert.equal(button("重试"), undefined)
  assert.ok(button("other"))
  assert.deepEqual(calls, [
    "GET " + failed,
    "POST " + queue + "/send/shared%2Bid/retry",
    "GET " + failed,
    "GET " + failed,
  ])
})
