import assert from "node:assert/strict"
import { test } from "node:test"
import { runInNewContext } from "node:vm"
import { readFileSync } from "node:fs"

const boot = readFileSync(new URL("../public/theme-boot.js", import.meta.url), "utf8")

async function mount(t, initial = {}) {
  const values = new Map(Object.entries(initial))
  const classes = new Set()
  const root = {
    dataset: {},
    classList: {
      add: (name) => classes.add(name),
      remove: (name) => classes.delete(name),
      contains: (name) => classes.has(name),
      toggle: (name, enabled) => (enabled ? classes.add(name) : classes.delete(name)),
    },
    style: { setProperty() {}, removeProperty() {} },
  }
  const localStorage = {
    getItem: (key) => values.get(key) ?? null,
    setItem: (key, value) => values.set(key, value),
  }
  const document = { documentElement: root, body: {} }
  const window = {
    document,
    localStorage,
    matchMedia: () => ({ matches: false }),
    setTimeout,
    clearTimeout,
  }
  runInNewContext(boot, window)
  for (const [name, value] of Object.entries({
    window,
    document,
    localStorage,
    getComputedStyle: () => ({ backgroundColor: "white", getPropertyValue: () => "150ms" }),
    requestAnimationFrame: () => 1,
  })) {
    const descriptor = Object.getOwnPropertyDescriptor(globalThis, name)
    Object.defineProperty(globalThis, name, { value, configurable: true })
    t.after(() => {
      if (descriptor) Object.defineProperty(globalThis, name, descriptor)
      else delete globalThis[name]
    })
  }
  const theme = await import("../src/lib/theme.ts?" + encodeURIComponent(t.name))
  return { root, values, theme }
}

test("switching routes before the next animation frame keeps the last selection", async (t) => {
  const { root, values, theme } = await mount(t, { "blue-mail:theme": "dark" })
  assert.equal(root.style.colorScheme, "dark")
  theme.applyTheme(false, true)
  assert.equal(theme.getInitialTheme(), false)
  assert.equal(values.get("blue-mail:theme"), "light")
  assert.equal(root.style.colorScheme, "light")
  assert.ok(root.classList.contains("theme-transition"))
  theme.applyTheme(true, true)
  theme.applyTheme(false)
  assert.equal(root.classList.contains("theme-transition"), false)
  assert.equal(root.classList.contains("dark"), false)
})

test("a saved light preference overrides a stale dark class, blocked writes stay in memory", async (t) => {
  const { root, values, theme } = await mount(t, { "blue-mail:theme": "dark" })
  values.set("blue-mail:theme", "light")
  assert.equal(theme.getInitialTheme(), false)
  values.set("blue-mail:theme", "dark")
  window.localStorage.setItem = () => {
    throw new Error("storage unavailable")
  }
  window.matchMedia = () => ({ matches: true })
  theme.applyTheme(false, true)
  assert.equal(root.classList.contains("theme-transition"), false)
  assert.equal(theme.getInitialTheme(), false)
})

test("the synchronous boot script and the picker agree on every saved preset", async (t) => {
  const { theme, values, root } = await mount(t)
  assert.deepEqual(theme.palettes.slice(0, 2), ["blue", "ultramarine"])
  for (const palette of theme.palettes) {
    for (const shape of theme.shapes) {
      const preference = { palette, shape }
      assert.equal(theme.applyAppearance(preference), true)
      assert.deepEqual(root.dataset, preference)
      assert.deepEqual(theme.getAppearance(), preference)
      root.dataset = {}
      runInNewContext(boot, window)
      assert.deepEqual(root.dataset, preference)
    }
  }
  values.set("blue-mail:appearance", "unknown:unsupported")
  root.dataset = {}
  runInNewContext(boot, window)
  assert.deepEqual(root.dataset, { palette: "blue" })
  assert.deepEqual(theme.getAppearance(), theme.defaultAppearance)
})

test("blocked storage still allows a local style change and a later reset", async (t) => {
  const { theme, root } = await mount(t)
  const blocked = () => {
    throw new Error("disabled")
  }
  const storage = window.localStorage
  window.localStorage = { getItem: blocked, setItem: blocked }
  runInNewContext(boot, window)
  const choice = { palette: "matcha", shape: "soft" }
  assert.equal(theme.applyAppearance(choice), false)
  assert.deepEqual(theme.getAppearance(), choice)
  window.localStorage = storage
  assert.equal(theme.applyAppearance(theme.defaultAppearance), true)
  assert.deepEqual(theme.getAppearance(), theme.defaultAppearance)
  assert.deepEqual(root.dataset, theme.defaultAppearance)
})

