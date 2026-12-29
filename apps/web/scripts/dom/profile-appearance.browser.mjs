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
      const catalog = ["mail.access", "mail.messages.read"].map((key) => ({
        key,
        category: "邮箱前台",
        label: key,
        description: "",
      }))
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

test("startup releases the destination after auth redirects and server failures", async (t) => {
  const open = await appContext(t)
  for (const status of [401, 500]) {
    const page = await open(undefined, "/profile", (page) =>
      page.route("**/api/me", (route) => route.fulfill({ status, json: { error: "unavailable" } }))
    )
    await page
      .locator(status === 401 ? 'input[type="password"]' : '[role="alert"]')
      .first()
      .waitFor()
    assert.equal(new URL(page.url()).pathname, status === 401 ? "/login" : "/profile")
    assert.equal(await page.locator("#bm-startup, #root[inert], .route-loading").count(), 0)
    await page.close()
  }
})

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
      dialog
        .locator("[data-swatch]")
        .evaluateAll((nodes) =>
          nodes.map((node) =>
            [node, ...Array.from(node.children).slice(1)].map(
              (part) => getComputedStyle(part).backgroundColor
            )
          )
        )
    const initial = await previews()
    assert.equal(new Set(initial.map(([fill]) => fill)).size, 9)
    assert.ok(initial.every((parts) => new Set(parts).size === 3))
    for (const label of ["海蓝", "群青", "抹茶", "藤紫", "琥珀", "樱色", "藏青", "石墨", "柿茶"]) {
      await button(label).click()
      const { backgroundColor, color } = await style(done)
      colors.add(backgroundColor)
      assert.deepEqual(await previews(), initial)
      const swatch = button(label).locator("[data-swatch]")
      assert.equal((await style(swatch)).backgroundColor, backgroundColor, label)
      if (label === "海蓝" || label === "群青") {
        const expected =
          label === "海蓝" ? ["221 76% 47%", "217 91% 65%"] : ["233 66% 47%", "233 92% 77%"]
        assert.equal(
          await swatch.evaluate((el) => getComputedStyle(el).getPropertyValue("--brand").trim()),
          expected[Number(dark)]
        )
      }
      const a = luminance(backgroundColor)
      const b = luminance(color)
      assert.ok((Math.max(a, b) + 0.05) / (Math.min(a, b) + 0.05) >= 4.5, label)
    }
    assert.equal(colors.size, 9)
  }
  await done.click()
  await page.reload()
  await button("主题外观").click()
  assert.equal(await button("柿茶").getAttribute("aria-pressed"), "true")
  assert.equal(await toggle.getAttribute("aria-checked"), "true")
  assert.equal((await style(dialog)).borderRadius, "0px")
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
  await mobile.locator('html.dark[data-palette="fuji"]').waitFor({ state: "attached" })
  assert.equal(await nav.getAttribute("aria-expanded"), "false")
  await nav.click()
  const drawer = mobile.getByRole("dialog", { name: "个人中心导航" })
  const trigger = drawer.getByRole("button", { name: "主题外观" })
  await trigger.click()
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
    .locator('html.dark[data-palette="fuji"][data-shape="soft"]')
    .waitFor({ state: "attached" })
  await desktop.getByRole("button", { name: "柔和", pressed: true }).waitFor()
  await desktop.getByRole("button", { name: "恢复默认" }).click()
  await picker.getByRole("button", { name: "海蓝", pressed: true }).waitFor()
  await picker.getByRole("switch", { name: "深色模式", checked: false }).waitFor()
  await picker.getByRole("switch", { name: "高对比度", checked: false }).waitFor()
  await close.click()
  await picker.waitFor({ state: "hidden" })
  assert.ok(await trigger.evaluate((el) => el === document.activeElement))
  await trigger.press("Enter")
  await done.click()
  await picker.waitFor({ state: "hidden" })
  assert.ok(await trigger.isVisible())
  await mobile.setViewportSize({ width: 568, height: 320 })
  await trigger.click()
  await picker.waitFor()
  assert.ok(await done.isVisible())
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
  const page = await open(undefined, "/profile", (page) =>
    page.emulateMedia({ forcedColors: "active" })
  )
  const read = (locator) =>
    locator.evaluate((el) => {
      const { backgroundColor, borderTopColor, outlineColor, outlineStyle, outlineWidth } =
        getComputedStyle(el)
      const borderWidth = getComputedStyle(el).borderTopWidth
      return {
        backgroundColor,
        borderTopColor,
        borderWidth,
        outlineColor,
        outlineStyle,
        outlineWidth,
      }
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
  assert.ok(
    contrast((await read(thumb)).backgroundColor, on.backgroundColor) >= 3,
    "on switch thumb"
  )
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
  let releaseUsers
  const pendingUsers = new Promise((resolve) => {
    releaseUsers = resolve
  })
  try {
    const page = await open({ width: 375, height: 667 }, undefined, async (page) => {
      await page.emulateMedia({ reducedMotion: "no-preference" })
      await page.route("**/api/admin/users", async (route) => {
        await pendingUsers
        await route.fallback()
      })
    })
    const loading = page.locator('[role="status"][aria-busy="true"]').filter({
      has: page.locator(".skeleton-shimmer"),
    })
    const bar = loading.locator(".skeleton-shimmer").first()
    await bar.waitFor({ state: "attached" })
    assert.ok(await page.locator("#bm-startup").isVisible())
    assert.equal(await bar.isVisible(), false)
    const read = () =>
      bar.evaluate((el) => {
        const { borderRadius, outlineColor, outlineStyle, outlineWidth } = getComputedStyle(el)
        const surface = getComputedStyle(el.closest('[aria-busy="true"]')).backgroundColor
        const animation = getComputedStyle(el, "::after").animationName
        return { borderRadius, outlineColor, outlineStyle, outlineWidth, surface, animation }
      })
    assert.equal((await read()).animation, "ui-shimmer")
    const geometry = () => bar.evaluate((el) => el.getBoundingClientRect().toJSON())
    const original = await geometry()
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
      assert.deepEqual(await geometry(), original, colorScheme)
    }
    assert.equal(surfaces.size, 2, "the emulation used distinct light and dark canvases")
    await page.emulateMedia({ forcedColors: "none", reducedMotion: "reduce" })
    assert.equal((await read()).animation, "none")
    releaseUsers()
    await loading.waitFor({ state: "detached" })
    await page.locator("#root").waitFor()
  } finally {
    releaseUsers()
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
    for (const label of ["海蓝", "群青", "石墨", "抹茶"]) {
      await dialog.getByRole("button", { name: label }).click()
      const [background, text, border] = await dialog.evaluate((el) => [
        getComputedStyle(el).backgroundColor,
        getComputedStyle(el.querySelector('[role="status"]')).color,
        getComputedStyle(el.querySelector('[aria-pressed="false"]')).borderTopColor,
      ])
      assert.ok(ratio(luminance(background), luminance(text)) >= 7, label)
      assert.ok(ratio(luminance(background), luminance(border)) >= 3, label)
    }
  }
  await dialog.getByRole("button", { name: "完成" }).click()
  const admin = await open()
  const search = admin.getByPlaceholder("搜索用户或邮箱")
  await search.waitFor()
  const inputContrast = () =>
    search.evaluate((el) => {
      const { borderTopColor, backgroundColor } = getComputedStyle(el)
      return { borderTopColor, backgroundColor }
    })
  const strong = await inputContrast()
  // Simulate booting a preference that contains only the high-contrast flag.
  await admin.locator("html").evaluate((el) => el.removeAttribute("data-palette"))
  assert.equal((await inputContrast()).borderTopColor, strong.borderTopColor)
  await admin.locator("html").evaluate((el) => {
    delete el.dataset.contrast
  })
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
  assert.ok(await focused("藤紫"))
  await page.keyboard.press("Tab")
  assert.ok(await focused("经典"))
  await page.keyboard.press("End")
  assert.ok(await focused("平直"))
  await page.keyboard.press("Shift+Tab")
  assert.ok(await focused("藤紫"))
  await page.locator('html[data-shape="flat"][data-palette="fuji"]').waitFor({ state: "attached" })
})

