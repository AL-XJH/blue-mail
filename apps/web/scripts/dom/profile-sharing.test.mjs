import { after, test } from "node:test"
import assert from "node:assert/strict"
import { setTimeout as delay } from "node:timers/promises"
import { button, click, input } from "./setup.mjs"
import { act, createElement as h } from "react"
import { createRoot } from "react-dom/client"
import { QueryClient, QueryClientProvider } from "@tanstack/react-query"

const { MailboxSharingSection } = await import("@/components/profile-sharing")
const { api } = await import("@/lib/api")
const { useToasts } = await import("@/hooks/use-toast")
after(() => window.close())
const settle = () => act(async () => delay(25))
const actions = (title) => [...document.querySelectorAll('button[title="' + title + '"]')]

async function mountDelayedSharing(t) {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: 60000 } },
  })
  const root = createRoot(document.getElementById("root"))
  const requests = []
  t.after(async () => {
    await act(async () => {
      root.unmount()
      client.clear()
      for (const request of requests) request.respond([])
    })
  })
  t.mock.method(globalThis, "fetch", (path, { signal }) => {
    if (path.startsWith("/api/me/notifications?"))
      return Response.json({ items: [], unreadCount: 0 })
    const pending = Promise.withResolvers()
    signal.addEventListener("abort", () => pending.reject(signal.reason), { once: true })
    requests.push({ path, signal, respond: (items) => pending.resolve(Response.json({ items })) })
    return pending.promise
  })
  await act(async () =>
    root.render(h(QueryClientProvider, { client }, h(MailboxSharingSection, { mailboxes: [] })))
  )
  return requests
}

const sentPath = "/api/me/mailbox-shares"
const receivedPath = sentPath + "/received"
const shareRow = {
  id: "share",
  version: 1,
  mailboxId: "mailbox",
  mailboxAddress: "box@example.org",
  sharedWithEmail: "guest@example.org",
  ownerEmail: "owner@example.org",
  scope: "all",
  status: "active",
}

function Notices() {
  const [notice] = useToasts()
  return h("output", null, notice?.title, notice?.description)
}

async function mountSharing(t, mailboxes = []) {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: 60000 } },
  })
  const root = createRoot(document.getElementById("root"))
  t.after(async () => {
    await act(async () => root.unmount())
    client.clear()
  })
  t.mock.method(api, "notifications", async () => ({ items: [] }))
  await act(async () =>
    root.render(
      h(QueryClientProvider, { client }, h(MailboxSharingSection, { mailboxes }), h(Notices))
    )
  )
  await settle()
  return client
}

test("a leave conflict can mean the grant changed, so only a confirmed retry reports success", async (t) => {
  const revised = { ...shareRow, version: 2, allowAttachments: true }
  let attempts = 0
  const reads = []
  t.mock.method(globalThis, "fetch", (path, { method }) => {
    if (path === sentPath) return Response.json({ items: [] })
    if (path === receivedPath) {
      reads.push(attempts)
      return Response.json({ items: attempts > 1 ? [] : [attempts ? revised : shareRow] })
    }
    assert.equal(path, sentPath + "/share/leave")
    assert.equal(method, "DELETE")
    attempts++
    return attempts === 1
      ? Response.json({ error: "已退出该共享或共享已变更，请刷新后重试" }, { status: 409 })
      : Response.json({ ok: true })
  })
  await mountSharing(t)
  await click(button("共享给我"))
  await settle()
  const leave = async () => {
    await click(actions("退出共享")[0])
    await click(button("退出共享"))
    await settle()
  }
  const notice = () => document.querySelector("output").textContent
  await leave()
  assert.deepEqual(reads, [0, 1])
  assert.match(document.body.textContent, /可下载附件/)
  assert.doesNotMatch(notice(), /已退出邮箱共享/)
  assert.match(notice(), /共享已变更/)
  await leave()
  assert.deepEqual(reads, [0, 1, 2])
  assert.equal(actions("退出共享").length, 0)
  assert.equal(notice(), "已退出邮箱共享")
})

