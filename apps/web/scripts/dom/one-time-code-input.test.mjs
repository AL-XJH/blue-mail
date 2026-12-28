import assert from "node:assert/strict"
import { test } from "node:test"
import { input } from "./setup.mjs"
import { act, createElement as h, useState } from "react"
import { createRoot } from "react-dom/client"

const { OneTimeCodeInput } = await import("@/components/ui/one-time-code-input")

function mount(t) {
  const root = createRoot(document.getElementById("root"))
  t.after(() => act(() => root.unmount()))
  return async (element) => {
    await act(() => root.render(element))
    return document.querySelector("input")
  }
}

async function paste(field, value) {
  const event = new Event("paste", { bubbles: true, cancelable: true })
  Object.defineProperty(event, "clipboardData", { value: { getData: () => value } })
  await act(() => field.dispatchEvent(event))
  assert.ok(event.defaultPrevented)
}

test("paste and immediate clear notify the field and form once for each change", async (t) => {
  const changes = []
  const edits = []
  const field = await mount(t)(
    h(
      "form",
      { onChange: (event) => edits.push(event.target.value) },
      h(OneTimeCodeInput, { name: "code", onValueChange: (code) => changes.push(code) })
    )
  )
  await paste(field, "０１２ ３４５")
  assert.equal(new window.FormData(field.form).get("code"), "012345")
  await input(field, "")
  assert.deepEqual(changes, ["012345", ""])
  assert.deepEqual(edits, changes)
})

test("controlled paste respects a rejected edit and replaces the correct range", async (t) => {
  const changes = []
  function Form() {
    const [value, setValue] = useState("1234")
    return h(OneTimeCodeInput, {
      value,
      onValueChange(code) {
        changes.push(code)
        if (code.length === 6) setValue(code)
      },
    })
  }
  const field = await mount(t)(h(Form))
  field.setSelectionRange(1, 3)
  await paste(field, "8")
  assert.equal(field.value, "1234")
  field.setSelectionRange(1, 3)
  await paste(field, "56-78")
  assert.equal(field.value, "156784")
  assert.equal(field.selectionStart, 5)
  await paste(field, "987 654")
  assert.equal(field.value, "987654")
  assert.deepEqual(changes, ["184", "156784", "987654"])
})

test("blocked, oversized and disabled paste leave the existing value intact", async (t) => {
  const changes = []
  const field = await mount(t)(
    h("fieldset", null, h(OneTimeCodeInput, { onValueChange: (code) => changes.push(code) }))
  )
  await input(field, "1234")
  const event = new Event("paste", { bubbles: true, cancelable: true })
  await act(() => field.dispatchEvent(event))
  await paste(field, "1234567")
  field.parentElement.disabled = true
  await paste(field, "567890")
  assert.equal(field.value, "1234")
  assert.deepEqual(changes, ["1234"])
})

test("localized digits and grouped codes submit as six ASCII digits", async (t) => {
  const changes = []
  const field = await mount(t)(
    h(
      "form",
      null,
      h(OneTimeCodeInput, { name: "code", required: true, onValueChange: (code) => changes.push(code) })
    )
  )
  await input(field, "٠١٢٣٤٥")
  assert.equal(field.value, "012345")
  assert.ok(field.form.checkValidity())
  assert.equal(new window.FormData(field.form).get("code"), "012345")

  await paste(field, "۰۰۷‑۸۹۱")
  assert.equal(field.value, "007891")
  assert.ok(field.form.checkValidity())
  assert.equal(new window.FormData(field.form).get("code"), "007891")

  await paste(field, "code: 123456")
  await paste(field, "۱۲۳۴۵۶۷")
  assert.deepEqual(changes, ["012345", "007891"])
  assert.equal(field.value, "007891")
})

test("normalizing a middle edit preserves the insertion point and selected digits", async (t) => {
  const changes = []
  function Form() {
    const [value, setValue] = useState("1245")
    return h(OneTimeCodeInput, { value, onValueChange: (code) => {
      changes.push(code)
      setValue(code)
    } })
  }
  const field = await mount(t)(h(Form))
  const edit = (text, start, end = start) => act(async () => {
    Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value").set.call(field, text)
    field.setSelectionRange(start, end, "backward")
    field.dispatchEvent(new Event("input", { bubbles: true }))
  })
  await edit("12３45", 3)
  assert.equal(field.value, "12345")
  assert.equal(field.selectionStart, 3)
  await edit("１-２345", 2, 4)
  assert.equal(field.value.slice(field.selectionStart, field.selectionEnd), "23")
  assert.equal(field.selectionDirection, "backward")
  await paste(field, "78")
  assert.equal(field.value, "17845")
  assert.deepEqual(changes, ["12345", "12345", "17845"])
})
