import { test } from "node:test"
import assert from "node:assert/strict"
import { setTimeout as delay } from "node:timers/promises"
import { click, button, input } from "./setup.mjs"
import { act, createElement as h } from "react"
import { createRoot } from "react-dom/client"
import { QueryClient, QueryClientProvider } from "@tanstack/react-query"

window.matchMedia = () => ({ matches: true, addEventListener() {}, removeEventListener() {} })
HTMLElement.prototype.scrollIntoView = () => {}
const { default: Queue } = await import("@/components/admin-delivery-queue")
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
    window.close()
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
