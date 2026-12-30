import { after, test } from "node:test"
import assert from "node:assert/strict"
import { button, click, input } from "./setup.mjs"
import { act, createElement as h } from "react"
import { createRoot } from "react-dom/client"
import { renderToStaticMarkup } from "react-dom/server"
import { MemoryRouter } from "react-router-dom"
import { InfiniteQueryObserver, QueryClient, QueryClientProvider } from "@tanstack/react-query"

HTMLElement.prototype.scrollTo = () => {}
HTMLElement.prototype.scrollIntoView = () => {}
Object.defineProperty(globalThis, "localStorage", { value: window.localStorage })
const desktopMedia = Object.assign(new EventTarget(), { matches: false })
window.matchMedia = (query) =>
  query === "(min-width: 48rem)"
    ? desktopMedia
    : Object.assign(new EventTarget(), { matches: false })
globalThis.EventSource = class extends EventTarget {
  close() {}
}
globalThis.DOMParser = window.DOMParser
const { authApi } = await import("@/lib/auth-api")
const { MailPage } = await import("@/pages/mail")
const { api } = await import("@/lib/api")
const { ApiError } = await import("@/lib/ui-errors")
const { useToasts } = await import("@/hooks/use-toast")
after(() => window.close())

async function settle() {
  await act(async () => new Promise((resolve) => setTimeout(resolve, 10)))
}

async function waitForMailPage(ready) {
  const deadline = performance.now() + 1000
  while (!ready() && performance.now() < deadline) await settle()
  assert.ok(ready(), "mail page did not settle in the expected state")
}

async function mountMail(
  t,
  {
    view = "folder",
    path = "/",
    mailboxes,
    navigation,
    permissions = [],
    settings = {},
    messages,
    sendQueue,
    scheduledSends,
    folders,
    labels,
    desktop = false,
  }
) {
  desktopMedia.matches = desktop
  window.localStorage.clear()
  window.localStorage.setItem("blue-mail:selected-mailbox", navigation?.mailboxId || "box")
  window.localStorage.setItem(
    "blue-mail:mail-navigation",
    JSON.stringify({ mailboxId: "box", mailView: view, ...navigation })
  )
  const root = createRoot(document.getElementById("root"))
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Infinity, gcTime: Infinity } },
  })
  t.after(async () => {
    await act(async () => root.unmount())
    client.clear()
  })
  t.mock.method(authApi, "me", async () => ({
    user: {
      id: "u",
      role: "user",
      permissions: ["mail.access", "mail.messages.read", ...permissions],
    },
  }))
  t.mock.method(authApi, "publicSettings", async () => settings)
  t.mock.method(api, "myMailboxes", mailboxes)
  const empty = async () => ({ items: [] })
  t.mock.method(api, "folders", folders ?? empty)
  t.mock.method(api, "labels", labels ?? empty)
  t.mock.method(api, "scheduledSends", scheduledSends ?? empty)
  t.mock.method(api, "messages", messages ?? empty)
  t.mock.method(api, "sendQueue", sendQueue ?? empty)
  let key = 0
  const remount = async () => {
    key++
    await act(async () =>
      root.render(
        h(
          QueryClientProvider,
          { client },
          h(MemoryRouter, { initialEntries: [path] }, h(MailPage, { key }))
        )
      )
    )
    await settle()
    await settle()
  }
  await remount()
  return { client, remount }
}

function inboxRow(id) {
  return {
    id,
    mailboxId: "box",
    folder: "Inbox",
    from: "sender@example.org",
    subject: id,
    snippet: "",
    isStarred: false,
    isRead: false,
    receivedAt: "2026-01-02T00:00:00Z",
    to: [],
    cc: [],
  }
}

test("a malformed detail cannot trigger auto-read and retry replaces the error", async (t) => {
  const message = { ...inboxRow("detail"), isRead: true, bodyText: "Original body" }
  let malformed = true
  t.mock.method(api, "message", async () =>
    malformed ? { ...message, isRead: undefined } : message
  )
  t.mock.method(api, "markRead", async () => ({ ok: true, read: true }))
  await mountMail(t, {
    permissions: ["mail.messages.organize"],
    mailboxes: async () => ({ items: [{ id: "box", userId: "u", address: "me@example.org" }] }),
    messages: async () => ({ items: [message] }),
  })
  await click(document.querySelector('[data-mail-row-id="detail"]'))
  await settle()
  assert.equal(api.markRead.mock.callCount(), 0)
  assert.ok(document.querySelector('[role="alert"]'))
  assert.equal(document.querySelector("[data-message-meta]"), null)
  malformed = false
  await click(button("重试"))
  await settle()
  assert.equal(api.message.mock.callCount(), 2)
  assert.ok(document.querySelector("[data-message-meta]"))
  assert.equal(api.markRead.mock.callCount(), 0)
})

test("the reader keeps its neighbors after auto-read removes the current search hit", async (t) => {
  const rows = ["first", "middle", "last"].map(inboxRow)
  const read = new Set()
  t.mock.method(api, "markRead", async (id) => {
    read.add(id)
    return { ok: true, read: true }
  })
  t.mock.method(api, "message", async (id) => ({
    ...rows.find((row) => row.id === id),
    bodyText: "text",
    isRead: read.has(id),
  }))
  await mountMail(t, {
    navigation: { query: "is:unread" },
    permissions: ["mail.messages.organize"],
    mailboxes: async () => ({ items: [{ id: "box", userId: "u", address: "me@example.org" }] }),
    messages: async () => ({ items: rows.filter((row) => !read.has(row.id)) }),
  })
  await settle()
  await click(document.querySelector('[data-mail-row-id="middle"]'))
  await settle()
  await settle()
  assert.equal(api.messages.mock.callCount(), 2)
  assert.deepEqual([...read], ["middle"])
  assert.ok(document.querySelector('button[aria-label="上一封"]:enabled'))
  assert.ok(document.querySelector('button[aria-label="下一封"]:enabled'))
  await click(document.querySelector('button[aria-label="本页下一封未读"]'))
  await settle()
  assert.deepEqual([...read], ["middle", "last"])
})

test("next page waits for a search to rebuild its cursor after a star write", async (t) => {
  const first = inboxRow("first")
  const refreshed = inboxRow("refreshed")
  let starred = false
  let refreshSignal
  let finishRefresh
  const refreshGate = new Promise((resolve) => { finishRefresh = resolve })
  t.after(finishRefresh)
  t.mock.method(api, "star", async () => {
    starred = true
    return { ok: true, starred: true }
  })
  await mountMail(t, {
    navigation: { query: "is:unstarred" },
    permissions: ["mail.messages.organize"],
    mailboxes: async () => ({ items: [{ id: "box", userId: "u", address: "me@example.org" }] }),
    messages: async (_folder, _query, cursor, _box, _limit, _filter, signal) => {
      if (cursor === "old-cursor") return { items: [inboxRow("stale-next")] }
      if (cursor === "new-cursor") return { items: [inboxRow("fresh-next")] }
      if (!starred) return { items: [first], nextCursor: "old-cursor" }
      refreshSignal = signal
      await refreshGate
      return { items: [refreshed], nextCursor: "new-cursor" }
    },
  })
  const next = () => document.querySelector('button[aria-label="下一页"]')
  assert.equal(next()?.disabled, false)
  await click(document.querySelector('[data-mail-row-id="first"] [aria-label="添加星标"]'))
  await settle()
  assert.ok(refreshSignal)
  assert.ok(next())
  await click(next())
  assert.equal(refreshSignal.aborted, false)
  assert.equal(next()?.disabled, true)
  assert.deepEqual(api.messages.mock.calls.map(({ arguments: args }) => args[2]), ["", ""])

  await act(async () => finishRefresh())
  await settle()
  assert.ok(document.querySelector('[data-mail-row-id="refreshed"]'))
  assert.equal(next()?.disabled, false)
  await click(next())
  await settle()
  assert.deepEqual(api.messages.mock.calls.map(({ arguments: args }) => args[2]), ["", "", "new-cursor"])
  assert.ok(document.querySelector('[data-mail-row-id="fresh-next"]'))
})

test("a star refresh can replace an in-flight next page without reporting a failure", async (t) => {
  const kept = { ...inboxRow("kept"), isRead: true }
  const target = inboxRow("star-target")
  const latePage = Promise.withResolvers()
  const refresh = Promise.withResolvers()
  t.after(() => {
    latePage.resolve()
    refresh.resolve()
  })
  let staleSignal
  let refreshStarted = false
  let starred = false
  let failNext = true
  t.mock.method(api, "star", async () => {
    starred = true
    return { ok: true, starred: true }
  })
  t.mock.method(api, "message", async () => ({ ...kept, bodyText: "Kept message body" }))
  await mountMail(t, {
    desktop: true,
    navigation: { query: "is:unstarred" },
    permissions: ["mail.messages.organize"],
    mailboxes: async () => ({ items: [{ id: "box", userId: "u", address: "me@example.org" }] }),
    messages: async (_folder, _query, cursor, _box, _limit, _filter, signal) => {
      if (cursor === "old-cursor") {
        staleSignal = signal
        await latePage.promise
        return { items: [inboxRow("stale-next")] }
      }
      if (cursor === "new-cursor") {
        if (failNext) throw new Error("暂时无法读取邮件")
        return { items: [inboxRow("fresh-next")] }
      }
      if (!starred) return { items: [kept, target], nextCursor: "old-cursor" }
      refreshStarted = true
      await refresh.promise
      return { items: [kept], nextCursor: "new-cursor" }
    },
  })
  function PageFailureNotice() {
    const notice = useToasts().find((item) => item.open && item.title === "加载下一页失败")
    return notice ? h("p", null, notice.description) : null
  }
  const pageFailure = () => renderToStaticMarkup(h(PageFailureNotice))
  const row = (id) => document.querySelector('[data-mail-row-id="' + id + '"]')
  const next = () => document.querySelector('button[aria-label="下一页"]')
  const previous = () => document.querySelector('button[aria-label="上一页"]')
  const checkbox = () => row("kept").querySelector('[role="checkbox"]')
  const cursors = () => api.messages.mock.calls.map(({ arguments: args }) => args[2])
  await click(checkbox())
  await click(row("kept"))
  await waitForMailPage(() => document.querySelector("[data-message-meta]"))
  const reader = document.querySelector("[data-message-meta]")
  const assertCurrentPage = () => {
    assert.ok(previous().disabled)
    assert.equal(checkbox().getAttribute("aria-checked"), "true")
    assert.equal(document.querySelector("[data-message-meta]"), reader)
  }
  assert.equal(pageFailure(), "")
  await click(next())
  assert.equal(staleSignal?.aborted, false)
  await click(row(target.id).querySelector('[aria-label="添加星标"]'))
  await waitForMailPage(() => refreshStarted && staleSignal.aborted && next().disabled)
  await settle()
  assert.equal(pageFailure(), "")
  assertCurrentPage()
  await act(async () => latePage.resolve())
  await act(async () => refresh.resolve())
  await waitForMailPage(() => !next().disabled && !row(target.id))
  assertCurrentPage()
  assert.equal(row("stale-next"), null)
  assert.equal(pageFailure(), "")
  assert.deepEqual(cursors(), ["", "old-cursor", ""])

  await click(next())
  await waitForMailPage(() => pageFailure() === "<p>暂时无法读取邮件</p>" && !next().disabled)
  assertCurrentPage()
  failNext = false
  await click(next())
  await waitForMailPage(() => row("fresh-next") && !previous().disabled)
  assert.deepEqual(cursors(), ["", "old-cursor", "", "new-cursor", "new-cursor"])
})

