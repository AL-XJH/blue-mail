import { after, test } from "node:test"
import assert from "node:assert/strict"
import { button, click, input } from "./setup.mjs"
import { act, createElement as h, createRef } from "react"
import { createRoot } from "react-dom/client"
const { MailListSearch } = await import("@/components/mail-list-search")
const { MailListScrollArea } = await import("@/components/mail-list-parts")
const { MessageRows } = await import("@/components/mail-message-row")
const { createMailSearch } = await import("@/lib/mail-search")

test("list-only rerenders skip the search field while input and pending changes still reach it", async (t) => {
  const root = createRoot(document.getElementById("root"))
  t.after(async () => act(async () => root.unmount()))
  const search = createMailSearch("")
  const snapshot = t.mock.method(search, "getEditingInput")
  const props = {
    compact: false,
    search,
    inputRef: createRef(),
    filter: "all",
    onFilterChange: () => {},
    attachmentsStoredLocally: true,
  }
  const render = (count, pending = false) =>
    act(async () => root.render(h("div", null, count, h(MailListSearch, { ...props, pending }))))
  await render(0)
  const field = props.inputRef.current
  snapshot.mock.resetCalls()
  for (let i = 1; i <= 10; i++) await render(i)
  assert.equal(snapshot.mock.callCount(), 0)
  await input(field, "example")
  assert.equal(search.getInput(), "example")
  assert.ok(document.querySelector('[aria-label="清除搜索"]'))
  await render(11, true)
  assert.equal(field.getAttribute("aria-busy"), "true")
})

test("arrow keys connect only the current search to ready rows without opening or marking them", async (t) => {
  const root = createRoot(document.getElementById("root"))
  t.after(async () => {
    await act(async () => root.unmount())
  })
  HTMLElement.prototype.scrollIntoView = () => {}
  HTMLElement.prototype.scrollTo = () => {}
  const search = createMailSearch("")
  const inputRef = createRef()
  const opened = []
  const messages = ["a", "b"].map((id) => ({
    id,
    from: "x@example.org",
    subject: id,
    snippet: "",
    isRead: false,
    receivedAt: "2026-01-02T00:00:00Z",
  }))
  const render = (compact, pending) =>
    act(async () =>
      root.render(
        h(
          "div",
          null,
          h("div", { "data-mail-row-id": "other", tabIndex: 0 }),
          h(
            "div",
            { "data-mail-list": true },
            h(MailListSearch, {
              compact,
              pending,
              inputRef,
              search,
              filter: "all",
              onFilterChange: () => {},
              attachmentsStoredLocally: true,
            }),
            h(
              MailListScrollArea,
              { scope: "test", page: 0, pending },
              h(MessageRows, {
                compact,
                messages,
                selectedIds: [],
                scheduledDraftIds: new Set(),
                onSelect: (id) => opened.push(id),
              })
            )
          )
        )
      )
    )
  const press = (key, props) =>
    act(async () => {
      document.activeElement.dispatchEvent(
        new window.KeyboardEvent("keydown", { bubbles: true, cancelable: true, key, ...props })
      )
    })
  for (const compact of [true, false]) {
    await render(compact, false)
    const field = inputRef.current
    field.focus()
    const rows = document.querySelectorAll("[data-mail-list] [data-mail-row-id]")
    await press("ArrowDown", { isComposing: true })
    await press("ArrowDown", { shiftKey: true })
    await input(field, compact ? "one" : "two")
    await press("ArrowDown")
    assert.equal(document.activeElement, field)
    await press("Enter")
    await render(compact, true)
    assert.ok(rows[0].closest("[inert]"))
    await press("ArrowDown")
    assert.equal(document.activeElement, field)
    await render(compact, false)
    assert.ok(!rows[0].closest("[inert]"))
    for (const [key, target] of [
      ["ArrowDown", rows[0]],
      ["ArrowDown", rows[1]],
      ["ArrowUp", rows[0]],
      ["ArrowUp", field],
    ]) {
      await press(key)
      assert.equal(document.activeElement, target)
    }
    assert.deepEqual(opened, [])
  }
})
after(() => window.close())

