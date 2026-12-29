import { after, test } from "node:test"
import assert from "node:assert/strict"
import { setTimeout as delay } from "node:timers/promises"
import { click, button, input } from "./setup.mjs"
import { act, createElement as h } from "react"
import { createRoot } from "react-dom/client"
import { onlineManager, QueryClient, QueryClientProvider } from "@tanstack/react-query"
import { MemoryRouter } from "react-router-dom"

globalThis.FormData = window.FormData
window.matchMedia = () => ({ matches: true, addEventListener() {}, removeEventListener() {} })
HTMLElement.prototype.scrollIntoView = () => {}
const { default: QueueSection } = await import("@/components/admin-delivery-queue")
const Queue = (props) =>
  h(MemoryRouter, { initialEntries: ["/admin?section=deliveryQueue"] }, h(QueueSection, props))
const byLabel = (label) => document.querySelector('[aria-label="' + label + '"]')
async function select(label, text) {
  await act(async () => {
    byLabel(label).dispatchEvent(
      new window.KeyboardEvent("keydown", { key: "Enter", bubbles: true })
    )
  })
  const option = [...document.querySelectorAll("[role=option]")].find((o) => o.textContent === text)
  assert.ok(option, text)
  await click(option)
}
async function settle() {
  await act(async () => delay(15))
}

test("queue searches use server filters, respect retry guards and restore previous results", async (t) => {
  const requests = []
  let count = 246
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: 60000, gcTime: Infinity } },
  })
  const root = createRoot(document.getElementById("root"))
  t.after(async () => {
    await act(async () => root.unmount())
    client.clear()
  })
  const id = "job+12&failed=test"
  t.mock.method(globalThis, "fetch", async (path, options) => {
    assert.ok(!options.method || options.method === "GET")
    const params = Object.fromEntries(new URL(path, "https://localhost").searchParams)
    requests.push(params)
    const items = params.queueId
      ? [
          {
            id,
            queueType: "send",
            attemptCount: 1,
            maxAttempts: 3,
            status: "failed",
            retryBlockedReason: "outcome_unknown",
            smtpRejectionCount: 2,
            retryable: false,
            createdAt: "",
            updatedAt: "",
          },
        ]
      : []
    return Response.json({
      items,
      page: Number(params.page),
      limit: 50,
      totalCount: params.queueType === "telegram" ? count : items.length,
      truncated: !!params.status,
    })
  })
  await act(async () => {
    root.render(h(QueryClientProvider, { client }, h(Queue, { enabled: true, canUpdate: true })))
  })
  await settle()
  const base = { page: "1", limit: "50" }
  assert.deepEqual(requests.at(-1), { ...base, status: "failed" })
  assert.ok(document.body.textContent.includes("结果已达展示上限"))
  for (const [view, filter] of [
    ["投递中", { deliveryState: "in_flight" }],
    ["已安排自动重试", { retryState: "scheduled" }],
    ["有 SMTP 拒收", { hasSmtpRejections: "true" }],
  ]) {
    await select("状态筛选", view)
    await settle()
    assert.deepEqual(requests.at(-1), { ...base, ...filter })
  }
  await select("类型筛选", "Telegram")
  await settle()
  assert.deepEqual(requests.at(-1), { ...base, queueType: "telegram" })
  await input(byLabel("跳转页码"), "5")
  count = 199
  await click(button("刷新"))
  await settle()
  assert.equal(byLabel("跳转页码").value, "5")
  assert.equal(byLabel("跳转页码").getAttribute("aria-invalid"), "true")
  assert.ok(button("跳转").disabled)
  await input(byLabel("跳转页码"), "３")
  await click(button("跳转"))
  await settle()
  assert.deepEqual(requests.at(-1), { ...base, page: "3", queueType: "telegram" })
  await input(byLabel("任务 ID"), "  " + id + " ")
  assert.equal(requests.length, 7)
  await click(button("查询任务"))
  await settle()
  assert.deepEqual(requests.at(-1), { ...base, queueId: id })
  assert.ok(byLabel("类型筛选").disabled)
  assert.equal(button("重试"), undefined)
  await click(byLabel("查看任务详情：" + id))
  const dialog = document.querySelector("[role=dialog]")
  assert.ok(dialog.textContent.includes("投递结果未知"))
  assert.ok(dialog.textContent.includes("2 条，其他收件人仍可能已收到邮件"))
  await click(button("关闭"))
  await click(button("返回筛选列表"))
  assert.equal(byLabel("类型筛选").textContent, "Telegram")
  assert.equal(byLabel("查看任务详情：" + id), null)
  assert.equal(byLabel("跳转页码").value, "3")
})

