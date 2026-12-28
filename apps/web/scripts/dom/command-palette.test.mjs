import { test } from "node:test"
import assert from "node:assert/strict"
import { setTimeout as delay } from "node:timers/promises"
import { click, input } from "./setup.mjs"
import { act, createElement as h, StrictMode } from "react"
import { createRoot } from "react-dom/client"
import { MemoryRouter, useLocation } from "react-router-dom"

const { CommandPalette } = await import("@/components/command-palette")
const search = () => document.querySelector('[role="combobox"]')
const active = () => document.getElementById(search().getAttribute("aria-activedescendant"))
const trigger = () => document.querySelector('[aria-label="命令面板"]')
const folder = (name, label = name) => ({ type: "folder", key: name, folderName: name, label })
const items = [folder("Inbox", "收件箱"), folder("June <em>"), folder("Sent", "已发送")]

async function key(key, options = {}, target = document.activeElement) {
  const event = new window.KeyboardEvent("keydown", {
    key,
    bubbles: true,
    cancelable: true,
    ...options,
  })
  await act(async () => {
    target.dispatchEvent(event)
  })
  return event.defaultPrevented
}

function Path() {
  return h("output", null, useLocation().pathname)
}

async function mount(t, props, path = "/") {
  const root = createRoot(document.getElementById("root"))
  const render = (next) =>
    act(async () =>
      root.render(
        h(
          StrictMode,
          null,
          h(MemoryRouter, { initialEntries: [path] }, h(CommandPalette, next), h(Path))
        )
      )
    )
  t.after(async () => {
    await act(async () => root.unmount())
    await act(async () => delay(5))
  })
  await render(props)
  return render
}

test("Ctrl/Cmd+K, IME, wraparound, filtering, folder activation and focus restoration", async (t) => {
  const onOpen = t.mock.fn()
  const onCompose = t.mock.fn()
  await mount(t, { trigger: "sidebar", mail: { items, onOpen, onCompose } })
  trigger().focus()
  assert.ok(await key("k", { ctrlKey: true }))
  assert.ok(search())
  assert.ok(document.activeElement === search())
  assert.ok(active().textContent.includes("写邮件"))
  await key("ArrowUp")
  assert.ok(active().textContent.includes("已发送"))
  await key("ArrowDown")
  assert.ok(active().textContent.includes("写邮件"))
  await input(search(), "june")
  assert.ok(active().textContent.includes("June <em>"))
  assert.equal(active().querySelector("em"), null)
  await key("Enter", { isComposing: true })
  await key("Enter", { keyCode: 229 })
  await key("Enter", { repeat: true })
  await key("Escape", { isComposing: true })
  assert.ok(search())
  assert.equal(onOpen.mock.callCount(), 0)
  await input(search(), "not found")
  assert.equal(active(), null)
  assert.ok(document.querySelector('[role="status"]'))
  await key("ArrowUp")
  await key("Enter")
  assert.ok(search())
  await input(search(), "inbox")
  assert.equal(active().textContent, "收件箱")
  await key("Enter")
  assert.equal(onOpen.mock.calls[0].arguments[0], items[0])
  assert.equal(search(), null)
  await act(async () => delay(10))
  assert.ok(document.activeElement === trigger())
  assert.ok(await key("K", { metaKey: true }))
  assert.equal(search().value, "")
  await input(search(), "写信")
  await click(active())
  assert.equal(onCompose.mock.callCount(), 1)
  assert.equal(onOpen.mock.callCount(), 1)
})

test("live sidebar updates keep the selected identity and never execute a removed entry", async (t) => {
  const onOpen = t.mock.fn()
  const props = (items) => ({ trigger: "icon", mail: { items, onOpen } })
  const render = await mount(t, props(items))
  await click(trigger())
  await input(search(), "folder")
  await key("ArrowDown")
  await render(props([items[1], items[2]]))
  assert.ok(active().textContent.includes("June"))
  await render(props([items[2]]))
  assert.equal(active(), null)
  await key("Enter")
  assert.equal(onOpen.mock.callCount(), 0)
  await key("ArrowDown")
  await key("Enter")
  assert.equal(onOpen.mock.calls[0].arguments[0], items[2])
})

test("route commands navigate to settings and back to mail without mail-only actions", async (t) => {
  await mount(t, {}, "/admin")
  await key("k", { metaKey: true })
  await input(search(), "compose")
  assert.equal(active(), null)
  await input(search(), "设置")
  await key("Enter")
  assert.equal(document.querySelector("output").textContent, "/profile")
  await key("k", { ctrlKey: true })
  await input(search(), "settings")
  assert.equal(active(), null)
  await input(search(), "邮箱")
  await key("Enter")
  assert.equal(document.querySelector("output").textContent, "/")
})

