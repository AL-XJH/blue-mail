import { after, test } from "node:test"
import assert from "node:assert/strict"
import { registerHooks } from "node:module"
import { click, input } from "./setup.mjs"
import { act, createElement as h } from "react"
import { createRoot } from "react-dom/client"
import { QueryClient, QueryClientProvider } from "@tanstack/react-query"

const { authApi } = await import("@/lib/auth-api")
const { api } = await import("@/lib/api")
const { startAuthSession } = await import("@/lib/auth-session")
const button = (text) =>
  [...document.querySelectorAll("button")].find((node) => node.textContent.trim() === text)
after(() => window.close())

async function mount(t) {
  const { MiniAppPage } = await import("@/pages/miniapp")
  const client = new QueryClient()
  const root = createRoot(document.getElementById("root"))
  t.after(async () => {
    await act(async () => root.unmount())
    client.clear()
  })
  t.mock.method(authApi, "publicSettings", async () => ({}))
  t.mock.method(api, "myMailboxes", async () => ({
    items: [{ id: "box", address: "me@example.org" }],
  }))
  t.mock.method(api, "messages", async () => ({ items: [] }))
  await act(async () => root.render(h(QueryClientProvider, { client }, h(MiniAppPage))))
  return { client }
}

const back = () => click(document.querySelector('[aria-label="返回"]'))

test("the Mini App list skips dialog code and an unavailable chunk cannot discard a draft", async (t) => {
  let imports = 0
  const loader = registerHooks({
    resolve(specifier, context, next) {
      if (specifier === "@/components/confirm-dialog") {
        imports++
        throw new Error("offline")
      }
      return next(specifier, context)
    },
  })
  t.after(() => loader.deregister())
  const send = t.mock.method(api, "send", async () => ({}))
  await mount(t)
  assert.equal(imports, 0)
  await click(button("写信"))
  assert.equal(imports, 1)
  const to = document.querySelector('input[inputmode="email"]')
  await input(to, "draft@example.org")
  await back()
  assert.ok(button("发送").disabled)
  await click(button("继续编辑"))
  assert.equal(to.value, "draft@example.org")
  assert.ok(!button("发送").disabled)
  await back()
  await click(button("放弃编辑"))
  assert.ok(button("写信"))
  assert.equal(send.mock.callCount(), 0)
})

test("the inbox skips receipt verification code and a failed import keeps the draft unsent", async (t) => {
  let imports = 0
  let offline = true
  const loader = registerHooks({
    resolve(specifier, context, next) {
      if (specifier === "@/lib/compose-receipts") {
        imports++
        if (offline) throw new Error("offline")
      }
      return next(specifier, context)
    },
  })
  t.after(() => loader.deregister())
  const send = t.mock.method(api, "send", async (payload) => ({ ...payload, id: "sent", folder: "Sent", subject: payload.subject || "(no subject)", bodyText: payload.text }))
  await mount(t)
  assert.equal(imports, 0)
  await click(button("写信"))
  assert.equal(imports, 1)
  const to = document.querySelector('input[name="to"]')
  await input(to, "draft@example.org")
  await click(button("发送"))
  assert.equal(send.mock.callCount(), 0)
  assert.equal(to.value, "draft@example.org")
  assert.match(document.querySelector('[role="alert"]').textContent, /发送失败/)
  offline = false
  await act(async () => {
    const submit = button("发送")
    submit.click()
    submit.click()
  })
  assert.equal(send.mock.callCount(), 1)
  assert.ok(button("写信"))
})

test("changing session before receipt code resolves cannot send the previous draft", async (t) => {
  const send = t.mock.method(api, "send", async () => ({}))
  const { client } = await mount(t)
  await click(button("写信"))
  await input(document.querySelector('input[name="to"]'), "draft@example.org")
  await act(async () => {
    button("发送").click()
    startAuthSession(client)
  })
  assert.equal(send.mock.callCount(), 0)
  assert.match(document.body.textContent, /登录会话已失效/)
})

for (const failingVersion of ["6.1", "6.2"]) {
  test(`Mini App preserves inline navigation and drafts when Telegram ${failingVersion} detection throws`, async (t) => {
    const show = t.mock.fn()
    const hide = t.mock.fn()
    const onClick = t.mock.fn()
    const offClick = t.mock.fn()
    const enableClosingConfirmation = t.mock.fn()
    const disableClosingConfirmation = t.mock.fn()
    const supportedBack = failingVersion === "6.2"
    window.Telegram = {
      WebApp: {
        initData: "",
        ready() {},
        expand() {},
        isVersionAtLeast(version) {
          if (version === failingVersion) throw new Error("Telegram bridge unavailable")
          return true
        },
        BackButton: { show, hide, onClick, offClick },
        enableClosingConfirmation,
        disableClosingConfirmation,
      },
    }
    t.after(() => delete window.Telegram)
    await mount(t)
    await click(button("写信"))
    const to = document.querySelector('input[name="to"]')
    await input(to, "draft@example.org")
    if (supportedBack) await act(async () => onClick.mock.calls[0].arguments[0]())
    else await back()
    assert.ok(button("发送").disabled)
    await click(button("继续编辑"))
    assert.equal(to.value, "draft@example.org")
    await back()
    await click(button("放弃编辑"))
    assert.ok(button("写信"))
    assert.equal(show.mock.callCount(), Number(supportedBack))
    assert.equal(hide.mock.callCount(), Number(supportedBack))
    if (supportedBack)
      assert.equal(offClick.mock.calls[0].arguments[0], onClick.mock.calls[0].arguments[0])
    assert.equal(enableClosingConfirmation.mock.callCount(), Number(!supportedBack))
    assert.equal(disableClosingConfirmation.mock.callCount(), Number(!supportedBack))
  })
}
