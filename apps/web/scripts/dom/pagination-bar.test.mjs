import assert from "node:assert/strict"
import { test } from "node:test"
import { button, click, input } from "./setup.mjs"
import { act, createElement as h, Profiler } from "react"
import { createRoot } from "react-dom/client"

const { PaginationBar } = await import("@/components/ui/pagination-bar")

function mount(t) {
  const host = document.getElementById("root")
  const root = createRoot(host)
  t.after(() => act(() => root.unmount()))
  const changes = []
  const commits = []
  const field = () => host.querySelector("input")
  const onRender = () => commits.push(field()?.value)
  const onPageChange = (page) => changes.push(page)
  const render = (page, totalPages = 8, handler = onPageChange) =>
    act(() =>
      root.render(
        h(
          Profiler,
          { id: "pages", onRender },
          h(PaginationBar, { page, totalPages, totalItems: 80, onPageChange: handler })
        )
      )
    )
  return { field, render, changes, commits }
}

test("a page change commits only the new number without remounting the focused field", async (t) => {
  const { field, render, changes, commits } = mount(t)
  await render(1)
  await render(2)
  assert.deepEqual(commits, ["1", "2"])
  const box = field()
  box.focus()
  await input(box, "０４")
  await act(() =>
    box.dispatchEvent(new window.KeyboardEvent("keydown", { key: "Enter", bubbles: true }))
  )
  assert.deepEqual(changes, [4])
  commits.length = 0
  await render(4)
  assert.deepEqual(commits, ["4"])
  assert.equal(document.activeElement, box)
  await input(box, "7")
  commits.length = 0
  await render(5)
  await render(4)
  assert.deepEqual(commits, ["5", "4"])
})

for (const key of ["Enter", "Escape"]) {
  test(`IME candidate ${key} preserves the page draft and default action`, async (t) => {
    const { field, render, changes } = mount(t)
    await render(2)
    const box = field()
    box.focus()
    await input(box, "４")

    const press = async (options = {}) => {
      const event = new window.KeyboardEvent("keydown", {
        key,
        bubbles: true,
        cancelable: true,
        ...options,
      })
      await act(() => {
        box.dispatchEvent(event)
      })
      return event
    }

    for (const options of [{ isComposing: true }, { keyCode: 229 }]) {
      const event = await press(options)
      assert.deepEqual(changes, [])
      assert.equal(box.value, "４")
      assert.equal(event.defaultPrevented, false)
    }

    assert.equal((await press()).defaultPrevented, true)
    assert.deepEqual(changes, key === "Enter" ? [4] : [])
    assert.equal(box.value, key === "Enter" ? "4" : "2")
  })
}

test("polls revalidate the draft and hiding jump clears it, with the latest handler used", async (t) => {
  const { field, render, changes } = mount(t)
  await render(2)
  await input(field(), "6")
  await render(2, 5)
  assert.equal(field().value, "6")
  assert.equal(field().getAttribute("aria-invalid"), "true")
  assert.ok(button("跳转").disabled)
  await render(2, 2)
  assert.equal(field(), null)
  await render(2)
  assert.equal(field().value, "2")
  const next = []
  await render(2, 8, (page) => next.push(page))
  await click(button("下一页"))
  assert.deepEqual(next, [3])
  assert.deepEqual(changes, [])
})

test("first and last page controls use live bounds and never submit the jump draft", async (t) => {
  const { field, render, changes } = mount(t)
  const first = () => document.querySelector('button[aria-label="第一页"]')
  const last = () => document.querySelector('button[aria-label="最后一页"]')
  await render(1)
  assert.ok(first().disabled)
  assert.equal(last().type, "button")
  await click(first())
  await input(field(), "999")
  assert.ok(button("跳转").disabled)
  await render(1, 5)
  await click(last())
  assert.deepEqual(changes, [5])
  await render(5, 5)
  assert.equal(field().value, "5")
  assert.ok(last().disabled)
  await click(last())
  await click(first())
  assert.deepEqual(changes, [5, 1])
  await render(1, 2)
  assert.equal(first(), null)
  assert.equal(last(), null)
  await click(button("下一页"))
  assert.deepEqual(changes, [5, 1, 2])
})
