// With jsdom on NODE_PATH: node --import ./scripts/dom/setup.mjs --test src/lib/theme-motion.lane9.test.ts
import assert from "node:assert/strict"
import { after, test, type TestContext } from "node:test"
import { applyTheme, getInitialTheme } from "./theme"

after(() => window.close())

const key = "blue-mail:theme"
const root = document.documentElement

// Run individual frames independently of fade cleanup, including the interval
// between a new toggle and the next repaint.
function setup(t: TestContext) {
  const frames = new Map<number, FrameRequestCallback>()
  const timers = new Map<number, () => void>()
  let seq = 0
  let reduce = false
  const storage = window.localStorage
  const original = Object.getOwnPropertyDescriptor(globalThis, "localStorage")
  Object.defineProperty(globalThis, "localStorage", { configurable: true, value: storage })
  Object.defineProperty(window, "matchMedia", {
    configurable: true,
    value: (query: string) => ({ matches: reduce && query === "(prefers-reduced-motion: reduce)" }),
  })
  t.mock.method(globalThis, "requestAnimationFrame", (cb: FrameRequestCallback) => {
    frames.set(++seq, cb)
    return seq
  })
  t.mock.method(window, "cancelAnimationFrame", (id: number) => frames.delete(id))
  t.mock.method(window, "setTimeout", (cb: () => void) => {
    timers.set(++seq, cb)
    return seq
  })
  t.mock.method(window, "clearTimeout", (id: number) => timers.delete(id))
  t.after(() => {
    applyTheme(false)
    storage.removeItem(key)
    if (original) Object.defineProperty(globalThis, "localStorage", original)
    else Reflect.deleteProperty(globalThis, "localStorage")
    Reflect.deleteProperty(window, "matchMedia")
    document.body.style.removeProperty("background-color")
  })
  applyTheme(false)
  return {
    storage,
    reduceMotion() {
      reduce = true
    },
    paint() {
      assert.equal(frames.size, 1)
      const [[id, cb]] = frames
      frames.delete(id)
      cb(performance.now())
    },
    finish() {
      assert.equal(timers.size, 1)
      const [[id, cb]] = timers
      timers.delete(id)
      cb()
    },
    settled() {
      assert.equal(frames.size, 0)
      assert.equal(timers.size, 0)
      assert.equal(root.classList.contains("theme-transition"), false)
      assert.equal(root.style.getPropertyValue("--theme-fade-bg"), "")
    },
  }
}

function expectScheme(dark: boolean) {
  assert.equal(root.style.colorScheme, dark ? "dark" : "light")
  assert.equal(root.classList.contains("dark"), dark)
  assert.equal(getInitialTheme(), dark)
}

test("rapid toggles paint only the latest scheme and keep the new fade until its own cleanup", (t) => {
  const clock = setup(t)
  document.body.style.backgroundColor = "rgb(255, 255, 255)"
  applyTheme(true, true)
  applyTheme(false, true)
  clock.paint()
  expectScheme(false)
  assert.equal(clock.storage.getItem(key), "light")
  applyTheme(true, true)
  assert.equal(root.style.getPropertyValue("--theme-fade-bg"), "rgb(255, 255, 255)")
  expectScheme(false)
  clock.paint()
  expectScheme(true)
  assert.equal(clock.storage.getItem(key), "dark")
  document.body.style.backgroundColor = "rgb(20, 21, 22)"
  applyTheme(false, true)
  clock.paint()
  expectScheme(false)
  assert.equal(root.classList.contains("theme-transition"), true)
  assert.equal(root.style.getPropertyValue("--theme-fade-bg"), "rgb(20, 21, 22)")
  clock.finish()
  clock.settled()
  assert.equal(clock.storage.getItem(key), "light")
})

test("route initialization and reduced motion cancel outstanding repaints and fades", (t) => {
  const clock = setup(t)
  applyTheme(true, true)
  applyTheme(false)
  clock.settled()
  expectScheme(false)
  applyTheme(true, true)
  clock.paint()
  expectScheme(true)
  clock.reduceMotion()
  applyTheme(false, true)
  clock.settled()
  expectScheme(false)
  applyTheme(true, true)
  clock.settled()
  expectScheme(true)
  assert.equal(clock.storage.getItem(key), "dark")
})

test("blocked theme storage preserves the visible scheme across route initialization", (t) => {
  const clock = setup(t)
  Object.defineProperty(globalThis, "localStorage", {
    configurable: true,
    get() {
      throw new DOMException("Storage unavailable", "SecurityError")
    },
  })
  applyTheme(true, true)
  clock.paint()
  expectScheme(true)
  applyTheme(getInitialTheme())
  clock.settled()
  expectScheme(true)
  applyTheme(false)
  expectScheme(false)
  clock.settled()
})