for (const [request, status] of [
  ["pagination", 401],
  ["pagination", 403],
  ["pagination", 404],
  ["refresh", 403],
]) {
  test(`an unread row menu survives auto-read but closes on a ${request} ${status}`, async (t) => {
    const opened = inboxRow("opened-from-menu")
    const remaining = inboxRow("still-unread")
    const refreshed = inboxRow("after-retry")
    let read = false
    let failure
    t.mock.method(api, "message", async () => ({
      ...opened,
      isRead: read,
      bodyText: "Message body",
    }))
    t.mock.method(api, "markRead", async () => {
      read = true
      return { ok: true, read }
    })
    const { client } = await mountMail(t, {
      desktop: true,
      navigation: { query: "is:unread" },
      permissions: ["mail.messages.organize"],
      mailboxes: async () => ({ items: [{ id: "box", userId: "u", address: "me@example.org" }] }),
      messages: async (_folder, _query, cursor) => {
        if (failure && (cursor || request === "refresh")) {
          throw new ApiError(failure, "邮件列表暂时无法读取")
        }
        return { items: read ? [remaining] : [opened, remaining], nextCursor: "older" }
      },
    })
    const row = (id) => document.querySelector('[data-mail-row-id="' + id + '"]')
    const menu = () => document.querySelector('[role="menu"][aria-label="邮件操作"]')
    const next = () => document.querySelector('button[aria-label="下一页"]:enabled')
    const reader = () => document.querySelector("[data-message-meta]")
    const alert = () => document.querySelector('[role="alert"]')
    const cursors = () => api.messages.mock.calls.map(({ arguments: args }) => args[2])
    await act(async () => {
      row(opened.id).dispatchEvent(
        new window.MouseEvent("contextmenu", { bubbles: true, cancelable: true })
      )
    })
    await waitForMailPage(() => !row(opened.id) && row(remaining.id) && reader() && menu() && next())
    assert.match(menu().textContent, /标为未读/)
    assert.equal(api.markRead.mock.callCount(), 1)
    const originalReader = reader()

    if (request === "pagination" && status === 403) {
      failure = 503
      await click(next())
      await waitForMailPage(() => cursors().at(-1) === "older" && next())
      assert.ok(row(remaining.id))
      assert.ok(menu())
      assert.ok(!alert())
    }

    failure = status
    if (request === "pagination") {
      await click(next())
    } else {
      await act(async () => client.invalidateQueries({ queryKey: ["messages"] }))
    }
    await waitForMailPage(alert)
    assert.ok(!row(remaining.id), "cached rows must be hidden")
    assert.ok(!menu(), "the cached reader must no longer supply the row menu")
    assert.match(alert()?.textContent || "", /邮件列表暂时无法读取/)
    assert.ok(reader() === originalReader, "the reader should stay mounted")

    failure = undefined
    api.messages.mock.mockImplementation(async () => ({ items: [refreshed] }))
    await click(button("重试"))
    await waitForMailPage(() => row(refreshed.id))
    assert.ok(!row(remaining.id))
    assert.ok(!alert())
    assert.ok(!menu())
    assert.ok(reader() === originalReader, "the reader should stay mounted")
    assert.equal(api.message.mock.callCount(), 1)
    assert.equal(cursors().at(-1), "")
  })
}

test("direct IMAP stars use the account endpoint without enabling local bulk operations", async (t) => {
  const message = {
    id: "uid",
    mailboxId: "box",
    externalAccountId: "remote",
    folder: "INBOX",
    subject: "Test",
    from: "test@example.org",
    snippet: "",
    receivedAt: "2026-01-02T00:00:00Z",
    isStarred: false,
    isRead: false,
  }
  t.mock.method(api, "externalMailAccounts", async () => ({
    items: [
      {
        id: "remote",
        mailboxId: "box",
        storageMode: "remote",
        syncReadState: false,
        enabled: true,
        name: "IMAP",
      },
    ],
  }))
  t.mock.method(api, "externalFolders", async () => ({ items: [] }))
  t.mock.method(api, "externalMessages", async () => ({ items: [message] }))
  t.mock.method(api, "externalStar", async () => ({ ok: true, starred: true }))
  t.mock.method(api, "star", async () => ({ ok: true, starred: true }))
  await mountMail(t, {
    view: "external",
    navigation: { selectedExternalAccountId: "remote" },
    permissions: ["mail.messages.organize"],
    settings: { externalImapEnabled: true },
    mailboxes: async () => ({ items: [{ id: "box", userId: "u", address: "me@example.org" }] }),
  })
  await settle()
  const row = document.querySelector('[data-mail-row-id="uid"]')
  assert.ok(row)
  assert.equal(row.querySelector('[role="checkbox"]'), null)
  const star = row.querySelector('[aria-label="添加星标"]')
  assert.ok(star)
  await click(star)
  await settle()
  assert.deepEqual(
    api.externalStar.mock.calls.map((call) => call.arguments),
    [["remote", "uid", true]]
  )
  assert.equal(api.star.mock.callCount(), 0)
  assert.ok(row.querySelector('[aria-label="取消星标"]'))
})

test("a starred search rejects rows from another mailbox and can retry the same term", async (t) => {
  const message = {
    id: "message",
    mailboxId: "other",
    folder: "Inbox",
    subject: "Wrong mailbox",
    from: "test@example.org",
    receivedAt: "2026-01-02T00:00:00Z",
    snippet: "",
    isStarred: true,
    isRead: false,
  }
  t.mock.method(api, "starredMessages", async () => ({ items: [{ ...message }] }))
  await mountMail(t, {
    view: "starred",
    navigation: { query: "mailbox" },
    mailboxes: async () => ({ items: [{ id: "box", userId: "u", address: "me@example.org" }] }),
  })
  await settle()
  assert.ok(!document.querySelector("[data-mail-row-id]"))
  assert.ok(document.querySelector('[role="alert"]'))
  message.mailboxId = "box"
  await click(button("重试"))
  await settle()
  assert.ok(document.querySelector('[data-mail-row-id="message"]'))
  assert.deepEqual(
    api.starredMessages.mock.calls.map((call) => call.arguments.slice(0, 3)),
    [
      ["mailbox", "", "box"],
      ["mailbox", "", "box"],
    ]
  )
})

test("a mailbox lookup failure offers retry before showing the no-mailbox state", async (t) => {
  let failed = true
  await mountMail(t, {
    mailboxes: async () => {
      if (failed) throw new Error("mailbox lookup failed")
      return { items: [] }
    },
  })
  assert.ok(!document.body.textContent.includes("还没有可用邮箱"))
  assert.ok(document.querySelector('[role="alert"]'))
  failed = false
  await click(button("重试"))
  await settle()
  assert.equal(api.myMailboxes.mock.callCount(), 2)
  assert.ok(document.body.textContent.includes("还没有可用邮箱"))
})

for (const desktop of [true, false]) {
  test(
    "folder and label creation use accessible sidebar controls on " +
      (desktop ? "desktop" : "mobile"),
    async (t) => {
      const folder = { id: "projects", name: "Projects", role: "", unreadCount: 0, totalCount: 0 }
      t.mock.method(api, "createFolder", async ({ name }) => {
        if (name === "拒绝创建") throw new Error("Folder creation rejected")
        return { id: "created-folder", name }
      })
      const rename = t.mock.method(api, "renameFolder", async (id, name) => ({ id, name }))
      t.mock.method(api, "createLabel", async ({ mailboxId, name }) => ({
        id: "created-label",
        mailboxId,
        name,
      }))
      await mountMail(t, {
        desktop,
        permissions: ["mail.messages.organize", "mail.labels.manage"],
        mailboxes: async () => ({ items: [{ id: "box", userId: "u", address: "me@example.org" }] }),
        folders: async () => ({ items: [folder] }),
      })
      if (!desktop) await click(document.querySelector('[aria-label="打开导航"]'))
      const folderTitle = button("文件夹")
      const folderMenu = () => document.querySelector('[role="menu"][aria-label="文件夹操作"]')
      const menuLabels = () =>
        [...folderMenu().querySelectorAll('[role="menuitem"]')].map((el) => el.textContent)
      const key = (node, name, shiftKey = false) =>
        act(async () =>
          node.dispatchEvent(
            new window.KeyboardEvent("keydown", {
              key: name,
              shiftKey,
              bubbles: true,
              cancelable: true,
            })
          )
        )
      if (desktop) {
        const rightClick = (node) =>
          act(async () =>
            node.dispatchEvent(
              new window.MouseEvent("contextmenu", { bubbles: true, cancelable: true })
            )
          )
        await rightClick(folderTitle)
        await waitForMailPage(folderMenu)
        assert.deepEqual(menuLabels(), ["新建"])
        await click(folderMenu().querySelector('[role="menuitem"]'))
        assert.equal(document.querySelector('[role="dialog"] form label').textContent, "文件夹名称")
        await click(button("取消"))
        await waitForMailPage(() => !document.querySelector('[role="dialog"] form'))

        const row = document.querySelector('[data-touch-folder="projects"] button')
        await rightClick(row)
        await waitForMailPage(folderMenu)
        assert.deepEqual(menuLabels(), ["打开", "刷新", "重命名", "新建", "删除"])
        await key(document.activeElement, "Escape")
        await act(async () => row.focus())
        await key(row, "F10", true)
        await waitForMailPage(folderMenu)
        assert.equal(document.activeElement.textContent, "打开")
        await key(document.activeElement, "Escape")
        assert.equal(document.activeElement, row)
        await key(row, "ContextMenu")
        await waitForMailPage(folderMenu)
        await click(
          [...folderMenu().querySelectorAll('[role="menuitem"]')].find(
            (item) => item.textContent === "重命名"
          )
        )
        const field = document.querySelector('[role="dialog"] form input')
        assert.equal(field.value, "Projects")
        await input(field, " Renamed project ")
        await click(button("保存"))
        await waitForMailPage(() => !document.querySelector('[role="dialog"] form'))
        assert.deepEqual(rename.mock.calls.map((call) => call.arguments), [
          ["projects", "Renamed project", "box"],
        ])
      } else {
        const touch = (type, touches) =>
          act(async () => {
            const event = new window.Event(type, { bubbles: true, cancelable: true })
            Object.defineProperty(event, "touches", { value: touches })
            folderTitle.dispatchEvent(event)
          })
        await touch("touchstart", [{ clientX: 40, clientY: 90 }])
        await act(async () => new Promise((resolve) => window.setTimeout(resolve, 470)))
        await touch("touchend", [])
        await waitForMailPage(folderMenu)
        assert.deepEqual(menuLabels(), ["新建"])
        await key(document.activeElement, "Escape")
        await waitForMailPage(() => !folderMenu())
      }
      for (const [label, name, create] of [
        ["新建标签", "新标签", api.createLabel],
        ["新建文件夹", "新项目", api.createFolder],
      ]) {
        const trigger = document.querySelector('[aria-label="' + label + '"]')
        assert.ok(trigger)
        await act(async () => trigger.focus())
        await click(trigger)
        const field = document.querySelector('[role="dialog"] form input')
        assert.ok(field)
        assert.equal(document.activeElement, field)
        await input(field, " " + name + " ")
        await click(button("创建"))
        await waitForMailPage(() => !document.querySelector('[role="dialog"] form'))
        assert.deepEqual(
          create.mock.calls.map(({ arguments: args }) => args),
          [[{ mailboxId: "box", name }]]
        )
      }
      // Creating a folder opens it and closes the mobile navigation sheet.
      if (!desktop) await click(document.querySelector('[aria-label="打开导航"]'))
      await click(document.querySelector('[aria-label="新建文件夹"]'))
      const field = document.querySelector('[role="dialog"] form input')
      await input(field, "拒绝创建")
      await click(button("创建"))
      await settle()
      assert.equal(document.querySelector('[role="dialog"] form input'), field)
      assert.equal(field.value, "拒绝创建")
      assert.equal(button("创建").disabled, false)
      assert.deepEqual(api.createFolder.mock.calls.at(-1).arguments, [
        { mailboxId: "box", name: "拒绝创建" },
      ])
    }
  )
}

