import { after, test } from "node:test"
import assert from "node:assert/strict"
import { click } from "./setup.mjs"
import { act, createElement as h } from "react"
import { createRoot } from "react-dom/client"

const { MessageRows } = await import("@/components/mail-message-row")

test("both lists show literal hits, including a hidden sender address, without altering row actions", async (t) => {
  const root = createRoot(document.getElementById("root"))
  t.after(async () => {
    await act(async () => root.unmount())
  })
  const selected = []
  const props = {
    messages: [
      {
        id: "m1",
        from: '"Team" <a+b@example.org>',
        subject: "İA+B <img> a+b",
        snippet: "a+b vs aaab",
        receivedAt: "2026-01-02T00:00:00Z",
      },
    ],
    selectedIds: [],
    scheduledDraftIds: new Set(),
    canOrganize: false,
    onSelect: (id) => selected.push(id),
  }
  for (const compact of [false, true]) {
    const render = (searchQuery) =>
      act(async () => root.render(h(MessageRows, { ...props, compact, searchQuery })))
    await render("  a+b ")
    const row = document.querySelector("[data-mail-row-id]")
    const hits = [...row.querySelectorAll("mark")]
    assert.deepEqual(
      hits.map((node) => node.textContent),
      compact ? ["a+b", "A+B", "a+b", "a+b", "a+b"] : ["a+b", "A+B", "a+b", "a+b"]
    )
    assert.equal(hits[0].parentElement.textContent, "a+b@example.org")
    assert.equal(hits[1].parentElement.textContent, props.messages[0].subject)
    assert.equal(row.querySelector("img"), null)
    await click(hits[1])
    await render("Team")
    assert.equal(row.querySelector("mark").textContent, "Team")
    await render("")
    assert.equal(row.querySelector("mark"), null)
    assert.match(row.getAttribute("aria-label"), /^Team /)
  }
  assert.deepEqual(selected, ["m1", "m1"])
})

after(() => window.close())

test("field and phrase highlights stay in their own columns in both lists", async (t) => {
  const root = createRoot(document.getElementById("root"))
  t.after(async () => act(async () => root.unmount()))
  const message = {
    id: "result",
    from: '"Team" <a+b@example.org>',
    subject: "A+B Plan A budget Plan",
    snippet: "Plan A budget a+b",
    receivedAt: "2026-01-02T00:00:00Z",
  }
  const render = (compact, searchQuery, structuredSearch = true) =>
    act(async () =>
      root.render(
        h(MessageRows, {
          messages: [message],
          selectedIds: [],
          scheduledDraftIds: new Set(),
          compact,
          searchQuery,
          structuredSearch,
        })
      )
    )
  const hits = () =>
    [...document.querySelectorAll("[data-mail-row-id] mark")].map((node) => node.textContent)
  for (const compact of [false, true]) {
    await render(compact, 'FROM:a+b subject:"Plan A" budget -subject:Other is:unread')
    assert.deepEqual(hits(), ["a+b", "Plan A", "budget", "budget", ...(compact ? ["budget"] : [])])
    await render(compact, 'subject:"Plan A"', false)
    assert.deepEqual(hits(), [])
    await render(compact, "Plan A", false)
    assert.deepEqual(hits(), compact ? ["Plan A", "Plan A", "Plan A"] : ["Plan A", "Plan A"])
  }
})

test("complex From fields use the actual sender instead of an address embedded in the name", async (t) => {
  const root = createRoot(document.getElementById("root"))
  t.after(async () => act(async () => root.unmount()))
  const messages = [
    '"Alias <other@example.org>" <real@example.org>',
    "=?UTF-8?Q?Alias_=3Cother=40example.org=3E?= <real@example.org>",
    "(note <other@example.org>) real@example.org",
    '"Team" <real@example.org>',
  ].map((from, index) => ({
    id: String(index),
    from,
    subject: "Report",
    snippet: "",
    receivedAt: "2026-01-02T00:00:00Z",
  }))
  for (const compact of [false, true]) {
    await act(async () =>
      root.render(
        h(MessageRows, { messages, compact, selectedIds: [], scheduledDraftIds: new Set() })
      )
    )
    const labels = [...document.querySelectorAll("[data-mail-row-id]")].map(
      (row) => row.getAttribute("aria-label").split(" ")[0]
    )
    assert.deepEqual(labels, ["real@example.org", "real@example.org", "real@example.org", "Team"])
  }
})

