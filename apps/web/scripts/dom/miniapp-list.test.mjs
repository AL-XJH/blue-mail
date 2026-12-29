import { after, test } from "node:test"
import assert from "node:assert/strict"
import { button, click, input } from "./setup.mjs"
import { act, createElement as h } from "react"
import { createRoot } from "react-dom/client"
import { QueryClient, QueryClientProvider } from "@tanstack/react-query"

globalThis.DOMParser = window.DOMParser
const { MiniAppPage } = await import("@/pages/miniapp")
const { api } = await import("@/lib/api")
after(() => window.close())

const row = {
  id: "first",
  mailboxId: "box",
  folder: "Inbox",
  from: "sender@example.org",
  subject: "First message",
  to: [],
  cc: [],
  isRead: false,
  isStarred: true,
  hasAttachments: true,
}
const byLabel = (name) => document.querySelector('[aria-label="' + name + '"]')
const select = (name, value) =>
  act(async () => {
    const field = byLabel(name)
    assert.ok(field, name)
    field.value = value
    field.dispatchEvent(new Event("change", { bubbles: true }))
  })
async function mount(t, messages) {
  window.localStorage.clear()
  const client = new QueryClient()
  const root = createRoot(document.getElementById("root"))
  t.after(async () => {
    await act(async () => root.unmount())
    client.clear()
  })
  t.mock.method(api, "publicSettings", async () => ({}))
  t.mock.method(api, "me", async () => ({ user: { id: "u", role: "user", permissions: [] } }))
  t.mock.method(api, "myMailboxes", async () => ({
    items: [
      { id: "box", address: "me@example.org" },
      { id: "shared", address: "shared@example.org", access: "read" },
    ],
  }))
  t.mock.method(api, "messages", messages)
  await act(async () => root.render(h(QueryClientProvider, { client }, h(MiniAppPage))))
}

test("Mini App combines filters with submitted searches, cancels stale pages and resets on mailbox change", async (t) => {
  const calls = []
  const delayed = Promise.withResolvers()
  await mount(t, async (folder, q, cursor, mailboxId, limit, filter, signal) => {
    calls.push({ folder, q, cursor, mailboxId, filter, signal })
    if (cursor) return delayed.promise
    if (filter === "unread") return { items: [row], nextCursor: "next" }
    return { items: [] }
  })
  assert.equal(calls[0].filter, "all")
  await input(byLabel("搜索邮件"), "  Example  ")
  await click(byLabel("搜索"))
  await select("筛选邮件", "unread")
  await click(button("加载更多"))
  const page = calls.at(-1)
  assert.deepEqual([page.filter, page.q, page.cursor], ["unread", "Example", "next"])
  await select("筛选邮件", "attachments")
  assert.ok(page.signal.aborted)
  assert.equal(calls.at(-1).cursor, "")
  assert.equal(calls.at(-1).filter, "attachments")
  await act(async () => delayed.resolve({ items: [row] }))
  assert.ok(!document.body.textContent.includes(row.subject))
  await click(button("清除筛选"))
  assert.equal(calls.at(-1).filter, "all")
  assert.equal(calls.at(-1).q, "Example")
  await select("筛选邮件", "starred")
  await click(button("已发送"))
  await click(byLabel("刷新"))
  const last = calls.at(-1)
  assert.deepEqual([last.folder, last.filter, last.q], ["Sent", "starred", "Example"])
  await select("选择邮箱", "shared")
  const shared = calls.at(-1)
  assert.deepEqual([shared.mailboxId, shared.q, shared.filter], ["shared", "", "all"])
  assert.equal(byLabel("筛选邮件").value, "all")
})