test("advanced search drafts stay private until apply and never become direct IMAP syntax", async (t) => {
  const root = createRoot(document.getElementById("root"))
  t.after(async () => act(async () => root.unmount()))
  const initial = 'subject:"Plan A" -from:b is:starred'
  const search = createMailSearch(initial)
  const inputRef = createRef()
  const render = (local) =>
    act(async () =>
      root.render(
        h(MailListSearch, {
          compact: true,
          pending: false,
          search,
          inputRef,
          filter: "all",
          onFilterChange: () => {},
          attachmentsStoredLocally: local,
        })
      )
    )
  const open = (options = {}) =>
    act(async () => {
      inputRef.current.focus()
      inputRef.current.dispatchEvent(
        new window.KeyboardEvent("keydown", {
          bubbles: true,
          cancelable: true,
          key: "Enter",
          ctrlKey: true,
          ...options,
        })
      )
    })
  const field = (name) => document.querySelector('input[name="' + name + '"]')
  await render(true)
  await open({ isComposing: true })
  assert.ok(!field("subject"))
  await open()
  assert.equal(field("subject").value, "Plan A")
  assert.equal(field("keywords").value, "-from:b is:starred")
  assert.equal(document.activeElement, field("keywords"))
  await act(async () => {
    const keywords = field("keywords")
    keywords.dispatchEvent(new window.CompositionEvent("compositionstart", { bubbles: true }))
    keywords.dispatchEvent(
      new window.KeyboardEvent("keydown", {
        bubbles: true,
        cancelable: true,
        key: "Escape",
      })
    )
    keywords.form.requestSubmit()
    keywords.dispatchEvent(new window.CompositionEvent("compositionend", { bubbles: true }))
  })
  assert.ok(field("keywords"))
  assert.equal(search.getInput(), initial)
  await input(field("start"), "2026-05-02")
  await input(field("end"), "2026-05-01")
  assert.equal(button("搜索").disabled, true)
  assert.equal(field("end").getAttribute("aria-invalid"), "true")
  await click(button("重置"))
  assert.equal(field("subject").value, "")
  await input(field("body"), "x".repeat(256))
  assert.equal(button("搜索").disabled, true)
  await click(button("取消"))
  assert.equal(search.getInput(), initial)
  assert.equal(search.getRequest(), initial)
  await open({ ctrlKey: false, metaKey: true })
  assert.equal(field("subject").value, "Plan A")
  await input(field("body"), "discard this draft")
  await render(false)
  assert.ok(!field("subject"))
  await input(inputRef.current, "plain phrase")
  await open()
  assert.equal(search.getRequest(), "plain phrase")
  assert.ok(!field("subject"))
  await render(true)
  assert.ok(!field("subject"))
  await open()
  assert.equal(field("body").value, "")
  await click(button("重置"))
  await click(button("搜索"))
  assert.equal(search.getRequest(), "")
})

test("advanced search locates errors off screen and submits separate Cc and Bcc conditions", async (t) => {
  const root = createRoot(document.getElementById("root"))
  t.after(async () => act(async () => root.unmount()))
  const inputRef = createRef()
  const search = createMailSearch('cc:"Blue Team" -bcc:other')
  await act(async () => root.render(h(MailListSearch, {
    compact: true, pending: false, search, inputRef, filter: "all",
    onFilterChange: () => {}, attachmentsStoredLocally: true,
  })))
  await act(async () => {
    inputRef.current.focus()
    inputRef.current.dispatchEvent(
      new window.KeyboardEvent("keydown", { key: "Enter", ctrlKey: true, bubbles: true })
    )
  })
  const field = (name) => document.querySelector('input[name="' + name + '"]')
  assert.equal(field("cc").value, "Blue Team")
  assert.equal(field("keywords").value, "-bcc:other")
  const scrolled = []
  for (const name of ["bcc", "keywords"]) {
    field(name).scrollIntoView = (options) => scrolled.push([name, options.block])
  }
  await input(field("bcc"), 'name" example')
  await click(button("定位条件"))
  assert.equal(document.activeElement, field("bcc"))
  assert.equal(button("搜索").disabled, true)
  await input(field("bcc"), "blue+test@example.org")
  await input(field("attachment-smaller"), "1MB")
  await input(field("keywords"), "a".repeat(250))
  await click(button("定位条件"))
  assert.equal(document.activeElement, field("keywords"))
  assert.deepEqual(scrolled, [["bcc", "center"], ["keywords", "center"]])
  await input(field("keywords"), "-bcc:other")
  assert.equal(button("定位条件"), undefined)
  await click(button("搜索"))
  assert.equal(search.getRequest(), 'cc:"Blue Team" bcc:blue+test@example.org attachment-smaller:1MB -bcc:other')
})
