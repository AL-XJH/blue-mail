import { after, test } from "node:test"
import assert from "node:assert/strict"
import { button, click, input } from "./setup.mjs"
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

test("both readers collapse long threads, page through neighbors and skip drafts on unread navigation", async (t) => {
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
    await click(button("下一封未读（2）"))
    await click(list.children[1])
    await click(button("显示更多（剩余 1 项）"))
    await click(list.lastElementChild)
    assert.deepEqual(selected, [
      ["4", threadMessages[4]],
      ["2", threadMessages[2]],
      ["5", threadMessages[5]],
    ])
    await render(
      select,
      threadMessages.map((m) => ({ ...m, isRead: true }))
    )
    assert.ok(!button("下一封未读（2）"))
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

test("translation engine and body find share one wrapping toolbar in both readers", async (t) => {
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
  const { api } = await import("@/lib/api")
  const translate = t.mock.method(api, "translateMessage", async (_, targetLanguage) => ({
    translatedText: "测试译文",
    targetLanguage,
    truncated: false,
    provider: "ai",
  }))
  const message = {
    id: "translated",
    folder: "Inbox",
    from: "team@example.org",
    subject: "Report",
    bodyText: "Please read this important report and let us know what you think about the plan.",
    receivedAt: "2026-01-02T00:00:00Z",
    to: [],
    cc: [],
  }
  for (const component of [DetailedMessageContent, CompactMessageDetail]) {
    await act(async () =>
      root.render(
        h(
          QueryClientProvider,
          { client },
          h(component, {
            message,
            selected: message,
            threadMessages: [],
            labels: [],
            folders: [],
            externalRoles: new Set(),
            language: "zh-CN",
          })
        )
      )
    )
    for (const [provider, engine] of [
      ["ai", "AI翻译"],
      ["builtin", "谷歌翻译"],
    ]) {
      translate.mock.mockImplementationOnce(async (_, targetLanguage) => ({
        translatedText: "测试译文",
        targetLanguage,
        truncated: false,
        provider,
      }))
      await click(button(provider === "ai" ? "翻译" : "重新翻译"))
      const toolbar = button("查找正文").parentElement.parentElement
      assert.ok(toolbar.classList.contains("flex-wrap"))
      const actions = button("查找正文").parentElement
      assert.ok(actions.classList.contains("ml-auto") && actions.classList.contains("justify-end"))
      assert.ok(actions.lastElementChild === button("查找正文"))
      for (const label of ["重新翻译", "显示原文", "查找正文"]) {
        assert.equal(button(label).className, button("重新翻译").className)
        assert.ok(button(label).querySelector("svg.lucide"))
      }
      assert.equal(
        toolbar.querySelector('[role="status"]').textContent,
        "已翻译，当前使用" + engine
      )
    }
    await click(button("显示原文"))
    await click(button("查找正文"))
    assert.ok(document.querySelector('[aria-label="查找可见正文"]'))
  }
})

for (const keepOpen of [true, false]) {
  test(
    keepOpen
      ? "late automatic translation preserves the active original body match"
      : "automatic translation switches normally if body find already closed",
    async (t) => {
      const root = createRoot(document.getElementById("root"))
      const client = new QueryClient({
        defaultOptions: { queries: { retry: false, staleTime: Infinity, gcTime: Infinity } },
      })
      client.setQueryData(["me"], { user: { id: "u" } })
      client.setQueryData(["public-settings"], { mailTranslateAuto: true })
      t.after(async () => {
        await act(async () => root.unmount())
        client.clear()
      })
      const { api } = await import("@/lib/api")
      const pending = Promise.withResolvers()
      const translate = t.mock.method(api, "translateMessage", () => pending.promise)
      const message = {
        id: "automatic",
        folder: "Inbox",
        from: "team@example.org",
        subject: "Report",
        bodyText: "Please read the plan and let us know what you think about this plan.",
        receivedAt: "2026-01-02T00:00:00Z",
        to: [],
        cc: [],
      }
      await act(async () =>
        root.render(
          h(
            QueryClientProvider,
            { client },
            h(CompactMessageDetail, {
              selected: message,
              threadMessages: [],
              language: "zh-CN",
              labels: [],
              folders: [],
              externalRoles: new Set(),
            })
          )
        )
      )
      assert.equal(translate.mock.callCount(), 1)
      const frame = document.querySelector("iframe")
      frame.contentDocument.body.textContent = message.bodyText
      await click(button("查找正文"))
      const field = document.querySelector('[aria-label="查找可见正文"]')
      await input(field, "plan")
      const enter = () =>
        act(async () => {
          field.dispatchEvent(new window.KeyboardEvent("keydown", { key: "Enter", bubbles: true }))
        })
      await enter()
      await enter()
      const status = () => document.querySelector("[role=search] [role=status]")?.textContent
      assert.equal(status(), "2/2")
      if (!keepOpen) await click(document.querySelector('[aria-label="关闭查找"]'))
      await act(async () =>
        pending.resolve({
          translatedText: "测试译文",
          targetLanguage: translate.mock.calls[0].arguments[1],
          truncated: false,
          provider: "ai",
        })
      )
      if (keepOpen) {
        assert.ok(button("显示译文"))
        assert.ok(frame.isConnected && field.isConnected && document.activeElement === field)
        assert.equal(field.value, "plan")
        assert.equal(status(), "2/2")
        await click(button("显示译文"))
      }
      assert.ok(button("显示原文"))
      assert.match(document.querySelector("iframe").srcdoc, /测试译文/)
      assert.equal(translate.mock.callCount(), 1)
    }
  )
}
