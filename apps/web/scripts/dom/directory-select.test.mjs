import assert from "node:assert/strict"
import { test } from "node:test"
import { click, input } from "./setup.mjs"
import { act, createElement as h, useState } from "react"
import { createRoot } from "react-dom/client"

const { DirectorySelect } = await import("@/components/ui/directory-select")
const { SelectItem } = await import("@/components/ui/select")
HTMLElement.prototype.scrollIntoView = () => {}
HTMLElement.prototype.hasPointerCapture = () => false

function mount(t) {
  const root = createRoot(document.getElementById("root"))
  t.after(() => act(async () => root.unmount()))
  const changes = []
  const items = [{ id: "alpha" }, { id: "beta" }]
  const render = ({ disabled = false, pending = false, value = "alpha", options = items } = {}) =>
    act(async () =>
      root.render(
        h(
          "form",
          null,
          h(
            "fieldset",
            { disabled: pending },
            h(DirectorySelect, {
              value,
              items: options,
              itemLabel: (item) => item.id,
              disabled,
              placeholder: "Choose",
              onValueChange: (next) => changes.push(next),
            })
          )
        )
      )
    )
  const trigger = () => document.querySelector('[role="combobox"]')
  const list = () => document.querySelector('[role="listbox"]')
  const open = async () => {
    await click(trigger())
    assert.ok(list())
  }
  return { render, changes, trigger, list, open }
}

test("disabling an open directory closes the portal and re-enabling cannot reopen it", async (t) => {
  const { render, changes, open, list } = mount(t)
  await render()
  await open()
  await render({ disabled: true })
  assert.ok(!list())
  await render()
  assert.ok(!list())
  assert.deepEqual(changes, [])
})

test("a pending fieldset cannot accept edits from an already open directory portal", async (t) => {
  const { render, changes, open, list } = mount(t)
  await render()
  await open()
  await render({ pending: true })
  assert.ok(!list())
  assert.deepEqual(changes, [])
  await render()
  assert.ok(!list())
  await open()
  await chooseSecond(list())
  assert.deepEqual(changes, ["beta"])
})

test("a native fieldset lock closes an open directory without another render or input", async (t) => {
  const { render, changes, trigger, open, list } = mount(t)
  await render()
  await open()
  const fieldset = trigger().closest("fieldset")
  await act(async () => {
    fieldset.disabled = true
    assert.equal(trigger().disabled, false)
    assert.equal(trigger().matches(":disabled"), true)
  })
  assert.equal(list(), null)
  await act(async () => {
    fieldset.disabled = false
  })
  assert.equal(list(), null)
  assert.deepEqual(changes, [])
  await open()
  await chooseSecond(list())
  assert.deepEqual(changes, ["beta"])
})

test("a removed selection shows its placeholder until the directory returns without selecting a replacement", async (t) => {
  const { render, changes, trigger } = mount(t)
  await render()
  assert.equal(trigger().textContent, "alpha")
  await render({ options: [{ id: "beta" }] })
  assert.equal(trigger().textContent, "Choose")
  await render()
  assert.equal(trigger().textContent, "alpha")
  assert.deepEqual(changes, [])
})

function chooseSecond(list) {
  return act(async () =>
    list
      .querySelectorAll('[role="option"]')[1]
      .dispatchEvent(
        new window.KeyboardEvent("keydown", { key: "Enter", bubbles: true, cancelable: true })
      )
  )
}

