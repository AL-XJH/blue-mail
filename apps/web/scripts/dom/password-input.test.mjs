import assert from "node:assert/strict"
import { test } from "node:test"
import { button, click, input } from "./setup.mjs"
import { act, createElement as h } from "react"
import { createRoot } from "react-dom/client"

const { PasswordInput } = await import("@/components/ui/password-input")
test("clearing controlled credentials resets reveal just like native form.reset()", async (t) => {
  const root = createRoot(document.getElementById("root"))
  t.after(async () => {
    await act(async () => root.unmount())
  })
  const render = (value) => act(async () => root.render(h(PasswordInput, { value, onChange() {} })))
  await render("")
  const field = document.querySelector("input")
  await click(button("显示密码"))
  await render("a")
  await render("abc")
  assert.equal(field.type, "text")
  await render("")
  assert.equal(field.type, "password")
  await render("replacement")
  assert.equal(field.type, "password")
  await act(async () =>
    root.render(
      h(
        "div",
        null,
        h("form", { id: "credentials" }),
        h(PasswordInput, { form: "credentials", defaultValue: "secret" })
      )
    )
  )
  await click(button("显示密码"))
  assert.equal(document.querySelector("input").type, "text")
  await act(async () => document.querySelector("form").reset())
  assert.equal(document.querySelector("input").type, "password")
})

const { TelegramSettingsCard } = await import("@/components/telegram-settings-card")

function mount(t) {
  const host = document.getElementById("root")
  const root = createRoot(host)
  t.after(() => act(() => root.unmount()))
  const render = (child) => act(async () => root.render(child))
  const field = () => host.querySelector("input")
  const toggle = () => field().nextElementSibling
  function masked(expected) {
    assert.equal(field().type, expected ? "password" : "text")
    assert.equal(toggle().getAttribute("aria-pressed"), String(!expected))
  }
  return { render, field, toggle, masked }
}

test("a completed settings save clears the reveal state before the next controlled edit", async (t) => {
  const { render, field, toggle, masked } = mount(t)
  const item = { available: true, configured: true, enabled: true, chatId: "123", tokenSet: true }
  const save = Promise.withResolvers()
  let calls = 0
  await render(
    h(TelegramSettingsCard, {
      item,
      onSave: () => {
        calls++
        return save.promise
      },
    })
  )
  await click(toggle())
  await input(field(), "sample")
  masked(false)
  await act(() =>
    field().form.dispatchEvent(new Event("submit", { bubbles: true, cancelable: true }))
  )
  assert.equal(calls, 1)
  await act(async () => save.resolve(item))
  assert.equal(field().value, "")
  masked(true)
  await input(field(), "next")
  masked(true)
})

test("field changes and disabled periods cannot carry over a previous reveal", async (t) => {
  const { render, field, toggle, masked } = mount(t)
  const show = (name, disabled = false) => render(h(PasswordInput, { name, disabled }))
  await show("current")
  await click(toggle())
  await show("replacement")
  masked(true)
  await input(field(), "sample")
  await click(toggle())
  await show("replacement", true)
  masked(true)
  await show("replacement")
  masked(true)
  assert.equal(field().value, "sample")
})

test("resetting the owning form or leaving the page masks the field without changing its value", async (t) => {
  const { render, field, toggle, masked } = mount(t)
  await render(h("div", null, h("form", { id: "owner" }), h(PasswordInput, { form: "owner" })))
  await click(toggle())
  await act(() => field().form.reset())
  masked(true)
  await input(field(), "example")
  await click(toggle())
  masked(false)
  await act(() =>
    window.dispatchEvent(new window.PageTransitionEvent("pagehide", { persisted: true }))
  )
  masked(true)
  assert.equal(field().value, "example")
})

test("clearing a revealed uncontrolled input masks the next entry", async (t) => {
  const { render, field, toggle, masked } = mount(t)
  await render(h(PasswordInput))
  await click(toggle())
  await input(field(), "example")
  masked(false)
  await input(field(), "")
  masked(true)
})

test("saving the password form masks revealed values through inherited fieldset locks", async (t) => {
  const { render, field, toggle, masked } = mount(t)
  const view = (pending) => render(h("form", null,
    h("fieldset", { disabled: pending }, h("fieldset", null, h(PasswordInput, { name: "current" })))
  ))
  await view(false)
  await input(field(), "sample")
  await click(toggle())
  masked(false)
  await view(true)
  assert.equal(field().matches(":disabled"), true)
  masked(true)
  await view(false)
  masked(true)
  assert.equal(field().value, "sample")
})

test("backgrounding the tab hides a revealed password without clearing it", async (t) => {
  const { render, field, toggle, masked } = mount(t)
  await render(h(PasswordInput))
  await input(field(), "sample")
  await click(toggle())
  await act(() => document.dispatchEvent(new Event("visibilitychange")))
  masked(false)
  Object.defineProperty(document, "visibilityState", { configurable: true, value: "hidden" })
  t.after(() => { delete document.visibilityState })
  await act(() => document.dispatchEvent(new Event("visibilitychange")))
  masked(true)
  assert.equal(field().value, "sample")
})

const capsKey = (field, type, enabled, key = "CapsLock") =>
  act(() => field.dispatchEvent(new window.KeyboardEvent(type, {
    key, modifierCapsLock: enabled, bubbles: true,
  })))

test("the Caps Lock hint preserves form values, caller keyboard handlers and descriptions", async (t) => {
  const { render, field, toggle } = mount(t)
  const events = []
  await render(h("form", null,
    h(PasswordInput, {
      name: "password",
      defaultValue: "Demo1234",
      "aria-describedby": "rules",
      onKeyDown: (event) => events.push([event.type, event.key]),
      onKeyUp: (event) => events.push([event.type, event.key]),
    }),
    h("p", { id: "rules" }, "Password rules")
  ))
  const hint = document.querySelector('[role="status"]')
  assert.equal(hint.textContent, "")
  assert.equal(field().getAttribute("aria-describedby"), "rules")
  await act(() => field().focus())
  await capsKey(field(), "keydown", true, "A")
  assert.match(hint.textContent, /Caps Lock/)
  assert.deepEqual(field().getAttribute("aria-describedby").split(" "), ["rules", hint.id])
  await click(toggle())
  assert.equal(field().type, "text")
  assert.match(hint.textContent, /Caps Lock/)
  await capsKey(field(), "keyup", false)
  assert.equal(hint.textContent, "")
  assert.equal(field().getAttribute("aria-describedby"), "rules")
  assert.deepEqual(events, [["keydown", "A"], ["keyup", "CapsLock"]])
  assert.equal(new window.FormData(field().form).get("password"), "Demo1234")
})

test("the Caps Lock hint expires when focus leaves or a password field is reused", async (t) => {
  const { render, field, toggle } = mount(t)
  const show = (name) => render(h(PasswordInput, { name }))
  await show("current")
  await act(() => field().focus())
  await capsKey(field(), "keyup", true)
  assert.match(document.querySelector('[role="status"]').textContent, /Caps Lock/)
  await act(() => toggle().focus())
  assert.equal(document.querySelector('[role="status"]').textContent, "")
  await act(() => field().focus())
  await capsKey(field(), "keydown", true)
  await show("replacement")
  assert.equal(document.activeElement, field())
  assert.equal(document.querySelector('[role="status"]').textContent, "")
})