test("switching share history tabs aborts pending requests and reuses completed results", async (t) => {
  const requests = await mountDelayedSharing(t)
  await click(button("共享给我"))
  await click(button("我发起的"))
  const dropped = requests.slice(0, 2).filter(({ signal }) => signal.aborted).length
  t.diagnostic("abandoned share list GETs aborted=" + dropped + "/2")
  assert.equal(dropped, 2)
  assert.deepEqual(requests.map(({ path }) => path), [sentPath, receivedPath, sentPath])
  assert.equal(requests[2].signal.aborted, false)
  await act(async () => requests[2].respond([shareRow]))
  await settle()
  assert.ok(document.body.textContent.includes(shareRow.sharedWithEmail))

  await click(button("共享给我"))
  assert.equal(requests[3].path, receivedPath)
  assert.equal(requests[3].signal.aborted, false)
  await act(async () => requests[3].respond([shareRow]))
  await settle()
  assert.ok(document.body.textContent.includes(shareRow.ownerEmail))
  await click(button("我发起的"))
  assert.ok(document.body.textContent.includes(shareRow.sharedWithEmail))
  assert.equal(requests.length, 4)
})

test("closing share audit aborts the pending request and reopening loads the audit", async (t) => {
  const requests = await mountDelayedSharing(t)
  await act(async () => requests[0].respond([shareRow]))
  await settle()
  await click(actions("查看审计")[0])
  const auditPath = sentPath + "/share/audit"
  assert.equal(requests[1].path, auditPath)
  assert.equal(requests[1].signal.aborted, false)
  await click(button("关闭"))
  t.diagnostic("abandoned share audit GETs aborted=" + Number(requests[1].signal.aborted) + "/1")
  assert.equal(requests[1].signal.aborted, true)
  await click(actions("查看审计")[0])
  assert.equal(requests[2].path, auditPath)
  assert.equal(requests[2].signal.aborted, false)
  await act(async () =>
    requests[2].respond([
      {
        id: "event",
        event: "created",
        actorEmail: shareRow.ownerEmail,
        createdAt: "2026-03-01T00:00:00Z",
      },
    ])
  )
  await settle()
  assert.ok(document.querySelector('[role="dialog"]').textContent.includes(shareRow.ownerEmail))
})

test("large share histories render a page, ignore form changes and keep action targets current", async (t) => {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: 60000 } },
  })
  const root = createRoot(document.getElementById("root"))
  t.after(async () => {
    await act(async () => root.unmount())
    client.clear()
  })
  let lastAccessReads = 0
  const items = Array.from({ length: 121 }, (_, index) => ({
    id: String(index),
    version: 1,
    mailboxId: "mailbox",
    mailboxAddress: "box@example.org",
    sharedWithEmail: "guest" + index + "@example.org",
    ownerEmail: "owner" + index + "@example.org",
    scope: "all",
    status: "active",
    get lastAccessedAt() {
      lastAccessReads++
      return undefined
    },
  }))
  const sent = t.mock.method(api, "mailboxShares", async () => ({ items }))
  const received = t.mock.method(api, "receivedMailboxShares", async () => ({ items }))
  t.mock.method(api, "notifications", async () => ({ items: [] }))
  const revoke = t.mock.method(api, "deleteMailboxShare", async () => ({ ok: true }))
  await act(async () => {
    root.render(
      h(
        QueryClientProvider,
        { client },
        h(MailboxSharingSection, {
          mailboxes: [{ id: "mailbox", address: "box@example.org" }],
        })
      )
    )
  })
  await settle()
  const visible = actions("撤销共享").length
  lastAccessReads = 0
  const start = performance.now()
  await click(document.querySelector('[role="switch"]'))
  t.diagnostic(
    "rendered shares=" +
      visible +
      ", access reads on toggle=" +
      lastAccessReads +
      ", ms=" +
      (performance.now() - start).toFixed(1)
  )
  assert.equal(visible, 24)
  assert.equal(lastAccessReads, 0)
  const jump = document.querySelector('[aria-label="跳转页码"]')
  await input(jump, "6")
  await click(button("跳转"))
  assert.equal(actions("撤销共享").length, 1)
  assert.equal(sent.mock.callCount(), 1)
  assert.equal(received.mock.callCount(), 0)
  await click(actions("撤销共享")[0])
  assert.ok(document.querySelector('[role="dialog"]').textContent.includes("guest120@example.org"))
  await act(async () => {
    client.setQueryData(["mailbox-shares"], { items: items.slice(0, 25) })
    button("撤销共享").click()
  })
  await settle()
  assert.equal(revoke.mock.callCount(), 0)
  assert.ok(button("撤销共享").disabled)
  await click(button("取消"))
  assert.ok(document.body.textContent.includes("guest24@example.org"))
  assert.ok(button("下一页").disabled)
  await click(button("共享给我"))
  await settle()
  assert.ok(document.body.textContent.includes("owner0@example.org"))
  assert.equal(actions("退出共享").length, 24)
  assert.equal(received.mock.callCount(), 1)
  await click(button("我发起的"))
  assert.ok(document.body.textContent.includes("guest0@example.org"))
  assert.equal(sent.mock.callCount(), 1)
})