test("tabbing through a closed directory keeps only the selection mounted until typeahead", async (t) => {
  const { render, trigger, list, changes } = mount(t)
  const options = Array.from({ length: 40 }, (_, i) => ({ id: "item-" + i }))
  options.push({ id: "alpha" }, { id: "beta" }, { id: "bravo" })
  await render({ options })
  const button = trigger()
  const nativeValues = () => [...document.querySelector("select").options].map((o) => o.value)
  const key = (key, extra = {}) =>
    act(async () =>
      button.dispatchEvent(
        new window.KeyboardEvent("keydown", { key, bubbles: true, cancelable: true, ...extra })
      )
    )
  await act(async () => button.focus())
  await key("b", { ctrlKey: true })
  await key("Tab")
  await render({ options })
  assert.deepEqual(nativeValues(), ["alpha"])
  assert.deepEqual(changes, [])
  await key("b")
  assert.deepEqual(changes, ["beta"])
  assert.deepEqual(nativeValues().sort(), ["alpha", "beta", "bravo"])
  await render({ options, value: "beta" })
  await key("r")
  assert.deepEqual(changes, ["beta", "bravo"])
  assert.equal(list(), null)
  await render({ options, value: "bravo" })
  await act(async () => button.blur())
  assert.deepEqual(nativeValues(), ["bravo"])
  assert.equal(button.textContent, "bravo")
})

test("typeahead cycles matching labels and bubbles one form change per controlled selection", async (t) => {
  const root = createRoot(document.getElementById("root"))
  t.after(() => act(async () => root.unmount()))
  const items = ["Alpha", "Bravo", "Charlie", "Beta"].map((label, i) => ({ id: String(i), label }))
  const changes = []
  function Form() {
    const [value, setValue] = useState("0")
    return h(
      "form",
      { onChange: (event) => changes.push(event.target.value) },
      h(DirectorySelect, { value, items, itemLabel: (item) => item.label, onValueChange: setValue })
    )
  }
  await act(async () => root.render(h(Form)))
  const button = document.querySelector('[role="combobox"]')
  await act(async () => button.focus())
  for (const label of ["Bravo", "Beta", "Bravo"]) {
    await act(async () =>
      button.dispatchEvent(new window.KeyboardEvent("keydown", { key: "b", bubbles: true }))
    )
    assert.equal(button.textContent, label)
  }
  assert.deepEqual(changes, ["1", "3", "1"])
})

test("closing the keyboard menu restores focus without keeping the directory mounted", async (t) => {
  const { render, trigger, list, changes } = mount(t)
  await render()
  const button = trigger()
  await act(async () => button.focus())
  await act(async () =>
    button.dispatchEvent(new window.KeyboardEvent("keydown", { key: "ArrowDown", bubbles: true }))
  )
  assert.equal(list().querySelectorAll('[role="option"]').length, 2)
  await chooseSecond(list())
  await act(async () => new Promise((resolve) => setTimeout(resolve, 0)))
  assert.equal(list(), null)
  assert.equal(document.activeElement, button)
  assert.deepEqual(changes, ["beta"])
  assert.equal(document.querySelectorAll("select option").length, 1)
})

test("typeahead follows a renamed mailbox while the prefix is being typed", async (t) => {
  const root = createRoot(document.getElementById("root"))
  t.after(() => act(() => root.unmount()))
  const changes = []
  const view = (value, lastLabel) =>
    act(() =>
      root.render(
        h(DirectorySelect, {
          value,
          items: [
            { id: "1", label: "Alpha" },
            { id: "2", label: "Beta" },
            { id: "3", label: lastLabel },
          ],
          itemLabel: (item) => item.label,
          onValueChange: (id) => changes.push(id),
        })
      )
    )
  await view("1", "Bravo")
  const trigger = document.querySelector('[role="combobox"]')
  const type = (key) =>
    act(() => trigger.dispatchEvent(new window.KeyboardEvent("keydown", { key, bubbles: true })))
  await act(() => trigger.focus())
  await type("b")
  assert.deepEqual(changes, ["2"])
  await view("2", "Boston")
  await type("o")
  assert.deepEqual(changes, ["2", "3"])
  assert.equal(document.activeElement, trigger)
})

