import assert from "node:assert/strict"
import { test } from "node:test"
import "./setup.mjs"
import { act, createElement as h } from "react"
import { createRoot } from "react-dom/client"
const { GlobalEffectsBoundary, RootErrorBoundary } = await import("@/components/route-error-page")

test("a delayed global effect failure keeps the current editor and its draft mounted", async () => {
  const host = document.getElementById("root")
  const root = createRoot(host, { onCaughtError() {} })
  function Failure() {
    throw new TypeError("Failed to fetch dynamically imported module: internal details")
  }
  const render = (fail) =>
    act(() =>
      root.render(
        h(
          RootErrorBoundary,
          null,
          h("textarea"),
          h(GlobalEffectsBoundary, null, fail && h(Failure))
        )
      )
    )
  try {
    await render(false)
    const editor = host.querySelector("textarea")
    editor.value = "unfinished"
    await render(true)
    assert.equal(host.querySelector("textarea"), editor)
    assert.equal(editor.value, "unfinished")
    assert.match(host.querySelector('[role="alert"]').textContent, /重新加载/)
    assert.ok(!host.textContent.includes("internal details"))
    const toggle = host.querySelector("[aria-expanded]")
    const message = document.getElementById(toggle.getAttribute("aria-controls"))
    toggle.focus()
    await act(() => toggle.click())
    assert.equal(toggle.getAttribute("aria-expanded"), "false")
    assert.equal(message.hidden, true)
    assert.equal(host.querySelectorAll("button").length, 1)
    assert.equal(document.activeElement, toggle)
    editor.value += " draft"
    await act(() => toggle.click())
    assert.equal(toggle.getAttribute("aria-expanded"), "true")
    assert.equal(message.hidden, false)
    assert.equal(host.querySelectorAll("button").length, 2)
    assert.equal(host.querySelector("textarea").value, "unfinished draft")
  } finally {
    await act(() => root.unmount())
  }
})

test("a failed route updates network guidance without reloading or stealing focus", async (t) => {
  let online = false
  t.mock.getter(window.navigator, "onLine", () => online)
  const host = document.getElementById("root")
  const root = createRoot(host, { onCaughtError() {} })
  t.after(async () => { await act(() => root.unmount()) })
  function Failure() {
    throw new Error("Failed to fetch dynamically imported module: private details")
  }
  await act(() => root.render(h(RootErrorBoundary, null, h(Failure))))
  const title = host.querySelector("h1")
  assert.equal(title.textContent, "网络已断开，请联网后重新加载")
  const reload = host.querySelector("button")
  reload.focus()
  online = true
  await act(() => window.dispatchEvent(new Event("online")))
  assert.equal(title.textContent, "页面资源加载失败，请重新加载")
  assert.equal(document.activeElement, reload)
  assert.ok(!host.textContent.includes("private details"))
  online = false
  await act(() => window.dispatchEvent(new Event("offline")))
  assert.equal(title.textContent, "网络已断开，请联网后重新加载")
})
