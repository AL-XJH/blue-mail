// Run with playwright-core on NODE_PATH and CHROMIUM_PATH set. Set APPEARANCE_TEST_DEV=1 to test source without a build.
import assert from "node:assert/strict"
import { createRequire } from "node:module"
import { test } from "node:test"
import { createServer, preview } from "vite"

const { chromium } = createRequire(import.meta.url)("playwright-core")

async function appContext(t, users = [], identity = {}) {
  const options = { host: "127.0.0.1", port: 0 }
  const server = process.env.APPEARANCE_TEST_DEV
    ? await createServer({ server: options })
    : await preview({ configFile: false, preview: options })
  if ("listen" in server) await server.listen()
  t.after(() => server.close())
  const browser = await chromium.launch({ executablePath: process.env.CHROMIUM_PATH })
  t.after(() => browser.close())
  const context = await browser.newContext({ reducedMotion: "reduce" })
  context.setDefaultTimeout(8000)
  await context.route("**/api/**", (route) => {
    const path = new URL(route.request().url()).pathname
    const user = {
      id: "demo",
      role: "admin",
      displayName: "Demo",
      email: "demo@example.test",
      permissions: [],
      ...identity,
    }
    if (path === "/api/admin/permission-groups") {
      const catalog = ["mail.access", "mail.messages.read"].map((key) => ({ key }))
      return route.fulfill({ json: { items: [], catalog } })
    }
    const json = path === "/api/me" ? { user } : { items: path === "/api/admin/users" ? users : [] }
    return route.fulfill({ json })
  })
  return async (viewport, path = "/admin?section=users", beforeNavigation) => {
    const page = await context.newPage()
    if (viewport) await page.setViewportSize(viewport)
    await beforeNavigation?.(page)
    await page.goto(new URL(path, server.resolvedUrls.local[0]).href)
    return page
  }
}

const style = (locator) =>
  locator.evaluate(async (el) => {
    await Promise.all(el.getAnimations().map((animation) => animation.finished))
    const { borderRadius, boxShadow, backgroundColor, color } = getComputedStyle(el)
    return { borderRadius, boxShadow, backgroundColor, color }
  })

test("profile presets keep keyboard focus visible and apply consistent shapes", async (t) => {
  const open = await appContext(t)
  const page = await open(undefined, "/profile")
  const button = (name) => page.getByRole("button", { name, exact: true })
  await button("主题外观").click()
  const dialog = page.getByRole("dialog")
  const toggle = dialog.getByRole("switch", { name: "深色模式" })
  const done = button("完成")
  for (const [label, size] of [
    ["经典", "4px"],
    ["柔和", "12px"],
    ["立体", "8px"],
    ["平直", "0px"],
  ]) {
    await button(label).click()
    assert.equal((await style(dialog)).borderRadius, size)
    assert.equal((await style(toggle)).borderRadius, size)
    assert.equal((await style(done)).borderRadius, size)
    if (label === "立体") {
      assert.match((await style(done)).boxShadow, /0px 2px 0px/)
      assert.match((await style(dialog)).boxShadow, /0px 3px 0px/)
    }
    if (label === "平直") {
      const shadow = await dialog.evaluate((el) =>
        getComputedStyle(el).getPropertyValue("--overlay-shadow").trim()
      )
      assert.equal(shadow, "0 0 transparent")
    }
    await page.keyboard.press("Tab")
    for (const control of [done, button("抹茶")]) {
      await toggle.focus()
      const unfocused = await style(control)
      await control.focus()
      assert.ok(await control.evaluate((el) => el.matches(":focus-visible")))
      const focused = await style(control)
      assert.notEqual(focused.boxShadow, "none")
      assert.notEqual(focused.boxShadow, unfocused.boxShadow)
    }
  }
  for (const dark of [false, true]) {
    if (dark) {
      await toggle.click()
      await page.locator("html.dark").waitFor({ state: "attached" })
      await style(done)
    }
    const colors = new Set()
    const previews = () =>
      dialog.locator("[data-swatch]").evaluateAll((nodes) =>
        nodes.map((node) =>
          [node, ...Array.from(node.children).slice(1)].map(
            (part) => getComputedStyle(part).backgroundColor
          )
        )
      )
    const initial = await previews()
    assert.equal(new Set(initial.map(([fill]) => fill)).size, 12)
    assert.ok(initial.every((parts) => new Set(parts).size === 3))
    for (const label of ["海蓝", "抹茶", "藤紫", "琥珀", "樱粉", "藏青", "石墨", "松绿", "浅葱", "梅紫", "朱红", "柿染"]) {
      await button(label).click()
      const { backgroundColor, color } = await style(done)
      colors.add(backgroundColor)
      assert.deepEqual(await previews(), initial)
      if (label !== "海蓝") {
        const swatch = button(label).locator("[data-swatch]")
        assert.equal((await style(swatch)).backgroundColor, backgroundColor, label)
      }
      const a = luminance(backgroundColor)
      const b = luminance(color)
      const surface = luminance((await style(dialog)).backgroundColor)
      assert.ok((Math.max(a, b) + 0.05) / (Math.min(a, b) + 0.05) >= 4.5, label)
      assert.ok((Math.max(a, surface) + 0.05) / (Math.min(a, surface) + 0.05) >= 3, label)
    }
    assert.equal(colors.size, 12)
  }
  await done.click()
  await page.reload()
  await button("主题外观").click()
  assert.equal(await button("柿染").getAttribute("aria-pressed"), "true")
  assert.equal(await toggle.getAttribute("aria-checked"), "true")
  assert.equal((await style(dialog)).borderRadius, "0px")
})