for (const view of ["scheduled", "sendQueue"]) {
  test(view + " keeps the reader and cached data when selecting A, B, A", async (t) => {
    const scheduled = view === "scheduled"
    const items = ["a", "b"].map((id) => ({
      id,
      mailboxId: "box",
      subject: "Task " + id,
      status: scheduled ? "pending" : "queued",
      source: "webmail",
      snippet: "Preview " + id,
      recipients: [id + "@example.test"],
      to: [id + "@example.test"],
      createdAt: "2026-01-01T00:00:00Z",
      sendAt: "2026-01-02T00:00:00Z",
    }))
    const detailRequest = t.mock.method(api, "message", async () => assert.fail("message detail"))
    const auditRequest = t.mock.method(api, "sendQueueAudit", async () => assert.fail("timeline"))
    await mountMail(t, {
      view,
      desktop: true,
      permissions: ["mail.messages.send", "mail.messages.schedule"],
      mailboxes: async () => ({
        items: [{ id: "box", userId: "u", address: "me@example.org" }],
      }),
      [scheduled ? "scheduledSends" : "sendQueue"]: async () => ({ items, total: items.length }),
    })
    const row = (id) => document.querySelector('[data-mail-row-id="' + id + '"]')
    await waitForMailPage(() => row("a"))
    const list = document.querySelector("[data-mail-list]")
    const requests = api[scheduled ? "scheduledSends" : "sendQueue"].mock.callCount()
    const reader = document.querySelector("[data-mail-reader]")
    assert.ok(reader)
    const selector = '[data-mail-skeleton], .skeleton-shimmer, .route-loading, #bm-startup'
    let flashed = false
    const observer = new window.MutationObserver((entries) => {
      for (const entry of entries) {
        for (const node of entry.addedNodes) {
          if (node.matches?.(selector) || node.querySelector?.(selector)) flashed = true
        }
      }
    })
    observer.observe(document.getElementById("root"), { childList: true, subtree: true })
    t.after(() => observer.disconnect())
    let body
    for (const id of ["a", "b", "a"]) {
      await click(row(id))
      assert.equal(document.querySelector("[data-mail-reader]"), reader)
      assert.equal(document.querySelector("[data-mail-list]"), list)
      assert.equal(reader.querySelector("h2")?.textContent, "Task " + id)
      assert.ok(reader.textContent.includes(id + "@example.test"))
      const viewport = reader.querySelector("[data-radix-scroll-area-viewport]")
      assert.ok(viewport)
      body ??= viewport
      assert.equal(viewport, body)
      assert.equal(reader.querySelector(selector), null)
    }
    assert.equal(flashed, false)
    assert.equal(api[scheduled ? "scheduledSends" : "sendQueue"].mock.callCount(), requests)
    assert.equal(detailRequest.mock.callCount(), 0)
    assert.equal(auditRequest.mock.callCount(), 0)
    assert.ok(button(scheduled ? "取消发送" : "取消任务"))
    assert.ok(reader.textContent.includes(scheduled ? "计划发送时间" : "投递次数"))
  })

  for (const desktop of [false, true]) {
    test(
      view +
        " shares page selection, range selection and search on " +
        (desktop ? "desktop" : "mobile"),
      async (t) => {
        const scheduled = view === "scheduled"
        const items = [scheduled ? "pending" : "queued", "sending", "failed"].map((status, i) => ({
          id: "task" + i,
          mailboxId: "box",
          subject: "invoice " + i,
          status,
          source: "webmail",
          recipients: [],
          to: [],
          createdAt: "2026-01-01T00:00:00Z",
          sendAt: "2026-01-02T00:00:00Z",
        }))
        await mountMail(t, {
          view,
          desktop,
          permissions: ["mail.messages.send", "mail.messages.schedule"],
          mailboxes: async () => ({
            items: [{ id: "box", userId: "u", address: "me@example.org" }],
          }),
          [scheduled ? "scheduledSends" : "sendQueue"]: async () => ({
            items,
            total: items.length,
          }),
        })
        const row = (i) => document.querySelector('[data-mail-row-id="task' + i + '"]')
        await waitForMailPage(() => row(0))
        const key = async (el, key, shiftKey = false) =>
          act(async () => {
            el.focus()
            el.dispatchEvent(
              new window.KeyboardEvent("keydown", {
                key,
                shiftKey,
                bubbles: true,
                cancelable: true,
              })
            )
          })
        const choose = async (label) => {
          await key(document.querySelector('[aria-label="按条件选择本页任务"]'), "Enter")
          await click(
            [...document.querySelectorAll('[role="menuitem"]')].find((item) =>
              item.textContent.startsWith(label)
            )
          )
          await settle()
        }
        const state = () =>
          document.querySelector('[aria-label="选择当前页任务"]').getAttribute("aria-checked")
        const picks = () =>
          items.map(
            (_, i) =>
              row(i).querySelector('[role="checkbox"]').getAttribute("aria-checked") === "true"
          )
        await choose("可取消的任务")
        assert.equal(state(), "mixed")
        assert.deepEqual(picks(), [true, false, true])
        await choose("反选")
        assert.deepEqual(picks(), [false, true, false])
        if (!scheduled) {
          await choose("可重试的任务")
          assert.deepEqual(picks(), [false, false, true])
        }
        await choose("取消选择")
        assert.equal(state(), "false")
        await key(row(0), "x")
        await key(row(2), "X", true)
        assert.equal(state(), "true")
        await choose("取消选择")
        const field = document.querySelector("[data-mail-search]")
        await key(field, "ArrowDown")
        assert.equal(document.activeElement, row(0))
        await input(field, "invoice")
        await click(document.querySelector('[aria-label="清除搜索"]'))
        assert.equal(field.value, "")
        assert.equal(document.activeElement, field)
      }
    )
  }
  test("foreground refresh skips disabled " + view + " queries", async (t) => {
    await mountMail(t, {
      view,
      mailboxes: async () => ({
        items: [{ id: "box", access: "read", address: "test@example.org" }],
      }),
    })
    await act(async () => {
      document.dispatchEvent(new Event("visibilitychange"))
    })
    assert.equal(api.scheduledSends.mock.callCount(), 0)
    assert.equal(api.sendQueue.mock.callCount(), 0)
  })
}

function queueTask(id, status = "delivered") {
  return {
    id,
    mailboxId: "box",
    status,
    subject: id,
    source: "webmail",
    recipients: ["to@example.org"],
    createdAt: "2026-01-01T00:00:00Z",
  }
}

test("the send queue follows a next cursor without displaying an invented total", async (t) => {
  const cursors = []
  await mountMail(t, {
    view: "sendQueue",
    mailboxes: async () => ({ items: [{ id: "box", userId: "u", address: "me@example.org" }] }),
    sendQueue: async ({ cursor }) => {
      cursors.push(cursor)
      return cursor
        ? { items: [queueTask("second")], activeCount: 0 }
        : { items: [queueTask("first")], nextCursor: "older", activeCount: 0 }
    },
  })
  const row = (id) => document.querySelector('[data-mail-row-id="' + id + '"]')
  const next = () => document.querySelector('[aria-label="下一页"]')
  const previous = () => document.querySelector('[aria-label="上一页"]')
  await waitForMailPage(() => row("first") && next())
  assert.equal(next().disabled, false)
  assert.match(document.body.textContent, /第 1 页/)
  assert.doesNotMatch(document.body.textContent, /1–1 \/ 1/)
  await click(next())
  await waitForMailPage(() => row("second"))
  assert.match(document.body.textContent, /第 2 页/)
  assert.equal(next().disabled, true)
  assert.equal(previous().disabled, false)
  await click(previous())
  await waitForMailPage(() => row("first"))
  assert.deepEqual(cursors, ["", "older"])
})

