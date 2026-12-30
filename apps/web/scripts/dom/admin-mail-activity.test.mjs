import { after, test } from "node:test"
import assert from "node:assert/strict"
import { setTimeout as delay } from "node:timers/promises"
import { button, click, input } from "./setup.mjs"
import { act, createElement as h } from "react"
import { createRoot } from "react-dom/client"
import { QueryClient, QueryClientProvider } from "@tanstack/react-query"
import { MemoryRouter, useNavigate } from "react-router-dom"

window.matchMedia = () => ({ matches: true, addEventListener() {}, removeEventListener() {} })
const { authApi } = await import("@/lib/auth-api")
const { adminApi } = await import("@/lib/admin-api")
const { AdminMessagesSection } = await import("@/components/admin-messages")
const { AdminSendAuditSection } = await import("@/components/admin-send-audit")
after(() => window.close())
const field = (label) => document.querySelector('[aria-label="' + label + '"]')
async function mount(t, section) {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: 10000, gcTime: Infinity } },
  })
  const root = createRoot(document.getElementById("root"))
  t.after(async () => {
    await act(async () => root.unmount())
    client.clear()
  })
  const calls = []
  t.mock.method(globalThis, "fetch", async (path) => {
    const url = new URL(path, window.location.href)
    calls.push(Object.fromEntries(url.searchParams))
    return Response.json({
      items: [],
      nextCursor: url.searchParams.has("cursor") ? undefined : "next",
    })
  })
  await act(async () =>
    root.render(
      h(
        QueryClientProvider,
        { client },
        h(section, { userId: "test", canRead: true, canDownload: false })
      )
    )
  )
  await act(async () => delay(20))
  // Advance the three edits independently, even when the test host is under load.
  t.mock.timers.enable({ apis: ["setTimeout"] })
  t.mock.method(window, "setTimeout", globalThis.setTimeout)
  t.mock.method(window, "clearTimeout", globalThis.clearTimeout)
  async function advance(ms) {
    await act(async () => t.mock.timers.tick(ms))
    await act(async () => t.mock.timers.tick(0))
  }
  return { calls, advance }
}

test("audit filters share one debounce and retain the complete filter when loading more", async (t) => {
  const { calls, advance } = await mount(t, AdminSendAuditSection)
  await input(field("按 Message-ID 或已发送邮件 ID 搜索"), "  sample  ")
  await advance(80)
  await input(field("开始日期"), "2026-02-10")
  await advance(80)
  await input(field("结束日期"), "2026-02-11")
  await advance(170)
  await advance(80)
  await advance(300)
  const filters = { messageId: "sample", from: "2026-02-10", to: "2026-02-11" }
  assert.deepEqual(calls, [{}, filters])
  await click(button("加载更多"))
  assert.deepEqual(calls.at(-1), { ...filters, cursor: "next" })
  await input(field("开始日期"), "2026-02-12")
  await advance(300)
  assert.ok(document.querySelector('[role="alert"]'))
  assert.equal(button("加载更多"), undefined)
  assert.equal(calls.length, 3)
  await input(field("结束日期"), "2026-02-13")
  await advance(300)
  assert.deepEqual(calls[3], { ...filters, from: "2026-02-12", to: "2026-02-13" })
})

test("admin message searches with equivalent whitespace reuse the same query", async (t) => {
  const { calls, advance } = await mount(t, AdminMessagesSection)
  const search = field("搜索主题、发件人或邮箱")
  for (const value of ["  ", "sample", " sample "]) {
    await input(search, value)
    await advance(300)
  }
  assert.deepEqual(calls, [{}, { q: "sample" }])
})

for (const [section, method, dateField] of [
  [AdminMessagesSection, "adminMessages", "receivedAt"],
  [AdminSendAuditSection, "adminSendAudit", "createdAt"],
]) {
  test(method + " appends a page without formatting previously loaded rows again", async (t) => {
    let reads = 0
    const date = "2026-02-10T10:00:00Z"
    const row = (id) => ({
      id,
      subject: id,
      messageId: id,
      from: "sample@example.org",
      event: "queued",
      [dateField]: date,
    })
    let history = Array.from({ length: 100 }, (_, i) => ({
      ...row("history-" + i),
      get [dateField]() {
        reads++
        return date
      },
    }))
    const query = t.mock.method(adminApi, method, async ({ cursor }) =>
      cursor ? { items: [row("latest-page")] } : { items: history, nextCursor: "next" }
    )
    const { advance } = await mount(t, section)
    assert.equal(document.querySelectorAll("tbody tr").length, history.length)
    assert.ok(reads > 0)
    reads = 0
    const start = performance.now()
    await click(button("加载更多"))
    await advance(0)
    t.diagnostic(
      "append ms=" + (performance.now() - start).toFixed(1) + " old row date reads=" + reads
    )
    assert.equal(query.mock.callCount(), 2)
    assert.equal(document.querySelectorAll("tbody tr").length, history.length + 1)
    assert.ok(document.body.textContent.includes("latest-page"))
    assert.equal(reads, 0)
    history = [row("updated-page")]
    await click(field("刷新"))
    await advance(0)
    assert.ok(document.body.textContent.includes("updated-page"))
    assert.ok(!document.body.textContent.includes("history-0"))
  })
}