test("Mini App preserves an unsubmitted search when returning from reading or composing", async (t) => {
  const calls = []
  t.mock.method(api, "message", async () => ({ ...row, isRead: true }))
  await mount(t, async (_folder, q, _cursor, mailboxId) => {
    calls.push({ q, mailboxId })
    return { items: [row] }
  })
  const search = () => byLabel("搜索邮件")
  const back = () => click(byLabel("返回"))
  await input(search(), "First")
  await click(byLabel("搜索"))
  const applied = calls.length
  await input(search(), "  Refined term  ")
  assert.equal(calls.length, applied)

  await click(document.querySelector("main button"))
  assert.ok(search().closest("[hidden]"))
  await back()
  assert.equal(search().closest("[hidden]"), null)
  assert.equal(search().value, "  Refined term  ")
  const compose = [...document.querySelectorAll("button")].find(
    (element) => element.textContent.trim() === "写信"
  )
  await click(compose)
  assert.ok(search().closest("[hidden]"))
  await back()
  assert.equal(search().value, "  Refined term  ")
  assert.equal(calls.length, applied)
  assert.deepEqual(calls.at(-1), { q: "First", mailboxId: "box" })

  await click(byLabel("搜索"))
  assert.equal(calls.length, applied + 1)
  assert.deepEqual(calls.at(-1), { q: "Refined term", mailboxId: "box" })
  await input(search(), "Another draft")
  await click(button("已发送"))
  assert.equal(search().value, "Refined term")
  assert.deepEqual(calls.at(-1), { q: "Refined term", mailboxId: "box" })
  await input(search(), "Another mailbox draft")
  await select("选择邮箱", "shared")
  assert.equal(search().value, "")
  assert.deepEqual(calls.at(-1), { q: "", mailboxId: "shared" })
})

test("Mini App removes read rows from unread results and restores a failed unstar in place", async (t) => {
  const delayed = Promise.withResolvers()
  t.mock.method(api, "message", async () => ({ ...row, isRead: true }))
  t.mock.method(api, "star", () => delayed.promise)
  await mount(t, async () => ({ items: [row] }))
  await select("筛选邮件", "unread")
  await click(document.querySelector("main button"))
  await click(byLabel("返回"))
  assert.ok(button("清除筛选"))
  assert.ok(!document.body.textContent.includes(row.subject))
  await select("筛选邮件", "starred")
  await click(document.querySelector("main button"))
  await click(byLabel("星标"))
  await click(byLabel("返回"))
  assert.ok(!document.body.textContent.includes(row.subject))
  await act(async () => delayed.reject(new Error("offline")))
  assert.ok(document.body.textContent.includes(row.subject))
})

test("Mini App reconciles auto-read after returning before the detail response", async (t) => {
  const detail = Promise.withResolvers()
  const refresh = Promise.withResolvers()
  let listCalls = 0
  let read = false
  const fetch = t.mock.method(globalThis, "fetch", async (path, { signal }) => {
    assert.equal(path, "/api/mail/messages/first")
    // The server can commit the read flag before the client gets its response.
    read = true
    await detail.promise
    signal.throwIfAborted()
    return Response.json({ ...row, isRead: true, subject: "Late detail" })
  })
  await mount(t, async () => {
    if (++listCalls === 3) return refresh.promise
    return { items: read ? [] : [row] }
  })
  await select("筛选邮件", "unread")
  await click(document.querySelector("main button"))
  await click(byLabel("返回"))
  assert.ok(document.body.textContent.includes(row.subject))
  await click(byLabel("刷新"))

  await act(async () => detail.resolve())
  assert.ok(!document.body.textContent.includes(row.subject))
  assert.ok(!document.body.textContent.includes("Late detail"))
  assert.equal(document.querySelector("article"), null)
  assert.equal(fetch.mock.callCount(), 1)

  // An overlapping list response must not put the row back in the unread filter.
  await act(async () => refresh.resolve({ items: [row] }))
  assert.ok(!document.body.textContent.includes(row.subject))
  assert.ok(button("清除筛选"))
  assert.equal(listCalls, 3)
})

test("Mini App ignores a previous reader's failure and cancels auto-read on mailbox change", async (t) => {
  const other = { ...row, id: "second", subject: "Second message" }
  const first = Promise.withResolvers()
  const second = Promise.withResolvers()
  let signal
  t.mock.method(api, "message", async (id, options) => {
    if (id === row.id) return first.promise
    signal = options.signal
    return second.promise
  })
  await mount(t, async (_folder, _q, _cursor, id) => ({ items: id === "box" ? [row, other] : [] }))
  await click(document.querySelector("main button"))
  await click(byLabel("返回"))
  await click(document.querySelectorAll("main button")[1])
  await act(async () => first.reject(new Error("offline")))
  assert.ok(byLabel("返回"))
  assert.equal(document.querySelector('[role="alert"]'), null)
  await click(byLabel("返回"))
  assert.equal(signal.aborted, false)
  await select("选择邮箱", "shared")
  assert.equal(signal.aborted, true)
  await act(async () => second.resolve({ ...other, isRead: true }))
  assert.equal(document.querySelector("article"), null)
  assert.ok(!document.body.textContent.includes(other.subject))
})