test("an empty filtered send queue can still clear history for the whole mailbox", async (t) => {
  const requests = []
  const writes = []
  let cleared = false
  t.mock.method(globalThis, "fetch", async (url, init) => {
    writes.push([String(url), init.method])
    cleared = true
    return Response.json({ ok: true, canceled: 0, cleared: 1, sending: 0 })
  })
  await mountMail(t, {
    view: "sendQueue",
    permissions: ["mail.messages.send"],
    mailboxes: async () => ({ items: [{ id: "box", userId: "u", address: "me@example.org" }] }),
    sendQueue: async ({ status }) => {
      requests.push(status)
      const items = !cleared && status === "all" ? [queueTask("sent-history")] : []
      return { items, total: items.length, activeCount: 0 }
    },
  })
  const clear = () => document.querySelector('button[aria-label="清空发送队列"]')
  const row = () => document.querySelector('[data-mail-row-id="sent-history"]')
  await waitForMailPage(row)
  assert.equal(clear().disabled, false)
  const searchField = document.querySelector('input[aria-label="搜索主题、收件人..."]')
  const filter = searchField.parentElement.parentElement.querySelector('[aria-haspopup="menu"]')
  await act(async () =>
    filter.dispatchEvent(new window.KeyboardEvent("keydown", { key: "Enter", bubbles: true }))
  )
  await click(
    [...document.querySelectorAll('[role="menuitem"]')].find((el) => el.textContent === "排队中")
  )
  await waitForMailPage(() => document.body.textContent.includes("当前筛选没有匹配的发送任务"))
  assert.equal(clear().disabled, false)
  await click(clear())
  const confirm = document.querySelector('[role="dialog"]')
  assert.match(confirm.textContent, /me@example\.org/)
  assert.match(confirm.textContent, /已发送和已取消的历史记录/)
  assert.deepEqual(writes, [])
  await click(
    [...confirm.querySelectorAll("button")].find((el) => el.textContent === "清空发送队列")
  )
  await waitForMailPage(() => requests.length === 3)
  assert.deepEqual(writes, [["/api/mail/send-queue/clear?mailboxId=box", "POST"]])
  assert.deepEqual(requests, ["all", "queued", "queued"])
  await click(document.querySelector('button[aria-label="重置筛选"]'))
  await waitForMailPage(() => document.body.textContent.includes("发送队列为空"))
  assert.equal(clear().disabled, true)
})

test("typing a queue search locks old task actions until the new results arrive", async (t) => {
  const requests = []
  await mountMail(t, {
    view: "sendQueue",
    permissions: ["mail.messages.send"],
    mailboxes: async () => ({ items: [{ id: "box", userId: "u", address: "me@example.org" }] }),
    sendQueue: async ({ q }) => {
      requests.push(q)
      return {
        items: [
          {
            id: "task",
            mailboxId: "box",
            status: "failed",
            subject: "invoice",
            source: "webmail",
            recipients: ["to@example.org"],
            createdAt: "2026-01-01T00:00:00Z",
          },
        ],
        total: 1,
        activeCount: 1,
      }
    },
  })
  await settle()
  const selectAll = () => document.querySelector('[aria-label="选择当前页任务"]')
  const task = () => document.querySelector('[data-mail-row-id="task"]')
  assert.ok(task())
  await click(selectAll())
  assert.ok(button("批量操作"))
  await input(document.querySelector('input[aria-label="搜索主题、收件人..."]'), "invoice")
  assert.equal(Boolean(button("批量操作")), false)
  assert.equal(Boolean(task()), false)
  assert.equal(Boolean(selectAll()), false)
  assert.equal(Boolean(document.querySelector('[aria-label="清空发送队列"]:enabled')), false)
  await act(async () => {
    document.dispatchEvent(new Event("visibilitychange"))
  })
  await act(async () => new Promise((resolve) => setTimeout(resolve, 330)))
  await settle()
  assert.deepEqual(requests, ["", "invoice"])
  assert.ok(task())
  assert.equal(selectAll().getAttribute("aria-checked"), "false")
})

for (const mode of ["inbox", "local", "remote", "long"]) {
  test("sender shortcut scopes the search to From only when supported: " + mode, async (t) => {
    const external = mode === "local" || mode === "remote"
    const literal = mode === "remote" || mode === "long"
    const address = mode === "long" ? "a".repeat(244) + "@example.org" : "a+b@example.org"
    const message = {
      ...inboxRow("source"),
      ...(external ? { externalAccountId: "account", folder: "INBOX" } : {}),
      from: '"Alias <other@example.org>" <' + address + ">",
      replyTo: "reply@example.org",
      subject: address,
      isRead: true,
      bodyText: "Mail body",
    }
    const messages = async () => ({ items: [message] })
    if (external) {
      t.mock.method(api, "externalMailAccounts", async () => ({
        items: [
          { id: "account", mailboxId: "box", storageMode: mode, enabled: true, name: "IMAP" },
        ],
      }))
      t.mock.method(api, "externalFolders", async () => ({ items: [] }))
      t.mock.method(api, "externalMessages", messages)
    }
    t.mock.method(api, external ? "externalMessage" : "message", async () => message)
    await mountMail(t, {
      view: external ? "external" : "folder",
      navigation: { query: "old", ...(external ? { selectedExternalAccountId: "account" } : {}) },
      settings: { externalImapEnabled: true },
      mailboxes: async () => ({ items: [{ id: "box", userId: "u", address: "me@example.org" }] }),
      messages,
    })
    await settle()
    await click(document.querySelector('[data-mail-row-id="source"]'))
    await settle()
    await click(document.querySelector('[aria-label="搜索发件人地址"]'))
    await settle()
    const expected = literal ? address : "from:" + address
    const request = external ? api.externalMessages : api.messages
    assert.deepEqual(
      request.mock.calls.at(-1).arguments.slice(0, 4),
      external ? ["account", "INBOX", "", expected] : ["Inbox", expected, "", "box"]
    )
    assert.equal(document.querySelector("[data-mail-search]").value, expected)
    assert.equal(document.querySelector("[data-message-meta]"), null)
    const hits = [...document.querySelectorAll("[data-mail-row-id] mark")].map(
      (node) => node.textContent
    )
    assert.deepEqual(hits, literal ? [address, address] : [address])
  })
}

test("queue results from another mailbox cannot drive retry, cancellation or audit", async (t) => {
  let mailboxId = "other"
  const item = {
    id: "task",
    status: "failed",
    subject: "invoice",
    source: "webmail",
    recipients: [],
    createdAt: "2026-01-01T00:00:00Z",
  }
  await mountMail(t, {
    view: "sendQueue",
    permissions: ["mail.messages.send"],
    mailboxes: async () => ({ items: [{ id: "box", userId: "u", address: "me@example.org" }] }),
    sendQueue: async () => ({ items: [{ ...item, mailboxId }] }),
  })
  await settle()
  assert.equal(Boolean(document.querySelector('[data-mail-row-id="task"]')), false)
  assert.ok(document.querySelector('[role="alert"]'))
  mailboxId = "box"
  await click(button("重试"))
  await settle()
  assert.ok(document.querySelector('[data-mail-row-id="task"]'))
})

test("external search waits for a verified account and hides cached mail on lookup failure", async (t) => {
  const account = {
    id: "remote",
    mailboxId: "box",
    storageMode: "local",
    enabled: true,
    name: "IMAP",
  }
  const row = {
    ...inboxRow("external"),
    externalAccountId: account.id,
    isRead: true,
    bodyText: "invoice",
  }
  let lookup = "failed"
  t.mock.method(api, "externalMailAccounts", async () => {
    if (lookup === "failed") throw new Error("account lookup failed")
    if (lookup === "duplicate") return { items: [account, { ...account, mailboxId: "other" }] }
    return { items: [account] }
  })
  t.mock.method(api, "externalFolders", async () => ({ items: [] }))
  t.mock.method(api, "externalMessages", async () => ({ items: [row] }))
  t.mock.method(api, "externalMessage", async () => row)
  const { client } = await mountMail(t, {
    view: "external",
    navigation: { selectedExternalAccountId: account.id, query: "invoice" },
    settings: { externalImapEnabled: true },
    mailboxes: async () => ({ items: [{ id: "box", userId: "u", address: "me@example.org" }] }),
  })
  const currentRow = () => document.querySelector('[data-mail-row-id="external"]')
  for (const next of ["duplicate", "valid"]) {
    await settle()
    assert.equal(api.externalMessages.mock.callCount(), 0)
    assert.equal(api.externalFolders.mock.callCount(), 0)
    assert.ok(!currentRow())
    assert.ok(document.querySelector('[role="alert"]'))
    lookup = next
    await click(button("重试"))
  }
  await settle()
  await settle()
  assert.ok(currentRow())
  assert.deepEqual(api.externalMessages.mock.calls[0].arguments.slice(0, 4), [
    "remote",
    "INBOX",
    "",
    "invoice",
  ])
  await click(currentRow())
  await settle()
  assert.ok(document.querySelector("[data-message-meta]"))
  lookup = "failed"
  await act(async () => client.invalidateQueries({ queryKey: ["mail-external-accounts"] }))
  await settle()
  assert.ok(!currentRow())
  assert.ok(!document.querySelector("[data-message-meta]"))
  assert.ok(document.querySelector('[aria-label="打开导航"]'))
  assert.ok(document.querySelector('[role="alert"]'))
  lookup = "valid"
  await click(button("重试"))
  await settle()
  assert.ok(document.querySelector("[data-message-meta]"))
  await click(document.querySelector("[data-reader-back]"))
  await settle()
  assert.ok(currentRow())
})

test("all-mailbox search excludes shared mail from list actions and the auto-read path", async (t) => {
  const owner = {
    id: "box",
    userId: "u",
    address: "me@example.org",
    access: "owner",
    status: "active",
  }
  const shared = {
    ...owner,
    id: "shared",
    access: "read",
    userId: "other",
    address: "shared@example.org",
  }
  const row = { ...inboxRow("aggregate"), isRead: true }
  let mailboxId = "shared"
  t.mock.method(api, "allFolders", async () => ({ items: [] }))
  t.mock.method(api, "allLabels", async () => ({ items: [] }))
  t.mock.method(api, "allMessages", async () => ({ items: [{ ...row, mailboxId }] }))
  t.mock.method(api, "message", async () => ({
    ...row,
    mailboxId: "shared",
    isRead: false,
    bodyText: "Shared",
  }))
  t.mock.method(api, "markRead", async () => ({ ok: true, read: true }))
  await mountMail(t, {
    navigation: { mailboxId: "__all_mailboxes__", query: "invoice" },
    permissions: ["mail.messages.organize"],
    mailboxes: async () => ({ items: [owner, shared] }),
  })
  await settle()
  const currentRow = () => document.querySelector('[data-mail-row-id="aggregate"]')
  assert.ok(!currentRow())
  assert.ok(document.querySelector('[role="alert"]'))
  mailboxId = "box"
  await click(button("重试"))
  await settle()
  assert.ok(currentRow())
  await click(currentRow())
  await settle()
  assert.equal(api.markRead.mock.callCount(), 0)
  assert.ok(!document.querySelector("[data-message-meta]"))
  assert.ok(document.querySelector('[role="alert"]'))
})