test("a pending long press cannot open menus on locked results or a replaced row", async (t) => {
  const root = createRoot(document.getElementById("root"))
  t.after(async () => act(async () => root.unmount()))
  const row = {
    id: "mail",
    mailboxId: "box",
    folder: "Inbox",
    from: "team@example.org",
    subject: "Report",
    snippet: "",
    receivedAt: "2026-01-02T00:00:00Z",
  }
  const menus = []
  const opened = []
  const render = (message, pending) =>
    act(async () =>
      root.render(
        h(
          "div",
          { inert: pending },
          h(MessageRows, {
            messages: [message],
            compact: true,
            selectedIds: [],
            scheduledDraftIds: new Set(),
            onLongPressMenu: (x, y, entry) => menus.push([x, y, entry.folder]),
            onSelect: (id) => opened.push(id),
          })
        )
      )
    )
  const touch = (name) =>
    act(async () => {
      const event = new window.Event(name, { bubbles: true, cancelable: true })
      Object.defineProperty(event, "touches", {
        value: name === "touchstart" ? [{ clientX: 20, clientY: 30 }] : [],
      })
      document.querySelector("[data-mail-row-id]").dispatchEvent(event)
    })
  const hold = () => act(async () => new Promise((resolve) => setTimeout(resolve, 530)))
  await render(row, false)
  await touch("touchstart")
  await render(row, true)
  await hold()
  assert.deepEqual(menus, [])
  await touch("touchend")
  await render(row, false)
  await touch("touchstart")
  await render({ ...row, folder: "Trash" }, false)
  await hold()
  assert.deepEqual(menus, [])
  await touch("touchend")
  await touch("touchstart")
  await hold()
  await touch("touchend")
  await click(document.querySelector("[data-mail-row-id]"))
  assert.deepEqual(menus, [[20, 30, "Trash"]])
  assert.deepEqual(opened, [])
})

test("row shortcuts toggle visible ranges without opening messages or taking keys from controls", async (t) => {
  const { toggleMailSelection } = await import("@/lib/mail-selection")
  const root = createRoot(document.getElementById("root"))
  t.after(async () => act(async () => root.unmount()))
  const messages = ["a", "b", "c"].map((id) => ({
    id,
    from: "mail@example.org",
    subject: id,
    snippet: "",
    isRead: false,
    receivedAt: "2026-01-02T00:00:00Z",
  }))
  const visible = new Set(messages.map((row) => row.id))
  const press = (target, key, options) =>
    act(async () => {
      target.focus()
      target.dispatchEvent(
        new window.KeyboardEvent("keydown", { key, cancelable: true, bubbles: true, ...options })
      )
    })
  for (const compact of [false, true]) {
    const opened = []
    let selection = { ids: [] }
    const render = (canOrganize = true, inert = false) =>
      act(async () =>
        root.render(
          h(
            "div",
            { inert },
            h(MessageRows, {
              compact,
              messages,
              selectedIds: selection.ids,
              scheduledDraftIds: new Set(),
              canOrganize,
              onSelect: (id) => opened.push(id),
              onStar: () => {},
              onToggleSelected: (id, checked, extend) => {
                selection = toggleMailSelection(selection, visible, id, checked, extend)
              },
            })
          )
        )
      )
    await render()
    const rows = [...document.querySelectorAll("[data-mail-row-id]")]
    await press(rows[0], "x")
    await render()
    assert.deepEqual(selection.ids, ["a"])
    assert.equal(rows[0].querySelector('[role="checkbox"]').getAttribute("aria-checked"), "true")
    await press(rows[2], " ", { shiftKey: true })
    await render()
    assert.equal(document.activeElement, rows[2])
    assert.deepEqual(selection.ids, ["a", "b", "c"])
    await press(rows[1], "X", { shiftKey: true })
    await render()
    assert.deepEqual(selection.ids, ["c"])
    for (const options of [
      { repeat: true },
      { ctrlKey: true },
      { metaKey: true },
      { altKey: true },
      { isComposing: true },
    ])
      await press(rows[0], "x", options)
    await press(rows[0].querySelector('[role="checkbox"]'), "x")
    await press(rows[0], " ", { ctrlKey: true })
    await render(true, true)
    await press(rows[0], "x")
    await render(false)
    assert.ok(!rows[0].getAttribute("aria-keyshortcuts").includes("Shift+Space"))
    await press(rows[0], "x")
    await press(rows[0], " ", { shiftKey: true })
    assert.deepEqual(selection.ids, ["c"])
    assert.deepEqual(opened, [])
    await press(rows[1], " ")
    await press(rows[0], "Enter")
    assert.deepEqual(opened, ["b", "a"])
  }
})