test("share history combines scope, peer, status and download filters before paging and rechecks the selected grant", async (t) => {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: 60000 } },
  })
  const root = createRoot(document.getElementById("root"))
  t.after(async () => {
    await act(async () => root.unmount())
    client.clear()
  })
  const items = Array.from({ length: 52 }, (_, i) => ({
    id: "share" + i,
    version: 1,
    mailboxId: "mailbox",
    mailboxAddress: "office@example.org",
    sharedWithEmail: "guest" + i + "@example.org",
    sharedWithName: "Team " + i,
    ownerName: "Manager",
    ownerEmail: "owner" + i + "@example.org",
    scope: "custom",
    folderIds: [],
    labelIds: ["label"],
    folderNames: [],
    labelNames: [i >= 48 ? "Finance" : "News"],
    status: i % 2 === 0 ? "active" : "expiring",
    allowAttachments: i % 4 === 3,
  }))
  const sent = t.mock.method(api, "mailboxShares", async () => ({ items }))
  t.mock.method(api, "receivedMailboxShares", async () => ({ items }))
  t.mock.method(api, "notifications", async () => ({ items: [] }))
  const revoke = t.mock.method(api, "deleteMailboxShare", async () => ({ ok: true }))
  await act(async () =>
    root.render(
      h(
        QueryClientProvider,
        { client },
        h(MailboxSharingSection, { mailboxes: [{ id: "mailbox", address: "office@example.org" }] })
      )
    )
  )
  await settle()
  const field = (name) => document.querySelector('[aria-label="' + name + '"]')
  const change = (name, value) =>
    act(async () => {
      const el = field(name)
      el.value = value
      el.dispatchEvent(new Event("change", { bubbles: true }))
    })
  await click(button("下一页"))
  await input(field("搜索共享记录"), " TEAM   finance office ")
  assert.equal(actions("撤销共享").length, 4)
  await change("共享状态", "expiring")
  assert.equal(actions("撤销共享").length, 2)
  await change("附件权限", "allowed")
  assert.equal(actions("撤销共享").length, 1)
  assert.ok(document.body.textContent.includes("guest51@example.org"))
  await click(actions("撤销共享")[0])
  assert.match(document.querySelector('[role="dialog"]').textContent, /guest51@example.org/)
  await act(async () => {
    client.setQueryData(["mailbox-shares"], {
      items: items.map((item, i) =>
        i === 51 ? { ...item, version: 2, allowAttachments: false } : item
      ),
    })
    button("撤销共享").click()
  })
  await settle()
  assert.equal(revoke.mock.callCount(), 0)
  assert.ok(button("撤销共享").disabled)
  await click(button("取消"))
  assert.match(document.body.textContent, /没有匹配的共享记录/)
  await click(button("清除筛选"))
  assert.ok(document.body.textContent.includes("guest0@example.org"))
  assert.equal(field("共享状态").value, "all")
  assert.equal(field("附件权限").value, "all")
  assert.equal(sent.mock.callCount(), 1)
  await input(field("搜索共享记录"), "guest51")
  await click(button("共享给我"))
  await settle()
  assert.equal(field("搜索共享记录").value, "")
  await input(field("搜索共享记录"), "guest51")
  assert.equal(actions("退出共享").length, 0)
  await input(field("搜索共享记录"), "MANAGER owner51")
  assert.equal(actions("退出共享").length, 1)
  await change("附件权限", "body")
  assert.equal(actions("退出共享").length, 0)
})

