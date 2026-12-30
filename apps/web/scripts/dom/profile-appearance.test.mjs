import assert from "node:assert/strict"
import { test } from "node:test"
import { button, click } from "./setup.mjs"
import { act, createElement as h } from "react"
import { createRoot } from "react-dom/client"
const { AppearancePicker } = await import("@/components/ui/appearance-picker")

window.matchMedia = () => Object.assign(new window.EventTarget(), { matches: true })

test("profile appearance changes survive remount and reset", async () => {
  const root = createRoot(document.getElementById("root"))
  const html = document.documentElement
  const open = () => click(button("主题外观"))
  try {
    await act(() => root.render(h(AppearancePicker)))
    await open()
    await click(button("抹茶"))
    await click(button("柔和"))
    await click(document.querySelector('[role="switch"]'))
    assert.equal(html.dataset.palette, "matcha")
    assert.equal(html.dataset.shape, "soft")
    assert.ok(html.classList.contains("dark"))
    await click(button("完成"))
    await act(() => root.render(null))
    await act(() => root.render(h(AppearancePicker)))
    await open()
    assert.equal(button("抹茶").getAttribute("aria-pressed"), "true")
    assert.equal(button("柔和").getAttribute("aria-pressed"), "true")
    assert.equal(document.querySelector('[role="switch"]').getAttribute("aria-checked"), "true")
    await click(button("恢复默认"))
    assert.equal(html.dataset.palette, "blue")
    assert.equal(html.dataset.shape, "classic")
    assert.ok(!html.classList.contains("dark"))
  } finally {
    await act(() => root.unmount())
  }
})

function mountPicker(t) {
  const root = createRoot(document.getElementById("root"))
  const storage = window.localStorage
  const html = document.documentElement
  const render = () => act(() => root.render(h(AppearancePicker)))
  const open = () => click(button("主题外观"))
  const broadcast = (key, storageArea = storage, newValue = null) =>
    act(() =>
      window.dispatchEvent(new window.StorageEvent("storage", { key, storageArea, newValue }))
    )
  t.after(async () => {
    await act(() => root.unmount())
    storage.clear()
  })
  return { root, storage, html, render, open, broadcast }
}

test("profile reconciles the first paint and merges edits with the latest tab preferences", async (t) => {
  const { storage, html, render, open, broadcast } = mountPicker(t)
  storage.setItem("blue-mail:appearance", "matcha:flat")
  storage.setItem("blue-mail:theme", "dark")
  await render()
  assert.equal(html.dataset.palette, "matcha")
  assert.equal(html.dataset.shape, "flat")
  assert.equal(html.style.colorScheme, "dark")
  await open()
  storage.setItem("blue-mail:appearance", "fuji:soft")
  await broadcast("blue-mail:appearance", storage, "kaki:classic")
  assert.equal(button("藤紫").getAttribute("aria-pressed"), "true")
  assert.equal(html.dataset.shape, "soft")
  // Another tab saves just before a click, while its storage event is still queued.
  storage.setItem("blue-mail:appearance", "kaki:soft")
  await click(button("平直"))
  assert.equal(storage.getItem("blue-mail:appearance"), "kaki:flat")
  assert.equal(button("柿茶").getAttribute("aria-pressed"), "true")
  storage.clear()
  await broadcast(null)
  assert.equal(html.dataset.palette, "blue")
  assert.equal(html.dataset.shape, "classic")
  assert.equal(html.style.colorScheme, "light")
  assert.equal(document.querySelector('[role="switch"]').getAttribute("aria-checked"), "false")
  assert.equal(storage.length, 0)
})

test("unsaved mode and appearance survive remount and recover independently", async (t) => {
  const { root, storage, html, render, open, broadcast } = mountPicker(t)
  await render()
  await open()
  const blocked = t.mock.method(window.Storage.prototype, "setItem", () => {
    throw new Error("blocked")
  })
  await click(button("柔和"))
  await click(document.querySelector('[role="switch"]'))
  blocked.mock.restore()
  await act(() => root.render(null))
  await render()
  await open()
  await broadcast(null, window.sessionStorage)
  await broadcast("unrelated")
  const status = () => document.querySelector('[role="status"]').textContent
  assert.match(status(), /无法保存偏好/)
  assert.equal(html.dataset.shape, "soft")
  assert.ok(html.classList.contains("dark"))
  storage.setItem("blue-mail:theme", "light")
  await broadcast("blue-mail:theme")
  assert.ok(!html.classList.contains("dark"))
  assert.equal(html.dataset.shape, "soft")
  assert.match(status(), /无法保存偏好/)
  await click(button("抹茶"))
  assert.equal(storage.getItem("blue-mail:appearance"), "matcha:soft")
  assert.equal(status(), "仅在此浏览器生效")
})

