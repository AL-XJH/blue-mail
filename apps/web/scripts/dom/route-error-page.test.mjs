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
  const retry = () => host.querySelector('input[type="checkbox"]')
  assert.equal(retry().checked, false)
  await act(() => retry().click())
  assert.equal(retry().checked, true)
  await act(() => retry().click())
  const reload = host.querySelector("button")
  reload.focus()
  online = true
  await act(() => window.dispatchEvent(new Event("online")))
  assert.equal(title.textContent, "页面资源加载失败，请重新加载")
  assert.equal(retry(), null)
  assert.equal(document.activeElement, reload)
  assert.ok(!host.textContent.includes("private details"))
  online = false
  await act(() => window.dispatchEvent(new Event("offline")))
  assert.equal(title.textContent, "网络已断开，请联网后重新加载")
  assert.equal(retry().checked, false)
})

test("offline retry is limited to fatal chunk errors and never offered over an editor", async (t) => {
  t.mock.getter(window.navigator, "onLine", () => false)
  const host = document.getElementById("root")
  const root = createRoot(host, { onCaughtError() {} })
  t.after(() => act(() => root.unmount()))
  function Failure({ message }) {
    throw new Error(message)
  }
  await act(() => root.render(h(RootErrorBoundary, null, h(Failure, { message: "render failed" }))))
  assert.equal(host.querySelector("h1").textContent, "页面加载失败")
  assert.equal(host.querySelector("input"), null)
  await act(() => root.render(h(GlobalEffectsBoundary, null, h(Failure, { message: "ChunkLoadError" }))))
  assert.ok(host.querySelector('[role="alert"]'))
  assert.equal(host.querySelector("input"), null)
})

test("network recovery returns focus from the disappearing retry checkbox to reload", async (t) => {
  let online = false
  t.mock.getter(window.navigator, "onLine", () => online)
  const host = document.getElementById("root")
  const root = createRoot(host, { onCaughtError() {} })
  t.after(() => act(() => root.unmount()))
  function Failure() {
    throw new Error("ChunkLoadError")
  }
  await act(() => root.render(h(RootErrorBoundary, null, h(Failure))))
  const [reload, home] = host.querySelectorAll("button")
  const retry = () => host.querySelector('input[type="checkbox"]')
  const change = (next, type) => act(() => {
    online = next
    window.dispatchEvent(new Event(type))
  })
  retry().focus()
  assert.ok(document.activeElement === retry())
  await change(true, "pageshow")
  assert.equal(retry(), null)
  assert.ok(document.activeElement === reload, document.activeElement.tagName)
  await change(false, "offline")
  retry().focus()
  home.focus()
  await change(true, "online")
  assert.ok(document.activeElement === home)
})

test("navigation recovers a failed route without remounting a working editor", async (t) => {
  const host = document.getElementById("root")
  const root = createRoot(host, { onCaughtError() {} })
  t.after(() => act(() => root.unmount()))
  function Page({ fail }) {
    if (fail) throw new Error("ChunkLoadError")
    return h("textarea")
  }
  const render = (resetKey, fail = false) =>
    act(() => root.render(h(RootErrorBoundary, { resetKey }, h(Page, { fail }))))
  await render("first")
  const editor = host.querySelector("textarea")
  editor.value = "draft"
  await render("search")
  assert.ok(editor === host.querySelector("textarea"))
  assert.equal(editor.value, "draft")
  await render("broken", true)
  assert.ok(host.querySelector("h1"))
  await render("broken")
  assert.ok(host.querySelector("h1"))
  await render("back")
  assert.ok(host.querySelector("textarea"))
  assert.ok(!host.querySelector("h1"))
})