for (const view of ["folder", "label"]) {
  test(
    "restricted share retries a failed " + view + " lookup before exposing results",
    async (t) => {
      let failed = true
      const lookup = async () => {
        if (failed) throw new Error("lookup failed")
        return { items: [{ id: "target", name: view === "folder" ? "Inbox" : "Team", color: "" }] }
      }
      const message = { ...inboxRow("shared"), isRead: true }
      const messages = async () => ({ items: [message] })
      t.mock.method(api, "labelMessages", messages)
      t.mock.method(api, "message", async () => ({ ...message, bodyText: "shared text" }))
      const { client } = await mountMail(t, {
        view,
        navigation: { selectedLabelId: "target", query: "invoice" },
        mailboxes: async () => ({
          items: [
            { id: "box", address: "shared@example.org", access: "read", shareScope: "custom" },
          ],
        }),
        [view + "s"]: lookup,
        messages,
      })
      const row = () => document.querySelector('[data-mail-row-id="shared"]')
      const request = view === "label" ? api.labelMessages : api.messages
      assert.equal(request.mock.callCount(), 0)
      assert.ok(document.querySelector('[role="alert"]'))
      failed = false
      await click(button("重试"))
      await settle()
      await settle()
      assert.equal(request.mock.calls[0].arguments[1], "invoice")
      await click(row())
      await settle()
      assert.ok(document.querySelector("[data-message-meta]"))
      failed = true
      await act(async () => client.invalidateQueries({ queryKey: [view + "s", "box"] }))
      await settle()
      assert.ok(!document.querySelector("[data-message-meta]"))
      assert.ok(document.querySelector('[role="alert"]'))
    }
  )
}

for (const change of ["removed", "disabled"]) {
  test("an external reader never sends its UID to local mail when IMAP is " + change, async (t) => {
    const account = { id: "imap", mailboxId: "box", storageMode: "remote", enabled: true }
    const row = { ...inboxRow("uid"), externalAccountId: account.id, isRead: true }
    t.mock.method(api, "externalMailAccounts", async () => ({ items: [account] }))
    t.mock.method(api, "externalFolders", async () => ({ items: [] }))
    t.mock.method(api, "externalMessages", async () => ({ items: [row] }))
    t.mock.method(api, "externalMessage", async () => ({ ...row, bodyText: "Remote text" }))
    t.mock.method(api, "message", async () => inboxRow("uid"))
    const { client } = await mountMail(t, {
      view: "external",
      navigation: { selectedExternalAccountId: account.id },
      settings: { externalImapEnabled: true },
      mailboxes: async () => ({ items: [{ id: "box", userId: "u", address: "me@example.org" }] }),
      messages: async () => ({ items: [inboxRow("local")] }),
    })
    await settle()
    await click(document.querySelector('[data-mail-row-id="uid"]'))
    await settle()
    assert.ok(document.querySelector("[data-message-meta]"))
    await act(async () => {
      if (change === "removed") client.setQueryData(["mail-external-accounts"], { items: [] })
      else client.setQueryData(["public-settings"], { externalImapEnabled: false })
    })
    await settle()
    await settle()
    assert.equal(api.message.mock.callCount(), 0)
    assert.ok(!document.querySelector("[data-message-meta]"))
    assert.ok(document.querySelector('[data-mail-row-id="local"]'))
  })
}

async function mountRemoteReader(t, path, unread = false) {
  const account = {
    id: "imap",
    mailboxId: "box",
    storageMode: "remote",
    enabled: true,
    host: "first.example.org",
    syncReadState: true,
    name: "First",
  }
  let current = account
  const message = () => ({
    ...inboxRow("same-uid"),
    externalAccountId: account.id,
    subject: current.host,
    isRead: !unread,
  })
  t.mock.method(api, "externalMailAccounts", async () => ({ items: [current] }))
  t.mock.method(api, "externalFolders", async () => ({ items: [] }))
  t.mock.method(api, "externalMessages", async () => ({ items: [message()] }))
  t.mock.method(api, "externalMessage", async () => ({ ...message(), bodyText: current.host }))
  const { client } = await mountMail(t, {
    path,
    view: path ? "folder" : "external",
    navigation: { selectedExternalAccountId: account.id, query: "example" },
    permissions: ["mail.messages.organize"],
    settings: { externalImapEnabled: true },
    mailboxes: async () => ({ items: [{ id: "box", userId: "u", address: "me@example.org" }] }),
  })
  await settle()
  return {
    row: () => document.querySelector('[data-mail-row-id="same-uid"]'),
    async update(change) {
      current = { ...current, ...change }
      await act(async () => client.invalidateQueries({ queryKey: ["mail-external-accounts"] }))
      await settle()
      await settle()
    },
  }
}

test("an IMAP deep link binds the reader to the verified connection", async (t) => {
  const { update } = await mountRemoteReader(
    t,
    "/?mailboxId=box&externalAccountId=imap&messageId=same-uid"
  )
  await settle()
  assert.ok(document.querySelector("[data-message-meta]"))
  assert.equal(api.externalMessage.mock.callCount(), 1)
  await update({ storageMode: "local" })
  assert.ok(!document.querySelector("[data-message-meta]"))
  assert.equal(api.externalMessage.mock.callCount(), 1)
})

test("replacing the IMAP connection retires the old reader even when the UID is reused", async (t) => {
  const { row, update } = await mountRemoteReader(t)
  await click(row())
  await settle()
  assert.ok(document.querySelector("[data-message-meta]"))
  await update({ name: "Renamed", lastStatus: "ok" })
  assert.ok(document.querySelector("[data-message-meta]"))
  assert.equal(api.externalMessages.mock.callCount(), 1)
  await update({ host: "second.example.org" })
  assert.ok(!document.querySelector("[data-message-meta]"))
  assert.equal(api.externalMessage.mock.callCount(), 1)
  assert.equal(api.externalFolders.mock.callCount(), 2)
  assert.equal(api.externalMessages.mock.callCount(), 2)
  assert.match(row().textContent, /second.example.org/)
  await click(row())
  await settle()
  assert.equal(api.externalMessage.mock.callCount(), 2)
  assert.ok(document.querySelector("[data-message-meta]"))
  assert.doesNotMatch(document.body.textContent, /first.example.org/)
})

for (const queued of [false, true]) {
  test("a replaced IMAP connection ignores old star writes, queued=" + queued, async (t) => {
    const { promise, resolve } = Promise.withResolvers()
    t.mock.method(api, "externalStar", async (_account, _id, starred) => {
      await promise
      return { ok: true, starred }
    })
    const { row, update } = await mountRemoteReader(t)
    const star = () => row().querySelector('[aria-label="添加星标"]')
    try {
      await click(star())
      await settle()
      assert.ok(!star())
      if (queued) {
        await click(row().querySelector('[aria-label="取消星标"]'))
        await settle()
        assert.ok(star())
      }
      assert.equal(api.externalStar.mock.callCount(), 1)
      await update({ host: "second.example.org" })
      assert.ok(star())
      resolve()
      await settle()
      await settle()
      assert.equal(api.externalStar.mock.callCount(), 1)
      assert.ok(star())
      await click(star())
      await settle()
      assert.deepEqual(api.externalStar.mock.calls[1].arguments, ["imap", "same-uid", true])
      assert.ok(!star())
    } finally {
      resolve()
    }
  })
}

test("a late auto-read receipt cannot mark the replacement account's matching UID as read", async (t) => {
  const { promise, resolve } = Promise.withResolvers()
  t.mock.method(api, "markExternalRead", async () => {
    await promise
    return { ok: true, read: true }
  })
  const { row, update } = await mountRemoteReader(t, undefined, true)
  try {
    await click(row())
    await settle()
    assert.equal(api.markExternalRead.mock.callCount(), 1)
    await update({ host: "second.example.org" })
    const folderReads = api.externalFolders.mock.callCount()
    resolve()
    await settle()
    assert.equal(api.externalFolders.mock.callCount(), folderReads)
    await click(row())
    await settle()
    assert.equal(api.markExternalRead.mock.callCount(), 2)
    assert.equal(api.externalFolders.mock.callCount(), folderReads + 1)
  } finally {
    resolve()
  }
})

for (const switchAccount of [false, true]) {
  test(
    "flag writes follow the session across remounts, switchAccount=" + switchAccount,
    async (t) => {
      const { startAuthSession } = await import("@/lib/auth-session")
      const { promise, resolve } = Promise.withResolvers()
      const writes = []
      t.mock.method(api, "star", async (_id, starred) => {
        writes.push(starred)
        if (writes.length === 1) await promise
        return { ok: true, starred }
      })
      const { client, remount } = await mountMail(t, {
        permissions: ["mail.messages.organize"],
        mailboxes: async () => ({ items: [{ id: "box", userId: "u", address: "me@example.org" }] }),
        messages: async () => ({ items: [inboxRow("shared-id")] }),
      })
      const row = () => document.querySelector('[data-mail-row-id="shared-id"]')
      const add = () => row().querySelector('[aria-label="添加星标"]')
      const remove = () => row().querySelector('[aria-label="取消星标"]')
      try {
        await click(add())
        await settle()
        if (!switchAccount) await remount()
        await click(remove())
        await settle()
        assert.ok(add())
        assert.deepEqual(writes, [true])
        if (switchAccount) {
          await act(async () => startAuthSession(client))
          await remount()
        }
        resolve()
        await settle()
        await settle()
        assert.deepEqual(writes, switchAccount ? [true] : [true, false])
        assert.ok(add())
        await click(add())
        await settle()
        assert.ok(remove())
        assert.equal(writes.at(-1), true)
      } finally {
        resolve()
      }
    }
  )
}

test("a temporary IMAP lookup failure cannot repeat a failed auto-read in the same reader", async (t) => {
  t.mock.method(api, "markExternalRead", async () => {
    throw new Error("unavailable")
  })
  const { row, update } = await mountRemoteReader(t, undefined, true)
  await click(row())
  await settle()
  assert.equal(api.markExternalRead.mock.callCount(), 1)
  assert.ok(document.querySelector("[data-message-meta]"))
  await update({ enabled: false })
  assert.ok(!document.querySelector("[data-message-meta]"))
  await update({ enabled: true })
  assert.ok(document.querySelector("[data-message-meta]"))
  assert.equal(api.markExternalRead.mock.callCount(), 1)
  await click(document.querySelector("[data-reader-back]"))
  await settle()
  await click(row())
  await settle()
  assert.equal(api.markExternalRead.mock.callCount(), 2)
})