for (const eventName of ["keydown", "click", "pointerup"]) {
  test("a portal cannot commit after a fieldset lock during " + eventName, async (t) => {
    const { render, open, list, changes } = mount(t)
    await render()
    await open()
    const edits = []
    document
      .querySelector("form")
      .addEventListener("change", (event) => edits.push(event.target.value))
    const item = list().querySelectorAll('[role="option"]')[1]
    list().addEventListener(
      eventName,
      () => {
        document.querySelector("fieldset").disabled = true
      },
      { capture: true, once: true }
    )
    if (eventName === "keydown") await chooseSecond(list())
    else if (eventName === "click") await click(item)
    else {
      await act(async () => {
        for (const name of ["pointerdown", "pointerup"]) {
          const event = new Event(name, { cancelable: true, bubbles: true })
          Object.defineProperty(event, "pointerType", { value: "mouse" })
          item.dispatchEvent(event)
        }
      })
    }
    assert.deepEqual(changes, [])
    assert.deepEqual(edits, [])
    assert.equal(list(), null)
  })
}

test("a closed selection reuses its label but opens with the latest directory and callback", async (t) => {
  const root = createRoot(document.getElementById("root"))
  t.after(() => act(() => root.unmount()))
  const changes = []
  const select = (value) => changes.push(value)
  const render = (suffix, other, onValueChange = select) => act(() => root.render(
    h(DirectorySelect, {
      value: "a",
      items: [{ id: "a", name: "Alpha" }, { id: other, name: other }],
      itemLabel: (item) => item.name + suffix,
      onValueChange,
    })
  ))
  await render("", "Beta")
  const trigger = document.querySelector('[role="combobox"]')
  await render("", "Charlie")
  await click(trigger)
  const list = () => document.querySelector('[role="listbox"]')
  assert.deepEqual([...list().querySelectorAll('[role="option"]')].map((el) => el.textContent), ["Alpha", "Charlie"])
  await chooseSecond(list())
  assert.deepEqual(changes, ["Charlie"])
  await render("!", "Delta", (value) => changes.push(value + "!"))
  assert.equal(trigger.textContent, "Alpha!")
  await click(trigger)
  await chooseSecond(list())
  assert.deepEqual(changes, ["Charlie", "Delta!"])
})

test("input method candidates do not type ahead, open or commit a directory selection", async (t) => {
  const { render, trigger, open, list, changes } = mount(t)
  await render()
  const press = (node, key, options) => act(() => node.dispatchEvent(
    new window.KeyboardEvent("keydown", { key, bubbles: true, cancelable: true, ...options })
  ))
  await act(() => trigger().focus())
  await press(trigger(), "b", { isComposing: true })
  assert.deepEqual(changes, [])
  assert.equal(document.querySelectorAll("select option").length, 1)
  await press(trigger(), "Enter", { keyCode: 229 })
  assert.equal(list(), null)
  await open()
  const second = list().querySelectorAll('[role="option"]')[1]
  await press(second, "Enter", { isComposing: true })
  await press(second, " ", { keyCode: 229 })
  assert.deepEqual(changes, [])
  assert.ok(list())
  await press(second, "Enter")
  assert.deepEqual(changes, ["beta"])
  assert.equal(list(), null)
})

test("an open directory skips unchanged option renders with inline callbacks", async (t) => {
  const root = createRoot(document.getElementById("root"))
  t.after(() => act(() => root.unmount()))
  const originalRender = SelectItem.render
  let itemRenders = 0
  t.mock.method(SelectItem, "render", (props, ref) => {
    itemRenders++
    return originalRender(props, ref)
  })

  const items = Array.from({ length: 100 }, (_, index) => ({
    id: String(index),
    address: "mail" + index + "@example.test",
  }))
  const changes = []
  const render = (revision, suffix = "", directory = items) => act(() => root.render(
    h(DirectorySelect, {
      value: "0",
      items: directory,
      itemLabel: (item) => item.address + (item.id === "1" ? suffix : ""),
      onValueChange: (id) => changes.push([revision, id]),
    })
  ))
  const options = () => [...document.querySelectorAll('[role="option"]')]
  await render(0)
  await click(document.querySelector('[role="combobox"]'))
  assert.equal(options().length, items.length)
  assert.ok(itemRenders >= items.length)
  const focusedOption = document.activeElement
  itemRenders = 0
  for (let revision = 1; revision <= 5; revision++) await render(revision)
  assert.equal(itemRenders, 0)
  assert.equal(document.activeElement, focusedOption)

  await render(6, " (已停用)")
  assert.equal(options()[1].textContent, "mail1@example.test (已停用)")
  await render(7, " (已停用)", [items[0], items[2], items[1], ...items.slice(3)])
  assert.equal(options()[1].textContent, "mail2@example.test")
  assert.equal(options()[2].textContent, "mail1@example.test (已停用)")
  await chooseSecond(document.querySelector('[role="listbox"]'))
  assert.deepEqual(changes, [[7, "2"]])
})

