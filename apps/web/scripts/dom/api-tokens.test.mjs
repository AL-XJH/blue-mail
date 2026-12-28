import { test } from "node:test"
import assert from "node:assert/strict"
import { click, button, input } from "./setup.mjs"
import { act, createElement as h } from "react"
import { createRoot } from "react-dom/client"
const { default: ApiTokensSection } = await import("@/components/profile-api-tokens")
const { api } = await import("@/lib/api")

const token = {
  id: "one",
  name: "Integration",
  disabled: true,
  revoked: false,
  scopes: ["messages:read"],
  createdAt: "2026-01-01T00:00:00Z",
  updatedAt: "2026-01-01T00:00:00Z",
  expiresAt: "2099-01-01T00:00:00Z",
}

test("permanent revocation closes the enable path even for a previously disabled token", async (t) => {
  const root = createRoot(document.getElementById("root"))
  t.after(async () => {
    await act(async () => root.unmount())
  })
  let revoked = false
  t.mock.method(globalThis, "fetch", async () => Response.json({ items: [{ ...token, revoked }] }))
  const onUpdate = t.mock.fn()
  async function renderList() {
    const { items } = await api.apiTokens()
    await act(async () =>
      root.render(h(ApiTokensSection, { user: { role: "user", permissions: [] }, items, onUpdate }))
    )
  }
  await renderList()
  await click(button("启用"))
  await input(document.querySelector("[role=dialog] input[type=password]"), "test password")
  const confirm = () =>
    [...document.querySelectorAll("[role=dialog] button")].find((b) => b.textContent === "启用")
  assert.ok(!confirm().disabled)
  revoked = true
  await renderList()
  assert.ok(confirm().disabled)
  await click(confirm())
  assert.equal(onUpdate.mock.callCount(), 0)
  await click(button("取消"))
  assert.ok(!button("启用"))
  assert.ok(!button("编辑权限"))
  assert.ok(button("删除记录"))
  const select = document.querySelector('[aria-label="Token 状态"]')
  for (const status of ["disabled", "revoked"]) {
    await act(async () => {
      select.value = status
      select.dispatchEvent(new Event("change", { bubbles: true }))
    })
    assert.equal(document.body.textContent.includes("Integration"), status === "revoked")
  }
})

test("adding the first grant to an empty token requires the enabled second factor", async (t) => {
  const root = createRoot(document.getElementById("root"))
  t.after(async () => {
    await act(async () => root.unmount())
    window.close()
  })
  const onUpdate = t.mock.fn()
  await act(async () =>
    root.render(
      h(ApiTokensSection, {
        user: { role: "admin", twoFactorEnabled: true },
        items: [{ ...token, scopes: [] }],
        onUpdate,
      })
    )
  )
  assert.ok(document.body.textContent.includes("未授予权限"))
  await click(button("编辑权限"))
  const dialog = document.querySelector("[role=dialog]")
  const permission = [...dialog.querySelectorAll("label")].find(
    (label) => label.textContent === "发送邮件"
  )
  await click(permission.querySelector("[role=checkbox]"))
  await input(dialog.querySelector("input[type=password]"), "test password")
  assert.ok(button("保存权限").disabled)
  await input(dialog.querySelector("input[autocomplete=one-time-code]"), "001234")
  await click(button("保存权限"))
  assert.equal(onUpdate.mock.callCount(), 1)
  assert.deepEqual(onUpdate.mock.calls[0].arguments[1].scopes, ["messages:send"])
})