async function submitBulkAction(row, label) {
  await click(row.querySelector('[role="checkbox"]'))
  const menu = button("批量操作")
  await act(async () => {
    menu.focus()
    menu.dispatchEvent(
      new window.KeyboardEvent("keydown", { key: "Enter", bubbles: true, cancelable: true })
    )
  })
  await click(
    [...document.querySelectorAll('[role="menuitem"]')].find((item) => item.textContent === label)
  )
}

test("a partial bulk receipt clears completed selections and preserves new picks on the same page", async (t) => {
  const rows = ["updated", "failed", "missing", "new"].map(inboxRow)
  let finishBulk
  const bulkGate = new Promise((resolve) => { finishBulk = resolve })
  t.after(finishBulk)
  let committed = false
  t.mock.method(api, "bulkMessageAction", async (ids, operation) => {
    assert.deepEqual(ids, ["updated", "failed", "missing"])
    assert.equal(operation, "star")
    await bulkGate
    committed = true
    return { ok: false, updated: 1, missing: ["missing"], failed: ["failed"] }
  })
  await mountMail(t, {
    permissions: ["mail.messages.organize"],
    mailboxes: async () => ({ items: [{ id: "box", userId: "u", address: "me@example.org" }] }),
    messages: async () => ({
      items: rows
        .filter((row) => !committed || row.id !== "missing")
        .map((row) => ({ ...row, isStarred: committed && row.id === "updated" })),
    }),
  })
  const row = (id) => document.querySelector(`[data-mail-row-id="${id}"]`)
  const checkbox = (id) => row(id).querySelector('[role="checkbox"]')
  const checked = (id) => checkbox(id).getAttribute("aria-checked")
  await click(checkbox("updated"))
  await click(checkbox("failed"))
  await submitBulkAction(row("missing"), "添加星标")
  assert.equal(api.bulkMessageAction.mock.callCount(), 1)
  await click(checkbox("new"))
  assert.equal(checked("new"), "true")
  assert.equal(checked("updated"), "true")

  await act(async () => finishBulk())
  await waitForMailPage(() => row("missing") === null && button("批量操作")?.disabled === false)
  assert.equal(api.messages.mock.callCount(), 2)
  assert.equal(checked("new"), "true")
  assert.equal(checked("failed"), "true")
  assert.equal(checked("updated"), "false")
})

for (const [action, label, missing] of [
  ["read", "标为已读", false],
  ["star", "添加星标", false],
  ["star", "添加星标", true],
]) {
  test("bulk " + action + " refreshes relevant sidebar counts, missing=" + missing, async (t) => {
    const row = inboxRow("bulk")
    t.mock.method(api, "bulkMessageAction", async (ids, operation) => {
      assert.deepEqual(ids, [row.id])
      assert.equal(operation, action)
      if (missing) return { ok: true, updated: 0, missing: ids, failed: [] }
      if (operation === "star") row.isStarred = true
      else row.isRead = true
      return { ok: true, updated: 1, missing: [], failed: [] }
    })
    t.mock.method(api, "mailStatsSummary", async () => ({
      starredMessages: Number(row.isStarred),
    }))
    await mountMail(t, {
      permissions: ["mail.messages.organize", "mail.messages.schedule", "mail.stats.view"],
      mailboxes: async () => ({ items: [{ id: "box", userId: "u", address: "me@example.org" }] }),
      messages: async () => ({ items: [{ ...row }] }),
    })
    const counts = () =>
      [
        api.messages,
        api.mailStatsSummary,
        api.folders,
        api.labels,
        api.scheduledSends,
        api.sendQueue,
      ].map((fn) => fn.mock.callCount())
    assert.deepEqual(counts(), [1, 1, 1, 1, 1, 1])
    await submitBulkAction(document.querySelector('[data-mail-row-id="bulk"]'), label)
    await settle()
    await settle()
    assert.equal(api.bulkMessageAction.mock.callCount(), 1)
    assert.deepEqual(
      counts(),
      missing ? [2, 2, 2, 2, 2, 2] : [2, 2, action === "read" ? 2 : 1, 1, 1, 1]
    )
  })
}

for (const [action, label, outcome] of [
  ["star", "添加星标", "updated"],
  ["unstar", "取消星标", "updated"],
  ["unread", "标为未读", "updated"],
  ["star", "添加星标", "missing"],
  ["trash", "移入回收站", "moved"],
]) {
  test(`an open reader survives bulk flag changes but closes for a removed message: ${action} ${outcome}`, async (t) => {
    const current = { ...inboxRow("current"), isRead: true, isStarred: action === "unstar" }
    const row = () => document.querySelector('[data-mail-row-id="current"]')
    const keep = outcome === "updated"
    let committed = false
    t.mock.method(api, "bulkMessageAction", async (ids, operation) => {
      assert.equal(operation, action)
      assert.deepEqual(ids, ["current"])
      committed = true
      if (outcome === "missing") return { ok: true, updated: 0, failed: [], missing: ids }
      if (operation === "unread") current.isRead = false
      else current.isStarred = operation === "star"
      return { ok: true, updated: 1, failed: [], missing: [] }
    })
    t.mock.method(api, "markRead", async () => ({ ok: true, read: true }))
    t.mock.method(api, "message", async () => ({ ...current, bodyText: "Keep this body" }))
    const { client } = await mountMail(t, {
      desktop: true,
      permissions: ["mail.messages.organize"],
      mailboxes: async () => ({ items: [{ id: "box", userId: "u", address: "me@example.org" }] }),
      messages: async () => ({ items: committed && !keep ? [] : [{ ...current }] }),
    })
    await click(row())
    await waitForMailPage(
      () => document.querySelector("[data-message-meta]") && document.querySelector("iframe")
    )
    const frame = document.querySelector("iframe")
    await submitBulkAction(row(), label)
    await waitForMailPage(() => api.messages.mock.callCount() === 2 && !button("批量操作"))
    assert.equal(api.bulkMessageAction.mock.callCount(), 1)
    assert.equal(frame.isConnected, keep)
    if (!keep) {
      await waitForMailPage(() => !row() && !document.querySelector("[data-message-meta]"))
      return
    }
    const detail = () => client.getQueriesData({ queryKey: ["message", current.id] })[0]?.[1]
    await waitForMailPage(
      () => detail()?.isRead === current.isRead && detail()?.isStarred === current.isStarred
    )
    assert.ok(document.querySelector("iframe") === frame)
    assert.equal(api.message.mock.callCount(), 2)
    assert.equal(api.markRead.mock.callCount(), 0)
  })
}

for (const [action, label, query] of [
  ["star", "添加星标", "subject:bulk"],
  ["unread", "标为未读", ""],
]) {
  test("a late bulk " + action + " refreshes a reader opened while the write was pending", async (t) => {
    const row = { ...inboxRow("bulk"), isRead: true }
    let finishBulk
    const bulkGate = new Promise((resolve) => { finishBulk = resolve })
    t.after(finishBulk)
    t.mock.method(api, "bulkMessageAction", async (ids, operation) => {
      assert.deepEqual(ids, [row.id])
      assert.equal(operation, action)
      await bulkGate
      if (action === "star") row.isStarred = true
      else row.isRead = false
      return { ok: true, updated: 1, missing: [], failed: [] }
    })
    t.mock.method(api, "markRead", async () => ({ ok: true, read: true }))
    t.mock.method(api, "message", async () => ({ ...row, bodyText: "Bulk message body" }))
    const { client } = await mountMail(t, {
      permissions: ["mail.messages.organize"],
      mailboxes: async () => ({ items: [{ id: "box", userId: "u", address: "me@example.org" }] }),
      messages: async (_folder, term) => ({
        items: [{ ...row }, ...(term ? [] : [inboxRow("other")])],
      }),
    })
    const mailRow = () => document.querySelector('[data-mail-row-id="bulk"]')
    await submitBulkAction(mailRow(), label)
    assert.equal(api.bulkMessageAction.mock.callCount(), 1)

    if (query) {
      const search = document.querySelector("[data-mail-search]")
      await input(search, query)
      await act(async () => {
        search.dispatchEvent(new window.KeyboardEvent("keydown", { key: "Enter", bubbles: true }))
      })
      await settle()
      assert.equal(api.messages.mock.calls.at(-1).arguments[1], query)
      assert.equal(document.querySelector('[data-mail-row-id="other"]'), null)
    }
    await click(mailRow())
    await settle()
    assert.ok(document.querySelector("[data-message-meta]"))
    assert.equal(api.message.mock.callCount(), 1)

    await act(async () => finishBulk())
    await settle()
    assert.ok(document.querySelector("[data-message-meta]"))
    assert.equal(api.message.mock.callCount(), 2)
    const [[, detail]] = client.getQueriesData({ queryKey: ["message", row.id] })
    assert.equal(detail.isStarred, action === "star")
    assert.equal(detail.isRead, action === "star")
    assert.equal(api.markRead.mock.callCount(), 0)
    assert.equal(api.messages.mock.calls.at(-1).arguments[1], query)
  })
}