test("other routes follow palette changes and page restores without overriding their mode switch", async (t) => {
  const { watchAppearance } = await import("@/lib/theme")
  const { storage, html, broadcast } = mountPicker(t)
  const stop = watchAppearance()
  t.after(stop)
  const dark = html.classList.contains("dark")
  storage.setItem("blue-mail:theme", dark ? "light" : "dark")
  storage.setItem("blue-mail:appearance", "fuji:flat")
  await broadcast("blue-mail:appearance")
  assert.equal(html.dataset.palette, "fuji")
  assert.equal(html.classList.contains("dark"), dark)
  storage.setItem("blue-mail:appearance", "kaki:soft")
  window.dispatchEvent(new Event("pageshow"))
  assert.equal(html.dataset.shape, "soft")
  stop()
  storage.clear()
  await broadcast(null)
  assert.equal(html.dataset.palette, "kaki")
})

test("history restores without changes leave root attributes untouched and reconcile new selections", async (t) => {
  const { watchAppearance } = await import("@/lib/theme")
  const { html, storage, render, open } = mountPicker(t)
  const stop = watchAppearance()
  t.after(stop)
  await render()
  await open()
  const changes = []
  const observer = new MutationObserver((records) => {
    for (const record of records) changes.push(record.attributeName)
  })
  observer.observe(html, { attributeFilter: ["data-palette", "data-shape", "class", "style"] })
  t.after(() => observer.disconnect())
  const restore = () =>
    act(() =>
      window.dispatchEvent(
        new window.PageTransitionEvent("pageshow", {
          persisted: true,
        })
      )
    )
  await restore()
  assert.deepEqual(changes, [])
  assert.equal(button("海蓝").getAttribute("aria-pressed"), "true")
  storage.setItem("blue-mail:appearance", "matcha:classic")
  await restore()
  assert.equal(html.dataset.palette, "matcha")
  assert.deepEqual(changes, ["data-palette"])
  assert.equal(button("抹茶").getAttribute("aria-pressed"), "true")
})

test("local profile edits render the same snapshot as the picker before storage events arrive", async (t) => {
  const { storage, html, render, open, broadcast } = mountPicker(t)
  storage.clear()
  await render()
  await open()
  const toggle = document.querySelector('[role="switch"]')
  storage.setItem("blue-mail:theme", "dark")
  await click(button("抹茶"))
  assert.equal(toggle.getAttribute("aria-checked"), "true")
  assert.equal(html.style.colorScheme, "dark")
  assert.ok(html.classList.contains("dark"))

  storage.setItem("blue-mail:appearance", "kaki:flat")
  await click(toggle)
  assert.equal(button("柿茶").getAttribute("aria-pressed"), "true")
  assert.equal(html.dataset.palette, "kaki")
  assert.equal(html.dataset.shape, "flat")
  await broadcast("blue-mail:theme", storage, "dark")
  assert.equal(html.style.colorScheme, "light")
  assert.equal(storage.getItem("blue-mail:appearance"), "kaki:flat")
})

test("only collapsed admin links expose a tooltip and keyboard toggles keep focus", async (t) => {
  const { root } = mountPicker(t)
  const { Sidebar, SidebarMenuButton, SidebarProvider } = await import("@/components/ui/sidebar")
  const { SidebarTooltips } = await import("@/components/ui/sidebar-tooltip")
  const menu = h(
    SidebarMenuButton,
    { tooltip: "Settings", asChild: true },
    h("a", { href: "/admin" }, "Settings")
  )
  await act(() =>
    root.render(
      h(
        SidebarTooltips,
        null,
        h(SidebarProvider, { defaultOpen: true }, h(Sidebar, { collapsible: "icon" }, menu))
      )
    )
  )
  const link = document.querySelector("a")
  const toggle = () =>
    act(() =>
      link.dispatchEvent(
        new window.KeyboardEvent("keydown", {
          key: "b",
          ctrlKey: true,
          bubbles: true,
          cancelable: true,
        })
      )
    )
  await act(() => link.focus())
  assert.equal(link.getAttribute("aria-describedby"), null)
  assert.equal(document.querySelector('[role="tooltip"]'), null)
  await toggle()
  assert.equal(document.activeElement, link)
  await act(() => link.blur())
  await act(() => link.focus())
  const description = document.getElementById(link.getAttribute("aria-describedby"))
  assert.equal(description?.textContent, "Settings")
  await toggle()
  assert.equal(document.activeElement, link)
  assert.equal(link.getAttribute("aria-describedby"), null)
  assert.equal(document.querySelector('[role="tooltip"]'), null)
})

