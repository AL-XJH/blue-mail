import { after, test } from "node:test"
import assert from "node:assert/strict"
import { button, click } from "./setup.mjs"
import { act, createElement as h } from "react"
import { createRoot } from "react-dom/client"
import { QueryClient, QueryClientProvider } from "@tanstack/react-query"

globalThis.DOMParser = window.DOMParser
after(() => window.close())
const { DetailedMessageContent, CompactMessageDetail } = await import("@/components/mail-detail")
const { MessageContextMenu } = await import("@/components/mail-context-menus")
test("read-only drafts open for reading without an empty actions menu or edit affordance", async (t) => {
  const root = createRoot(document.getElementById("root"))
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Infinity, gcTime: Infinity } },
  })
  client.setQueryData(["public-settings"], {})
  t.after(async () => {
    await act(async () => root.unmount())
    client.clear()
  })
  const selected = {
    id: "draft",
    folder: "Drafts",
    subject: "Draft",
    from: "me@example.org",
    to: [],
    cc: [],
    bodyText: "text",
    receivedAt: "2026-01-01T00:00:00Z",
  }
  const opened = []
  const props = {
    selected,
    threadMessages: [],
    labels: [],
    folders: [],
    externalRoles: new Set(),
    language: "zh-CN",
    canOrganize: false,
    canSend: true,
    state: { message: selected, x: 0, y: 0 },
    onAction: (action, row) => opened.push([action, row.id]),
    onSelect: (id) => opened.push(["select", id]),
  }
  const render = (component, canEditDrafts) =>
    act(async () =>
      root.render(h(QueryClientProvider, { client }, h(component, { ...props, canEditDrafts })))
    )
  await render(MessageContextMenu, false)
  assert.ok(!button("编辑草稿"))
  await click(button("打开邮件"))
  await render(MessageContextMenu, true)
  assert.ok(button("编辑草稿"))
  await render(CompactMessageDetail, false)
  assert.ok(!button("编辑草稿"))
  assert.ok(!button("回复"))
  assert.ok(!document.querySelector('[aria-label="更多操作"]'))
  await render(CompactMessageDetail, true)
  await click(button("编辑草稿"))
  assert.deepEqual(opened, [
    ["open", "draft"],
    ["select", "draft"],
  ])
})

test("both readers start body find with a useful local term and preserve direct IMAP queries", async (t) => {
  const root = createRoot(document.getElementById("root"))
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Infinity, gcTime: Infinity } },
  })
  client.setQueryData(["me"], { user: { id: "u" } })
  client.setQueryData(["public-settings"], {})
  t.after(async () => {
    await act(async () => root.unmount())
    client.clear()
  })
  const message = {
    id: "match",
    sizeBytes: 1536,
    folder: "Inbox",
    from: "team@example.org",
    subject: "Report",
    bodyText: "Plan A budget Budget",
    receivedAt: "2026-01-02T00:00:00Z",
    to: [],
    cc: [],
  }
  const searchQuery = 'from:team budget body:"Plan A" -body:secret'
  for (const component of [DetailedMessageContent, CompactMessageDetail]) {
    for (const local of [true, false]) {
      await act(async () =>
        root.render(
          h(
            QueryClientProvider,
            { client },
            h(component, {
              key: String(local),
              message,
              selected: message,
              threadMessages: [],
              labels: [],
              folders: [],
              externalRoles: new Set(),
              language: "zh-CN",
              attachmentsStoredLocally: local,
              searchQuery,
            })
          )
        )
      )
      const size = document.querySelector('[data-message-meta] [title="邮件大小 1,536 字节"]')
      assert.equal(size.textContent, "邮件 1.5 KB")
      const frame = document.querySelector("iframe")
      const doc = frame.contentDocument
      doc.open()
      doc.write(frame.srcdoc)
      doc.close()
      // jsdom 不计算 Range 布局，给选中的正文位置固定坐标并核对滚动目标。
      doc.defaultView.Range.prototype.getBoundingClientRect = () => ({ top: 120 })
      const viewport = frame.closest("[data-radix-scroll-area-viewport]")
      let target
      viewport.scrollBy = ({ top }) => {
        target = top
      }
      await click(button("查找正文"))
      await act(async () => new Promise((resolve) => window.requestAnimationFrame(resolve)))
      assert.equal(target, local ? 120 : undefined)
      assert.equal(
        document.querySelector('[aria-label="查找可见正文"]').value,
        local ? "Plan A" : searchQuery
      )
      const choices = document.querySelector('[aria-label="切换正文搜索词"]')
      if (local) {
        assert.equal(doc.getSelection().toString(), "Plan A")
        assert.deepEqual(
          [...choices.querySelectorAll("button")].map((b) => b.textContent),
          ["Plan A", "budget"]
        )
        const source = frame.srcdoc
        await click(button("budget"))
        assert.equal(document.activeElement.value, "budget")
        assert.equal(doc.getSelection().toString(), "budget")
        assert.equal(document.querySelector("[role=search] [role=status]").textContent, "1/2")
        await click(document.querySelector('[aria-label="下一处"]'))
        assert.equal(doc.getSelection().toString(), "Budget")
        await click(button("Plan A"))
        assert.equal(doc.getSelection().toString(), "Plan A")
        assert.equal(frame.srcdoc, source)
      } else assert.equal(choices, null)
      assert.equal(document.querySelector("iframe"), frame)
    }
  }
})

