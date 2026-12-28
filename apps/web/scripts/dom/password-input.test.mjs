import { test } from "node:test"
import assert from "node:assert/strict"
import { click, button } from "./setup.mjs"
import { act, createElement as h } from "react"
import { createRoot } from "react-dom/client"

const { PasswordInput } = await import("@/components/ui/password-input")
test("clearing controlled credentials resets reveal just like native form.reset()", async (t) => {
  const root = createRoot(document.getElementById("root"))
  t.after(async () => {
    await act(async () => root.unmount())
    window.close()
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