test("global and full preference subscribers share each snapshot and release mode sync on exit", async (t) => {
  const { watchAppearance } = await import("@/lib/theme")
  const { storage, html, broadcast } = mountPicker(t)
  const snapshots = []
  const stop = watchAppearance()
  const listen = (snapshot) => snapshots.push(snapshot)
  const first = watchAppearance(listen)
  const second = watchAppearance(listen)
  t.after(() => {
    first()
    second()
    stop()
  })
  const reads = t.mock.method(window.Storage.prototype, "getItem")
  storage.setItem("blue-mail:appearance", "kaki:soft")
  storage.setItem("blue-mail:theme", "dark")
  await broadcast("blue-mail:appearance")
  assert.deepEqual(
    reads.mock.calls.map((call) => call.arguments[0]),
    ["blue-mail:appearance", "blue-mail:theme"]
  )
  assert.equal(snapshots.at(-1), snapshots.at(-2))
  assert.equal(html.dataset.palette, "kaki")
  first()
  first()
  storage.setItem("blue-mail:theme", "light")
  await broadcast("blue-mail:theme")
  assert.equal(html.classList.contains("dark"), false)
  second()
  storage.setItem("blue-mail:theme", "dark")
  await broadcast("blue-mail:theme")
  assert.equal(html.classList.contains("dark"), false)
  storage.setItem("blue-mail:appearance", "blue:classic")
  await broadcast("blue-mail:appearance")
  assert.equal(html.dataset.palette, "blue")
  stop()
  storage.setItem("blue-mail:appearance", "kaki:soft")
  window.dispatchEvent(new Event("pageshow"))
  assert.equal(html.dataset.palette, "blue")
})

test("contrast merges with color and shape edits and syncs independently across tabs", async (t) => {
  const { storage, html, render, open, broadcast } = mountPicker(t)
  const key = "blue-mail:appearance"
  storage.setItem(key, "fuji:flat")
  await render()
  await open()
  const contrast = [...document.querySelectorAll("label")].find(
    (label) => label.textContent === "高对比度"
  )
  await click(contrast)
  assert.equal(contrast.control.getAttribute("aria-checked"), "true")
  assert.equal(storage.getItem(key), "fuji:flat:more")
  await click(button("琥珀"))
  await click(button("柔和"))
  assert.equal(storage.getItem(key), "kohaku:soft:more")
  storage.setItem(key, "kohaku:soft")
  await broadcast(key)
  assert.equal(contrast.control.getAttribute("aria-checked"), "false")
  assert.equal(html.dataset.contrast, undefined)
  await click(contrast.control)
  assert.equal(html.dataset.contrast, "more")
  await click(button("恢复默认"))
  assert.equal(html.dataset.contrast, undefined)
  assert.equal(storage.getItem(key), "blue:classic")
})

test("retry saves only pending preferences, preserves concurrent edits and moves focus on success", async (t) => {
  const { storage, render, open, html } = mountPicker(t)
  await render()
  await open()
  const mode = "blue-mail:theme"
  const appearance = "blue-mail:appearance"
  const original = window.Storage.prototype.setItem
  const blocked = new Set([mode, appearance])
  const writes = t.mock.method(window.Storage.prototype, "setItem", function (key, value) {
    if (blocked.has(key)) throw new Error("blocked")
    original.call(this, key, value)
  })
  await click(button("藏青"))
  await click(document.querySelector('[role="switch"]'))
  assert.ok(html.classList.contains("dark"))
  blocked.delete(mode)
  const retry = button("重试保存")
  await act(() => retry.focus())
  await click(retry)
  assert.equal(storage.getItem(mode), "dark")
  assert.equal(storage.getItem(appearance), null)
  assert.match(document.querySelector('[role="status"]').textContent, /仍无法保存/)
  assert.equal(document.activeElement, retry)
  // An external mode change has already landed but the storage event is still queued.
  original.call(storage, mode, "light")
  writes.mock.resetCalls()
  blocked.clear()
  await click(retry)
  assert.deepEqual(
    writes.mock.calls.map((call) => call.arguments),
    [[appearance, "kon:classic"]]
  )
  assert.equal(storage.getItem(mode), "light")
  assert.equal(html.classList.contains("dark"), false)
  assert.equal(document.activeElement, button("完成"))
  assert.equal(button("重试保存"), undefined)
  assert.equal(document.querySelector('[role="status"]').textContent, "仅在此浏览器生效")
})