after(() => window.close())

test("cancel requires fresh confirmation after a new attempt and reconciles missing receipts", async (t) => {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  const root = createRoot(document.getElementById("root"))
  t.after(async () => {
    await act(async () => root.unmount())
    client.clear()
    onlineManager.setOnline(true)
  })
  let reads = 0
  let writes = 0
  let item = {
    id: "task",
    queueType: "send",
    status: "failed",
    attemptCount: 1,
    maxAttempts: 5,
    cancelable: true,
    createdAt: "",
    updatedAt: "",
  }
  t.mock.method(globalThis, "fetch", async (path, options) => {
    if (options.method === "DELETE") {
      writes++
      item = null
      return new Response(null, { status: 204 })
    }
    reads++
    return Response.json({ items: item ? [item] : [], totalCount: item ? 1 : 0 })
  })
  await act(async () => {
    root.render(h(QueryClientProvider, { client }, h(Queue, { enabled: true, canUpdate: true })))
  })
  await settle()
  await click(button("取消"))
  item = { ...item, attemptCount: 2 }
  await act(async () => client.refetchQueries({ queryKey: ["admin", "delivery-queue"] }))
  await settle()
  assert.ok(button("取消任务").disabled)
  await click(button("返回"))
  await click(button("取消"))
  assert.equal(button("取消任务").disabled, false)
  onlineManager.setOnline(false)
  await click(button("取消任务"))
  await settle()
  assert.equal(writes, 1)
  assert.equal(button("取消任务"), undefined)
  await act(async () => onlineManager.setOnline(true))
  await settle()
  assert.equal(writes, 1)
  assert.equal(reads, 3)
  assert.equal(button("取消"), undefined)
})

test("typing an exact task ID leaves the loaded page untouched until submission", async (t) => {
  const { adminApi } = await import("@/lib/admin-api")
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  const root = createRoot(document.getElementById("root"))
  t.after(async () => {
    await act(async () => root.unmount())
    client.clear()
  })
  let timestampsRead = 0
  const items = Array.from({ length: 50 }, (_, index) => ({
    id: "task-" + index,
    queueType: "send",
    status: "failed",
    attemptCount: 1,
    maxAttempts: 3,
    get updatedAt() {
      timestampsRead++
      return "2026-01-01T00:00:00Z"
    },
  }))
  const reads = t.mock.method(adminApi, "adminDeliveryQueue", async ({ queueId }) => ({
    items: queueId ? items.filter((item) => item.id === queueId) : items,
  }))
  await act(async () => {
    root.render(h(QueryClientProvider, { client }, h(Queue, { enabled: true, canUpdate: false })))
  })
  await settle()
  assert.equal(document.querySelectorAll("tbody tr").length, 50)
  timestampsRead = 0
  const field = byLabel("任务 ID")
  const start = performance.now()
  for (const char of "task-42") await input(field, field.value + char)
  t.diagnostic(
    "draft input ms=" + (performance.now() - start).toFixed(1) + ", timestamps=" + timestampsRead
  )
  assert.equal(reads.mock.callCount(), 1)
  assert.equal(timestampsRead, 0)
  await click(button("查询任务"))
  await settle()
  assert.equal(document.querySelectorAll("tbody tr").length, 1)
  assert.ok(byLabel("查看任务详情：task-42"))
  await click(button("查询任务"))
  await settle()
  assert.equal(reads.mock.callCount(), 3)
  await click(button("返回筛选列表"))
  assert.equal(field.value, "")
})