test("share notifications page and mark only the visible unread IDs while keeping newly arrived notices", async (t) => {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: 60000 } },
  })
  const root = createRoot(document.getElementById("root"))
  t.after(async () => {
    await act(async () => root.unmount())
    client.clear()
  })
  t.mock.method(api, "mailboxShares", async () => ({ items: [] }))
  const item = (id) => ({
    id,
    title: "Notice " + id,
    body: "body " + id,
    createdAt: "2026-03-01T00:00:00Z",
  })
  const receipt = Promise.withResolvers()
  const first = Array.from({ length: 5 }, (_, i) => item("first-" + i))
  const old = item("tail")
  const incoming = item("new")
  const acknowledged = new Set()
  let arrived = false
  const list = t.mock.method(
    api,
    "notifications",
    async ({ cursor, unread, limit, signal } = {}) => {
      assert.ok(signal)
      assert.equal(unread, true)
      assert.equal(limit, 5)
      const all = [...(arrived ? [incoming] : []), ...first, old].filter(
        (n) => !acknowledged.has(n.id)
      )
      const page = cursor ? all.filter((n) => n.id === old.id) : all.slice(0, limit)
      return {
        items: page,
        unreadCount: all.length,
        nextCursor: !cursor && all.length > limit ? "p2" : "",
      }
    }
  )
  const single = t.mock.method(api, "readNotification", async (id) => {
    acknowledged.add(id)
    return { ok: true, updated: 1, unreadCount: 1 }
  })
  const batch = t.mock.method(api, "readNotifications", async (ids) => {
    assert.deepEqual(
      ids,
      first.map((n) => n.id)
    )
    arrived = true
    await receipt.promise
    for (const id of ids) acknowledged.add(id)
    return { ok: true, updated: ids.length, unreadCount: 2 }
  })
  await act(async () =>
    root.render(h(QueryClientProvider, { client }, h(MailboxSharingSection, { mailboxes: [] })))
  )
  await settle()
  const next = () => button("下一页通知")
  const prev = () => button("上一页通知")
  const mark = () => button("本页标为已读")
  const region = () => document.querySelector('section[aria-label="共享通知"]')
  const badge = () => region().querySelector('[role="status"]')
  assert.match(badge().textContent, /6/)
  assert.ok(!region().textContent.includes(old.title))
  await click(next())
  await settle()
  assert.ok(region().textContent.includes(old.title))
  assert.ok(!region().textContent.includes(first[0].title))
  assert.equal(list.mock.calls.at(-1).arguments[0].cursor, "p2")
  await click(prev())
  await settle()
  await act(async () => {
    mark().click()
    mark().click()
  })
  // useIsMutating notifies observers asynchronously. Keep the receipt pending until the UI catches up.
  await settle()
  assert.equal(batch.mock.callCount(), 1)
  assert.ok(mark().disabled)
  await act(async () => receipt.resolve())
  await settle()
  assert.match(badge().textContent, /2/)
  assert.ok(region().textContent.includes(incoming.title))
  assert.ok(region().textContent.includes(old.title))
  assert.ok(!region().textContent.includes(first[0].title))
  await click(
    [...region().querySelectorAll("button")].find((el) => el.textContent.includes(incoming.title))
  )
  await settle()
  assert.equal(single.mock.calls[0].arguments[0], incoming.id)
  assert.match(badge().textContent, /1/)
  assert.ok(!region().textContent.includes(incoming.title))
})

test("the share notification list keeps single-item reads on older servers and offers read retries", async (t) => {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  const root = createRoot(document.getElementById("root"))
  t.after(async () => {
    await act(async () => root.unmount())
    client.clear()
  })
  t.mock.method(api, "mailboxShares", async () => ({ items: [] }))
  let fail = true
  let read = false
  const item = {
    id: "legacy",
    title: "Legacy notice",
    body: "Review",
    createdAt: "2026-03-01T00:00:00Z",
  }
  t.mock.method(api, "notifications", async () => {
    if (fail) throw new Error("offline")
    return {
      items: [
        { ...item, id: "read", title: "Already read", readAt: item.createdAt },
        ...(read ? [] : [item]),
      ],
    }
  })
  const single = t.mock.method(api, "readNotification", async () => {
    read = true
    return { ok: true }
  })
  await act(async () =>
    root.render(h(QueryClientProvider, { client }, h(MailboxSharingSection, { mailboxes: [] })))
  )
  await settle()
  assert.match(document.querySelector('[role="alert"]').textContent, /共享通知加载失败/)
  fail = false
  await click(button("重试"))
  await settle()
  assert.equal(button("本页标为已读"), undefined)
  assert.ok(document.body.textContent.includes(item.title))
  assert.ok(!document.body.textContent.includes("Already read"))
  await click(
    [...document.querySelector('section[aria-label="共享通知"]').querySelectorAll("button")].find(
      (el) => el.textContent.includes(item.title)
    )
  )
  await settle()
  assert.equal(single.mock.callCount(), 1)
  assert.ok(!document.body.textContent.includes(item.title))
})

