import assert from "node:assert/strict"
import { test } from "node:test"
import "../../scripts/dom/setup.mjs"
import { act, createElement } from "react"
import { createRoot } from "react-dom/client"
const { MessageRows } = await import("@/components/mail-message-row")
const { document } = globalThis
const message = {
  id: "one",
  fromName: "财务组",
  from: "A+b@example.org",
  subject: "İ [A+B] <img> [a+b]",
  snippet: "开头".repeat(15) + "🌐九八七六五四三二一[A+b]",
  receivedAt: "2026-01-01T00:00:00Z",
}

for (const compact of [false, true]) {
  test(
    "literal highlights follow settled searches in " + (compact ? "compact" : "split") + " rows",
    async (t) => {
      const container = document.getElementById("root")
      const root = createRoot(container)
      t.after(() => act(async () => root.unmount()))
      const render = (searchTerm, item = message) =>
        act(async () =>
          root.render(
            createElement(MessageRows, {
              compact,
              messages: [item],
              searchTerm,
              selectedIds: [],
              scheduledDraftIds: new Set(),
            })
          )
        )
      const marks = () => [...container.querySelectorAll("mark")].map((node) => node.textContent)
      await render("[a+b]")
      assert.deepEqual(marks().slice(0, 3), ["[A+B]", "[a+b]", "[A+b]"])
      assert.ok(container.textContent.includes("…🌐九八七六五四三二一[A+b]"))
      assert.equal(container.querySelector("img"), null)
      await render("a+b@example.org")
      assert.deepEqual(marks(), [message.from])
      assert.ok(
        container
          .querySelector("[data-mail-row-id]")
          .getAttribute("aria-label")
          .includes(message.from)
      )
      await render(undefined)
      assert.deepEqual(marks(), [])
      assert.ok(container.textContent.includes(message.fromName))
      assert.ok(container.textContent.includes(message.snippet))
      await render("附件名", { ...message, subject: "" })
      assert.ok(container.textContent.includes("(无主题)"))
      await render("a", { ...message, from: "", subject: "a".repeat(5000), snippet: "" })
      assert.equal(marks().length, 12)
      assert.ok(container.textContent.includes("a".repeat(5000)))
    }
  )
}

test("pending results stay mounted but inert, and only a new request resets the page and selection", async (t) => {
  const { useSyncExternalStore } = await import("react")
  const { MailListScrollArea } = await import("@/components/mail-list-parts")
  const { createMailSearch } = await import("@/lib/mail-search")
  const { useMailListPage } = await import("@/lib/mail-list-page")
  const { window } = globalThis
  window.HTMLElement.prototype.scrollTo = () => {}
  const container = document.getElementById("root")
  const root = createRoot(container)
  t.after(() => act(async () => root.unmount()))
  const search = createMailSearch("first")
  let state
  function List({ placeholder }) {
    const term = useSyncExternalStore(search.subscribe, search.getRequest)
    const input = useSyncExternalStore(search.subscribe, search.getListInput)
    state = useMailListPage(term)
    return createElement(
      MailListScrollArea,
      { scope: term, page: state.messagePageIndex, busy: placeholder || input !== term },
      createElement(MessageRows, {
        messages: [message],
        selectedIds: state.selection.ids,
        scheduledDraftIds: new Set(),
        canOrganize: true,
      })
    )
  }
  const render = (placeholder) => act(async () => root.render(createElement(List, { placeholder })))
  await render(false)
  const selected = { ids: [message.id], anchor: message.id }
  await act(async () => {
    state.setMessagePageIndex(2)
    state.setSelection(selected)
  })
  const row = container.querySelector("[data-mail-row-id]")
  const star = row.querySelector('[aria-label="添加星标"]')
  await act(async () => search.setComposition("firstpin"))
  assert.ok(star.closest("[inert]"))
  assert.ok(row.closest('[aria-busy="true"]'))
  await act(async () => search.cancelComposition())
  await act(async () => search.setInput("other"))
  assert.ok(row.closest("[inert]"))
  await act(async () => search.setInput(" first "))
  assert.equal(row.closest("[inert]"), null)
  assert.equal(state.messagePageIndex, 2)
  assert.equal(state.selection, selected)
  await render(true)
  await act(async () => search.setInput("next", true))
  assert.equal(state.messagePageIndex, 0)
  assert.deepEqual(state.selection, { ids: [] })
  assert.ok(row.closest("[inert]"))
  await render(false)
  assert.equal(container.querySelector("[data-mail-row-id]"), row)
  assert.equal(star.closest("[inert]"), null)
})

