import assert from "node:assert/strict"
import { test } from "node:test"
import "./setup.mjs"
import { formHasUnsavedChanges } from "../../src/lib/form-dirty.ts"

for (const name of ["HTMLTextAreaElement", "HTMLSelectElement"]) globalThis[name] = window[name]

function mount(content) {
  document.body.innerHTML = "<form>" + content + "</form>"
  const form = document.querySelector("form")
  for (const element of form.elements)
    Object.defineProperty(element, "offsetParent", { value: form })
  return form
}

test("implicit and conflicting single-select defaults match native form reset", () => {
  for (const options of [
    "<option disabled>Choose</option><option>A</option><option>B</option>",
    "<optgroup disabled><option>A</option></optgroup><option>B</option><option>C</option>",
    "<option selected>A</option><option selected>B</option><option>C</option>",
  ]) {
    const form = mount('<select name="choice">' + options + "</select>")
    const select = form.elements[0]
    assert.equal(formHasUnsavedChanges(form), false)
    select.selectedIndex = 2
    assert.equal(formHasUnsavedChanges(form), true)
    form.reset()
    assert.equal(formHasUnsavedChanges(form), false)
  }
})

test("a listbox or multiple select with no selected attribute starts empty", () => {
  for (const attributes of ['size="2"', "multiple"]) {
    const form = mount(
      '<select name="choice" ' + attributes + "><option>A</option><option>B</option></select>"
    )
    assert.equal(formHasUnsavedChanges(form), false)
    form.elements[0].options[0].selected = true
    assert.equal(formHasUnsavedChanges(form), true)
  }
})

test("a disabled fieldset suppresses dirty controls except within its first legend", () => {
  const form = mount(
    '<fieldset disabled><legend><input name="title"></legend><input name="child"></fieldset>'
  )
  form.elements.namedItem("child").value = "changed"
  assert.equal(formHasUnsavedChanges(form), false)
  form.elements.namedItem("title").value = "changed"
  assert.equal(formHasUnsavedChanges(form), true)
})