test("late snippet hits show nearby graphemes while clearing search restores the original preview", async (t) => {
  const root = createRoot(document.getElementById("root"))
  t.after(async () => act(async () => root.unmount()))
  const before = "👩‍💻e\u0301项目进度更新"
  const tail = before + "Plan A 和 Plan A"
  const message = {
    id: "match",
    from: "team@example.org",
    subject: "A very long subject".repeat(10),
    snippet: "例行通知".repeat(20) + tail,
    receivedAt: "2026-01-02T00:00:00Z",
  }
  for (const compact of [false, true]) {
    const render = (searchQuery) =>
      act(async () =>
        root.render(
          h(MessageRows, {
            messages: [message],
            compact,
            searchQuery,
            structuredSearch: true,
            selectedIds: [],
            scheduledDraftIds: new Set(),
          })
        )
      )
    await render('body:"Plan A"')
    const row = document.querySelector("[data-mail-row-id]")
    const previews = new Set([...row.querySelectorAll("mark")].map((mark) => mark.parentElement))
    assert.equal(previews.size, compact ? 2 : 1)
    for (const preview of previews) {
      assert.equal(preview.textContent, "…" + tail)
      assert.deepEqual(
        [...preview.querySelectorAll("mark")].map((mark) => mark.textContent),
        ["Plan A", "Plan A"]
      )
    }
    assert.ok(row.textContent.includes(message.subject))
    for (const query of ['subject:"Plan A"', ""]) {
      await render(query)
      assert.ok(row.textContent.includes(message.snippet))
      assert.equal(row.querySelector("mark"), null)
    }
  }
})

test("both layouts copy a supplied verification code without opening a message with no preview", async (t) => {
  const root = createRoot(document.getElementById("root"))
  t.after(async () => act(async () => root.unmount()))
  const copies = []
  const opened = []
  // Exercise the clipboard fallback used when the secure browser API is unavailable.
  const original = Object.getOwnPropertyDescriptor(document, "execCommand")
  Object.defineProperty(document, "execCommand", {
    configurable: true,
    value(command) {
      assert.equal(command, "copy")
      const field = document.activeElement
      copies.push(field.value.slice(field.selectionStart, field.selectionEnd))
      return true
    },
  })
  t.after(() => {
    if (original) Object.defineProperty(document, "execCommand", original)
    else delete document.execCommand
  })

  for (const compact of [true, false]) {
    const code = compact ? "123-456" : "654321"
    await act(async () =>
      root.render(
        h(MessageRows, {
          messages: [
            {
              id: "code",
              from: "team@example.test",
              subject: "Sign-in",
              snippet: "",
              verificationCode: code,
            },
            { id: "ordinary", from: "team@example.test", subject: "Summary", snippet: "" },
          ],
          compact,
          selectedIds: [],
          scheduledDraftIds: new Set(),
          onSelect: (id) => opened.push(id),
        })
      )
    )
    const buttons = document.querySelectorAll('button[aria-label="复制验证码"]')
    assert.equal(buttons.length, 1)
    const [copy] = buttons
    assert.equal(copy.closest("[data-mail-row-id]").dataset.mailRowId, "code")
    copy.focus()
    await click(copy)
    assert.equal(copy.getAttribute("aria-label"), "已复制")
    assert.equal(document.activeElement, copy)
  }
  assert.deepEqual(copies, ["123-456", "654321"])
  assert.deepEqual(opened, [])
})