test("leaving a pending notification page aborts it and a lost read receipt triggers a fresh list", async (t) => {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  const root = createRoot(document.getElementById("root"))
  t.after(async () => {
    await act(async () => root.unmount())
    client.clear()
  })
  t.mock.method(api, "mailboxShares", async () => ({ items: [] }))
  const pending = Promise.withResolvers()
  let signal
  const item = {
    id: "n1",
    title: "Earlier notice",
    body: "Review",
    createdAt: "2026-03-01T00:00:00Z",
  }
  const incoming = { ...item, id: "n2", title: "Other notice" }
  let read = false
  t.mock.method(api, "notifications", async (options) => {
    if (options.cursor) {
      signal = options.signal
      return pending.promise
    }
    return read
      ? { items: [incoming], unreadCount: 1 }
      : { items: [item], unreadCount: 2, nextCursor: "next" }
  })
  const single = t.mock.method(api, "readNotification", async () => {
    read = true
    throw new Error("lost receipt")
  })
  await act(async () =>
    root.render(h(QueryClientProvider, { client }, h(MailboxSharingSection, { mailboxes: [] })))
  )
  await settle()
  await click(button("下一页通知"))
  await settle()
  assert.equal(signal.aborted, false)
  await click(button("上一页通知"))
  await settle()
  assert.equal(signal.aborted, true)
  await act(async () => pending.resolve({ items: [incoming], unreadCount: 2 }))
  await settle()
  assert.ok(!document.body.textContent.includes(incoming.title))
  await click(
    [...document.querySelectorAll("button")].find((el) => el.textContent.includes(item.title))
  )
  await settle()
  assert.equal(single.mock.callCount(), 1)
  assert.ok(!document.body.textContent.includes(item.title))
  assert.ok(document.body.textContent.includes(incoming.title))
})

test("a notification receipt from the previous account does not invalidate the new user's list", async (t) => {
  const { startAuthSession } = await import("@/lib/auth-session")
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  const root = createRoot(document.getElementById("root"))
  t.after(async () => {
    await act(async () => root.unmount())
    client.clear()
  })
  t.mock.method(api, "mailboxShares", async () => ({ items: [] }))
  const pending = Promise.withResolvers()
  const item = { id: "n1", title: "First user", body: "Review", createdAt: "2026-03-01T00:00:00Z" }
  let current = item
  const list = t.mock.method(api, "notifications", async () => ({
    items: [current],
    unreadCount: 1,
  }))
  const single = t.mock.method(api, "readNotification", async () => pending.promise)
  await act(async () =>
    root.render(h(QueryClientProvider, { client }, h(MailboxSharingSection, { mailboxes: [] })))
  )
  await settle()
  await click(
    [...document.querySelectorAll("button")].find((el) => el.textContent.includes(item.title))
  )
  assert.equal(single.mock.callCount(), 1)
  current = { ...item, id: "n2", title: "Second user" }
  await act(async () => startAuthSession(client))
  await settle()
  assert.equal(list.mock.callCount(), 2)
  await act(async () => pending.resolve({ ok: true, updated: 1, unreadCount: 0 }))
  await settle()
  assert.equal(list.mock.callCount(), 2)
  assert.ok(document.body.textContent.includes(current.title))
  assert.ok(!document.body.textContent.includes(item.title))
})

