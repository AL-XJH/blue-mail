import assert from "node:assert/strict"
import { test } from "node:test"
import "./setup.mjs"
import { act, createElement as h } from "react"
import { createRoot } from "react-dom/client"
const { createDisplayPreference } = await import("@/lib/display-preference")

test("only local preference writes supersede unsaved choices, including after remount", async (t) => {
  const key = "display-test"
  const mode = createDisplayPreference(key, key, (raw) => raw || "detailed")
  const root = createRoot(document.getElementById("root"))
  const current = () => document.getElementById("root").textContent
  function Display() {
    return mode.useValue()
  }
  const storage = window.localStorage
  const original = window.Storage.prototype.setItem
  const change = (storageArea, key, oldValue = null, newValue = null) =>
    act(() => window.dispatchEvent(new window.StorageEvent("storage", {
      key, storageArea, oldValue, newValue,
    })))
  t.after(async () => {
    window.Storage.prototype.setItem = original
    await act(() => root.unmount())
  })
  storage.setItem(key, "detailed")
  await act(() => root.render(h(Display)))
  window.Storage.prototype.setItem = () => {
    throw new Error("quota exceeded")
  }
  await act(() => mode.set("compact"))
  assert.equal(current(), "compact")
  await change(window.sessionStorage, null)
  assert.equal(current(), "compact")
  await act(() => root.render(null))
  await act(() => root.render(h(Display)))
  assert.equal(current(), "compact")
  await change(storage, "other")
  assert.equal(current(), "compact")
  window.Storage.prototype.setItem = original
  storage.removeItem(key)
  await change(storage, key, "detailed")
  assert.equal(current(), "detailed")
  storage.setItem(key, "compact")
  await change(storage, key, null, "compact")
  assert.equal(current(), "compact")
  storage.clear()
  await change(storage, null)
  assert.equal(current(), "detailed")
})

test("queued storage notifications do not undo a newer local choice that could not be saved", async (t) => {
  const key = "queued-display"
  const mode = createDisplayPreference(key, key, (raw) => raw === "compact" ? raw : "detailed")
  const container = document.getElementById("root")
  const root = createRoot(container)
  function Display() {
    return mode.useValue()
  }
  const storage = window.localStorage
  const deliver = (key, oldValue, newValue) => act(() => window.dispatchEvent(
    new window.StorageEvent("storage", { key, oldValue, newValue, storageArea: storage })
  ))
  t.after(() => act(() => root.unmount()))
  storage.setItem(key, "compact")
  await act(() => root.render(h(Display)))
  assert.equal(container.textContent, "compact")

  // The storage write is already visible, while its notification is still queued.
  storage.setItem(key, "detailed")
  const blocked = t.mock.method(window.Storage.prototype, "setItem", () => {
    throw new Error("quota")
  })
  await act(() => mode.set("compact"))
  blocked.mock.restore()
  await deliver(key, "compact", "detailed")
  assert.equal(container.textContent, "compact")
  assert.equal(storage.getItem(key), "detailed")

  // A later clear really changed the backing value, even though both stored values
  // represent detailed mode. It supersedes the pending local choice.
  storage.clear()
  await deliver(null, null, null)
  assert.equal(container.textContent, "detailed")
})

test("a nested same-tab preference change wins over the original event", async (t) => {
  const key = "nested-display"
  const mode = createDisplayPreference(key, key, (raw) => raw || "detailed")
  const container = document.getElementById("root")
  const root = createRoot(container)
  function Display() {
    return mode.useValue()
  }
  const adjust = (event) => {
    if (event.detail === "compact") mode.set("detailed")
  }
  window.addEventListener(key, adjust)
  t.after(async () => {
    window.removeEventListener(key, adjust)
    await act(() => root.unmount())
  })
  await act(() => root.render(h(Display)))
  await act(() => mode.set("compact"))
  assert.equal(window.localStorage.getItem(key), "detailed")
  assert.equal(container.textContent, "detailed")
  window.removeEventListener(key, adjust)
  await act(() => window.dispatchEvent(new CustomEvent(key, { detail: "compact" })))
  assert.equal(container.textContent, "compact")
})

test("a page restored from the back-forward cache rereads saved preferences only", async (t) => {
  const key = "restore-display"
  const mode = createDisplayPreference(key, key, (raw) => raw !== "false")
  const container = document.getElementById("root")
  const root = createRoot(container)
  function Display() {
    return String(mode.useValue())
  }
  const restore = () =>
    act(() => window.dispatchEvent(new window.PageTransitionEvent("pageshow", { persisted: true })))
  t.after(() => act(() => root.unmount()))
  await act(() => root.render(h(Display)))
  assert.equal(container.textContent, "true")
  window.localStorage.setItem(key, "false")
  await restore()
  assert.equal(container.textContent, "false")
  t.mock.method(window.Storage.prototype, "setItem", () => {
    throw new Error("blocked")
  })
  await act(() => mode.set(true))
  await restore()
  assert.equal(container.textContent, "true")
})

test("missed storage updates supersede a blocked choice on remount or history restore", async (t) => {
  const key = "missed-display"
  const mode = createDisplayPreference(key, key, (raw) => raw ?? "detailed")
  const container = document.getElementById("root")
  const root = createRoot(container)
  const rendered = []
  function Display() {
    const value = mode.useValue()
    rendered.push(value)
    return value
  }
  const storage = window.localStorage
  t.after(() => act(() => root.unmount()))
  const blockChoice = async () => {
    const blocked = t.mock.method(window.Storage.prototype, "setItem", () => {
      throw new Error("quota")
    })
    await act(() => mode.set("compact"))
    blocked.mock.restore()
  }
  await act(() => root.render(h(Display)))
  await blockChoice()
  await act(() => root.render(null))
  storage.setItem(key, "detailed")
  rendered.length = 0
  await act(() => root.render(h(Display)))
  assert.deepEqual(rendered, ["detailed"])
  await blockChoice()
  storage.removeItem(key)
  await act(() => window.dispatchEvent(new window.PageTransitionEvent("pageshow", { persisted: true })))
  assert.equal(container.textContent, "detailed")
})