test("appearance previews retain their colors and shapes under system forced colors", async (t) => {
  const open = await appContext(t)
  const page = await open({ width: 320, height: 568 }, "/profile", (page) =>
    page.emulateMedia({ forcedColors: "active" })
  )
  await page.getByRole("button", { name: "主题外观" }).click()
  const picker = page.getByRole("dialog")
  const motion = picker.getByRole("switch", { name: "减少动态效果" })
  const previews = picker.locator("[data-swatch]")
  for (const dark of [false, true]) {
    if (dark) {
      await picker.getByRole("switch", { name: "深色模式" }).click()
      await page.locator("html.dark").waitFor({ state: "attached" })
    }
    const colors = await previews.evaluateAll((nodes) =>
      nodes.map((node) => getComputedStyle(node).backgroundColor)
    )
    assert.equal(new Set(colors).size, 12)
    const radii = await picker.locator("[data-shape]").evaluateAll((nodes) =>
      nodes.map((node) => getComputedStyle(node).borderRadius)
    )
    assert.equal(new Set(radii).size, 4)
    for (const option of await picker.locator("[aria-pressed=true]").all()) {
      assert.equal(await option.evaluate((node) => getComputedStyle(node).forcedColorAdjust), "auto")
      // Sample the check and its background in the same frame during a scheme change.
      const [stroke, surface] = await option.evaluate((node) => [
        getComputedStyle(node.querySelector("svg")).stroke,
        getComputedStyle(node.querySelector("[data-swatch], [data-shape] > :first-child")).backgroundColor,
      ])
      const ink = luminance(stroke)
      const fill = luminance(surface)
      assert.ok((Math.max(ink, fill) + 0.05) / (Math.min(ink, fill) + 0.05) >= 4.5, [stroke, surface].join(" "))
    }
    const visible = await motion.evaluate((node) => {
      const { left, top, right, bottom } = node.getBoundingClientRect()
      return [[left + 2, top + 2], [right - 2, bottom - 2]].every(([x, y]) =>
        node.contains(document.elementFromPoint(x, y))
      )
    })
    assert.ok(visible, "the motion preference is visible above the footer without scrolling")
  }
})

test("mobile and desktop tabs share appearance even while the mobile drawer is closed", async (t) => {
  const open = await appContext(t)
  const desktop = await open(undefined, "/profile")
  const mobile = await open({ width: 320, height: 568 }, "/profile")
  const nav = mobile.getByRole("button", { name: "打开导航" })
  await nav.waitFor()
  await desktop.getByRole("button", { name: "主题外观" }).click()
  await desktop.getByRole("button", { name: "藤紫" }).click()
  await desktop.getByRole("switch", { name: "深色模式" }).click()
  await mobile.locator('html.dark[data-palette="violet"]').waitFor({ state: "attached" })
  assert.equal(await nav.getAttribute("aria-expanded"), "false")
  await mobile.getByRole("button", { name: "主题外观" }).click()
  const picker = mobile.getByRole("dialog", { name: "主题外观" })
  const dark = picker.getByRole("switch", { name: "深色模式" })
  const title = picker.getByRole("heading", { name: "主题外观" })
  const close = picker.getByRole("button", { name: "关闭", exact: true })
  const done = picker.getByRole("button", { name: "完成" })
  await style(picker)
  assert.equal(await dark.getAttribute("aria-checked"), "true")
  assert.ok(await picker.evaluate((el) => el.scrollWidth <= el.clientWidth))
  const controls = [title, close, done]
  const bounds = await Promise.all(controls.map((control) => control.boundingBox()))
  for (const box of bounds) {
    assert.ok(box && box.y >= 0 && box.y + box.height <= 568)
  }
  const start = await dark.boundingBox()
  await picker.getByRole("status").scrollIntoViewIfNeeded()
  assert.ok((await dark.boundingBox()).y < start.y, "the settings scrolled")
  assert.deepEqual(await Promise.all(controls.map((control) => control.boundingBox())), bounds)
  await close.click({ trial: true })
  await done.click({ trial: true })
  await picker.getByRole("button", { name: "立体" }).click()
  await desktop.getByRole("button", { name: "立体", pressed: true }).waitFor()
  assert.equal((await style(picker)).borderRadius, "8px")
  await picker.getByRole("switch", { name: "高对比度" }).click()
  await desktop.getByRole("switch", { name: "高对比度", checked: true }).waitFor()
  await picker.getByRole("button", { name: "柔和" }).click()
  await desktop
    .locator('html.dark[data-palette="violet"][data-shape="soft"]')
    .waitFor({ state: "attached" })
  await desktop.getByRole("button", { name: "柔和", pressed: true }).waitFor()
  await desktop.getByRole("button", { name: "恢复默认" }).click()
  await picker.getByRole("button", { name: "海蓝", pressed: true }).waitFor()
  await picker.getByRole("switch", { name: "深色模式", checked: false }).waitFor()
  await picker.getByRole("switch", { name: "高对比度", checked: false }).waitFor()
  await close.click()
  await picker.waitFor({ state: "hidden" })
  await mobile.getByRole("button", { name: "主题外观" }).click()
  await done.click()
  await picker.waitFor({ state: "hidden" })
  assert.ok(await mobile.getByRole("button", { name: "主题外观" }).isVisible())
})

function luminance(rgb) {
  const [r, g, b] = rgb.match(/[\d.]+/g).map((channel) => {
    const value = Number(channel) / 255
    return value <= 0.04045 ? value / 12.92 : ((value + 0.055) / 1.055) ** 2.4
  })
  return 0.2126 * r + 0.7152 * g + 0.0722 * b
}

