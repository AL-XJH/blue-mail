import { after, test } from "node:test"
import assert from "node:assert/strict"
import { click, input } from "./setup.mjs"
import { act, createElement as h } from "react"
import { createRoot } from "react-dom/client"
import { QueryClient, QueryClientProvider } from "@tanstack/react-query"

globalThis.DOMParser = window.DOMParser
const { MiniAppPage } = await import("@/pages/miniapp")
after(() => window.close())
const button = (text) =>
  [...document.querySelectorAll("button")].find((node) => node.textContent.trim() === text)
const label = (name) => document.querySelector('[aria-label="' + name + '"]')
const select = async (name, value) =>
  act(async () => {
    const field = label(name)
    assert.ok(field, name)
    field.value = value
    assert.equal(field.value, value)
    field.dispatchEvent(new Event("change", { bubbles: true }))
  })
async function waitFor(check) {
  for (let i = 0; i < 60 && !check(); i++)
    await act(async () => new Promise((resolve) => setTimeout(resolve, 10)))
  assert.ok(check(), document.querySelector("[role=alert]")?.textContent || String(check))
}
const account = {
  id: "remote",
  name: "Work",
  mailboxId: "bound",
  enabled: true,
  storageMode: "remote",
  syncReadState: false,
}
const row = {
  id: "same",
  mailboxId: "bound",
  externalAccountId: "remote",
  from: "desk@example.test",
  subject: "Invitation",
  receivedAt: "2026-01-01T00:00:00Z",
  snippet: "Hello",
  folder: "INBOX",
  to: ["team@example.test"],
  cc: [],
  isRead: false,
  isStarred: false,
  attachments: [
    {
      messageId: "same",
      id: "file",
      contentType: "text/plain",
      filename: "notes.txt",
      sizeBytes: 6,
    },
  ],
}
const path = "/api/mail/external-accounts"
const full = [
  "mail.access",
  "mail.messages.read",
  "mail.messages.organize",
  "mail.messages.send",
  "mail.attachments.download",
]
async function mount(t, permissions = full, override = () => {}) {
  window.localStorage.clear()
  const client = new QueryClient({ defaultOptions: { queries: { retry: false, gcTime: 0 } } })
  const root = createRoot(document.getElementById("root"))
  t.after(async () => {
    await act(async () => root.unmount())
    client.clear()
  })
  const calls = []
  t.mock.method(globalThis, "fetch", async (url, init) => {
    const { pathname, searchParams } = new URL(url, window.location.href)
    const call = {
      pathname,
      searchParams,
      signal: init.signal,
      body: init.body ? JSON.parse(init.body) : null,
    }
    calls.push(call)
    const custom = override(call, client)
    if (custom) return custom
    const json = (body) => Response.json(body)
    switch (pathname) {
      case "/api/public/settings":
        return json({ externalImapEnabled: true })
      case "/api/me":
        return json({ user: { id: "person", role: "user", permissions } })
      case "/api/mail/mailboxes":
        return json({
          items: [
            { id: "other", address: "other@example.test" },
            { id: "bound", address: "bound@example.test" },
            { id: "shared", address: "shared@example.test", access: "read" },
          ],
        })
      case "/api/mail/messages":
        return json({ items: [] })
      case path:
        return json({
          items: [
            account,
            { ...account, id: "mirror", name: "Archive", storageMode: "local" },
            { ...account, id: "shared-imap", mailboxId: "shared" },
          ],
        })
      case path + "/remote/folders":
      case path + "/mirror/folders":
        return json({
          items: [
            { name: "Out", role: "Sent" },
            { name: "INBOX", role: "Inbox" },
            { name: "Secret", hidden: true },
          ],
        })
      case path + "/remote/messages":
      case path + "/mirror/messages":
        return json({ items: [{ ...row, externalAccountId: pathname.split("/")[4] }] })
      case path + "/remote/messages/same":
      case path + "/mirror/messages/same":
        return json({ ...row, externalAccountId: pathname.split("/")[4], bodyText: "Welcome" })
      case path + "/remote/messages/same/star":
        return json({ ok: true, starred: true })
      case path + "/mirror/messages/same/mark-read":
        return json({ ok: true, read: true })
      case "/api/mail/send":
        return json({ ...call.body, id: "sent", folder: "Sent", bodyText: call.body.text })
      default:
        return Response.json({}, { status: 404 })
    }
  })
  await act(async () => root.render(h(QueryClientProvider, { client }, h(MiniAppPage))))
  await waitFor(() => calls.some((c) => c.pathname === "/api/me"))
  return calls
}
async function openAccount(id = "remote") {
  await waitFor(() => document.querySelector('option[value="external:' + id + '"]'))
  await select("选择邮箱", "external:" + id)
  await waitFor(() => document.querySelector("main button"))
}
test("Mini App selects external folders, reads, stars and sends replies from the bound local mailbox", async (t) => {
  const calls = await mount(t)
  await openAccount()
  assert.equal(document.querySelector('option[value="external:shared-imap"]'), null)
  assert.equal(label("外部文件夹").value, "INBOX")
  assert.equal(label("外部文件夹").options.length, 2)
  assert.equal(label("筛选邮件").querySelector('[value="attachments"]'), null)
  await select("外部文件夹", "Out")
  await input(label("搜索邮件"), "meeting")
  await click(label("搜索"))
  await select("筛选邮件", "starred")
  const last = calls.at(-1)
  assert.equal(last.pathname, path + "/remote/messages")
  assert.deepEqual(Object.fromEntries(last.searchParams), {
    folder: "Out",
    cursor: "",
    q: "meeting",
    limit: "50",
    filter: "starred",
  })
  await select("筛选邮件", "all")
  await click(document.querySelector("main button"))
  await waitFor(() => document.querySelector("iframe"))
  assert.equal(
    document.querySelector("a[download]").getAttribute("href"),
    path + "/remote/attachments/same/file"
  )
  assert.ok(!calls.some((c) => c.pathname.endsWith("/mark-read")))
  await click(label("星标"))
  assert.deepEqual(calls.at(-1).body, { starred: true })
  assert.equal(calls.at(-1).pathname, path + "/remote/messages/same/star")
  await click(button("回复"))
  assert.equal(document.querySelector("main select").value, "bound")
  await act(async () => {
    const field = document.querySelector("textarea")
    Object.getOwnPropertyDescriptor(window.HTMLTextAreaElement.prototype, "value").set.call(
      field,
      "Thanks"
    )
    field.dispatchEvent(new Event("input", { bubbles: true }))
  })
  await click(button("发送"))
  const sent = calls.find((c) => c.pathname === "/api/mail/send")?.body
  assert.equal(sent.mailboxId, "bound")
  assert.equal(sent.from, "bound@example.test")
  assert.deepEqual(sent.to, ["team@example.test"])
  assert.equal(label("选择邮箱").value, "external:remote")
  await openAccount("mirror")
  assert.ok(label("筛选邮件").querySelector('[value="attachments"]'))
  await click(document.querySelector("main button"))
  assert.deepEqual(
    calls.find((c) => c.pathname === path + "/mirror/messages/same/mark-read")?.body,
    { read: true }
  )
})
test("external read permission alone cannot expose attachments, star or send", async (t) => {
  const calls = await mount(t, full.slice(0, 2))
  await openAccount("mirror")
  assert.ok(!document.body.textContent.includes("写信"))
  await click(document.querySelector("main button"))
  await waitFor(() => document.querySelector("iframe"))
  assert.ok(label("星标").disabled)
  assert.ok(!document.body.textContent.includes("回复"))
  assert.equal(document.querySelector("a[download]"), null)
  assert.ok(!calls.some((c) => c.body))
})
test("late IMAP results and mismatched details never cross account boundaries", async (t) => {
  const stale = Promise.withResolvers()
  const calls = await mount(t, full, (c) => {
    if (c.pathname === path + "/remote/messages") return stale.promise
    if (c.pathname === path + "/mirror/messages/same")
      return Response.json({ ...row, bodyText: "Other account" })
  })
  await waitFor(() => document.querySelector('option[value="external:remote"]'))
  await select("选择邮箱", "external:remote")
  await waitFor(() => calls.some((c) => c.pathname === path + "/remote/messages"))
  const pending = calls.at(-1)
  await openAccount("mirror")
  assert.equal(pending.signal.aborted, true)
  await act(async () => stale.resolve(Response.json({ items: [{ ...row, subject: "Stale" }] })))
  assert.doesNotMatch(document.body.textContent, /Stale/)
  await click(document.querySelector("main button"))
  assert.ok(document.querySelector("[role=alert]"))
  assert.equal(document.querySelector("iframe"), null)
  assert.ok(!calls.some((c) => c.body))
  await select("选择邮箱", "bound")
  assert.equal(label("外部文件夹"), null)
  assert.equal(calls.at(-1).pathname, "/api/mail/messages")
})

