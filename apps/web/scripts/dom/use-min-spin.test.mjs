import assert from "node:assert/strict"
import { test } from "node:test"
import "./setup.mjs"
import { act, createElement as h } from "react"
import { createRoot } from "react-dom/client"
const { useMinSpin } = await import("@/lib/use-min-spin")

function mount(t) {
  let now = 0
  let renders = 0
  const timers = new Map()
  t.mock.method(performance, "now", () => now)
  t.mock.method(window, "setTimeout", (fn, ms) => {
    timers.set(fn, now + ms)
    return fn
  })
  t.mock.method(window, "clearTimeout", (fn) => timers.delete(fn))
  const host = document.getElementById("root")
  const root = createRoot(host)
  t.after(() => act(() => root.unmount()))
  function Probe({ active, min }) {
    renders++
    return useMinSpin(active, min) ? "spinning" : "idle"
  }
  return {
    timers,
    renders: () => renders,
    status: () => host.textContent,
    render: (active, min) => act(() => root.render(h(Probe, { active, min }))),
    advance: (ms) => act(() => {
      now += ms
      for (const [fn, deadline] of timers) {
        if (deadline <= now) {
          timers.delete(fn)
          fn()
        }
      }
    }),
  }
}

test("a slow refresh renders once per input and never schedules a zero-delay update", async (t) => {
  const page = mount(t)
  await page.render(false)
  await page.render(true)
  assert.equal(page.status(), "spinning")
  await page.advance(500)
  await page.render(false)
  assert.equal(page.status(), "idle")
  assert.equal(page.timers.size, 0)
  assert.equal(page.renders(), 3)
  await page.render(true)
  await page.advance(900)
  await page.render(false)
  assert.equal(page.renders(), 5)
})

test("a new refresh cancels the hold and changing the minimum preserves the start time", async (t) => {
  const page = mount(t)
  await page.render(true)
  await page.advance(100)
  await page.render(false)
  assert.equal(page.status(), "spinning")
  await page.advance(200)
  await page.render(true)
  assert.equal(page.timers.size, 0)
  await page.advance(100)
  await page.render(true, 300)
  await page.render(false, 300)
  await page.advance(199)
  assert.equal(page.status(), "spinning")
  await page.advance(1)
  assert.equal(page.status(), "idle")
  assert.equal(page.timers.size, 0)
})

for (const source of ["system", "appearance"]) {
  test("a reduced motion preference from " + source + " skips the extra hold after a fast refresh", async (t) => {
    const original = window.matchMedia
    window.matchMedia = (query) => ({
      matches: source === "system" && query === "(prefers-reduced-motion: reduce)",
    })
    t.after(() => {
      window.matchMedia = original
      delete document.documentElement.dataset.motion
    })
    const page = mount(t)
    await page.render(true)
    assert.equal(page.status(), "spinning")
    await page.advance(50)
    if (source === "appearance") document.documentElement.dataset.motion = "reduce"
    await page.render(false)
    assert.equal(page.status(), "idle")
    assert.equal(page.timers.size, 0)
    assert.equal(page.renders(), 2)
  })
}