test("selecting search results reuses formatted row text and still updates changed hits", async (t) => {
  const root = createRoot(document.getElementById("root"))
  t.after(async () => act(async () => root.unmount()))
  let reads = 0
  const rows = Array.from({ length: 30 }, (_, index) => ({
    id: String(index),
    get from() {
      reads++
      return "Team <team@example.org>"
    },
    subject: "Project " + index,
    snippet: "Budget report for the next quarter. ".repeat(4),
    isRead: false,
    receivedAt: "2026-01-02T00:00:00Z",
  }))
  const checked = rows.map((row) => row.id)
  const scheduledDraftIds = new Set()
  for (const compact of [false, true]) {
    const render = (selectedIds, messages = rows, searchQuery = "Team Project Budget") =>
      act(async () =>
        root.render(
          h(MessageRows, {
            compact,
            messages,
            searchQuery,
            selectedIds,
            scheduledDraftIds,
            canOrganize: true,
          })
        )
      )
    await render([])
    const row = document.querySelector("[data-mail-row-id]")
    const selected = () => row.querySelector('[role="checkbox"]').getAttribute("aria-checked")
    assert.equal(selected(), "false")
    assert.ok(reads > 0)
    reads = 0
    await render(checked)
    assert.equal(selected(), "true")
    assert.equal(reads, 0)
    const changed = { ...rows[0], from: "New <new@example.org>", subject: "Updated" }
    await render(checked, [changed, ...rows.slice(1)], "New Updated")
    assert.deepEqual(
      [...row.querySelectorAll("mark")].map((mark) => mark.textContent),
      ["New", "Updated"]
    )
    await render([], rows, "")
    assert.equal(row.querySelector("mark"), null)
    assert.match(row.getAttribute("aria-label"), /^Team Project 0/)
  }
})

test("only valid local size searches add exact message sizes to both layouts", async (t) => {
  const root = createRoot(document.getElementById("root"))
  t.after(async () => act(async () => root.unmount()))
  const messages = [1048577, 0, -1, undefined, "1024", Infinity].map((sizeBytes, index) => ({
    id: String(index), sizeBytes, from: "sender@example.org", subject: "Report", snippet: "",
    receivedAt: "2026-01-01T00:00:00Z",
  }))
  for (const compact of [true, false]) {
    const render = (searchQuery, structuredSearch = true) =>
      act(async () => root.render(h(MessageRows, {
        compact, messages, searchQuery, structuredSearch, selectedIds: [], scheduledDraftIds: new Set(),
      })))
    for (const query of ['report LARGER:"1 MB"', '-attachment-smaller:20KB report']) {
      await render(query)
      const sizes = document.querySelectorAll('[title^="邮件大小 "]')
      assert.deepEqual([...sizes].map((node) => node.textContent), ["邮件 1.0 MB", "邮件 0 B"])
      const row = sizes[0].closest("[data-mail-row-id]")
      assert.equal(sizes[0].title, "邮件大小 1,048,577 字节")
      assert.ok(row.getAttribute("aria-label").includes(sizes[0].title))
      assert.equal(row.querySelector("mark").textContent, "Report")
    }
    for (const query of ['"larger:1MB"', "smaller:2TB", "subject:larger:1MB", ""]) {
      await render(query)
      assert.equal(document.querySelector('[title^="邮件大小 "]'), null)
    }
    await render("larger:1KB", false)
    assert.equal(document.querySelector('[title^="邮件大小 "]'), null)
  }
})

test("S toggles a focused row once and respects permissions, IME, modifiers and inert lists", async (t) => {
  const root = createRoot(document.getElementById("root"))
  t.after(async () => act(async () => root.unmount()))
  const message = { id: "s", from: "team@example.org", subject: "Report", snippet: "" }
  const calls = []
  const press = async (target, options = {}) => {
    const event = new window.KeyboardEvent("keydown", {
      key: "s", cancelable: true, bubbles: true, ...options,
    })
    await act(async () => target.dispatchEvent(event))
    return event.defaultPrevented
  }
  for (const compact of [false, true]) {
    const render = (canStar, inert = false) => act(async () => root.render(
      h("div", { inert }, h(MessageRows, {
        compact, messages: [message], selectedIds: [], scheduledDraftIds: new Set(),
        canOrganize: false, onSelect: () => calls.push("opened"),
        onStar: canStar ? (item) => calls.push(item.id) : undefined,
      }))
    ))
    await render(true)
    const row = document.querySelector("[data-mail-row-id]")
    row.focus()
    assert.ok(row.getAttribute("aria-keyshortcuts").split(" ").includes("S"))
    for (const props of [
      { ctrlKey: true }, { metaKey: true }, { altKey: true }, { shiftKey: true },
      { keyCode: 229 }, { isComposing: true },
    ]) assert.equal(await press(row, props), false)
    assert.equal(await press(row.querySelector('[aria-label="添加星标"]')), false)
    assert.equal(await press(row, { repeat: true }), true)
    assert.equal(await press(row), true)
    await render(true, true)
    assert.equal(await press(row), false)
    await render(false)
    assert.ok(!row.getAttribute("aria-keyshortcuts").split(" ").includes("S"))
    assert.equal(await press(row), false)
    assert.deepEqual(calls.splice(0), ["s"])
  }
})