test("switches and checkbox states stay visible with system forced colors", async (t) => {
  const open = await appContext(t)
  const page = await open(undefined, "/profile", (page) => page.emulateMedia({ forcedColors: "active" }))
  const read = (locator) => locator.evaluate((el) => {
    const { backgroundColor, borderTopColor, outlineColor, outlineStyle, outlineWidth } =
      getComputedStyle(el)
    const borderWidth = getComputedStyle(el).borderTopWidth
    return { backgroundColor, borderTopColor, borderWidth, outlineColor, outlineStyle, outlineWidth }
  })
  // Chromium's emulated Highlight is translucent over the light system canvas.
  const composite = (color) => {
    const [r, g, b, alpha = 1] = color.match(/[\d.]+/g).map(Number)
    return [r, g, b].map((n) => n * alpha + 255 * (1 - alpha)).join(",")
  }
  const contrast = (a, b) => {
    const x = luminance(composite(a))
    const y = luminance(composite(b))
    return (Math.max(x, y) + 0.05) / (Math.min(x, y) + 0.05)
  }
  async function checkFocus(control, background) {
    const focused = await read(control)
    assert.equal(focused.outlineStyle, "solid")
    assert.equal(focused.outlineWidth, "2px")
    assert.ok(contrast(focused.outlineColor, background) >= 3)
  }

  await page.getByRole("button", { name: "主题外观" }).click()
  const appearance = page.getByRole("dialog")
  const toggle = appearance.getByRole("switch", { name: "高对比度" })
  const thumb = toggle.locator("span[data-state]")
  const off = await read(toggle)
  const offThumb = await read(thumb)
  assert.equal(off.borderWidth, "1px")
  assert.ok(contrast(off.borderTopColor, off.backgroundColor) >= 3, "switch track boundary")
  assert.ok(contrast(offThumb.backgroundColor, off.backgroundColor) >= 3, "off switch thumb")
  await toggle.press("Space")
  const on = await read(toggle)
  assert.equal(await toggle.getAttribute("aria-checked"), "true")
  assert.ok(contrast(on.backgroundColor, off.backgroundColor) >= 3, "on switch track")
  assert.ok(contrast((await read(thumb)).backgroundColor, on.backgroundColor) >= 3, "on switch thumb")
  await checkFocus(toggle, off.backgroundColor)
  await toggle.press("Space")
  await page.keyboard.press("Escape")
  await appearance.waitFor({ state: "hidden" })

  const admin = await open(undefined, "/admin?section=permissionGroups", (page) =>
    page.emulateMedia({ forcedColors: "active" })
  )
  await admin.getByRole("button", { name: "权限组", exact: true }).click()
  const editor = admin.getByRole("dialog", { name: "创建权限组" })
  const category = editor.getByRole("checkbox", { name: "邮箱前台", exact: true })
  const item = editor.getByRole("checkbox", { name: /访问邮箱前台/ })
  const empty = await read(category)
  assert.ok(contrast(empty.borderTopColor, empty.backgroundColor) >= 3, "empty checkbox boundary")
  await item.press("Space")
  assert.equal(await category.getAttribute("aria-checked"), "mixed")
  const marker = category.locator("svg:visible")
  const stroke = () => marker.evaluate((el) => getComputedStyle(el).stroke)
  const mixed = await read(category)
  assert.ok(contrast(mixed.backgroundColor, empty.backgroundColor) >= 3, "mixed checkbox fill")
  assert.ok(contrast(await stroke(), mixed.backgroundColor) >= 3, "minus on mixed checkbox")
  await category.press("Space")
  assert.equal(await category.getAttribute("aria-checked"), "true")
  assert.ok(contrast(await stroke(), (await read(category)).backgroundColor) >= 3, "check mark")
  await checkFocus(category, empty.backgroundColor)
})

test("loading skeletons retain a static outline in both system forced-color palettes", async (t) => {
  const open = await appContext(t)
  let releaseIdentity
  const pendingIdentity = new Promise((resolve) => { releaseIdentity = resolve })
  try {
    const page = await open({ width: 375, height: 667 }, undefined, async (page) => {
      await page.emulateMedia({ reducedMotion: "no-preference" })
      await page.route("**/api/me", async (route) => {
        await pendingIdentity
        await route.fallback()
      })
    })
    const loading = page.locator('[role="status"][aria-busy="true"]').filter({
      has: page.locator("main .skeleton-shimmer"),
    })
    const bar = loading.locator("main .skeleton-shimmer:visible").first()
    await bar.waitFor()
    const read = () => bar.evaluate((el) => {
      const { borderRadius, outlineColor, outlineStyle, outlineWidth } = getComputedStyle(el)
      const surface = getComputedStyle(el.closest('[aria-busy="true"]')).backgroundColor
      const animation = getComputedStyle(el, "::after").animationName
      return { borderRadius, outlineColor, outlineStyle, outlineWidth, surface, animation }
    })
    assert.equal((await read()).animation, "ui-shimmer")
    const geometry = await bar.boundingBox()
    const radius = (await read()).borderRadius
    const surfaces = new Set()
    for (const colorScheme of ["light", "dark"]) {
      await page.emulateMedia({ forcedColors: "active", colorScheme })
      const forced = await read()
      surfaces.add(forced.surface)
      assert.equal(forced.outlineStyle, "dashed", colorScheme)
      assert.equal(forced.outlineWidth, "1px", colorScheme)
      const a = luminance(forced.outlineColor)
      const b = luminance(forced.surface)
      assert.ok((Math.max(a, b) + 0.05) / (Math.min(a, b) + 0.05) >= 3, colorScheme)
      assert.equal(forced.animation, "none", colorScheme)
      assert.equal(forced.borderRadius, radius, colorScheme)
      assert.deepEqual(await bar.boundingBox(), geometry, colorScheme)
    }
    assert.equal(surfaces.size, 2, "the emulation used distinct light and dark canvases")
    await page.emulateMedia({ forcedColors: "none", reducedMotion: "reduce" })
    assert.equal((await read()).animation, "none")
    releaseIdentity()
    await loading.waitFor({ state: "hidden" })
  } finally {
    releaseIdentity()
  }
})