test("reconfiguring an IMAP connection retires its reader before another account can reuse the UID", async (t) => {
  let client
  let replacement = false
  const calls = await mount(t, full, (call, cache) => {
    client = cache
    if (replacement && call.pathname === path)
      return Response.json({ items: [{ ...account, host: "new.example.test" }] })
    if (replacement && call.pathname === path + "/remote/messages")
      return Response.json({ items: [{ ...row, subject: "New mail" }] })
  })
  await openAccount()
  await click(document.querySelector("main button"))
  await waitFor(() => document.querySelector("iframe"))
  replacement = true
  await act(async () => client.invalidateQueries({ queryKey: ["miniapp-external"] }))
  await waitFor(() => !document.querySelector("iframe"))
  assert.equal(label("星标"), null)
  assert.equal(document.querySelector("a[download]"), null)
  assert.equal(calls.filter((c) => c.pathname.endsWith("/messages/same")).length, 1)
  await openAccount()
  assert.ok(button("写信"))
  assert.match(document.querySelector("main").textContent, /New mail/)
  assert.equal(calls.filter((c) => c.pathname.endsWith("/remote/folders")).length, 2)
})

test("a confirmed mirror read refreshes folder counts without fetching the message list twice", async (t) => {
  let unread = 1
  const calls = await mount(t, full, (call) => {
    if (call.pathname === path + "/mirror/folders")
      return Response.json({ items: [{ name: "INBOX", role: "Inbox", unreadCount: unread }] })
    if (call.pathname === path + "/mirror/messages/same/mark-read") unread = 0
  })
  await openAccount("mirror")
  assert.equal(label("外部文件夹").selectedOptions[0].textContent, "INBOX · 1")
  await click(document.querySelector("main button"))
  await waitFor(() => document.querySelector("iframe"))
  await click(label("返回"))
  await waitFor(() => label("外部文件夹").selectedOptions[0].textContent === "INBOX")
  assert.equal(calls.filter((c) => c.pathname === path + "/mirror/messages").length, 1)
})

test("the Mini App does not request accounts without mail read access", async (t) => {
  const calls = await mount(t, ["mail.access"])
  await waitFor(() => calls.some((c) => c.pathname === "/api/mail/messages"))
  assert.equal(document.querySelector('option[value^="external:"]'), null)
  assert.ok(!calls.some((c) => c.pathname.startsWith(path)))
})