HTMLElement.prototype.scrollIntoView = () => {}
for (const [section, search, menu, choice, expected] of [
  [
    AdminMessagesSection,
    "搜索主题、发件人或邮箱",
    "筛选文件夹",
    "归档",
    { folder: "Archive", q: "sample" },
  ],
  [
    AdminSendAuditSection,
    "按 Message-ID 或已发送邮件 ID 搜索",
    "筛选事件",
    "已投递",
    { event: "delivered", messageId: "sample" },
  ],
]) {
  test(menu + " applies pending text with the selection in a single request", async (t) => {
    const { calls, advance } = await mount(t, section)
    await input(field(search), " sample ")
    await advance(50)
    assert.ok(field("刷新").disabled)
    assert.ok(button("加载更多").disabled)
    await act(async () => {
      field(menu).dispatchEvent(
        new window.KeyboardEvent("keydown", { key: "Enter", bubbles: true })
      )
    })
    await click(
      [...document.querySelectorAll("[role=option]")].find((el) => el.textContent === choice)
    )
    assert.deepEqual(calls, [{}, expected])
    await advance(300)
    assert.deepEqual(calls, [{}, expected])
    await click(button("加载更多"))
    assert.deepEqual(calls[2], { ...expected, cursor: "next" })
  })
}

test("choosing an unregistered mailbox applies the latest search without querying the old text", async (t) => {
  const { calls, advance } = await mount(t, AdminMessagesSection)
  await input(field("搜索主题、发件人或邮箱"), "latest")
  await act(async () => {
    field("筛选邮箱").dispatchEvent(
      new window.KeyboardEvent("keydown", { key: "Enter", bubbles: true })
    )
  })
  await click(
    [...document.querySelectorAll("[role=option]")].find((el) => el.textContent === "未注册收件")
  )
  await advance(300)
  // One initial list, one mailbox directory and one filtered list.
  assert.deepEqual(calls, [{}, {}, { mailboxId: "unregistered", q: "latest" }])
})

for (const canViewQueue of [true, false]) {
  test(
    "send audit links to a matching send task only with queue access: " + canViewQueue,
    async (t) => {
      const { AdminPage } = await import("@/pages/admin")
      const client = new QueryClient({
        defaultOptions: { queries: { retry: false, staleTime: 60000, gcTime: Infinity } },
      })
      const root = createRoot(document.getElementById("root"))
      t.after(async () => {
        await act(async () => root.unmount())
        client.clear()
      })
      const queueId = "send+1&status=failed"
      const createdAt = "2026-01-01T00:00:00Z"
      t.mock.method(authApi, "me", async () => ({
        user: {
          id: "operator",
          displayName: "Operator",
          role: "user",
          permissions: ["admin.messages.view", ...(canViewQueue ? ["admin.settings.view"] : [])],
        },
      }))
      const queueReads = []
      t.mock.method(globalThis, "fetch", async (path) => {
        const url = new URL(path, window.location.href)
        if (url.pathname === "/api/public/settings") return Response.json({})
        if (url.pathname === "/api/admin/messages") return Response.json({ items: [] })
        if (url.pathname === "/api/admin/send-audit") {
          return Response.json({
            items: [
              { id: "delivered", queueId, event: "delivered", createdAt },
              { id: "accepted", event: "accepted", createdAt },
            ],
          })
        }
        assert.equal(url.pathname, "/api/admin/delivery-queue")
        queueReads.push(Object.fromEntries(url.searchParams))
        return Response.json({
          items: url.searchParams.has("queueId")
            ? [
                {
                  id: queueId,
                  queueType: "send",
                  status: "delivered",
                  attemptCount: 1,
                  maxAttempts: 3,
                  createdAt,
                  updatedAt: createdAt,
                },
              ]
            : [],
        })
      })
      let navigate
      function Page() {
        navigate = useNavigate()
        return h(AdminPage)
      }
      async function waitFor(lookup) {
        for (let i = 0; i < 100 && !lookup(); i++) await act(async () => delay(10))
        assert.ok(lookup())
        return lookup()
      }
      await act(async () =>
        root.render(
          h(
            QueryClientProvider,
            { client },
            h(MemoryRouter, { initialEntries: ["/admin?section=sendAudit"] }, h(Page))
          )
        )
      )
      const link = () => document.querySelector('[role="dialog"] a')
      await click(await waitFor(() => field("查看发送审计详情：accepted")))
      assert.equal(link(), null)
      await click(button("关闭"))
      await click(field("查看发送审计详情：delivered"))
      assert.ok(field("复制 队列 ID"))
      if (!canViewQueue) {
        assert.equal(link(), null)
        await act(async () => navigate("/admin?section=deliveryQueue&queueId=send-1"))
        await waitFor(() => field("搜索主题、发件人或邮箱"))
        assert.deepEqual(queueReads, [])
        return
      }
      assert.equal(link().textContent, "在投递队列中查看")
      await click(link())
      await waitFor(() => field("查看任务详情：" + queueId))
      assert.equal(field("任务 ID").value, queueId)
      assert.deepEqual(queueReads, [{ page: "1", limit: "50", queueType: "send", queueId }])
      assert.equal(button("重试"), undefined)
      await click(button("返回筛选列表"))
      await waitFor(() => queueReads.length === 2)
      assert.deepEqual(queueReads[1], { page: "1", limit: "50", status: "failed" })
      await act(async () => navigate(-1))
      assert.equal(field("任务 ID").value, queueId)
      assert.ok(field("查看任务详情：" + queueId))
      await act(async () => navigate(-1))
      await waitFor(() => field("查看发送审计详情：delivered"))
      assert.equal(field("任务 ID"), null)
    }
  )
}
