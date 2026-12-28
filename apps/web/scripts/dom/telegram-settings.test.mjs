import { test } from "node:test"
import assert from "node:assert/strict"
import { click, button } from "./setup.mjs"
import { act, createElement as h, Profiler } from "react"
import { createRoot } from "react-dom/client"
const { TelegramSettingsCard } = await import("@/components/telegram-settings-card")
const { api } = await import("@/lib/api")

test("test notification uses one request, honors Retry-After and resumes without replay", async (t) => {
  const root = createRoot(document.getElementById("root"))
  t.after(async () => {
    await act(async () => root.unmount())
    window.close()
  })
  let now = Date.now()
  t.mock.method(Date, "now", () => now)
  let hidden = false
  Object.defineProperty(document, "hidden", { get: () => hidden })
  async function visibility(next) {
    hidden = next
    await act(async () => {
      document.dispatchEvent(new Event("visibilitychange"))
    })
  }
  const requests = []
  t.mock.method(globalThis, "fetch", async (path, options) => {
    requests.push([path, options.method])
    if (requests.length === 1) {
      now += 1500
      return Response.json({ ok: true })
    }
    if (requests.length === 2)
      return new Response("", { status: 429, headers: { "Retry-After": "4" } })
    return new Response("", { status: 500 })
  })
  const item = { available: true, configured: true, enabled: true, chatId: "123", tokenSet: true }
  const renders = t.mock.fn()
  await act(async () => {
    root.render(
      h(
        Profiler,
        { id: "telegram", onRender: renders },
        h(TelegramSettingsCard, {
          item,
          pending: false,
          failed: false,
          onTest: api.testTelegramSettings,
        })
      )
    )
  })
  const idle = renders.mock.callCount()
  await visibility(true)
  await visibility(false)
  assert.equal(renders.mock.callCount() - idle, 0)
  await act(async () => {
    const send = button("发送测试")
    send.click()
    send.click()
  })
  assert.deepEqual(requests, [["/api/me/telegram/test", "POST"]])
  assert.ok(button("9 秒后可测试").disabled)
  assert.ok(!document.querySelector('[aria-label="删除 Telegram 配置"]').disabled)
  await visibility(true)
  now += 9000
  await visibility(false)
  assert.equal(requests.length, 1)
  await click(button("发送测试"))
  assert.ok(button("4 秒后可测试").disabled)
  await visibility(true)
  now += 3001
  await visibility(false)
  assert.ok(button("1 秒后可测试").disabled)
  await visibility(true)
  now += 1000
  await visibility(false)
  assert.equal(requests.length, 2)
  await click(button("发送测试"))
  assert.equal(requests.length, 3)
  assert.ok(!button("发送测试").disabled)
})