for (const [flag, query, bulk] of [
  ["star", "is:unstarred"],
  ["read", "is:unread"],
  ["star", "is:unstarred", true],
]) {
  test(
    "a late " + (bulk ? "bulk " : "") + flag + " write only refreshes the original mailbox and aggregate scope",
    async (t) => {
      const original = inboxRow("original")
      const other = { ...inboxRow("other"), mailboxId: "other" }
      const { promise, resolve } = Promise.withResolvers()
      t.after(resolve)
      const write = t.mock.method(api, flag === "star" ? "star" : "markRead", async (id) => {
        assert.equal(id, original.id)
        await promise
        return { ok: true, starred: true, read: true }
      })
      const bulkWrite = t.mock.method(api, "bulkMessageAction", async (ids, operation) => {
        assert.deepEqual(ids, [original.id])
        assert.equal(operation, "star")
        await promise
        return { ok: true, updated: 1, missing: [], failed: [] }
      })
      t.mock.method(api, "message", async () => ({ ...original, bodyText: "Original body" }))
      t.mock.method(api, "mailStatsSummary", async () => ({
        starredMessages: 0,
        unreadMessages: 1,
      }))
      t.mock.method(api, "allFolders", async () => ({ items: [] }))
      t.mock.method(api, "allLabels", async () => ({ items: [] }))
      t.mock.method(api, "allMessages", async () => ({ items: [other] }))
      const { client } = await mountMail(t, {
        navigation: { query },
        desktop: true,
        permissions: ["mail.messages.organize", "mail.stats.view"],
        mailboxes: async () => ({
          items: [
            { id: "box", userId: "u", address: "me@example.org", status: "active" },
            { id: "other", userId: "u", address: "other@example.org", status: "active" },
          ],
        }),
        messages: async (_folder, _term, _cursor, mailboxId) => ({
          items: mailboxId === "box" ? [original] : [other],
        }),
      })
      const switchTo = async (current, next) => {
        const trigger = button(current)
        await act(async () => {
          trigger.focus()
          trigger.dispatchEvent(
            new window.KeyboardEvent("keydown", { key: "Enter", bubbles: true, cancelable: true })
          )
        })
        await click(
          [...document.querySelectorAll('[role="menuitem"]')].find(
            (item) => item.textContent === next
          )
        )
        await settle()
      }
      // Load the aggregate search so we can verify that its cached result also expires.
      await switchTo("me@example.org", "全部邮件")
      await switchTo("全部邮件", "me@example.org")
      const row = document.querySelector('[data-mail-row-id="original"]')
      if (bulk) await submitBulkAction(row, "添加星标")
      else await click(flag === "star" ? row.querySelector('[aria-label="添加星标"]') : row)
      await settle()
      assert.equal((bulk ? bulkWrite : write).mock.callCount(), 1)
      await switchTo("me@example.org", "other@example.org")
      const calls = () =>
        [api.messages, api.mailStatsSummary, api.folders].map((fn) => fn.mock.callCount())
      const before = calls()
      assert.ok(document.querySelector('[data-mail-row-id="other"]'))

      await act(async () => resolve())
      await settle()
      assert.deepEqual(calls(), before)
      const searches = (box) =>
        client
          .getQueryCache()
          .find({ queryKey: ["messages", box, "folder", "Inbox", "", query], exact: false })
      assert.equal(searches("box").state.isInvalidated, true)
      assert.equal(searches("__all_mailboxes__").state.isInvalidated, true)
      assert.equal(searches("other").state.isInvalidated, false)
      assert.equal(client.getQueryState(["mail-stats", "box"]).isInvalidated, true)
      assert.equal(client.getQueryState(["folders", "box"]).isInvalidated, flag === "read")
      assert.equal(client.getQueryState(["folders-all"]).isInvalidated, flag === "read")
    }
  )
}

for (const reopen of [false, true]) {
  test("a late archive only closes the original reader, reopen=" + reopen, async (t) => {
    const row = { ...inboxRow("move-me"), isRead: true }
    const { promise, resolve } = Promise.withResolvers()
    t.after(resolve)
    let moved = false
    t.mock.method(api, "move", async () => {
      await promise
      moved = true
      return { ok: true }
    })
    t.mock.method(api, "message", async () => ({
      ...row,
      folder: moved ? "Archive" : "Inbox",
      bodyText: moved ? "Refreshed body" : "Initial body",
    }))
    await mountMail(t, {
      desktop: true,
      permissions: ["mail.messages.organize"],
      mailboxes: async () => ({ items: [{ id: "box", userId: "u", address: "me@example.org" }] }),
      messages: async () => ({ items: moved ? [] : [row] }),
    })
    const mailRow = () => document.querySelector('[data-mail-row-id="move-me"]')
    await click(mailRow())
    await waitForMailPage(() => !!button("归档"))
    await click(button("归档"))
    assert.equal(api.move.mock.callCount(), 1)
    if (reopen) await click(mailRow())
    await act(async () => resolve())
    await waitForMailPage(() => !mailRow())
    assert.equal(!!document.querySelector("[data-message-meta]"), reopen)
    if (reopen) {
      await waitForMailPage(() => !!button("取消归档"))
      assert.equal(api.message.mock.callCount(), 2)
    }
  })
}

test("a late local move does not reload the open direct IMAP list", async (t) => {
  const message = { ...inboxRow("local"), isRead: true }
  const account = {
    id: "imap",
    mailboxId: "box",
    storageMode: "remote",
    enabled: true,
    name: "Direct IMAP",
  }
  const remote = { ...inboxRow("remote-uid"), externalAccountId: account.id, isRead: true }
  const { promise, resolve } = Promise.withResolvers()
  t.after(resolve)
  t.mock.method(api, "move", async () => {
    await promise
    return { ok: true }
  })
  t.mock.method(api, "message", async () => ({ ...message, bodyText: "Local message body" }))
  t.mock.method(api, "externalMailAccounts", async () => ({ items: [account] }))
  t.mock.method(api, "externalFolders", async () => ({ items: [] }))
  t.mock.method(api, "externalMessages", async () => ({ items: [remote] }))
  t.mock.method(api, "externalMessage", async () => ({ ...remote, bodyText: "Remote message body" }))
  const { client } = await mountMail(t, {
    desktop: true,
    permissions: ["mail.messages.organize"],
    settings: { externalImapEnabled: true },
    mailboxes: async () => ({ items: [{ id: "box", userId: "u", address: "me@example.org" }] }),
    messages: async () => ({ items: [message] }),
  })
  await click(document.querySelector('[data-mail-row-id="local"]'))
  await settle()
  await click(button("归档"))
  assert.deepEqual(api.move.mock.calls[0].arguments.slice(0, 2), ["local", "Archive"])
  await click(document.querySelector('[data-touch-external="imap"] button'))
  await settle()
  await click(document.querySelector('[data-mail-row-id="remote-uid"]'))
  await settle()
  assert.ok(document.querySelector("[data-message-meta]"))
  assert.equal(api.externalMessage.mock.callCount(), 1)
  assert.equal(api.externalMessages.mock.callCount(), 1)

  await act(async () => resolve())
  await settle()
  assert.equal(api.externalMessages.mock.callCount(), 1)
  assert.ok(document.querySelector("[data-message-meta]"))
  assert.equal(api.externalMessage.mock.callCount(), 1)
  const [localList] = client.getQueryCache().findAll({ queryKey: ["messages", "box", "folder"] })
  assert.equal(localList.state.isInvalidated, true)
})

for (const reopen of [false, true]) {
  test("folder clear settles only the reader that was open when submitted, reopen=" + reopen, async (t) => {
    const row = { ...inboxRow("trash-message"), folder: "Trash", isRead: true }
    const { promise, resolve } = Promise.withResolvers()
    t.after(resolve)
    let cleared = false
    t.mock.method(api, "clearFolder", async (payload) => {
      assert.deepEqual(payload, { folderId: "trash", mailboxId: "box" })
      await promise
      cleared = true
      return { ok: true, cleared: reopen ? 0 : 1, remaining: 0 }
    })
    t.mock.method(api, "message", async () => ({
      ...row,
      folder: cleared && reopen ? "Inbox" : "Trash",
      bodyText: "Trash message body",
    }))
    await mountMail(t, {
      navigation: { folder: "Trash" },
      desktop: true,
      permissions: ["mail.messages.organize"],
      mailboxes: async () => ({ items: [{ id: "box", userId: "u", address: "me@example.org" }] }),
      folders: async () => ({ items: [{ id: "trash", name: "Trash", role: "trash" }] }),
      messages: async () => ({ items: cleared ? [] : [row], totalCount: cleared ? 0 : 1 }),
    })
    const mailRow = () => document.querySelector('[data-mail-row-id="trash-message"]')
    await click(mailRow())
    await settle()
    assert.ok(document.querySelector("[data-message-meta]"))
    await click(document.querySelector('button[aria-label="清空已删除邮件"]'))
    await click(button("清空已删除邮件"))
    assert.equal(api.clearFolder.mock.callCount(), 1)
    if (reopen) await click(mailRow())

    await act(async () => resolve())
    await settle()
    assert.equal(mailRow(), null)
    assert.equal(!!document.querySelector("[data-message-meta]"), reopen)
    if (reopen) assert.equal(api.message.mock.callCount(), 2)
  })
}

test("sidebar updates reuse verified reader and task recipients until the data changes", async (t) => {
  const message = { ...inboxRow("reader"), isRead: true, bodyText: "text", bcc: ["b@example.org"] }
  const scheduled = { id: "later", mailboxId: "box", status: "pending", to: ["a@example.org"] }
  const queue = {
    id: "now",
    mailboxId: "box",
    source: "smtp",
    status: "queued",
    recipients: ["c@example.org"],
  }
  const validations = [message.bcc, scheduled.to, queue.recipients].map((list) => {
    const check = t.mock.fn(list.every)
    Object.defineProperty(list, "every", { value: check })
    return check
  })
  t.mock.method(api, "message", async () => message)
  t.mock.method(api, "mailStatsSummary", async () => ({ starredMessages: 0 }))
  const { client } = await mountMail(t, {
    permissions: ["mail.messages.schedule", "mail.stats.view"],
    mailboxes: async () => ({ items: [{ id: "box", userId: "u", address: "me@example.org" }] }),
    scheduledSends: async () => ({ items: [scheduled] }),
    sendQueue: async () => ({ items: [queue] }),
    messages: async () => ({ items: [inboxRow("reader")] }),
  })
  await click(document.querySelector('[data-mail-row-id="reader"]'))
  await settle()
  assert.ok(document.querySelector("[data-message-meta]"))
  for (const check of validations) {
    assert.ok(check.mock.callCount() > 0)
    check.mock.resetCalls()
  }
  for (const starredMessages of [1, 2, 3]) {
    await act(async () => {
      client.setQueryData(["mail-stats", "box"], { starredMessages })
    })
    await settle()
  }
  assert.deepEqual(
    validations.map((check) => check.mock.callCount()),
    [0, 0, 0]
  )
  await act(async () =>
    client.setQueriesData({ queryKey: ["message", "reader"] }, () => ({ ...message, bcc: [null] }))
  )
  await settle()
  assert.ok(!document.querySelector("[data-message-meta]"))
  assert.ok(document.querySelector('[role="alert"]'))
})