test("shortcuts leave editing surfaces, overlays and other key bindings alone", async (t) => {
  const render = await mount(t, { trigger: "icon" })
  for (const html of [
    "<input>",
    "<textarea></textarea>",
    "<select></select>",
    '<div role="textbox"></div>',
    '<div contenteditable="true"><span></span></div>',
    '<div role="combobox"></div>',
  ]) {
    const editor = document.createElement("div")
    editor.innerHTML = html
    document.body.append(editor)
    const target = editor.querySelector("span") ?? editor.firstChild
    assert.equal(await key("k", { ctrlKey: true }, target), false)
    editor.remove()
  }
  for (const role of ["menu", "dialog", "alertdialog"]) {
    const overlay = document.createElement("div")
    overlay.setAttribute("role", role)
    document.body.append(overlay)
    assert.equal(await key("k", { metaKey: true }), false)
    overlay.remove()
  }
  for (const extra of [
    { shiftKey: true },
    { altKey: true },
    { metaKey: true },
    { keyCode: 229 },
    { isComposing: true },
  ]) {
    assert.equal(await key("k", { ctrlKey: true, ...extra }), false)
  }
  await key("k", { ctrlKey: true, repeat: true })
  assert.equal(search(), null)
  await key("k", { ctrlKey: true })
  await key("k", { ctrlKey: true, repeat: true })
  assert.ok(search())
  await key("k", { ctrlKey: true })
  assert.equal(search(), null)
  await render({ disabled: true })
  assert.equal(await key("k", { ctrlKey: true }), false)
})

test("single keys respect mounted search inputs, composing, repeats and current permissions", async (t) => {
  const onCompose = t.mock.fn()
  const searchInput = { current: document.createElement("input") }
  const field = searchInput.current
  field.value = "previous query"
  document.body.append(field)
  t.after(() => field.remove())
  const render = await mount(t, { mail: { items, searchInput, onCompose } })
  assert.equal(await key("C", { shiftKey: true }), false)
  assert.equal(await key("c", { ctrlKey: true }), false)
  assert.equal(await key("c", { isComposing: true }), false)
  assert.equal(await key("c", { altKey: true }), false)
  assert.ok(await key("c"))
  assert.ok(await key("c", { repeat: true }))
  assert.equal(onCompose.mock.callCount(), 1)
  assert.ok(await key("/"))
  assert.ok(document.activeElement === field)
  assert.equal(field.selectionStart, 0)
  assert.equal(field.selectionEnd, field.value.length)
  for (const k of ["?", "c", "/"]) assert.equal(await key(k), false)
  assert.equal(onCompose.mock.callCount(), 1)
  field.blur()
  searchInput.current = null
  await render({ mail: { items, searchInput } })
  assert.equal(await key("c"), false)
  assert.equal(await key("/"), false)
  assert.ok(await key("?", { shiftKey: true }))
  const dialog = document.querySelector('[role="dialog"]')
  assert.ok(dialog.textContent.includes("快捷键帮助"))
  assert.ok(!dialog.textContent.includes("写邮件"))
  assert.ok(!dialog.textContent.includes("搜索邮件"))
  await key("k", { ctrlKey: true })
  assert.ok(document.activeElement === search())
  await input(search(), "compose")
  assert.equal(active(), null)
})

test("help opens by key, command or button, preserves the opt-out across remounts and restores focus", async (t) => {
  const props = { trigger: "icon", mail: { items, onCompose: t.mock.fn() } }
  const render = await mount(t, props)
  t.after(() => window.localStorage.clear())
  const toggle = () => document.querySelector('[role="switch"]')
  const back = () => document.querySelector('[aria-label="返回命令面板"]')
  trigger().focus()
  await key("?")
  assert.ok(document.activeElement === back())
  assert.equal(toggle().getAttribute("aria-checked"), "true")
  await click(toggle())
  assert.equal(toggle().getAttribute("aria-checked"), "false")
  await key("Escape")
  await act(async () => delay(10))
  assert.ok(document.activeElement === trigger())
  await render({ key: "new", ...props })
  assert.equal(await key("c"), false)
  assert.equal(await key("?"), false)
  await key("k", { metaKey: true })
  await input(search(), "help")
  await key("Enter")
  assert.equal(toggle().getAttribute("aria-checked"), "false")
  assert.ok(document.activeElement === back())
  await click(toggle())
  await click(back())
  assert.ok(document.activeElement === search())
  const button = [...document.querySelectorAll("button")].find(
    (b) => b.textContent.trim() === "快捷键"
  )
  await click(button)
  assert.ok(document.activeElement === back())
  await key("Escape")
  assert.ok(await key("c"))
  assert.equal(props.mail.onCompose.mock.callCount(), 1)
})

test("opening the composer dismisses both palette views and invalidates pending commands", async (t) => {
  const onCompose = t.mock.fn()
  const props = { trigger: "icon", mail: { items, onCompose } }
  const render = await mount(t, props)
  await key("k", { ctrlKey: true })
  await input(search(), "compose")
  assert.ok(active())
  await render({ ...props, disabled: true })
  await key("Enter")
  assert.equal(onCompose.mock.callCount(), 0)
  assert.equal(search(), null)
  assert.equal(trigger().disabled, true)
  await render(props)
  assert.equal(search(), null)
  await key("?")
  assert.ok(document.querySelector('[role="switch"]'))
  await render({ ...props, disabled: true })
  assert.equal(document.querySelector('[role="dialog"]'), null)
  await render(props)
  assert.equal(document.querySelector('[role="dialog"]'), null)
  await key("k", { metaKey: true })
  assert.equal(search().value, "")
})