test("pagination keeps its controls and validation readable at narrow widths", async (t) => {
  const users = Array.from({ length: 101 }, (_, i) => ({
    id: String(i),
    email: "user" + i + "@example.test",
    displayName: "Demo " + i,
    createdAt: "2026-01-01T00:00:00Z",
    role: "user",
  }))
  const open = await appContext(t, users)
  const page = await open({ width: 1100, height: 700 })
  const status = page.getByText("共 101 条，第 1/3 页", { exact: true })
  const bar = status.locator("..")
  const field = bar.getByRole("textbox", { name: "跳转页码" })
  const next = bar.getByRole("button", { name: "下一页" })
  const jump = bar.getByRole("button", { name: "跳转", exact: true })
  const warning = bar.getByRole("status").filter({ hasText: "请输入 1 到 3 之间的整数" })
  const bounds = (locator) => locator.boundingBox()
  await status.waitFor()
  await page.evaluate(() => document.fonts.ready)
  for (const dark of [false, true]) {
    await page.locator("html").evaluate((el, dark) => el.classList.toggle("dark", dark), dark)
    for (const width of [1100, 480, 320]) {
      await page.setViewportSize({ width, height: 700 })
      const [summary, nav, input, action] = await Promise.all(
        [status, next, field, jump].map(bounds)
      )
      assert.equal(input.y, action.y)
      assert.equal(input.height, nav.height)
      if (width === 1100) assert.equal(summary.y, input.y)
      if (width === 320) assert.ok(nav.y < input.y)
      await field.fill("99")
      await warning.waitFor()
      const [error, invalid] = await Promise.all([bounds(warning), bounds(field)])
      assert.ok(error.y >= invalid.y + invalid.height)
      assert.equal(error.x, invalid.x)
      assert.equal(await warning.getAttribute("id"), await field.getAttribute("aria-describedby"))
      assert.ok(await jump.isDisabled())
      assert.ok(await bar.evaluate((el) => el.scrollWidth <= el.clientWidth))
      const [text, fill] = await warning.evaluate((el) => {
        let parent = el
        while (parent && getComputedStyle(parent).backgroundColor === "rgba(0, 0, 0, 0)") {
          parent = parent.parentElement
        }
        return [getComputedStyle(el).color, getComputedStyle(parent).backgroundColor]
      })
      const a = luminance(text)
      const b = luminance(fill)
      assert.ok((Math.max(a, b) + 0.05) / (Math.min(a, b) + 0.05) >= 4.5)
      await field.press("Escape")
      assert.equal(await field.inputValue(), "1")
      await warning.waitFor({ state: "hidden" })
    }
  }
  await field.fill("3")
  await field.press("Enter")
  await page.getByText("共 101 条，第 3/3 页", { exact: true }).waitFor()
})

test("password reveal keeps its active style after hover in light and dark forms", async (t) => {
  const open = await appContext(t)
  const page = await open({ width: 320, height: 640 }, "/profile")
  const field = page.locator('input[name="currentPassword"]').first()
  const toggle = field.locator("..").getByRole("button")
  await field.waitFor()
  for (const dark of [false, true]) {
    await page.locator("html").evaluate((el, dark) => el.classList.toggle("dark", dark), dark)
    await page.mouse.move(0, 0)
    const idle = await style(toggle)
    await field.fill("example")
    await toggle.click()
    await field.evaluate((el) => el.blur())
    await page.mouse.move(0, 0)
    assert.equal(await field.getAttribute("type"), "text")
    assert.equal(await toggle.getAttribute("aria-pressed"), "true")
    const active = await style(toggle)
    assert.notEqual(active.backgroundColor, idle.backgroundColor)
    assert.notEqual(active.color, idle.color)
    const ink = luminance(active.color)
    const fill = luminance(active.backgroundColor)
    assert.ok((Math.max(ink, fill) + 0.05) / (Math.min(ink, fill) + 0.05) >= 4.5)
    await field.press("Tab")
    assert.ok(await toggle.evaluate((el) => el.matches(":focus-visible")))
    assert.match((await style(toggle)).boxShadow, /0px 0px 0px 2px inset/)
    await toggle.press("Space")
    assert.equal(await field.getAttribute("type"), "password")
    assert.equal((await style(toggle)).backgroundColor, idle.backgroundColor)
    assert.equal(await field.inputValue(), "example")
  }
})

