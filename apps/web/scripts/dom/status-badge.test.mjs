import assert from "node:assert/strict"
import { test } from "node:test"
import { click } from "./setup.mjs"
import { act, createElement as h } from "react"
import { createRoot } from "react-dom/client"
const { StatusBadge } = await import("@/components/status-badge")

test("badge updates preserve tone, dot visibility and the latest event handler", async (t) => {
  const host = document.getElementById("root")
  const root = createRoot(host)
  t.after(() => act(() => root.unmount()))
  const calls = []
  const render = (props, label) => act(() => root.render(h(StatusBadge, props, label)))
  await render({ tone: "success", onClick: () => calls.push(1) }, "OK")
  const badge = host.firstElementChild
  assert.ok(badge.classList.contains("bg-success-soft"))
  assert.ok(badge.querySelector('[aria-hidden="true"]'))
  await render({ tone: "success", onClick: () => calls.push(2) }, "OK")
  await click(badge)
  assert.deepEqual(calls, [2])
  await render({ tone: "danger", dot: false }, "Failed")
  assert.equal(badge.textContent, "Failed")
  assert.ok(badge.classList.contains("text-destructive"))
  assert.equal(badge.querySelector("span"), null)
})
