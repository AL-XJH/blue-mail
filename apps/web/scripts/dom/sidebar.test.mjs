import assert from "node:assert/strict"
import { test } from "node:test"
import "./setup.mjs"
import { act, createElement as h, StrictMode } from "react"
import { createRoot } from "react-dom/client"

const { Sidebar, SidebarProvider, SidebarTrigger } = await import("@/components/ui/sidebar")
const desktop = Object.assign(new window.EventTarget(), { matches: true })
window.matchMedia = () => desktop

function mount(t) {
  const container = document.getElementById("root")
  const root = createRoot(container)
  document.cookie = "sidebar_state=true; path=/"
  t.after(async () => {
    await act(() => root.unmount())
    desktop.matches = true
    document.cookie = "sidebar_state=; max-age=0; path=/"
  })
  const render = (collapsible, props = {}, children = null) =>
    act(() =>
      root.render(
        h(
          StrictMode,
          null,
          h(SidebarProvider, props, h(Sidebar, { collapsible }, children), h(SidebarTrigger))
        )
      )
    )
  const shortcut = async (target = container, init) => {
    const event = new window.KeyboardEvent("keydown", {
      key: "b",
      ctrlKey: true,
      cancelable: true,
      bubbles: true,
      ...init,
    })
    await act(() => target.dispatchEvent(event))
    return event.defaultPrevented
  }
  return { render, shortcut, container }
}

test("a noncollapsible mail panel cannot intercept the shortcut or change the admin cookie", async (t) => {
  const { render, shortcut, container } = mount(t)
  await render("none")
  assert.equal(await shortcut(), false)
  assert.equal(document.cookie, "sidebar_state=true")
  let toggles = 0
  await render("none", { onShortcutToggle: () => toggles++ })
  assert.equal(await shortcut(), true)
  await shortcut(container, { repeat: true })
  assert.equal(toggles, 1)
  assert.equal(document.cookie, "sidebar_state=true")
  await render("icon")
  assert.equal(await shortcut(), true)
  assert.equal(container.querySelector("[data-collapsible]").dataset.state, "collapsed")
  assert.equal(document.cookie, "sidebar_state=false")
  await render("none")
  assert.equal(await shortcut(), false)
  assert.equal(document.cookie, "sidebar_state=false")
})

test("shortcuts inside modal content leave the underlying sidebar and its preference alone", async (t) => {
  const { render, shortcut, container } = mount(t)
  await render("icon", {}, h("div", { role: "dialog" }, h("button", null, "Pick")))
  assert.equal(await shortcut(container.querySelector('[role="dialog"] button')), false)
  assert.equal(document.cookie, "sidebar_state=true")
  assert.equal(await shortcut(), true)
  assert.equal(document.cookie, "sidebar_state=false")
})

test("the mobile shortcut still opens and closes its own sheet without changing desktop state", async (t) => {
  desktop.matches = false
  const { render, shortcut } = mount(t)
  await render("icon", {}, h("button", { id: "item" }, "Menu"))
  assert.equal(document.getElementById("item"), null)
  assert.equal(await shortcut(), true)
  const item = document.getElementById("item")
  assert.ok(item)
  assert.equal(await shortcut(item), true)
  assert.equal(document.getElementById("item"), null)
  assert.equal(document.cookie, "sidebar_state=true")
})

test("plain folder rows do not render again on sidebar context changes", async (t) => {
  const { SidebarMenuButton } = await import("@/components/ui/sidebar")
  const { render, shortcut } = mount(t)
  let renders = 0
  function Row(props) {
    renders++
    return h("button", props)
  }
  const folders = Array.from({ length: 40 }, (_, key) =>
    h(SidebarMenuButton, { asChild: true, key }, h(Row, null, "Folder " + key))
  )
  await render("icon", {}, folders)
  const before = renders
  assert.ok(before >= folders.length)
  assert.equal(await shortcut(), true)
  assert.equal(renders, before)
  assert.equal(await shortcut(), true)
  assert.equal(renders, before)
})

test("sidebar width survives blocked writes between mail and profile until another tab changes it", async (t) => {
  const { getSidebarWidth, saveSidebarWidth } = await import("@/lib/sidebar-width")
  const key = "blue-mail:sidebar-width"
  const storage = window.localStorage
  t.after(() => storage.clear())
  storage.setItem(key, "260")
  assert.equal(getSidebarWidth(), 260)
  const blocked = t.mock.method(window.Storage.prototype, "setItem", () => { throw new Error("quota") })
  saveSidebarWidth(301.6)
  saveSidebarWidth(56)
  saveSidebarWidth(NaN)
  assert.equal(storage.getItem(key), "260")
  assert.equal(getSidebarWidth(), 302)
  blocked.mock.restore()
  assert.equal(getSidebarWidth(), 302)
  assert.equal(storage.getItem(key), "260")
  storage.setItem(key, "315")
  assert.equal(getSidebarWidth(), 315)
  const unavailable = t.mock.getter(window, "localStorage", () => { throw new Error("denied") })
  assert.equal(getSidebarWidth(), 315)
  saveSidebarWidth(320)
  assert.equal(getSidebarWidth(), 320)
  unavailable.mock.restore()
  assert.equal(getSidebarWidth(), 320)
  storage.removeItem(key)
  assert.equal(getSidebarWidth(), 255)
})

test("fractional resize reports round at the limits, collapsed and invalid sizes never replace them", async (t) => {
  const { getSidebarWidth, saveSidebarWidth, SIDEBAR_MIN_WIDTH, SIDEBAR_MAX_WIDTH } = await import("@/lib/sidebar-width")
  const storage = window.localStorage
  t.after(() => storage.clear())
  saveSidebarWidth(SIDEBAR_MIN_WIDTH - 0.001)
  assert.equal(getSidebarWidth(), SIDEBAR_MIN_WIDTH)
  saveSidebarWidth(SIDEBAR_MAX_WIDTH + 0.001)
  assert.equal(getSidebarWidth(), SIDEBAR_MAX_WIDTH)
  for (const invalid of [56, SIDEBAR_MIN_WIDTH - 1, SIDEBAR_MAX_WIDTH + 1, Infinity, NaN]) {
    saveSidebarWidth(invalid)
    assert.equal(getSidebarWidth(), SIDEBAR_MAX_WIDTH)
  }
})

test("IME confirmation leaves pointer focus and sidebar state untouched, Caps Lock keeps shortcuts usable", async (t) => {
  const { InputModalitySync } = await import("@/components/input-modality-sync")
  const { render, shortcut, container } = mount(t)
  const html = document.documentElement
  t.after(() => { delete html.dataset.input })
  await render("icon", {}, h(InputModalitySync))
  window.dispatchEvent(new Event("pointerdown"))
  assert.equal(html.dataset.input, "pointer")
  for (const composition of [{ isComposing: true }, { keyCode: 229 }]) {
    assert.equal(await shortcut(container, composition), false)
    await shortcut(container, { ...composition, key: "Enter", ctrlKey: false })
    assert.equal(html.dataset.input, "pointer")
  }
  assert.equal(document.cookie, "sidebar_state=true")
  assert.equal(await shortcut(container, { key: "B", shiftKey: true }), false)
  assert.equal(await shortcut(container, { key: "B" }), true)
  assert.equal(document.cookie, "sidebar_state=false")
  await shortcut(container, { key: "Tab", ctrlKey: false })
  assert.equal(html.dataset.input, "keyboard")
})