test("active typeahead does not rescan unchanged items with a stable label callback", async (t) => {
  const root = createRoot(document.getElementById("root"))
  t.after(() => act(() => root.unmount()))
  const items = Array.from({ length: 999 }, (_, index) => ({ id: "item-" + index }))
  items.push({ id: "beta" }, { id: "bravo" })
  let labelCalls = 0
  const itemLabel = (item) => {
    labelCalls++
    return item.id
  }
  const changes = []
  const render = (value, revision) => act(() => root.render(h(DirectorySelect, {
    value, items, itemLabel, onValueChange: (id) => changes.push([revision, id]),
  })))
  await render("item-0", 0)
  const trigger = document.querySelector('[role="combobox"]')
  await act(() => trigger.focus())
  const press = (key) => act(() => trigger.dispatchEvent(
    new window.KeyboardEvent("keydown", { key, bubbles: true, cancelable: true })
  ))
  await press("b")
  assert.deepEqual(changes, [[0, "beta"]])
  await render("beta", 1)
  labelCalls = 0
  for (let revision = 2; revision <= 6; revision++) await render("beta", revision)
  assert.equal(labelCalls, 0)
  await press("r")
  assert.deepEqual(changes, [[0, "beta"], [6, "bravo"]])
})

const directory = Array.from({ length: 120 }, (_, index) => ({ id: "box-" + index + "@example.test" }))
const findButton = () => document.querySelector('button[aria-label="搜索选项"]')
const searchInput = () => document.querySelector('[role="dialog"] input')
const results = () => [...document.querySelectorAll('[role="dialog"] button[aria-pressed]')]
const pressKey = (node, key, options = {}) => act(() => node.dispatchEvent(
  new window.KeyboardEvent("keydown", { key, bubbles: true, cancelable: true, ...options })
))

test("directory search reuses normalized labels until the directory changes", async (t) => {
  const root = createRoot(document.getElementById("root"))
  t.after(() => act(() => root.unmount()))
  const items = Array.from({ length: 2000 }, (_, index) => ({ id: "box-" + index, label: "Café dept-" + index }))
  const render = (entries) => act(() => root.render(h(DirectorySelect, {
    items: entries, itemLabel: (item) => item.label, value: "", onValueChange: () => {},
  })))
  const normalize = String.prototype.normalize
  let normalizedLabels = 0
  t.mock.method(String.prototype, "normalize", function (form) {
    if (String(this).startsWith("Café dept-") || String(this).startsWith("Café dept-")) normalizedLabels++
    return normalize.call(this, form)
  })

  await render(items)
  await click(findButton())
  const field = searchInput()
  for (const query of ["ｄｅｐｔ", "dept-1", "dept-18", "dept-180", "ＣＡＦÉ dept-1800"]) await input(field, query)
  t.diagnostic("label normalizations across five searches: " + normalizedLabels)
  assert.equal(normalizedLabels, items.length)
  assert.deepEqual(results().map((result) => result.textContent), ["Café dept-1800"])

  const renamed = items.with(1800, { ...items[1800], label: "Café dept-9000" })
  await render(renamed)
  assert.equal(results().length, 0)
  await input(field, "dept-9000 café")
  assert.deepEqual(results().map((result) => result.textContent), ["Café dept-9000"])
})

