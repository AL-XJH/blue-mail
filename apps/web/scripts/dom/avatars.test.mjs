import assert from "node:assert/strict"
import { test } from "node:test"
import "./setup.mjs"
import { act, createElement as h } from "react"
import { createRoot } from "react-dom/client"

const { SenderAvatar } = await import("@/components/sender-avatar")
const { UserAvatar } = await import("@/components/user-avatar")

function mount(t) {
  const container = document.getElementById("root")
  const root = createRoot(container)
  t.after(() => act(() => root.unmount()))
  return { container, show: (element) => act(() => root.render(element)) }
}

test("a sender with a quoted local part uses the domain after the closing quote", async (t) => {
  const { container, show } = mount(t)
  await show(h(SenderAvatar, { address: '"team@office"@example.test' }))
  assert.equal(
    new URL(container.querySelector("img").src).searchParams.get("domain"),
    "example.test"
  )
})

test("a transient sender image failure is deduplicated but retried on a later visit", async (t) => {
  t.mock.timers.enable({ apis: ["Date"], now: 1000 })
  const { container, show } = mount(t)
  const sender = () => h(SenderAvatar, { name: "Team", address: "team@example.test" })
  await show(sender())
  await act(() => container.querySelector("img").dispatchEvent(new Event("error")))
  assert.equal(container.textContent, "T")
  await show(null)
  await show(sender())
  assert.equal(container.querySelector("img"), null)
  t.mock.timers.tick(6 * 60_000)
  await show(sender())
  assert.ok(container.querySelector("img"))
})

test("removing and restoring a failed profile image starts a new load", async (t) => {
  const { container, show } = mount(t)
  const loads = []
  const original = window.Image
  t.after(() => {
    window.Image = original
  })
  window.Image = class extends EventTarget {
    complete = false
    set src(value) {
      loads.push(this)
    }
  }
  const avatar = (src) => h(UserAvatar, { name: "Demo", src })
  await show(avatar("/a.png"))
  await act(() => loads[0].dispatchEvent(new Event("error")))
  assert.equal(container.textContent, "D")
  await show(avatar(null))
  await show(avatar("/a.png"))
  assert.equal(loads.length, 2)
  assert.equal(container.textContent, "")
  Object.assign(loads[1], { complete: true, naturalWidth: 24 })
  await act(() => loads[1].dispatchEvent(new Event("load")))
  assert.equal(container.querySelector("img").getAttribute("src"), "/a.png")
})

test("a concurrent failure cannot hide an already loaded sender on rerender", async (t) => {
  const { container, show } = mount(t)
  const rows = (size) =>
    [1, 2].map((key) => h(SenderAvatar, { key, size, name: "Team", address: "team@parallel.test" }))
  await show(rows(28))
  const [loaded, failed] = container.querySelectorAll("img")
  await act(() => loaded.dispatchEvent(new Event("load")))
  await act(() => failed.dispatchEvent(new Event("error")))
  assert.equal(container.textContent, "T")
  await show(rows(40))
  assert.equal(container.querySelector("img"), loaded)
  assert.equal(loaded.width, 40)
  assert.equal(container.textContent, "T")
})

test("an in-flight success clears the negative cache for a later sender row", async (t) => {
  const { container, show } = mount(t)
  const row = (key) => h(SenderAvatar, { key, name: "Team", address: "team@recover.test" })
  await show([row(1), row(2)])
  const [failed, success] = container.querySelectorAll("img")
  await act(() => failed.dispatchEvent(new Event("error")))
  await act(() => success.dispatchEvent(new Event("load")))
  await show(row(3))
  assert.ok(container.querySelector("img"))
})

test("a preference changed between routes prevents even a transient sender image on remount", async (t) => {
  const { container, show } = mount(t)
  const key = "blue-mail.show-sender-avatars"
  const storage = window.localStorage
  t.after(() => storage.removeItem(key))
  storage.setItem(key, "true")
  const sender = h(SenderAvatar, { address: "team@preference.test" })
  await show(sender)
  assert.ok(container.querySelector("img"))
  await show(null)
  storage.setItem(key, "false")
  window.dispatchEvent(new window.StorageEvent("storage", { key, storageArea: storage }))
  const mounted = []
  const observer = new MutationObserver((records) => {
    for (const record of records) mounted.push(...record.addedNodes)
  })
  observer.observe(container, { childList: true, subtree: true })
  t.after(() => observer.disconnect())
  const reads = t.mock.method(window.Storage.prototype, "getItem")
  await show(
    Array.from({ length: 40 }, (_, key) =>
      h(SenderAvatar, { key, address: "team@preference.test" })
    )
  )
  assert.equal(container.querySelector("img"), null)
  assert.equal(mounted.filter((node) => node.nodeName === "IMG").length, 0)
  assert.ok(reads.mock.calls.filter(({ arguments: [name] }) => name === key).length <= 2)
})

test("profile edits skip unchanged avatars but still update the name, shape and fallback", async (t) => {
  const { Avatar } = await import("@/components/ui/avatar")
  const renders = t.mock.method(Avatar, "render")
  const { container, show } = mount(t)
  const profile = (value, props) => show(h("section", null,
    h(UserAvatar, { name: "Team", className: "size-8", ...props }),
    h("input", { value, readOnly: true })
  ))
  await profile("")
  assert.equal(container.textContent, "T")
  const initial = renders.mock.callCount()
  assert.ok(initial > 0)
  for (let i = 0; i < 10; i++) await profile(String(i))
  assert.equal(container.querySelector("input").value, "9")
  assert.equal(renders.mock.callCount(), initial)
  await profile("9", { name: "  📨 Mail", className: "size-16" })
  assert.equal(container.textContent, "📨")
  assert.ok(container.querySelector(".size-16"))
  await profile("9", { name: " ", fallbackText: "A" })
  assert.equal(container.textContent, "A")
  await profile("9", { name: " ", fallbackText: "B" })
  assert.equal(container.textContent, "B")
})