test("keyboard users can traverse palette rows and styles without tabbing through every option", async (t) => {
  const { storage, render, open } = mountPicker(t)
  await render()
  await open()
  const press = async (key, options) => {
    const event = new window.KeyboardEvent("keydown", {
      key,
      bubbles: true,
      cancelable: true,
      ...options,
    })
    await act(() => document.activeElement.dispatchEvent(event))
    return event.defaultPrevented
  }
  const check = (label) => {
    assert.equal(document.activeElement, button(label))
    assert.equal(button(label).getAttribute("aria-pressed"), "true")
    assert.equal(button(label).tabIndex, 0)
    assert.equal(
      [...document.querySelectorAll("fieldset button")].filter((node) => node.tabIndex === 0)
        .length,
      2
    )
  }
  button("海蓝").focus()
  assert.equal(await press("ArrowDown"), true)
  check("藤紫")
  await press("ArrowRight")
  check("柿茶")
  await press("ArrowUp")
  check("群青")
  await press("Home")
  check("海蓝")
  await press("ArrowLeft")
  check("石墨")
  for (const options of [{ ctrlKey: true }, { altKey: true }, { isComposing: true }, { keyCode: 229 }]) {
    assert.equal(await press("ArrowRight", options), false)
    check("石墨")
  }
  button("经典").focus()
  await press("ArrowLeft")
  await press("ArrowLeft")
  check("立体")
  assert.equal(storage.getItem("blue-mail:appearance"), "graphite:raised")
  await press("End")
  check("平直")
  await press("ArrowDown")
  check("经典")
  assert.equal(storage.getItem("blue-mail:appearance"), "graphite:classic")
})

test("retry merges a pending color with newer shape and contrast before or after the storage event", async (t) => {
  const { storage, html, render, open, broadcast } = mountPicker(t)
  const key = "blue-mail:appearance"
  storage.setItem(key, "blue:classic")
  await render()
  await open()
  const original = window.Storage.prototype.setItem
  for (const dispatched of [false, true]) {
    const blocked = t.mock.method(window.Storage.prototype, "setItem", () => {
      throw new Error("quota")
    })
    await click(button("抹茶"))
    original.call(storage, key, "blue:soft:more")
    if (dispatched) {
      const reads = t.mock.method(window.Storage.prototype, "getItem")
      await broadcast(key)
      assert.deepEqual(
        reads.mock.calls.map((call) => call.arguments[0]),
        [key, "blue-mail:theme"]
      )
      reads.mock.restore()
    }
    blocked.mock.restore()
    assert.ok(button("重试保存"))
    await click(button("重试保存"))
    assert.equal(storage.getItem(key), "matcha:soft:more")
    assert.equal(html.dataset.palette, "matcha")
    assert.equal(html.dataset.shape, "soft")
    assert.equal(html.dataset.contrast, "more")
    assert.equal(button("重试保存"), undefined)
    await click(button("恢复默认"))
  }
})

test("a retry with temporarily unreadable storage cannot clobber a concurrent style edit", async (t) => {
  const { storage, html, render, open } = mountPicker(t)
  const key = "blue-mail:appearance"
  storage.setItem(key, "blue:classic")
  await render()
  await open()
  const blocked = t.mock.method(window.Storage.prototype, "setItem", () => {
    throw new Error("quota")
  })
  await click(button("抹茶"))
  blocked.mock.restore()
  storage.setItem(key, "blue:soft:more")
  const unreadable = t.mock.method(window.Storage.prototype, "getItem", () => {
    throw new Error("unavailable")
  })
  await click(button("重试保存"))
  unreadable.mock.restore()
  assert.equal(storage.getItem(key), "blue:soft:more")
  assert.equal(html.dataset.palette, "matcha")
  await click(button("重试保存"))
  assert.equal(storage.getItem(key), "matcha:soft:more")
  assert.equal(html.dataset.shape, "soft")
  assert.equal(html.dataset.contrast, "more")
})

