import { test } from "node:test"
import assert from "node:assert/strict"
import { click } from "./setup.mjs"
import { act, createElement as h } from "react"
import { createRoot } from "react-dom/client"
import { QueryClient, QueryClientProvider } from "@tanstack/react-query"

globalThis.DOMParser = window.DOMParser
const { MiniAppPage } = await import("@/pages/miniapp")
const { api } = await import("@/lib/api")
const button = (text) =>
  [...document.querySelectorAll("button")].find((node) => node.textContent.trim() === text)

test("Mini App replies preserve address boundaries from message headers through send", async (t) => {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, gcTime: Infinity } },
  })
  const root = createRoot(document.getElementById("root"))
  t.after(async () => {
    await act(async () => root.unmount())
    client.clear()
    window.close()
  })
  const message = {
    id: "msg",
    mailboxId: "box",
    from: "sender@example.org",
    subject: "Hello",
    to: ["、sales@example.org", "other@example.org"],
    cc: [],
    isRead: true,
    isStarred: false,
    replyTo: "、team@example.org",
  }
  t.mock.method(api, "publicSettings", async () => ({}))
  t.mock.method(api, "me", async () => ({ user: { id: "u", role: "user", permissions: [] } }))
  t.mock.method(api, "myMailboxes", async () => ({
    items: [{ id: "box", address: "me@example.org" }],
  }))
  t.mock.method(api, "messages", async () => ({ items: [message] }))
  t.mock.method(api, "message", async () => message)
  const sent = []
  t.mock.method(api, "send", async ({ to }) => sent.push(to))
  await act(async () => root.render(h(QueryClientProvider, { client }, h(MiniAppPage))))
  async function reply() {
    await click(document.querySelector("main button"))
    await click(button("回复"))
  }
  await reply()
  await click(button("发送"))
  assert.deepEqual(sent, [["<、team@example.org>"]])
  await click(button("已发送"))
  await reply()
  await click(button("发送"))
  assert.deepEqual(sent[1], ["<、sales@example.org>", "other@example.org"])
  await click(button("收件箱"))
  message.replyTo = "Support <one@example.org two@example.org>"
  await reply()
  assert.ok(button("发送").disabled)
  assert.equal(document.querySelector("input[inputmode=email]").value, "")
  assert.match(document.querySelector("[role=alert]").textContent, /收件人/)
  await click(document.querySelector('[aria-label="返回"]'))
  assert.ok(document.querySelector('[role=dialog]'))
  await click(button("继续编辑"))
  assert.ok(document.querySelector("textarea"))
  assert.equal(sent.length, 2)
})