test("high contrast strengthens muted text and control borders in both modes", async (t) => {
  const open = await appContext(t)
  const page = await open(undefined, "/profile")
  await page.getByRole("button", { name: "主题外观" }).click()
  const dialog = page.getByRole("dialog")
  const contrast = dialog.getByRole("switch", { name: "高对比度" })
  await contrast.press("Space")
  await page.locator('html[data-contrast="more"]').waitFor({ state: "attached" })
  const ratio = (x, y) => (Math.max(x, y) + 0.05) / (Math.min(x, y) + 0.05)
  for (const dark of [false, true]) {
    if (dark) await dialog.getByRole("switch", { name: "深色模式" }).click()
    for (const label of ["海蓝", "石墨", "抹茶"]) {
      await dialog.getByRole("button", { name: label }).click()
      const [background, text, border] = await dialog.evaluate((el) => [
        getComputedStyle(el).backgroundColor,
        getComputedStyle(el.querySelector('[role="status"]')).color,
        getComputedStyle(el.querySelector('[aria-pressed="false"]')).borderTopColor,
      ])
      assert.ok(ratio(luminance(background), luminance(text)) >= 7, label)
      assert.ok(ratio(luminance(background), luminance(border)) >= 3, label)
      const done = await style(dialog.getByRole("button", { name: "完成" }))
      assert.ok(ratio(luminance(done.backgroundColor), luminance(done.color)) >= 7, label)
      const option = dialog.locator("button[aria-pressed=false]").first()
      await option.hover()
      const hover = await option.evaluate((el) => getComputedStyle(el).borderTopColor)
      assert.ok(ratio(luminance(background), luminance(hover)) >= 3, label)
    }
  }
  await dialog.getByRole("button", { name: "完成" }).click()
  const admin = await open()
  const search = admin.getByPlaceholder("搜索用户或邮箱")
  await search.waitFor()
  const inputContrast = () => search.evaluate(async (el) => {
    await Promise.all(el.getAnimations().map((animation) => animation.finished))
    const { borderTopColor, backgroundColor } = getComputedStyle(el)
    return { borderTopColor, backgroundColor }
  })
  const strong = await inputContrast()
  // Keyboard focus must survive the component and utility layers' outline resets.
  await admin.keyboard.press("Tab")
  for (const dark of [false, true]) {
    await admin.locator("html").evaluate((el, on) => el.classList.toggle("dark", on), dark)
    for (const control of [search, admin.getByRole("button", { name: "主题外观" })]) {
      await control.focus()
      const focus = await control.evaluate(async (el) => {
        const body = document.body
        await Promise.all([...body.getAnimations(), ...el.getAnimations()].map((animation) => animation.finished))
        const { outlineStyle, outlineWidth, outlineColor } = getComputedStyle(el)
        const background = getComputedStyle(body).backgroundColor
        return [el.matches(":focus-visible"), outlineStyle, outlineWidth, outlineColor, background]
      })
      assert.deepEqual(focus.slice(0, 3), [true, "solid", "2px"])
      assert.ok(ratio(luminance(focus[3]), luminance(focus[4])) >= 7, focus.join(" "))
    }
  }
  await search.blur()
  // Simulate booting a preference that contains only the high-contrast flag.
  await admin.locator("html").evaluate((el) => el.removeAttribute("data-palette"))
  assert.equal((await inputContrast()).borderTopColor, strong.borderTopColor)
  await admin.locator("html").evaluate((el) => { delete el.dataset.contrast })
  const normal = await inputContrast()
  assert.ok(luminance(strong.borderTopColor) > luminance(normal.borderTopColor))
  await page.reload()
  await page.getByRole("button", { name: "主题外观" }).click()
  assert.equal(await contrast.getAttribute("aria-checked"), "true")
})

test("the picker has one tab stop per grid and displays the keyboard hint on focus", async (t) => {
  const open = await appContext(t)
  const page = await open(undefined, "/profile")
  const button = (name) => page.getByRole("button", { name, exact: true })
  await button("主题外观").click()
  await page.getByRole("switch", { name: "高对比度" }).focus()
  await page.keyboard.press("Tab")
  const focused = (name) => button(name).evaluate((el) => document.activeElement === el)
  assert.ok(await focused("海蓝"))
  await page.getByText("方向键切换").first().waitFor({ state: "visible" })
  await page.keyboard.press("ArrowDown")
  assert.ok(await focused("琥珀"))
  await page.keyboard.press("Tab")
  assert.ok(await focused("经典"))
  await page.keyboard.press("End")
  assert.ok(await focused("平直"))
  await page.keyboard.press("Shift+Tab")
  assert.ok(await focused("琥珀"))
  await page.locator('html[data-shape="flat"][data-palette="amber"]').waitFor({ state: "attached" })
})

test("in-app reduced motion stops CSS effects even without an OS preference", async (t) => {
  const open = await appContext(t)
  const page = await open(undefined, "/profile")
  await page.emulateMedia({ reducedMotion: "no-preference" })
  const picker = page.getByRole("button", { name: "主题外观" })
  await picker.click()
  const motion = page.getByRole("switch", { name: "减少动态效果" })
  const duration = () => motion.evaluate((el) => getComputedStyle(el).transitionDuration)
  assert.notEqual(await duration(), "0s")
  await motion.press("Space")
  assert.equal(await duration(), "0s")
  const done = page.getByRole("button", { name: "完成" })
  await done.hover()
  const before = await done.boundingBox()
  const idle = (await style(done)).backgroundColor
  await page.mouse.down()
  assert.deepEqual(await done.boundingBox(), before)
  assert.notEqual((await style(done)).backgroundColor, idle)
  await page.mouse.move(0, 0)
  await page.mouse.up()
  await page.getByRole("switch", { name: "深色模式" }).click()
  assert.equal(await page.locator("html.dark").evaluate((el) => el.classList.contains("theme-transition")), false)
  await page.keyboard.press("Escape")
  await page.getByRole("dialog").waitFor({ state: "hidden" })
  await page.reload()
  await picker.click()
  assert.equal(await motion.getAttribute("aria-checked"), "true")
  assert.equal(await duration(), "0s")
  await motion.click()
  assert.notEqual(await duration(), "0s")
})