test("only a completed click and a successful clipboard write confirm copying the code", async (t) => {
  const { window, navigator } = globalThis
  const container = document.getElementById("root")
  const root = createRoot(container)
  const requests = []
  Object.defineProperty(window, "isSecureContext", { value: true, configurable: true })
  const original = Object.getOwnPropertyDescriptor(navigator, "clipboard")
  Object.defineProperty(navigator, "clipboard", {
    configurable: true,
    value: {
      writeText: (text) =>
        new Promise((resolve, reject) => requests.push({ text, resolve, reject })),
    },
  })
  t.after(async () => {
    await act(async () => root.unmount())
    if (original) Object.defineProperty(navigator, "clipboard", original)
    else delete navigator.clipboard
    delete window.isSecureContext
  })
  let opens = 0
  const render = (code) =>
    act(async () =>
      root.render(
        createElement(MessageRows, {
          messages: [{ ...message, verificationCode: code }],
          selectedIds: [],
          scheduledDraftIds: new Set(),
          onSelect: () => opens++,
        })
      )
    )
  await render("123456")
  const chip = container.querySelector('[aria-label="复制验证码"]')
  const click = () => act(async () => chip.click())
  await act(async () => {
    chip.dispatchEvent(new window.MouseEvent("pointerdown", { bubbles: true, button: 0 }))
    chip.dispatchEvent(new window.MouseEvent("pointercancel", { bubbles: true }))
  })
  assert.equal(requests.length, 0)
  await click()
  assert.equal(requests[0].text, "123456")
  assert.equal(chip.dataset.copied, undefined)
  await act(async () => requests[0].reject(new Error("denied")))
  assert.equal(chip.getAttribute("aria-label"), "复制验证码")
  await click()
  await click()
  await act(async () => requests[2].reject(new Error("denied")))
  await act(async () => requests[1].resolve())
  assert.equal(chip.dataset.copied, undefined)
  await click()
  await act(async () => requests[3].resolve())
  assert.equal(chip.getAttribute("aria-label"), "已复制")
  await click()
  await render("765432")
  await act(async () => requests[4].resolve())
  assert.equal(container.querySelector("[data-copied]"), null)
  assert.equal(opens, 0)
})

test("search and result keyboard navigation stays local and never opens or marks a message", async (t) => {
  const { window } = globalThis
  const { MailListSearch } = await import("@/components/mail-list-search")
  const { createMailSearch } = await import("@/lib/mail-search")
  const root = createRoot(document.getElementById("root"))
  t.after(() => act(async () => root.unmount()))
  const search = createMailSearch("first")
  const inputRef = { current: null }
  let opened = 0
  window.HTMLElement.prototype.scrollIntoView = () => {}
  const render = (busy) =>
    act(async () =>
      root.render(
        createElement(
          "div",
          null,
          createElement("div", { "data-mail-row-id": "outside", tabIndex: 0 }),
          createElement(
            "div",
            { "data-mail-list": true },
            createElement(MailListSearch, { inputRef, search, filter: "all" }),
            createElement(
              "div",
              { inert: busy },
              createElement(MessageRows, {
                messages: [message, { ...message, id: "two" }],
                selectedIds: [],
                scheduledDraftIds: new Set(),
                onSelect: () => opened++,
              })
            )
          )
        )
      )
    )
  await render(true)
  const field = inputRef.current
  field.focus()
  const key = (key, options = {}) =>
    act(async () => {
      document.activeElement.dispatchEvent(
        new window.KeyboardEvent("keydown", { key, bubbles: true, cancelable: true, ...options })
      )
    })
  await key("ArrowDown")
  assert.equal(document.activeElement, field)
  await render(false)
  await key("ArrowDown", { isComposing: true })
  await key("ArrowDown", { shiftKey: true })
  await act(async () => search.setInput("pending"))
  await key("ArrowDown")
  assert.equal(document.activeElement, field)
  await act(async () => search.setInput("first", true))
  await key("ArrowDown")
  assert.equal(document.activeElement.dataset.mailRowId, "one")
  await key("ArrowUp")
  assert.equal(document.activeElement, field)
  await key("ArrowDown")
  await key("ArrowDown")
  await key("/", { ctrlKey: true })
  assert.equal(document.activeElement.dataset.mailRowId, "two")
  await key("/")
  assert.equal(document.activeElement, field)
  assert.equal(field.selectionStart, 0)
  assert.equal(field.selectionEnd, 5)
  assert.equal(opened, 0)
})
