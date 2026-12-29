import assert from "node:assert/strict"
import { test } from "node:test"
import { input } from "./setup.mjs"
import { act, createElement, Profiler, useState } from "react"
import { createRoot } from "react-dom/client"
const { RecipientInput } = await import("@/components/recipient-input")

const alice = { id: "alice", name: "Alice", email: "alice@example.org" }
const alex = { id: "alex", name: "Alex", email: "alex@example.org" }
const alan = { id: "alan", name: "Alan", email: "alan@example.org" }

async function mount(t, onRender) {
  const root = createRoot(document.getElementById("root"))
  t.after(async () => {
    await act(async () => root.unmount())
  })
  const parentKey = t.mock.fn()
  function Form({ contacts }) {
    const [value, setValue] = useState("")
    return createElement(
      "form",
      { onKeyDown: parentKey },
      createElement(RecipientInput, { contacts, value, onChange: setValue })
    )
  }
  const render = (contacts) =>
    act(async () => {
      const form = createElement(Form, { contacts })
      root.render(onRender ? createElement(Profiler, { id: "recipient", onRender }, form) : form)
    })
  await render([alice, alex])
  const field = document.querySelector('input[role="combobox"]')
  await act(async () => field.focus())
  await input(field, "al")
  const key = (key, options) =>
    act(async () => {
      field.dispatchEvent(
        new window.KeyboardEvent("keydown", { key, bubbles: true, cancelable: true, ...options })
      )
    })
  return { field, render, key, parentKey }
}

test("IME completion cannot commit a contact or pass Enter to the compose shortcut", async (t) => {
  const { field, key, parentKey } = await mount(t)
  assert.equal(field.getAttribute("aria-expanded"), "true")
  await key("Enter", { keyCode: 229 })
  assert.equal(field.value, "al")
  await act(async () => {
    field.dispatchEvent(new window.CompositionEvent("compositionstart", { bubbles: true }))
  })
  await key("Enter", { ctrlKey: true })
  assert.equal(parentKey.mock.callCount(), 0)
  await act(async () => {
    field.dispatchEvent(new window.CompositionEvent("compositionend", { bubbles: true }))
  })
  await key("Enter")
  assert.equal(field.value, "Alex <alex@example.org>, ")
})

test("contact refresh keeps keyboard selection on the same address when the order changes", async (t) => {
  const { field, render, key } = await mount(t)
  await key("ArrowDown")
  const active = () =>
    document.getElementById(field.getAttribute("aria-activedescendant")).textContent
  assert.ok(active().includes(alice.email))
  await render([alan, alex, { ...alice }])
  assert.ok(active().includes(alice.email))
  await key("Enter")
  assert.equal(field.value, "Alice <alice@example.org>, ")
})

test("a removed suggestion cannot be replaced by the next contact on Enter", async (t) => {
  const { field, render, key } = await mount(t)
  await key("ArrowDown")
  await render([alan, alex])
  assert.equal(field.getAttribute("aria-expanded"), "false")
  await key("Enter")
  assert.equal(field.value, "al")
  await key("ArrowUp")
  await key("Enter")
  assert.equal(field.value, "Alex <alex@example.org>, ")
})

test("refresh between press and click cannot redirect a contact selection to a changed address", async (t) => {
  const { field, render } = await mount(t)
  const option = [...document.querySelectorAll('[role="option"]')].find((node) =>
    node.textContent.includes(alex.email)
  )
  await act(async () => {
    option.dispatchEvent(new window.MouseEvent("mousedown", { bubbles: true, cancelable: true }))
  })
  // The old address still exists under a second contact so the list stays open.
  await render([{ ...alex, email: "alexander@example.org" }, { ...alex, id: "other" }, alice])
  await act(async () => option.click())
  assert.equal(field.value, "al")
  const current = [...document.querySelectorAll('[role="option"]')].find((node) =>
    node.textContent.includes("alexander@example.org")
  )
  await act(async () => current.click())
  assert.equal(field.value, "Alex <alexander@example.org>, ")
})

test("a late IME commit after blur cannot reopen suggestions over a different input", async (t) => {
  const { field } = await mount(t)
  const next = document.body.appendChild(document.createElement("input"))
  t.after(() => next.remove())
  await act(async () => {
    field.dispatchEvent(new window.CompositionEvent("compositionstart", { bubbles: true }))
    next.focus()
  })
  assert.equal(field.getAttribute("aria-expanded"), "false")
  await act(async () => {
    Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value").set.call(field, "ali")
    field.dispatchEvent(
      new window.CompositionEvent("compositionend", { bubbles: true, data: "ali" })
    )
  })
  assert.equal(field.value, "ali")
  assert.equal(document.activeElement, next)
  assert.equal(field.getAttribute("aria-expanded"), "false")
  await input(field, "alic")
  assert.equal(field.value, "alic")
  assert.equal(field.getAttribute("aria-expanded"), "false")
})

test("arrow navigation keeps the selected contact visible across wraparound and reordering", async (t) => {
  const { field, render, key } = await mount(t)
  const contacts = [
    alan,
    alex,
    alice,
    ...["Allie", "Alma", "Alvin"].map((name) => ({
      id: name,
      name,
      email: name.toLowerCase() + "@example.org",
    })),
  ]
  await render(contacts)
  const list = document.querySelector('[role="listbox"]')
  const active = () => document.getElementById(field.getAttribute("aria-activedescendant"))
  // jsdom has no layout. Model a two-row viewport with mobile-sized suggestions.
  Object.defineProperty(list, "clientHeight", { value: 112 })
  for (const row of list.children) {
    Object.defineProperties(row, {
      offsetTop: { get: () => Array.from(list.children).indexOf(row) * 56 },
      offsetHeight: { value: 56 },
    })
  }
  list.scrollTop = 28
  await act(async () => {
    list.firstElementChild.dispatchEvent(new window.MouseEvent("mousemove", { bubbles: true }))
  })
  assert.equal(active(), list.firstElementChild)
  assert.equal(list.scrollTop, 28)
  await key("ArrowUp")
  assert.equal(active(), list.lastElementChild)
  assert.equal(list.scrollTop, 224)
  await key("ArrowDown")
  assert.equal(list.scrollTop, 0)
  await key("ArrowDown")
  assert.equal(list.scrollTop, 0)
  await key("ArrowDown")
  assert.equal(list.scrollTop, 56)
  await render(contacts.slice(2))
  assert.ok(active().textContent.includes(alice.email))
  assert.equal(list.scrollTop, 0)
  assert.equal(document.activeElement, field)
  await key("Enter")
  assert.equal(field.value, "Alice <alice@example.org>, ")
})

test("typing commits once per change and pins the first suggestion across refreshes", async (t) => {
  const renders = t.mock.fn()
  const { field, render, key } = await mount(t, renders)
  renders.mock.resetCalls()
  for (const value of ["a", "al", "ale", "al"]) await input(field, value)
  assert.equal(renders.mock.callCount(), 4)
  await render([alan, alice, alex])
  const selected = document.getElementById(field.getAttribute("aria-activedescendant"))
  assert.ok(selected.textContent.includes(alex.email))
  await key("Enter")
  assert.equal(field.value, "Alex <alex@example.org>, ")
})