test("directory search filters labels locally, keeps form edits separate and respects IME", async (t) => {
  const root = createRoot(document.getElementById("root"))
  t.after(() => act(() => root.unmount()))
  const picks = []
  const edits = []
  function Form() {
    const [value, setValue] = useState(directory[0].id)
    return h("form", { onChange: (event) => edits.push(event.target.value) }, h(DirectorySelect, {
      items: directory,
      itemLabel: (item) => item.id + (item === directory[113] ? "（客服）" : ""),
      value,
      onValueChange: (id) => { picks.push(id); setValue(id) },
    }))
  }
  await act(() => root.render(h(Form)))
  const nativeChanges = []
  document.querySelector("form").addEventListener("change", (event) => {
    nativeChanges.push([event.target.tagName, event.target.value])
  })
  await click(findButton())
  const field = searchInput()
  assert.ok(field)
  assert.equal(document.activeElement, field)
  assert.ok(results().length < directory.length)
  assert.equal(results()[0].getAttribute("aria-pressed"), "true")
  assert.equal(document.querySelectorAll("select option").length, 1)
  await input(field, "missing")
  assert.equal(results().length, 0)
  await pressKey(field, "Enter")
  assert.ok(searchInput())
  await input(field, "客服 ＥＸＡＭＰＬＥ")
  assert.deepEqual(results().map((el) => el.textContent), ["box-113@example.test（客服）"])
  await pressKey(field, "Enter", { isComposing: true })
  await pressKey(field, "Enter", { keyCode: 229 })
  assert.deepEqual(picks, [])
  assert.deepEqual(edits, [])
  await pressKey(field, "Enter")
  assert.deepEqual(picks, [directory[113].id])
  assert.deepEqual(edits, picks)
  assert.equal(searchInput(), null)
  assert.equal(document.querySelector('[role="combobox"]').textContent, "box-113@example.test（客服）")
  await click(findButton())
  assert.equal(searchInput().value, "")
  await input(searchInput(), "box-11")
  await pressKey(searchInput(), "ArrowDown")
  assert.equal(document.activeElement, results()[0])
  await pressKey(document.activeElement, "ArrowDown")
  assert.equal(document.activeElement, results()[1])
  await click(document.activeElement)
  assert.deepEqual(picks, [directory[113].id, directory[110].id])
  assert.deepEqual(edits, picks)
  assert.equal(document.querySelectorAll("select option").length, 1)
  await click(findButton())
  await input(searchInput(), "box-110@")
  await pressKey(searchInput(), "Enter")
  assert.equal(picks.length, 2)
  assert.deepEqual(edits, picks)
  assert.deepEqual(nativeChanges, picks.map((id) => ["SELECT", id]))
})

test("directory search follows live results and blocks selection after a fieldset lock", async (t) => {
  const { render, changes } = mount(t)
  await render()
  assert.equal(findButton(), null)
  await render({ options: directory })
  await click(findButton())
  await input(searchInput(), "box-10@")
  assert.equal(results().length, 1)
  await render({ options: directory.slice(20) })
  assert.equal(results().length, 0)
  await render({ options: directory })
  const fieldset = document.querySelector("fieldset")
  await act(async () => {
    fieldset.disabled = true
    results()[0].click()
  })
  assert.deepEqual(changes, [])
  assert.equal(searchInput(), null)
  await act(async () => { fieldset.disabled = false })
  assert.equal(searchInput(), null)
  await click(findButton())
  await render({ options: directory, disabled: true })
  assert.equal(searchInput(), null)
  assert.ok(findButton().disabled)
})

test("closing search after a directory shrinks returns focus to the surviving combobox", async (t) => {
  const { render, trigger, changes } = mount(t)
  await render({ options: directory })
  await act(() => findButton().focus())
  await click(findButton())
  await render({ options: directory.slice(0, 3) })
  assert.equal(results().length, 3)
  await click(results()[1])
  await act(async () => new Promise((resolve) => setTimeout(resolve, 0)))
  assert.deepEqual(changes, [directory[1].id])
  assert.equal(findButton(), null)
  assert.equal(searchInput(), null)
  assert.ok(document.activeElement === trigger())
})
