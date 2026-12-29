import assert from "node:assert/strict"
import { test } from "node:test"
import "./setup.mjs"
import { copyToClipboard } from "../../src/lib/clipboard.ts"

test("a blocked clipboard getter or write resolves false without retrying the copy", async (t) => {
  const original = Object.getOwnPropertyDescriptor(navigator, "clipboard")
  t.after(() => {
    if (original) Object.defineProperty(navigator, "clipboard", original)
    else delete navigator.clipboard
  })
  window.isSecureContext = true
  let attempts = 0
  document.execCommand = () => {
    attempts++
    return true
  }
  const denied = () => {
    throw new DOMException("Denied", "NotAllowedError")
  }
  Object.defineProperty(navigator, "clipboard", { configurable: true, get: denied })
  assert.equal(await copyToClipboard("test"), false)
  Object.defineProperty(navigator, "clipboard", {
    configurable: true,
    value: { writeText: async () => denied() },
  })
  assert.equal(await copyToClipboard("test"), false)
  assert.equal(attempts, 0)
})

test("legacy copy respects dialog focus and preserves the editor selection even on failure", async () => {
  window.isSecureContext = false
  const dialog = document.createElement("div")
  dialog.setAttribute("role", "dialog")
  const editor = document.createElement("div")
  editor.tabIndex = 0
  editor.textContent = "selected content"
  dialog.appendChild(editor)
  document.body.appendChild(dialog)
  editor.focus()
  const selection = window.getSelection()
  selection.setBaseAndExtent(editor.firstChild, 8, editor.firstChild, 0)
  for (const success of [true, false]) {
    let copied
    document.execCommand = (action) => {
      const area = document.activeElement
      copied = [
        action,
        dialog.contains(area),
        area.value.slice(area.selectionStart, area.selectionEnd),
      ]
      selection.removeAllRanges()
      if (!success) throw new Error("unavailable")
      return true
    }
    assert.equal(await copyToClipboard("test"), success)
    assert.deepEqual(copied, ["copy", true, "test"])
    assert.equal(dialog.querySelector("textarea"), null)
    assert.equal(document.activeElement, editor)
    assert.equal(selection.toString(), "selected")
    assert.equal(selection.anchorOffset, 8)
  }
})

test("legacy copy keeps a collapsed editing caret but never takes back transferred focus", async (t) => {
  window.isSecureContext = false
  const editor = document.createElement("div")
  editor.setAttribute("contenteditable", "true")
  editor.textContent = "draft text"
  const next = document.createElement("button")
  document.body.append(editor, next)
  t.after(() => {
    editor.remove()
    next.remove()
  })
  editor.focus()
  const selection = document.getSelection()
  selection.collapse(editor.firstChild, 3)
  document.execCommand = () => {
    selection.removeAllRanges()
    return true
  }
  assert.equal(await copyToClipboard("test"), true)
  assert.equal(document.activeElement, editor)
  assert.equal(selection.anchorNode, editor.firstChild)
  assert.equal(selection.anchorOffset, 3)
  assert.ok(selection.isCollapsed)
  document.execCommand = () => {
    next.focus()
    selection.removeAllRanges()
    return true
  }
  assert.equal(await copyToClipboard("test"), true)
  assert.equal(document.activeElement, next)
  assert.equal(selection.rangeCount, 0)
})

test("an unavailable selection API does not prevent copying with a textarea", async (t) => {
  window.isSecureContext = false
  t.mock.method(document, "getSelection", () => {
    throw new DOMException("Unavailable")
  })
  document.execCommand = () => document.activeElement.value === "test"
  assert.equal(await copyToClipboard("test"), true)
  assert.equal(document.querySelector("textarea"), null)
})

test("legacy copy restores input and textarea ranges even when refocusing selects everything", async (t) => {
  window.isSecureContext = false
  for (const tag of ["input", "textarea"]) {
    const editor = document.createElement(tag)
    editor.value = "draft text"
    document.body.appendChild(editor)
    t.after(() => editor.remove())
    editor.addEventListener("focus", () => editor.select())
    editor.focus()
    editor.setSelectionRange(2, 5, "backward")
    document.execCommand = () => true
    assert.equal(await copyToClipboard("copy"), true)
    assert.equal(document.activeElement, editor)
    assert.deepEqual([editor.selectionStart, editor.selectionEnd, editor.selectionDirection], [2, 5, "backward"])
  }
})

test("a partial fallback selection cannot copy an incomplete value or report success", async (t) => {
  window.isSecureContext = false
  const prototype = window.HTMLTextAreaElement.prototype
  const setRange = prototype.setSelectionRange
  t.mock.method(prototype, "setSelectionRange", function () { setRange.call(this, 0, 1) })
  document.execCommand = t.mock.fn(() => true)
  assert.equal(await copyToClipboard("whole value"), false)
  assert.equal(document.execCommand.mock.callCount(), 0)
  assert.equal(document.querySelector("textarea"), null)
})
