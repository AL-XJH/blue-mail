import { after, test } from "node:test"
import assert from "node:assert/strict"
import { click, input } from "./setup.mjs"
import { act, createElement as h } from "react"
import { createRoot } from "react-dom/client"
import { QueryClient, QueryClientProvider } from "@tanstack/react-query"

globalThis.DOMParser = window.DOMParser
const { authApi } = await import("@/lib/auth-api")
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
  })
  const message = {
    id: "msg",
    mailboxId: "box",
    folder: "Inbox",
    from: "sender@example.org",
    receivedAt: "2026-01-02T00:00:00Z",
    snippet: "",
    subject: "Hello",
    to: ["、sales@example.org", "other@example.org"],
    cc: [],
    isRead: true,
    isStarred: false,
    replyTo: "、team@example.org",
  }
  t.mock.method(authApi, "publicSettings", async () => ({}))
  t.mock.method(authApi, "me", async () => ({ user: { id: "u", role: "user", permissions: [] } }))
  t.mock.method(api, "myMailboxes", async () => ({
    items: [{ id: "box", address: "me@example.org" }],
  }))
  t.mock.method(api, "messages", async (folder) => ({ items: [{ ...message, folder }] }))
  t.mock.method(api, "message", async () => message)
  const sent = []
  const attempts = []
  let mismatch = true
  t.mock.method(api, "send", async (payload) => {
    const { mailboxId, to, clientToken } = payload
    attempts.push(clientToken)
    if (mismatch) return { id: "other", mailboxId, to: ["unrelated@example.org"] }
    sent.push(to)
    return { ...payload, id: "sent", folder: "Sent", subject: payload.subject || "(no subject)", bodyText: payload.text }
  })
  await act(async () => root.render(h(QueryClientProvider, { client }, h(MiniAppPage))))
  async function reply() {
    await click(document.querySelector("main button"))
    await click(button("回复"))
  }
  await reply()
  await click(button("发送"))
  assert.ok(document.querySelector("[role=alert]")?.textContent.includes("无法确认发送结果"))
  assert.ok(document.querySelector("input[inputmode=email]").value.includes("、team@example.org"))
  await click(document.querySelector('[aria-label="返回"]'))
  assert.ok(document.querySelector('[role="dialog"]'))
  await click(button("继续编辑"))
  assert.ok(document.querySelector("input[inputmode=email]").value.includes("、team@example.org"))
  mismatch = false
  await click(button("发送"))
  assert.ok(attempts[0])
  assert.equal(attempts[0], attempts[1])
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

after(() => window.close())

test("Mini App rejects ambiguous rows, repeated cursors and a detail from another mailbox", async (t) => {
  const client = new QueryClient()
  const root = createRoot(document.getElementById("root"))
  t.after(async () => {
    await act(async () => root.unmount())
    client.clear()
  })
  const row = {
    id: "msg",
    mailboxId: "box",
    folder: "Inbox",
    from: "sender@example.org",
    receivedAt: "2026-01-02T00:00:00Z",
    snippet: "",
    subject: "Example",
    to: [],
    cc: [],
    isRead: false,
    isStarred: false,
  }
  t.mock.method(authApi, "publicSettings", async () => ({}))
  t.mock.method(api, "myMailboxes", async () => ({
    items: [{ id: "box", address: "me@example.org" }],
  }))
  const pages = [
    { items: [{ ...row, id: "bad/route" }] },
    { items: [row, { ...row }] },
    { items: [row], nextCursor: "second" },
    { items: [{ ...row, id: "next" }], nextCursor: "second" },
    { items: [{ ...row, id: "next" }] },
  ]
  t.mock.method(api, "messages", async () => pages.shift())
  t.mock.method(api, "message", async () => ({ ...row, mailboxId: "other", subject: "Unrelated" }))
  await act(async () => root.render(h(QueryClientProvider, { client }, h(MiniAppPage))))
  for (let i = 0; i < 2; i++) {
    assert.ok(button("重试"))
    await click(button("重试"))
  }
  await click(button("加载更多"))
  assert.ok(button("重试"))
  await click(button("重试"))
  assert.equal(document.querySelectorAll("main button").length, 2)
  await click(document.querySelector("main button"))
  assert.equal(document.querySelector("article"), null)
  assert.ok(document.querySelector("[role=alert]"))
  assert.equal(document.body.textContent.includes("Unrelated"), false)
})

test("Mini App protects copy-only drafts, blocks exposed Bcc and verifies all sent recipients before clearing", async (t) => {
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
  const sends = []
  t.mock.method(api, "send", async (payload) => {
    sends.push(payload)
    return { ...payload, id: "sent", folder: "Sent", subject: payload.subject || "(no subject)", bodyText: payload.text, bcc: sends.length === 1 ? [] : payload.bcc }
  })
  await act(async () => root.render(h(QueryClientProvider, { client }, h(MiniAppPage))))
  const field = (name) => document.querySelector('input[name="' + name + '"]')
  await click(button("写信"))
  assert.equal(field("bcc"), null)
  await click(button("抄送 / 密送"))
  await input(field("bcc"), "private@example.org")
  await click(document.querySelector('[aria-label="返回"]'))
  await click(button("继续编辑"))
  assert.equal(field("bcc").value, "private@example.org")
  assert.ok(!button("发送").disabled)
  await input(field("cc"), '"Example, Team" <PRIVATE@example.org>')
  assert.match(document.body.textContent, /密送地址.*可见/)
  await click(button("发送"))
  await input(field("cc"), "not-an-address")
  await click(button("发送"))
  assert.equal(field("cc").getAttribute("aria-invalid"), "true")
  await input(
    field("cc"),
    Array.from({ length: 100 }, (_, i) => "copy" + i + "@example.org").join(",")
  )
  assert.ok(button("发送").disabled)
  assert.match(document.body.textContent, /100/)
  assert.equal(sends.length, 0)
  await input(field("cc"), '"Example, Team" <copy@example.org>；other@example.org')
  await input(field("to"), "person@example.org")
  await click(button("发送"))
  assert.match(document.querySelector('[role="alert"]').textContent, /无法确认发送结果/)
  assert.equal(field("bcc").value, "private@example.org")
  await click(button("发送"))
  assert.deepEqual(sends[1], sends[0])
  assert.deepEqual(sends[1].to, ["person@example.org"])
  assert.deepEqual(sends[1].cc, ['"Example, Team" <copy@example.org>', "other@example.org"])
  assert.deepEqual(sends[1].bcc, ["private@example.org"])
  await click(button("写信"))
  await click(button("抄送 / 密送"))
  assert.equal(field("cc").value, "")
  assert.equal(field("bcc").value, "")
  await input(field("bcc"), "private@example.org")
  await click(button("发送"))
  assert.deepEqual(sends[2].to, [])
  assert.deepEqual(sends[2].bcc, ["private@example.org"])
  assert.ok(button("写信"))
})
