import { after, test } from "node:test"
import assert from "node:assert/strict"
import { setTimeout as delay } from "node:timers/promises"
import { button, click, input } from "./setup.mjs"
import { act, createElement as h } from "react"
import { createRoot } from "react-dom/client"
import { onlineManager, QueryClient, QueryClientProvider } from "@tanstack/react-query"

const { default: Settings } = await import("@/components/admin-system-settings")
const { api } = await import("@/lib/api")
const { adminApi } = await import("@/lib/admin-api")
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

async function mount(t, handler, settings = {}, role = "admin") {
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
  t.mock.method(api, "me", async () => ({ user: { id: "admin", role, permissions: ["admin.settings.view", "admin.settings.update", "admin.settings.test_smtp"] } }))
  t.mock.method(adminApi, "senderLogoPack", async () => ({ files: 0 }))
  await client.fetchQuery({ queryKey: ["me"], queryFn: fetchMe })
  const fetch = t.mock.method(globalThis, "fetch", handler)
  const show = (key) =>
    act(async () =>
      root.render(
        h(
          QueryClientProvider,
          { client },
          h(Settings, { key, settings: {
            siteTitle: "Test", publicHostname: "example.org", publicBaseUrl: "",
            sessionTtlHours: 168, maildirScanSeconds: 5, mailTranslateAuto: false,
            telegramMiniAppEnabled: true, telegramSummaryEnabled: false,
            translateProvider: "builtin", translateAiThinking: "default", summaryAiThinking: "off",
            ...settings,
          } })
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
  await waitFor(() => icon.getAttribute("href").startsWith("/api/favicon.ico?"))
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

test("testing the saved built-in translator does not override hidden AI settings", async (t) => {
  const { fetch } = await mount(t, async () =>
    Response.json({ ok: true, provider: "builtin", translatedText: "测试" }), {
    mailTranslateEnabled: true,
    translateAiBaseUrl: "https://example.org/",
    translateAiModel: "example",
    translateAiPrompt: "example",
  }, "user")
  await click(button("邮件"))
  await click(button("测试翻译"))
  assert.equal(fetch.mock.callCount(), 1)
  assert.deepEqual(JSON.parse(fetch.mock.calls[0].arguments[1].body), {})
})

test("SMTP probes cannot silently reuse a password marked for removal or claim false success", async (t) => {
  const { fetch } = await mount(t, async () => Response.json({ ok: false }), {
    smtpHost: "example.org", smtpPort: "25", smtpPasswordSet: true,
  })
  await click(button("SMTP"))
  await click(button("清除"))
  async function sendTest() {
    await click(button("测试发送"))
    await input(document.querySelector('input[name="to"]'), "test@example.org")
    await click(button("发送"))
    await act(async () => delay(10))
  }
  await sendTest()
  assert.equal(fetch.mock.callCount(), 0)
  await click(button("关闭"))
  await click(button("撤销"))
  await sendTest()
  assert.equal(fetch.mock.callCount(), 1)
  assert.ok(button("发送"))
  fetch.mock.mockImplementation(async () => Response.json({ ok: true }))
  await click(button("发送"))
  await waitFor(() => !button("发送"))
  assert.equal(fetch.mock.callCount(), 2)
})

test("AI translation waits for a pending key removal to be saved or undone", async (t) => {
  const { fetch } = await mount(t, async () =>
    Response.json({ ok: true, provider: "ai", translatedText: "测试" }), {
    mailTranslateEnabled: true, translateProvider: "ai", translateAiKeySet: true,
  })
  await click(button("邮件"))
  await click(button("清除"))
  await click(button("测试翻译"))
  assert.equal(fetch.mock.callCount(), 0)
  await click(button("撤销"))
  await waitFor(() => button("测试翻译"))
  await click(button("测试翻译"))
  assert.equal(fetch.mock.callCount(), 1)
})

test("a settings save stays exclusive after remount and an empty response cannot replace edits", async (t) => {
  const pending = Promise.withResolvers()
  const { client, fetch, show } = await mount(t, () => pending.promise)
  const title = () => document.querySelector('[name="siteTitle"]')
  await input(title(), "Updated")
  await click(button("保存设置"))
  await show("return")
  assert.ok(title().matches(":disabled"))
  await act(async () => pending.resolve(new Response(null, { status: 204 })))
  await waitFor(() => !title().matches(":disabled"))
  assert.equal(fetch.mock.callCount(), 1)
  await input(title(), "Retry")
  fetch.mock.mockImplementation(async () => Response.json({ ok: true }))
  await click(button("保存设置"))
  await waitFor(() => !title().matches(":disabled"))
  assert.equal(title().value, "Retry")
  assert.equal(client.getQueryData(["admin", "settings"]), undefined)
})

test("a settings save cannot start in the next session", async (t) => {
  const { client, fetch, root } = await mount(t, async () => new Response(null, { status: 204 }))
  await input(document.querySelector('[name="siteTitle"]'), "Update")
  await act(async () => {
    button("保存设置").click()
    root.render(null)
    startAuthSession(client)
  })
  assert.equal(fetch.mock.callCount(), 0)
})

test("disabling a service preserves the explicit key removal and still permits undo", async (t) => {
  const { fetch } = await mount(t, async () => new Response(null, { status: 400 }), {
    telegramSummaryEnabled: true, summaryAiKeySet: true, summaryAiModel: "example",
  })
  await click(button("Telegram"))
  const toggle = () => document.querySelector('[aria-label="启用推送摘要"]')
  await click(button("清除"))
  await click(toggle())
  assert.ok(button("撤销"))
  assert.equal(document.querySelector('[name="summaryAiKey"]'), null)
  await click(button("撤销"))
  await click(toggle())
  assert.ok(document.querySelector('[name="summaryAiKey"]'))
  await click(toggle())
  await click(button("清除"))
  await click(button("保存设置"))
  assert.equal(fetch.mock.callCount(), 1)
  assert.deepEqual(JSON.parse(fetch.mock.calls[0].arguments[1].body), {
    telegramSummaryEnabled: false, clearSecrets: ["summaryAiKey"],
  })
})

test("inactive service key removal cannot leak into another tab after discarding changes", async (t) => {
  const { fetch } = await mount(t, async () => new Response(null, { status: 400 }), {
    telegramSummaryEnabled: false, summaryAiKeySet: true,
  })
  await click(button("Telegram"))
  await click(button("清除"))
  await click(button("基础"))
  await click(button("丢弃并切换"))
  await input(document.querySelector('[name="siteTitle"]'), "New title")
  await click(button("保存设置"))
  assert.deepEqual(JSON.parse(fetch.mock.calls[0].arguments[1].body), { siteTitle: "New title" })
})
