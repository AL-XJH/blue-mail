import { test } from "node:test"
import assert from "node:assert/strict"
import { button, click, input } from "./setup.mjs"
import { act, createElement as h } from "react"
import { createRoot } from "react-dom/client"

const { default: SignaturesSection } = await import("@/components/profile-signatures")
Object.assign(globalThis, {
  HTMLTextAreaElement: window.HTMLTextAreaElement,
  FormData: window.FormData,
  Option: window.Option,
})
const signature = {
  id: "sig1",
  mailboxId: "",
  name: "Work",
  content: "Thanks\r\nAda",
  isDefault: false,
  createdAt: "2026-01-01T00:00:00Z",
  updatedAt: "2026-01-01T00:00:00Z",
}
function mount(t, props) {
  const root = createRoot(document.getElementById("root"))
  t.after(() => act(async () => root.unmount()))
  return (overrides = {}) =>
    act(async () => {
      root.render(
        h(SignaturesSection, { items: [signature], mailboxes: [], ...props, ...overrides })
      )
    })
}
const action = (name) => document.querySelector('[aria-label="' + name + '签名 Work"]')

test("signature removal stays bound to the reviewed content, scope and default status", async (t) => {
  const onDelete = t.mock.fn(async () => true)
  const render = mount(t, { onDelete })
  await render()
  await click(action("删除"))
  for (const change of [
    { content: "Changed" },
    { mailboxId: "box" },
    { isDefault: true },
    { name: "Personal" },
    null,
  ]) {
    await render({ items: change ? [{ ...signature, ...change }] : [] })
    assert.ok(button("删除签名").disabled)
    assert.match(document.querySelector('[role="dialog"]').textContent, /修改或删除/)
    await click(button("删除签名"))
  }
  await render({ retrying: true })
  assert.ok(button("删除签名").disabled)
  await render({ failed: true })
  assert.ok(button("删除签名").disabled)
  assert.equal(onDelete.mock.callCount(), 0)
  await render({
    items: [{ ...signature, updatedAt: "2026-01-02T00:00:00Z", content: "Thanks\nAda" }],
  })
  await click(button("删除签名"))
  assert.deepEqual(
    onDelete.mock.calls.map(({ arguments: args }) => args),
    [[signature.id]]
  )
  assert.equal(document.querySelector('[role="dialog"]'), null)
})

test("failed refresh keeps the signature draft and prevents editing a stale record until retry", async (t) => {
  const onUpdate = t.mock.fn(async () => true)
  const onRetry = t.mock.fn()
  const render = mount(t, { onUpdate, onRetry })
  await render()
  await click(action("编辑"))
  const name = () => document.querySelector('[role="dialog"] input[name=name]')
  await input(name(), "Draft")
  await render({ failed: true })
  assert.ok(button("保存修改").disabled)
  assert.ok(button("设为默认").disabled)
  await click(
    [...document.querySelectorAll('[role="dialog"] button')].find(
      (node) => node.textContent === "重试"
    )
  )
  assert.equal(onRetry.mock.callCount(), 1)
  await render({ retrying: true })
  assert.ok(button("保存修改").disabled)
  await render()
  assert.equal(name().value, "Draft")
  await click(button("保存修改"))
  assert.deepEqual(
    onUpdate.mock.calls.map(({ arguments: args }) => args),
    [[signature.id, { name: "Draft" }]]
  )
})