test("both readers collapse long threads and open the first other unread message with its folder", async (t) => {
  const root = createRoot(document.getElementById("root"))
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Infinity, gcTime: Infinity } },
  })
  client.setQueryData(["me"], { user: { id: "u" } })
  client.setQueryData(["public-settings"], {})
  t.after(async () => {
    await act(async () => root.unmount())
    client.clear()
  })
  const threadMessages = Array.from({ length: 6 }, (_, i) => ({
    id: String(i),
    subject: "Re: Subject",
    snippet: "message " + i,
    from: "User" + i + " <a@example.org>",
    to: [],
    cc: [],
    receivedAt: "2026-01-02T00:00:00Z",
    isRead: i === 1 || i === 3,
    folder: i === 2 ? "Drafts" : "Inbox",
    bodyText: "正文",
  }))
  const message = threadMessages[0]
  for (const component of [DetailedMessageContent, CompactMessageDetail]) {
    const selected = []
    const render = (onSelect, items = threadMessages) =>
      act(async () =>
        root.render(
          h(
            QueryClientProvider,
            { client },
            h(component, {
              message,
              selected: message,
              threadMessages: items,
              onSelect,
              language: "zh-CN",
              labels: [],
              folders: [],
              externalRoles: new Set(),
            })
          )
        )
      )
    await render(() => assert.fail("stale callback"))
    const toggle = button("同会话邮件 (6)")
    assert.equal(toggle.getAttribute("aria-expanded"), "false")
    const list = document.getElementById(toggle.getAttribute("aria-controls"))
    assert.equal(list.childElementCount, 0)
    await click(toggle)
    assert.equal(list.childElementCount, 5)
    assert.ok(list.textContent.includes("User2"))
    assert.ok(!list.textContent.includes("message 0"))
    const select = (...args) => selected.push(args)
    await render(select)
    await click(button("首封未读 (3)"))
    await click(list.lastElementChild)
    assert.deepEqual(selected, [
      ["2", threadMessages[2]],
      ["5", threadMessages[5]],
    ])
    await render(
      select,
      threadMessages.map((m) => ({ ...m, isRead: true }))
    )
    assert.ok(!button("首封未读 (3)"))
    await render(select, [])
    assert.equal(toggle.isConnected, false)
  }
})

test("sender actions never promote a display name into the From mailbox", async (t) => {
  const root = createRoot(document.getElementById("root"))
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Infinity, gcTime: Infinity } },
  })
  client.setQueryData(["me"], { user: { id: "u" } })
  client.setQueryData(["public-settings"], {})
  t.after(async () => {
    await act(async () => root.unmount())
    client.clear()
  })
  const render = (from, fromName) =>
    act(async () => {
      const message = {
        id: "mail",
        from,
        fromName,
        replyTo: "reply@example.org",
        subject: "Report",
        folder: "Inbox",
        receivedAt: "2026-01-02T00:00:00Z",
        to: [],
        cc: [],
        bodyText: "text",
      }
      root.render(
        h(
          QueryClientProvider,
          { client },
          h(DetailedMessageContent, {
            message,
            selected: message,
            threadMessages: [],
            labels: [],
            folders: [],
            externalRoles: new Set(),
            language: "zh-CN",
            searchQuery: "",
            attachmentsStoredLocally: true,
          })
        )
      )
    })
  const action = (label) => document.querySelector('[aria-label="' + label + '"]')
  await render("", "reply@example.org")
  assert.ok(!action("复制发件人地址"))
  assert.ok(!action("搜索发件人地址"))
  assert.ok(action("复制回复地址"))
  assert.ok(document.querySelector("[data-message-meta]").textContent.includes("未知发件人地址"))
  await render('"Alias <other@example.org>" <real@example.org>')
  assert.ok(action("复制发件人地址"))
  assert.ok(action("搜索发件人地址"))
  assert.ok(action("复制回复地址"))
})