test("slash focuses mail search from either list layout without changing the query or filter", async (t) => {
  for (const desktop of [false, true]) {
    await t.test(desktop ? "split desktop" : "compact", async (t) => {
      await mountMail(t, {
        desktop,
        navigation: { query: "report", mailFilter: "unread" },
        mailboxes: async () => ({ items: [{ id: "box", userId: "u", address: "me@example.org" }] }),
        messages: async () => ({ items: [inboxRow("first"), inboxRow("second")] }),
      })
      const field = document.querySelector("[data-mail-search]")
      const row = document.querySelector('[data-mail-row-id="second"]')
      const press = async (target, key, options) => {
        const event = new window.KeyboardEvent("keydown", {
          key, bubbles: true, cancelable: true, ...options,
        })
        await act(async () => target.dispatchEvent(event))
        return event.defaultPrevented
      }

      row.focus()
      for (const options of [
        { isComposing: true }, { keyCode: 229 }, { repeat: true },
        { ctrlKey: true }, { altKey: true }, { metaKey: true },
      ]) {
        assert.equal(await press(row, "/", options), false)
        assert.ok(document.activeElement === row)
      }
      assert.equal(await press(row, "/"), true)
      assert.ok(document.activeElement === field)
      assert.equal(field.value, "report")
      assert.equal(await press(field, "/"), false)
      assert.equal(await press(field, "Enter", { ctrlKey: true }), true)
      const keywords = document.querySelector('[role="dialog"] input[name="keywords"]')
      assert.ok(document.activeElement === keywords)
      assert.equal(await press(keywords, "/"), false)
      assert.ok(document.activeElement === keywords)
      await click(button("取消"))
      await waitForMailPage(() => document.activeElement === field)
      assert.equal(field.value, "report")
      assert.ok(document.querySelector('button[aria-label="筛选 · 未读邮件"]'))
      assert.equal(api.messages.mock.callCount(), 1)
    })
  }
})

test("the filter menu applies an advanced query once, retaining folder and filter across a remount", async (t) => {
  const { remount } = await mountMail(t, {
    navigation: { folder: "Archive", mailFilter: "unread", query: "-from:noise" },
    mailboxes: async () => ({ items: [{ id: "box", userId: "u", address: "me@example.org" }] }),
    messages: async (_folder, q) => ({
      items: [
        {
          ...inboxRow(q.includes("subject:") ? "new" : "old"),
          folder: "Archive",
          subject: "Plan A",
        },
      ],
    }),
  })
  await settle()
  const trigger = document.querySelector('button[aria-label="筛选 · 未读邮件"]')
  await act(async () => {
    trigger.focus()
    trigger.dispatchEvent(
      new window.KeyboardEvent("keydown", { key: "Enter", bubbles: true, cancelable: true })
    )
  })
  await click(
    [...document.querySelectorAll('[role="menuitem"]')].find((item) =>
      item.textContent.includes("高级搜索")
    )
  )
  await settle()
  const field = (name) => document.querySelector('[role="dialog"] input[name="' + name + '"]')
  assert.equal(document.activeElement, field("keywords"))
  assert.equal(field("keywords").value, "-from:noise")
  await input(field("subject"), "Plan A")
  await input(field("end"), "2026-01-31")
  assert.equal(api.messages.mock.callCount(), 1)
  await click(button("搜索"))
  await settle()
  const expected = 'subject:"Plan A" before:2026-02-01 -from:noise'
  assert.equal(document.activeElement, document.querySelector("[data-mail-search]"))
  assert.equal(document.activeElement.value, expected)
  assert.deepEqual(
    api.messages.mock.calls.map((call) => call.arguments.slice(0, 6)),
    [
      ["Archive", "-from:noise", "", "box", 30, "unread"],
      ["Archive", expected, "", "box", 30, "unread"],
    ]
  )
  assert.ok(document.querySelector('[data-mail-row-id="new"] mark'))
  await remount()
  assert.equal(document.querySelector("[data-mail-search]").value, expected)
  assert.ok(document.querySelector('button[aria-label="筛选 · 未读邮件"]'))
})

test("a late next page cannot advance a new search or reset its selection and reader", async (t) => {
  const { promise, resolve } = Promise.withResolvers()
  t.after(resolve)
  const hit = { ...inboxRow("hit"), isRead: true }
  t.mock.method(api, "message", async () => ({ ...hit, bodyText: "New result body" }))
  await mountMail(t, {
    desktop: true,
    permissions: ["mail.messages.organize"],
    mailboxes: async () => ({ items: [{ id: "box", userId: "u", address: "me@example.org" }] }),
    messages: async (_folder, query, cursor) => {
      if (cursor === "old") {
        await promise
        return { items: [inboxRow("stale")] }
      }
      if (query === "hit") return { items: [hit], nextCursor: "new" }
      return { items: [inboxRow("previous")], nextCursor: "old" }
    },
  })
  const next = () => document.querySelector('button[aria-label="下一页"]')
  await click(next())
  assert.equal(api.messages.mock.calls.at(-1).arguments[2], "old")
  const search = document.querySelector("[data-mail-search]")
  await input(search, "hit")
  await act(async () => {
    search.dispatchEvent(new window.KeyboardEvent("keydown", { key: "Enter", bubbles: true }))
  })
  await settle()
  const row = () => document.querySelector('[data-mail-row-id="hit"]')
  await click(row().querySelector('[role="checkbox"]'))
  await click(row())
  await settle()
  const reader = document.querySelector("[data-message-meta]")
  assert.ok(reader)
  await act(async () => resolve())
  await settle()
  assert.equal(document.querySelector("[data-message-meta]"), reader)
  assert.equal(row().querySelector('[role="checkbox"]').getAttribute("aria-checked"), "true")
  assert.equal(next().disabled, false)
  assert.ok(document.querySelector('button[aria-label="上一页"]:disabled'))
  assert.deepEqual(api.messages.mock.calls.map(({ arguments: args }) => args.slice(1, 3)), [
    ["", ""], ["", "old"], ["hit", ""],
  ])
})

test("a late next page cannot advance a new folder or reset its selection and reader", async (t) => {
  const { promise, resolve } = Promise.withResolvers()
  t.after(resolve)
  const archived = { ...inboxRow("archived"), folder: "Archive", isRead: true }
  t.mock.method(api, "message", async () => ({ ...archived, bodyText: "Archived message body" }))
  const { client } = await mountMail(t, {
    desktop: true,
    permissions: ["mail.messages.organize"],
    mailboxes: async () => ({ items: [{ id: "box", userId: "u", address: "me@example.org" }] }),
    messages: async (folder, _query, cursor) => {
      if (folder === "Archive") return { items: [archived], nextCursor: "archive-next" }
      if (cursor === "inbox-next") {
        await promise
        return { items: [inboxRow("late-inbox")] }
      }
      return { items: [inboxRow("inbox")], nextCursor: "inbox-next" }
    },
  })
  const requests = () => api.messages.mock.calls.map(({ arguments: args }) => args.slice(0, 4))
  const next = () => document.querySelector('button[aria-label="下一页"]')
  const inboxQuery = client.getQueryCache().find({
    queryKey: ["messages", "box", "folder", "Inbox"], exact: false,
  })
  // Keep the old query observed so changing folders cannot cancel the pending page.
  const inbox = new InfiniteQueryObserver(client, { ...inboxQuery.options, refetchOnMount: false })
  t.after(inbox.subscribe(() => {}))
  await click(next())
  assert.deepEqual(requests(), [["Inbox", "", "", "box"], ["Inbox", "", "inbox-next", "box"]])
  await click(document.querySelector('[data-touch-folder="virtual-Archive"] button'))
  await settle()
  const archivedRow = () => document.querySelector('[data-mail-row-id="archived"]')
  await click(archivedRow().querySelector('[role="checkbox"]'))
  await click(archivedRow())
  await settle()
  assert.match(document.querySelector("iframe").srcdoc, /Archived message body/)

  await act(async () => resolve())
  await settle()
  assert.equal(inbox.getCurrentResult().data.pages[1].items[0].id, "late-inbox")
  assert.match(document.querySelector("iframe").srcdoc, /Archived message body/)
  assert.deepEqual(api.message.mock.calls.map(({ arguments: args }) => args[0]), ["archived"])
  assert.equal(archivedRow().querySelector('[role="checkbox"]').getAttribute("aria-checked"), "true")
  assert.equal(document.querySelector('[data-mail-row-id="late-inbox"]'), null)
  assert.equal(next().disabled, false)
  assert.ok(document.querySelector('button[aria-label="上一页"]:disabled'))
  assert.deepEqual(requests(), [
    ["Inbox", "", "", "box"],
    ["Inbox", "", "inbox-next", "box"],
    ["Archive", "", "", "box"],
  ])
})

test("direct IMAP can advance through a page emptied while fetching summaries", async (t) => {
  const account = {
    id: "remote",
    mailboxId: "box",
    storageMode: "remote",
    enabled: true,
    name: "IMAP",
  }
  const remoteRow = (id) => ({ ...inboxRow(id), externalAccountId: account.id, folder: "INBOX" })
  t.mock.method(api, "externalMailAccounts", async () => ({ items: [account] }))
  t.mock.method(api, "externalFolders", async () => ({ items: [] }))
  const list = t.mock.method(api, "externalMessages", async (_account, _folder, cursor) => {
    if (cursor === "uid:60") return { items: [], nextCursor: "uid:30", totalCount: 61 }
    if (cursor === "uid:30") return { items: [remoteRow("older")], nextCursor: "", totalCount: 61 }
    return { items: [remoteRow("newer")], nextCursor: "uid:60", totalCount: 61 }
  })
  await mountMail(t, {
    desktop: true,
    view: "external",
    navigation: { selectedExternalAccountId: account.id },
    settings: { externalImapEnabled: true },
    mailboxes: async () => ({ items: [{ id: "box", userId: "u", address: "me@example.org" }] }),
  })
  const next = () => document.querySelector('button[aria-label="下一页"]')
  const previous = () => document.querySelector('button[aria-label="上一页"]')
  const row = (id) => document.querySelector('[data-mail-row-id="' + id + '"]')
  await waitForMailPage(() => row("newer") && !next().disabled)
  await click(next())
  await waitForMailPage(() => !row("newer") && !next().disabled && !previous().disabled)
  assert.match(document.querySelector("[data-mail-list]").textContent, /本页没有邮件，可翻到下一页/)
  await click(next())
  await waitForMailPage(() => row("older") && !previous().disabled)
  assert.equal(next().disabled, true)
  await click(previous())
  await waitForMailPage(() => !row("older") && !row("newer") && !next().disabled)
  await click(previous())
  await waitForMailPage(() => row("newer") && !next().disabled)
  await click(next())
  assert.ok(!row("newer"))
  assert.equal(next().disabled, false)
  assert.deepEqual(
    list.mock.calls.map(({ arguments: args }) => args.slice(0, 3)),
    [
      ["remote", "INBOX", ""],
      ["remote", "INBOX", "uid:60"],
      ["remote", "INBOX", "uid:30"],
    ]
  )
})