test("table focus and pane separators provide visual feedback without changing their size", async (t) => {
  const users = Array.from({ length: 12 }, (_, i) => ({
    id: String(i),
    email: `user${i}@example.test`,
    displayName: `Demo ${i}`,
    createdAt: "2026-01-01T00:00:00Z",
    role: "user",
  }))
  const open = await appContext(t, users)
  const page = await open({ width: 1100, height: 700 })
  const table = page.getByRole("table")
  const row = table.locator("tbody tr").first()
  const name = row.getByRole("button", { name: /查看用户详情/ })
  const actions = row.locator("[data-sticky-column]")
  const idle = await style(row)
  await page.keyboard.press("Tab")
  await name.focus()
  assert.ok(await name.evaluate((el) => el.matches(":focus-visible")))
  assert.notEqual((await style(row)).backgroundColor, idle.backgroundColor)
  assert.equal((await style(row)).backgroundColor, (await style(actions)).backgroundColor)

  const profile = await open({ width: 1100, height: 700 }, "/profile")
  const separator = profile.locator('[role="separator"][aria-orientation="vertical"]')
  await separator.waitFor()
  const bounds = await separator.boundingBox()
  assert.equal(bounds.width, 1)
  await profile.keyboard.press("Tab")
  await separator.focus()
  assert.equal(await separator.evaluate((el) => getComputedStyle(el).outlineWidth), "2px")
  assert.deepEqual(await separator.boundingBox(), bounds)
  await separator.evaluate((el) => el.blur())
  // The resizer tracks a hit region wider than its one-pixel separator.
  await profile.mouse.move(bounds.x + bounds.width / 2, bounds.y + bounds.height / 2)
  await profile.locator('[role="separator"][data-separator="hover"]').waitFor()
  const grip = await separator.evaluate(async (el) => {
    await Promise.all(el.getAnimations({ subtree: true }).map((animation) => animation.finished))
    const { width, backgroundColor } = getComputedStyle(el, "::after")
    return { width, backgroundColor }
  })
  assert.equal(grip.width, "4px")
  assert.notEqual(grip.backgroundColor, "rgba(0, 0, 0, 0)")
  assert.deepEqual(await separator.boundingBox(), bounds)
})