test("route initialization respects removal of dark mode while a storage event is queued", async (t) => {
  const { theme, values } = await mount(t, { "blue-mail:theme": "dark" })
  values.delete("blue-mail:theme")
  assert.equal(theme.getInitialTheme(), false)
  window.localStorage.getItem = () => {
    throw new Error("blocked")
  }
  assert.equal(theme.getInitialTheme(), true)
})

test("reconciling another tab's palette preserves a running mode transition", async (t) => {
  const { theme, values, root } = await mount(t)
  theme.applyTheme(true, true)
  values.set("blue-mail:appearance", "matcha:soft")
  const current = theme.syncThemePreferences()
  assert.deepEqual(root.dataset, current.appearance)
  assert.ok(root.classList.contains("theme-transition"))
  values.set("blue-mail:theme", "light")
  theme.syncThemePreferences()
  assert.ok(!root.classList.contains("theme-transition"))
  assert.equal(root.style.colorScheme, "light")
})

test("contrast survives first paint, retries and legacy preferences without rewriting storage", async (t) => {
  const key = "blue-mail:appearance"
  const { theme, values, root } = await mount(t, { [key]: "kon:soft:more" })
  const choice = { palette: "kon", shape: "soft", contrast: "more" }
  assert.deepEqual(root.dataset, choice)
  assert.deepEqual(theme.getAppearance(), choice)
  const storage = window.localStorage
  window.localStorage = {
    getItem() {
      throw new Error("blocked")
    },
  }
  assert.deepEqual(theme.getAppearance(), choice)
  window.localStorage = storage
  values.set(key, "matcha:flat:unsupported")
  theme.syncThemePreferences()
  assert.deepEqual(root.dataset, { palette: "matcha", shape: "flat" })
  assert.equal(values.get(key), "matcha:flat:unsupported")
  theme.applyAppearance(choice)
  theme.applyAppearance(theme.getAppearance())
  assert.equal(values.get(key), "kon:soft:more")
  theme.applyAppearance(theme.defaultAppearance)
  assert.equal(values.get(key), "blue:classic")
  assert.equal(root.dataset.contrast, undefined)
})

test("reduced motion is applied before paint, is opt-in and leaves legacy formats intact", async (t) => {
  const key = "blue-mail:appearance"
  const { root, theme, values } = await mount(t, { [key]: "matcha:soft::reduce" })
  const choice = { palette: "matcha", shape: "soft", motion: "reduce" }
  assert.deepEqual(root.dataset, choice)
  assert.deepEqual(theme.getAppearance(), choice)
  theme.applyTheme(true, true)
  assert.equal(root.classList.contains("theme-transition"), false)
  theme.applyAppearance({ ...choice, contrast: "more" })
  assert.equal(values.get(key), "matcha:soft:more:reduce")
  root.dataset = {}
  runInNewContext(boot, window)
  assert.deepEqual(root.dataset, { ...choice, contrast: "more" })
  theme.applyAppearance(theme.getAppearance())
  assert.equal(values.get(key), "matcha:soft:more:reduce")
  values.set(key, "matcha:soft:more:unexpected")
  theme.syncThemePreferences()
  assert.equal(root.dataset.motion, undefined)
  assert.equal(theme.getAppearance().motion, undefined)
  assert.equal(values.get(key), "matcha:soft:more:unexpected")
  theme.applyTheme(false, true)
  assert.ok(root.classList.contains("theme-transition"))
  theme.applyAppearance(choice)
  assert.equal(root.classList.contains("theme-transition"), false)
  theme.applyAppearance(theme.defaultAppearance)
  assert.equal(values.get(key), "blue:classic")
  window.matchMedia = () => ({ matches: true })
  theme.applyTheme(true, true)
  assert.equal(root.classList.contains("theme-transition"), false)
})

test("a first edit can use the boot preset when storage is already unavailable at mount", async (t) => {
  const key = "blue-mail:appearance"
  const { theme, values } = await mount(t, { [key]: "fuji:soft" })
  const storage = window.localStorage
  window.localStorage = undefined
  theme.syncThemePreferences()
  assert.equal(theme.patchAppearance({ palette: "matcha" }), false)
  assert.equal(theme.patchAppearance({ motion: "reduce" }), false)
  window.localStorage = storage
  values.set(key, "fuji:flat:more")
  assert.equal(theme.retryThemePreferences(), true)
  assert.equal(values.get(key), "matcha:flat:more:reduce")
})

test("legacy colors resolve identically before and after hydration without rewriting storage", async (t) => {
  const key = "blue-mail:appearance"
  const { theme, root, values } = await mount(t, { [key]: "rose:soft:more:reduce" })
  assert.deepEqual(root.dataset, {
    palette: "sakura",
    shape: "soft",
    contrast: "more",
    motion: "reduce",
  })
  assert.deepEqual(theme.getAppearance(), root.dataset)
  assert.equal(values.get(key), "rose:soft:more:reduce")
})