test("share audit filters the entire history by actor and event before paging, without refetching", async (t) => {
  t.mock.method(api, "mailboxShares", async () => ({ items: [shareRow] }))
  const items = Array.from({ length: 51 }, (_, i) => ({
    id: "audit" + i,
    event: i % 2 ? "accessed" : "updated",
    actorEmail: i === 0 ? "" : "actor" + i + "@example.org",
    createdAt: "2026-03-01T00:00:00Z",
  }))
  const audit = t.mock.method(api, "mailboxShareAudit", async () => ({ items }))
  const client = await mountSharing(t)
  const dialog = () => document.querySelector('[role="dialog"]')
  const actors = () => [...dialog().querySelectorAll("span[title]")].map((el) => el.title)
  const search = () => dialog().querySelector('input[type="search"]')
  const eventType = () => dialog().querySelector("select")
  const open = async () => {
    await click(actions("查看审计")[0])
    await settle()
  }
  await open()
  assert.equal(actors().length, 20)
  await click(button("下一页"))
  assert.equal(actors()[0], items[20].actorEmail)
  await act(async () => {
    eventType().value = "updated"
    eventType().dispatchEvent(new Event("change", { bubbles: true }))
  })
  assert.deepEqual(
    actors(),
    items
      .filter((item) => item.event === "updated")
      .slice(0, 20)
      .map((item) => item.actorEmail)
  )
  await click(button("下一页"))
  assert.equal(actors().length, 6)
  await input(search(), " ACTOR5 ")
  assert.deepEqual(actors(), [items[50].actorEmail])
  await input(search(), "actor51")
  assert.match(dialog().textContent, /没有匹配的审计记录/)
  await click(button("清除筛选"))
  assert.equal(document.activeElement, search())
  assert.equal(eventType().value, "all")
  await click(button("下一页"))
  await click(button("下一页"))
  assert.equal(actors().length, 11)
  await act(async () => {
    client.setQueryData(["mailbox-share-audit", shareRow.id], { items: items.slice(0, 2) })
  })
  await settle()
  assert.deepEqual(actors(), ["", items[1].actorEmail])
  await input(search(), "missing")
  await click(button("关闭"))
  await open()
  assert.equal(search().value, "")
  assert.equal(actors().length, 2)
  assert.equal(audit.mock.callCount(), 1)
})

for (const received of [false, true]) {
  const label = received ? "退出共享" : "撤销共享"
  test(label + " rechecks a restored grant after confirmation and before dispatch", async (t) => {
    let row = shareRow
    t.mock.method(api, "mailboxShares", async () => ({ items: [row] }))
    t.mock.method(api, "receivedMailboxShares", async () => ({ items: [row] }))
    const remove = t.mock.method(api, received ? "leaveMailboxShare" : "deleteMailboxShare", async () => ({ ok: true }))
    const client = await mountSharing(t)
    if (received) {
      await click(button("共享给我"))
      await settle()
    }
    const directory = { items: [{ id: shareRow.mailboxId, access: "shared" }] }
    client.setQueryData(["mailboxes", "mine"], directory)
    const key = received ? ["mailbox-shares", "received"] : ["mailbox-shares"]
    await click(actions(label)[0])
    await act(async () => {
      button(label).click()
      row = { ...shareRow, version: 2 }
      client.setQueryData(key, { items: [row] })
    })
    await settle()
    assert.equal(remove.mock.callCount(), 0)
    assert.equal(document.querySelector('[role="dialog"]'), null)
    assert.deepEqual(client.getQueryData(["mailboxes", "mine"]), directory)
    await click(actions(label)[0])
    await click(button(label))
    await settle()
    assert.equal(remove.mock.callCount(), 1)
  })
}

test("an account change after share confirmation drops the write and closes the old dialog", async (t) => {
  const { startAuthSession } = await import("@/lib/auth-session")
  let rows = [shareRow]
  t.mock.method(api, "mailboxShares", async () => ({ items: rows }))
  const remove = t.mock.method(api, "deleteMailboxShare", async () => ({ ok: true }))
  const client = await mountSharing(t)
  await click(actions("撤销共享")[0])
  await act(async () => {
    button("撤销共享").click()
    rows = []
    startAuthSession(client)
  })
  await settle()
  assert.equal(remove.mock.callCount(), 0)
  assert.equal(document.querySelector('[role="dialog"]'), null)
  assert.ok(!document.body.textContent.includes(shareRow.sharedWithEmail))
})