test("profile moves the admin entry into the expanded and collapsed desktop sidebar", async (t) => {
  const open = await appContext(t)
  const page = await open({ width: 1100, height: 700 }, "/profile")
  const sidebar = page.locator('[data-sidebar="menu"]')
  const entry = sidebar.getByRole("button", { name: "后台管理", exact: true })
  await entry.waitFor()
  assert.equal(await entry.textContent(), "后台管理")
  await page.locator('input[name="currentPassword"]').first().waitFor()
  assert.equal(await page.locator("main").getByText("后台管理", { exact: true }).count(), 0)
  assert.equal(await page.getByRole("button", { name: "进入后台", exact: true }).count(), 0)
  await page.getByRole("button", { name: "收起侧栏", exact: true }).click()
  await page.getByRole("button", { name: "展开侧栏", exact: true }).waitFor()
  assert.equal(await entry.textContent(), "")
  assert.equal(await entry.getAttribute("aria-label"), "后台管理")
  assert.equal(await entry.getAttribute("title"), "后台管理")
  assert.ok(await entry.locator('svg[aria-hidden="true"]').isVisible())
  await entry.press("Enter")
  await page.waitForURL(/\/admin(?:[?#]|$)/)
  await page.getByRole("heading", { name: "概览", exact: true }).waitFor()
  await page.locator('[data-sidebar="header"]').getByRole("button", { name: "主题外观" }).waitFor()
})

test("only users with admin access can open admin from the mobile profile drawer", async (t) => {
  const viewport = { width: 320, height: 568 }
  for (const permissions of [["mail.access"], ["admin.users.view"]]) {
    const open = await appContext(t, [], { role: "user", permissions })
    const page = await open(viewport, "/profile")
    const drawer = page.getByRole("dialog", { name: "个人中心导航" })
    await page.getByRole("button", { name: "打开导航" }).click()
    await drawer.waitFor()
    const entry = drawer.getByRole("button", { name: "后台管理", exact: true })
    if (permissions.includes("admin.users.view")) {
      await entry.click()
      await page.waitForURL(/\/admin(?:[?#]|$)/)
      await drawer.waitFor({ state: "hidden" })
      await page.getByPlaceholder("搜索用户或邮箱").waitFor()
      await page.goBack()
      await page.waitForURL(/\/profile$/)
      await page.getByRole("button", { name: "打开导航", expanded: false }).waitFor()
    } else {
      assert.equal(await entry.count(), 0)
    }
  }
})

test("admin account stays in the header on desktop, collapsed and inside the mobile sheet", async (t) => {
  const open = await appContext(t)
  const page = await open()
  const header = page.locator('[data-sidebar="header"]')
  const account = header.getByRole("link", { name: "个人中心" })
  await account.waitFor()
  assert.match(await account.textContent(), /Demo/)
  assert.equal(await page.locator('[data-sidebar="footer"] a[href="/profile"]').count(), 0)
  await header.getByRole("button", { name: "返回邮箱" }).waitFor()
  await page.keyboard.press("Control+b")
  await page.locator('[data-state="collapsed"] [data-sidebar="header"]').waitFor()
  assert.equal(await account.textContent(), "D")
  assert.equal((await account.boundingBox()).width, 32)
  await page.setViewportSize({ width: 320, height: 568 })
  await page.getByRole("button", { name: "打开导航" }).click()
  await account.waitFor()
  assert.match(await account.textContent(), /Demo/)
  assert.ok(await header.evaluate((el) => el.scrollWidth <= el.clientWidth))
  await account.click()
  await page.waitForURL(/\/profile$/)
  await page.getByRole("button", { name: "主题外观" }).waitFor()
})

test("login branding follows mode and only a decodable custom icon replaces the default", async (t) => {
  const open = await appContext(t)
  for (const custom of [true, false]) {
    const page = await open({ width: 320, height: 568 }, "/login", async (page) => {
      await page.route("**/api/me", (route) => route.fulfill({ status: 401, json: {} }))
      await page.route("**/api/favicon.ico*", (route) => custom
        ? route.fulfill({ path: "public/favicon.ico", contentType: "image/x-icon" })
        : route.fulfill({ status: 204 }))
    })
    const logo = page.locator('img[src="/blue-mail-horizontal.png"]')
    await logo.waitFor()
    await logo.evaluate((el) => el.decode())
    await page.waitForFunction(() => document.title.includes("登录"))
    const href = custom ? new URL("/api/favicon.ico?site", page.url()).href : "/favicon.ico"
    await page.locator('link[rel="icon"][href="' + href + '"]').waitFor({ state: "attached" })
    await page.evaluate(() => document.documentElement.classList.add("dark"))
    await page.locator('img[src="/blue-mail-logo.svg"]:visible').evaluate((el) => el.decode())
    assert.ok(!await logo.isVisible())
  }
})

test("profile charts and admin metrics track all palettes and contrast changes across tabs", async (t) => {
  const open = await appContext(t)
  const profile = await open(undefined, "/profile?tab=stats", async (page) => {
    await page.route("**/api/mail/mailboxes?*", (route) => route.fulfill({
      json: { items: [{ id: "local", address: "demo@example.test" }] },
    }))
    await page.route("**/api/me/stats?*", (route) => route.fulfill({
      json: {
        totalMessages: 10, unreadMessages: 4, storageBytes: 100, quotaBytes: 200,
        attachmentCount: 0, attachmentBytes: 0,
        byFolder: [{ folder: "Inbox", count: 10, unread: 4, bytes: 100 }],
      },
    }))
  })
  const admin = await open(undefined, "/admin")
  const metric = admin.locator("[data-overview-metric]").first().locator("div").last()
  const bar = profile.locator(".stats-bar-grow").first()
  await bar.waitFor()
  await metric.waitFor()
  await profile.getByRole("button", { name: "主题外观" }).click()
  const picker = profile.getByRole("dialog", { name: "主题外观" })
  const ratio = (a, b) => {
    const [hi, lo] = [luminance(a), luminance(b)].sort((a, b) => b - a)
    return (hi + 0.05) / (lo + 0.05)
  }
  for (const dark of [false, true]) {
    if (dark) await picker.getByRole("switch", { name: "深色模式" }).click()
    for (const more of [false, true]) {
      const contrast = picker.getByRole("switch", { name: "高对比度" })
      if ((await contrast.getAttribute("aria-checked") === "true") !== more) await contrast.click()
      const fills = new Set()
      for (const swatch of await picker.locator("[data-swatch]").all()) {
        const palette = await swatch.getAttribute("data-swatch")
        await swatch.click()
        await admin.waitForFunction(({ palette, dark, more }) => {
          const root = document.documentElement
          return root.dataset.palette === palette && root.classList.contains("dark") === dark &&
            (root.dataset.contrast === "more") === more
        }, { palette, dark, more })
        const fill = (await style(bar)).backgroundColor
        assert.equal((await style(swatch)).backgroundColor, fill, palette)
        const track = (await style(bar.locator(".."))).backgroundColor
        const ring = profile.locator("[data-read-state-card] circle").last()
        assert.equal((await style(ring)).color, fill)
        assert.ok(ratio(fill, track) >= 3, [palette, fill, track].join(" "))
        const selected = await style(profile.locator('[data-stats-split] button[aria-pressed="true"]'))
        assert.equal((await style(metric)).color, selected.color)
        assert.ok(ratio(selected.color, selected.backgroundColor) >= (more ? 7 : 4.5), palette)
        fills.add(fill)
      }
      assert.equal(fills.size, 12)
    }
  }
})

test("admin can edit appearance in place from expanded, collapsed and mobile navigation", async (t) => {
  const open = await appContext(t, [], { displayName: "Long account name ".repeat(8) })
  const page = await open()
  const url = page.url()
  const header = page.locator('[data-sidebar="header"]')
  const trigger = header.getByRole("button", { name: "主题外观" })
  const dialog = page.getByRole("dialog", { name: "主题外观" })
  const edit = async (name, key) => {
    await trigger.waitFor()
    assert.ok(await header.evaluate((el) => el.scrollWidth <= el.clientWidth))
    await trigger.press("Enter")
    await dialog.getByRole("button", { name, exact: true }).click()
    await page.locator('html[data-palette="' + key + '"]').waitFor({ state: "attached" })
    await page.keyboard.press("Escape")
    await dialog.waitFor({ state: "hidden" })
    await page.waitForFunction(() => document.activeElement?.getAttribute("aria-label") === "主题外观")
    assert.equal(page.url(), url)
  }
  await edit("抹茶", "jade")
  await page.keyboard.press("Control+b")
  await page.locator('[data-state="collapsed"] [data-sidebar="header"]').waitFor()
  await edit("柿染", "clay")
  await page.setViewportSize({ width: 320, height: 568 })
  const nav = page.getByRole("button", { name: "打开导航" })
  await nav.click()
  await edit("樱粉", "rose")
  assert.ok(await trigger.isVisible())
  await page.keyboard.press("Escape")
  await nav.waitFor()
  await page.reload()
  await page.locator('html[data-palette="rose"]').waitFor({ state: "attached" })
})

test("split colors sync between admin and mobile profile and survive a dark reload", async (t) => {
  const open = await appContext(t)
  const admin = await open()
  const mobile = await open({ width: 320, height: 568 }, "/profile")
  for (const page of [admin, mobile]) {
    await page.getByRole("button", { name: "主题外观" }).click()
  }
  const split = (page) => page.getByRole("switch", { name: "分开设置明暗配色" })
  const mode = (page) => page.getByRole("switch", { name: "深色模式" })
  const swatch = (page, name) => page.getByRole("button", { name, exact: true })
  const selected = (page, name) => page.getByRole("button", { name, pressed: true, exact: true }).waitFor()
  await swatch(admin, "抹茶").click()
  await split(mobile).click()
  await admin.getByText("浅色模式配色", { exact: false }).waitFor()
  await mode(admin).click()
  await mobile.getByText("深色模式配色", { exact: false }).waitFor()
  await swatch(mobile, "藤紫").click()
  await selected(admin, "藤紫")
  await admin.reload()
  await admin.locator('html.dark[data-palette="violet"]').waitFor({ state: "attached" })
  await admin.getByRole("button", { name: "主题外观" }).click()
  await selected(admin, "藤紫")
  await mode(mobile).click()
  await selected(admin, "抹茶")
  await split(mobile).click()
  await admin.getByRole("switch", { name: "分开设置明暗配色", checked: false }).waitFor()
  await mode(admin).click()
  await mobile.locator('html.dark[data-palette="jade"]').waitFor({ state: "attached" })
  assert.ok(await mobile.getByRole("dialog").evaluate((el) => el.scrollWidth <= el.clientWidth))
})

test("mobile directory search filters locally and only loads stats for a confirmed mailbox", async (t) => {
  const open = await appContext(t)
  const requests = []
  const items = Array.from({ length: 120 }, (_, index) => ({
    id: "box-" + index,
    address: "mailbox-" + index + "@example.test",
  }))
  items[113].address = "long".repeat(12) + "113@example.test"
  const page = await open({ width: 320, height: 568 }, "/profile?tab=stats", async (page) => {
    await page.route("**/api/mail/mailboxes?*", (route) => route.fulfill({ json: { items } }))
    await page.route("**/api/me/stats?*", (route) => {
      requests.push(new URL(route.request().url()).searchParams.get("mailboxId"))
      return route.fulfill({ json: { totalMessages: 0, byFolder: [] } })
    })
  })
  const search = page.getByRole("button", { name: "搜索选项" })
  const select = page.getByRole("combobox", { name: "选择邮箱" })
  const dialog = page.getByRole("dialog", { name: "搜索选项" })
  const field = dialog.getByRole("searchbox")
  await search.click()
  await dialog.getByRole("button", { name: "显示更多" }).click()
  assert.equal(await dialog.locator("[aria-pressed]").count(), 80)
  assert.equal(await page.evaluate(() => document.activeElement.textContent), items[40].address)
  await dialog.getByRole("button", { name: "显示更多" }).click()
  assert.equal(await page.evaluate(() => document.activeElement.textContent), items[80].address)
  await field.fill("zzzz")
  await dialog.getByText("未找到匹配的选项").waitFor()
  await field.press("Enter")
  await field.fill("ＥＸＡＭＰＬＥ 113")
  await field.press("ArrowDown")
  const pick = dialog.getByRole("button", { name: items[113].address })
  assert.ok(await pick.evaluate((node) => node === document.activeElement))
  assert.ok(await dialog.evaluate((node) => node.scrollWidth <= node.clientWidth))
  assert.deepEqual(requests, ["box-0"])
  const requested = page.waitForRequest("**/api/me/stats?mailboxId=box-113")
  await page.keyboard.press("Enter")
  await requested
  await dialog.waitFor({ state: "hidden" })
  await page.waitForFunction(() => document.activeElement?.getAttribute("aria-label") === "搜索选项")
  assert.equal(await select.textContent(), items[113].address)
  assert.ok(await select.evaluate((node) => node.parentElement.scrollWidth <= node.parentElement.clientWidth))
  await search.click()
  assert.equal(await field.inputValue(), "")
  await field.press("Escape")
  await dialog.waitFor({ state: "hidden" })
  assert.deepEqual(requests, ["box-0", "box-113"])
})

test("admin sidebar keeps keyboard focus and current section distinct in forced colors", async (t) => {
  const open = await appContext(t)
  for (const colorScheme of ["light", "dark"]) {
    const page = await open(undefined, "/admin?section=users", (page) =>
      page.emulateMedia({ forcedColors: "active", colorScheme }))
    const selected = page.locator('[data-sidebar="menu-button"][data-active="true"]').first()
    const next = page.locator('[data-sidebar="menu-button"][data-active="false"]').first()
    await selected.waitFor()
    await page.keyboard.press("Tab")
    await next.focus()
    const focus = await next.evaluate((el) => {
      const style = getComputedStyle(el)
      return [el.matches(":focus-visible"), style.outlineStyle, style.outlineWidth]
    })
    assert.deepEqual(focus, [true, "solid", "2px"])
    const indicator = await selected.evaluate((el) => getComputedStyle(el, "::before").borderLeftWidth)
    assert.ok(parseFloat(indicator) >= 2)
    await page.close()
  }
})