test("in-app reduced motion stops CSS effects even without an OS preference", async (t) => {
  const open = await appContext(t)
  const page = await open(undefined, "/profile")
  await page.emulateMedia({ reducedMotion: "no-preference" })
  const picker = page.getByRole("button", { name: "主题外观" })
  await picker.click()
  const dialog = page.getByRole("dialog")
  const icon = dialog.locator(".lucide").first()
  const iconStyle = () =>
    icon.evaluate((el) => {
      const { strokeWidth, fill, stroke, color } = getComputedStyle(el)
      return [parseFloat(strokeWidth), fill, stroke === color]
    })
  assert.deepEqual(await iconStyle(), [1.75, "none", true])
  assert.equal(await dialog.evaluate((el) => getComputedStyle(el).animationDuration), "0.2s")
  await dialog.getByRole("switch", { name: "高对比度" }).click()
  assert.deepEqual(await iconStyle(), [2, "none", true])
  const motion = page.getByRole("switch", { name: "减少动态效果" })
  const duration = () => motion.evaluate((el) => getComputedStyle(el).transitionDuration)
  assert.notEqual(await duration(), "0s")
  await motion.press("Space")
  assert.equal(await duration(), "0s")
  await page.getByRole("switch", { name: "深色模式" }).click()
  assert.equal(
    await page.locator("html.dark").evaluate((el) => el.classList.contains("theme-transition")),
    false
  )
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
  const footer = page.locator('[data-sidebar="footer"]')
  const appearance = footer.getByRole("button", { name: "主题外观", exact: true })
  const logout = footer.getByRole("button", { name: "退出登录", exact: true })
  const [upper, lower] = await Promise.all([appearance.boundingBox(), logout.boundingBox()])
  assert.equal(upper.x, lower.x)
  assert.equal(upper.width, lower.width)
  assert.ok(upper.y + upper.height <= lower.y)
  assert.equal(await appearance.evaluate((el) => el.nextElementSibling?.textContent), "退出登录")
  await page.getByRole("button", { name: "收起侧栏", exact: true }).click()
  await page.getByRole("button", { name: "展开侧栏", exact: true }).waitFor()
  assert.equal(await entry.textContent(), "")
  assert.equal(await entry.getAttribute("aria-label"), "后台管理")
  assert.equal(await entry.getAttribute("title"), "后台管理")
  assert.ok(await entry.locator('svg[aria-hidden="true"]').isVisible())
  assert.equal(await appearance.textContent(), "")
  await page.waitForFunction(() =>
    document.querySelector('[data-sidebar="footer"] [aria-label="主题外观"]:not([title])')
  )
  await appearance.hover()
  await page.getByRole("tooltip", { name: "主题外观", exact: true }).waitFor()
  await appearance.press("Enter")
  await page.getByRole("dialog", { name: "主题外观" }).waitFor()
  await page.keyboard.press("Escape")
  await page.getByRole("dialog", { name: "主题外观" }).waitFor({ state: "hidden" })
  assert.ok(await appearance.evaluate((el) => el === document.activeElement))
  await entry.press("Enter")
  await page.waitForURL(/\/admin(?:[?#]|$)/)
  await page.getByRole("heading", { name: "概览", exact: true }).waitFor()
  const account = page.locator('[data-sidebar="header"]').getByRole("link", { name: "个人中心" })
  await account.waitFor()
  assert.ok((await account.textContent()).includes("Demo"))
  await page.keyboard.press("Control+b")
  await page.locator('[data-state="collapsed"] [data-sidebar="header"]').waitFor()
  assert.ok(await account.isVisible())
  assert.equal(await account.getAttribute("href"), "/profile")
  assert.equal(await page.getByRole("button", { name: "主题外观", exact: true }).count(), 1)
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
      await page.getByRole("button", { name: "打开导航" }).click()
      await page
        .locator('[data-sidebar="header"]')
        .getByRole("link", { name: "个人中心" })
        .waitFor()
      await page.keyboard.press("Escape")
      await page.goBack()
      await page.waitForURL(/\/profile$/)
      await page.getByRole("button", { name: "打开导航", expanded: false }).waitFor()
    } else {
      assert.equal(await entry.count(), 0)
    }
  }
})

test("personal Telegram settings follow mail.rules.manage independently of admin access", async (t) => {
  for (const allowed of [true, false]) {
    const open = await appContext(t, [], {
      role: "user",
      permissions: allowed ? ["mail.rules.manage"] : [],
    })
    let reads = 0
    const page = await open(undefined, "/profile?tab=telegram", (page) =>
      page.route("**/api/me/telegram", (route) => {
        reads++
        return route.fulfill({
          json: {
            available: true,
            configured: false,
            botUsername: "",
            tokenSet: false,
            enabled: false,
            chatId: "",
          },
        })
      })
    )
    await page.getByRole("button", { name: "账户资料" }).waitFor()
    if (allowed) await page.getByRole("switch", { name: "启用 Telegram 通知" }).waitFor()
    else await page.getByRole("button", { name: "保存资料" }).waitFor()
    assert.equal(await page.getByRole("button", { name: "Telegram 通知" }).count(), Number(allowed))
    assert.equal(await page.getByRole("button", { name: "后台管理" }).count(), 0)
    assert.equal(reads, Number(allowed))
  }
})

test("statistic fills and captions follow the live palette and contrast", async (t) => {
  const open = await appContext(t)
  const page = await open(undefined, "/profile")
  await page.getByRole("button", { name: "主题外观" }).waitFor()
  const samples = await page.evaluate(() => {
    const root = document.documentElement
    const sample = document.createElement("span")
    root.dataset.motion = "reduce"
    sample.className = "bg-stats text-stats-strong"
    document.body.append(sample)
    const colors = []
    for (const dark of [false, true]) {
      root.classList.toggle("dark", dark)
      for (const palette of [
        "blue",
        "ultramarine",
        "matcha",
        "fuji",
        "kaki",
        "kohaku",
        "sakura",
        "kon",
        "graphite",
      ]) {
        root.dataset.palette = palette
        for (const contrast of ["", "more"]) {
          root.dataset.contrast = contrast
          const { backgroundColor, color } = getComputedStyle(sample)
          colors.push([backgroundColor, color, getComputedStyle(document.body).backgroundColor])
        }
      }
    }
    return colors
  })
  assert.equal(new Set(samples.map(([fill]) => fill)).size, 36)
  for (const [fill, text, bg] of samples) {
    for (const [color, threshold] of [
      [fill, 3],
      [text, 4.5],
    ]) {
      const [a, b] = [color, bg].map(luminance)
      assert.ok((Math.max(a, b) + 0.05) / (Math.min(a, b) + 0.05) >= threshold)
    }
  }
})