test("history restore settles externally saved edits and never resurrects superseded fields", async (t) => {
  const { storage, html, render, open } = mountPicker(t)
  const key = "blue-mail:appearance"
  const restore = () =>
    act(() =>
      window.dispatchEvent(
        new window.PageTransitionEvent("pageshow", {
          persisted: true,
        })
      )
    )
  storage.setItem(key, "blue:classic")
  await render()
  await open()
  const blocked = t.mock.method(window.Storage.prototype, "setItem", () => {
    throw new Error("quota")
  })
  await click(button("抹茶"))
  await click(button("柔和"))
  blocked.mock.restore()
  storage.setItem(key, "sakura:classic")
  await restore()
  assert.equal(html.dataset.palette, "sakura")
  assert.equal(html.dataset.shape, "soft")
  assert.ok(button("重试保存"))
  storage.setItem(key, "blue:soft")
  await restore()
  assert.equal(html.dataset.palette, "blue")
  assert.equal(button("重试保存"), undefined)
  assert.equal(storage.getItem(key), "blue:soft")
})

test("the motion switch merges failed edits, follows other tabs and resets independently of OS settings", async (t) => {
  const { storage, html, render, open, broadcast } = mountPicker(t)
  const key = "blue-mail:appearance"
  storage.setItem(key, "fuji:soft")
  await render()
  await open()
  const label = [...document.querySelectorAll("label")].find((el) =>
    el.textContent.includes("减少动态效果")
  )
  assert.equal(label.control.getAttribute("aria-checked"), "false")
  const blocked = t.mock.method(window.Storage.prototype, "setItem", () => {
    throw new Error("quota")
  })
  await click(label)
  blocked.mock.restore()
  assert.equal(html.dataset.motion, "reduce")
  storage.setItem(key, "kohaku:soft:more")
  await broadcast(key)
  await click(button("重试保存"))
  assert.equal(storage.getItem(key), "kohaku:soft:more:reduce")
  storage.setItem(key, "kohaku:soft:more")
  await broadcast(key)
  assert.equal(label.control.getAttribute("aria-checked"), "false")
  assert.equal(html.dataset.motion, undefined)
  await click(label.control)
  await click(button("恢复默认"))
  assert.equal(html.dataset.motion, undefined)
  assert.equal(storage.getItem(key), "blue:classic")
})

for (const allowWrite of [true, false]) {
  test(
    "a palette edit during a storage read failure preserves concurrent settings, writes " +
      (allowWrite ? "available" : "blocked"),
    async (t) => {
      const { storage, html, render, open } = mountPicker(t)
      const key = "blue-mail:appearance"
      storage.setItem(key, "fuji:soft")
      await render()
      await open()
      storage.setItem(key, "fuji:flat:more:reduce")
      const unavailable = () => {
        throw new Error("storage unavailable")
      }
      const reads = t.mock.method(window.Storage.prototype, "getItem", unavailable)
      const writes = allowWrite
        ? null
        : t.mock.method(window.Storage.prototype, "setItem", unavailable)
      await click(button("抹茶"))
      reads.mock.restore()
      writes?.mock.restore()
      assert.equal(html.dataset.palette, "matcha")
      assert.equal(storage.getItem(key), "fuji:flat:more:reduce")
      await click(button("重试保存"))
      assert.equal(storage.getItem(key), "matcha:flat:more:reduce")
      assert.equal(html.dataset.shape, "flat")
      assert.equal(html.dataset.contrast, "more")
      assert.equal(html.dataset.motion, "reduce")
      assert.equal(button("重试保存"), undefined)
    }
  )
}

test("a delayed clear notification preserves edits made after storage was cleared", async (t) => {
  const { storage, html, render, open, broadcast } = mountPicker(t)
  storage.setItem("blue-mail:appearance", "sakura:flat")
  storage.setItem("blue-mail:theme", "light")
  await render()
  await open()
  storage.clear()
  const blocked = t.mock.method(window.Storage.prototype, "setItem", () => {
    throw new Error("quota")
  })
  await click(button("抹茶"))
  await click(document.querySelector('[role="switch"]'))
  blocked.mock.restore()
  await broadcast(null)
  assert.equal(html.dataset.palette, "matcha")
  assert.equal(html.dataset.shape, "classic")
  assert.equal(html.style.colorScheme, "dark")
  await click(button("重试保存"))
  assert.equal(storage.getItem("blue-mail:appearance"), "matcha:classic")
  assert.equal(storage.getItem("blue-mail:theme"), "dark")
})