const queueKey = ["admin", "delivery-queue", { queueType: "all", status: "failed" }, 1]
const task = {
  id: "job",
  queueType: "send",
  status: "failed",
  attemptCount: 1,
  maxAttempts: 3,
  cancelable: true,
  retryable: true,
  createdAt: "2026-01-01T00:00:00Z",
  updatedAt: "2026-01-01T01:00:00Z",
}

async function mountQueue(t, item = task) {
  const { adminApi } = await import("@/lib/admin-api")
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: 60000, gcTime: Infinity } },
  })
  client.setQueryData(queueKey, { items: [item] })
  const root = createRoot(document.getElementById("root"))
  t.after(async () => {
    await act(async () => root.unmount())
    client.clear()
  })
  const reads = t.mock.method(adminApi, "adminDeliveryQueue", async () => ({ items: [] }))
  const retry = t.mock.method(adminApi, "retryAdminDeliveryQueue", async () => ({ ok: true }))
  const cancel = t.mock.method(adminApi, "cancelAdminDeliveryQueue", async () => ({ ok: true }))
  await act(async () => {
    root.render(h(QueryClientProvider, { client }, h(Queue, { enabled: true, canUpdate: true })))
  })
  return { root, client, reads, retry, cancel }
}

test("queue cancellation rechecks the reviewed attempt between confirmation and dispatch", async (t) => {
  const { client, cancel } = await mountQueue(t)
  await click(button("取消"))
  await act(async () => {
    button("取消任务").click()
    client.setQueryData(queueKey, { items: [{ ...task, attemptCount: 2 }] })
  })
  assert.equal(cancel.mock.callCount(), 0)
})

test("a retry cannot race a newly claimed task before the UI observes the lease", async (t) => {
  const { client, retry } = await mountQueue(t)
  await act(async () => {
    client.setQueryData(queueKey, { items: [{ ...task, inFlight: true, retryable: false }] })
    button("重试").click()
  })
  assert.equal(retry.mock.callCount(), 0)
})

test("both actions wait for an in-progress refresh, then accept the same attempt", async (t) => {
  const { client, reads, cancel } = await mountQueue(t)
  const reload = Promise.withResolvers()
  reads.mock.mockImplementationOnce(() => reload.promise)
  await click(button("取消"))
  let refreshing
  await act(async () => {
    refreshing = client.refetchQueries({ queryKey: queueKey })
    await delay(15)
  })
  assert.ok(button("取消任务").disabled)
  assert.ok(button("重试").disabled)
  await act(async () => {
    reload.resolve({ items: [{ ...task, readyForSeconds: 10 }] })
    await refreshing
    await delay(15)
  })
  assert.ok(!button("取消任务").disabled)
  await click(button("取消任务"))
  assert.deepEqual(cancel.mock.calls[0].arguments, ["send", "job"])
})

test("a previous session's retry cannot be sent using the next account", async (t) => {
  const { startAuthSession } = await import("@/lib/auth-session")
  const { client, retry, root } = await mountQueue(t)
  await act(async () => {
    button("重试").click()
    root.render(null)
    startAuthSession(client)
    client.setQueryData(queueKey, { items: [task] })
  })
  assert.equal(retry.mock.callCount(), 0)
  assert.equal(client.getQueryState(queueKey).isInvalidated, false)
})

for (const type of ["send", "webhook"]) {
  test(type + " retry reconciles only the affected queue and audit views", async (t) => {
    const { client, retry, reads } = await mountQueue(t, { ...task, queueType: type })
    const affected = [
      ["admin", "send-audit", "all"],
      ["send-queue", { limit: 20 }],
      ["send-queue-audit", task.id],
    ]
    const other = ["send-queue-audit", "other"]
    for (const key of [...affected, other]) client.setQueryData(key, { items: [] })
    await click(button("重试"))
    assert.equal(retry.mock.callCount(), 1)
    assert.equal(reads.mock.callCount(), 1)
    for (const key of affected)
      assert.equal(client.getQueryState(key).isInvalidated, type === "send")
    assert.equal(client.getQueryState(other).isInvalidated, false)
  })
}