test("Mini App reconciles a lost unstar receipt without marking read or reviving the row on refresh", async (t) => {
  const lookup = Promise.withResolvers()
  const refresh = Promise.withResolvers()
  const post = Promise.withResolvers()
  const calls = []
  t.mock.method(globalThis, "fetch", (path, init) => {
    calls.push([init.method || "GET", path])
    if (init.method === "POST") return post.promise
    if (path.endsWith("?markRead=0")) return lookup.promise
    return Response.json({ ...row, isRead: true })
  })
  let reads = 0
  await mount(t, async () => (++reads === 3 ? refresh.promise : { items: [row] }))
  await select("筛选邮件", "starred")
  await click(document.querySelector("main button"))
  await click(byLabel("星标"))
  await click(byLabel("返回"))
  await click(byLabel("刷新"))
  await act(async () => post.reject(new TypeError("lost")))
  assert.deepEqual(calls, [
    ["GET", "/api/mail/messages/first"],
    ["POST", "/api/mail/messages/first/star"],
    ["GET", "/api/mail/messages/first?markRead=0"],
  ])
  await act(async () => lookup.resolve(Response.json({ ...row, isStarred: false })))
  await act(async () => refresh.resolve({ items: [row] }))
  assert.ok(!document.body.textContent.includes(row.subject))
  assert.equal(calls.length, 3)
})

test("an ambiguous star result holds the control until a matching read confirms the flag", async (t) => {
  const lookup = Promise.withResolvers()
  const detail = t.mock.method(api, "message", async (_id, options) =>
    options.markRead === false ? lookup.promise : row
  )
  const post = t.mock.method(globalThis, "fetch", () => Response.json({ ok: true }))
  await mount(t, async () => ({ items: [row] }))
  await click(document.querySelector("main button"))
  await click(byLabel("星标"))
  assert.equal(detail.mock.callCount(), 2)
  assert.ok(byLabel("星标").disabled)
  await click(byLabel("星标"))
  await act(async () => lookup.resolve({ ...row, mailboxId: "shared", isStarred: false }))
  assert.equal(byLabel("星标").getAttribute("aria-pressed"), "true")
  assert.ok(!byLabel("星标").disabled)
  assert.equal(post.mock.callCount(), 1)
})

test("switching Mini App mailboxes stops an outstanding star lookup", async (t) => {
  const lookup = Promise.withResolvers()
  let signal
  t.mock.method(api, "message", async (_id, options) => {
    if (options.markRead !== false) return row
    signal = options.signal
    return lookup.promise
  })
  t.mock.method(api, "star", async () => {
    throw new TypeError("lost")
  })
  await mount(t, async (_folder, _q, _cursor, id) => ({ items: id === "box" ? [row] : [] }))
  await click(document.querySelector("main button"))
  await click(byLabel("星标"))
  await click(byLabel("返回"))
  await select("选择邮箱", "shared")
  assert.equal(signal?.aborted, true)
  await act(async () => lookup.resolve({ ...row, isStarred: false }))
  assert.equal(document.querySelector('[role="alert"]'), null)
  assert.ok(!document.body.textContent.includes(row.subject))
})

test("a rejected star change rolls back without an extra detail read", async (t) => {
  const detail = t.mock.method(api, "message", async () => row)
  const post = t.mock.method(globalThis, "fetch", () => new Response(null, { status: 403 }))
  await mount(t, async () => ({ items: [row] }))
  await click(document.querySelector("main button"))
  await click(byLabel("星标"))
  assert.equal(byLabel("星标").getAttribute("aria-pressed"), "true")
  assert.equal(post.mock.callCount(), 1)
  assert.equal(detail.mock.callCount(), 1)
})