test("one changed thread member leaves other expanded rows untouched and uses current actions", async (t) => {
  const root = createRoot(document.getElementById("root"))
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Infinity, gcTime: Infinity } },
  })
  client.setQueryData(["me"], { user: { id: "u" } })
  client.setQueryData(["public-settings"], {})
  t.after(async () => {
    await act(async () => root.unmount())
    client.clear()
  })
  const reads = new Set()
  const items = Array.from({ length: 101 }, (_, index) => ({
    id: String(index),
    from: "Person <sender@example.org>",
    subject: "Thread " + index,
    get receivedAt() {
      reads.add(index)
      return "2026-01-02T00:00:00Z"
    },
    folder: "Inbox",
    to: [],
    cc: [],
    isRead: true,
    bodyText: "text",
  }))
  const render = (threadMessages, onSelect) =>
    act(async () =>
      root.render(
        h(
          QueryClientProvider,
          { client },
          h(DetailedMessageContent, {
            message: items[0],
            threadMessages,
            onSelect,
            language: "zh-CN",
            labels: [],
            folders: [],
            externalRoles: new Set(),
          })
        )
      )
    )
  await render(items, () => assert.fail("stale action"))
  const toggle = button("同会话邮件 (101)")
  await click(toggle)
  const list = document.getElementById(toggle.getAttribute("aria-controls"))
  assert.equal(list.childElementCount, 100)
  assert.ok(reads.has(100))
  const select = t.mock.fn()
  const updated = { ...items[1], isRead: false, subject: "Updated" }
  reads.clear()
  await render([items[0], updated, ...items.slice(2)], select)
  assert.match(list.firstElementChild.textContent, /Updated/)
  assert.deepEqual(
    [...reads].filter((index) => index > 1),
    []
  )
  await click(button("首封未读 (1)"))
  await click(list.lastElementChild)
  assert.deepEqual(
    select.mock.calls.map((call) => call.arguments),
    [
      ["1", updated],
      ["100", items[100]],
    ]
  )
})

test("both readers reveal folded recipient hits without changing copy or compose targets", async (t) => {
  const root = createRoot(document.getElementById("root"))
  const client = new QueryClient({ defaultOptions: { queries: { retry: false, gcTime: Infinity } } })
  client.setQueryData(["public-settings"], {})
  const copied = []
  const original = document.execCommand
  document.execCommand = () => {
    copied.push(document.activeElement.value)
    return true
  }
  t.after(async () => {
    await act(async () => root.unmount())
    client.clear()
    if (original) document.execCommand = original
    else delete document.execCommand
  })
  const addresses = ["first@example.org", "second@example.org", "team+blue@example.org"]
  const message = {
    id: "recipients", folder: "Inbox", from: "sender@example.org", subject: "Report",
    receivedAt: "2026-01-01T00:00:00Z", bodyText: "Report",
    to: addresses, cc: [addresses[0], addresses[1], '"Alias <fake@example.org>" <' + addresses[2] + '>'],
    bcc: addresses,
  }
  const action = (label) => document.querySelector('[aria-label="' + label + '"]')
  const hits = () => [...document.querySelectorAll("[data-message-meta] mark")]
  for (const component of [DetailedMessageContent, CompactMessageDetail]) {
    const composed = []
    const render = (searchQuery, local = true, compose = true) =>
      act(async () => root.render(h(QueryClientProvider, { client }, h(component, {
        message, selected: message, threadMessages: [], labels: [], folders: [],
        externalRoles: new Set(), language: "zh-CN", attachmentsStoredLocally: local,
        searchQuery, onComposeTo: compose ? (value) => composed.push(value) : undefined,
      }))))
    await render('CC:"TEAM+blue" -bcc:team subject:team')
    assert.deepEqual(hits().map((node) => node.textContent), [addresses[2]])
    const toggle = action("展开全部3个抄送地址")
    const list = document.getElementById(toggle.getAttribute("aria-controls"))
    assert.equal(list.textContent, addresses[2])
    await click(hits()[0])
    assert.deepEqual(composed, [addresses[2]])
    await click(action("复制全部抄送地址"))
    assert.equal(copied.at(-1), addresses.join(", "))
    await click(toggle)
    assert.equal(list.textContent, addresses.join(", "))
    assert.equal(hits().length, 1)
    await click(toggle)
    for (const query of ["to:team+blue", "participant:team+blue", "team+blue"]) {
      await render(query, true, false)
      assert.deepEqual(hits().map((node) => node.textContent), Array(3).fill(addresses[2]))
      assert.ok(hits().every((node) => !node.closest("button")))
    }
    await render("bcc:team+blue")
    assert.equal(hits().length, 1)
    assert.equal(list.textContent, addresses[0])
    await render('cc:fake -to:team from:team body:team "cc:team"')
    assert.equal(hits().length, 0)
    await render("cc:team", false)
    assert.equal(hits().length, 0)
    assert.equal(list.textContent, addresses[0])
  }
})
